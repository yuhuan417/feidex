package workspace

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	"feidex/internal/domain/routing"
	domain "feidex/internal/domain/workspace"
)

// ErrStateConflict reports that persisted workspace state changed between read
// and commit. Callers such as one-shot event handlers may re-read and retry.
var ErrStateConflict = errors.New("工作区状态已变化，请重试")

// LifecycleState is a detached read of workspace references. Sessions includes
// other frontends because workspace definitions are machine-wide resources.
type LifecycleState struct {
	Sessions []*conversation.Session
	Bindings []*routing.AgentBinding
	Profiles []*routing.BotProfile
}

// LifecycleChange is committed atomically in the state repository. Expected
// prevents stale lifecycle decisions from overwriting concurrent input/turns.
// DeleteWorkspace couples reference cleanup to the configuration-file commit.
type LifecycleChange struct {
	Expected          LifecycleState
	Sessions          []*conversation.Session
	Bindings          []*routing.AgentBinding
	Profiles          []*routing.BotProfile
	DeleteWorkspace   string
	FallbackWorkspace string
}

type LifecycleRepository interface {
	State() LifecycleState
	Commit(LifecycleChange) error
}

type Lifecycle struct {
	Frontend      identity.FrontendID
	Selection     SelectionService
	Configuration ConfigurationService
	Repository    LifecycleRepository
}

// LifecycleEffects contains only committed work. Adapters execute cleanup and
// binding after success; card callbacks can schedule binding asynchronously.
type LifecycleEffects struct {
	ClearLiveThreads   []string
	DetachedGroupChats []string
	Session            *conversation.Session
	Binding            *routing.AgentBinding
	Workspace          *domain.Workspace
}

type SwitchRequest struct {
	Session     *conversation.Session
	WorkspaceID string
	// Binding changes the current Bot's group association in the same commit.
	Binding *routing.AgentBinding
	Unbind  bool
}

func SwitchBlockedReason(sess *conversation.Session, hasInFlight bool) string {
	if sess == nil {
		return ""
	}
	if hasInFlight || conversation.HasActiveWork(conversation.CloneSession(sess)) {
		return "当前任务仍在运行，请先等待结束或中断后再切换工作区"
	}
	if len(sess.Queue) > 0 || len(sess.StagedImages) > 0 {
		return "当前还有待处理消息，请先处理完成后再切换工作区"
	}
	return ""
}

func (l Lifecycle) Switch(req SwitchRequest) (LifecycleEffects, error) {
	if l.Repository == nil {
		return LifecycleEffects{}, fmt.Errorf("workspace lifecycle repository is nil")
	}
	if l.Configuration.Repository == nil {
		return LifecycleEffects{}, fmt.Errorf("workspace configuration repository is nil")
	}
	state := l.Repository.State()
	sess := req.Session
	// Always decide from the latest persisted snapshot, including the window
	// between callback parsing and this use case.
	if sess != nil {
		frontend, _, _, _, _ := identity.ParseSessionKey(sess.Key)
		if frontend != "" && frontend != string(l.Frontend) {
			return LifecycleEffects{}, fmt.Errorf("session frontend does not match scope")
		}
		for _, current := range state.Sessions {
			if current != nil && current.Key == sess.Key {
				sess = current
				break
			}
		}
	}
	// A group binding stores the workspace for subsequent inputs. Existing
	// queued submissions already carry workspace snapshots, and active work
	// keeps its original conversation. Only an actual session switch/unbind
	// requires idle admission and invalidates runtime lineage.
	bindingSelection := req.Binding != nil && !req.Unbind
	if !bindingSelection {
		if reason := SwitchBlockedReason(sess, false); reason != "" {
			return LifecycleEffects{}, fmt.Errorf("%s", reason)
		}
	}
	id := strings.TrimSpace(req.WorkspaceID)
	var ws *domain.Workspace
	var err error
	if req.Unbind {
		if req.Binding == nil || strings.TrimSpace(req.Binding.WorkspaceID) == "" {
			return LifecycleEffects{}, fmt.Errorf("当前群没有已绑定的 workspace")
		}
		id = ""
	} else {
		if id == "" {
			return LifecycleEffects{}, fmt.Errorf("请指定 workspace_id")
		}
		ws, err = l.Configuration.Repository.Get(id)
		if err != nil {
			return LifecycleEffects{}, err
		}
		if ws == nil {
			return LifecycleEffects{}, fmt.Errorf("workspace %q not found", id)
		}
	}
	change := LifecycleChange{Expected: state}
	effects := LifecycleEffects{Workspace: ws}
	if sess != nil && !bindingSelection {
		candidate := conversation.CloneSession(sess)
		conversation.SwitchSessionWorkspace(candidate, id)
		change.Sessions = append(change.Sessions, candidate)
		effects.Session = candidate
		effects.ClearLiveThreads = append(effects.ClearLiveThreads, candidate.Key)
		if req.Binding == nil {
			// The selection record and private profile are committed together with
			// conversation lineage, never as preceding independent writes.
			selection, profile := l.Selection.Transition(candidate.ChatType, candidate.ChatID, candidate.OwnerUserID, id)
			if selection != nil && selection.Key != candidate.Key {
				change.Sessions = append(change.Sessions, selection)
			}
			if profile != nil {
				change.Profiles = append(change.Profiles, profile)
			}
		}
	}
	if req.Binding != nil {
		binding := *req.Binding
		if binding.FrontendID != "" && binding.FrontendID != string(l.Frontend) {
			return LifecycleEffects{}, fmt.Errorf("binding frontend does not match scope")
		}
		// Pick up pending replay/model changes made since the caller read binding.
		for _, current := range state.Bindings {
			if current != nil && current.ID == binding.ID {
				binding = *current
				break
			}
		}
		binding.WorkspaceID = id
		binding.Status = "active"
		if req.Unbind {
			binding.Status = "pending"
			binding.PendingMessage = nil
			binding.PendingMessages = nil
		}
		change.Bindings = []*routing.AgentBinding{&binding}
		effects.Binding = &binding
	}
	if err := l.Repository.Commit(change); err != nil {
		return LifecycleEffects{}, err
	}
	return effects, nil
}

// UnbindRemovedBotGroup clears a group Bot's workspace association after the
// Bot has been removed from that chat.
//
// A user-initiated unbind requires an idle conversation, but a removed Bot can
// never meet that boundary again and cannot ask the user to retry, so the
// binding is cleared unconditionally. When the conversation is idle this is a
// full unbind (session workspace and live thread lineage are cleared too).
// While work is still running only the binding is detached: the active turn
// keeps its own workspace snapshot, and future input resolution is reset.
func (l Lifecycle) UnbindRemovedBotGroup(sess *conversation.Session, binding *routing.AgentBinding) (LifecycleEffects, error) {
	if binding == nil {
		return LifecycleEffects{}, nil
	}
	hasWorkspace := strings.TrimSpace(binding.WorkspaceID) != ""
	hasPending := len(binding.PendingMessages) > 0 || binding.PendingMessage != nil
	if !hasWorkspace && !hasPending {
		return LifecycleEffects{}, nil
	}
	// If the binding already had no workspace (bot removed during onboarding),
	// clear only the stale pending queue so a later re-add cannot replay old
	// pre-removal messages.
	if !hasWorkspace {
		return l.clearBinding(binding)
	}
	// HasInFlightSubmission covers a turn/submission anchor that the generic
	// admission predicate does not treat as active work; switching the session
	// workspace under it would rewrite a live thread reference.
	if sess == nil || (!conversation.HasInFlightSubmission(sess) && SwitchBlockedReason(sess, false) == "") {
		return l.Switch(SwitchRequest{Session: sess, Binding: binding, Unbind: true})
	}
	return l.clearBinding(binding)
}

// clearBinding detaches only the persisted binding, leaving conversation
// lineage untouched. It is the busy-conversation fallback for
// UnbindRemovedBotGroup.
func (l Lifecycle) clearBinding(binding *routing.AgentBinding) (LifecycleEffects, error) {
	if l.Repository == nil || l.Configuration.Repository == nil {
		return LifecycleEffects{}, fmt.Errorf("workspace lifecycle repository is nil")
	}
	if binding == nil {
		return LifecycleEffects{}, fmt.Errorf("binding is required")
	}
	current := *binding
	state := l.Repository.State()
	for _, candidate := range state.Bindings {
		if candidate != nil && candidate.ID == binding.ID {
			current = *candidate
			break
		}
	}
	if current.FrontendID != "" && current.FrontendID != string(l.Frontend) {
		return LifecycleEffects{}, fmt.Errorf("binding frontend does not match scope")
	}
	if strings.TrimSpace(current.WorkspaceID) == "" && strings.EqualFold(strings.TrimSpace(current.Status), "pending") && len(current.PendingMessages) == 0 && current.PendingMessage == nil {
		return LifecycleEffects{}, nil
	}
	current.WorkspaceID = ""
	current.Status = "pending"
	current.PendingMessage = nil
	current.PendingMessages = nil
	if err := l.Repository.Commit(LifecycleChange{Expected: state, Bindings: []*routing.AgentBinding{&current}}); err != nil {
		return LifecycleEffects{}, err
	}
	return LifecycleEffects{Binding: &current}, nil
}

func (l Lifecycle) CreateAndSwitch(req SwitchRequest, input domain.Workspace) (LifecycleEffects, error) {
	if reason := SwitchBlockedReason(req.Session, false); reason != "" {
		return LifecycleEffects{}, fmt.Errorf("%s", reason)
	}
	ws, err := l.Configuration.Create(input)
	if err != nil {
		return LifecycleEffects{}, err
	}
	// A created definition/directory is deliberately retained on switch failure.
	// Clone/worktree callers can retry binding without re-running git.
	req.WorkspaceID = ws.ID
	return l.Switch(req)
}

// DeletionBlockedError marks a workspace delete that live references block.
// These are the cases an explicit force delete may override; missing
// workspaces and the last-remaining workspace are never overridable and stay
// plain errors.
type DeletionBlockedError struct {
	WorkspaceID string
	Reason      string
}

func (e *DeletionBlockedError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// DeletionImpact is the detached blast radius of a force workspace delete:
// every reference the delete will detach before removing the configuration.
type DeletionImpact struct {
	WorkspaceID       string
	WorkspaceName     string
	Cwd               string
	FallbackWorkspace string
	GroupBindings     int
	BindingFrontends  []string
	Sessions          int
	BusySessions      int
	Profiles          int
}

func (l Lifecycle) ValidateDeletion(sessionKey, id string) error {
	_, _, err := l.deletion(sessionKey, id)
	return err
}

// DeletionImpact describes what a force delete of id would detach. It only
// validates that the target exists and that another workspace can remain; it
// deliberately ignores the live-reference guards so the confirmation card can
// show the blast radius instead of the blocking error.
func (l Lifecycle) DeletionImpact(id string) (DeletionImpact, error) {
	state, fallback, ws, err := l.deletionTarget(id)
	if err != nil {
		return DeletionImpact{}, err
	}
	impact := DeletionImpact{
		WorkspaceID:       ws.ID,
		WorkspaceName:     strings.TrimSpace(ws.Name),
		Cwd:               strings.TrimSpace(ws.Cwd),
		FallbackWorkspace: fallback,
	}
	target := strings.TrimSpace(ws.ID)
	for _, sess := range state.Sessions {
		if sess == nil || !ReferencesWorkspace(sess, target) {
			continue
		}
		impact.Sessions++
		if SwitchBlockedReason(sess, false) != "" {
			impact.BusySessions++
		}
	}
	frontendSet := map[string]struct{}{}
	for _, binding := range state.Bindings {
		if binding != nil && strings.TrimSpace(binding.WorkspaceID) == target {
			impact.GroupBindings++
			if fid := strings.TrimSpace(binding.FrontendID); fid != "" {
				frontendSet[fid] = struct{}{}
			}
		}
	}
	if len(frontendSet) > 0 {
		impact.BindingFrontends = make([]string, 0, len(frontendSet))
		for fid := range frontendSet {
			impact.BindingFrontends = append(impact.BindingFrontends, fid)
		}
		sort.Strings(impact.BindingFrontends)
	}
	for _, profile := range state.Profiles {
		if profile != nil && strings.TrimSpace(profile.WorkspaceID) == target {
			impact.Profiles++
		}
	}
	return impact, nil
}

// deletionTarget validates only target existence and the remaining workspace
// invariant shared by normal and force deletion.
func (l Lifecycle) deletionTarget(id string) (LifecycleState, string, *domain.Workspace, error) {
	if l.Repository == nil || l.Configuration.Repository == nil {
		return LifecycleState{}, "", nil, fmt.Errorf("workspace lifecycle repository is nil")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return LifecycleState{}, "", nil, fmt.Errorf("请指定 workspace_id")
	}
	ws, err := l.Configuration.Repository.Get(id)
	if err != nil {
		return LifecycleState{}, "", nil, err
	}
	if ws == nil {
		return LifecycleState{}, "", nil, fmt.Errorf("workspace %q 不存在", id)
	}
	workspaces := l.Configuration.Repository.List()
	if len(workspaces) <= 1 {
		return LifecycleState{}, "", nil, fmt.Errorf("至少保留一个 workspace")
	}
	fallback := ""
	for _, candidate := range workspaces {
		if candidate.ID != id {
			fallback = candidate.ID
			break
		}
	}
	if fallback == "" {
		return LifecycleState{}, "", nil, fmt.Errorf("至少保留一个 workspace")
	}
	return l.Repository.State(), fallback, ws, nil
}

// deletion validates the conservative delete path. Blocking conditions that an
// explicit force delete can override are reported as *DeletionBlockedError.
func (l Lifecycle) deletion(sessionKey, id string) (LifecycleState, string, error) {
	state, fallback, _, err := l.deletionTarget(id)
	if err != nil {
		return LifecycleState{}, "", err
	}
	id = strings.TrimSpace(id)
	var current *conversation.Session
	for _, sess := range state.Sessions {
		if sess != nil && sess.Key == sessionKey {
			current = sess
			break
		}
	}
	if id == l.Selection.ResolveSession(current) {
		return LifecycleState{}, "", &DeletionBlockedError{WorkspaceID: id, Reason: "不能删除当前 workspace，请先切换到其他 workspace"}
	}
	for _, sess := range state.Sessions {
		if sess != nil && ReferencesWorkspace(sess, id) && SwitchBlockedReason(sess, false) != "" {
			return LifecycleState{}, "", &DeletionBlockedError{WorkspaceID: id, Reason: fmt.Sprintf("workspace %q 仍有运行中或待处理的任务，无法删除", id)}
		}
	}
	var referencingBindings []*routing.AgentBinding
	for _, binding := range state.Bindings {
		if binding != nil && strings.TrimSpace(binding.WorkspaceID) == id {
			referencingBindings = append(referencingBindings, binding)
		}
	}
	if len(referencingBindings) > 0 {
		return LifecycleState{}, "", &DeletionBlockedError{
			WorkspaceID: id,
			Reason:      formatGroupBindingBlockedReason(l.Frontend, id, referencingBindings),
		}
	}
	return state, fallback, nil
}

func formatGroupBindingBlockedReason(currentFrontend identity.FrontendID, workspaceID string, bindings []*routing.AgentBinding) string {
	current := strings.TrimSpace(string(currentFrontend))
	foreign := false
	frontendSet := map[string]struct{}{}
	chatSet := map[string]struct{}{}
	for _, b := range bindings {
		if b == nil {
			continue
		}
		fid := strings.TrimSpace(b.FrontendID)
		if fid != "" {
			frontendSet[fid] = struct{}{}
			if current != "" && fid != current {
				foreign = true
			}
		}
		if cid := strings.TrimSpace(b.ChatID); cid != "" {
			chatSet[cid] = struct{}{}
		}
	}
	frontends := sortedKeys(frontendSet)
	chats := sortedKeys(chatSet)
	chatSummary := ""
	if len(chats) > 0 {
		if len(chats) <= 3 {
			chatSummary = strings.Join(chats, ", ")
		} else {
			chatSummary = strings.Join(chats[:3], ", ") + fmt.Sprintf(" 等 %d 个群", len(chats))
		}
	}
	if !foreign {
		if chatSummary != "" {
			return fmt.Sprintf("workspace %q 仍被 %d 个群里的当前 Bot 工作区配置使用（%s），请先在对应群聊中用 /workspace use 切换，或使用 /workspace delete --force %s 强制删除", workspaceID, len(bindings), chatSummary, workspaceID)
		}
		return fmt.Sprintf("workspace %q 仍被 %d 个群里的当前 Bot 工作区配置使用，请先在对应群聊中用 /workspace use 切换，或使用 /workspace delete --force %s 强制删除", workspaceID, len(bindings), workspaceID)
	}
	botSummary := strings.Join(frontends, ", ")
	if chatSummary != "" {
		return fmt.Sprintf("workspace %q 仍被 %d 个群绑定使用（Bot: %s；群: %s），请先在对应群聊中切换工作区，或使用 /workspace delete --force %s 强制删除", workspaceID, len(bindings), botSummary, chatSummary, workspaceID)
	}
	return fmt.Sprintf("workspace %q 仍被 %d 个群绑定使用（Bot: %s），请先在对应群聊中切换工作区，或使用 /workspace delete --force %s 强制删除", workspaceID, len(bindings), botSummary, workspaceID)
}

func sortedKeys(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (l Lifecycle) Delete(sessionKey, id string) (LifecycleEffects, error) {
	state, fallback, err := l.deletion(sessionKey, id)
	if err != nil {
		return LifecycleEffects{}, err
	}
	return l.commitDeletion(state, id, fallback)
}

// ForceDelete removes a workspace configuration even when group bindings,
// running sessions, or the current selection still reference it. Every
// reference is detached in the same atomic commit: group bindings return to
// onboarding, sessions and profiles move to the fallback workspace, and thread
// lineage pointing at the removed workspace is cleared. The directory on disk
// is never touched.
func (l Lifecycle) ForceDelete(sessionKey, id string) (LifecycleEffects, error) {
	state, fallback, _, err := l.deletionTarget(id)
	if err != nil {
		return LifecycleEffects{}, err
	}
	return l.commitDeletion(state, id, fallback)
}

func (l Lifecycle) commitDeletion(state LifecycleState, id, fallback string) (LifecycleEffects, error) {
	id = strings.TrimSpace(id)
	change := LifecycleChange{Expected: state, DeleteWorkspace: id, FallbackWorkspace: fallback}
	effects := LifecycleEffects{}
	detachedChatSet := map[string]struct{}{}
	currentFrontend := strings.TrimSpace(string(l.Frontend))
	for _, binding := range state.Bindings {
		if binding == nil || strings.TrimSpace(binding.WorkspaceID) != id {
			continue
		}
		candidate := *binding
		candidate.WorkspaceID = ""
		candidate.Status = "pending"
		candidate.PendingMessage = nil
		candidate.PendingMessages = nil
		change.Bindings = append(change.Bindings, &candidate)
		if chatID := strings.TrimSpace(candidate.ChatID); chatID != "" {
			fid := strings.TrimSpace(candidate.FrontendID)
			if currentFrontend == "" || fid == "" || fid == currentFrontend {
				detachedChatSet[chatID] = struct{}{}
			}
		}
	}
	effects.DetachedGroupChats = sortedKeys(detachedChatSet)
	for _, sess := range state.Sessions {
		if sess == nil {
			continue
		}
		refs := ReferencesWorkspace(sess, id)
		hasRecent := hasWorkspaceID(sess.RecentWorkspaceIDs, id)
		if !refs && !hasRecent {
			continue
		}
		candidate := conversation.CloneSession(sess)
		if refs {
			if strings.TrimSpace(candidate.WorkspaceID) == id {
				if isGroupSession(candidate) {
					// Detached group bindings return to onboarding, so group
					// sessions must not silently point at the fallback workspace.
					conversation.SwitchSessionWorkspace(candidate, "")
				} else {
					conversation.SwitchSessionWorkspace(candidate, fallback)
				}
			}
			// A force delete can reach a session with work still running, where
			// SwitchSessionWorkspace preserves the live thread context. Force
			// cleanup wins: no reference to the removed workspace may survive.
			if strings.TrimSpace(candidate.ActiveThreadWorkspaceID) == id {
				conversation.ClearThreadContext(candidate)
			}
			for backend, thread := range candidate.BackendThreads {
				if strings.TrimSpace(thread.WorkspaceID) == id {
					conversation.ClearBackendThread(candidate, backend)
				}
			}
			effects.ClearLiveThreads = append(effects.ClearLiveThreads, candidate.Key)
		}
		candidate.RecentWorkspaceIDs = withoutWorkspaceID(candidate.RecentWorkspaceIDs, id)
		change.Sessions = append(change.Sessions, candidate)
	}
	for _, profile := range state.Profiles {
		if profile != nil && strings.TrimSpace(profile.WorkspaceID) == id {
			candidate := *profile
			candidate.WorkspaceID = fallback
			change.Profiles = append(change.Profiles, &candidate)
		}
	}
	if err := l.Repository.Commit(change); err != nil {
		return LifecycleEffects{}, err
	}
	return effects, nil
}

func isGroupSession(sess *conversation.Session) bool {
	if sess == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(sess.ChatType), "group") || strings.TrimSpace(sess.BindingID) != "" {
		return true
	}
	_, chatType, _, _, _ := identity.ParseSessionKey(sess.Key)
	return strings.EqualFold(strings.TrimSpace(chatType), "group")
}

func hasWorkspaceID(values []string, id string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == id {
			return true
		}
	}
	return false
}

func withoutWorkspaceID(values []string, id string) []string {
	if len(values) == 0 {
		return values
	}
	out := values[:0]
	for _, value := range values {
		if strings.TrimSpace(value) != id {
			out = append(out, value)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func ReferencesWorkspace(sess *conversation.Session, id string) bool {
	if SessionReferencesWorkspace(sess, id) {
		return true
	}
	if sess != nil {
		for _, thread := range sess.BackendThreads {
			if strings.TrimSpace(thread.WorkspaceID) == strings.TrimSpace(id) {
				return true
			}
		}
	}
	return false
}

// BindingCandidate validates a delayed binding effect against current state.
// A callback may already have been followed by another switch or new input.
func (l Lifecycle) BindingCandidate(sessionKey, workspaceID string) (*conversation.Session, *domain.Workspace, error) {
	if l.Repository == nil || l.Configuration.Repository == nil {
		return nil, nil, fmt.Errorf("workspace lifecycle repository is nil")
	}
	for _, sess := range l.Repository.State().Sessions {
		if sess == nil || sess.Key != sessionKey {
			continue
		}
		if SwitchBlockedReason(sess, false) != "" || strings.TrimSpace(sess.WorkspaceID) != strings.TrimSpace(workspaceID) {
			return nil, nil, nil
		}
		if strings.TrimSpace(sess.ActiveThreadID) != "" && strings.TrimSpace(sess.ActiveThreadWorkspaceID) == strings.TrimSpace(workspaceID) {
			return nil, nil, nil
		}
		ws, err := l.Configuration.Repository.Get(workspaceID)
		if err != nil || ws == nil {
			return nil, nil, err
		}
		return conversation.CloneSession(sess), ws, nil
	}
	return nil, nil, nil
}
