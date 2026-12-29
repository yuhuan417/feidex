package feishuapp

import (
	"context"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/config"
	domainsubmission "feidex/internal/domain/submission"
	"strings"
	"testing"
)

func cardBodyElements(t *testing.T, card map[string]any) []map[string]any {
	t.Helper()
	body, ok := card["body"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected card body: %#v", card["body"])
	}
	elements, ok := body["elements"].([]map[string]any)
	if !ok {
		t.Fatalf("unexpected card body elements: %#v", body["elements"])
	}
	return elements
}

func TestRenderTurnItemCardUsesCompactMarkdownStyleForCommandExecution(t *testing.T) {
	cfg := config.Default()
	cfg.Workspaces[0].Cwd = t.TempDir()
	a := prepareTestApp(&Frontend{cfg: cfg})
	sub := &domainsubmission.Submission{
		SessionKey:  "sess-1",
		WorkspaceID: "default",
		TurnID:      "turn-1",
	}
	payload := turnitem.CardPayload{
		ItemType:    "command_execution",
		Title:       "命令执行",
		Color:       "blue",
		SummaryText: "命令执行:\n" + turnitem.MarkdownCodeBlock("pwd") + "\nstatus=completed",
		DetailText:  "命令执行:\n命令:\n" + turnitem.MarkdownCodeBlock("$ pwd") + "\n输出:\n" + turnitem.MarkdownCodeBlock("/tmp/work"),
	}

	card := newOutboundCardService(a).renderTurnItemCard(context.Background(), sub, payload, false)
	elements := cardBodyElements(t, card)
	if len(elements) != 2 {
		t.Fatalf("expected 2 compact elements (meta, markdown), got %d", len(elements))
	}
	if got := elements[0]["tag"]; got != "div" {
		t.Fatalf("unexpected compact meta tag: %#v", got)
	}
	metaText, _ := elements[0]["text"].(map[string]any)
	if got, _ := metaText["content"].(string); got != "status=completed" {
		t.Fatalf("unexpected compact meta text: %q", got)
	}
	body, _ := elements[1]["content"].(string)
	if strings.Contains(body, "命令执行:") {
		t.Fatalf("expected redundant command title to be stripped, got: %q", body)
	}
	if !strings.Contains(body, "````\npwd\n````") {
		t.Fatalf("expected command block in compact body, got: %q", body)
	}
	if !strings.Contains(body, "输出:\n````\n/tmp/work\n````") {
		t.Fatalf("expected output block in compact body, got: %q", body)
	}
}

func TestRenderTurnItemCardUsesSingleMarkdownBodyForReply(t *testing.T) {
	cfg := config.Default()
	cfg.Workspaces[0].Cwd = t.TempDir()
	a := prepareTestApp(&Frontend{cfg: cfg})
	sub := &domainsubmission.Submission{
		SessionKey:  "sess-1",
		WorkspaceID: "default",
		TurnID:      "turn-1",
	}
	payload := turnitem.CardPayload{
		ItemType:    "agent_message",
		Title:       "回复",
		Color:       "green",
		SummaryText: "回复:\nfinal text",
	}

	card := newOutboundCardService(a).renderTurnItemCard(context.Background(), sub, payload, false)
	if _, ok := card["header"]; ok {
		t.Fatalf("expected normal reply card to omit header, got: %#v", card["header"])
	}
	elements := cardBodyElements(t, card)
	if len(elements) != 1 {
		t.Fatalf("expected single markdown element for reply, got %d", len(elements))
	}
	if got := elements[0]["tag"]; got != "markdown" {
		t.Fatalf("unexpected reply tag: %#v", got)
	}
	content, _ := elements[0]["content"].(string)
	if content != "final text" {
		t.Fatalf("expected stripped reply body, got: %q", content)
	}
}

func TestRenderTurnItemCardDoesNotTruncateLongReply(t *testing.T) {
	cfg := config.Default()
	cfg.Workspaces[0].Cwd = t.TempDir()
	a := prepareTestApp(&Frontend{cfg: cfg})
	sub := &domainsubmission.Submission{
		SessionKey:  "sess-1",
		WorkspaceID: "default",
		TurnID:      "turn-1",
	}
	longText := strings.Repeat("hello ", 200)
	payload := turnitem.CardPayload{
		ItemType:      "agent_message",
		Title:         "最终答复",
		Color:         "green",
		SummaryText:   longText,
		IsFinalAnswer: true,
	}

	card := newOutboundCardService(a).renderTurnItemCard(context.Background(), sub, payload, false)
	header, ok := card["header"].(map[string]any)
	if !ok {
		t.Fatalf("expected final answer header, got: %#v", card["header"])
	}
	title, _ := header["title"].(map[string]any)
	if got, _ := title["content"].(string); !strings.Contains(got, "最终答复") {
		t.Fatalf("unexpected final answer title: %q, want to contain 最终答复", got)
	}
	elements := cardBodyElements(t, card)
	if len(elements) != 1 {
		t.Fatalf("unexpected reply elements: %#v", elements)
	}
	content, _ := elements[0]["content"].(string)
	if content != strings.TrimSpace(longText) {
		t.Fatalf("expected full reply without truncation, got len=%d want len=%d", len(content), len(strings.TrimSpace(longText)))
	}
}

func TestRenderTurnItemCardKeepsFileChangeCompact(t *testing.T) {
	cfg := config.Default()
	cfg.Workspaces[0].Cwd = t.TempDir()
	a := prepareTestApp(&Frontend{cfg: cfg})
	sub := &domainsubmission.Submission{
		SessionKey:  "sess-1",
		WorkspaceID: "default",
		TurnID:      "turn-1",
	}
	payload := turnitem.CardPayload{
		ItemType:    "file_change",
		Title:       "文件改动",
		Color:       "orange",
		SummaryText: "文件改动:\n" + turnitem.MarkdownCodeBlock("changed=1\nstatus=completed\ninternal/app/turn_stream.go (modified)"),
		DetailText:  turnitem.MarkdownCodeBlockWithLang("diff", "@@ -1 +1 @@\n-old\n+new"),
	}

	card := newOutboundCardService(a).renderTurnItemCard(context.Background(), sub, payload, false)
	elements := cardBodyElements(t, card)
	if len(elements) != 1 {
		t.Fatalf("expected compact file-change card, got %d elements", len(elements))
	}
	body, _ := elements[0]["content"].(string)
	if strings.Contains(body, "@@ -1 +1 @@") {
		t.Fatalf("expected file-change card to omit diff in compact mode, got: %q", body)
	}
	if !strings.Contains(body, "internal/app/turn_stream.go (modified)") {
		t.Fatalf("expected file-change summary to remain visible, got: %q", body)
	}
}

// --- merged from turn_stream_more_test.go ---

func TestTurnStreamLifecycleDeliversItemCardsWithoutStoringAccumulation(t *testing.T) {
	a, ff, _ := newTestApp(t)
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.UpdatePendingPlan("turn-1", "- [in_progress] run")
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "reason-1", turnitem.NewProtocolItemWithID("reason-1", map[string]any{
		"type":    "reasoning",
		"summary": []any{map[string]any{"type": "summary_text", "text": "thinking"}},
	}))

	updated := a.store.GetSubmission(sub.ID)
	if updated == nil {
		t.Fatalf("submission after completeTurnItem = %+v", updated)
	}

	result := a.bindings.TurnPresentation.FlushTurnStream(context.Background(), "thread-1", "turn-1")
	updated = a.store.GetSubmission(sub.ID)
	if result.SawFinal || updated == nil {
		t.Fatalf("flushTurnStream() = %+v, submission=%+v", result, updated)
	}
	if a.bindings.TurnPresentation.Tracker().Streams["turn-1"] != nil {
		t.Fatal("expected turn stream to be cleared after flush")
	}
	if len(ff.replyCards) < 2 {
		t.Fatalf("reply cards = %d, want plan + item cards", len(ff.replyCards))
	}
}

func TestFlushTurnStreamRetainsDeliveredFinalTextWithoutDuplicateFinalCard(t *testing.T) {
	a, ff, _ := newTestApp(t)
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-final")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-final", "msg-final", turnitem.NewProtocolItemWithID("msg-final", map[string]any{
		"type":  "agent_message",
		"phase": "final_answer",
		"text":  "done with changes",
	}))
	cardsAfterItem := len(ff.replyCards)

	result := a.bindings.TurnPresentation.FlushTurnStream(context.Background(), "thread-1", "turn-final")
	if !result.SawFinal {
		t.Fatalf("SawFinal = false, want true (%+v)", result)
	}
	if result.FinalText != "" {
		t.Fatalf("FinalText = %q, want empty when SawFinal is true", result.FinalText)
	}
	if result.DeliveredFinalText != "done with changes" {
		t.Fatalf("DeliveredFinalText = %q, want %q", result.DeliveredFinalText, "done with changes")
	}
	if got := result.EffectiveFinalText(); got != "done with changes" {
		t.Fatalf("EffectiveFinalText() = %q, want %q", got, "done with changes")
	}

	// Verify FinishTurn does not send a second final card when SawFinal is true.
	sub2 := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-final-2")
	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub2)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-final-2", "msg-final-2", turnitem.NewProtocolItemWithID("msg-final-2", map[string]any{
		"type":  "agent_message",
		"phase": "final_answer",
		"text":  "single delivery only",
	}))
	cardsBeforeFinish := len(ff.replyCards)
	a.bindings.Turns.FinishTurn("thread-1", "turn-final-2", "completed")
	if got := len(ff.replyCards); got != cardsBeforeFinish {
		t.Fatalf("FinishTurn sent duplicate final card: before=%d after=%d", cardsBeforeFinish, got)
	}
	if cardsAfterItem == 0 {
		t.Fatal("expected final answer item card to be sent")
	}
}

func TestFlushTurnStreamKeepsCandidateSeparateFromDeliveredFinalText(t *testing.T) {
	a, _, _ := newTestApp(t)
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-cand")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-cand", "msg-cand", turnitem.NewProtocolItemWithID("msg-cand", map[string]any{
		"type": "agent_message",
		"text": "candidate reply",
	}))

	result := a.bindings.TurnPresentation.FlushTurnStream(context.Background(), "thread-1", "turn-cand")
	if result.SawFinal {
		t.Fatalf("SawFinal = true, want false (%+v)", result)
	}
	if result.DeliveredFinalText != "" {
		t.Fatalf("DeliveredFinalText = %q, want empty", result.DeliveredFinalText)
	}
	if result.FinalText != "candidate reply" {
		t.Fatalf("FinalText = %q, want %q", result.FinalText, "candidate reply")
	}
	if got := result.EffectiveFinalText(); got != "candidate reply" {
		t.Fatalf("EffectiveFinalText() = %q, want %q", got, "candidate reply")
	}
}

func TestFlushTurnStreamRetainsRecordedClaudeDeliveredFinalText(t *testing.T) {
	a, _, _ := newTestApp(t)
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-claude")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.RecordDeliveredFinalText("turn-claude", "claude final output")
	a.bindings.TurnPresentation.MarkStreamFinal("turn-claude")

	result := a.bindings.TurnPresentation.FlushTurnStream(context.Background(), "thread-1", "turn-claude")
	if !result.SawFinal {
		t.Fatalf("SawFinal = false, want true (%+v)", result)
	}
	if result.FinalText != "" {
		t.Fatalf("FinalText = %q, want empty when SawFinal is true", result.FinalText)
	}
	if result.DeliveredFinalText != "claude final output" {
		t.Fatalf("DeliveredFinalText = %q, want %q", result.DeliveredFinalText, "claude final output")
	}
	if got := result.EffectiveFinalText(); got != "claude final output" {
		t.Fatalf("EffectiveFinalText() = %q, want %q", got, "claude final output")
	}
}
