package feishuapp

import (
	"context"
	"strings"
	"testing"

	"feidex/internal/adapter/feishu/turn"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/config"
)

// DSH never reports Codex-style command actions; its shell tools carry a
// human description instead. Progress mode must surface that description on
// the working card instead of silently dropping the command item.
func TestCompleteTurnItemProgressModeShowsDSHCommandDescription(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Quiet = config.QuietModeProgress
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "call-1", turnitem.NewProtocolItemWithID("call-1", map[string]any{
		"id":          "call-1",
		"type":        "command_execution",
		"command":     "go test ./internal/app",
		"description": "Run the app package tests",
		"status":      "completed",
	}))

	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count after command = %d, want 1", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[0]); !strings.Contains(got, turn.QuietWorkingCardTitle) {
		t.Fatalf("working card title = %q, want to contain %q", got, turn.QuietWorkingCardTitle)
	}
	if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "Run the app package tests") || strings.Contains(body, "Run: Run") {
		t.Fatalf("working card body after command = %q", body)
	}

	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "call-2", turnitem.NewProtocolItemWithID("call-2", map[string]any{
		"id":          "call-2",
		"type":        "command_execution",
		"command":     "sed -n 1,200p internal/install/manager.go; cat internal/install/spec.go",
		"description": "Read install manager",
		"status":      "completed",
	}))
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "call-3", turnitem.NewProtocolItemWithID("call-3", map[string]any{
		"id":      "call-3",
		"type":    "file_change",
		"status":  "completed",
		"changes": turnitem.ApplyPatchChangeMaps(turnitem.ParseApplyPatchChanges("*** Begin Patch\n*** Update File: /tmp/manager.go\n*** Add File: /tmp/latest.go\n*** End Patch")),
	}))
	if len(ff.replyCards) != 1 || len(ff.patchedCards) != 2 {
		t.Fatalf("card counts after commands: reply=%d patch=%d", len(ff.replyCards), len(ff.patchedCards))
	}
	body := cardMarkdownContent(t, ff.patchedCards[1])
	for _, want := range []string{
		"Run the app package tests",
		"Read install manager (`manager.go`, `spec.go`)",
		"Add `latest.go`",
		"Update `manager.go`",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("patched working card body %q missing %q", body, want)
		}
	}
}

func TestCompleteTurnItemShowsDSHLLMRetryProgress(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Quiet = config.QuietModeProgress
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	retryItem := func(retry int, reason string) turnitem.ProtocolItem {
		return turnitem.NewProtocolItemWithID("dsh-retry-r-1", map[string]any{
			"id":          "dsh-retry-r-1",
			"type":        "llm_retry",
			"status":      "retrying",
			"retry":       retry,
			"max_retries": 5,
			"mode":        "normal",
			"reason":      reason,
		})
	}
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "dsh-retry-r-1", retryItem(1, "upstream timeout"))
	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count after first retry = %d, want 1", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[0]); !strings.Contains(got, turn.QuietWorkingCardTitle) {
		t.Fatalf("working card title = %q, want to contain %q", got, turn.QuietWorkingCardTitle)
	}
	if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "网络/上游重试中（第 1/5 次）：upstream timeout") {
		t.Fatalf("working card body after first retry = %q", body)
	}

	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "dsh-retry-r-1", retryItem(2, "upstream timeout again"))
	if len(ff.patchedCards) != 1 {
		t.Fatalf("patched card count after second retry = %d, want 1", len(ff.patchedCards))
	}
	patchedBody := cardMarkdownContent(t, ff.patchedCards[0])
	if !strings.Contains(patchedBody, "网络/上游重试中（第 2/5 次）：upstream timeout again") {
		t.Fatalf("patched working card body = %q", patchedBody)
	}
	if strings.Contains(patchedBody, "第 1/5 次") {
		t.Fatalf("patched working card kept stale retry line: %q", patchedBody)
	}
}

func TestCompleteTurnItemVerboseModeShowsDSHLLMRetryCard(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Quiet = config.QuietModeVerbose
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "dsh-retry-r-1", turnitem.NewProtocolItemWithID("dsh-retry-r-1", map[string]any{
		"id":     "dsh-retry-r-1",
		"type":   "llm_retry",
		"status": "retrying",
		"retry":  3,
		"mode":   "always",
		"reason": "transport error",
	}))
	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count in verbose mode = %d, want 1", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[0]); !strings.Contains(got, "网络重试") {
		t.Fatalf("verbose retry card title = %q", got)
	}
	if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "网络/上游重试中（第 3/∞ 次）：transport error") {
		t.Fatalf("verbose retry card body = %q", body)
	}
}
