package dshruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	dshadapter "feidex/internal/adapter/backend/dsh"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/config"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/dshrpc"
)

type recordingTurnStream struct {
	mu      sync.Mutex
	started []turnitem.ProtocolItem
	done    []turnitem.ProtocolItem
	errors  []string
}

func (r *recordingTurnStream) NoteTurnItemStarted(_, _ string, item turnitem.ProtocolItem) {
	r.mu.Lock()
	r.started = append(r.started, item)
	r.mu.Unlock()
}

func (r *recordingTurnStream) RecordTurnError(_, _, msg string) {
	r.mu.Lock()
	r.errors = append(r.errors, msg)
	r.mu.Unlock()
}

func (r *recordingTurnStream) CompleteTurnItem(_ context.Context, _, _ string, item turnitem.ProtocolItem) {
	r.mu.Lock()
	r.done = append(r.done, item)
	r.mu.Unlock()
}

func TestDSHServiceTurnLifecycleAndWebSync(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var serverConn net.Conn
	var connMu sync.Mutex
	sendNotif := func(method string, params any) {
		connMu.Lock()
		c := serverConn
		connMu.Unlock()
		if c == nil {
			return
		}
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"method":  method,
			"params":  params,
		})
		_, _ = c.Write(append(raw, '\n'))
	}

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		connMu.Lock()
		serverConn = conn
		connMu.Unlock()
		defer conn.Close()
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
				continue
			}
			reply := func(res any) {
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
				_, _ = conn.Write(append(b, '\n'))
			}
			switch req.Method {
			case "bridge/initialize":
				reply(map[string]any{"protocolVersion": 1, "bridgeVersion": "0.1.0", "capabilities": map[string]bool{"steer": true}})
			case "session/create":
				reply(map[string]any{"sessionId": "s-web-1", "cursor": -1})
			case "session/subscribe":
				reply(map[string]any{"subscribed": true, "sessionId": "s-web-1", "cursor": -1})
			case "session/prompt":
				reply(map[string]any{"accepted": true, "sessionId": "s-web-1", "requestId": "feidex-sub-1"})
			case "session/status":
				reply(map[string]any{"sessionId": "s-web-1", "active": true, "running": false, "cursor": 4})
			}
		}
	}()

	stream := &recordingTurnStream{}
	finishedCh := make(chan string, 4)
	adoptedCh := make(chan string, 4)

	svc := NewService(Deps{
		Cfg:        config.DSHConfig{SocketPath: sock, AutoStart: autoStartFlag(false)},
		TurnStream: stream,
		Lifecycle: LifecycleDeps{
			AdoptExternalTurn: func(_, _, _, sourceKind, preview string) *domainsubmission.Submission {
				adoptedCh <- sourceKind + ":" + preview
				return &domainsubmission.Submission{ID: "ext-1"}
			},
			FinishTurn: func(_, _, status string) {
				finishedCh <- status
			},
		},
	})
	defer svc.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sid, err := svc.EnsureSession(ctx, "feishu:chat-1", &config.Workspace{ID: "default", Cwd: "/tmp"}, "", "")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if sid != "s-web-1" {
		t.Fatalf("unexpected session id %q", sid)
	}

	// Simulate a turn initiated from DSH Web on the shared session!
	sendNotif("session/event", dshrpc.SessionEventWire{
		SessionID: "s-web-1", Seq: 0, Time: 1, Type: "turn/start",
		Data: json.RawMessage(`{"turn":1}`),
	})
	sendNotif("session/event", dshrpc.SessionEventWire{
		SessionID: "s-web-1", Seq: 1, Time: 2, Type: "user/message",
		Data: json.RawMessage(`{"id":"u1","content":[{"type":"text","text":"from web"}],"source":{"kind":"user"}}`),
	})
	sendNotif("session/event", dshrpc.SessionEventWire{
		SessionID: "s-web-1", Seq: 2, Time: 3, Type: "assistant/message",
		Data: json.RawMessage(`{"turn":1,"step":1,"message":{"id":"a1","content":[{"type":"text","text":"answer from dsh"}]}}`),
	})
	sendNotif("session/event", dshrpc.SessionEventWire{
		SessionID: "s-web-1", Seq: 3, Time: 4, Type: "turn/end",
		Data: json.RawMessage(`{"turn":1,"reason":{"kind":"completed"}}`),
	})

	select {
	case adopted := <-adoptedCh:
		if adopted != "web:from web" {
			t.Fatalf("unexpected adopted turn %q", adopted)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for external web turn adoption")
	}

	select {
	case status := <-finishedCh:
		if status != "completed" {
			t.Fatalf("unexpected finish status %q", status)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for turn finish")
	}

	stream.mu.Lock()
	defer stream.mu.Unlock()
	if len(stream.done) != 1 || stream.done[0].Raw["phase"] != "final_answer" || stream.done[0].Raw["text"] != "answer from dsh" {
		t.Fatalf("unexpected completed items: %+v", stream.done)
	}
}

func TestDSHServiceAdoptsSubagentNotificationTurn(t *testing.T) {
	stream := &recordingTurnStream{}
	adoptedCh := make(chan string, 1)
	finishedCh := make(chan string, 1)
	svc := NewService(Deps{
		Cfg:         config.DSHConfig{SocketPath: filepath.Join(t.TempDir(), "unused.sock"), AutoStart: autoStartFlag(false)},
		TurnStream:  stream,
		AsyncRunner: func(func()) {},
		Lifecycle: LifecycleDeps{
			AdoptExternalTurn: func(_, _, _, sourceKind, preview string) *domainsubmission.Submission {
				adoptedCh <- sourceKind + ":" + preview
				return &domainsubmission.Submission{ID: "ext-subagent"}
			},
			FinishTurn: func(_, _, status string) {
				finishedCh <- status
			},
		},
	})
	defer svc.Close()

	svc.mu.Lock()
	svc.sessionsByKey["feishu:chat-1"] = &sessionState{
		SessionKey:   "feishu:chat-1",
		SessionID:    "sess-1",
		LastSeq:      0,
		ToolCallByID: map[string]dshadapter.DecodedToolCall{},
	}
	svc.sessionKeyByID["sess-1"] = "feishu:chat-1"
	svc.mu.Unlock()

	// A background subagent message starts a fresh turn with no Feidex
	// submission; Feishu must adopt it so the reply reaches the chat.
	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1", Seq: 1, Time: 1, Type: "turn/start",
		Data: json.RawMessage(`{"turn":2}`),
	})
	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1", Seq: 2, Time: 2, Type: "user/message",
		Data: json.RawMessage(`{"id":"u2","content":[{"type":"text","text":"Agent audit-26-29 sent a message: done"}],"source":{"kind":"agent-message","form":"relay","senderSessionId":"child-1"}}`),
	})
	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1", Seq: 3, Time: 3, Type: "assistant/message",
		Data: json.RawMessage(`{"turn":2,"step":1,"message":{"id":"a2","content":[{"type":"text","text":"received the audit"}]}}`),
	})
	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1", Seq: 4, Time: 4, Type: "turn/end",
		Data: json.RawMessage(`{"turn":2,"reason":{"kind":"completed"}}`),
	})

	select {
	case adopted := <-adoptedCh:
		if adopted != "agent-message:Agent audit-26-29 sent a message: done" {
			t.Fatalf("unexpected adopted notification turn %q", adopted)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for subagent notification turn adoption")
	}

	select {
	case status := <-finishedCh:
		if status != "completed" {
			t.Fatalf("unexpected finish status %q", status)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for notification turn finish")
	}

	stream.mu.Lock()
	defer stream.mu.Unlock()
	if len(stream.done) != 1 || stream.done[0].Raw["phase"] != "final_answer" || stream.done[0].Raw["text"] != "received the audit" {
		t.Fatalf("unexpected completed items: %+v", stream.done)
	}
}

func TestBuildDSHToolItemCarriesShellDescriptionAndDynamicInput(t *testing.T) {
	callWire := func(name, args string) dshrpc.SessionEventWire {
		payload, err := json.Marshal(map[string]any{
			"turn": 1, "step": 1, "callId": "call-1", "name": name, "arguments": args,
		})
		if err != nil {
			t.Fatalf("marshal call: %v", err)
		}
		return dshrpc.SessionEventWire{Type: "tool/call", Data: payload}
	}

	tc, ok := dshadapter.DecodeToolCall(callWire("bash", `{"description":"  Run the tests  ","command":"go test ./..."}`))
	if !ok {
		t.Fatal("decode bash tool call")
	}
	started := buildDSHToolItem(tc, nil)
	if started.Type != "command_execution" {
		t.Fatalf("started item type = %q", started.Type)
	}
	startedRaw := started.MergedRaw()
	if startedRaw["command"] != "go test ./..." || startedRaw["status"] != "in_progress" {
		t.Fatalf("started raw = %#v", startedRaw)
	}
	if startedRaw["description"] != "Run the tests" {
		t.Fatalf("started description = %#v", startedRaw["description"])
	}

	resultWire := dshrpc.SessionEventWire{
		Type: "tool/result",
		Data: json.RawMessage(`{"turn":1,"step":1,"message":{"toolCallId":"call-1","toolName":"bash","content":[{"type":"text","text":"ok"}]}}`),
	}
	tr, ok := dshadapter.DecodeToolResult(resultWire)
	if !ok {
		t.Fatal("decode bash tool result")
	}
	completedRaw := buildDSHToolItem(tc, &tr).MergedRaw()
	if completedRaw["status"] != "completed" || completedRaw["aggregated_output"] != "ok" {
		t.Fatalf("completed raw = %#v", completedRaw)
	}
	if completedRaw["description"] != "Run the tests" {
		t.Fatalf("completed description = %#v", completedRaw["description"])
	}

	readCall, ok := dshadapter.DecodeToolCall(callWire("read", `{"file_path":"/tmp/y.go"}`))
	if !ok {
		t.Fatal("decode read tool call")
	}
	readRaw := buildDSHToolItem(readCall, nil).MergedRaw()
	if readRaw["type"] != "dynamic_tool_call" || readRaw["tool"] != "read" {
		t.Fatalf("read raw = %#v", readRaw)
	}
	input, _ := readRaw["input"].(map[string]any)
	if input["file_path"] != "/tmp/y.go" {
		t.Fatalf("read input = %#v", readRaw["input"])
	}

	patchArgs, _ := json.Marshal(map[string]any{
		"input": "*** Begin Patch\n*** Update File: /tmp/manager.go\n@@\n-old\n+new\n*** Add File: /tmp/latest.go\n+package install\n*** Delete File: /tmp/obsolete.go\n*** End Patch",
	})
	patchCall, ok := dshadapter.DecodeToolCall(callWire("apply_patch", string(patchArgs)))
	if !ok {
		t.Fatal("decode apply_patch tool call")
	}
	patchItem := buildDSHToolItem(patchCall, &tr)
	if patchItem.Type != "file_change" {
		t.Fatalf("apply_patch item type = %q, want file_change", patchItem.Type)
	}
	patchRaw := patchItem.MergedRaw()
	changes, _ := patchRaw["changes"].([]any)
	if len(changes) != 3 {
		t.Fatalf("apply_patch changes = %#v, want 3 entries", patchRaw["changes"])
	}
}

func TestDSHServiceConsumesLLMRetryEvent(t *testing.T) {
	stream := &recordingTurnStream{}
	svc := NewService(Deps{
		Cfg:        config.DSHConfig{SocketPath: filepath.Join(t.TempDir(), "unused.sock"), AutoStart: autoStartFlag(false)},
		TurnStream: stream,
	})
	defer svc.Close()

	svc.mu.Lock()
	svc.sessionsByKey["feishu:chat-1"] = &sessionState{
		SessionKey:       "feishu:chat-1",
		SessionID:        "sess-1",
		LastSeq:          0,
		ActiveTurnID:     "dsh-turn-sess-1-3",
		ActiveTurnNumber: 3,
		ToolCallByID:     map[string]dshadapter.DecodedToolCall{},
	}
	svc.sessionKeyByID["sess-1"] = "feishu:chat-1"
	svc.mu.Unlock()

	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1",
		Seq:       1,
		Type:      "llm/retry",
		Data:      json.RawMessage(`{"retryId":"retry-chain-1","turn":3,"step":1,"provider":"deepseek","mode":"normal","policyKey":"p","retry":1,"maxRetries":5,"delayMs":1000,"failure":{"message":"upstream timeout","code":"TIMEOUT","status":504}}`),
	})
	svc.handleSessionEvent(dshrpc.SessionEventWire{
		SessionID: "sess-1",
		Seq:       2,
		Type:      "llm/retry",
		Data:      json.RawMessage(`{"retryId":"retry-chain-1","turn":3,"step":1,"provider":"deepseek","mode":"normal","policyKey":"p","retry":2,"maxRetries":5,"delayMs":2000,"failure":{"message":"upstream timeout again","code":"TIMEOUT","status":504}}`),
	})

	stream.mu.Lock()
	defer stream.mu.Unlock()
	if len(stream.done) != 2 {
		t.Fatalf("completed item count = %d, want 2", len(stream.done))
	}
	first := stream.done[0]
	if first.Type != "llm_retry" || first.ID != "dsh-retry-retry-chain-1" {
		t.Fatalf("first retry item = %+v", first)
	}
	firstRaw := first.Raw
	if firstRaw["type"] != "llm_retry" || firstRaw["retry"] != 1 || firstRaw["max_retries"] != 5 ||
		firstRaw["reason"] != "upstream timeout" {
		t.Fatalf("first retry raw = %#v", firstRaw)
	}
	second := stream.done[1]
	if second.ID != first.ID || second.Raw["retry"] != 2 || second.Raw["reason"] != "upstream timeout again" {
		t.Fatalf("second retry item = %+v raw=%#v", second, second.Raw)
	}
}
