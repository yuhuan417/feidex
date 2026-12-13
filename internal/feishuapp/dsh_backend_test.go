package feishuapp

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/dshrpc"
	"feidex/internal/feishu"
)

type fakeDSHBridgeServer struct {
	t          *testing.T
	socketPath string
	listener   net.Listener

	mu               sync.Mutex
	conns            []net.Conn
	planActive       bool
	goal             *dshrpc.GoalView
	permissionPreset string
	selectedModel    dshrpc.ModelSelection
	prompts          []dshrpc.SessionPromptParams
	cancels          []dshrpc.SessionCancelParams
	compacts         []string
	replies          []dshrpc.InteractionReplyParams
	nextSeq          int
}

func startFakeDSHBridgeServer(t *testing.T) *fakeDSHBridgeServer {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "dsh-bridge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	s := &fakeDSHBridgeServer{
		t:                t,
		socketPath:       sock,
		listener:         ln,
		permissionPreset: "workspace-write",
		selectedModel:    dshrpc.ModelSelection{Provider: "llm-pi-ai", Model: "opencode-go/deepseek-v4-pro", ReasoningEffort: "medium"},
	}
	t.Cleanup(func() {
		_ = ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
	})
	go s.acceptLoop()
	return s
}

func (s *fakeDSHBridgeServer) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		go s.serveConn(conn)
	}
}

func (s *fakeDSHBridgeServer) pushNotification(method string, params any) {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	payload = append(payload, '\n')
	s.mu.Lock()
	conns := append([]net.Conn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		_, _ = c.Write(payload)
	}
}

func (s *fakeDSHBridgeServer) serveConn(conn net.Conn) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		res, rpcErr := s.handleRPC(req.Method, req.Params)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if rpcErr != nil {
			resp["error"] = rpcErr
		} else {
			resp["result"] = res
		}
		encoded, _ := json.Marshal(resp)
		_, _ = conn.Write(append(encoded, '\n'))
	}
}

func (s *fakeDSHBridgeServer) handleRPC(method string, rawParams json.RawMessage) (any, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch method {
	case "bridge/initialize":
		return dshrpc.InitializeResult{
			ProtocolVersion:         1,
			BridgeVersion:           "0.1.0-test",
			PID:                     12345,
			WebURL:                  "http://127.0.0.1:4123",
			DefaultPermissionPreset: s.permissionPreset,
			Capabilities:            dshrpc.BridgeCapabilities{Steer: true, Interrupt: true, Plan: true, Goal: true, Compact: true, Skills: true, Approvals: true, UserQuestions: true},
		}, nil
	case "bridge/ping":
		return dshrpc.PingResult{OK: true, Time: time.Now().UnixMilli()}, nil
	case "session/list":
		return dshrpc.SessionListResult{Items: []dshrpc.SessionSummary{{
			SessionID: "dsh-sess-1", Title: "Shared DSH Session", CWD: "/tmp/ws", UpdatedAt: time.Now().UnixMilli(),
		}}}, nil
	case "session/create":
		return dshrpc.SessionCreateResult{
			SessionID: "dsh-sess-1", WorkspaceID: "ws-1", CWD: "/tmp/ws", Cursor: s.nextSeq,
		}, nil
	case "session/resume":
		return dshrpc.SessionResumeResult{
			SessionID: "dsh-sess-1", CWD: "/tmp/ws", Cursor: s.nextSeq,
		}, nil
	case "session/fork":
		return dshrpc.SessionForkResult{
			SessionID: "dsh-sess-fork-1", CWD: "/tmp/ws", Cursor: 0,
		}, nil
	case "session/subscribe":
		return dshrpc.SessionSubscribeResult{
			Subscribed: true, SessionID: "dsh-sess-1", Cursor: s.nextSeq,
		}, nil
	case "session/read":
		return dshrpc.SessionReadResult{
			SessionID: "dsh-sess-1",
			Header:    dshrpc.SessionHeaderWire{ID: "dsh-sess-1", CWD: "/tmp/ws"},
			Events: []dshrpc.SessionEventWire{
				{SessionID: "dsh-sess-1", Seq: 1, Time: time.Now().UnixMilli(), Type: "turn/start", Data: json.RawMessage(`{"turn":1,"input":[{"type":"text","text":"hi from web"}]}`)},
				{SessionID: "dsh-sess-1", Seq: 2, Time: time.Now().UnixMilli(), Type: "step/finish", Data: json.RawMessage(`{"turn":1,"step":1,"text":"hello from dsh"}`)},
				{SessionID: "dsh-sess-1", Seq: 3, Time: time.Now().UnixMilli(), Type: "turn/end", Data: json.RawMessage(`{"turn":1,"status":"completed"}`)},
			},
		}, nil
	case "session/prompt":
		var p dshrpc.SessionPromptParams
		_ = json.Unmarshal(rawParams, &p)
		s.prompts = append(s.prompts, p)
		return dshrpc.SessionPromptResult{
			Accepted: true, RequestID: p.RequestID, SessionID: p.SessionID, Mode: p.Mode, OpenTurn: 1, Cursor: s.nextSeq,
		}, nil
	case "session/cancel":
		var p dshrpc.SessionCancelParams
		_ = json.Unmarshal(rawParams, &p)
		s.cancels = append(s.cancels, p)
		return dshrpc.SessionCancelResult{Accepted: true, Running: false, OpenTurn: 0}, nil
	case "model/catalog":
		return dshrpc.ModelCatalogResult{
			Default: &s.selectedModel,
			Groups: []dshrpc.ModelProviderGroup{{
				ID:   "llm-pi-ai",
				Name: "Pi AI",
				Models: []dshrpc.ModelCatalogModel{{
					ID:   "opencode-go/deepseek-v4-pro",
					Name: "DeepSeek V4 Pro",
					Reasoning: &dshrpc.ModelReasoning{
						DefaultEffort: "medium",
						Efforts:       []dshrpc.ModelReasoningEffort{{ID: "low", Name: "Low"}, {ID: "medium", Name: "Medium"}, {ID: "high", Name: "High"}},
					},
				}},
			}},
		}, nil
	case "model/select":
		var p dshrpc.ModelSelectParams
		_ = json.Unmarshal(rawParams, &p)
		s.selectedModel = dshrpc.ModelSelection{Provider: p.Provider, Model: p.Model, ReasoningEffort: p.ReasoningEffort}
		return dshrpc.ModelSelectResult{Selected: s.selectedModel}, nil
	case "permission/catalog":
		return dshrpc.PermissionCatalogResult{
			DefaultPreset: "workspace-write",
			Options: []dshrpc.PermissionPresetOption{
				{Value: "workspace-write", Name: "Workspace Write"},
				{Value: "danger-full-access", Name: "Danger Full Access"},
				{Value: "auto", Name: "Auto"},
			},
		}, nil
	case "permission/set":
		var p struct {
			Preset string `json:"preset"`
		}
		_ = json.Unmarshal(rawParams, &p)
		s.permissionPreset = p.Preset
		return map[string]any{"preset": s.permissionPreset}, nil
	case "plan/get":
		return dshrpc.PlanStateResult{SessionID: "dsh-sess-1", Active: s.planActive}, nil
	case "plan/set":
		var p struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(rawParams, &p)
		s.planActive = p.Enabled
		return dshrpc.PlanStateResult{SessionID: "dsh-sess-1", Available: true, Active: s.planActive}, nil
	case "goal/get":
		return map[string]any{"goal": s.goal}, nil
	case "goal/create":
		var p struct {
			Objective string `json:"objective"`
		}
		_ = json.Unmarshal(rawParams, &p)
		s.goal = &dshrpc.GoalView{ID: "goal-1", Objective: p.Objective, Phase: "active", CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix()}
		return map[string]any{"goal": s.goal}, nil
	case "goal/pause":
		if s.goal != nil {
			s.goal.Phase = "paused"
		}
		return map[string]any{"goal": s.goal}, nil
	case "goal/resume":
		if s.goal != nil {
			s.goal.Phase = "active"
		}
		return map[string]any{"goal": s.goal}, nil
	case "goal/clear":
		s.goal = nil
		return map[string]any{"cleared": true}, nil
	case "compact/start":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(rawParams, &p)
		s.compacts = append(s.compacts, p.SessionID)
		return dshrpc.CompactResult{SessionID: p.SessionID, CommandID: "compact", Text: "compacted"}, nil
	case "skills/list":
		return dshrpc.SkillsListResult{Skills: []dshrpc.SkillEntry{{Name: "code-review", Description: "Review changes", Path: "/tmp/ws/.dsh/skills/code-review/SKILL.md"}}}, nil
	case "interaction/reply":
		var p dshrpc.InteractionReplyParams
		_ = json.Unmarshal(rawParams, &p)
		s.replies = append(s.replies, p)
		return dshrpc.InteractionReplyResult{Accepted: true, Outcome: p.Outcome}, nil
	default:
		return nil, map[string]any{"code": -32601, "message": "method not found: " + method}
	}
}

func newTestDSHApp(t *testing.T, srv *fakeDSHBridgeServer) (*Frontend, *fakeFeishuClient) {
	t.Helper()
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Backend = domainbackend.BackendDSH
	a.cfg.DSH.SocketPath = srv.socketPath
	recomposeTestApp(a)
	selectBackendForTest(a, domainbackend.BackendDSH)
	dshCore := a.bindings.DSHFactory(a.cfg.DSH)
	a.runtimeOwner.SetDSHCore(dshCore)
	t.Cleanup(func() {
		_ = dshCore.Close()
	})
	return a, ff
}

func TestDSHBackendCommandsAndCapabilities(t *testing.T) {
	srv := startFakeDSHBridgeServer(t)
	a, ff := newTestDSHApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-cmd-1",
		ChatID:    "chat-dsh-1",
		ChatType:  "p2p",
		UserID:    "user-1",
	}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatID:                  msg.ChatID,
		ChatType:                msg.ChatType,
		OwnerUserID:             msg.UserID,
		WorkspaceID:             "default",
		ActiveThreadID:          "dsh-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	// 1. /dsh check & reconnect
	if err := a.bindings.Commands.Handle(msg, "/dsh check"); err != nil {
		t.Fatalf("/dsh check: %v", err)
	}
	if err := a.bindings.Commands.Handle(msg, "/dsh reconnect"); err != nil {
		t.Fatalf("/dsh reconnect: %v", err)
	}
	if !a.runtimeOwner.DSHCore().Status().Connected {
		t.Fatal("expected DSHCore connected after /dsh reconnect")
	}

	// 2. /plan on & /plan off
	if err := a.bindings.Commands.Handle(msg, "/plan on"); err != nil {
		t.Fatalf("/plan on: %v", err)
	}
	if !srv.planActive {
		t.Fatal("expected DSH plan mode active after /plan on")
	}
	if err := a.bindings.Commands.Handle(msg, "/plan off"); err != nil {
		t.Fatalf("/plan off: %v", err)
	}
	if srv.planActive {
		t.Fatal("expected DSH plan mode inactive after /plan off")
	}

	// 3. /goal create, pause, clear
	if err := a.bindings.Commands.Handle(msg, "/goal ship dsh backend"); err != nil {
		t.Fatalf("/goal create: %v", err)
	}
	if srv.goal == nil || srv.goal.Objective != "ship dsh backend" {
		t.Fatalf("goal = %+v", srv.goal)
	}
	if err := a.bindings.Commands.Handle(msg, "/goal pause"); err != nil {
		t.Fatalf("/goal pause: %v", err)
	}
	if srv.goal.Phase != "paused" {
		t.Fatalf("goal phase = %q, want paused", srv.goal.Phase)
	}
	if err := a.bindings.Commands.Handle(msg, "/goal clear"); err != nil {
		t.Fatalf("/goal clear: %v", err)
	}
	if srv.goal != nil {
		t.Fatalf("expected goal cleared, got %+v", srv.goal)
	}

	// 4. /compact
	if err := a.bindings.Commands.Handle(msg, "/compact"); err != nil {
		t.Fatalf("/compact: %v", err)
	}
	if len(srv.compacts) != 1 || srv.compacts[0] != "dsh-sess-1" {
		t.Fatalf("compacts = %v", srv.compacts)
	}

	// 5. /skills
	if err := a.bindings.Commands.Handle(msg, "/skills"); err != nil {
		t.Fatalf("/skills: %v", err)
	}

	// 6. /history
	if err := a.bindings.Commands.Handle(msg, "/history"); err != nil {
		t.Fatalf("/history: %v", err)
	}

	// 7. /model & /model set & /effort
	if err := a.bindings.Commands.Handle(msg, "/model"); err != nil {
		t.Fatalf("/model: %v", err)
	}
	if err := a.bindings.Commands.Handle(msg, "/model set llm-pi-ai::opencode-go/deepseek-v4-pro"); err != nil {
		t.Fatalf("/model set: %v", err)
	}
	if got := a.cfg.DSH.Model; got != "llm-pi-ai::opencode-go/deepseek-v4-pro" {
		t.Fatalf("DSH.Model = %q", got)
	}
	if err := a.bindings.Commands.Handle(msg, "/effort high"); err != nil {
		t.Fatalf("/effort high: %v", err)
	}
	if got := a.cfg.DSH.ReasoningEffort; got != "high" {
		t.Fatalf("DSH.ReasoningEffort = %q", got)
	}

	// 8. /workspace permissions & /session permissions
	if err := a.bindings.Commands.Handle(msg, "/workspace permissions auto"); err != nil {
		t.Fatalf("/workspace permissions auto: %v", err)
	}
	if got := a.cfg.Workspaces[0].DSHPermissionMode; got != "auto" {
		t.Fatalf("workspace DSHPermissionMode = %q, want auto", got)
	}
	if err := a.bindings.Commands.Handle(msg, "/session permissions danger-full-access"); err != nil {
		t.Fatalf("/session permissions: %v", err)
	}
	if sess := a.State().Session(sessionKey); sess == nil || sess.ActiveClaudePermissionMode != "danger-full-access" {
		t.Fatalf("session permission = %+v", sess)
	}

	if len(ff.replyCardsSnapshot()) == 0 {
		t.Fatal("expected Feishu reply cards from DSH commands")
	}
}

func TestDSHApprovalRacingAndWebTurnSync(t *testing.T) {
	srv := startFakeDSHBridgeServer(t)
	a, ff := newTestDSHApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-sync-1",
		ChatID:    "chat-dsh-sync",
		ChatType:  "p2p",
		UserID:    "user-1",
	}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatID:                  msg.ChatID,
		ChatType:                msg.ChatType,
		OwnerUserID:             msg.UserID,
		WorkspaceID:             "default",
		ActiveThreadID:          "dsh-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	// Subscribe via EnsureSession so live bridge notifications route to this Feishu session.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.runtimeOwner.DSHCore().EnsureSession(ctx, sessionKey, &a.cfg.Workspaces[0], "dsh-sess-1", ""); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	// Simulate Web-originated turn on the shared DSH session (turn/start + user/message).
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       10,
		Time:      time.Now().UnixMilli(),
		Type:      "turn/start",
		Data:      json.RawMessage(`{"turn":2}`),
	})
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       11,
		Time:      time.Now().UnixMilli(),
		Type:      "user/message",
		Data:      json.RawMessage(`{"id":"u-web-2","content":[{"type":"text","text":"run tests from web"}],"source":{"kind":"user"}}`),
	})
	// Wait briefly for external turn adoption.
	wantTurnID := "dsh-turn-dsh-sess-1-2"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sess := a.State().Session(sessionKey); sess != nil && sess.ActiveTurnID == wantTurnID {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sess := a.State().Session(sessionKey); sess == nil || sess.ActiveTurnID != wantTurnID {
		t.Fatalf("expected external turn adopted (%q), got session = %+v", wantTurnID, sess)
	}

	// Push an approval request on this turn.
	srv.pushNotification("interaction/request", dshrpc.InteractionRequestNotification{
		RequestID:     "dsh-appr-1",
		SessionID:     "dsh-sess-1",
		Kind:          "approval",
		Turn:          2,
		ToolName:      "bash",
		Reason:        "Run go test",
		ToolArguments: `{"command":"go test ./..."}`,
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.State().Pending("dsh-appr-1") != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	pending := a.State().Pending("dsh-appr-1")
	if pending == nil {
		t.Fatal("expected pending approval dsh-appr-1")
	}
	if pending.Backend != domainbackend.BackendDSH {
		t.Fatalf("pending.Backend = %q, want dsh", pending.Backend)
	}
	// Verify rendered approval card has NO accept_session button.
	for _, card := range ff.replyCardsSnapshot() {
		if containsMenuAction(card, "approval.command.accept_session") {
			t.Fatal("DSH approval card must omit approval.command.accept_session")
		}
	}

	// Click "允许一次" on the Feishu card -> should forward outcome "allowed-once" to DSH bridge.
	resp, err := newCardActionService(a).dispatch(&feishu.CardAction{
		ActionValue: map[string]any{"action": "approval.command.accept", "request_id": "dsh-appr-1", "session_key": sessionKey},
		UserID:      "user-1",
		ChatID:      msg.ChatID,
	})
	if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
		t.Fatalf("approval dispatch resp = %+v, err = %v", resp, err)
	}
	srv.mu.Lock()
	replies := append([]dshrpc.InteractionReplyParams(nil), srv.replies...)
	srv.mu.Unlock()
	if len(replies) != 1 || replies[0].RequestID != "dsh-appr-1" || replies[0].Outcome != "allowed-once" {
		t.Fatalf("DSH bridge replies = %+v", replies)
	}

	// Push a second approval and settle it externally from Web UI -> Feishu pending should finalize & patch card.
	srv.pushNotification("interaction/request", dshrpc.InteractionRequestNotification{
		RequestID: "dsh-appr-web",
		SessionID: "dsh-sess-1",
		Kind:      "approval",
		Turn:      2,
		ToolName:  "bash",
		Reason:    "Web will answer",
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.State().Pending("dsh-appr-web") != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if a.State().Pending("dsh-appr-web") == nil {
		t.Fatal("expected pending dsh-appr-web")
	}
	srv.pushNotification("interaction/resolved", dshrpc.InteractionResolvedNotification{
		RequestID: "dsh-appr-web",
		SessionID: "dsh-sess-1",
		Kind:      "approval",
		Source:    "web",
		Outcome:   "allowed-once",
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p := a.State().Pending("dsh-appr-web")
		if p == nil || p.Status == "resolved" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if p := a.State().Pending("dsh-appr-web"); p != nil && p.Status != "resolved" {
		t.Fatalf("expected pending dsh-appr-web resolved after web resolution, got %+v", p)
	}

	// Complete the turn and verify session returns to idle.
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       12,
		Time:      time.Now().UnixMilli(),
		Type:      "assistant/message",
		Data:      json.RawMessage(`{"turn":2,"step":1,"message":{"id":"a-web-2","content":[{"type":"text","text":"All tests passed."}]}}`),
	})
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       13,
		Time:      time.Now().UnixMilli(),
		Type:      "turn/end",
		Data:      json.RawMessage(`{"turn":2,"reason":{"kind":"completed"}}`),
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sess := a.State().Session(sessionKey); sess != nil && sess.Status == "idle" && sess.ActiveTurnID == "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sess := a.State().Session(sessionKey); sess == nil || sess.Status != "idle" || sess.ActiveTurnID != "" {
		t.Fatalf("expected idle after turn/end, got %+v", sess)
	}
}

func TestDSHTurnEndErrorShowsReasonOnTerminalCard(t *testing.T) {
	srv := startFakeDSHBridgeServer(t)
	a, ff := newTestDSHApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-dsh-err-1",
		ChatID:    "chat-dsh-err",
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "hi",
	}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatID:                  msg.ChatID,
		ChatType:                msg.ChatType,
		OwnerUserID:             msg.UserID,
		WorkspaceID:             "default",
		ActiveThreadID:          "dsh-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	a.HandleFeishuMessage(msg)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.prompts)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv.mu.Lock()
	promptCount := len(srv.prompts)
	srv.mu.Unlock()
	if promptCount == 0 {
		t.Fatal("expected DSH bridge to receive session/prompt")
	}

	wantErr := "ENOENT: no such file or directory, open '/home/example/.dsh/sessions/session-1/session.v4.jsonl.zstd'"
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       20,
		Time:      time.Now().UnixMilli(),
		Type:      "turn/start",
		Data:      json.RawMessage(`{"turn":4}`),
	})
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       21,
		Time:      time.Now().UnixMilli(),
		Type:      "turn/end",
		Data:      json.RawMessage(`{"turn":4,"reason":{"kind":"error","error":{"message":"` + wantErr + `","code":"UNKNOWN"}}}`),
	})

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sess := a.State().Session(sessionKey); sess != nil && sess.Status == "idle" && sess.ActiveTurnID == "" && len(ff.replyCardsSnapshot()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	cards := ff.replyCardsSnapshot()
	if len(cards) == 0 {
		t.Fatal("expected failure terminal card to be sent")
	}
	foundReason := false
	for _, card := range cards {
		if strings.Contains(cardMarkdownContent(t, card), wantErr) {
			foundReason = true
			break
		}
	}
	if !foundReason {
		t.Fatalf("expected failure card to contain %q, got cards: %v", wantErr, cards)
	}
}

func TestDSHTurnEndErrorWithoutTurnStartShowsReasonOnTerminalCard(t *testing.T) {
	srv := startFakeDSHBridgeServer(t)
	a, ff := newTestDSHApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-dsh-err-2",
		ChatID:    "chat-dsh-err-nostart",
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "hi",
	}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatID:                  msg.ChatID,
		ChatType:                msg.ChatType,
		OwnerUserID:             msg.UserID,
		WorkspaceID:             "default",
		ActiveThreadID:          "dsh-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	a.HandleFeishuMessage(msg)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.prompts)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	wantErr := "provider quota exceeded"
	srv.pushNotification("session/event", dshrpc.SessionEventWire{
		SessionID: "dsh-sess-1",
		Seq:       30,
		Time:      time.Now().UnixMilli(),
		Type:      "turn/end",
		Data:      json.RawMessage(`{"turn":5,"reason":{"kind":"error","error":{"message":"` + wantErr + `","code":"QUOTA"}}}`),
	})

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sess := a.State().Session(sessionKey); sess != nil && sess.Status == "idle" && sess.ActiveTurnID == "" && len(ff.replyCardsSnapshot()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	cards := ff.replyCardsSnapshot()
	if len(cards) == 0 {
		t.Fatal("expected failure terminal card to be sent")
	}
	foundReason := false
	for _, card := range cards {
		if strings.Contains(cardMarkdownContent(t, card), wantErr) {
			foundReason = true
			break
		}
	}
	if !foundReason {
		t.Fatalf("expected failure card to contain %q, got cards: %v", wantErr, cards)
	}
}
