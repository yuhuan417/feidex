package team

import (
	"fmt"
	"strings"
	"unicode"
)

func NormalizeHandle(preferred, fallback string, used map[string]bool) string {
	base := sanitizeHandle(preferred)
	if base == "" {
		base = sanitizeHandle(fallback)
	}
	if base == "" {
		base = "agent"
	}
	candidate := base
	for i := 2; used[candidate]; i++ {
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
	if used != nil {
		used[candidate] = true
	}
	return candidate
}

func sanitizeHandle(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		switch {
		case unicode.IsLetter(r) && r < 128, unicode.IsDigit(r), r == '_':
			b.WriteRune(r)
			lastDash = false
		case r == '-', r == ' ', r == '.', r == '/':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func ParseMemberRole(raw string) (MemberRole, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(RoleLead):
		return RoleLead, nil
	case string(RoleWorker):
		return RoleWorker, nil
	default:
		return "", ErrInvalidRole
	}
}

func ParseApprovalPolicy(raw string) (ApprovalPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ApprovalPolicyLead):
		return ApprovalPolicyLead, nil
	case string(ApprovalPolicyHuman):
		return ApprovalPolicyHuman, nil
	default:
		return "", ErrInvalidApprovalPolicy
	}
}

func NewTeam(chatID string, lead Member, workers []Member, now int64) (*Team, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, fmt.Errorf("%w: empty chat id", ErrInvalidTeam)
	}
	lead.FrontendID = strings.TrimSpace(lead.FrontendID)
	if lead.FrontendID == "" {
		return nil, fmt.Errorf("%w: empty lead frontend id", ErrInvalidTeam)
	}
	if strings.TrimSpace(lead.WorkspaceID) == "" {
		return nil, fmt.Errorf("%w: lead %s", ErrWorkspaceRequired, lead.FrontendID)
	}
	if len(workers) == 0 {
		return nil, fmt.Errorf("%w: at least one worker is required", ErrInvalidTeam)
	}
	seen := map[string]bool{lead.FrontendID: true}
	usedHandles := map[string]bool{}
	lead.Role = RoleLead
	lead.Handle = NormalizeHandle(lead.Handle, lead.DisplayName, usedHandles)
	if lead.Handle == "agent" && lead.FrontendID != "" {
		delete(usedHandles, "agent")
		lead.Handle = NormalizeHandle(lead.FrontendID, "lead", usedHandles)
	}
	lead.JoinedAt = now
	members := make([]Member, 0, 1+len(workers))
	members = append(members, lead)
	for _, w := range workers {
		w.FrontendID = strings.TrimSpace(w.FrontendID)
		if w.FrontendID == "" {
			return nil, fmt.Errorf("%w: empty worker frontend id", ErrInvalidTeam)
		}
		if seen[w.FrontendID] {
			return nil, fmt.Errorf("%w: duplicate member %s", ErrInvalidTeam, w.FrontendID)
		}
		if strings.TrimSpace(w.WorkspaceID) == "" {
			return nil, fmt.Errorf("%w: worker %s", ErrWorkspaceRequired, w.FrontendID)
		}
		seen[w.FrontendID] = true
		w.Role = RoleWorker
		preferred := w.Handle
		if strings.TrimSpace(preferred) == "" {
			preferred = w.DisplayName
		}
		if sanitizeHandle(preferred) == "" {
			preferred = w.FrontendID
		}
		w.Handle = NormalizeHandle(preferred, w.FrontendID, usedHandles)
		w.JoinedAt = now
		members = append(members, w)
	}
	return &Team{
		ChatID:                 chatID,
		State:                  TeamStateActive,
		LeadFrontendID:         lead.FrontendID,
		Members:                members,
		ApprovalPolicy:         ApprovalPolicyLead,
		MaxRounds:              DefaultMaxRounds,
		LeadApprovalTimeoutSec: DefaultLeadApprovalTimeoutSec,
		ConfigVersion:          1,
		NextTaskSeq:            0,
		CreatedAt:              now,
		UpdatedAt:              now,
	}, nil
}

func (t *Team) MemberByFrontend(frontendID string) (Member, int, bool) {
	if t == nil {
		return Member{}, -1, false
	}
	target := strings.TrimSpace(frontendID)
	for i, m := range t.Members {
		if strings.TrimSpace(m.FrontendID) == target {
			return m, i, true
		}
	}
	return Member{}, -1, false
}

func (t *Team) MemberByHandle(handle string) (Member, int, bool) {
	if t == nil {
		return Member{}, -1, false
	}
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
	for i, m := range t.Members {
		if strings.ToLower(strings.TrimSpace(m.Handle)) == target || strings.ToLower(strings.TrimSpace(m.DisplayName)) == target || strings.TrimSpace(m.FrontendID) == strings.TrimPrefix(strings.TrimSpace(handle), "@") {
			return m, i, true
		}
	}
	return Member{}, -1, false
}

func (t *Team) MemberByOpenID(openID string) (Member, int, bool) {
	if t == nil {
		return Member{}, -1, false
	}
	target := strings.TrimSpace(openID)
	if target == "" {
		return Member{}, -1, false
	}
	for i, m := range t.Members {
		if strings.TrimSpace(m.BotOpenID) == target {
			return m, i, true
		}
	}
	return Member{}, -1, false
}

func (t *Team) AddWorker(worker Member, now int64) (Member, error) {
	if t == nil || t.State == TeamStateDisbanded {
		return Member{}, ErrTeamNotFound
	}
	worker.FrontendID = strings.TrimSpace(worker.FrontendID)
	if worker.FrontendID == "" {
		return Member{}, fmt.Errorf("%w: empty worker frontend id", ErrInvalidTeam)
	}
	if strings.TrimSpace(worker.WorkspaceID) == "" {
		return Member{}, fmt.Errorf("%w: worker %s", ErrWorkspaceRequired, worker.FrontendID)
	}
	if existing, idx, ok := t.MemberByFrontend(worker.FrontendID); ok {
		t.Members[idx].WorkspaceID = strings.TrimSpace(worker.WorkspaceID)
		t.Members[idx].WorkspaceCwd = strings.TrimSpace(worker.WorkspaceCwd)
		if desc := strings.TrimSpace(worker.Description); desc != "" {
			t.Members[idx].Description = desc
		}
		if openID := strings.TrimSpace(worker.BotOpenID); openID != "" {
			t.Members[idx].BotOpenID = openID
		}
		if name := strings.TrimSpace(worker.DisplayName); name != "" {
			t.Members[idx].DisplayName = name
		}
		t.ConfigVersion++
		t.UpdatedAt = now
		_ = existing
		return t.Members[idx], nil
	}
	used := make(map[string]bool, len(t.Members))
	for _, m := range t.Members {
		used[strings.ToLower(strings.TrimSpace(m.Handle))] = true
	}
	preferred := worker.Handle
	if strings.TrimSpace(preferred) == "" {
		preferred = worker.DisplayName
	}
	if sanitizeHandle(preferred) == "" {
		preferred = worker.FrontendID
	}
	worker.Role = RoleWorker
	worker.Handle = NormalizeHandle(preferred, worker.FrontendID, used)
	worker.JoinedAt = now
	t.Members = append(t.Members, worker)
	t.ConfigVersion++
	t.UpdatedAt = now
	return worker, nil
}

func (t *Team) RemoveMember(frontendID string, now int64) (Member, error) {
	if t == nil || t.State == TeamStateDisbanded {
		return Member{}, ErrTeamNotFound
	}
	member, idx, ok := t.MemberByFrontend(frontendID)
	if !ok {
		return Member{}, ErrMemberNotFound
	}
	if member.Role == RoleLead || strings.TrimSpace(t.LeadFrontendID) == strings.TrimSpace(frontendID) {
		return Member{}, ErrLeadCannotLeave
	}
	t.Members = append(t.Members[:idx], t.Members[idx+1:]...)
	t.ConfigVersion++
	t.UpdatedAt = now
	return member, nil
}

func (t *Team) SetRole(frontendID string, role MemberRole, description string, hasRunningTask bool, now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	if role != RoleLead && role != RoleWorker {
		return ErrInvalidRole
	}
	_, idx, ok := t.MemberByFrontend(frontendID)
	if !ok {
		return ErrMemberNotFound
	}
	desc := strings.TrimSpace(description)
	if role == RoleLead {
		if strings.TrimSpace(t.LeadFrontendID) != strings.TrimSpace(frontendID) {
			if hasRunningTask {
				return ErrLeadSwitchBusy
			}
			for i := range t.Members {
				if t.Members[i].Role == RoleLead {
					t.Members[i].Role = RoleWorker
				}
			}
			t.Members[idx].Role = RoleLead
			t.LeadFrontendID = t.Members[idx].FrontendID
		}
		if desc != "" {
			t.Members[idx].Description = desc
		}
		t.ConfigVersion++
		t.UpdatedAt = now
		return nil
	}
	// Demoting the current lead directly is forbidden unless another lead is chosen.
	if strings.TrimSpace(t.LeadFrontendID) == strings.TrimSpace(frontendID) {
		return ErrLeadCannotLeave
	}
	t.Members[idx].Role = RoleWorker
	if desc != "" {
		t.Members[idx].Description = desc
	}
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) SetApprovalPolicy(policy ApprovalPolicy, now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	if policy != ApprovalPolicyLead && policy != ApprovalPolicyHuman {
		return ErrInvalidApprovalPolicy
	}
	t.ApprovalPolicy = policy
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) SetMaxRounds(n int, now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	if n < MinMaxRounds || n > MaxAllowedRounds {
		return ErrInvalidMaxRounds
	}
	t.MaxRounds = n
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) Pause(now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	t.State = TeamStatePaused
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) Resume(now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	t.State = TeamStateActive
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) Disband(now int64) error {
	if t == nil || t.State == TeamStateDisbanded {
		return ErrTeamNotFound
	}
	t.State = TeamStateDisbanded
	t.ConfigVersion++
	t.UpdatedAt = now
	return nil
}

func (t *Team) NextTaskID() string {
	t.NextTaskSeq++
	return fmt.Sprintf("T-%d", t.NextTaskSeq)
}

func NewTask(team *Team, creatorFrontendID, assigneeFrontendID, title, instruction, acceptance string, freshSession bool, preapproveScopes []string, blockedBy []string, sourceTriggerMsgID string, now int64) (*Task, error) {
	if team == nil || team.State == TeamStateDisbanded {
		return nil, ErrTeamNotFound
	}
	title = strings.TrimSpace(title)
	instruction = strings.TrimSpace(instruction)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrInvalidTask)
	}
	if instruction == "" {
		return nil, fmt.Errorf("%w: instruction is required", ErrInvalidTask)
	}
	maxRounds := team.MaxRounds
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}
	id := team.NextTaskID()
	task := &Task{
		ID:                     id,
		Revision:               1,
		ChatID:                 team.ChatID,
		Title:                  title,
		Instruction:            instruction,
		AcceptanceCriteria:     strings.TrimSpace(acceptance),
		CreatorFrontendID:      strings.TrimSpace(creatorFrontendID),
		AssigneeFrontendID:     strings.TrimSpace(assigneeFrontendID),
		Status:                 TaskRunning,
		Round:                  1,
		MaxRounds:              maxRounds,
		FreshSession:           freshSession,
		PreapprovedScopes:      trimUniqueStrings(preapproveScopes),
		BlockedBy:              trimUniqueStrings(blockedBy),
		SourceTriggerMessageID: strings.TrimSpace(sourceTriggerMsgID),
		History: []TaskRoundRecord{{
			Round:       1,
			Instruction: instruction,
			Status:      TaskRunning,
			StartedAt:   now,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	return task, nil
}

func (t *Task) Redispatch(instruction, acceptance string, expectedRev uint64, freshSession bool, preapproveScopes []string, sourceTriggerMsgID string, now int64) error {
	if t == nil {
		return ErrTaskNotFound
	}
	if expectedRev > 0 && t.Revision != expectedRev {
		return fmt.Errorf("%w: got %d, want %d", ErrConflictRevision, expectedRev, t.Revision)
	}
	if t.Status == TaskRunning {
		return ErrTaskBusy
	}
	if t.Status == TaskCompleted {
		return fmt.Errorf("%w: task is already completed", ErrInvalidTransition)
	}
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return fmt.Errorf("%w: instruction is required", ErrInvalidTask)
	}
	if t.MaxRounds <= 0 {
		t.MaxRounds = DefaultMaxRounds
	}
	if t.Round >= t.MaxRounds {
		t.Status = TaskPausedRoundLimit
		t.PauseReason = strings.TrimSpace(instruction)
		t.Revision++
		t.UpdatedAt = now
		return fmt.Errorf("%w: %d/%d", ErrRoundLimitExceeded, t.Round, t.MaxRounds)
	}
	t.Round++
	t.Instruction = instruction
	if acc := strings.TrimSpace(acceptance); acc != "" {
		t.AcceptanceCriteria = acc
	}
	t.FreshSession = freshSession
	if len(preapproveScopes) > 0 {
		t.PreapprovedScopes = trimUniqueStrings(append(t.PreapprovedScopes, preapproveScopes...))
	}
	if src := strings.TrimSpace(sourceTriggerMsgID); src != "" {
		t.SourceTriggerMessageID = src
	}
	t.Status = TaskRunning
	t.WorkerSubmissionID = ""
	t.WorkerAnchorMsgID = ""
	t.History = append(t.History, TaskRoundRecord{
		Round:       t.Round,
		Instruction: instruction,
		Status:      TaskRunning,
		StartedAt:   now,
	})
	t.Revision++
	t.UpdatedAt = now
	return nil
}

func (t *Task) PauseForRoundLimit(reason string, now int64) {
	if t == nil {
		return
	}
	t.Status = TaskPausedRoundLimit
	t.PauseReason = strings.TrimSpace(reason)
	t.Revision++
	t.UpdatedAt = now
}

func (t *Task) ExtendMaxRounds(delta int, now int64) error {
	if t == nil {
		return ErrTaskNotFound
	}
	if delta <= 0 {
		return ErrInvalidMaxRounds
	}
	t.MaxRounds += delta
	if t.Status == TaskPausedRoundLimit {
		t.Status = TaskAwaitingReview
	}
	t.PauseReason = ""
	t.Revision++
	t.UpdatedAt = now
	return nil
}

func (t *Task) ApplyWorkerResult(result TaskResult, now int64) {
	if t == nil {
		return
	}
	result.Round = t.Round
	copied := result
	t.LastResult = &copied
	if result.Status == TaskFailed {
		t.Status = TaskFailed
	} else if result.Status == TaskCancelledByHuman {
		t.Status = TaskCancelledByHuman
		t.DynamicRules = nil
	} else {
		t.Status = TaskAwaitingReview
	}
	if n := len(t.History); n > 0 && t.History[n-1].Round == t.Round {
		t.History[n-1].Status = result.Status
		t.History[n-1].Summary = result.Summary
		t.History[n-1].FinishedAt = now
	}
	t.Revision++
	t.UpdatedAt = now
}

func (t *Task) Complete(expectedRev uint64, summary string, now int64) error {
	if t == nil {
		return ErrTaskNotFound
	}
	if expectedRev > 0 && t.Revision != expectedRev {
		return fmt.Errorf("%w: got %d, want %d", ErrConflictRevision, expectedRev, t.Revision)
	}
	if t.Status == TaskRunning {
		return ErrTaskBusy
	}
	t.Status = TaskCompleted
	t.DynamicRules = nil
	if sum := strings.TrimSpace(summary); sum != "" && t.LastResult != nil {
		t.LastResult.Summary = sum
	}
	t.Revision++
	t.UpdatedAt = now
	return nil
}

func (t *Task) CancelByLead(reason string, now int64) error {
	if t == nil {
		return ErrTaskNotFound
	}
	if t.Status == TaskCompleted {
		return fmt.Errorf("%w: cannot cancel completed task", ErrInvalidTransition)
	}
	t.Status = TaskCancelledByLead
	t.DynamicRules = nil
	if n := len(t.History); n > 0 && t.History[n-1].Round == t.Round && t.History[n-1].FinishedAt == 0 {
		t.History[n-1].Status = TaskCancelledByLead
		t.History[n-1].Summary = strings.TrimSpace(reason)
		t.History[n-1].FinishedAt = now
	}
	t.Revision++
	t.UpdatedAt = now
	return nil
}

func (t *Task) CancelByHuman(reason string, now int64) error {
	if t == nil {
		return ErrTaskNotFound
	}
	if t.Status == TaskCompleted {
		return fmt.Errorf("%w: cannot cancel completed task", ErrInvalidTransition)
	}
	t.Status = TaskCancelledByHuman
	t.DynamicRules = nil
	if n := len(t.History); n > 0 && t.History[n-1].Round == t.Round && t.History[n-1].FinishedAt == 0 {
		t.History[n-1].Status = TaskCancelledByHuman
		t.History[n-1].Summary = strings.TrimSpace(reason)
		t.History[n-1].FinishedAt = now
	}
	t.Revision++
	t.UpdatedAt = now
	return nil
}

func ValidateTaskDAG(tasks []*Task, taskID string, blockedBy []string) error {
	if len(blockedBy) == 0 {
		return nil
	}
	byID := make(map[string]*Task, len(tasks))
	for _, task := range tasks {
		if task != nil {
			byID[task.ID] = task
		}
	}
	for _, dep := range blockedBy {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		if dep == taskID {
			return fmt.Errorf("%w: %s depends on itself", ErrCycleDetected, taskID)
		}
		if _, ok := byID[dep]; !ok {
			return fmt.Errorf("%w: dependency %s not found", ErrTaskNotFound, dep)
		}
	}
	// DFS from each blocker to check if taskID is reachable.
	visited := map[string]bool{}
	var visits func(string) bool
	visits = func(curr string) bool {
		if curr == taskID {
			return true
		}
		if visited[curr] {
			return false
		}
		visited[curr] = true
		node := byID[curr]
		if node == nil {
			return false
		}
		for _, next := range node.BlockedBy {
			if visits(strings.TrimSpace(next)) {
				return true
			}
		}
		return false
	}
	for _, dep := range blockedBy {
		dep = strings.TrimSpace(dep)
		if dep != "" && visits(dep) {
			return fmt.Errorf("%w: %s -> %s", ErrCycleDetected, taskID, dep)
		}
	}
	return nil
}

// RecoverRunningTasksOnRestart marks any in-flight tasks as failed so a restart
// never ghosts or automatically re-dispatches work.
func RecoverRunningTasksOnRestart(snap *ChatSnapshot, now int64) bool {
	if snap == nil {
		return false
	}
	changed := false
	for _, task := range snap.Tasks {
		if task == nil || task.Status != TaskRunning {
			continue
		}
		msg := "process restarted while task was running"
		task.Status = TaskFailed
		task.LastResult = &TaskResult{
			Round:     task.Round,
			Status:    TaskFailed,
			LastError: msg,
		}
		if n := len(task.History); n > 0 && task.History[n-1].Round == task.Round && task.History[n-1].FinishedAt == 0 {
			task.History[n-1].Status = TaskFailed
			task.History[n-1].Summary = msg
			task.History[n-1].FinishedAt = now
		}
		task.Revision++
		task.UpdatedAt = now
		changed = true
	}
	return changed
}

func HasRunningTasks(snap *ChatSnapshot) bool {
	if snap == nil {
		return false
	}
	for _, task := range snap.Tasks {
		if task != nil && task.Status == TaskRunning {
			return true
		}
	}
	return false
}

func CloneTeam(t *Team) *Team {
	if t == nil {
		return nil
	}
	cp := *t
	if len(t.Members) > 0 {
		cp.Members = append([]Member(nil), t.Members...)
	}
	return &cp
}

func CloneTask(t *Task) *Task {
	if t == nil {
		return nil
	}
	cp := *t
	if len(t.PreapprovedScopes) > 0 {
		cp.PreapprovedScopes = append([]string(nil), t.PreapprovedScopes...)
	}
	if len(t.DynamicRules) > 0 {
		cp.DynamicRules = append([]ApprovalRule(nil), t.DynamicRules...)
	}
	if len(t.BlockedBy) > 0 {
		cp.BlockedBy = append([]string(nil), t.BlockedBy...)
	}
	if len(t.History) > 0 {
		cp.History = append([]TaskRoundRecord(nil), t.History...)
	}
	if t.LastResult != nil {
		res := *t.LastResult
		cp.LastResult = &res
	}
	return &cp
}

func CloneSnapshot(s *ChatSnapshot) *ChatSnapshot {
	if s == nil {
		return nil
	}
	cp := &ChatSnapshot{Team: CloneTeam(s.Team)}
	if len(s.Tasks) > 0 {
		cp.Tasks = make([]*Task, 0, len(s.Tasks))
		for _, task := range s.Tasks {
			cp.Tasks = append(cp.Tasks, CloneTask(task))
		}
	}
	if len(s.Audit) > 0 {
		cp.Audit = append([]ApprovalAuditEntry(nil), s.Audit...)
	}
	return cp
}

func trimUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
