package dsh

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"feidex/internal/domain/submission"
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

func TestBuildPromptContentWithSkillAndImage(t *testing.T) {
	imgPath := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a}, 0o600); err != nil {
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
