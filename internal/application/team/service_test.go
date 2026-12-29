package team

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	domainteam "feidex/internal/domain/team"
)

type memRepo struct {
	snaps   map[string]*domainteam.ChatSnapshot
	outputs map[string]string
}

func newMemRepo() *memRepo {
	return &memRepo{
		snaps:   map[string]*domainteam.ChatSnapshot{},
		outputs: map[string]string{},
	}
}

func (r *memRepo) Load(chatID string) (*domainteam.ChatSnapshot, error) {
	if s := r.snaps[chatID]; s != nil {
		return domainteam.CloneSnapshot(s), nil
	}
	return &domainteam.ChatSnapshot{}, nil
}

func (r *memRepo) Save(chatID string, snap *domainteam.ChatSnapshot) error {
	r.snaps[chatID] = domainteam.CloneSnapshot(snap)
	return nil
}

func (r *memRepo) ListChatIDs() ([]string, error) {
	ids := make([]string, 0, len(r.snaps))
	for id := range r.snaps {
		ids = append(ids, id)
	}
	return ids, nil
}

func (r *memRepo) SaveFullOutput(chatID, taskID string, round int, text string) (string, error) {
	path := fmt.Sprintf("/data/teams/%s/outputs/%s-r%d.md", chatID, taskID, round)
	r.outputs[path] = text
	return path, nil
}

type fakeRegistry struct {
	mu             sync.Mutex
	frontends      map[string]FrontendInfo
	primaryLead    string
	workerReqs     []WorkerTaskEnqueueRequest
	callbacks      []LeadCallbackRequest
	leadApprovals  []LeadApprovalRequest
	decisions      []WorkerApprovalDecisionRequest
	escalated      []string
	cancelledTasks []string
	progressLines  []string
	interrupted    []string
	roundLimits    []string
	refreshedMCP   []string
	applyResult    *WorkerApprovalDecisionResult
	applyErr       error
	enqueueAppErr  error
}

func (f *fakeRegistry) escalatedSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.escalated...)
}

func (f *fakeRegistry) ListForChat(string) []FrontendInfo {
	out := make([]FrontendInfo, 0, len(f.frontends))
	for _, info := range f.frontends {
		out = append(out, info)
	}
	return out
}
func (f *fakeRegistry) LookupForChat(_, id string) (FrontendInfo, bool) {
	info, ok := f.frontends[id]
	return info, ok
}
func (f *fakeRegistry) LookupByOpenID(_, openID string) (FrontendInfo, bool) {
	for _, info := range f.frontends {
		if info.BotOpenID == openID {
			return info, true
		}
	}
	return FrontendInfo{}, false
}
func (f *fakeRegistry) SetGroupPrimary(_, leadID string) error {
	f.primaryLead = leadID
	return nil
}
func (f *fakeRegistry) EnqueueWorkerTask(_ context.Context, req WorkerTaskEnqueueRequest) (WorkerTaskEnqueueResult, error) {
	f.workerReqs = append(f.workerReqs, req)
	return WorkerTaskEnqueueResult{
		SessionKey:      "feishu:frontend:" + req.WorkerFrontendID + ":chat:" + req.ChatID,
		SubmissionID:    fmt.Sprintf("sub-%d", len(f.workerReqs)),
		AnchorMessageID: fmt.Sprintf("anchor-%d", len(f.workerReqs)),
	}, nil
}
func (f *fakeRegistry) EnqueueLeadCallback(_ context.Context, req LeadCallbackRequest) error {
	f.callbacks = append(f.callbacks, req)
	return nil
}
func (f *fakeRegistry) EnqueueLeadApproval(_ context.Context, req LeadApprovalRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enqueueAppErr != nil {
		return f.enqueueAppErr
	}
	f.leadApprovals = append(f.leadApprovals, req)
	return nil
}
func (f *fakeRegistry) ApplyWorkerApprovalDecision(_ context.Context, req WorkerApprovalDecisionRequest) (WorkerApprovalDecisionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decisions = append(f.decisions, req)
	if f.applyErr != nil {
		return WorkerApprovalDecisionResult{}, f.applyErr
	}
	if f.applyResult != nil {
		return *f.applyResult, nil
	}
	return WorkerApprovalDecisionResult{Applied: true}, nil
}
func (f *fakeRegistry) EscalatePendingApproval(_ context.Context, _, requestID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.escalated = append(f.escalated, requestID)
	return nil
}
func (f *fakeRegistry) CancelWorkerPendingApprovals(_ context.Context, _, _, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelledTasks = append(f.cancelledTasks, taskID)
	return nil
}
func (f *fakeRegistry) UpdateWorkerApprovalProgress(_ context.Context, _, _, _, _, line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.progressLines = append(f.progressLines, line)
}
func (f *fakeRegistry) InterruptWorkerTask(_ context.Context, _, _, taskID, _ string) error {
	f.interrupted = append(f.interrupted, taskID)
	return nil
}
func (f *fakeRegistry) NotifyRoundLimit(_ context.Context, _, _ string, task *domainteam.Task) {
	f.roundLimits = append(f.roundLimits, task.ID)
}
func (f *fakeRegistry) RefreshLeadMCP(_ context.Context, id, _ string) {
	f.refreshedMCP = append(f.refreshedMCP, id)
}
func (f *fakeRegistry) ScheduleAnnouncementRefresh(string) {}

type fakeGit struct {
	heads []string
	idx   int
	diff  *GitDiffSummary
}

func (g *fakeGit) HeadSHA(context.Context, string) string {
	if g != nil && len(g.heads) > 0 {
		i := g.idx
		if i >= len(g.heads) {
			i = len(g.heads) - 1
		}
		g.idx++
		return g.heads[i]
	}
	return "abc123"
}
func (g *fakeGit) DiffSummary(context.Context, string, string) GitDiffSummary {
	if g != nil && g.diff != nil {
		return *g.diff
	}
	return GitDiffSummary{
		IsGit:          true,
		StatusShort:    "M a.go",
		DiffStat:       "a.go | 2 +-",
		InlineDiff:     "diff --git a/a.go b/a.go\n+return 2",
		DiffTotalLines: 2,
	}
}

func TestDispatchVerifyRedispatchCompleteAndGuards(t *testing.T) {
	repo := newMemRepo()
	reg := &fakeRegistry{
		frontends: map[string]FrontendInfo{
			"agy": {FrontendID: "agy", BotOpenID: "ou_agy", DisplayName: "AGY", Backend: "agy", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
			"dsh": {FrontendID: "dsh", BotOpenID: "ou_dsh", DisplayName: "DSH", Backend: "dsh", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
		},
	}
	svc := NewService(repo, reg, &fakeGit{}, nil)
	now := int64(1000)
	svc.now = func() time.Time { return time.Unix(now, 0) }

	ctx := context.Background()
	tm, err := svc.StartTeamByOpenIDs(ctx, "oc_1", "ou_agy", []string{"ou_dsh"})
	if err != nil {
		t.Fatalf("StartTeamByOpenIDs() error = %v", err)
	}
	if reg.primaryLead != "agy" || tm.LeadFrontendID != "agy" {
		t.Fatalf("expected agy as lead/primary, got team=%+v primary=%q", tm, reg.primaryLead)
	}

	// Lead context injects once per (thread, configVersion), then skips on same turn.
	p1 := svc.LeadPromptPrefix("oc_1", "agy", "sess-agy", "thr-1", true)
	if !strings.Contains(p1, "<feidex-team-context>") || !strings.Contains(p1, "team_dispatch") {
		t.Fatalf("unexpected lead prompt prefix: %q", p1)
	}
	if !strings.Contains(p1, "严禁信任 Worker 自述") || !strings.Contains(p1, "严禁新建 task_id 绕过限制") {
		t.Fatalf("lead prompt missing zero-trust or round-limit rules: %q", p1)
	}
	if p2 := svc.LeadPromptPrefix("oc_1", "agy", "sess-agy", "thr-1", true); p2 != "" {
		t.Fatalf("expected cached empty prefix, got %q", p2)
	}
	svc.MarkSessionCompacted("sess-agy")
	if p3 := svc.LeadPromptPrefix("oc_1", "agy", "sess-agy", "thr-1", true); p3 == "" {
		t.Fatal("expected lead prompt reinjection after compaction")
	}

	// Round 1 dispatch
	d1, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_1", CallerFrontendID: "agy", To: "dsh",
		Title: "impl feature", Instruction: "do work", SourceTriggerMessageID: "om_human",
	})
	if err != nil {
		t.Fatalf("Dispatch(r1) error = %v", err)
	}
	if d1.TaskID != "T-1" || d1.Round != 1 || d1.Status != string(domainteam.TaskRunning) {
		t.Fatalf("unexpected dispatch response: %+v", d1)
	}

	// AutoRetry suppressed completion must NOT wake lead.
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_1", FrontendID: "dsh", TaskID: "T-1", Round: 1,
		Status: "failed", FinalText: "transient error", AutoRetrySuppressed: true, NowUnix: 1010,
	})
	if len(reg.callbacks) != 0 {
		t.Fatalf("expected no callback during auto retry, got %d", len(reg.callbacks))
	}

	// Real completion with long text truncates summary and saves full output.
	longText := strings.Repeat("x", domainteam.MaxTaskSummaryRunes+100)
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_1", FrontendID: "dsh", TaskID: "T-1", Round: 1,
		Status: "completed", FinalText: longText, NowUnix: 1020,
	})
	if len(reg.callbacks) != 1 {
		t.Fatalf("callbacks = %d, want 1", len(reg.callbacks))
	}
	if !strings.Contains(reg.callbacks[0].PacketText, "M a.go") || !strings.Contains(reg.callbacks[0].PacketText, "outputs/T-1-r1.md") || !strings.Contains(reg.callbacks[0].PacketText, "+return 2") || !strings.Contains(reg.callbacks[0].PacketText, "严禁轻信 Worker 自述") {
		t.Fatalf("verification packet missing diff/output path/zero-trust rule:\n%s", reg.callbacks[0].PacketText)
	}
	if len(repo.outputs["/data/teams/oc_1/outputs/T-1-r1.md"]) != len(longText) {
		t.Fatal("full output not saved intact")
	}

	// Round 2 & 3, then round 4 hits limit (default MaxRounds = 3).
	for round := 2; round <= 3; round++ {
		if _, err := svc.Dispatch(ctx, DispatchRequest{
			ChatID: "oc_1", CallerFrontendID: "agy", To: "dsh",
			TaskID: "T-1", Instruction: fmt.Sprintf("fix round %d", round),
		}); err != nil {
			t.Fatalf("Dispatch(r%d) error = %v", round, err)
		}
		if round == 2 {
			svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
				ChatID: "oc_1", FrontendID: "dsh", TaskID: "T-1", Round: 2,
				Status: "completed", FinalText: "r2 done", NowUnix: 1030,
			})
		}
	}
	// Human /stop on round 3 cancels task and does NOT wake lead.
	callbacksBeforeStop := len(reg.callbacks)
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_1", FrontendID: "dsh", TaskID: "T-1", Round: 3,
		Status: "interrupted", NowUnix: 1040,
	})
	if len(reg.callbacks) != callbacksBeforeStop {
		t.Fatal("human /stop must not trigger lead callback")
	}
	status, err := svc.Status("oc_1", "agy", "T-1")
	if err != nil || status.Task.Status != domainteam.TaskCancelledByHuman {
		t.Fatalf("status after /stop = %+v, err=%v", status.Task, err)
	}

	// Round limit enforced on redispatch.
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_1", CallerFrontendID: "agy", To: "dsh",
		TaskID: "T-1", Instruction: "round 4",
	}); !errors.Is(err, domainteam.ErrRoundLimitExceeded) {
		t.Fatalf("expected ErrRoundLimitExceeded, got %v", err)
	}
	if len(reg.roundLimits) != 1 || reg.roundLimits[0] != "T-1" {
		t.Fatalf("expected round limit notification, got %v", reg.roundLimits)
	}
}

func TestLeadPromptPrefixIncludesCLISocket(t *testing.T) {
	repo := newMemRepo()
	reg := &fakeRegistry{
		frontends: map[string]FrontendInfo{
			"dsh": {FrontendID: "dsh", BotOpenID: "ou_dsh", DisplayName: "DSH", Backend: "dsh", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
			"agy": {FrontendID: "agy", BotOpenID: "ou_agy", DisplayName: "AGY", Backend: "agy", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
		},
	}
	svc := NewService(repo, reg, &fakeGit{}, nil)
	svc.SetCLIConfig("/opt/feidex/feidex-linux-amd64", "/var/lib/feidex/team.sock")
	if _, err := svc.StartTeamByOpenIDs(context.Background(), "oc_cli", "ou_dsh", []string{"ou_agy"}); err != nil {
		t.Fatal(err)
	}
	prefix := svc.LeadPromptPrefix("oc_cli", "dsh", "sess-dsh", "thr-dsh", false)
	if !strings.Contains(prefix, "/opt/feidex/feidex-linux-amd64 team --socket /var/lib/feidex/team.sock --scope ") {
		t.Fatalf("expected absolute CLI binary and --socket in prefix, got:\n%s", prefix)
	}
}

func TestVerificationPacketRoundLimitAndAntiCircumvention(t *testing.T) {
	repo := newMemRepo()
	reg := &fakeRegistry{
		frontends: map[string]FrontendInfo{
			"agy": {FrontendID: "agy", BotOpenID: "ou_agy", DisplayName: "AGY", Backend: "agy", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
			"dsh": {FrontendID: "dsh", BotOpenID: "ou_dsh", DisplayName: "DSH", Backend: "dsh", WorkspaceID: "ws", WorkspaceCwd: "/repo"},
		},
	}
	git := &fakeGit{
		heads: []string{"head-round-1", "head-round-2", "head-round-3"},
		diff: &GitDiffSummary{
			IsGit:          true,
			StatusShort:    "M calc/calc.go",
			DiffStat:       "calc/calc.go | 5 +++++",
			InlineDiff:     "diff --git a/calc/calc.go b/calc/calc.go\n+func Sub(a, b int) int { return a - b }",
			DiffTruncated:  true,
			DiffTotalLines: 180,
		},
	}
	svc := NewService(repo, reg, git, nil)
	ctx := context.Background()
	if _, err := svc.StartTeamByOpenIDs(ctx, "oc_guard", "ou_agy", []string{"ou_dsh"}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_guard", CallerFrontendID: "agy", To: "dsh",
		Title: "add Sub", Instruction: "implement Sub", AcceptanceCriteria: "Sub handles negatives and tests pass",
		SourceTriggerMessageID: "om_req_1",
	}); err != nil {
		t.Fatal(err)
	}
	// Rounds 1 & 2 complete; round 2 preserves BaseGitHead from round 1.
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_guard", FrontendID: "dsh", TaskID: "T-1", Round: 1,
		Status: "completed", FinalText: "r1", NowUnix: 10,
	})
	if !strings.Contains(reg.callbacks[0].PacketText, "Title: add Sub") ||
		!strings.Contains(reg.callbacks[0].PacketText, "Sub handles negatives and tests pass") ||
		!strings.Contains(reg.callbacks[0].PacketText, "git diff head-round-1 -- <file>") ||
		!strings.Contains(reg.callbacks[0].PacketText, "180 行") {
		t.Fatalf("packet missing acceptance/inline-diff/truncation notice:\n%s", reg.callbacks[0].PacketText)
	}
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_guard", CallerFrontendID: "agy", To: "dsh",
		TaskID: "T-1", Instruction: "fix edge case",
	}); err != nil {
		t.Fatal(err)
	}
	st, err := svc.Status("oc_guard", "agy", "T-1")
	if err != nil || st.Task.BaseGitHead != "head-round-1" {
		t.Fatalf("expected BaseGitHead preserved as head-round-1, got %+v err=%v", st.Task, err)
	}
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_guard", FrontendID: "dsh", TaskID: "T-1", Round: 2,
		Status: "completed", FinalText: "r2", NowUnix: 20,
	})
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_guard", CallerFrontendID: "agy", To: "dsh",
		TaskID: "T-1", Instruction: "third try",
	}); err != nil {
		t.Fatal(err)
	}
	// Round 3 completes with failure -> auto-paused for human intervention & notified immediately.
	svc.ObserveTurnCompleted(ctx, TurnCompletedInput{
		ChatID: "oc_guard", FrontendID: "dsh", TaskID: "T-1", Round: 3,
		Status: "failed", FinalText: "still failing", LastError: "tests failed on negative input", NowUnix: 30,
	})
	st, err = svc.Status("oc_guard", "agy", "T-1")
	if err != nil || st.Task.Status != domainteam.TaskPausedRoundLimit || st.Task.PauseReason != "tests failed on negative input" {
		t.Fatalf("expected round-3 failure paused with reason, got %+v err=%v", st.Task, err)
	}
	if len(reg.roundLimits) != 1 || reg.roundLimits[0] != "T-1" {
		t.Fatalf("expected round-limit notification on round-3 failure, got %v", reg.roundLimits)
	}
	if !strings.Contains(reg.callbacks[2].PacketText, "严禁再次派单或新建 task_id 绕过限制") {
		t.Fatalf("expected paused round-limit guidance in callback:\n%s", reg.callbacks[2].PacketText)
	}
	// Anti-circumvention: new task on same SourceTriggerMessageID is rejected.
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_guard", CallerFrontendID: "agy", To: "dsh",
		Title: "sneaky retry", Instruction: "try again", SourceTriggerMessageID: "om_req_1",
	}); !errors.Is(err, domainteam.ErrRoundLimitExceeded) {
		t.Fatalf("expected anti-circumvention ErrRoundLimitExceeded, got %v", err)
	}
	// Distinct SourceTriggerMessageID is allowed.
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_guard", CallerFrontendID: "agy", To: "dsh",
		Title: "new human request", Instruction: "separate work", SourceTriggerMessageID: "om_req_2",
	}); err != nil {
		t.Fatalf("expected distinct request allowed, got %v", err)
	}
}
