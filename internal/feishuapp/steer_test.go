package feishuapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"feidex/internal/adapter/feishu/turn"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/application"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func TestSteerHelperBranches(t *testing.T) {
	a, _, fc := newTestApp(t)
	if got := a.bindings.Continuation.ReplyRootTurnLink(nil); got != nil {
		t.Fatalf("replyRootTurnLink(nil) = %+v, want nil", got)
	}
	if got := a.bindings.Continuation.SessionKeyForInboundMessage(&feishu.InboundMessage{ChatID: "chat", ChatType: "p2p", UserID: "u"}, &state.MessageLink{SessionKey: "sess-1"}); got != "sess-1" {
		t.Fatalf("sessionKeyForInboundMessage() = %q, want sess-1", got)
	}
	if got := a.bindings.Continuation.PendingInputSessionKey(nil); got != "" {
		t.Fatalf("pendingInputSessionKey(nil) = %q, want empty", got)
	}
	if got, err := a.bindings.Continuation.TrySteerInboundReply(nil, nil); got || err != nil {
		t.Fatalf("trySteerInboundReply(nil) = %v, %v", got, err)
	}

	link := &state.MessageLink{ThreadID: "thread-1", TurnID: "turn-1", SessionKey: "sess-1"}
	msg := &feishu.InboundMessage{MessageID: "m-1", ChatID: "chat", ChatType: "p2p", UserID: "u", Text: "hello"}
	fc.callHook = func(_ context.Context, method string, _ any, _ any) error {
		if method == "turn/steer" {
			return nil
		}
		return nil
	}
	got, err := a.bindings.Continuation.TrySteerInboundReply(msg, link)
	if err != nil || !got {
		t.Fatalf("trySteerInboundReply() = %v, %v", got, err)
	}
}

func assertNotPatched(t *testing.T, ff *fakeFeishuClient, forbidden string) {
	t.Helper()
	ff.mu.Lock()
	ids := append([]string(nil), ff.patchedMessageIDs...)
	ff.mu.Unlock()
	for _, id := range ids {
		if id == forbidden {
			t.Fatalf("expected %q never to be patched, patchedMessageIDs = %v", forbidden, ids)
		}
	}
}

func completeQuietDescCommand(t *testing.T, a *Frontend, threadID, turnID, itemID, description string) {
	t.Helper()
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), threadID, turnID, itemID, turnitem.NewProtocolItemWithID(itemID, map[string]any{
		"id":          itemID,
		"type":        "commandExecution",
		"command":     "echo ok",
		"description": description,
		"status":      "completed",
	}))
}

func TestNoteTurnSteeredRetiresPreSteerWorkingReasoningAndCandidateCards(t *testing.T) {
	t.Run("working_card_replaced_by_fresh_card", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"card-before", "card-after"}
		sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

		a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-1", "Before steer")
		if len(ff.replyCards) != 1 {
			t.Fatalf("reply cards before steer = %d, want 1", len(ff.replyCards))
		}

		a.bindings.TurnPresentation.NoteTurnSteered("turn-1")
		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-2", "After steer first")
		if len(ff.replyCards) != 2 {
			t.Fatalf("reply cards after steer = %d, want 2", len(ff.replyCards))
		}
		assertNotPatched(t, ff, "card-before")
		if body := cardMarkdownContent(t, ff.replyCards[1]); !strings.Contains(body, "After steer first") || strings.Contains(body, "Before steer") {
			t.Fatalf("fresh post-steer working card body = %q", body)
		}

		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-3", "After steer second")
		if len(ff.replyCards) != 2 {
			t.Fatalf("reply cards after second post-steer item = %d, want 2", len(ff.replyCards))
		}
		if len(ff.patchedMessageIDs) != 1 || ff.patchedMessageIDs[0] != "card-after" {
			t.Fatalf("patchedMessageIDs = %v, want [card-after]", ff.patchedMessageIDs)
		}
	})

	t.Run("reasoning_only_card_not_reused_for_final_answer", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"card-reason-before", "card-final-after"}
		sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

		a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "reason-1", turnitem.NewProtocolItemWithID("reason-1", map[string]any{
			"id":      "reason-1",
			"type":    "reasoning",
			"summary": []string{"thinking before steer"},
		}))

		a.bindings.TurnPresentation.NoteTurnSteered("turn-1")
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "final-1", turnitem.NewProtocolItemWithID("final-1", map[string]any{
			"id":    "final-1",
			"type":  "agentMessage",
			"phase": "final_answer",
			"text":  "Answer after steer",
		}))
		assertNotPatched(t, ff, "card-reason-before")
		if len(ff.replyCards) != 2 {
			t.Fatalf("reply cards = %d, want 2", len(ff.replyCards))
		}
		if body := cardMarkdownContent(t, ff.replyCards[1]); !strings.Contains(body, "Answer after steer") {
			t.Fatalf("final card body = %q, want Answer after steer", body)
		}
	})

	t.Run("flush_clears_reusable_commentary_plan_and_working_ids", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"card-commentary-before", "card-plan-after-steer"}
		sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

		a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
		a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "msg-1", turnitem.NewProtocolItemWithID("msg-1", map[string]any{
			"id":    "msg-1",
			"type":  "agentMessage",
			"phase": "commentary",
			"text":  "Commentary before steer",
		}))
		a.bindings.TurnPresentation.UpdatePendingPlan("turn-1", "1. plan before steer")
		a.bindings.TurnPresentation.Tracker().Mu.Lock()
		if s := a.bindings.TurnPresentation.Tracker().Streams["turn-1"]; s != nil {
			s.PlanMessageID = "card-plan-before"
			s.FinalMessageID = "card-final-before"
			s.QuietWorking = &turn.QuietWorkingCard{MessageID: "card-working-before", Entries: map[string]string{turn.EntryKey(turn.QuietWorkingReasoningKey, 0): "思考中..."}, EntryOrder: []string{turn.EntryKey(turn.QuietWorkingReasoningKey, 0)}}
		}
		a.bindings.TurnPresentation.Tracker().Mu.Unlock()

		a.bindings.TurnPresentation.NoteTurnSteered("turn-1")
		flush := a.bindings.TurnPresentation.FlushTurnStream(context.Background(), "thread-1", "turn-1")
		if flush.WorkingMessageID != "" || flush.FinalReuseMessageID != "" || flush.PlanMessageID != "card-plan-after-steer" {
			t.Fatalf("flush IDs after steer = working=%q final=%q plan=%q, want empty/empty/card-plan-after-steer", flush.WorkingMessageID, flush.FinalReuseMessageID, flush.PlanMessageID)
		}
		assertNotPatched(t, ff, "card-commentary-before")
		assertNotPatched(t, ff, "card-plan-before")
		assertNotPatched(t, ff, "card-working-before")
	})
}

func TestSteerStartsFreshWorkingCardAcrossAllBackends(t *testing.T) {
	t.Run("agy", func(t *testing.T) {
		srv := newFakeAGYACPServer()
		a, ff := newTestAGYApp(t, srv)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"agy-before", "agy-after"}

		msg := &feishu.InboundMessage{
			MessageID: "msg-agy-root",
			ChatID:    "chat-agy-steer",
			ChatType:  "p2p",
			UserID:    "user-1",
		}
		sessionKey := a.configView().makeSessionKey(msg)
		wsID := a.cfg.Workspaces[0].ID
		const threadID = "agy-sess-1"
		const turnID = "agy-turn-1"
		sub := &domainsubmission.Submission{
			ID:                   "sub-agy-1",
			SessionKey:           sessionKey,
			WorkspaceID:          wsID,
			UserID:               "user-1",
			ChatID:               msg.ChatID,
			TriggerMessageID:     "msg-agy-root",
			SourceMessageIDs:     []string{"msg-agy-root"},
			SourceRootMessageIDs: []string{"msg-agy-root"},
			InputText:            "original",
			ThreadID:             threadID,
			TurnID:               turnID,
			Status:               "running",
		}
		if _, err := a.State().CreateSubmission(sub); err != nil {
			t.Fatalf("CreateSubmission: %v", err)
		}
		if err := a.State().SaveSession(&conversation.Session{
			Key:                     sessionKey,
			WorkspaceID:             wsID,
			ChatID:                  msg.ChatID,
			ChatType:                msg.ChatType,
			OwnerUserID:             "user-1",
			RootMessageID:           "msg-agy-root",
			ActiveThreadID:          threadID,
			ActiveThreadWorkspaceID: wsID,
			ActiveTurnID:            turnID,
			ActiveSubmissionID:      sub.ID,
			Status:                  "turn_in_progress",
			ActiveOperations: []conversation.SessionActiveOperation{{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: sub.ID,
				ThreadID:     threadID,
				TurnID:       turnID,
			}},
		}); err != nil {
			t.Fatalf("SaveSession: %v", err)
		}
		if err := a.State().SaveMessageLink(&state.MessageLink{
			MessageID:  "msg-agy-root",
			Backend:    domainbackend.BackendAGY,
			SessionKey: sessionKey,
			ThreadID:   threadID,
			TurnID:     turnID,
		}); err != nil {
			t.Fatalf("SaveMessageLink: %v", err)
		}
		a.runtimeOwner.TurnBindings.BindTurnSubmission(threadID, turnID, sessionKey, sub.ID)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := a.runtimeOwner.AGYCore().EnsureSession(ctx, sessionKey, &a.cfg.Workspaces[0], threadID, ""); err != nil {
			t.Fatalf("EnsureSession: %v", err)
		}

		a.bindings.TurnPresentation.NoteTurnStarted(sessionKey, sub)
		completeQuietDescCommand(t, a, threadID, turnID, "cmd-1", "Before AGY steer")

		a.HandleFeishuMessage(&feishu.InboundMessage{
			MessageID:       "msg-agy-steer",
			ChatID:          msg.ChatID,
			ChatType:        msg.ChatType,
			UserID:          "user-1",
			Text:            "trigger_steer_base",
			RootMessageID:   "msg-agy-root",
			ParentMessageID: "msg-agy-root",
		})
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			srv.mu.Lock()
			got := len(srv.prompts)
			srv.mu.Unlock()
			if got > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		srv.mu.Lock()
		prompts := append([]string(nil), srv.prompts...)
		srv.mu.Unlock()
		if len(prompts) == 0 {
			t.Fatal("expected AGY steer prompt to be dispatched")
		}

		completeQuietDescCommand(t, a, threadID, turnID, "cmd-2", "After AGY steer")
		assertNotPatched(t, ff, "agy-before")
		ff.mu.Lock()
		replyCount := len(ff.replyCards)
		ff.mu.Unlock()
		if replyCount != 2 {
			t.Fatalf("AGY reply cards after steer = %d, want 2", replyCount)
		}

		completeQuietDescCommand(t, a, threadID, turnID, "cmd-3", "After AGY steer second")
		ff.mu.Lock()
		patchedIDs := append([]string(nil), ff.patchedMessageIDs...)
		ff.mu.Unlock()
		if len(patchedIDs) != 1 || patchedIDs[0] != "agy-after" {
			t.Fatalf("AGY patchedMessageIDs = %v, want [agy-after]", patchedIDs)
		}
	})

	t.Run("dsh", func(t *testing.T) {
		srv := startFakeDSHBridgeServer(t)
		a, ff := newTestDSHApp(t, srv)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"dsh-before", "dsh-after"}

		msg := &feishu.InboundMessage{
			MessageID: "msg-dsh-root",
			ChatID:    "chat-dsh-steer",
			ChatType:  "p2p",
			UserID:    "user-1",
		}
		sessionKey := a.configView().makeSessionKey(msg)
		wsID := a.cfg.Workspaces[0].ID
		const threadID = "dsh-sess-1"
		const turnID = "dsh-turn-1"
		sub := &domainsubmission.Submission{
			ID:                   "sub-dsh-1",
			SessionKey:           sessionKey,
			WorkspaceID:          wsID,
			UserID:               "user-1",
			ChatID:               msg.ChatID,
			TriggerMessageID:     "msg-dsh-root",
			SourceMessageIDs:     []string{"msg-dsh-root"},
			SourceRootMessageIDs: []string{"msg-dsh-root"},
			InputText:            "original",
			ThreadID:             threadID,
			TurnID:               turnID,
			Status:               "running",
		}
		if _, err := a.State().CreateSubmission(sub); err != nil {
			t.Fatalf("CreateSubmission: %v", err)
		}
		if err := a.State().SaveSession(&conversation.Session{
			Key:                     sessionKey,
			WorkspaceID:             wsID,
			ChatID:                  msg.ChatID,
			ChatType:                msg.ChatType,
			OwnerUserID:             "user-1",
			RootMessageID:           "msg-dsh-root",
			ActiveThreadID:          threadID,
			ActiveThreadWorkspaceID: wsID,
			ActiveTurnID:            turnID,
			ActiveSubmissionID:      sub.ID,
			Status:                  "turn_in_progress",
			ActiveOperations: []conversation.SessionActiveOperation{{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: sub.ID,
				ThreadID:     threadID,
				TurnID:       turnID,
			}},
		}); err != nil {
			t.Fatalf("SaveSession: %v", err)
		}
		a.runtimeOwner.TurnBindings.BindTurnSubmission(threadID, turnID, sessionKey, sub.ID)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := a.runtimeOwner.DSHCore().EnsureSession(ctx, sessionKey, &a.cfg.Workspaces[0], threadID, ""); err != nil {
			t.Fatalf("EnsureSession: %v", err)
		}

		a.bindings.TurnPresentation.NoteTurnStarted(sessionKey, sub)
		completeQuietDescCommand(t, a, threadID, turnID, "cmd-1", "Before DSH steer")

		link := &state.MessageLink{
			MessageID:  "msg-dsh-root",
			Backend:    domainbackend.BackendDSH,
			SessionKey: sessionKey,
			ThreadID:   threadID,
			TurnID:     turnID,
		}
		steerMsg := &feishu.InboundMessage{
			MessageID:       "msg-dsh-steer",
			ChatID:          msg.ChatID,
			ChatType:        msg.ChatType,
			UserID:          "user-1",
			Text:            "redirect DSH",
			RootMessageID:   "msg-dsh-root",
			ParentMessageID: "msg-dsh-root",
		}
		steered, err := a.bindings.Continuation.TrySteerInboundReply(steerMsg, link)
		if err != nil || !steered {
			t.Fatalf("TrySteerInboundReply(DSH) = (%v, %v), want (true, nil)", steered, err)
		}

		completeQuietDescCommand(t, a, threadID, turnID, "cmd-2", "After DSH steer")
		assertNotPatched(t, ff, "dsh-before")
		if len(ff.replyCards) != 2 {
			t.Fatalf("DSH reply cards after steer = %d, want 2", len(ff.replyCards))
		}
	})

	t.Run("codex_reply_and_append_and_effect", func(t *testing.T) {
		a, ff, fc := newTestApp(t)
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"codex-before", "codex-after-reply", "codex-after-append", "codex-after-effect"}
		fc.callHook = func(_ context.Context, method string, _ any, _ any) error {
			return nil
		}
		sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")
		sess := a.store.GetSession("sess-1")
		if sess == nil {
			t.Fatal("expected seeded session")
		}
		a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)

		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-1", "Before Codex reply steer")
		link := &state.MessageLink{ThreadID: "thread-1", TurnID: "turn-1", SessionKey: "sess-1"}
		msg := &feishu.InboundMessage{MessageID: "m-steer-1", ChatID: sess.ChatID, ChatType: sess.ChatType, UserID: sess.OwnerUserID, Text: "steer via reply"}
		if steered, err := a.bindings.Continuation.TrySteerInboundReply(msg, link); err != nil || !steered {
			t.Fatalf("TrySteerInboundReply(Codex) = (%v, %v), want (true, nil)", steered, err)
		}
		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-2", "After Codex reply steer")
		assertNotPatched(t, ff, "codex-before")
		if len(ff.replyCards) != 2 {
			t.Fatalf("reply cards after Codex reply steer = %d, want 2", len(ff.replyCards))
		}

		if err := a.bindings.Conversations.ContinueActiveTurn("sess-1", "steer via append"); err != nil {
			t.Fatalf("ContinueActiveTurn(Codex) error = %v", err)
		}
		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-3", "After Codex append steer")
		assertNotPatched(t, ff, "codex-after-reply")
		if len(ff.replyCards) != 3 {
			t.Fatalf("reply cards after Codex append steer = %d, want 3", len(ff.replyCards))
		}

		if err := a.runtimeOwner.EffectRunner.Run(context.Background(), []application.Effect{
			application.SteerTurn{
				Frontend:       identity.FrontendID(a.FrontendID()),
				SessionKey:     "sess-1",
				ThreadID:       "thread-1",
				ExpectedTurnID: "turn-1",
				Text:           "steer via effect",
			},
		}); err != nil {
			t.Fatalf("EffectRunner SteerTurn(Codex) error = %v", err)
		}
		completeQuietDescCommand(t, a, "thread-1", "turn-1", "cmd-4", "After Codex effect steer")
		assertNotPatched(t, ff, "codex-after-append")
		if len(ff.replyCards) != 4 {
			t.Fatalf("reply cards after Codex effect steer = %d, want 4", len(ff.replyCards))
		}
	})

	t.Run("claude", func(t *testing.T) {
		a, ff, _ := newTestApp(t)
		a.cfg.Feishu.Backend = domainbackend.BackendClaude
		a.cfg.Feishu.Quiet = config.QuietModeProgress
		ff.replyCardIDs = []string{"claude-before", "claude-after"}
		runtimeViewOf(a.runtimeOwner).setCodex(nil)
		claude := &fakeClaudeCore{ensureSessionID: "claude-thread-1"}
		runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)

		sessionKey := "feishu:chat:chat-claude-steer"
		wsID := a.cfg.Workspaces[0].ID
		const threadID = "claude-thread-1"
		const turnID = "claude-turn-1"
		sub := &domainsubmission.Submission{
			ID:                   "sub-claude-1",
			SessionKey:           sessionKey,
			WorkspaceID:          wsID,
			UserID:               "user-1",
			ChatID:               "chat-claude-steer",
			TriggerMessageID:     "msg-claude-root",
			SourceMessageIDs:     []string{"msg-claude-root"},
			SourceRootMessageIDs: []string{"msg-claude-root"},
			InputText:            "original",
			ThreadID:             threadID,
			TurnID:               turnID,
			Status:               "running",
		}
		if _, err := a.store.CreateSubmission(sub); err != nil {
			t.Fatalf("CreateSubmission: %v", err)
		}
		if err := a.store.UpsertSession(&conversation.Session{
			Key:                     sessionKey,
			WorkspaceID:             wsID,
			ChatID:                  "chat-claude-steer",
			ChatType:                "group",
			OwnerUserID:             "user-1",
			RootMessageID:           "msg-claude-root",
			ActiveThreadID:          threadID,
			ActiveThreadWorkspaceID: wsID,
			ActiveTurnID:            turnID,
			ActiveSubmissionID:      sub.ID,
			Status:                  "turn_in_progress",
			ActiveOperations: []conversation.SessionActiveOperation{{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: sub.ID,
				ThreadID:     threadID,
				TurnID:       turnID,
			}},
		}); err != nil {
			t.Fatalf("UpsertSession: %v", err)
		}
		if err := a.store.UpsertMessageLink(&state.MessageLink{
			MessageID:  "msg-claude-root",
			SessionKey: sessionKey,
			ThreadID:   threadID,
			TurnID:     turnID,
		}); err != nil {
			t.Fatalf("UpsertMessageLink: %v", err)
		}
		a.runtimeOwner.TurnBindings.BindTurnSubmission(threadID, turnID, sessionKey, sub.ID)
		markSessionThreadLive(a, sessionKey, threadID)

		a.bindings.TurnPresentation.NoteTurnStarted(sessionKey, sub)
		completeQuietDescCommand(t, a, threadID, turnID, "cmd-1", "Before Claude steer")

		a.HandleFeishuMessage(&feishu.InboundMessage{
			MessageID:       "msg-claude-steer",
			ChatID:          "chat-claude-steer",
			ChatType:        "group",
			UserID:          "user-1",
			Text:            "redirect Claude",
			RootMessageID:   "msg-claude-root",
			ParentMessageID: "msg-claude-root",
		})
		if len(claude.startSteerTurnCalls) != 1 {
			t.Fatalf("startSteerTurnCalls = %d, want 1", len(claude.startSteerTurnCalls))
		}

		completeQuietDescCommand(t, a, threadID, turnID, "cmd-2", "After Claude steer")
		assertNotPatched(t, ff, "claude-before")
		if len(ff.replyCards) != 2 {
			t.Fatalf("Claude reply cards after steer = %d, want 2", len(ff.replyCards))
		}
	})
}
