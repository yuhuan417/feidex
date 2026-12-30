package dsh

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"feidex/internal/domain/submission"
	"feidex/internal/domain/workspace"
	"feidex/internal/dshrpc"
)

func TestBuildThreadHistory(t *testing.T) {
	res := dshrpc.SessionReadResult{
		SessionID: "sess-1",
		Header:    dshrpc.SessionHeaderWire{ID: "sess-1", CWD: "/repo"},
		Projections: dshrpc.SessionProjections{
			Title: "My Session",
		},
		Events: []dshrpc.SessionEventWire{
			{Seq: 0, Time: 1000, Type: "turn/start", Data: json.RawMessage(`{"turn":1}`)},
			{Seq: 1, Time: 1001, Type: "user/message", Data: json.RawMessage(`{"id":"u1","content":[{"type":"text","text":"hello dsh"}],"source":{"kind":"user"}}`)},
			{Seq: 2, Time: 1002, Type: "tool/call", Data: json.RawMessage(`{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{\"command\":\"pwd\"}"}`)},
			{Seq: 3, Time: 1003, Type: "assistant/message", Data: json.RawMessage(`{"turn":1,"step":2,"message":{"id":"a1","content":[{"type":"text","text":"done"}]}}`)},
			{Seq: 4, Time: 1004, Type: "turn/end", Data: json.RawMessage(`{"turn":1,"reason":{"kind":"completed"}}`)},
		},
	}

	hist := BuildThreadHistory(res)
	if hist.ID != "sess-1" || hist.Name != "My Session" || hist.Cwd != "/repo" {
		t.Fatalf("unexpected header: %+v", hist)
	}
	if len(hist.Turns) != 1 {
		t.Fatalf("expected 1 turn, got %d", len(hist.Turns))
	}
	turn := hist.Turns[0]
	if turn.Ordinal != 1 || turn.Status != "completed" || len(turn.Inputs) != 1 || len(turn.Outputs) != 1 || len(turn.Records) != 3 {
		t.Fatalf("unexpected turn: %+v", turn)
	}
}

func TestBuildThreadHistoryIncludesSubagentNotification(t *testing.T) {
	res := dshrpc.SessionReadResult{
		SessionID: "sess-1",
		Events: []dshrpc.SessionEventWire{
			{Seq: 0, Time: 1000, Type: "turn/start", Data: json.RawMessage(`{"turn":1}`)},
			{Seq: 1, Time: 1001, Type: "user/message", Data: json.RawMessage(`{"id":"u1","content":[{"type":"text","text":"Agent audit-26-29 sent a message: done"}],"source":{"kind":"agent-message","form":"relay","senderSessionId":"child-1"}}`)},
			{Seq: 2, Time: 1002, Type: "user/message", Data: json.RawMessage(`{"id":"c1","content":[{"type":"text","text":"time-context"}],"source":{"kind":"time-context","form":"snapshot"}}`)},
			{Seq: 3, Time: 1003, Type: "assistant/message", Data: json.RawMessage(`{"turn":1,"step":1,"message":{"id":"a1","content":[{"type":"text","text":"received the audit"}]}}`)},
			{Seq: 4, Time: 1004, Type: "turn/end", Data: json.RawMessage(`{"turn":1,"reason":{"kind":"completed"}}`)},
		},
	}

	hist := BuildThreadHistory(res)
	if len(hist.Turns) != 1 {
		t.Fatalf("expected 1 turn, got %d", len(hist.Turns))
	}
	turn := hist.Turns[0]
	if len(turn.Inputs) != 1 || turn.Inputs[0] != "Agent audit-26-29 sent a message: done" {
		t.Fatalf("unexpected inputs: %+v", turn.Inputs)
	}
	if len(turn.Outputs) != 1 || turn.Outputs[0] != "received the audit" {
		t.Fatalf("unexpected outputs: %+v", turn.Outputs)
	}
}

func TestBuildPromptContentWithSkillAndImage(t *testing.T) {
	imgPath := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatal(err)
	}
	parts, err := BuildPromptContent("deploy now", []submission.SubmissionSkill{{Name: "deploy"}}, []string{imgPath})
	if err != nil {
		t.Fatalf("BuildPromptContent: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	if parts[0].Type != "image" || parts[0].MediaType != "image/png" || parts[0].Data == "" {
		t.Fatalf("unexpected image part: %+v", parts[0])
	}
	if parts[1].Type != "text" || !strings.Contains(parts[1].Text, "/deploy") || !strings.Contains(parts[1].Text, "deploy now") {
		t.Fatalf("unexpected text part: %+v", parts[1])
	}
}

type fakeDSHConvClient struct {
	items []dshrpc.SessionSummary
}

func (f *fakeDSHConvClient) ListSessions(context.Context, string, bool) ([]dshrpc.SessionSummary, error) {
	return f.items, nil
}
func (f *fakeDSHConvClient) EnsureSession(context.Context, string, *workspace.Workspace, string, string) (string, error) {
	return "", nil
}
func (f *fakeDSHConvClient) ForkSession(context.Context, string, *workspace.Workspace, string, string) (string, error) {
	return "", nil
}
func (f *fakeDSHConvClient) ResetSession(string) error               { return nil }
func (f *fakeDSHConvClient) Interrupt(context.Context, string) error { return nil }

func TestConversationGatewayListFiltersWorkspaceCWD(t *testing.T) {
	gw := ConversationGateway{
		Client: func() ConversationClient {
			return &fakeDSHConvClient{
				items: []dshrpc.SessionSummary{
					{SessionID: "d1", CWD: "/repo", Title: "Repo Session", UpdatedAt: 1000},
					{SessionID: "d2", CWD: "/other", Title: "Other Session", UpdatedAt: 2000},
				},
			}
		},
	}
	list, err := gw.List(context.Background(), &workspace.Workspace{Cwd: "/repo/"}, false)
	if err != nil || len(list) != 1 || list[0].ID != "d1" {
		t.Fatalf("List(all=false) = %+v, err=%v", list, err)
	}
	allList, err := gw.List(context.Background(), &workspace.Workspace{Cwd: "/repo"}, true)
	if err != nil || len(allList) != 2 || allList[0].ID != "d2" || allList[1].ID != "d1" {
		t.Fatalf("List(all=true) = %+v, err=%v", allList, err)
	}
}

func TestBuildPromptContentReferencesNonImageAttachment(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "pon-debug.tar.gz")
	// gzip magic: DSH decodes image bytes on admission, so forwarding this as
	// an image fails the turn with session/attachment-invalid.
	if err := os.WriteFile(archivePath, []byte{0x1f, 0x8b, 0x08, 0x00, 0x01, 0x02}, 0o600); err != nil {
		t.Fatal(err)
	}
	parts, err := BuildPromptContent("分析这个日志", nil, []string{archivePath})
	if err != nil {
		t.Fatalf("BuildPromptContent: %v", err)
	}
	if len(parts) != 1 || parts[0].Type != "text" {
		t.Fatalf("parts = %+v, want a single text part", parts)
	}
	if !strings.Contains(parts[0].Text, "[附件 pon-debug.tar.gz: "+archivePath+"]") {
		t.Fatalf("text part = %q, want a file reference", parts[0].Text)
	}
	if !strings.Contains(parts[0].Text, "分析这个日志") {
		t.Fatalf("text part lost the prompt: %q", parts[0].Text)
	}
}

func TestBuildPromptContentKeepsImageAndFileReference(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dir, "debug.tar.gz")
	if err := os.WriteFile(archivePath, []byte{0x1f, 0x8b, 0x08, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	parts, err := BuildPromptContent("", nil, []string{imgPath, archivePath})
	if err != nil {
		t.Fatalf("BuildPromptContent: %v", err)
	}
	if len(parts) != 2 || parts[0].Type != "image" || parts[1].Type != "text" {
		t.Fatalf("parts = %+v, want image then text", parts)
	}
	if !strings.Contains(parts[1].Text, "[附件 debug.tar.gz") {
		t.Fatalf("text part = %q", parts[1].Text)
	}
}

func TestMapTurnEndStatus(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantStatus string
		wantErr    string
	}{
		{
			name:       "error with message",
			raw:        `{"turn":4,"reason":{"kind":"error","error":{"message":"ENOENT: missing session file","code":"UNKNOWN"}}}`,
			wantStatus: "failed",
			wantErr:    "ENOENT: missing session file",
		},
		{
			name:       "error with code fallback",
			raw:        `{"turn":4,"reason":{"kind":"error","error":{"code":"RATE_LIMIT"}}}`,
			wantStatus: "failed",
			wantErr:    "RATE_LIMIT",
		},
		{
			name:       "error without details leaves err empty",
			raw:        `{"turn":4,"reason":{"kind":"error"}}`,
			wantStatus: "failed",
			wantErr:    "",
		},
		{
			name:       "blocked",
			raw:        `{"turn":4,"reason":{"kind":"blocked"}}`,
			wantStatus: "failed",
			wantErr:    "Turn blocked",
		},
		{
			name:       "aborted",
			raw:        `{"turn":4,"reason":{"kind":"aborted"}}`,
			wantStatus: "interrupted",
			wantErr:    "",
		},
		{
			name:       "completed",
			raw:        `{"turn":4,"reason":{"kind":"completed"}}`,
			wantStatus: "completed",
			wantErr:    "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			end, ok := DecodeTurnEnd(dshrpc.SessionEventWire{Type: "turn/end", Data: json.RawMessage(tc.raw)})
			if !ok {
				t.Fatalf("DecodeTurnEnd failed for %s", tc.raw)
			}
			status, errText := MapTurnEndStatus(end)
			if status != tc.wantStatus || errText != tc.wantErr {
				t.Fatalf("MapTurnEndStatus = (%q, %q), want (%q, %q)", status, errText, tc.wantStatus, tc.wantErr)
			}
		})
	}
}

func TestDecodeLLMRetry(t *testing.T) {
	retry, ok := DecodeLLMRetry(dshrpc.SessionEventWire{
		Type: "llm/retry",
		Data: json.RawMessage(`{"retryId":"r-1","turn":2,"step":1,"provider":"deepseek","mode":"normal","policyKey":"p","retry":2,"maxRetries":5,"delayMs":1500,"failure":{"message":" upstream timeout ","code":"TIMEOUT","status":504}}`),
	})
	if !ok {
		t.Fatal("DecodeLLMRetry failed")
	}
	if retry.RetryID != "r-1" || retry.Turn != 2 || retry.Step != 1 || retry.Provider != "deepseek" ||
		retry.Mode != "normal" || retry.Retry != 2 || retry.MaxRetries != 5 || retry.DelayMs != 1500 {
		t.Fatalf("unexpected decoded retry: %+v", retry)
	}
	if got := retry.FailureReason(); got != "upstream timeout" {
		t.Fatalf("FailureReason() = %q, want upstream timeout", got)
	}

	codeFallback, ok := DecodeLLMRetry(dshrpc.SessionEventWire{
		Type: "llm/retry",
		Data: json.RawMessage(`{"retryId":"r-2","mode":"always","retry":1,"delayMs":500,"failure":{"message":"","code":"RATE_LIMIT","status":429}}`),
	})
	if !ok {
		t.Fatal("DecodeLLMRetry(always) failed")
	}
	if codeFallback.MaxRetries != 0 || codeFallback.FailureReason() != "RATE_LIMIT" {
		t.Fatalf("unexpected always-mode retry: %+v reason=%q", codeFallback, codeFallback.FailureReason())
	}

	statusFallback := DecodedLLMRetry{Failure: &DecodedLLMRetryFailure{Status: 502}}
	if got := statusFallback.FailureReason(); got != "HTTP 502" {
		t.Fatalf("status fallback FailureReason() = %q, want HTTP 502", got)
	}
	if _, ok := DecodeLLMRetry(dshrpc.SessionEventWire{Type: "llm/retry", Data: json.RawMessage(`{bad`)}); ok {
		t.Fatal("DecodeLLMRetry accepted malformed JSON")
	}
}
