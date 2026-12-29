package feishuapp

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"feidex/internal/adapter/feishu/mcpbridge"
	"feidex/internal/adapter/feishu/teamcmd"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/adapter/teamhub"
	"feidex/internal/application"
	teamapp "feidex/internal/application/team"
	"feidex/internal/application/turn"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	domainsubmission "feidex/internal/domain/submission"
	domainteam "feidex/internal/domain/team"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func waitForTeamCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestTeamDualFrontendEndToEndAndMCPTools(t *testing.T) {
	tmp := t.TempDir()
	wsDir := t.TempDir()
	store, err := state.Open(filepath.Join(tmp, "state.json"))
	if err != nil {
		t.Fatalf("state.Open() error = %v", err)
	}
	hub := teamhub.NewHub(tmp)
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start() error = %v", err)
	}
	defer func() { _ = hub.Stop(ctx) }()

	makeCfg := func(backend string) *config.Config {
		cfg := config.Default()
		cfg.DataDir = tmp
		cfg.Feishu.Backend = backend
		cfg.Workspaces = []config.Workspace{{ID: "ws-shared", Name: "Shared", Cwd: wsDir, ApprovalPolicy: "never", SandboxMode: "danger-full-access"}}
		return cfg
	}

	leadFF := &fakeFeishuClient{botOpenID: "ou_agy", botName: "AGY"}
	workerFF := &fakeFeishuClient{botOpenID: "ou_dsh", botName: "DSH"}
	leadApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendAGY), store: store, frontendID: "bot-agy", feishu: leadFF, asyncRunner: func(func()) {}})
	workerApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendDSH), store: store, frontendID: "bot-dsh", feishu: workerFF, asyncRunner: func(func()) {}})

	// Attach shared TeamHub to both frontends.
	leadApp.bindings.Team = NewTeamService(hub, leadApp.FrontendID(), func() string { return domainbackend.BackendAGY }, leadApp.Feishu(), leadApp.Config(), leadApp.ConfigMu(), *leadApp.runtimeOwner.EffectRunner, leadApp.Context, NewTeamStateAdapter(leadApp.State()))
	workerApp.bindings.Team = NewTeamService(hub, workerApp.FrontendID(), func() string { return domainbackend.BackendDSH }, workerApp.Feishu(), workerApp.Config(), workerApp.ConfigMu(), *workerApp.runtimeOwner.EffectRunner, workerApp.Context, NewTeamStateAdapter(workerApp.State()))
	leadApp.bindings.Team.RegisterWithHub(TeamRegisterInputs{
		Primary:       leadApp.bindings.Primary,
		Submissions:   leadApp.bindings.Submissions,
		SessionActors: leadApp.runtimeOwner.SessionActors,
		Lifecycle:     &leadApp.runtimeOwner.Lifecycle,
		AsyncRunner:   leadApp.asyncRunner,
		Announcements: leadApp.runtimeOwner.Announcements,
	})
	workerApp.bindings.Team.RegisterWithHub(TeamRegisterInputs{
		Primary:       workerApp.bindings.Primary,
		Submissions:   workerApp.bindings.Submissions,
		SessionActors: workerApp.runtimeOwner.SessionActors,
		Lifecycle:     &workerApp.runtimeOwner.Lifecycle,
		AsyncRunner:   workerApp.asyncRunner,
		Announcements: workerApp.runtimeOwner.Announcements,
	})
	// Re-wire Turn observer directly on both Turn services so FinishTurn notifies the shared hub.
	leadTurnPorts := TurnPorts(TurnPortInputs{
		Runtime: leadApp.BackendRuntimeDeps(), TurnPresentation: leadApp.bindings.TurnPresentation, Cards: leadApp.bindings.OutboundCards,
		TurnMetadata: leadApp.bindings.TurnMetadata, Continuation: leadApp.bindings.Continuation,
		PendingQueue: leadApp.bindings.PendingQueue, Submissions: leadApp.bindings.Submissions, AutoRetry: leadApp.bindings.AutoRetry,
		SubmissionCleanup: leadApp.bindings.SubmissionCleanup, Compaction: leadApp.bindings.Compaction,
		GoalContinuation: leadApp.bindings.GoalContinuation, AnnouncementQuery: leadApp.bindings.AnnouncementQuery,
		Team: leadApp.bindings.Team, AsyncRunner: leadApp.asyncRunner,
	})
	*leadApp.bindings.Turns = turn.NewService(leadTurnPorts)
	workerTurnPorts := TurnPorts(TurnPortInputs{
		Runtime: workerApp.BackendRuntimeDeps(), TurnPresentation: workerApp.bindings.TurnPresentation, Cards: workerApp.bindings.OutboundCards,
		TurnMetadata: workerApp.bindings.TurnMetadata, Continuation: workerApp.bindings.Continuation,
		PendingQueue: workerApp.bindings.PendingQueue, Submissions: workerApp.bindings.Submissions, AutoRetry: workerApp.bindings.AutoRetry,
		SubmissionCleanup: workerApp.bindings.SubmissionCleanup, Compaction: workerApp.bindings.Compaction,
		GoalContinuation: workerApp.bindings.GoalContinuation, AnnouncementQuery: workerApp.bindings.AnnouncementQuery,
		Team: workerApp.bindings.Team, AsyncRunner: workerApp.asyncRunner,
	})
	*workerApp.bindings.Turns = turn.NewService(workerTurnPorts)

	chatID := "oc_team_e2e"
	leadSessKey := identity.CanonicalSessionKey("bot-agy", "feishu:chat:"+chatID)
	workerSessKey := identity.CanonicalSessionKey("bot-dsh", "feishu:chat:"+chatID)

	// Without workspace binding, /team start must reject explicitly.
	startMsg := &feishu.InboundMessage{
		MessageID: "om_start", ChatID: chatID, ChatType: "group", UserID: "user-1",
		Text: "/team start @AGY @DSH", MentionedOpenIDs: []string{"ou_agy", "ou_dsh"}, MentionedSelf: true, MentionedAny: true,
	}
	if err := leadApp.bindings.Team.CommandTeam(startMsg, []string{"start", "@AGY", "@DSH"}); err == nil {
		t.Fatal("expected /team start to fail when workspace binding is missing")
	}

	// Bind active workspaces for both bots in the group.
	for _, pair := range []struct {
		app *Frontend
		id  string
	}{{leadApp, "bot-agy"}, {workerApp, "bot-dsh"}} {
		if err := pair.app.State().SaveAgentBinding(&state.AgentBinding{
			ID: defaultBindingID(pair.id, "group", chatID), FrontendID: pair.id, ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", Status: state.AgentBindingStatusActive.String(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := pair.app.State().SaveSession(&conversation.Session{
			Key: identity.CanonicalSessionKey(pair.id, "feishu:chat:"+chatID), ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", RootMessageID: "om_human_req", Status: conversation.SessionStatusIdle.String(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Explicit /team start succeeds and aligns GroupPrimary to Lead.
	if err := leadApp.bindings.Team.CommandTeam(startMsg, []string{"start", "@AGY", "@DSH"}); err != nil {
		t.Fatalf("CommandTeam(start) error = %v", err)
	}
	if isPrimary, _ := leadApp.bindings.Primary.IsPrimary("bot-agy", "group", chatID); !isPrimary {
		t.Fatal("lead should be marked primary after /team start")
	}
	if isPrimary, _ := workerApp.bindings.Primary.IsPrimary("bot-dsh", "group", chatID); isPrimary {
		t.Fatal("worker should not be primary after /team start")
	}

	// MCP tools/list: Lead sees 3 + 5 = 8 tools; Worker sees 3 tools.
	leadMCP, err := BuildMCP(MCPPorts(MCPPortInputs{
		AttachmentSender: leadApp.feishu, StateProvider: leadApp.State(),
		TurnItems: leadApp.bindings.TurnItems, SubmissionLookup: leadApp.bindings.SubmissionLookup,
		TeamTools: leadApp.bindings.Team.MCPTools(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	workerMCP, err := BuildMCP(MCPPorts(MCPPortInputs{
		AttachmentSender: workerApp.feishu, StateProvider: workerApp.State(),
		TurnItems: workerApp.bindings.TurnItems, SubmissionLookup: workerApp.bindings.SubmissionLookup,
		TeamTools: workerApp.bindings.Team.MCPTools(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	countTools := func(svc *feidexMCPService, sessKey string) int {
		t.Helper()
		rec := performMCPHTTPRequest(t, svc.handler, svc.token, sessKey, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("tools/list status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Result struct {
				Tools []mcpbridge.ToolDefinition `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return len(payload.Result.Tools)
	}
	if got := countTools(leadMCP, leadSessKey); got != 9 {
		t.Fatalf("lead MCP tool count = %d, want 9", got)
	}
	if got := countTools(workerMCP, workerSessKey); got != 3 {
		t.Fatalf("worker MCP tool count = %d, want 3", got)
	}

	// Lead dispatches a task via MCP tool.
	dispRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"team_dispatch","arguments":{"to":"dsh","title":"implement fix","instruction":"update retry logic"}}}`)
	if dispRec.Code != http.StatusOK || strings.Contains(dispRec.Body.String(), `"isError":true`) {
		t.Fatalf("team_dispatch failed: code=%d body=%s", dispRec.Code, dispRec.Body.String())
	}

	// Worker should have sent a visible anchor card in Feishu and queued a team_task submission.
	waitForTeamCondition(t, 2*time.Second, "worker anchor card and submission", func() bool {
		return len(workerFF.sendCardsSnapshot()) == 1 && len(workerApp.State().Session(workerSessKey).Queue) == 1
	})
	workerSubID := workerApp.State().Session(workerSessKey).Queue[0]
	workerSub := workerApp.State().Submission(workerSubID)
	if workerSub == nil || workerSub.Kind != "team_task" || workerSub.TeamTaskID != "T-1" {
		t.Fatalf("unexpected worker submission: %+v", workerSub)
	}
	if !strings.Contains(workerSub.InputText, "严禁作弊") || !strings.Contains(workerSub.InputText, "如实汇报") {
		t.Fatalf("expected anti-cheating discipline in worker prompt, got:\n%s", workerSub.InputText)
	}

	// Verify PrepareTeamPrompt injects context once per thread/config_version and re-injects on config bump.
	leadPromptSub := *workerSub
	leadPromptSub.Kind = "user"
	if prompt := leadApp.bindings.Team.PrepareTeamPrompt(leadSessKey, "lead-thr-1", &leadPromptSub); !strings.Contains(prompt, "<feidex-team-context>") {
		t.Fatalf("expected <feidex-team-context> on first Lead prompt, got %q", prompt)
	}
	if prompt := leadApp.bindings.Team.PrepareTeamPrompt(leadSessKey, "lead-thr-1", nil); prompt != "" {
		t.Fatalf("expected empty prompt for nil submission, got %q", prompt)
	}
	if prompt := leadApp.bindings.Team.PrepareTeamPrompt(leadSessKey, "lead-thr-1", &leadPromptSub); prompt != "" {
		t.Fatalf("expected empty prompt on repeat call with same thread/configVersion, got %q", prompt)
	}
	if _, err := hub.Service.SetMaxRounds(chatID, 6); err != nil {
		t.Fatalf("SetMaxRounds error = %v", err)
	}
	if prompt := leadApp.bindings.Team.PrepareTeamPrompt(leadSessKey, "lead-thr-1", &leadPromptSub); !strings.Contains(prompt, "<feidex-team-context>") {
		t.Fatalf("expected <feidex-team-context> re-injection after config_version bump, got %q", prompt)
	}

	// Verify team_roster and team_status MCP tools return expected JSON data.
	rosterRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"team_roster","arguments":{}}}`)
	if rosterRec.Code != http.StatusOK || strings.Contains(rosterRec.Body.String(), `"isError":true`) || !strings.Contains(rosterRec.Body.String(), "dsh") {
		t.Fatalf("team_roster failed: code=%d body=%s", rosterRec.Code, rosterRec.Body.String())
	}
	statusRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"team_status","arguments":{"task_id":"T-1"}}}`)
	if statusRec.Code != http.StatusOK || strings.Contains(statusRec.Body.String(), `"isError":true`) || !strings.Contains(statusRec.Body.String(), "implement fix") {
		t.Fatalf("team_status failed: code=%d body=%s", statusRec.Code, statusRec.Body.String())
	}

	// AutoRetry-suppressed completion must NOT enqueue a Lead callback.
	workerApp.bindings.Team.ObserveTurnCompleted(workerSessKey, workerSub, "failed", turn.TurnStreamFlushResult{LastError: "transient"}, true)
	if q := leadApp.State().Session(leadSessKey).Queue; len(q) != 0 {
		t.Fatalf("expected no lead callback for autoRetrySuppressed completion, got queue=%v", q)
	}

	// Simulate worker completing its turn with final output -> FinishTurn notifies hub -> Lead receives team_callback.
	if _, err := workerApp.State().DequeueSubmission(workerSessKey); err != nil {
		t.Fatal(err)
	}
	if err := workerApp.State().MarkSubmissionRunning(workerSub.ID, "dsh-thr-1", "dsh-turn-1"); err != nil {
		t.Fatal(err)
	}
	workerApp.runtimeOwner.TurnBindings.BindTurnSubmission("dsh-thr-1", "dsh-turn-1", workerSessKey, workerSub.ID)
	workerSub.ThreadID = "dsh-thr-1"
	workerSub.TurnID = "dsh-turn-1"
	workerApp.bindings.TurnPresentation.NoteTurnStarted(workerSessKey, workerSub)
	workerApp.bindings.TurnPresentation.CompleteTurnItem(ctx, "dsh-thr-1", "dsh-turn-1", "final-1", turnitem.NewProtocolItemWithID("final-1", map[string]any{
		"type":  "agent_message",
		"phase": "final_answer",
		"text":  "updated retry logic and tests pass",
	}))
	workerApp.bindings.Turns.FinishTurn("dsh-thr-1", "dsh-turn-1", "completed")

	waitForTeamCondition(t, 2*time.Second, "lead verification callback queued", func() bool {
		sess := leadApp.State().Session(leadSessKey)
		return sess != nil && len(sess.Queue) == 1
	})
	leadSub := leadApp.State().Submission(leadApp.State().Session(leadSessKey).Queue[0])
	if leadSub == nil || leadSub.Kind != "team_callback" || !strings.Contains(leadSub.InputText, "updated retry logic and tests pass") {
		t.Fatalf("unexpected lead callback submission: %+v", leadSub)
	}

	// Round-2 redispatch on T-1 should increment round to 2 and require completion before team_complete.
	redispRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"team_dispatch","arguments":{"task_id":"T-1","to":"dsh","instruction":"add edge case test"}}}`)
	if redispRec.Code != http.StatusOK || strings.Contains(redispRec.Body.String(), `"isError":true`) {
		t.Fatalf("team_dispatch round-2 failed: code=%d body=%s", redispRec.Code, redispRec.Body.String())
	}
	snapR2, err := hub.Service.GetSnapshot(chatID)
	if err != nil || len(snapR2.Tasks) != 1 || snapR2.Tasks[0].Round != 2 || snapR2.Tasks[0].Status != domainteam.TaskRunning {
		t.Fatalf("expected T-1 running at round 2 after redispatch, got %+v err=%v", snapR2, err)
	}
	// Completing while still running must be rejected.
	busyCompRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":230,"method":"tools/call","params":{"name":"team_complete","arguments":{"task_id":"T-1","summary":"too early"}}}`)
	if !strings.Contains(busyCompRec.Body.String(), `"isError":true`) {
		t.Fatalf("expected team_complete while running to fail, got %s", busyCompRec.Body.String())
	}
	// Simulate round-2 worker completion -> Lead receives round-2 callback.
	waitForTeamCondition(t, 2*time.Second, "worker round-2 submission queued", func() bool {
		return len(workerApp.State().Session(workerSessKey).Queue) == 1
	})
	workerR2SubID, err := workerApp.State().DequeueSubmission(workerSessKey)
	if err != nil {
		t.Fatal(err)
	}
	workerR2Sub := workerApp.State().Submission(workerR2SubID)
	if workerR2Sub == nil || workerR2Sub.TeamTaskID != "T-1" || workerR2Sub.TeamRound != 2 {
		t.Fatalf("unexpected round-2 worker submission: %+v", workerR2Sub)
	}
	if err := workerApp.State().MarkSubmissionRunning(workerR2Sub.ID, "dsh-thr-2", "dsh-turn-2"); err != nil {
		t.Fatal(err)
	}
	workerApp.runtimeOwner.TurnBindings.BindTurnSubmission("dsh-thr-2", "dsh-turn-2", workerSessKey, workerR2Sub.ID)
	workerR2Sub.ThreadID = "dsh-thr-2"
	workerR2Sub.TurnID = "dsh-turn-2"
	workerApp.bindings.TurnPresentation.NoteTurnStarted(workerSessKey, workerR2Sub)
	workerApp.bindings.TurnPresentation.CompleteTurnItem(ctx, "dsh-thr-2", "dsh-turn-2", "final-2", turnitem.NewProtocolItemWithID("final-2", map[string]any{
		"type":  "agent_message",
		"phase": "final_answer",
		"text":  "added edge case test and all pass",
	}))
	workerApp.bindings.Turns.FinishTurn("dsh-thr-2", "dsh-turn-2", "completed")
	waitForTeamCondition(t, 2*time.Second, "lead round-2 verification callback queued", func() bool {
		sess := leadApp.State().Session(leadSessKey)
		return sess != nil && len(sess.Queue) == 2
	})
	leadR2Sub := leadApp.State().Submission(leadApp.State().Session(leadSessKey).Queue[1])
	if leadR2Sub == nil || leadR2Sub.Kind != "team_callback" || leadR2Sub.TeamRound != 2 || !strings.Contains(leadR2Sub.InputText, "added edge case test and all pass") {
		t.Fatalf("unexpected lead round-2 callback submission: %+v", leadR2Sub)
	}

	// Complete task via MCP.
	compRec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"team_complete","arguments":{"task_id":"T-1","summary":"LGTM"}}}`)
	if compRec.Code != http.StatusOK || strings.Contains(compRec.Body.String(), `"isError":true`) {
		t.Fatalf("team_complete failed: code=%d body=%s", compRec.Code, compRec.Body.String())
	}
	snap, err := hub.Service.GetSnapshot(chatID)
	if err != nil || len(snap.Tasks) != 1 || snap.Tasks[0].Status != domainteam.TaskCompleted {
		t.Fatalf("expected T-1 completed, got %+v err=%v", snap, err)
	}

	// Dispatch T-2 and verify interrupted status cancels cleanly without enqueueing a Lead callback.
	disp2Rec := performMCPHTTPRequest(t, leadMCP.handler, leadMCP.token, leadSessKey, `{"jsonrpc":"2.0","id":24,"method":"tools/call","params":{"name":"team_dispatch","arguments":{"to":"dsh","title":"second task","instruction":"check logs"}}}`)
	if disp2Rec.Code != http.StatusOK || strings.Contains(disp2Rec.Body.String(), `"isError":true`) {
		t.Fatalf("team_dispatch T-2 failed: code=%d body=%s", disp2Rec.Code, disp2Rec.Body.String())
	}
	var t2SubID string
	waitForTeamCondition(t, 2*time.Second, "T-2 queued for worker", func() bool {
		for _, id := range workerApp.State().Session(workerSessKey).Queue {
			if sub := workerApp.State().Submission(id); sub != nil && sub.TeamTaskID == "T-2" {
				t2SubID = id
				return true
			}
		}
		return false
	})
	t2Sub := workerApp.State().Submission(t2SubID)
	leadQueueBefore := len(leadApp.State().Session(leadSessKey).Queue)
	workerApp.bindings.Team.ObserveTurnCompleted(workerSessKey, t2Sub, "interrupted", turn.TurnStreamFlushResult{}, false)
	snapInt, err := hub.Service.GetSnapshot(chatID)
	if err != nil || len(snapInt.Tasks) != 2 || snapInt.Tasks[1].Status != domainteam.TaskCancelledByHuman {
		t.Fatalf("expected T-2 cancelled on interrupted status, got %+v err=%v", snapInt, err)
	}
	if len(leadApp.State().Session(leadSessKey).Queue) != leadQueueBefore {
		t.Fatalf("expected no lead callback on interrupted turn")
	}

	// Verify menu.team card renders well-formed page card in both p2p and group.
	for _, tc := range []struct {
		name     string
		chatType string
		sessKey  string
	}{
		{"p2p", "p2p", identity.CanonicalSessionKey("bot-agy", "feishu:chat:oc_p2p")},
		{"group", "group", leadSessKey},
	} {
		_ = leadApp.State().SaveSession(&conversation.Session{Key: tc.sessKey, ChatID: chatID, ChatType: tc.chatType, WorkspaceID: "ws-shared"})
		card := leadApp.bindings.Team.RenderPageCard(tc.sessKey)
		if line := cardBreadcrumbLine(card); line == "" {
			t.Fatalf("%s menu.team card missing breadcrumb", tc.name)
		}
		assertBackControlIsFinal(t, "menu.team/"+tc.name, buttonLabelsForTest(card))
	}
}

func TestTeamLivePitfallsRegression(t *testing.T) {
	tmp := t.TempDir()
	wsDir := t.TempDir()
	store, err := state.Open(filepath.Join(tmp, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	hub := teamhub.NewHub(tmp)
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hub.Stop(ctx) }()

	makeCfg := func(backend string) *config.Config {
		cfg := config.Default()
		cfg.DataDir = tmp
		cfg.Feishu.Backend = backend
		cfg.Workspaces = []config.Workspace{{ID: "ws-shared", Name: "Shared", Cwd: wsDir, ApprovalPolicy: "never", SandboxMode: "danger-full-access"}}
		return cfg
	}

	codexFF := &fakeFeishuClient{botOpenID: "ou_codex", botName: "Codex"}
	dshFF := &fakeFeishuClient{botOpenID: "ou_dsh", botName: "DSH"}
	claudeFF := &fakeFeishuClient{botOpenID: "ou_claude", botName: "Claude"}
	codexApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendCodex), store: store, frontendID: "bot-codex", feishu: codexFF, asyncRunner: func(func()) {}})
	dshApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendDSH), store: store, frontendID: "bot-dsh", feishu: dshFF, asyncRunner: func(func()) {}})
	claudeApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendClaude), store: store, frontendID: "bot-claude", feishu: claudeFF, asyncRunner: func(func()) {}})

	for _, pair := range []struct {
		app     *Frontend
		backend string
	}{
		{codexApp, domainbackend.BackendCodex},
		{dshApp, domainbackend.BackendDSH},
		{claudeApp, domainbackend.BackendClaude},
	} {
		b := pair.backend
		pair.app.bindings.Team = NewTeamService(hub, pair.app.FrontendID(), func() string { return b }, pair.app.Feishu(), pair.app.Config(), pair.app.ConfigMu(), *pair.app.runtimeOwner.EffectRunner, pair.app.Context, NewTeamStateAdapter(pair.app.State()))
		pair.app.bindings.Team.RegisterWithHub(TeamRegisterInputs{
			Primary: pair.app.bindings.Primary, Submissions: pair.app.bindings.Submissions,
			SubmissionLookup: pair.app.bindings.SubmissionLookup, ServerRequests: pair.app.bindings.ServerRequests,
			PendingReplies: pair.app.bindings.PendingReplies, TurnPresentation: pair.app.bindings.TurnPresentation,
			SessionActors: pair.app.runtimeOwner.SessionActors, Lifecycle: &pair.app.runtimeOwner.Lifecycle,
			AsyncRunner: pair.app.asyncRunner,
		})
	}

	chatID := "oc_pitfalls"
	codexSessKey := identity.CanonicalSessionKey("bot-codex", "feishu:chat:"+chatID)
	for _, pair := range []struct {
		app *Frontend
		id  string
	}{{codexApp, "bot-codex"}, {dshApp, "bot-dsh"}, {claudeApp, "bot-claude"}} {
		if err := pair.app.State().SaveAgentBinding(&state.AgentBinding{
			ID: defaultBindingID(pair.id, "group", chatID), FrontendID: pair.id, ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", Status: state.AgentBindingStatusActive.String(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := pair.app.State().SaveSession(&conversation.Session{
			Key: identity.CanonicalSessionKey(pair.id, "feishu:chat:"+chatID), ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", ActiveThreadID: "thr-" + pair.id, RootMessageID: "om_root_" + pair.id,
			Status: conversation.SessionStatusIdle.String(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Start team with Codex as Lead and DSH as Worker, then test mention-prefixed `/team add @Claude`.
	if _, err := hub.Service.StartTeamByOpenIDs(ctx, chatID, "ou_codex", []string{"ou_dsh"}); err != nil {
		t.Fatal(err)
	}
	addMsg := &feishu.InboundMessage{
		MessageID: "om_add", ChatID: chatID, ChatType: "group", UserID: "user-1",
		Text: "/team add", MentionedOpenIDs: []string{"ou_codex", "ou_claude"}, MentionedSelf: true, MentionedAny: true,
	}
	if err := codexApp.bindings.Team.CommandTeam(addMsg, []string{"add"}); err != nil {
		t.Fatalf("mention-prefixed /team add failed: %v", err)
	}
	if snap, err := hub.Service.GetSnapshot(chatID); err != nil || len(snap.Team.Members) != 3 {
		t.Fatalf("expected 3 team members after mention-prefixed add, got %+v err=%v", snap, err)
	}

	// Codex global tools/list without ?session_key= exposes all 9 tools.
	codexMCP, err := BuildMCP(MCPPorts(MCPPortInputs{
		AttachmentSender: codexApp.feishu, StateProvider: codexApp.State(),
		TurnItems: codexApp.bindings.TurnItems, SubmissionLookup: codexApp.bindings.SubmissionLookup,
		TeamTools: codexApp.bindings.Team.MCPTools(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	listRec := performMCPHTTPRequest(t, codexMCP.handler, codexMCP.token, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"team_dispatch"`) || !strings.Contains(listRec.Body.String(), `"team_approval_decide"`) {
		t.Fatalf("codex global tools/list missing team tools: code=%d body=%s", listRec.Code, listRec.Body.String())
	}

	// Codex tools/call without ?session_key= resolves via StartedTurnItems.
	subID, err := codexApp.State().CreateSubmission(&domainsubmission.Submission{
		SessionKey: codexSessKey, WorkspaceID: "ws-shared", ChatID: chatID,
		TriggerMessageID: "om_codex_trig", ThreadID: "thr-bot-codex", TurnID: "turn-codex-1",
		Status: domainsubmission.SubmissionStatusRunning.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	codexApp.runtimeOwner.TurnBindings.BindTurnSubmission("thr-bot-codex", "turn-codex-1", codexSessKey, subID)
	codexApp.bindings.ItemContext.Start("thr-bot-codex", "turn-codex-1", turnitem.NewProtocolItemWithID("item-roster", map[string]any{
		"id": "item-roster", "type": "mcpToolCall", "server": mcpbridge.ServerID, "tool": "team_roster", "status": "inProgress", "arguments": map[string]any{},
	}))
	callRec := performMCPHTTPRequest(t, codexMCP.handler, codexMCP.token, "", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"team_roster","arguments":{}}}`)
	if callRec.Code != http.StatusOK || strings.Contains(callRec.Body.String(), `"isError":true`) || !strings.Contains(callRec.Body.String(), "dsh") {
		t.Fatalf("codex team_roster call without session_key failed: code=%d body=%s", callRec.Code, callRec.Body.String())
	}

	// /compact completion triggers MarkSessionCompacted and re-injects <feidex-team-context>.
	leadPromptSub := &domainsubmission.Submission{Kind: "user", ChatID: chatID}
	if p1 := codexApp.bindings.Team.PrepareTeamPrompt(codexSessKey, "thr-bot-codex", leadPromptSub); !strings.Contains(p1, "<feidex-team-context>") {
		t.Fatalf("expected initial lead context injection, got %q", p1)
	}
	if p2 := codexApp.bindings.Team.PrepareTeamPrompt(codexSessKey, "thr-bot-codex", leadPromptSub); p2 != "" {
		t.Fatalf("expected cached empty prompt before compaction, got %q", p2)
	}
	if _, err := codexApp.State().UpdateSession(codexSessKey, func(s *conversation.Session) {
		s.Status = conversation.SessionStatusCompacting.String()
	}); err != nil {
		t.Fatal(err)
	}
	if !codexApp.bindings.Compaction.CompleteStandaloneCompactTurn("thr-bot-codex", "") {
		t.Fatal("expected CompleteStandaloneCompactTurn to return true")
	}
	if p3 := codexApp.bindings.Team.PrepareTeamPrompt(codexSessKey, "thr-bot-codex", leadPromptSub); !strings.Contains(p3, "<feidex-team-context>") {
		t.Fatalf("expected lead context re-injection after /compact, got %q", p3)
	}

	// enqueueLeadCallback falls back to Lead's RootMessageID when SourceTriggerMessageID is empty.
	if err := codexApp.bindings.Team.enqueueLeadCallback(ctx, codexApp.bindings.Team.getRegInputs(), teamapp.LeadCallbackRequest{
		ChatID: chatID, TaskID: "T-1", Round: 1, LeadFrontendID: "bot-codex", WorkerHandle: "dsh", PacketText: "done",
	}); err != nil {
		t.Fatal(err)
	}
	q := codexApp.State().Session(codexSessKey).Queue
	if len(q) != 1 {
		t.Fatalf("expected 1 callback queued, got %v", q)
	}
	if cbSub := codexApp.State().Submission(q[0]); cbSub == nil || cbSub.TriggerMessageID != "om_root_bot-codex" {
		t.Fatalf("expected fallback TriggerMessageID om_root_bot-codex, got %+v", cbSub)
	}
}

type policyCapturingFeishuClient struct {
	*fakeFeishuClient
	policy feishu.GroupMessagePolicy
}

func (c *policyCapturingFeishuClient) SetGroupMessagePolicy(policy feishu.GroupMessagePolicy) {
	c.policy = policy
}

func TestTeamStartCorrelatesAppScopedOpenIDs(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "ws")
	store, err := state.Open(filepath.Join(tmp, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	hub := teamhub.NewHub(tmp)
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hub.Stop(ctx) }()

	makeCfg := func(backend string) *config.Config {
		cfg := config.Default()
		cfg.DataDir = tmp
		cfg.Feishu.Backend = backend
		cfg.Workspaces = []config.Workspace{{ID: "ws-shared", Name: "Shared", Cwd: wsDir, ApprovalPolicy: "never", SandboxMode: "danger-full-access"}}
		return cfg
	}

	agyFF := &policyCapturingFeishuClient{fakeFeishuClient: &fakeFeishuClient{botOpenID: "ou_agy_self", botName: "agy"}}
	dshFF := &policyCapturingFeishuClient{fakeFeishuClient: &fakeFeishuClient{botOpenID: "ou_dsh_self", botName: "dsh"}}
	agyApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendAGY), store: store, frontendID: "agy", feishu: agyFF, asyncRunner: func(func()) {}})
	dshApp := prepareTestApp(&Frontend{cfg: makeCfg(domainbackend.BackendDSH), store: store, frontendID: "dsh", feishu: dshFF, asyncRunner: func(func()) {}})

	chatID := "oc_scoped"
	for _, pair := range []struct {
		app     *Frontend
		ff      *policyCapturingFeishuClient
		backend string
		id      string
	}{
		{agyApp, agyFF, domainbackend.BackendAGY, "agy"},
		{dshApp, dshFF, domainbackend.BackendDSH, "dsh"},
	} {
		b := pair.backend
		pair.app.bindings.Team = NewTeamService(hub, pair.app.FrontendID(), func() string { return b }, pair.app.Feishu(), pair.app.Config(), pair.app.ConfigMu(), *pair.app.runtimeOwner.EffectRunner, pair.app.Context, NewTeamStateAdapter(pair.app.State()))
		pair.app.bindings.Team.RegisterWithHub(TeamRegisterInputs{
			Primary: pair.app.bindings.Primary, Submissions: pair.app.bindings.Submissions,
			SubmissionLookup: pair.app.bindings.SubmissionLookup, ServerRequests: pair.app.bindings.ServerRequests,
			PendingReplies: pair.app.bindings.PendingReplies, TurnPresentation: pair.app.bindings.TurnPresentation,
			SessionActors: pair.app.runtimeOwner.SessionActors, Lifecycle: &pair.app.runtimeOwner.Lifecycle,
			AsyncRunner: pair.app.asyncRunner,
		})
		configureGroupMessagePolicyWithTeam(pair.ff, pair.app.bindings.GroupMessages, pair.app.bindings.Team)
		if err := pair.app.State().SaveAgentBinding(&state.AgentBinding{
			ID: defaultBindingID(pair.id, "group", chatID), FrontendID: pair.id, ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", Status: state.AgentBindingStatusActive.String(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := pair.app.State().SaveSession(&conversation.Session{
			Key: identity.CanonicalSessionKey(pair.id, "feishu:chat:"+chatID), ChatID: chatID, ChatType: "group",
			WorkspaceID: "ws-shared", Status: conversation.SessionStatusIdle.String(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	agyMentions := []application.Mention{
		{Key: "@_user_1", OpenID: "ou_agy_self", Name: "agy"},
		{Key: "@_user_2", OpenID: "ou_dsh_in_agy", Name: "dsh"},
	}
	dshMentions := []application.Mention{
		{Key: "@_user_1", OpenID: "ou_agy_in_dsh", Name: "agy"},
		{Key: "@_user_2", OpenID: "ou_dsh_self", Name: "dsh"},
	}

	// Simulate real Feishu delivery: DSH drops the /team start message due to TeamStartForOther,
	// yet its passive policy observer records its self-claim for om_start.
	if dshFF.policy(feishu.GroupMessagePolicyInput{
		MessageID: "om_start", ChatID: chatID, Text: "/team start @_user_1 @_user_2",
		Mentions: dshMentions, MentionedOpenIDs: []string{"ou_agy_in_dsh", "ou_dsh_self"},
		MentionedAny: true, MentionedSelf: true,
	}) {
		t.Fatal("expected dsh to drop /team start addressed to agy")
	}
	if !agyFF.policy(feishu.GroupMessagePolicyInput{
		MessageID: "om_start", ChatID: chatID, Text: "/team start @_user_1 @_user_2",
		Mentions: agyMentions, MentionedOpenIDs: []string{"ou_agy_self", "ou_dsh_in_agy"},
		MentionedAny: true, MentionedSelf: true,
	}) {
		t.Fatal("expected agy to accept /team start addressed to agy")
	}

	startMsg := &feishu.InboundMessage{
		MessageID: "om_start", ChatID: chatID, ChatType: "group", UserID: "user-1",
		Text: "/team start", Mentions: agyMentions, MentionedOpenIDs: []string{"ou_agy_self", "ou_dsh_in_agy"},
		MentionedSelf: true, MentionedAny: true,
	}
	if err := agyApp.bindings.Team.CommandTeam(startMsg, []string{"start"}); err != nil {
		t.Fatalf("CommandTeam(start) with app-scoped open_ids failed: %v", err)
	}
	snap, err := hub.Service.GetSnapshot(chatID)
	if err != nil || snap.Team == nil || snap.Team.LeadFrontendID != "agy" || len(snap.Team.Members) != 2 {
		t.Fatalf("unexpected team snapshot after start: %+v err=%v", snap, err)
	}

	// Subsequent remove/add with empty Name proves the learned cross-app alias is reused.
	removeMsg := &feishu.InboundMessage{
		MessageID: "om_remove", ChatID: chatID, ChatType: "group", UserID: "user-1",
		Text: "/team remove",
		Mentions: []application.Mention{
			{Key: "@_user_1", OpenID: "ou_agy_self"},
			{Key: "@_user_2", OpenID: "ou_dsh_in_agy"},
		},
		MentionedOpenIDs: []string{"ou_agy_self", "ou_dsh_in_agy"},
		MentionedSelf:    true, MentionedAny: true,
	}
	if err := agyApp.bindings.Team.CommandTeam(removeMsg, []string{"remove"}); err != nil {
		t.Fatalf("CommandTeam(remove) via alias failed: %v", err)
	}
	if snap, err := hub.Service.GetSnapshot(chatID); err != nil || len(snap.Team.Members) != 1 {
		t.Fatalf("expected 1 member after remove, got %+v err=%v", snap, err)
	}

	addMsg := &feishu.InboundMessage{
		MessageID: "om_add_again", ChatID: chatID, ChatType: "group", UserID: "user-1",
		Text: "/team add",
		Mentions: []application.Mention{
			{Key: "@_user_1", OpenID: "ou_agy_self"},
			{Key: "@_user_2", OpenID: "ou_dsh_in_agy"},
		},
		MentionedOpenIDs: []string{"ou_agy_self", "ou_dsh_in_agy"},
		MentionedSelf:    true, MentionedAny: true,
	}
	if err := agyApp.bindings.Team.CommandTeam(addMsg, []string{"add"}); err != nil {
		t.Fatalf("CommandTeam(add) via alias failed: %v", err)
	}
	if snap, err := hub.Service.GetSnapshot(chatID); err != nil || len(snap.Team.Members) != 2 {
		t.Fatalf("expected 2 members after re-add, got %+v err=%v", snap, err)
	}
}

func TestTeamWorkerReworkPromptAndRoundLimitCard(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "ws")
	store, err := state.Open(filepath.Join(tmp, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	hub := teamhub.NewHub(tmp)
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hub.Stop(ctx) }()

	cfg := config.Default()
	cfg.DataDir = tmp
	cfg.Feishu.Backend = domainbackend.BackendDSH
	cfg.Workspaces = []config.Workspace{{ID: "ws-shared", Name: "Shared", Cwd: wsDir, ApprovalPolicy: "never", SandboxMode: "danger-full-access"}}
	workerFF := &fakeFeishuClient{botOpenID: "ou_dsh", botName: "DSH"}
	workerApp := prepareTestApp(&Frontend{cfg: cfg, store: store, frontendID: "dsh", feishu: workerFF, asyncRunner: func(func()) {}})
	workerApp.bindings.Team = NewTeamService(hub, "dsh", func() string { return domainbackend.BackendDSH }, workerApp.Feishu(), workerApp.Config(), workerApp.ConfigMu(), *workerApp.runtimeOwner.EffectRunner, workerApp.Context, NewTeamStateAdapter(workerApp.State()))
	regInputs := TeamRegisterInputs{
		Primary: workerApp.bindings.Primary, Submissions: workerApp.bindings.Submissions,
		SubmissionLookup: workerApp.bindings.SubmissionLookup, ServerRequests: workerApp.bindings.ServerRequests,
		PendingReplies: workerApp.bindings.PendingReplies, TurnPresentation: workerApp.bindings.TurnPresentation,
		SessionActors: workerApp.runtimeOwner.SessionActors, Lifecycle: &workerApp.runtimeOwner.Lifecycle,
		AsyncRunner: workerApp.asyncRunner,
	}
	chatID := "oc_rework"
	sessionKey := identity.CanonicalSessionKey("dsh", "feishu:chat:"+chatID)
	if err := workerApp.State().SaveAgentBinding(&state.AgentBinding{
		ID: defaultBindingID("dsh", "group", chatID), FrontendID: "dsh", ChatID: chatID, ChatType: "group",
		WorkspaceID: "ws-shared", Status: state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := workerApp.State().SaveSession(&conversation.Session{
		Key: sessionKey, ChatID: chatID, ChatType: "group", WorkspaceID: "ws-shared", Status: conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatal(err)
	}

	res, err := workerApp.bindings.Team.enqueueWorkerTask(ctx, regInputs, teamapp.WorkerTaskEnqueueRequest{
		ChatID: chatID, TaskID: "T-9", Round: 2, MaxRounds: 3, Title: "fix calc",
		Instruction: "handle negative values", LeadFrontendID: "agy", LeadHandle: "agy",
		WorkerFrontendID: "dsh", WorkerHandle: "dsh",
	})
	if err != nil {
		t.Fatal(err)
	}
	sub := workerApp.State().Submission(res.SubmissionID)
	if sub == nil || !strings.Contains(sub.InputText, "这是第 2/3 轮返工") || !strings.Contains(sub.InputText, "严禁作弊") {
		t.Fatalf("expected rework reminder and anti-cheating discipline, got %+v", sub)
	}

	card := teamcmd.RenderRoundLimitCard(sessionKey, &domainteam.Task{
		ID: "T-9", Title: "fix calc", Round: 3, MaxRounds: 3, PauseReason: "negative case still fails",
	})
	raw, _ := json.Marshal(card)
	body := string(raw)
	if !strings.Contains(body, "团队任务连续 3 轮未完成 · 需要人类介入") || !strings.Contains(body, "negative case still fails") {
		t.Fatalf("round limit card missing updated title or pause reason: %s", body)
	}
}
