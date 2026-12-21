package feishuapp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"feidex/internal/adapter/feishu/turn"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/agyrpc"
	appautoretry "feidex/internal/application/autoretry"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	"feidex/internal/feishu"
	agyruntime "feidex/internal/runtime/agy"
)

type fakeAGYACPServer struct {
	mu                 sync.Mutex
	clientOpts         []agyrpc.ClientOptions
	configChanges      []agyrpc.SessionSetConfigOptionParams
	prompts            []string
	cancels            []string
	permissionReplies  []string
	mode               string
	model              string
	thoughtLevel       string
	firstPromptID      any
	firstPromptSend    func(any)
	firstPromptReadyCh chan struct{}
	permissionReplyCh  chan string
	steeredDoneCh      chan struct{}
}

func newFakeAGYACPServer() *fakeAGYACPServer {
	return &fakeAGYACPServer{
		mode:               "default",
		model:              "gemini-4-neon",
		thoughtLevel:       "medium",
		firstPromptReadyCh: make(chan struct{}, 2),
		permissionReplyCh:  make(chan string, 4),
		steeredDoneCh:      make(chan struct{}, 2),
	}
}

func (s *fakeAGYACPServer) clientFactory(ctx context.Context, opts agyrpc.ClientOptions) (*agyrpc.Client, error) {
	s.mu.Lock()
	s.clientOpts = append(s.clientOpts, opts)
	s.mu.Unlock()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var writeMu sync.Mutex
	send := func(v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		writeMu.Lock()
		_, _ = s2cW.Write(raw)
		writeMu.Unlock()
	}

	go func() {
		defer s2cW.Close()
		scanner := bufio.NewScanner(c2sR)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			method, _ := msg["method"].(string)
			id := msg["id"]
			params, _ := msg["params"].(map[string]any)

			// Client response to a server request (session/request_permission)
			if method == "" && id != nil {
				if res, ok := msg["result"].(map[string]any); ok {
					if outcome, ok := res["outcome"].(map[string]any); ok {
						if optID, ok := outcome["optionId"].(string); ok {
							s.mu.Lock()
							s.permissionReplies = append(s.permissionReplies, optID)
							s.mu.Unlock()
							select {
							case s.permissionReplyCh <- optID:
							default:
							}
						}
					}
				}
				continue
			}

			switch method {
			case "initialize":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.21-test"},
						"agentCapabilities": map[string]any{
							"loadSession":        true,
							"promptCapabilities": map[string]any{"image": true},
						},
					},
				})
			case "session/list":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"sessions": []map[string]any{
							{"sessionId": "agy-sess-1", "title": "Shared AGY Session", "cwd": "/tmp/ws", "updatedAt": time.Now().Format(time.RFC3339)},
						},
					},
				})
			case "session/new", "session/load", "session/resume":
				sessionID := "agy-sess-1"
				if sid, ok := params["sessionId"].(string); ok && strings.TrimSpace(sid) != "" {
					sessionID = sid
				}
				if method == "session/load" {
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "user_message_chunk",
								"content":       map[string]any{"type": "text", "text": "hello from cli"},
							},
						},
					})
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "hi from agy"},
							},
						},
					})
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "available_commands_update",
							"availableCommands": []map[string]any{
								{"name": "code-review", "description": "Review code changes"},
								{"name": "compact", "description": "Compact context"},
							},
						},
					},
				})
				s.mu.Lock()
				curModel, curEffort, curMode := s.model, s.thoughtLevel, s.mode
				s.mu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"sessionId": sessionID,
						"configOptions": []map[string]any{
							{
								"id": "model", "name": "Model", "currentValue": curModel,
								"options": []map[string]any{
									{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
									{"value": "gemini-3-flash", "name": "Gemini 3 Flash"},
								},
							},
							{
								"id": "thought_level", "name": "Thought Level", "currentValue": curEffort,
								"options": []map[string]any{
									{"value": "low", "name": "Low"},
									{"value": "medium", "name": "Medium"},
									{"value": "high", "name": "High"},
								},
							},
							{
								"id": "mode", "name": "Mode", "currentValue": curMode,
								"options": []map[string]any{
									{"value": "default", "name": "Default"},
									{"value": "plan", "name": "Plan"},
								},
							},
						},
					},
				})
			case "session/set_config_option":
				var p agyrpc.SessionSetConfigOptionParams
				raw, _ := json.Marshal(params)
				_ = json.Unmarshal(raw, &p)
				s.mu.Lock()
				s.configChanges = append(s.configChanges, p)
				switch p.ConfigID {
				case "mode":
					s.mode = p.Value
				case "model":
					s.model = p.Value
				case "thought_level":
					s.thoughtLevel = p.Value
				}
				curModel, curEffort, curMode := s.model, s.thoughtLevel, s.mode
				s.mu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"configOptions": []map[string]any{
							{"id": "model", "currentValue": curModel},
							{"id": "thought_level", "currentValue": curEffort},
							{"id": "mode", "currentValue": curMode},
						},
					},
				})
			case "session/cancel":
				sid, _ := params["sessionId"].(string)
				s.mu.Lock()
				s.cancels = append(s.cancels, sid)
				s.mu.Unlock()
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
			case "session/prompt":
				sid, _ := params["sessionId"].(string)
				text := ""
				if list, ok := params["prompt"].([]any); ok && len(list) > 0 {
					if blk, ok := list[0].(map[string]any); ok {
						text, _ = blk["text"].(string)
					}
				}
				s.mu.Lock()
				s.prompts = append(s.prompts, text)
				s.mu.Unlock()

				switch {
				case text == "trigger_approval":
					go func(reqID any, sessionID string) {
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      701,
							"method":  "session/request_permission",
							"params": map[string]any{
								"sessionId": sessionID,
								"toolCall":  map[string]any{"toolCallId": "tc-appr-1", "name": "run_command", "title": "go test ./..."},
								"options": []map[string]any{
									{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
									{"optionId": "allow_always", "name": "Always allow", "kind": "allow_always"},
									{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
								},
							},
						})
						// Wait for approval decision before completing turn.
						select {
						case opt := <-s.permissionReplyCh:
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sessionID,
									"update": map[string]any{
										"sessionUpdate": "agent_message_chunk",
										"content":       map[string]any{"type": "text", "text": "Approved with " + opt},
									},
								},
							})
						case <-time.After(4 * time.Second):
						}
						send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
					}(id, sid)
				case text == "trigger_ask_question":
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "tool_call_update",
								"toolCallId":    "tc-ask-1",
								"name":          "ask_question",
								"status":        "pending",
								"args": map[string]any{
									"questions": []map[string]any{
										{"question": "Deploy target?", "options": []string{"Staging", "Prod"}, "is_multi_select": false},
									},
								},
							},
						},
					})
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				case text == "trigger_steer_base":
					s.mu.Lock()
					s.firstPromptID = id
					s.firstPromptSend = send
					s.mu.Unlock()
					select {
					case s.firstPromptReadyCh <- struct{}{}:
					default:
					}
				case text == "steer_redirect":
					s.mu.Lock()
					oldID := s.firstPromptID
					oldSend := s.firstPromptSend
					s.mu.Unlock()
					if oldID != nil && oldSend != nil {
						oldSend(map[string]any{"jsonrpc": "2.0", "id": oldID, "result": map[string]any{"stopReason": "end_turn"}})
					}
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "Steered successfully"},
							},
						},
					})
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					select {
					case s.steeredDoneCh <- struct{}{}:
					default:
					}
				default:
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "Reply to: " + text},
							},
						},
					})
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				}
			default:
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"error":   map[string]any{"code": -32601, "message": "method not found: " + method},
				})
			}
		}
	}()

	return agyrpc.NewClientFromStreams(ctx, c2sW, s2cR, func() error {
		_ = c2sW.Close()
		_ = c2sR.Close()
		return nil
	}, opts)
}

func newTestAGYApp(t *testing.T, srv *fakeAGYACPServer) (*Frontend, *fakeFeishuClient) {
	t.Helper()
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Backend = domainbackend.BackendAGY
	recomposeTestApp(a)
	selectBackendForTest(a, domainbackend.BackendAGY)

	pendingCards := NewPendingCardDeliveryService(PendingCardDeliveryInputs{
		Interactions: a.bindings.InteractionDelivery,
		Lifecycle:    &a.runtimeOwner.Lifecycle,
		Frontend:     identity.FrontendID(a.FrontendID()),
		Deduper:      a.runtimeOwner.EffectDeduper,
		Turns:        a.bindings.TurnPresentation,
		Runner:       *a.runtimeOwner.EffectRunner,
		Ready:        a.Feishu() != nil,
	})
	agyCore := agyruntime.NewService(AGYRuntimePorts(AGYRuntimePortInputs{
		Runtime:               a.BackendRuntimeDeps(),
		Config:                a.cfg.AGY,
		Feishu:                a.Feishu(),
		PendingCards:          pendingCards,
		PendingReplies:        a.bindings.PendingReplies,
		SubmissionLookup:      a.bindings.SubmissionLookup,
		ModelSnapshots:        a.bindings.ModelSnapshots,
		ModelAcknowledgements: a.bindings.ModelAcknowledgements,
		ItemContext:           a.bindings.ItemContext,
		TurnPresentation:      a.bindings.TurnPresentation,
		Turns:                 a.bindings.Turns,
		BackendFailure:        a.bindings.BackendFailure,
		Usage:                 a.bindings.Usage,
		ConversationQuery:     a.bindings.ConversationQuery,
		Conversations:         a.bindings.Conversations,
		AsyncRunner:           a.asyncRunner,
		ClientFactory:         srv.clientFactory,
	}))
	a.runtimeOwner.SetAGYCore(agyCore)
	t.Cleanup(func() {
		_ = agyCore.Close()
	})
	return a, ff
}

func TestAGYAndDSHDefaultPermissionConfig(t *testing.T) {
	cfg := config.Default()
	if !cfg.AGY.SkipPermissions() {
		t.Fatal("expected config.Default().AGY.SkipPermissions() == true")
	}
	if cfg.DSH.PermissionMode != "danger-full-access" {
		t.Fatalf("config.Default().DSH.PermissionMode = %q, want danger-full-access", cfg.DSH.PermissionMode)
	}

	falseVal := false
	cfg.AGY.DangerouslySkipPermissions = &falseVal
	if cfg.AGY.SkipPermissions() {
		t.Fatal("expected explicit dangerously_skip_permissions=false to disable skip permissions")
	}
}

func TestAGYBackendCommandsAndCapabilities(t *testing.T) {
	srv := newFakeAGYACPServer()
	a, ff := newTestAGYApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-agy-cmd-1",
		ChatID:    "chat-agy-1",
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
		ActiveThreadID:          "agy-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	// 1. /agy check & /agy reconnect
	if err := a.bindings.Commands.Handle(msg, "/agy check"); err != nil {
		t.Fatalf("/agy check: %v", err)
	}
	if err := a.bindings.Commands.Handle(msg, "/agy reconnect"); err != nil {
		t.Fatalf("/agy reconnect: %v", err)
	}
	status := a.runtimeOwner.AGYCore().Status()
	if !status.Connected {
		t.Fatal("expected AGYCore connected after /agy reconnect")
	}
	if !status.SkipPermissions {
		t.Fatal("expected AGYCore status.SkipPermissions == true by default")
	}
	srv.mu.Lock()
	if len(srv.clientOpts) == 0 || !srv.clientOpts[len(srv.clientOpts)-1].DangerouslySkipPermissions {
		srv.mu.Unlock()
		t.Fatalf("expected DangerouslySkipPermissions=true passed to ACP client, got %+v", srv.clientOpts)
	}
	srv.mu.Unlock()

	// Ensure session so config/skills are synced.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.runtimeOwner.AGYCore().EnsureSession(ctx, sessionKey, &a.cfg.Workspaces[0], "agy-sess-1", ""); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	// 2. /plan on & /plan off
	if err := a.bindings.Commands.Handle(msg, "/plan on"); err != nil {
		t.Fatalf("/plan on: %v", err)
	}
	srv.mu.Lock()
	modeAfterOn := srv.mode
	srv.mu.Unlock()
	if modeAfterOn != "plan" {
		t.Fatalf("AGY mode after /plan on = %q, want plan", modeAfterOn)
	}
	if err := a.bindings.Commands.Handle(msg, "/plan off"); err != nil {
		t.Fatalf("/plan off: %v", err)
	}
	srv.mu.Lock()
	modeAfterOff := srv.mode
	srv.mu.Unlock()
	if modeAfterOff != "default" {
		t.Fatalf("AGY mode after /plan off = %q, want default", modeAfterOff)
	}

	// 3. /compact
	if err := a.bindings.Commands.Handle(msg, "/compact"); err != nil {
		t.Fatalf("/compact: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	sawCompact := false
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		for _, p := range srv.prompts {
			if p == "/compact" {
				sawCompact = true
				break
			}
		}
		srv.mu.Unlock()
		if sawCompact {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawCompact {
		t.Fatalf("expected /compact prompt sent to AGY ACP, prompts = %v", srv.prompts)
	}

	// 4. /skills
	if err := a.bindings.Commands.Handle(msg, "/skills"); err != nil {
		t.Fatalf("/skills: %v", err)
	}

	// 5. /history
	if err := a.bindings.Commands.Handle(msg, "/history"); err != nil {
		t.Fatalf("/history: %v", err)
	}

	// 6. /model, /model set, /effort
	if err := a.bindings.Commands.Handle(msg, "/model"); err != nil {
		t.Fatalf("/model: %v", err)
	}
	if err := a.bindings.Commands.Handle(msg, "/model set gemini-3-flash"); err != nil {
		t.Fatalf("/model set: %v", err)
	}
	if got := a.cfg.AGY.Model; got != "gemini-3-flash" {
		t.Fatalf("AGY.Model = %q, want gemini-3-flash", got)
	}
	if err := a.bindings.Commands.Handle(msg, "/effort high"); err != nil {
		t.Fatalf("/effort high: %v", err)
	}
	if got := a.cfg.AGY.ReasoningEffort; got != "high" {
		t.Fatalf("AGY.ReasoningEffort = %q, want high", got)
	}

	// 7. /workspace permissions & /session permissions
	if err := a.bindings.Commands.Handle(msg, "/workspace permissions plan"); err != nil {
		t.Fatalf("/workspace permissions plan: %v", err)
	}
	if got := a.cfg.Workspaces[0].AGYPermissionMode; got != "plan" {
		t.Fatalf("workspace AGYPermissionMode = %q, want plan", got)
	}
	if err := a.bindings.Commands.Handle(msg, "/session permissions default"); err != nil {
		t.Fatalf("/session permissions: %v", err)
	}
	if sess := a.State().Session(sessionKey); sess == nil || sess.ActiveClaudePermissionMode != "default" {
		t.Fatalf("session permission = %+v", sess)
	}

	// 8. /goal
	if err := a.bindings.Commands.Handle(msg, "/goal ship agy backend"); err != nil {
		t.Fatalf("/goal: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	sawGoal := false
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		for _, p := range srv.prompts {
			if p == "/goal ship agy backend" {
				sawGoal = true
				break
			}
		}
		srv.mu.Unlock()
		if sawGoal {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawGoal {
		t.Fatalf("expected /goal prompt dispatched to AGY ACP, prompts = %v", srv.prompts)
	}

	if len(ff.replyCardsSnapshot()) == 0 {
		t.Fatal("expected Feishu reply cards from AGY commands")
	}
}

func TestAGYApprovalAskQuestionAndSteerFlow(t *testing.T) {
	srv := newFakeAGYACPServer()
	a, ff := newTestAGYApp(t, srv)

	msg := &feishu.InboundMessage{
		MessageID: "msg-agy-flow-1",
		ChatID:    "chat-agy-flow",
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
		ActiveThreadID:          "agy-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.runtimeOwner.AGYCore().EnsureSession(ctx, sessionKey, &a.cfg.Workspaces[0], "agy-sess-1", ""); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	// --- Part 1: Bidirectional session/request_permission -> Feishu approval card -> reply ---
	if err := a.runtimeOwner.AGYCore().StartTurn(ctx, sessionKey, "agy-sess-1", "agy-turn-appr", "trigger_approval", nil); err != nil {
		t.Fatalf("StartTurn(trigger_approval): %v", err)
	}
	var apprID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, p := range a.State().PendingRequests() {
			if p.Backend == domainbackend.BackendAGY && p.Kind == "command" && strings.TrimSpace(p.FeishuMsgID) != "" {
				apprID = p.ID
				break
			}
		}
		if apprID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if apprID == "" {
		t.Fatal("expected pending AGY command_approval card")
	}
	// Verify card includes accept_session button since fake ACP offered allow_always.
	ff.mu.Lock()
	allCards := append([]map[string]any(nil), ff.replyCards...)
	allCards = append(allCards, ff.sendCards...)
	ff.mu.Unlock()
	actions := map[string]bool{}
	edges := map[string]map[string]any{}
	for _, card := range allCards {
		extractCardActionEdges(card, actions, edges)
	}
	if !actions["approval.command.accept_session"] {
		t.Fatalf("expected AGY approval card to include approval.command.accept_session when allow_always option is present (cards=%d, actions=%v)", len(allCards), actions)
	}
	resp, err := newCardActionService(a).dispatch(&feishu.CardAction{
		ActionValue: map[string]any{"action": "approval.command.accept", "request_id": apprID, "session_key": sessionKey},
		UserID:      "user-1",
		ChatID:      msg.ChatID,
	})
	if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
		t.Fatalf("approval dispatch resp = %+v, err = %v", resp, err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.permissionReplies)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	srv.mu.Lock()
	replies := append([]string(nil), srv.permissionReplies...)
	srv.mu.Unlock()
	if len(replies) != 1 || replies[0] != "allow_once" {
		t.Fatalf("AGY permission replies = %v, want [allow_once]", replies)
	}

	// --- Part 2: ask_question tool_call -> Feishu quick user_input card -> answer continuation ---
	if err := a.runtimeOwner.AGYCore().StartTurn(ctx, sessionKey, "agy-sess-1", "agy-turn-ask", "trigger_ask_question", nil); err != nil {
		t.Fatalf("StartTurn(trigger_ask_question): %v", err)
	}
	var askID string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, p := range a.State().PendingRequests() {
			if p.Backend == domainbackend.BackendAGY && (p.Kind == "tool_request_user_input" || p.Kind == "tool_request_user_input_form") {
				askID = p.ID
				break
			}
		}
		if askID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if askID == "" {
		t.Fatal("expected pending AGY ask_question user input card")
	}
	askResp, err := newCardActionService(a).dispatch(&feishu.CardAction{
		ActionValue: map[string]any{
			"action":      "user_input.answer",
			"request_id":  askID,
			"question_id": "q0",
			"answer":      "Staging",
			"session_key": sessionKey,
		},
		UserID: "user-1",
		ChatID: msg.ChatID,
	})
	if err != nil || askResp == nil || askResp.Toast == nil || askResp.Toast.Type != "success" {
		t.Fatalf("ask_question answer dispatch resp = %+v, err = %v", askResp, err)
	}
	deadline = time.Now().Add(3 * time.Second)
	sawAnswerPrompt := false
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		for _, p := range srv.prompts {
			if strings.Contains(p, "Staging") {
				sawAnswerPrompt = true
				break
			}
		}
		srv.mu.Unlock()
		if sawAnswerPrompt {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawAnswerPrompt {
		t.Fatalf("expected ask_question answer prompt containing 'Staging', prompts = %v", srv.prompts)
	}

	// --- Part 3: Mid-turn Steer Handoff ---
	if err := a.runtimeOwner.AGYCore().StartTurn(ctx, sessionKey, "agy-sess-1", "agy-turn-steer", "trigger_steer_base", nil); err != nil {
		t.Fatalf("StartTurn(trigger_steer_base): %v", err)
	}
	select {
	case <-srv.firstPromptReadyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for base turn prompt")
	}
	if err := a.runtimeOwner.AGYCore().StartSteerTurn(ctx, sessionKey, "agy-sess-1", "agy-turn-steer", "steer_redirect", "sub-steer-1", nil); err != nil {
		t.Fatalf("StartSteerTurn: %v", err)
	}
	select {
	case <-srv.steeredDoneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for steered turn completion")
	}
	srv.mu.Lock()
	cancelCount := len(srv.cancels)
	srv.mu.Unlock()
	if cancelCount != 0 {
		t.Fatalf("steer handoff should not call session/cancel, got %d cancels", cancelCount)
	}
}

func TestAGYAutoRetrySkipsUnauthenticatedAndQuotaErrors(t *testing.T) {
	srv := newFakeAGYACPServer()
	a, _ := newTestAGYApp(t, srv)
	retry := a.bindings.AutoRetry
	retry.AutoRetryTracker().After = func(time.Duration, func()) appautoretry.DelayedTask { return &fakeDelayedTask{} }
	if err := retry.UpdateAutoRetryEnabled(true); err != nil {
		t.Fatalf("UpdateAutoRetryEnabled(true): %v", err)
	}

	key := a.configView().makeSessionKey(&feishu.InboundMessage{ChatID: "chat-agy-retry", ChatType: "p2p", UserID: "user-1"})
	sess := &conversation.Session{
		Key:                     key,
		ChatID:                  "chat-agy-retry",
		ChatType:                "p2p",
		OwnerUserID:             "user-1",
		WorkspaceID:             "default",
		ActiveThreadID:          "agy-sess-1",
		ActiveThreadWorkspaceID: "default",
		Status:                  "idle",
	}
	if err := a.State().SaveSession(sess); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	if retry.ObserveAutoRetryTerminal(key, "agy-sess-1", "failed", sess, nil, "", "agy acp rpc error (-32000): Authentication required") {
		t.Fatal("AGY unauthenticated error must not schedule auto-retry")
	}
	if retry.ObserveAutoRetryTerminal(key, "agy-sess-1", "failed", sess, nil, "", "You have exhausted your capacity on this model. Your quota will reset after 3h") {
		t.Fatal("AGY quota exhausted error must not schedule auto-retry")
	}
	if retry.HasPendingAutoRetry(key) || retry.HasBlockingAutoRetry(key) {
		t.Fatal("expected no pending/blocking auto-retry after AGY auth/quota failures")
	}

	if !retry.ObserveAutoRetryTerminal(key, "agy-sess-1", "failed", sess, nil, "", "agy acp rpc error (-32603): temporary network timeout") {
		t.Fatal("expected transient AGY failure to schedule auto-retry")
	}
	if !retry.HasPendingAutoRetry(key) {
		t.Fatal("expected pending auto-retry after transient AGY failure")
	}
}

func TestCompleteTurnItemProgressModeAGYRunCommandAndExitPlanMode(t *testing.T) {
	t.Run("suppresses_exit_plan_mode_and_shows_run_command_summaries", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		sub := seedActiveSubmission(t, a, "sess-agy-1", "thread-agy-1", "turn-agy-1")

		a.bindings.TurnPresentation.NoteTurnStarted("sess-agy-1", sub)
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-1", "turn-agy-1", "reason-1", turnitem.NewProtocolItemWithID("reason-1", map[string]any{
			"id":      "reason-1",
			"type":    "reasoning",
			"summary": []string{"Checking server configuration."},
		}))
		if len(ff.replyCards) != 1 {
			t.Fatalf("reply card count after reasoning = %d, want 1", len(ff.replyCards))
		}
		if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "思考中...") {
			t.Fatalf("initial working card body = %q, want to contain %q", body, "思考中...")
		}

		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-1", "turn-agy-1", "exit-1", turnitem.NewProtocolItemWithID("exit-1", map[string]any{
			"id":     "exit-1",
			"type":   "dynamicToolCall",
			"tool":   "exit_plan_mode",
			"status": "completed",
			"input":  map[string]any{"plan": "1. start server"},
		}))
		if len(ff.replyCards) != 1 || len(ff.patchedCards) != 0 {
			t.Fatalf("exit_plan_mode should not update working card: reply=%d patch=%d", len(ff.replyCards), len(ff.patchedCards))
		}
		if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "思考中...") || strings.Contains(body, "Exit plan mode") {
			t.Fatalf("working card body after exit_plan_mode = %q", body)
		}

		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-1", "turn-agy-1", "cmd-1", turnitem.NewProtocolItemWithID("cmd-1", map[string]any{
			"id":          "cmd-1",
			"type":        "commandExecution",
			"command":     "ss -tlnp",
			"description": "Check listening ports",
			"status":      "completed",
		}))
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-1", "turn-agy-1", "cmd-2", turnitem.NewProtocolItemWithID("cmd-2", map[string]any{
			"id":          "cmd-2",
			"type":        "commandExecution",
			"command":     "head -n 40 web/server.mjs",
			"description": "Inspect web server entrypoint",
			"status":      "completed",
		}))
		if len(ff.replyCards) != 1 || len(ff.patchedCards) != 2 {
			t.Fatalf("card counts after commands: reply=%d patch=%d", len(ff.replyCards), len(ff.patchedCards))
		}
		body := cardMarkdownContent(t, ff.patchedCards[1])
		for _, want := range []string{"Check listening ports", "Inspect web server entrypoint (`server.mjs`)"} {
			if !strings.Contains(body, want) {
				t.Fatalf("patched working card body %q missing %q", body, want)
			}
		}
		for _, unwanted := range []string{"思考中...", "Exit plan mode"} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("patched working card body %q should not contain %q", body, unwanted)
			}
		}
	})

	t.Run("reuses_reasoning_card_when_only_exit_plan_mode_precedes_final_answer", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		sub := seedActiveSubmission(t, a, "sess-agy-2", "thread-agy-2", "turn-agy-2")

		a.bindings.TurnPresentation.NoteTurnStarted("sess-agy-2", sub)
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-2", "turn-agy-2", "reason-2", turnitem.NewProtocolItemWithID("reason-2", map[string]any{
			"id":      "reason-2",
			"type":    "reasoning",
			"summary": []string{"Planning quick response."},
		}))
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-2", "turn-agy-2", "exit-2", turnitem.NewProtocolItemWithID("exit-2", map[string]any{
			"id":     "exit-2",
			"type":   "dynamicToolCall",
			"tool":   "exit_plan_mode",
			"status": "completed",
			"input":  map[string]any{"plan": "1. answer"},
		}))
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-agy-2", "turn-agy-2", "final-2", turnitem.NewProtocolItemWithID("final-2", map[string]any{
			"id":    "final-2",
			"type":  "agentMessage",
			"phase": "final_answer",
			"text":  "Server is listening on 192.0.2.10:8089.",
		}))

		if len(ff.replyCards) != 1 {
			t.Fatalf("reply card count = %d, want 1 (reasoning card reused)", len(ff.replyCards))
		}
		if len(ff.patchedCards) != 1 {
			t.Fatalf("patched card count = %d, want 1", len(ff.patchedCards))
		}
		if got := cardHeaderTitle(t, ff.patchedCards[0]); strings.Contains(got, turn.QuietWorkingCardTitle) {
			t.Fatalf("final card title = %q, should replace working card title", got)
		}
		if body := cardMarkdownContent(t, ff.patchedCards[0]); !strings.Contains(body, "Server is listening on 192.0.2.10:8089.") || strings.Contains(body, "Exit plan mode") {
			t.Fatalf("final card body = %q", body)
		}
	})
}
