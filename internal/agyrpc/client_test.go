package agyrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

func TestClientInitializePromptUpdateAndPermissionFlow(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var serverWriteMu sync.Mutex
	writeServer := func(v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		serverWriteMu.Lock()
		_, _ = s2cW.Write(raw)
		serverWriteMu.Unlock()
	}

	permDecisionCh := make(chan string, 1)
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
				writeServer(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.21"},
						"agentCapabilities": map[string]any{
							"loadSession":        true,
							"promptCapabilities": map[string]any{"image": true},
						},
					},
				})
			case "session/new":
				writeServer(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"sessionId": "sess-1",
						"models": map[string]any{
							"currentModelId": "gemini-4-neon-high",
							"availableModels": []map[string]any{
								{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
							},
						},
						"configOptions": []map[string]any{
							{"id": "model", "currentValue": "gemini-4-neon", "options": []map[string]any{{"value": "gemini-4-neon", "name": "Gemini 4 Neon"}}},
							{"id": "thought_level", "currentValue": "high", "options": []map[string]any{{"value": "low"}, {"value": "high"}}},
							{"id": "mode", "currentValue": "default", "options": []map[string]any{{"value": "default"}, {"value": "plan"}}},
						},
					},
				})
			case "session/prompt":
				// Emit a streaming chunk and a bidirectional permission request before finishing prompt.
				writeServer(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "hello "},
						},
					},
				})
				writeServer(map[string]any{
					"jsonrpc": "2.0",
					"id":      99,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-1",
						"toolCall": map[string]any{
							"toolCallId": "call-1",
							"name":       "run_command",
							"title":      "echo hi",
						},
						"options": []map[string]any{
							{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
							{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
						},
					},
				})
				go func(promptID any) {
					opt := <-permDecisionCh
					writeServer(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "sess-1",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": opt},
							},
						},
					})
					writeServer(map[string]any{
						"jsonrpc": "2.0",
						"id":      promptID,
						"result": map[string]any{
							"stopReason": "end_turn",
							"usage":      map[string]any{"inputTokens": 100, "outputTokens": 20, "totalTokens": 120},
						},
					})
				}(id)
			default:
				// Response from client to server permission request
				if id != nil && method == "" {
					if res, ok := msg["result"].(map[string]any); ok {
						if outcome, ok := res["outcome"].(map[string]any); ok {
							if opt, ok := outcome["optionId"].(string); ok {
								permDecisionCh <- opt
							}
						}
					}
				}
			}
		}
	}()

	var chunksMu sync.Mutex
	chunks := ""
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := NewClientFromStreams(ctx, c2sW, s2cR, func() error {
		_ = c2sW.Close()
		_ = c2sR.Close()
		return nil
	}, ClientOptions{
		OnSessionUpdate: func(p SessionUpdateParams) {
			if p.Update.SessionUpdate == "agent_message_chunk" {
				chunksMu.Lock()
				chunks += p.Update.TextContent()
				chunksMu.Unlock()
			}
		},
		OnPermissionRequest: func(_ context.Context, req PermissionRequestParams) (PermissionResponse, error) {
			if req.ToolCall.Name != "run_command" {
				t.Errorf("unexpected permission tool name: %q", req.ToolCall.Name)
			}
			return PermissionResponse{
				Outcome: PermissionOutcome{Outcome: "selected", OptionID: "allow"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewClientFromStreams() error = %v", err)
	}
	defer client.Close()

	if got := client.InitInfo().AgentInfo.Version; got != "1.5.21" {
		t.Fatalf("InitInfo().AgentInfo.Version = %q, want 1.5.21", got)
	}

	newRes, err := client.SessionNew(ctx, SessionNewParams{CWD: "/tmp"})
	if err != nil {
		t.Fatalf("SessionNew() error = %v", err)
	}
	if newRes.SessionID != "sess-1" {
		t.Fatalf("SessionID = %q, want sess-1", newRes.SessionID)
	}

	promptRes, err := client.SessionPrompt(ctx, SessionPromptParams{
		SessionID: "sess-1",
		Prompt:    []ContentBlock{{Type: "text", Text: "run echo"}},
	})
	if err != nil {
		t.Fatalf("SessionPrompt() error = %v", err)
	}
	if promptRes.StopReason != "end_turn" || promptRes.Usage == nil || promptRes.Usage.TotalTokens != 120 {
		t.Fatalf("SessionPrompt() = %+v", promptRes)
	}
	chunksMu.Lock()
	gotChunks := chunks
	chunksMu.Unlock()
	if gotChunks != "hello allow" {
		t.Fatalf("streamed chunks = %q, want %q", gotChunks, "hello allow")
	}
}
