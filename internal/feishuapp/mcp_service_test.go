package feishuapp

import (
	"encoding/json"
	mcpbridge "feidex/internal/adapter/feishu/mcpbridge"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPPortsUseFrontendScopedState(t *testing.T) {
	a, _, _ := newTestApp(t)
	currentKey := a.configView().makeSessionKey(&feishu.InboundMessage{ChatType: "p2p", ChatID: "current"})
	otherKey := (frontendConfigView{frontendID: "other-frontend"}).makeSessionKey(&feishu.InboundMessage{ChatType: "p2p", ChatID: "other"})
	for _, key := range []string{currentKey, otherKey} {
		if err := a.store.UpsertSession(&conversation.Session{Key: key}); err != nil {
			t.Fatalf("UpsertSession(%q) error = %v", key, err)
		}
	}

	ports := MCPPorts(MCPPortInputs{StateProvider: a.State()})
	if got := ports.StateProvider.Session(currentKey); got == nil {
		t.Fatal("MCP state provider lost the current frontend session")
	}
	if got := ports.StateProvider.Session(otherKey); got != nil {
		t.Fatalf("MCP state provider exposed another frontend session: %+v", got)
	}
	if sessions := ports.StateProvider.Sessions(); len(sessions) != 1 || sessions[0].Key != currentKey {
		t.Fatalf("MCP state provider sessions = %+v, want only %q", sessions, currentKey)
	}
}

func buildMCPForTest(a *Frontend) (*feidexMCPService, error) {
	return BuildMCP(MCPPorts(MCPPortInputs{
		AttachmentSender: a.feishu, StateProvider: a.State(),
		TurnItems: a.bindings.TurnItems, SubmissionLookup: a.bindings.SubmissionLookup,
	}))
}

func performMCPHTTPRequest(t *testing.T, handler http.Handler, token, sessionKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	target := "http://127.0.0.1" + mcpbridge.Path
	if strings.TrimSpace(sessionKey) != "" {
		target += "?" + mcpbridge.SessionKeyName + "=" + sessionKey
	}
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestFeidexMCPToolsList(t *testing.T) {
	a, _, _ := newTestApp(t)
	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/list code = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(payload.Result.Tools) != 3 {
		t.Fatalf("tools/list count = %d, want 3", len(payload.Result.Tools))
	}
}

func TestFeidexMCPSendsCodexFileAttachment(t *testing.T) {
	a, ff, _ := newTestApp(t)
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")
	path := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	a.bindings.ItemContext.Start("thread-1", "turn-1", turnitem.NewProtocolItemWithID("item-1", map[string]any{
		"id":        "item-1",
		"type":      "mcpToolCall",
		"server":    mcpbridge.ServerID,
		"tool":      mcpbridge.SendIMFileToolName,
		"status":    "inProgress",
		"arguments": map[string]any{"path": path},
	}))
	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"feishu_send_im_file","arguments":{"path":"`+path+`"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call code = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := ff.replyLocalAttachmentCalls; len(got) != 1 || got[0] != path {
		t.Fatalf("replyLocalAttachmentCalls = %v", got)
	}
	if sub.TriggerMessageID == "" {
		t.Fatal("expected seeded trigger message id")
	}
}

func TestFeidexMCPRequiresClaudeSessionKeyForDynamicMCPTools(t *testing.T) {
	a, ff, _ := newTestApp(t)
	sessionKey := "sess-claude"
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, []byte("png"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	seedActiveSubmission(t, a, sessionKey, "thread-2", "turn-2")
	a.bindings.ItemContext.Start("thread-2", "turn-2", turnitem.NewProtocolItemWithID("item-2", map[string]any{
		"id":     "item-2",
		"type":   "dynamic_tool_call",
		"tool":   "mcp__feidex-send__feishu_send_im_image",
		"status": "in_progress",
		"input":  map[string]any{"path": path},
	}))
	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"feishu_send_im_image","arguments":{"path":"`+path+`"}}}`)
	if !strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("expected fail-closed error without session key, got body=%s", rec.Body.String())
	}
	rec = performMCPHTTPRequest(t, svc.handler, svc.token, sessionKey, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"feishu_send_im_image","arguments":{"path":"`+path+`"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call code = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := ff.replyLocalImageCalls; len(got) != 1 || got[0] != path {
		t.Fatalf("replyLocalImageCalls = %v", got)
	}
}

func TestFeidexMCPFailsClosedOnAmbiguousMatch(t *testing.T) {
	a, ff, _ := newTestApp(t)
	path := filepath.Join(t.TempDir(), "artifact.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                "sess-2",
		WorkspaceID:        a.cfg.Workspaces[0].ID,
		ActiveThreadID:     "thread-2",
		ActiveTurnID:       "turn-2",
		ActiveSubmissionID: "sub-2",
		OwnerUserID:        "user-1",
		ChatID:             "chat-1",
		ChatType:           "group",
		Status:             "running",
	}); err != nil {
		t.Fatalf("UpsertSession(second) error = %v", err)
	}
	if _, err := a.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-2",
		SessionKey:       "sess-2",
		WorkspaceID:      a.cfg.Workspaces[0].ID,
		ThreadID:         "thread-2",
		TurnID:           "turn-2",
		UserID:           "user-1",
		ChatID:           "chat-1",
		TriggerMessageID: "trigger-2",
		Status:           "running",
	}); err != nil {
		t.Fatalf("CreateSubmission(second) error = %v", err)
	}

	for _, tc := range []struct {
		threadID string
		turnID   string
		itemID   string
	}{
		{threadID: "thread-1", turnID: "turn-1", itemID: "item-1"},
		{threadID: "thread-2", turnID: "turn-2", itemID: "item-2"},
	} {
		a.bindings.ItemContext.Start(tc.threadID, tc.turnID, turnitem.NewProtocolItemWithID(tc.itemID, map[string]any{
			"id":        tc.itemID,
			"type":      "mcpToolCall",
			"server":    mcpbridge.ServerID,
			"tool":      mcpbridge.SendIMFileToolName,
			"status":    "inProgress",
			"arguments": map[string]any{"path": path},
		}))
	}

	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"feishu_send_im_file","arguments":{"path":"`+path+`"}}}`)
	if !strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("expected ambiguity to fail closed, got body=%s", rec.Body.String())
	}
	if got := ff.replyLocalAttachmentCalls; len(got) != 0 {
		t.Fatalf("replyLocalAttachmentCalls = %v, want none", got)
	}
}

func TestFeidexMCPFallsBackToSessionActiveSubmission(t *testing.T) {
	a, ff, _ := newTestApp(t)
	sessionKey := "sess-1"
	seedActiveSubmission(t, a, sessionKey, "thread-1", "turn-1")
	path := filepath.Join(t.TempDir(), "artifact.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, sessionKey, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"feishu_send_im_file","arguments":{"path":"`+path+`"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call code = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("tools/call body unexpectedly failed: %s", rec.Body.String())
	}
	if got := ff.replyLocalAttachmentCalls; len(got) != 1 || got[0] != path {
		t.Fatalf("replyLocalAttachmentCalls = %v, want [%s]", got, path)
	}
}

func TestFeidexMCPFallsBackToOnlyActiveSubmissionWithoutSessionKey(t *testing.T) {
	a, ff, _ := newTestApp(t)
	seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")
	path := filepath.Join(t.TempDir(), "artifact.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"feishu_send_im_file","arguments":{"path":"`+path+`"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call code = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("tools/call body unexpectedly failed: %s", rec.Body.String())
	}
	if got := ff.replyLocalAttachmentCalls; len(got) != 1 || got[0] != path {
		t.Fatalf("replyLocalAttachmentCalls = %v, want [%s]", got, path)
	}
}

func TestFeidexMCPFallbackWithoutSessionKeyFailsClosedWhenMultipleActiveSubmissions(t *testing.T) {
	a, ff, _ := newTestApp(t)
	path := filepath.Join(t.TempDir(), "artifact.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                "sess-2",
		WorkspaceID:        a.cfg.Workspaces[0].ID,
		ActiveThreadID:     "thread-2",
		ActiveTurnID:       "turn-2",
		ActiveSubmissionID: "sub-2",
		OwnerUserID:        "user-1",
		ChatID:             "chat-1",
		ChatType:           "group",
		Status:             conversation.SessionStatusTurnInProgress.String(),
	}); err != nil {
		t.Fatalf("UpsertSession(second) error = %v", err)
	}
	if _, err := a.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-2",
		SessionKey:       "sess-2",
		WorkspaceID:      a.cfg.Workspaces[0].ID,
		ThreadID:         "thread-2",
		TurnID:           "turn-2",
		UserID:           "user-1",
		ChatID:           "chat-1",
		TriggerMessageID: "trigger-2",
		Status:           domainsubmission.SubmissionStatusRunning.String(),
	}); err != nil {
		t.Fatalf("CreateSubmission(second) error = %v", err)
	}

	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"feishu_send_im_file","arguments":{"path":"`+path+`"}}}`)
	if !strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("expected ambiguity to fail closed, got body=%s", rec.Body.String())
	}
	if got := ff.replyLocalAttachmentCalls; len(got) != 0 {
		t.Fatalf("replyLocalAttachmentCalls = %v, want none", got)
	}
}

func TestFeidexMCPAcceptsNotificationsAndRejectsUnknownRequests(t *testing.T) {
	a, _, _ := newTestApp(t)
	svc, err := buildMCPForTest(a)
	if err != nil {
		t.Fatalf("BuildMCP() error = %v", err)
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","method":"notifications/roots/list_changed","params":{}}`,
		`{"jsonrpc":"2.0","id":null,"method":"notifications/roots/list_changed","params":{}}`,
		`{"jsonrpc":"2.0","id":null,"method":"notifications/initialized","params":{}}`,
	} {
		rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("notification %s code = %d, want %d (body=%s)", body, rec.Code, http.StatusAccepted, rec.Body.String())
		}
		if strings.TrimSpace(rec.Body.String()) != "" {
			t.Fatalf("notification %s returned unexpected body: %q", body, rec.Body.String())
		}
	}

	rec := performMCPHTTPRequest(t, svc.handler, svc.token, "", `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("server/discover code = %d, want %d (body=%s)", rec.Code, http.StatusOK, rec.Body.String())
	}
	var payload struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal server/discover response: %v (body=%s)", err, rec.Body.String())
	}
	if payload.Error == nil || payload.Error.Code != -32601 {
		t.Fatalf("server/discover error = %+v, want code -32601 (body=%s)", payload.Error, rec.Body.String())
	}
}
