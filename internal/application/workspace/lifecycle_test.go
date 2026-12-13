package workspace

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"feidex/internal/domain/conversation"
	"feidex/internal/domain/routing"
	domain "feidex/internal/domain/workspace"
)

type lifecycleRepositoryStub struct {
	state   LifecycleState
	failure error
	changes []LifecycleChange
}

func (r *lifecycleRepositoryStub) State() LifecycleState { return r.state }
func (r *lifecycleRepositoryStub) Commit(change LifecycleChange) error {
	r.changes = append(r.changes, change)
	return r.failure
}

func TestLifecycleSwitchAdmissionUsesLatestSession(t *testing.T) {
	for _, kind := range []string{"turn", "queue", "staged", "compacting", "starting"} {
		t.Run(kind, func(t *testing.T) {
			current := &conversation.Session{Key: "session", WorkspaceID: "default"}
			switch kind {
			case "turn":
				current.ActiveTurnID = "turn"
			case "queue":
				current.Queue = []string{"queued"}
			case "staged":
				current.StagedImages = []conversation.SessionStagedImage{{}}
			case "compacting":
				current.Status = conversation.SessionStatusCompacting.String()
			case "starting":
				current.Status = conversation.SessionStatusTurnStarting.String()
			}
			repo := &lifecycleRepositoryStub{state: LifecycleState{Sessions: []*conversation.Session{current}}}
			l := Lifecycle{Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{"alt": {ID: "alt"}}}}}
			if _, err := l.Switch(SwitchRequest{Session: &conversation.Session{Key: "session"}, WorkspaceID: "alt"}); err == nil {
				t.Fatal("stale idle snapshot bypassed admission")
			}
			if len(repo.changes) != 0 {
				t.Fatal("blocked switch committed state")
			}
		})
	}
}

func TestLifecycleDeleteGuardsCurrentMissingAndLastWorkspace(t *testing.T) {
	repo := &lifecycleRepositoryStub{state: LifecycleState{Sessions: []*conversation.Session{{Key: "session", WorkspaceID: "default"}}}}
	config := &configurationRepositoryStub{workspaces: map[string]domain.Workspace{"default": {ID: "default"}, "alt": {ID: "alt"}}}
	l := Lifecycle{Repository: repo, Configuration: ConfigurationService{Repository: config}}
	for _, id := range []string{"default", "missing", ""} {
		if _, err := l.Delete("session", id); err == nil {
			t.Fatalf("deletion accepted %q", id)
		}
	}
	delete(config.workspaces, "default")
	if _, err := l.Delete("session", "alt"); err == nil || !strings.Contains(err.Error(), "至少保留") {
		t.Fatalf("last workspace: %v", err)
	}
	if len(repo.changes) != 0 {
		t.Fatal("rejected deletion committed state")
	}
}

func TestCreateAndSwitchKeepsCreatedDefinitionOnCommitFailure(t *testing.T) {
	repo := &lifecycleRepositoryStub{failure: errors.New("disk failure")}
	config := &configurationRepositoryStub{workspaces: map[string]domain.Workspace{"default": {ID: "default"}}}
	l := Lifecycle{Repository: repo, Configuration: ConfigurationService{Repository: config}}
	effects, err := l.CreateAndSwitch(SwitchRequest{Session: &conversation.Session{Key: "session", WorkspaceID: "default"}}, domain.Workspace{ID: "new"})
	if err == nil || !reflect.DeepEqual(effects, LifecycleEffects{}) {
		t.Fatalf("effects = %+v, error = %v", effects, err)
	}
	if _, ok := config.workspaces["new"]; !ok {
		t.Fatal("created definition lost, clone cannot retry switch")
	}
}

func TestGroupBindingSelectionPreservesActiveConversationAndUnbindRequiresIdle(t *testing.T) {
	current := &conversation.Session{Key: "session", WorkspaceID: "default", ActiveThreadID: "old-thread", ActiveTurnID: "turn", Queue: []string{"queued"}}
	binding := &routing.AgentBinding{ID: "binding", FrontendID: "bot-a", WorkspaceID: "default", Status: "active"}
	repo := &lifecycleRepositoryStub{state: LifecycleState{Sessions: []*conversation.Session{current}, Bindings: []*routing.AgentBinding{binding}}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{"alt": {ID: "alt"}}}}}
	effects, err := l.Switch(SwitchRequest{Session: current, Binding: binding, WorkspaceID: "alt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(effects.ClearLiveThreads) != 0 || effects.Session != nil || len(repo.changes[0].Sessions) != 0 || effects.Binding.WorkspaceID != "alt" {
		t.Fatalf("binding overwrote conversation: %+v", effects)
	}
	if _, err := l.Switch(SwitchRequest{Session: current, Binding: binding, Unbind: true}); err == nil {
		t.Fatal("active unbind accepted")
	}
}

func TestUnbindRemovedBotGroupKeepsBusySessionButDetachesBinding(t *testing.T) {
	current := &conversation.Session{Key: "session", WorkspaceID: "default", ActiveThreadID: "thread", ActiveTurnID: "turn"}
	binding := &routing.AgentBinding{ID: "binding", FrontendID: "bot-a", WorkspaceID: "default", Status: "active"}
	repo := &lifecycleRepositoryStub{state: LifecycleState{Sessions: []*conversation.Session{current}, Bindings: []*routing.AgentBinding{binding}}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{}}}

	effects, err := l.UnbindRemovedBotGroup(current, binding)
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.changes) != 1 {
		t.Fatalf("commit calls = %d, want 1", len(repo.changes))
	}
	if len(repo.changes[0].Sessions) != 0 || len(effects.ClearLiveThreads) != 0 {
		t.Fatalf("busy removed-bot unbind touched session lineage: changes=%+v effects=%+v", repo.changes[0], effects)
	}
	if effects.Binding == nil || effects.Binding.WorkspaceID != "" || effects.Binding.Status != "pending" {
		t.Fatalf("binding effect = %+v, want pending without workspace", effects.Binding)
	}
}

func TestUnbindRemovedBotGroupUsesFullUnbindWhenIdle(t *testing.T) {
	current := &conversation.Session{Key: "session", WorkspaceID: "default", ActiveThreadID: "thread"}
	binding := &routing.AgentBinding{ID: "binding", FrontendID: "bot-a", WorkspaceID: "default", Status: "active"}
	repo := &lifecycleRepositoryStub{state: LifecycleState{Sessions: []*conversation.Session{current}, Bindings: []*routing.AgentBinding{binding}}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{}}}

	effects, err := l.UnbindRemovedBotGroup(current, binding)
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.changes) != 1 || len(repo.changes[0].Sessions) != 1 {
		t.Fatalf("idle removed-bot unbind did not clear session: %+v", repo.changes)
	}
	if effects.Session == nil || effects.Session.WorkspaceID != "" || len(effects.ClearLiveThreads) != 1 {
		t.Fatalf("session effect = %+v, want cleared workspace and live thread", effects.Session)
	}
	if effects.Binding == nil || effects.Binding.WorkspaceID != "" || effects.Binding.Status != "pending" {
		t.Fatalf("binding effect = %+v, want pending without workspace", effects.Binding)
	}
}

func TestDeletionReportsForceableBlockersAndImpact(t *testing.T) {
	current := &conversation.Session{Key: "session", WorkspaceID: "drop", ActiveTurnID: "turn"}
	binding := &routing.AgentBinding{ID: "binding", FrontendID: "bot-a", WorkspaceID: "drop", Status: "active"}
	repo := &lifecycleRepositoryStub{state: LifecycleState{
		Sessions: []*conversation.Session{current},
		Bindings: []*routing.AgentBinding{binding},
	}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{
		"drop": {ID: "drop", Name: "Drop", Cwd: "/tmp/drop"},
		"alt":  {ID: "alt"},
	}}}}

	err := l.ValidateDeletion("session", "drop")
	var blocked *DeletionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("ValidateDeletion() error = %v, want DeletionBlockedError", err)
	}
	impact, impactErr := l.DeletionImpact("drop")
	if impactErr != nil {
		t.Fatal(impactErr)
	}
	if impact.GroupBindings != 1 || impact.Sessions != 1 || impact.BusySessions != 1 || impact.FallbackWorkspace != "alt" {
		t.Fatalf("DeletionImpact() = %+v, want one busy session and one binding", impact)
	}
	if len(repo.changes) != 0 {
		t.Fatal("validate/impact mutated state")
	}
}

func TestForceDeleteClearsBindingsBusySessionsAndProfiles(t *testing.T) {
	busy := &conversation.Session{Key: "busy", WorkspaceID: "drop", ActiveTurnID: "turn", ActiveThreadID: "thread", ActiveThreadWorkspaceID: "drop", RecentWorkspaceIDs: []string{"drop", "alt"}}
	threadOnly := &conversation.Session{Key: "thread-only", WorkspaceID: "alt", ActiveThreadID: "thread-2", ActiveThreadWorkspaceID: "drop"}
	bindingA := &routing.AgentBinding{ID: "binding-a", FrontendID: "bot-a", ChatID: "chat-a", WorkspaceID: "drop", Status: "active"}
	bindingB := &routing.AgentBinding{ID: "binding-b", FrontendID: "bot-b", ChatID: "chat-b", WorkspaceID: "drop", Status: "active"}
	profile := &routing.BotProfile{ID: "profile", WorkspaceID: "drop"}
	repo := &lifecycleRepositoryStub{state: LifecycleState{
		Sessions: []*conversation.Session{busy, threadOnly},
		Bindings: []*routing.AgentBinding{bindingA, bindingB},
		Profiles: []*routing.BotProfile{profile},
	}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{
		"drop": {ID: "drop", Cwd: "/tmp/drop"},
		"alt":  {ID: "alt"},
	}}}}

	effects, err := l.ForceDelete("busy", "drop")
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.changes) != 1 {
		t.Fatalf("commit calls = %d, want 1", len(repo.changes))
	}
	change := repo.changes[0]
	if change.DeleteWorkspace != "drop" || change.FallbackWorkspace != "alt" {
		t.Fatalf("deletion change = %+v", change)
	}
	if len(change.Bindings) != 2 {
		t.Fatalf("cleared bindings = %d, want 2", len(change.Bindings))
	}
	for _, candidate := range change.Bindings {
		if candidate.WorkspaceID != "" || candidate.Status != "pending" {
			t.Fatalf("binding after force delete = %+v, want pending without workspace", candidate)
		}
	}
	if len(change.Profiles) != 1 || change.Profiles[0].WorkspaceID != "alt" {
		t.Fatalf("profiles after force delete = %+v, want fallback", change.Profiles)
	}
	cleared := map[string]*conversation.Session{}
	for _, candidate := range change.Sessions {
		cleared[candidate.Key] = candidate
	}
	if candidate := cleared["busy"]; candidate == nil || candidate.WorkspaceID != "alt" || candidate.ActiveThreadWorkspaceID != "" || candidate.ActiveThreadID != "" {
		t.Fatalf("busy session after force delete = %+v, want fallback and cleared thread", candidate)
	} else if len(candidate.RecentWorkspaceIDs) != 1 || candidate.RecentWorkspaceIDs[0] != "alt" {
		t.Fatalf("recent workspaces after force delete = %v, want drop removed", candidate.RecentWorkspaceIDs)
	}
	if candidate := cleared["thread-only"]; candidate == nil || candidate.ActiveThreadWorkspaceID != "" {
		t.Fatalf("thread-only session after force delete = %+v, want cleared thread", candidate)
	}
	if len(effects.ClearLiveThreads) != 2 {
		t.Fatalf("clear live threads = %v, want both sessions", effects.ClearLiveThreads)
	}
}

func TestForceDeleteStillRequiresAnotherWorkspace(t *testing.T) {
	repo := &lifecycleRepositoryStub{state: LifecycleState{}}
	l := Lifecycle{Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{
		"only": {ID: "only"},
	}}}}
	if _, err := l.ForceDelete("session", "only"); err == nil {
		t.Fatal("force delete removed the last workspace")
	}
	if len(repo.changes) != 0 {
		t.Fatal("rejected force delete committed state")
	}
}

func TestForceDeleteClearsGroupSessionWorkspaceAndStaleRecentIDs(t *testing.T) {
	groupSess := &conversation.Session{
		Key:                     "feishu:frontend:bot-a:chat:chat-g",
		ChatType:                "group",
		ChatID:                  "chat-g",
		BindingID:               "binding-a",
		WorkspaceID:             "drop",
		ActiveThreadID:          "thread-g",
		ActiveThreadWorkspaceID: "drop",
		RecentWorkspaceIDs:      []string{"drop", "alt"},
	}
	privateSess := &conversation.Session{
		Key:                "feishu:frontend:bot-a:p2p:chat-p",
		ChatType:           "p2p",
		ChatID:             "chat-p",
		WorkspaceID:        "drop",
		RecentWorkspaceIDs: []string{"drop", "alt"},
	}
	recentOnlySess := &conversation.Session{
		Key:                "feishu:frontend:bot-a:p2p:chat-recent",
		ChatType:           "p2p",
		ChatID:             "chat-recent",
		WorkspaceID:        "alt",
		RecentWorkspaceIDs: []string{"alt", "drop"},
	}
	bindingA := &routing.AgentBinding{
		ID: "binding-a", FrontendID: "bot-a", ChatType: "group", ChatID: "chat-g",
		WorkspaceID: "drop", Status: "active",
		PendingMessages: []*routing.AgentBindingPendingMessage{{MessageID: "om-old"}},
	}
	bindingB := &routing.AgentBinding{
		ID: "binding-b", FrontendID: "bot-b", ChatType: "group", ChatID: "chat-other",
		WorkspaceID: "drop", Status: "active",
	}
	repo := &lifecycleRepositoryStub{state: LifecycleState{
		Sessions: []*conversation.Session{groupSess, privateSess, recentOnlySess},
		Bindings: []*routing.AgentBinding{bindingA, bindingB},
	}}
	l := Lifecycle{Frontend: "bot-a", Repository: repo, Configuration: ConfigurationService{Repository: &configurationRepositoryStub{workspaces: map[string]domain.Workspace{
		"drop": {ID: "drop", Cwd: "/tmp/drop"},
		"alt":  {ID: "alt"},
	}}}}

	// Foreign group binding blocker should mention the involved frontends and --force.
	err := l.ValidateDeletion("feishu:frontend:bot-a:p2p:chat-recent", "drop")
	var blocked *DeletionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("ValidateDeletion() error = %v, want DeletionBlockedError", err)
	}
	if !strings.Contains(blocked.Reason, "bot-b") || !strings.Contains(blocked.Reason, "--force drop") {
		t.Fatalf("blocked reason = %q, want bot-b and --force hint", blocked.Reason)
	}

	impact, err := l.DeletionImpact("drop")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(impact.BindingFrontends, []string{"bot-a", "bot-b"}) {
		t.Fatalf("impact.BindingFrontends = %v, want [bot-a bot-b]", impact.BindingFrontends)
	}
	// recentOnlySess must not inflate affected session count.
	if impact.Sessions != 2 {
		t.Fatalf("impact.Sessions = %d, want 2", impact.Sessions)
	}

	effects, err := l.ForceDelete("feishu:frontend:bot-a:p2p:chat-recent", "drop")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(effects.DetachedGroupChats, []string{"chat-g"}) {
		t.Fatalf("effects.DetachedGroupChats = %v, want [chat-g]", effects.DetachedGroupChats)
	}
	// Only sessions referencing drop get live thread cleared (not recentOnlySess).
	if len(effects.ClearLiveThreads) != 2 {
		t.Fatalf("effects.ClearLiveThreads = %v, want 2", effects.ClearLiveThreads)
	}

	change := repo.changes[0]
	byKey := map[string]*conversation.Session{}
	for _, s := range change.Sessions {
		byKey[s.Key] = s
	}
	if got := byKey[groupSess.Key]; got == nil || got.WorkspaceID != "" || got.ActiveThreadID != "" || !reflect.DeepEqual(got.RecentWorkspaceIDs, []string{"alt"}) {
		t.Fatalf("group session after force delete = %+v, want empty workspace and cleared thread/recent", got)
	}
	if got := byKey[privateSess.Key]; got == nil || got.WorkspaceID != "alt" || !reflect.DeepEqual(got.RecentWorkspaceIDs, []string{"alt"}) {
		t.Fatalf("private session after force delete = %+v, want fallback workspace", got)
	}
	if got := byKey[recentOnlySess.Key]; got == nil || got.WorkspaceID != "alt" || !reflect.DeepEqual(got.RecentWorkspaceIDs, []string{"alt"}) {
		t.Fatalf("recent-only session after force delete = %+v, want stale drop removed from RecentWorkspaceIDs", got)
	}
	for _, b := range change.Bindings {
		if b.WorkspaceID != "" || b.Status != "pending" || len(b.PendingMessages) != 0 || b.PendingMessage != nil {
			t.Fatalf("binding after force delete = %+v, want cleared workspace and pending queue", b)
		}
	}
}

type flakyConflictLifecycleRepo struct {
	state            LifecycleState
	conflictsLeft    int
	commitCalls      int
	committedChanges []LifecycleChange
}

func (r *flakyConflictLifecycleRepo) State() LifecycleState { return r.state }
func (r *flakyConflictLifecycleRepo) Commit(change LifecycleChange) error {
	r.commitCalls++
	if r.conflictsLeft > 0 {
		r.conflictsLeft--
		return ErrStateConflict
	}
	r.committedChanges = append(r.committedChanges, change)
	return nil
}

type stubGroupBindings struct {
	bindings []*routing.AgentBinding
}

func (s stubGroupBindings) AgentBindingsForChat(string, string) []*routing.AgentBinding {
	return s.bindings
}

type stubGroupSessions struct {
	sessions map[string]*conversation.Session
}

func (s stubGroupSessions) Session(key string) *conversation.Session { return s.sessions[key] }

func TestUnbindRemovedBotRetriesOnConflictAndClearsPendingOnboarding(t *testing.T) {
	binding := &routing.AgentBinding{
		ID: "binding-1", FrontendID: "bot-a", ChatType: "group", ChatID: "chat-1",
		WorkspaceID: "", Status: "pending",
		PendingMessage:  &routing.AgentBindingPendingMessage{MessageID: "om-1"},
		PendingMessages: []*routing.AgentBindingPendingMessage{{MessageID: "om-1"}},
	}
	repo := &flakyConflictLifecycleRepo{
		state:         LifecycleState{Bindings: []*routing.AgentBinding{binding}},
		conflictsLeft: 2,
	}
	lifecycle := &Lifecycle{
		Frontend:      "bot-a",
		Repository:    repo,
		Configuration: ConfigurationService{Repository: &configurationRepositoryStub{}},
	}
	svc := GroupService{
		Frontend:   "bot-a",
		Repository: stubGroupSessions{},
		Bindings:   stubGroupBindings{bindings: []*routing.AgentBinding{binding}},
		Creation:   &CreationService{Lifecycle: lifecycle},
	}
	if err := svc.UnbindRemovedBot("chat-1"); err != nil {
		t.Fatalf("UnbindRemovedBot() error = %v, want retry success", err)
	}
	if repo.commitCalls != 3 {
		t.Fatalf("commit calls = %d, want 3 (2 conflicts + 1 success)", repo.commitCalls)
	}
	if len(repo.committedChanges) != 1 || len(repo.committedChanges[0].Bindings) != 1 {
		t.Fatalf("committed changes = %+v", repo.committedChanges)
	}
	got := repo.committedChanges[0].Bindings[0]
	if got.PendingMessage != nil || len(got.PendingMessages) != 0 {
		t.Fatalf("binding pending messages not cleared: %+v", got)
	}
}
