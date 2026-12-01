package agy

import (
	"context"
	"testing"

	"feidex/internal/agyrpc"
	usecase "feidex/internal/application/conversation"
	"feidex/internal/domain/submission"
	"feidex/internal/domain/workspace"
	appruntime "feidex/internal/runtime"
)

type fakeConvClient struct {
	sessions []agyrpc.SessionSummary
	ensured  string
	snap     appruntime.AGYSessionSnapshot
}

func (f *fakeConvClient) ListSessions(context.Context, string, bool) ([]agyrpc.SessionSummary, error) {
	return f.sessions, nil
}
func (f *fakeConvClient) EnsureSession(_ context.Context, _ string, _ *workspace.Workspace, id, _ string) (string, error) {
	if id != "" {
		return id, nil
	}
	return f.ensured, nil
}
func (f *fakeConvClient) ResetSession(string) error               { return nil }
func (f *fakeConvClient) Interrupt(context.Context, string) error { return nil }
func (f *fakeConvClient) ReadSession(context.Context, string, string) (appruntime.AGYSessionSnapshot, error) {
	return f.snap, nil
}

func TestConversationGatewayAndHistoryReader(t *testing.T) {
	fake := &fakeConvClient{
		sessions: []agyrpc.SessionSummary{
			{SessionID: "s1", CWD: "/repo", Title: "AGY Chat", UpdatedAt: "2026-12-01T10:00:00Z"},
			{SessionID: "s-other", CWD: "/other-repo", Title: "Other Chat", UpdatedAt: "2026-12-01T11:00:00Z"},
		},
		ensured: "s-new",
		snap: appruntime.AGYSessionSnapshot{
			SessionID: "s1",
			CWD:       "/repo",
			Title:     "AGY Chat",
			Messages: []appruntime.AGYHistoryMessage{
				{Role: "user", Text: "hello"},
				{Role: "tool", ToolName: "run_command", ToolTitle: "ls"},
				{Role: "assistant", Text: "world"},
			},
		},
	}

	gw := ConversationGateway{Client: func() ConversationClient { return fake }}
	list, err := gw.List(context.Background(), &workspace.Workspace{Cwd: "/repo/"}, false)
	if err != nil || len(list) != 1 || list[0].ID != "s1" || list[0].UpdatedAt == 0 {
		t.Fatalf("List(all=false) = %+v, err=%v", list, err)
	}
	allList, err := gw.List(context.Background(), &workspace.Workspace{Cwd: "/repo"}, true)
	if err != nil || len(allList) != 2 || allList[0].ID != "s-other" || allList[1].ID != "s1" {
		t.Fatalf("List(all=true) = %+v, err=%v", allList, err)
	}
	if _, err := gw.Fork(context.Background(), usecase.Request{}); err == nil {
		t.Fatal("expected Fork to return unsupported warning")
	}

	reader := HistoryReader{Client: func() SessionReadClient { return fake }}
	hist, err := reader.ReadConversationHistory(context.Background(), "s1")
	if err != nil || len(hist.Turns) != 1 || len(hist.Turns[0].Outputs) != 1 || hist.Turns[0].Outputs[0] != "world" {
		t.Fatalf("ReadConversationHistory() = %+v, err=%v", hist, err)
	}

	prompt := BuildPromptText("do work", []submission.SubmissionSkill{{Name: "plan"}})
	if prompt != "/plan\n\ndo work" {
		t.Fatalf("BuildPromptText() = %q", prompt)
	}
}
