package feishuapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"feidex/internal/adapter/backend/interactionreply"
	appapproval "feidex/internal/adapter/feishu/approval"
	"feidex/internal/adapter/feishu/serverrequest"
	"feidex/internal/adapter/teamhub"
	teamapp "feidex/internal/application/team"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	domaininteraction "feidex/internal/domain/interaction"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/dshrpc"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

type spyDSHReplyClient struct {
	mu        sync.Mutex
	approvals []struct {
		id      string
		outcome string
	}
	userInputs []string
	cancels    []string
}

func (s *spyDSHReplyClient) ResolveApproval(requestID, outcome string) error {
	s.mu.Lock()
	s.approvals = append(s.approvals, struct {
		id      string
		outcome string
	}{id: requestID, outcome: outcome})
	s.mu.Unlock()
	return nil
}

func (s *spyDSHReplyClient) ResolveUserInput(requestID string, _ []dshrpc.AskUserQuestionAnswerItem) error {
	s.mu.Lock()
	s.userInputs = append(s.userInputs, requestID)
	s.mu.Unlock()
	return nil
}

func (s *spyDSHReplyClient) CancelPending(requestID, _ string) error {
	s.mu.Lock()
	s.cancels = append(s.cancels, requestID)
	s.mu.Unlock()
	return nil
}

func (s *spyDSHReplyClient) approvalCount(reqID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.approvals {
		if a.id == reqID {
			n++
		}
	}
	return n
}

func (s *spyDSHReplyClient) cancelCount(reqID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, id := range s.cancels {
		if id == reqID {
			n++
		}
	}
	return n
}

type spyCodexReplyClient struct {
	mu      sync.Mutex
	replies []json.RawMessage
}

func (s *spyCodexReplyClient) Reply(id json.RawMessage, _ any) error {
	s.mu.Lock()
	s.replies = append(s.replies, append([]byte(nil), id...))
	s.mu.Unlock()
	return nil
}

func (s *spyCodexReplyClient) ReplyError(json.RawMessage, int, string) error { return nil }

func (s *spyCodexReplyClient) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.replies)
}

type teamApprovalFixture struct {
	tmp         string
	wsDir       string
	outsideDir  string
	chatID      string
	leadSessKey string
	workSessKey string
	hub         *teamhub.Hub
	leadApp     *Frontend
	workerApp   *Frontend
	leadFF      *fakeFeishuClient
	workerFF    *fakeFeishuClient
	leadMCP     *feidexMCPService
	workerDSH   *spyDSHReplyClient
	workerCodex *spyCodexReplyClient
	pending     PendingCardDeliveryService
	workerSub   *domainsubmission.Submission
}

func newTeamApprovalFixture(t *testing.T, workerBackend string) *teamApprovalFixture {
	t.Helper()
	tmp := t.TempDir()
	wsDir := t.TempDir()
	outsideDir := t.TempDir()
	store, err := state.Open(filepath.Join(tmp, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	hub := teamhub.NewHub(tmp)
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Stop(ctx) })

	makeCfg := func(backend string) *config.Config {
		cfg := config.Default()
		cfg.DataDir = tmp
		cfg.Feishu.Backend = backend
		cfg.Feishu.Quiet = config.QuietModeProgress
		cfg.Workspaces = []config.Workspace{{ID: "ws-shared", Name: "Shared", Cwd: wsDir, ApprovalPolicy: "on-request", SandboxMode: "workspace-write"}}
		return cfg
	}

	leadFF := &fakeFeishuClient{botOpenID: "ou_agy", botName: "AGY"}
	workerFF := &fakeFeishuClient{botOpenID: "ou_wrk", botName: "WRK"}
	leadApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendAGY), store: store, frontendID: "bot-agy", feishu: leadFF, asyncRunner: func(func()) {}})
	workerApp := prepareTestApp(&Frontend{cfg: makeCfg(workerBackend), store: store, frontendID: "bot-wrk", feishu: workerFF, asyncRunner: func(func()) {}})

	workerDSH := &spyDSHReplyClient{}
	workerCodex := &spyCodexReplyClient{}
	workerApp.bindings.ServerRequests.AdapterForPending = func(p *state.PendingRequest) serverrequest.BackendAdapter {
		if workerBackend == domainbackend.BackendCodex {
			return interactionreply.NewCodexAdapter(workerCodex, domainbackend.BackendCodex)
		}
		return interactionreply.NewDSHAdapter(workerDSH, domainbackend.BackendDSH)
	}

	leadApp.bindings.Team = NewTeamService(hub, leadApp.FrontendID(), func() string { return domainbackend.BackendAGY }, leadApp.Feishu(), leadApp.Config(), leadApp.ConfigMu(), *leadApp.runtimeOwner.EffectRunner, leadApp.Context, NewTeamStateAdapter(leadApp.State()))
	workerApp.bindings.Team = NewTeamService(hub, workerApp.FrontendID(), func() string { return workerBackend }, workerApp.Feishu(), workerApp.Config(), workerApp.ConfigMu(), *workerApp.runtimeOwner.EffectRunner, workerApp.Context, NewTeamStateAdapter(workerApp.State()))
	leadApp.bindings.PendingReplies.OnClosed = func(id, reason string) { leadApp.bindings.Team.NotifyApprovalClosed(id, reason) }
	workerApp.bindings.PendingReplies.OnClosed = func(id, reason string) { workerApp.bindings.Team.NotifyApprovalClosed(id, reason) }

	leadApp.bindings.Team.RegisterWithHub(TeamRegisterInputs{
		Primary:          leadApp.bindings.Primary,
		Submissions:      leadApp.bindings.Submissions,
		SubmissionLookup: leadApp.bindings.SubmissionLookup,
		ServerRequests:   leadApp.bindings.ServerRequests,
		PendingReplies:   leadApp.bindings.PendingReplies,
		TurnPresentation: leadApp.bindings.TurnPresentation,
		SessionActors:    leadApp.runtimeOwner.SessionActors,
		Lifecycle:        &leadApp.runtimeOwner.Lifecycle,
		AsyncRunner:      leadApp.asyncRunner,
	})
	workerApp.bindings.Team.RegisterWithHub(TeamRegisterInputs{
		Primary:          workerApp.bindings.Primary,
		Submissions:      workerApp.bindings.Submissions,
		SubmissionLookup: workerApp.bindings.SubmissionLookup,
		ServerRequests:   workerApp.bindings.ServerRequests,
		PendingReplies:   workerApp.bindings.PendingReplies,
		TurnPresentation: workerApp.bindings.TurnPresentation,
		SessionActors:    workerApp.runtimeOwner.SessionActors,
		Lifecycle:        &workerApp.runtimeOwner.Lifecycle,
		AsyncRunner:      workerApp.asyncRunner,
	})

	chatID := "oc_team_approval"
	leadSessKey := identity.CanonicalSessionKey("bot-agy", "feishu:chat:"+chatID)
	workSessKey := identity.CanonicalSessionKey("bot-wrk", "feishu:chat:"+chatID)
	for _, pair := range []struct {
		app *Frontend
		id  string
		sk  string
	}{{leadApp, "bot-agy", leadSessKey}, {workerApp, "bot-wrk", workSessKey}} {
		if err := pair.app.State().SaveAgentBinding(&state.AgentBinding{
			ID: defaultBindingID(pair.id, "group", chatID), FrontendID: pair.id, ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", Status: state.AgentBindingStatusActive.String(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := pair.app.State().SaveSession(&conversation.Session{
			Key: pair.sk, ChatID: chatID, ChatType: "group", WorkspaceID: "ws-shared",
			RootMessageID: "om_root", Status: conversation.SessionStatusIdle.String(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := hub.Service.StartTeamByOpenIDs(ctx, chatID, "ou_agy", []string{"ou_wrk"}); err != nil {
		t.Fatal(err)
	}
	leadMCP, err := BuildMCP(MCPPorts(MCPPortInputs{
		AttachmentSender: leadApp.feishu, StateProvider: leadApp.State(),
		TurnItems: leadApp.bindings.TurnItems, SubmissionLookup: leadApp.bindings.SubmissionLookup,
		TeamTools: leadApp.bindings.Team.MCPTools(),
	}))
	if err != nil {
		t.Fatal(err)
	}

	pending := NewPendingCardDeliveryService(PendingCardDeliveryInputs{
		Interactions:    workerApp.bindings.InteractionDelivery,
		Lifecycle:       &workerApp.runtimeOwner.Lifecycle,
		Frontend:        identity.FrontendID(workerApp.FrontendID()),
		Deduper:         workerApp.runtimeOwner.EffectDeduper,
		Turns:           workerApp.bindings.TurnPresentation,
		Runner:          *workerApp.runtimeOwner.EffectRunner,
		Ready:           true,
		ResolveMediator: func() PendingInteractionMediator { return workerApp.bindings.Team },
	})

	dispRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"team_dispatch","arguments":{"to":"wrk","title":"approval test","instruction":"do work","preapprove_scopes":["run_tests","workspace_edit"]}}}`)
	if dispRec.Code != http.StatusOK || strings.Contains(dispRec.Body.String(), `"isError":true`) {
		t.Fatalf("dispatch failed: %s", dispRec.Body.String())
	}
	subID, err := workerApp.State().DequeueSubmission(workSessKey)
	if err != nil || subID == "" {
		t.Fatalf("dequeue worker sub failed: id=%q err=%v", subID, err)
	}
	if err := workerApp.State().MarkSubmissionRunning(subID, "thr-w", "turn-w"); err != nil {
		t.Fatal(err)
	}
	workerApp.runtimeOwner.TurnBindings.BindTurnSubmission("thr-w", "turn-w", workSessKey, subID)
	workerSub := workerApp.State().Submission(subID)
	workerSub.ThreadID = "thr-w"
	workerSub.TurnID = "turn-w"
	workerApp.bindings.TurnPresentation.NoteTurnStarted(workSessKey, workerSub)

	return &teamApprovalFixture{
		tmp: tmp, wsDir: wsDir, outsideDir: outsideDir, chatID: chatID,
		leadSessKey: leadSessKey, workSessKey: workSessKey, hub: hub,
		leadApp: leadApp, workerApp: workerApp, leadFF: leadFF, workerFF: workerFF,
		leadMCP: leadMCP, workerDSH: workerDSH, workerCodex: workerCodex,
		pending: pending, workerSub: workerSub,
	}
}

func (f *teamApprovalFixture) deliver(t *testing.T, reqID, backend, kind, waitingStatus string, payloadJSON string) error {
	t.Helper()
	card := f.workerFF.SimpleStatusCard("需要审批", "orange", "审批内容 "+reqID, []feishu.Button{
		{Text: "允许", Type: "primary", Value: map[string]any{"action": "approval.command.accept", "request_id": reqID}},
	})
	return f.pending.Deliver(anchorForSubmission(f.workerSub), card, pendingCardDelivery{
		requestKey:      reqID,
		requestIDStored: fmt.Sprintf("%q", reqID),
		backend:         backend,
		kind:            kind,
		sessionKey:      f.workSessKey,
		threadID:        "thr-w",
		turnID:          "turn-w",
		itemID:          reqID,
		ownerUserID:     "user-1",
		payloadJSON:     payloadJSON,
		waitingStatus:   waitingStatus,
		linkKind:        "approval_card",
	})
}

func TestTeamApprovalRedlinesLevel0AndPriorityQueue(t *testing.T) {
	f := newTeamApprovalFixture(t, domainbackend.BackendDSH)

	// 1) Redlines must go directly to Feishu human card even with broad preapprove_scopes.
	redlineCases := []struct {
		id      string
		kind    string
		payload string
	}{
		{"red-perm", "permissions", appapproval.RequestPayload{Body: "grant"}.MarshalJSONText()},
		{"red-elicit", "mcp_elicitation_url", `{"message":"oauth","url":"https://example.com"}`},
		{"red-secret", "tool_request_user_input", `{"questions":[{"id":"q1","question":"API key?","isSecret":true}]}`},
		{"red-outside", "file", appapproval.RequestPayload{Request: map[string]any{"changes": []any{map[string]any{"path": filepath.Join(f.outsideDir, "x.go"), "kind": "modify"}}}}.MarshalJSONText()},
		{"red-cmd", "command", appapproval.RequestPayload{Request: map[string]any{"command": "git reset --hard HEAD"}}.MarshalJSONText()},
	}
	for _, tc := range redlineCases {
		if err := f.deliver(t, tc.id, domainbackend.BackendDSH, tc.kind, domainsubmission.SubmissionStatusWaitingApproval.String(), tc.payload); err != nil {
			t.Fatalf("redline %s deliver error = %v", tc.id, err)
		}
		p := f.workerApp.State().Pending(tc.id)
		if p == nil || p.FeishuMsgID == "" {
			t.Fatalf("redline %s must send human Feishu card immediately, got %+v", tc.id, p)
		}
	}
	if len(f.leadApp.State().Session(f.leadSessKey).Queue) != 0 {
		t.Fatal("redlines must not enqueue Lead approval requests")
	}

	// 2) Level 0 allowlist auto-approves with 0 Lead wakeups.
	if err := f.deliver(t, "auto-test", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "go test ./..."}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	if err := f.deliver(t, "auto-edit", domainbackend.BackendDSH, "file", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"changes": []any{map[string]any{"path": filepath.Join(f.wsDir, "a.go"), "kind": "edit"}}}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	if f.workerDSH.approvalCount("auto-test") != 1 || f.workerDSH.approvalCount("auto-edit") != 1 {
		t.Fatalf("expected Level 0 auto-allow to reply once for both requests")
	}
	if len(f.leadApp.State().Session(f.leadSessKey).Queue) != 0 {
		t.Fatal("Level 0 auto-allow must not wake Lead")
	}

	// 3) Seed a queued team_callback on Lead, then send a gray-area approval and a chained command.
	cbSub := &domainsubmission.Submission{
		SessionKey: f.leadSessKey, WorkspaceID: "ws-shared", ChatID: f.chatID,
		Kind: "team_callback", TeamTaskID: "T-1", InputText: "callback",
		Status: domainsubmission.SubmissionStatusQueued.String(),
	}
	cbID, err := f.leadApp.bindings.Submissions.EnqueueTeamSubmission(cbSub)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deliver(t, "gray-1", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "golangci-lint run ./..."}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	if err := f.deliver(t, "gray-chain", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "go test ./... && git status"}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	q := f.leadApp.State().Session(f.leadSessKey).Queue
	if len(q) != 3 || q[2] != cbID {
		t.Fatalf("expected urgent team_approval submissions ahead of team_callback %s, got queue=%v", cbID, q)
	}
	if f.workerApp.State().Pending("gray-1").FeishuMsgID != "" {
		t.Fatal("Level 1 gray-area approval must defer Feishu card")
	}

	// 4) Lead decides allow_for_task on gray-1 -> replies allowed-once, adds DynamicRules, updates progress card.
	decRec := performMCPHTTPRequest(t, f.leadMCP.handler, f.leadMCP.token, f.leadSessKey,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"team_approval_decide","arguments":{"request_id":"gray-1","decision":"allow_for_task","reason":"safe linter"}}}`)
	if decRec.Code != http.StatusOK || strings.Contains(decRec.Body.String(), `"isError":true`) || !strings.Contains(decRec.Body.String(), `"applied":true`) {
		t.Fatalf("team_approval_decide(allow_for_task) failed: %s", decRec.Body.String())
	}
	if f.workerDSH.approvalCount("gray-1") != 1 {
		t.Fatal("expected gray-1 replied once to DSH")
	}
	// Repeat matching command must now auto-allow at Level 0 (0 new Lead submissions).
	qLen := len(f.leadApp.State().Session(f.leadSessKey).Queue)
	if err := f.deliver(t, "gray-1-repeat", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "golangci-lint run ./internal/..."}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	if f.workerDSH.approvalCount("gray-1-repeat") != 1 || len(f.leadApp.State().Session(f.leadSessKey).Queue) != qLen {
		t.Fatal("expected DynamicRules to auto-allow matching command with 0 Lead wakeups")
	}

	// 5) Worker user input answered by Lead via team_approval_decide.
	userInputPayload := `{"questions":[{"id":"q1","question":"Which format?","options":[{"label":"JSON"},{"label":"YAML"}]}]}`
	if err := f.deliver(t, "ui-1", domainbackend.BackendDSH, "tool_request_user_input", domainsubmission.SubmissionStatusWaitingUserInput.String(), userInputPayload); err != nil {
		t.Fatal(err)
	}
	uiDec := performMCPHTTPRequest(t, f.leadMCP.handler, f.leadMCP.token, f.leadSessKey,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"team_approval_decide","arguments":{"request_id":"ui-1","decision":"allow_once","answers":{"q1":["JSON"]}}}}`)
	if uiDec.Code != http.StatusOK || strings.Contains(uiDec.Body.String(), `"isError":true`) || !strings.Contains(uiDec.Body.String(), `"applied":true`) {
		t.Fatalf("user input decide failed: %s", uiDec.Body.String())
	}
	if len(f.workerDSH.userInputs) != 1 || f.workerDSH.userInputs[0] != "ui-1" {
		t.Fatalf("expected user input ui-1 answered via DSH, got %v", f.workerDSH.userInputs)
	}

	// 6) Escalate gray-chain preserves PendingRequest identity and original ExpiresAt.
	before := f.workerApp.State().Pending("gray-chain")
	escRec := performMCPHTTPRequest(t, f.leadMCP.handler, f.leadMCP.token, f.leadSessKey,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"team_approval_decide","arguments":{"request_id":"gray-chain","decision":"escalate","reason":"needs human check"}}}`)
	if escRec.Code != http.StatusOK || strings.Contains(escRec.Body.String(), `"isError":true`) {
		t.Fatalf("escalate failed: %s", escRec.Body.String())
	}
	after := f.workerApp.State().Pending("gray-chain")
	if after == nil || after.FeishuMsgID == "" || after.CreatedAt != before.CreatedAt || after.ExpiresAt != before.ExpiresAt {
		t.Fatalf("escalation must send card preserving identity: before=%+v after=%+v", before, after)
	}

	// 7) team_complete clears DynamicRules.
	f.hub.Service.ObserveTurnCompleted(context.Background(), teamapp.TurnCompletedInput{
		ChatID: f.chatID, FrontendID: "bot-wrk", TaskID: "T-1", Round: 1, Status: "completed", FinalText: "done",
	})
	if _, err := f.hub.Service.Complete(context.Background(), f.chatID, "bot-agy", "T-1", 0, "ok"); err != nil {
		t.Fatal(err)
	}
	snap, err := f.hub.Service.GetSnapshot(f.chatID)
	if err != nil || len(snap.Tasks[0].DynamicRules) != 0 {
		t.Fatalf("expected DynamicRules cleared on complete, got %+v err=%v", snap.Tasks[0].DynamicRules, err)
	}
}

func TestTeamApprovalConcurrentCASAndCancel(t *testing.T) {
	f := newTeamApprovalFixture(t, domainbackend.BackendDSH)
	if err := f.deliver(t, "race-1", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "custom-tool run"}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		_, _ = f.hub.Service.DecideApproval(context.Background(), teamapp.ApprovalDecideRequest{
			ChatID: f.chatID, CallerFrontendID: "bot-agy", RequestID: "race-1", Decision: "allow_once",
		})
	}()
	go func() {
		defer wg.Done()
		_, _ = f.workerApp.bindings.ServerRequests.CompleteApprovalAction(&feishu.CardAction{
			UserID:      "user-1",
			ActionValue: map[string]any{"request_id": "race-1"},
		}, "approval.command.accept")
	}()
	go func() {
		defer wg.Done()
		f.hub.Service.HandleApprovalTimeout("race-1")
	}()
	wg.Wait()

	if got := f.workerDSH.approvalCount("race-1"); got > 1 {
		t.Fatalf("expected at most 1 backend reply under race, got %d", got)
	}

	// Verify Pause escalates waiting approval and Cancel cancels open pending requests.
	if err := f.deliver(t, "cancel-1", domainbackend.BackendDSH, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "custom-cancel"}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Service.Cancel(context.Background(), f.chatID, "bot-agy", "T-1", "abort"); err != nil {
		t.Fatal(err)
	}
	if f.workerDSH.cancelCount("cancel-1") != 1 {
		t.Fatalf("expected cancel-1 cancelled on Worker before interrupt, got %d", f.workerDSH.cancelCount("cancel-1"))
	}
}

func TestTeamApprovalCodexWaitsForServerRequestResolved(t *testing.T) {
	f := newTeamApprovalFixture(t, domainbackend.BackendCodex)
	if err := f.deliver(t, "codex-cmd-1", domainbackend.BackendCodex, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "custom-codex-cmd"}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	res, err := f.hub.Service.DecideApproval(context.Background(), teamapp.ApprovalDecideRequest{
		ChatID: f.chatID, CallerFrontendID: "bot-agy", RequestID: "codex-cmd-1", Decision: "allow_once",
	})
	if err != nil || !res.Applied {
		t.Fatalf("DecideApproval(codex-cmd-1) = (%+v, %v)", res, err)
	}
	if f.workerCodex.count() != 1 {
		t.Fatalf("expected 1 Codex reply, got %d", f.workerCodex.count())
	}
	// SM-09 invariant: reply only advances to replied; submission stays waiting_approval.
	if p := f.workerApp.State().Pending("codex-cmd-1"); p == nil || p.Status != "replied" {
		t.Fatalf("expected Codex pending status=replied before serverRequest/resolved, got %+v", p)
	}
	if sub := f.workerApp.State().Submission(f.workerSub.ID); sub == nil || sub.Status != domainsubmission.SubmissionStatusWaitingApproval.String() {
		t.Fatalf("expected Codex submission still waiting_approval, got %+v", sub)
	}

	// Only serverRequest/resolved advances to resolved and resumes submission.
	resolved := f.workerApp.bindings.PendingReplies.Resolve("codex-cmd-1")
	if resolved == nil || resolved.Status != "resolved" {
		t.Fatalf("expected resolved status after serverRequest/resolved, got %+v", resolved)
	}
	f.workerApp.bindings.PendingReplies.Resume(resolved)
	if sub := f.workerApp.State().Submission(f.workerSub.ID); sub == nil || sub.Status != domainsubmission.SubmissionStatusRunning.String() {
		t.Fatalf("expected Codex submission resumed to running, got %+v", sub)
	}

	// Also verify pause escalates a waiting Level 1 approval to a Level 2 card preserving ExpiresAt.
	if err := f.deliver(t, "codex-pause-1", domainbackend.BackendCodex, "command", domainsubmission.SubmissionStatusWaitingApproval.String(),
		appapproval.RequestPayload{Request: map[string]any{"command": "custom-pause-cmd"}}.MarshalJSONText()); err != nil {
		t.Fatal(err)
	}
	before := f.workerApp.State().Pending("codex-pause-1")
	if _, err := f.hub.Service.Pause(f.chatID); err != nil {
		t.Fatal(err)
	}
	after := f.workerApp.State().Pending("codex-pause-1")
	if after == nil || after.FeishuMsgID == "" || after.ExpiresAt != before.ExpiresAt || domaininteraction.IsPendingRequestOpen(after.Status) == false {
		t.Fatalf("expected codex-pause-1 escalated cleanly on Pause: before=%+v after=%+v", before, after)
	}
}
