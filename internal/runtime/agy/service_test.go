package agyruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/agyrpc"
	"feidex/internal/config"
)

type fakeTurnStream struct {
	mu        sync.Mutex
	completed []turnitem.ProtocolItem
	errors    []string
}

func (f *fakeTurnStream) NoteTurnItemStarted(_, _ string, _ turnitem.ProtocolItem) {}
func (f *fakeTurnStream) RecordTurnError(_, _, msg string) {
	f.mu.Lock()
	f.errors = append(f.errors, msg)
	f.mu.Unlock()
}
func (f *fakeTurnStream) CompleteTurnItem(_ context.Context, _, _ string, item turnitem.ProtocolItem) {
	f.mu.Lock()
	f.completed = append(f.completed, item)
	f.mu.Unlock()
}

func TestServiceSteerHandoffAskQuestionAndPermissionApproval(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var writeMu sync.Mutex
	sendServer := func(v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		writeMu.Lock()
		_, _ = s2cW.Write(raw)
		writeMu.Unlock()
	}

	permReplyCh := make(chan string, 1)
	var firstPromptID any
	var firstPromptMu sync.Mutex
	firstPromptStarted := make(chan struct{}, 1)

	go func() {
		defer s2cW.Close()
		scanner := bufio.NewScanner(c2sR)
		for scanner.Scan() {
			var msg map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				continue
			}
			method, _ := msg["method"].(string)
			id := msg["id"]
			switch method {
			case "initialize":
				sendServer(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.21"},
					},
				})
			case "session/new":
				sendServer(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"sessionId": "agy-sess-1",
						"configOptions": []map[string]any{
							{"id": "model", "currentValue": "gemini-4-neon", "options": []map[string]any{{"value": "gemini-4-neon", "name": "Gemini 4 Neon"}}},
							{"id": "thought_level", "currentValue": "high", "options": []map[string]any{{"value": "low"}, {"value": "high"}}},
							{"id": "mode", "currentValue": "default", "options": []map[string]any{{"value": "default"}, {"value": "plan"}}},
						},
					},
				})
			case "session/prompt":
				params, _ := msg["params"].(map[string]any)
				promptList, _ := params["prompt"].([]any)
				text := ""
				if len(promptList) > 0 {
					if blk, ok := promptList[0].(map[string]any); ok {
						text, _ = blk["text"].(string)
					}
				}
				switch text {
				case "start-long":
					firstPromptMu.Lock()
					firstPromptID = id
					firstPromptMu.Unlock()
					// Request permission before continuing
					sendServer(map[string]any{
						"jsonrpc": "2.0",
						"id":      500,
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": "agy-sess-1",
							"toolCall":  map[string]any{"toolCallId": "tc-1", "name": "run_command", "title": "sleep 3"},
							"options": []map[string]any{
								{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
								{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
							},
						},
					})
					firstPromptStarted <- struct{}{}
				case "steer-now":
					// Mimic real agy acp steer handoff: resolve first prompt immediately,
					// then finish steered prompt with steered reply.
					firstPromptMu.Lock()
					oldID := firstPromptID
					firstPromptMu.Unlock()
					sendServer(map[string]any{"jsonrpc": "2.0", "id": oldID, "result": map[string]any{"stopReason": "end_turn"}})
					go func(steerID any) {
						<-permReplyCh
						sendServer(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "agy-sess-1",
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "STEERED_OK"}},
							},
						})
						sendServer(map[string]any{"jsonrpc": "2.0", "id": steerID, "result": map[string]any{"stopReason": "end_turn"}})
					}(id)
				case "ask-me":
					sendServer(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "agy-sess-1",
							"update": map[string]any{
								"sessionUpdate": "tool_call_update",
								"toolCallId":    "ask-1",
								"name":          "ask_question",
								"status":        "pending",
								"args": map[string]any{
									"questions": []map[string]any{
										{"question": "Pick color", "options": []string{"Red", "Blue"}, "is_multi_select": false},
									},
								},
							},
						},
					})
					sendServer(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				case "Blue":
					sendServer(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "agy-sess-1",
							"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "CHOSEN:Blue"}},
						},
					})
					sendServer(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				}
			default:
				if id != nil && method == "" {
					if res, ok := msg["result"].(map[string]any); ok {
						if outcome, ok := res["outcome"].(map[string]any); ok {
							if opt, ok := outcome["optionId"].(string); ok {
								permReplyCh <- opt
							}
						}
					}
				}
			}
		}
	}()

	turnFinished := make(chan string, 4)
	steerFinished := make(chan string, 2)
	approvalDelivered := make(chan string, 2)
	questionDelivered := make(chan string, 2)
	stream := &fakeTurnStream{}

	svc := NewService(Deps{
		Cfg: config.Default().AGY,
		ClientFactory: func(ctx context.Context, opts agyrpc.ClientOptions) (*agyrpc.Client, error) {
			return agyrpc.NewClientFromStreams(ctx, c2sW, s2cR, func() error {
				_ = c2sW.Close()
				_ = c2sR.Close()
				return nil
			}, opts)
		},
		Lifecycle: LifecycleDeps{
			FinishTurn: func(_, turnID, status string) {
				turnFinished <- turnID + ":" + status
			},
			FinishSteerSubmission: func(subID, status string) {
				steerFinished <- subID + ":" + status
			},
		},
		TurnStream: stream,
		Interactive: InteractiveDeps{
			DeliverApproval: func(_ context.Context, _, _, _, reqID string, _ agyrpc.PermissionRequestParams) {
				approvalDelivered <- reqID
			},
			DeliverUserQuestion: func(_ context.Context, _, _, _, reqID string, _ agyrpc.AskQuestionInput) {
				questionDelivered <- reqID
			},
		},
	})
	defer svc.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sid, err := svc.EnsureSession(ctx, "chat-1", &config.Workspace{ID: "default", Cwd: "/tmp"}, "", "")
	if err != nil {
		t.Fatalf("EnsureSession() error = %v", err)
	}
	if sid != "agy-sess-1" {
		t.Fatalf("sessionID = %q, want agy-sess-1", sid)
	}

	// 1. Start turn, trigger approval, send mid-turn steer, approve permission -> single turn finishes with STEERED_OK.
	if err := svc.StartTurn(ctx, "chat-1", sid, "turn-1", "start-long", nil); err != nil {
		t.Fatalf("StartTurn() error = %v", err)
	}
	<-firstPromptStarted
	permReqID := <-approvalDelivered

	if err := svc.StartSteerTurn(ctx, "chat-1", sid, "turn-1", "steer-now", "sub-steer-1", nil); err != nil {
		t.Fatalf("StartSteerTurn() error = %v", err)
	}
	// Ensure first prompt handoff does NOT prematurely finish turn-1
	select {
	case got := <-turnFinished:
		t.Fatalf("turn finished prematurely on steer handoff: %s", got)
	case <-time.After(80 * time.Millisecond):
	}

	if err := svc.ResolveApproval(permReqID, "approval.command.accept"); err != nil {
		t.Fatalf("ResolveApproval() error = %v", err)
	}
	if got := <-turnFinished; got != "turn-1:completed" {
		t.Fatalf("turnFinished = %q, want turn-1:completed", got)
	}
	if got := <-steerFinished; got != "sub-steer-1:completed" {
		t.Fatalf("steerFinished = %q, want sub-steer-1:completed", got)
	}

	// 2. Ask question pauses turn without completing until ResolveUserInput sends "Blue".
	if err := svc.StartTurn(ctx, "chat-1", sid, "turn-2", "ask-me", nil); err != nil {
		t.Fatalf("StartTurn(ask-me) error = %v", err)
	}
	askReqID := <-questionDelivered
	select {
	case got := <-turnFinished:
		t.Fatalf("turn-2 finished prematurely while ask_question pending: %s", got)
	case <-time.After(80 * time.Millisecond):
	}
	if err := svc.ResolveUserInput(askReqID, map[string]string{"Pick color": "Blue"}); err != nil {
		t.Fatalf("ResolveUserInput() error = %v", err)
	}
	if got := <-turnFinished; got != "turn-2:completed" {
		t.Fatalf("turn-2 finished = %q, want turn-2:completed", got)
	}
}

func TestMergeAndMapAGYToolCallUpdatePreservesInputAndKind(t *testing.T) {
	started := agyrpc.SessionUpdate{
		SessionUpdate: "tool_call",
		ToolCallID:    "tc-read-1",
		Name:          "read_file",
		Title:         "Read service.go",
		Kind:          "read",
		Status:        "in_progress",
		RawInput:      json.RawMessage(`{"Path":"/repo/internal/runtime/agy/service.go"}`),
	}
	completed := agyrpc.SessionUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallID:    "tc-read-1",
		Status:        "completed",
		RawOutput:     json.RawMessage(`{"output":"package agy"}`),
	}
	merged := mergeToolCallUpdate(started, completed)
	item := mapToolCallToProtocolItem("tc-read-1", merged)
	if item.Raw["type"] != "dynamicToolCall" {
		t.Fatalf("type = %v, want dynamicToolCall", item.Raw["type"])
	}
	if item.Raw["tool"] != "read_file" {
		t.Fatalf("tool = %v, want read_file", item.Raw["tool"])
	}
	if item.Raw["kind"] != "read" {
		t.Fatalf("kind = %v, want read", item.Raw["kind"])
	}
	input, _ := item.Raw["input"].(map[string]any)
	if input["Path"] != "/repo/internal/runtime/agy/service.go" {
		t.Fatalf("input = %#v, want Path preserved", item.Raw["input"])
	}
	if item.Raw["output"] != "package agy" {
		t.Fatalf("output = %v, want package agy", item.Raw["output"])
	}
}

func TestHandleSessionUpdateFlushesCommentaryAtEventBoundaries(t *testing.T) {
	stream := &fakeTurnStream{}
	var askDelivered []string
	svc := NewService(Deps{
		Context:    func() context.Context { return context.Background() },
		TurnStream: stream,
		Interactive: InteractiveDeps{
			DeliverUserQuestion: func(_ context.Context, _, _, _, reqID string, _ agyrpc.AskQuestionInput) {
				askDelivered = append(askDelivered, reqID)
			},
		},
	})

	const (
		sessionKey = "chat-seg"
		sessionID  = "agy-sess-seg"
		turnID     = "turn-seg"
	)
	svc.sessionsByKey[sessionKey] = &sessionState{
		SessionKey:   sessionKey,
		SessionID:    sessionID,
		ActiveTurnID: turnID,
		ToolStarted:  make(map[string]bool),
		ToolCalls:    make(map[string]agyrpc.SessionUpdate),
	}
	svc.sessionKeyByID[sessionID] = sessionKey

	sendText := func(kind, text string) {
		raw, _ := json.Marshal(map[string]any{"type": "text", "text": text})
		svc.handleSessionUpdate(agyrpc.SessionUpdateParams{
			SessionID: sessionID,
			Update: agyrpc.SessionUpdate{
				SessionUpdate: kind,
				Content:       raw,
			},
		})
	}

	// Step 1: assistant progress message followed by a tool call -> flushed as commentary before tool.
	sendText("agent_message_chunk", "已开始执行部署。")
	svc.handleSessionUpdate(agyrpc.SessionUpdateParams{
		SessionID: sessionID,
		Update: agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-1",
			Name:          "run_command",
			Kind:          "execute",
			Status:        "in_progress",
			Title:         "deploy.sh",
		},
	})

	// Step 2: assistant progress message followed by next thinking phase -> flushed as commentary.
	sendText("agent_message_chunk", "前 4 台已完成。")
	sendText("agent_thought_chunk", "checking 5th host")

	// Step 3: assistant final message followed by usage_update -> MUST remain buffered for final_answer.
	sendText("agent_message_chunk", "全部 5 台已完成。")
	svc.handleSessionUpdate(agyrpc.SessionUpdateParams{
		SessionID: sessionID,
		Update: agyrpc.SessionUpdate{
			SessionUpdate: "usage_update",
			Used:          1200,
			Size:          200000,
		},
	})

	stream.mu.Lock()
	completed := append([]turnitem.ProtocolItem(nil), stream.completed...)
	stream.mu.Unlock()

	var commentary []string
	var reasoning []string
	for _, it := range completed {
		switch it.Raw["type"] {
		case "agentMessage":
			if it.Raw["phase"] != "commentary" {
				t.Fatalf("unexpected phase before turn end: %+v", it.Raw)
			}
			commentary = append(commentary, it.Raw["text"].(string))
		case "reasoning":
			switch sum := it.Raw["summary"].(type) {
			case []string:
				if len(sum) > 0 {
					reasoning = append(reasoning, sum[0])
				}
			case []any:
				if len(sum) > 0 {
					if s, ok := sum[0].(string); ok {
						reasoning = append(reasoning, s)
					}
				}
			}
		}
	}
	if len(commentary) != 2 || commentary[0] != "已开始执行部署。" || commentary[1] != "前 4 台已完成。" {
		t.Fatalf("commentary flushed = %#v, want 2 separate segments", commentary)
	}
	if len(reasoning) != 1 || reasoning[0] != "checking 5th host" {
		t.Fatalf("reasoning flushed = %#v, want [checking 5th host]", reasoning)
	}

	// Verify final message is still buffered (not flushed by usage_update) and isolated from earlier segments.
	svc.mu.Lock()
	remaining := strings.TrimSpace(svc.sessionsByKey[sessionKey].AssistantText.String())
	svc.mu.Unlock()
	if remaining != "全部 5 台已完成。" {
		t.Fatalf("remaining final buffer = %q, want %q", remaining, "全部 5 台已完成。")
	}

	// Also verify ask_question boundary flushes preceding commentary before delivering question card.
	svc.handleSessionUpdate(agyrpc.SessionUpdateParams{
		SessionID: sessionID,
		Update: agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-ask",
			Name:          "ask_question",
			Status:        "pending",
			Args:          json.RawMessage(`{"questions":[{"question":"Continue?","options":["Yes","No"]}]}`),
		},
	})
	if len(askDelivered) != 1 {
		t.Fatalf("askDelivered = %v, want 1", askDelivered)
	}
	stream.mu.Lock()
	last := stream.completed[len(stream.completed)-1]
	stream.mu.Unlock()
	if last.Raw["type"] != "agentMessage" || last.Raw["phase"] != "commentary" || last.Raw["text"] != "全部 5 台已完成。" {
		t.Fatalf("expected commentary flushed before ask_question, got %+v", last.Raw)
	}
}

func TestServiceRefreshResetsSessionsAndIgnoresStaleOldDisconnect(t *testing.T) {
	type fakeServer struct {
		version      string
		mu           sync.Mutex
		methods      []string
		onDisconnect func(error)
	}

	var servers []*fakeServer
	startFake := func(version string) (*fakeServer, func(context.Context, agyrpc.ClientOptions) (*agyrpc.Client, error)) {
		fs := &fakeServer{version: version}
		factory := func(ctx context.Context, opts agyrpc.ClientOptions) (*agyrpc.Client, error) {
			fs.onDisconnect = opts.OnDisconnect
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
				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					fs.mu.Lock()
					fs.methods = append(fs.methods, method)
					fs.mu.Unlock()
					switch method {
					case "initialize":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"protocolVersion": 1,
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": fs.version},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "agy-sess-1"},
						})
					case "session/resume":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{},
						})
					}
				}
			}()
			return agyrpc.NewClientFromStreams(ctx, c2sW, s2cR, func() error {
				_ = c2sW.Close()
				_ = s2cW.Close()
				return nil
			}, opts)
		}
		return fs, factory
	}

	s1, f1 := startFake("1.5.32")
	s2, f2 := startFake("1.5.33")
	servers = append(servers, s1, s2)
	callIndex := 0

	svc := NewService(Deps{
		Cfg: config.AGYConfig{Command: "agy"},
		ClientFactory: func(ctx context.Context, opts agyrpc.ClientOptions) (*agyrpc.Client, error) {
			defer func() { callIndex++ }()
			if callIndex == 0 {
				return f1(ctx, opts)
			}
			return f2(ctx, opts)
		},
	})
	defer svc.Close()

	ws := &config.Workspace{ID: "ws-1", Cwd: t.TempDir()}
	sid, err := svc.EnsureSession(context.Background(), "chat:1", ws, "", "")
	if err != nil {
		t.Fatalf("EnsureSession(1) error = %v", err)
	}
	if sid != "agy-sess-1" {
		t.Fatalf("session id = %q, want agy-sess-1", sid)
	}

	switched, err := svc.Refresh(context.Background())
	if err != nil || !switched {
		t.Fatalf("Refresh() = (%v, %v), want (true, nil)", switched, err)
	}
	if status := svc.Status(); !status.Connected || status.AgentVersion != "1.5.33" {
		t.Fatalf("Status() after Refresh = %+v, want connected 1.5.33", status)
	}

	// Simulate a delayed disconnect event from the replaced old client.
	if s1.onDisconnect == nil {
		t.Fatal("expected s1 onDisconnect callback")
	}
	s1.onDisconnect(io.EOF)
	if status := svc.Status(); !status.Connected || status.AgentVersion != "1.5.33" {
		t.Fatalf("stale old disconnect clobbered new client: %+v", status)
	}

	// Next EnsureSession must re-open the session on server 2 via session/resume
	// instead of hitting a stale in-memory fast path from server 1.
	sid2, err := svc.EnsureSession(context.Background(), "chat:1", ws, "agy-sess-1", "")
	if err != nil {
		t.Fatalf("EnsureSession(2) after Refresh error = %v", err)
	}
	if sid2 != "agy-sess-1" {
		t.Fatalf("session id after Refresh = %q, want agy-sess-1", sid2)
	}
	servers[1].mu.Lock()
	gotMethods := append([]string(nil), servers[1].methods...)
	servers[1].mu.Unlock()
	foundResume := false
	for _, m := range gotMethods {
		if m == "session/resume" {
			foundResume = true
			break
		}
	}
	if !foundResume {
		t.Fatalf("server 2 methods = %v, want session/resume after Refresh", gotMethods)
	}
}

func TestMapAGYRunCommandExtractsDescriptionAndAvoidsRawTitleLeak(t *testing.T) {
	t.Run("merges_completed_empty_args_and_preserves_summary", func(t *testing.T) {
		cmdLine := "echo line1\necho line2"
		started := agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-cmd-1",
			Name:          "run_command",
			Title:         cmdLine,
			Kind:          "execute",
			Status:        "in_progress",
			Args:          json.RawMessage(`{"CommandLine":"echo line1\necho line2","toolSummary":"Print two lines"}`),
		}
		completed := agyrpc.SessionUpdate{
			SessionUpdate: "tool_call_update",
			ToolCallID:    "tc-cmd-1",
			Status:        "completed",
			Args:          json.RawMessage(`{}`),
			RawOutput:     json.RawMessage(`{"output":"ok"}`),
		}
		item := mapToolCallToProtocolItem("tc-cmd-1", mergeToolCallUpdate(started, completed))
		if item.Raw["type"] != "commandExecution" {
			t.Fatalf("type = %v, want commandExecution", item.Raw["type"])
		}
		if item.Raw["command"] != cmdLine {
			t.Fatalf("command = %q, want %q", item.Raw["command"], cmdLine)
		}
		if item.Raw["description"] != "Print two lines" {
			t.Fatalf("description = %v, want %q", item.Raw["description"], "Print two lines")
		}
		if item.Raw["aggregatedOutput"] != "ok" {
			t.Fatalf("aggregatedOutput = %v, want %q", item.Raw["aggregatedOutput"], "ok")
		}
	})

	t.Run("raw_input_fallback_for_description_and_cwd", func(t *testing.T) {
		started := agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-cmd-2",
			Name:          "default_api:run_command",
			Status:        "completed",
			RawInput:      json.RawMessage(`{"command":"go test ./...","description":"Run unit tests","Cwd":"/workspace/project"}`),
		}
		item := mapToolCallToProtocolItem("tc-cmd-2", started)
		if item.Raw["type"] != "commandExecution" {
			t.Fatalf("type = %v, want commandExecution", item.Raw["type"])
		}
		if item.Raw["command"] != "go test ./..." {
			t.Fatalf("command = %v, want %q", item.Raw["command"], "go test ./...")
		}
		if item.Raw["description"] != "Run unit tests" {
			t.Fatalf("description = %v, want %q", item.Raw["description"], "Run unit tests")
		}
		if item.Raw["cwd"] != "/workspace/project" {
			t.Fatalf("cwd = %v, want %q", item.Raw["cwd"], "/workspace/project")
		}
	})

	t.Run("omits_description_when_multiline_title_matches_command", func(t *testing.T) {
		cmdLine := "echo step1\necho step2"
		started := agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-cmd-3",
			Name:          "run_command",
			Title:         cmdLine,
			Kind:          "execute",
			Status:        "completed",
			Args:          json.RawMessage(`{"CommandLine":"echo step1\necho step2"}`),
		}
		item := mapToolCallToProtocolItem("tc-cmd-3", started)
		if _, exists := item.Raw["description"]; exists {
			t.Fatalf("expected description omitted, got %v", item.Raw["description"])
		}
	})

	t.Run("uses_distinct_single_line_title_as_description", func(t *testing.T) {
		started := agyrpc.SessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    "tc-cmd-4",
			Name:          "run_command",
			Title:         "Check port availability",
			Kind:          "execute",
			Status:        "completed",
			Args:          json.RawMessage(`{"CommandLine":"ss -tlnp"}`),
		}
		item := mapToolCallToProtocolItem("tc-cmd-4", started)
		if item.Raw["command"] != "ss -tlnp" {
			t.Fatalf("command = %v, want %q", item.Raw["command"], "ss -tlnp")
		}
		if item.Raw["description"] != "Check port availability" {
			t.Fatalf("description = %v, want %q", item.Raw["description"], "Check port availability")
		}
	})
}
