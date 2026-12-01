package feishuapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	dshruntime "feidex/internal/runtime/dsh"
)

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func (s *fakeAGYACPServer) completeFirstPrompt(replyText string) bool {
	s.mu.Lock()
	id := s.firstPromptID
	send := s.firstPromptSend
	s.firstPromptID = nil
	s.firstPromptSend = nil
	s.mu.Unlock()
	if id == nil || send == nil {
		return false
	}
	if strings.TrimSpace(replyText) != "" {
		send(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "agy-sess-1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": replyText},
				},
			},
		})
	}
	send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	return true
}

func TestAGYQueuedMessageStartsWithoutActorDeadlock(t *testing.T) {
	srv := newFakeAGYACPServer()
	a, _ := newTestAGYApp(t, srv)

	chatID := "chat-agy-queue-deadlock"
	msg1 := &feishu.InboundMessage{
		MessageID: "om-agy-q1",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "trigger_steer_base",
		CreatedAt: time.Now().Unix(),
	}
	msg2 := &feishu.InboundMessage{
		MessageID: "om-agy-q2",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "queued second prompt",
		CreatedAt: time.Now().Unix(),
	}
	sessionKey := a.configView().makeSessionKey(msg1)

	a.HandleFeishuMessage(msg1)
	select {
	case <-srv.firstPromptReadyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first AGY prompt to start")
	}

	// Queue second message while first turn is running.
	a.HandleFeishuMessage(msg2)
	sess := a.stateView.Session(sessionKey)
	if sess == nil || len(sess.Queue) != 1 {
		t.Fatalf("expected second AGY message to be queued, sess = %+v", sess)
	}

	// Complete turn 1; FinishTurn must schedule StartNextSubmissionAsync for msg2
	// without deadlocking SessionActors via BindAGYSessionThread.
	if !srv.completeFirstPrompt("First reply") {
		t.Fatal("expected first AGY prompt to be pending")
	}

	waitForCondition(t, 4*time.Second, "second AGY prompt to execute and session to return idle", func() bool {
		srv.mu.Lock()
		sawSecond := false
		for _, p := range srv.prompts {
			if strings.Contains(p, "queued second prompt") {
				sawSecond = true
				break
			}
		}
		srv.mu.Unlock()
		if !sawSecond {
			return false
		}
		cur := a.stateView.Session(sessionKey)
		return cur != nil && !conversation.HasInFlightSubmission(cur) && len(cur.Queue) == 0 && cur.Status == conversation.SessionStatusIdle.String()
	})
}

func TestAGYQueueRecallAndSubsequentMessageDoesNotWedgeSession(t *testing.T) {
	srv := newFakeAGYACPServer()
	a, _ := newTestAGYApp(t, srv)

	chatID := "chat-agy-recall"
	msg1 := &feishu.InboundMessage{
		MessageID: "om-agy-r1",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "trigger_steer_base",
		CreatedAt: time.Now().Unix(),
	}
	msg2 := &feishu.InboundMessage{
		MessageID: "om-agy-r2",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "recalled queued message",
		CreatedAt: time.Now().Unix(),
	}
	msg3 := &feishu.InboundMessage{
		MessageID: "om-agy-r3",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "third message after recall",
		CreatedAt: time.Now().Unix(),
	}
	sessionKey := a.configView().makeSessionKey(msg1)

	a.HandleFeishuMessage(msg1)
	select {
	case <-srv.firstPromptReadyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first AGY prompt")
	}

	a.HandleFeishuMessage(msg2)
	if sess := a.stateView.Session(sessionKey); sess == nil || len(sess.Queue) != 1 {
		t.Fatalf("expected msg2 queued, sess = %+v", sess)
	}

	// Recall queued msg2 while msg1 is still in flight.
	a.HandleFeishuRecall(&feishu.MessageRecall{
		MessageID: msg2.MessageID,
		ChatID:    chatID,
	})
	sess := a.stateView.Session(sessionKey)
	if sess == nil || len(sess.Queue) != 0 {
		t.Fatalf("expected queue empty after recall, sess = %+v", sess)
	}
	if sess.Status != conversation.SessionStatusTurnInProgress.String() && sess.Status != conversation.SessionStatusTurnStarting.String() {
		t.Fatalf("expected active status while msg1 still runs after recalling msg2, got %q", sess.Status)
	}

	// Complete msg1 -> session must return cleanly to idle.
	if !srv.completeFirstPrompt("Done 1") {
		t.Fatal("expected first AGY prompt to be pending")
	}
	waitForCondition(t, 4*time.Second, "session to become idle after msg1 completes", func() bool {
		cur := a.stateView.Session(sessionKey)
		return cur != nil && !conversation.HasInFlightSubmission(cur) && len(cur.Queue) == 0 && cur.Status == conversation.SessionStatusIdle.String()
	})

	// Send msg3 -> must run immediately, not get stuck in queue.
	a.HandleFeishuMessage(msg3)
	waitForCondition(t, 4*time.Second, "msg3 to execute and return session to idle", func() bool {
		srv.mu.Lock()
		sawThird := false
		for _, p := range srv.prompts {
			if strings.Contains(p, "third message after recall") {
				sawThird = true
				break
			}
		}
		srv.mu.Unlock()
		if !sawThird {
			return false
		}
		cur := a.stateView.Session(sessionKey)
		return cur != nil && !conversation.HasInFlightSubmission(cur) && len(cur.Queue) == 0 && cur.Status == conversation.SessionStatusIdle.String()
	})
}

func TestCodexQueueRecallAndSubsequentMessageDoesNotWedgeSession(t *testing.T) {
	a, _, fc := newTestApp(t)

	turnCount := 0
	fc.callHook = func(_ context.Context, method string, params any, result any) error {
		switch method {
		case "thread/start":
			return json.Unmarshal([]byte(`{"thread":{"id":"thr-recall-1","preview":"hello"}}`), result)
		case "turn/start":
			turnCount++
			if turnCount == 1 {
				return json.Unmarshal([]byte(`{"turn":{"id":"turn-recall-1","status":"inProgress","items":[]}}`), result)
			}
			return json.Unmarshal([]byte(`{"turn":{"id":"turn-recall-3","status":"inProgress","items":[]}}`), result)
		default:
			return nil
		}
	}

	chatID := "chat-codex-recall"
	msg1 := &feishu.InboundMessage{
		MessageID: "om-cdx-1",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "first codex prompt",
		CreatedAt: time.Now().Unix(),
	}
	msg2 := &feishu.InboundMessage{
		MessageID: "om-cdx-2",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "queued codex prompt",
		CreatedAt: time.Now().Unix(),
	}
	msg3 := &feishu.InboundMessage{
		MessageID: "om-cdx-3",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "third codex prompt",
		CreatedAt: time.Now().Unix(),
	}
	sessionKey := a.configView().makeSessionKey(msg1)

	a.HandleFeishuMessage(msg1)
	if sess := a.stateView.Session(sessionKey); sess == nil || sess.ActiveTurnID != "turn-recall-1" {
		t.Fatalf("expected turn-recall-1 active, sess = %+v", sess)
	}

	a.HandleFeishuMessage(msg2)
	if sess := a.stateView.Session(sessionKey); sess == nil || len(sess.Queue) != 1 {
		t.Fatalf("expected msg2 queued, sess = %+v", sess)
	}

	a.HandleFeishuRecall(&feishu.MessageRecall{
		MessageID: msg2.MessageID,
		ChatID:    chatID,
	})
	sess := a.stateView.Session(sessionKey)
	if sess == nil || len(sess.Queue) != 0 || sess.Status != conversation.SessionStatusTurnInProgress.String() {
		t.Fatalf("expected turn_in_progress with empty queue after recall, sess = %+v", sess)
	}

	// Complete turn 1.
	handleNotification(a.BackendRuntimeDeps(), "turn/completed", json.RawMessage(`{"threadId":"thr-recall-1","turn":{"id":"turn-recall-1","status":"completed"}}`))
	waitForCondition(t, 2*time.Second, "codex session idle after turn 1", func() bool {
		cur := a.stateView.Session(sessionKey)
		return cur != nil && !conversation.HasInFlightSubmission(cur) && cur.Status == conversation.SessionStatusIdle.String()
	})

	// Send msg3 -> must start immediately as turn-recall-3.
	a.HandleFeishuMessage(msg3)
	sess = a.stateView.Session(sessionKey)
	if sess == nil || sess.ActiveTurnID != "turn-recall-3" || len(sess.Queue) != 0 {
		t.Fatalf("expected msg3 to start immediately as turn-recall-3, sess = %+v", sess)
	}
}

func TestStopRecoversOrphanedTurnStartingOperation(t *testing.T) {
	a, _, _ := newTestApp(t)
	chatID := "chat-orphan-stop"
	msg := &feishu.InboundMessage{
		MessageID: "om-stop-1",
		ChatID:    chatID,
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "/stop",
		CreatedAt: time.Now().Unix(),
	}
	sessionKey := a.configView().makeSessionKey(msg)

	if err := a.stateView.SaveSession(&conversation.Session{
		Key:                sessionKey,
		WorkspaceID:        "default",
		ChatID:             chatID,
		ChatType:           "p2p",
		OwnerUserID:        "user-1",
		ActiveThreadID:     "thr-orphan-1",
		ActiveSubmissionID: "sub-orphan-1",
		Status:             conversation.SessionStatusTurnStarting.String(),
		ActiveOperations: []conversation.SessionActiveOperation{
			{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: "sub-orphan-1",
				ThreadID:     "thr-orphan-1",
				TurnID:       "",
			},
		},
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if _, err := a.stateView.CreateSubmission(&domainsubmission.Submission{
		ID:          "sub-orphan-1",
		SessionKey:  sessionKey,
		WorkspaceID: "default",
		Status:      domainsubmission.SubmissionStatusRunning.String(),
	}); err != nil {
		t.Fatalf("CreateSubmission: %v", err)
	}

	res, err := a.bindings.ConversationControls.Stop(sessionKey)
	if err != nil {
		t.Fatalf("Stop() returned error on orphaned turn_starting session: %v", err)
	}
	if !res.Interrupted {
		t.Fatalf("Stop() result = %+v, want Interrupted=true", res)
	}
	sess := a.stateView.Session(sessionKey)
	if sess == nil || conversation.HasActiveWork(sess) || sess.Status != conversation.SessionStatusIdle.String() {
		t.Fatalf("expected orphaned session recovered to idle, got %+v", sess)
	}
	sub := a.stateView.Submission("sub-orphan-1")
	if sub == nil || !sub.Finalized || sub.Status != domainsubmission.SubmissionStatusInterrupted.String() {
		t.Fatalf("expected orphaned submission finalized as interrupted, got %+v", sub)
	}
}

func TestStopRecoversAGYAndDSHGhostActiveTurn(t *testing.T) {
	t.Run("agy_ghost_turn", func(t *testing.T) {
		srv := newFakeAGYACPServer()
		a, _ := newTestAGYApp(t, srv)
		chatID := "chat-agy-ghost"
		sessionKey := a.configView().makeSessionKey(&feishu.InboundMessage{ChatID: chatID, ChatType: "p2p", UserID: "user-1"})

		if err := a.stateView.SaveSession(&conversation.Session{
			Key:                sessionKey,
			WorkspaceID:        "default",
			ChatID:             chatID,
			ChatType:           "p2p",
			OwnerUserID:        "user-1",
			ActiveThreadID:     "agy-sess-ghost",
			ActiveTurnID:       "agy-turn-ghost",
			ActiveSubmissionID: "sub-agy-ghost",
			Status:             conversation.SessionStatusTurnInProgress.String(),
			ActiveOperations: []conversation.SessionActiveOperation{
				{
					Kind:         conversation.OpKindSubmission,
					SubmissionID: "sub-agy-ghost",
					ThreadID:     "agy-sess-ghost",
					TurnID:       "agy-turn-ghost",
				},
			},
		}); err != nil {
			t.Fatalf("SaveSession: %v", err)
		}
		if _, err := a.stateView.CreateSubmission(&domainsubmission.Submission{
			ID:          "sub-agy-ghost",
			SessionKey:  sessionKey,
			WorkspaceID: "default",
			ThreadID:    "agy-sess-ghost",
			TurnID:      "agy-turn-ghost",
			Status:      domainsubmission.SubmissionStatusRunning.String(),
		}); err != nil {
			t.Fatalf("CreateSubmission: %v", err)
		}

		res, err := a.bindings.ConversationControls.Stop(sessionKey)
		if err != nil {
			t.Fatalf("AGY Stop() error = %v", err)
		}
		if !res.Interrupted {
			t.Fatalf("AGY Stop() result = %+v, want Interrupted=true", res)
		}
		sess := a.stateView.Session(sessionKey)
		if sess == nil || conversation.HasActiveWork(sess) || sess.Status != conversation.SessionStatusIdle.String() {
			t.Fatalf("expected AGY ghost session recovered to idle, got %+v", sess)
		}
	})

	t.Run("dsh_ghost_turn", func(t *testing.T) {
		a, _, _ := newTestApp(t)
		a.cfg.Feishu.Backend = domainbackend.BackendDSH
		recomposeTestApp(a)
		selectBackendForTest(a, domainbackend.BackendDSH)
		dshCore := dshruntime.NewService(dshruntime.Deps{
			Context: func() context.Context { return context.Background() },
			Cfg:     a.cfg.DSH,
		})
		a.runtimeOwner.SetDSHCore(dshCore)
		t.Cleanup(func() { _ = dshCore.Close() })

		chatID := "chat-dsh-ghost"
		sessionKey := a.configView().makeSessionKey(&feishu.InboundMessage{ChatID: chatID, ChatType: "p2p", UserID: "user-1"})

		if err := a.stateView.SaveSession(&conversation.Session{
			Key:                sessionKey,
			WorkspaceID:        "default",
			ChatID:             chatID,
			ChatType:           "p2p",
			OwnerUserID:        "user-1",
			ActiveThreadID:     "dsh-sess-ghost",
			ActiveTurnID:       "dsh-turn-ghost",
			ActiveSubmissionID: "sub-dsh-ghost",
			Status:             conversation.SessionStatusTurnInProgress.String(),
			ActiveOperations: []conversation.SessionActiveOperation{
				{
					Kind:         conversation.OpKindSubmission,
					SubmissionID: "sub-dsh-ghost",
					ThreadID:     "dsh-sess-ghost",
					TurnID:       "dsh-turn-ghost",
				},
			},
		}); err != nil {
			t.Fatalf("SaveSession: %v", err)
		}
		if _, err := a.stateView.CreateSubmission(&domainsubmission.Submission{
			ID:          "sub-dsh-ghost",
			SessionKey:  sessionKey,
			WorkspaceID: "default",
			ThreadID:    "dsh-sess-ghost",
			TurnID:      "dsh-turn-ghost",
			Status:      domainsubmission.SubmissionStatusRunning.String(),
		}); err != nil {
			t.Fatalf("CreateSubmission: %v", err)
		}

		res, err := a.bindings.ConversationControls.Stop(sessionKey)
		if err != nil {
			t.Fatalf("DSH Stop() error = %v", err)
		}
		if !res.Interrupted {
			t.Fatalf("DSH Stop() result = %+v, want Interrupted=true", res)
		}
		sess := a.stateView.Session(sessionKey)
		if sess == nil || conversation.HasActiveWork(sess) || sess.Status != conversation.SessionStatusIdle.String() {
			t.Fatalf("expected DSH ghost session recovered to idle, got %+v", sess)
		}
	})
}

func TestFinishTurnOnFinalizedSubmissionCleansUpLingeringActiveOperation(t *testing.T) {
	a, ff, fc := newTestApp(t)
	fc.callHook = func(_ context.Context, method string, params any, result any) error {
		switch method {
		case "thread/start":
			return json.Unmarshal([]byte(`{"thread":{"id":"thr-fin-2","preview":"next"}}`), result)
		case "turn/start":
			return json.Unmarshal([]byte(`{"turn":{"id":"turn-fin-2","status":"inProgress","items":[]}}`), result)
		default:
			return nil
		}
	}

	chatID := "chat-fin-cleanup"
	sessionKey := a.configView().makeSessionKey(&feishu.InboundMessage{ChatID: chatID, ChatType: "p2p", UserID: "user-1"})
	if err := a.stateView.SaveSession(&conversation.Session{
		Key:                sessionKey,
		WorkspaceID:        "default",
		ChatID:             chatID,
		ChatType:           "p2p",
		OwnerUserID:        "user-1",
		ActiveThreadID:     "thr-fin-1",
		ActiveTurnID:       "turn-fin-1",
		ActiveSubmissionID: "sub-fin-1",
		Status:             conversation.SessionStatusTurnInProgress.String(),
		Queue:              []string{"sub-fin-2"},
		ActiveOperations: []conversation.SessionActiveOperation{
			{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: "sub-fin-1",
				ThreadID:     "thr-fin-1",
				TurnID:       "turn-fin-1",
			},
		},
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if _, err := a.stateView.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-fin-1",
		SessionKey:       sessionKey,
		WorkspaceID:      "default",
		ChatID:           chatID,
		TriggerMessageID: "om-fin-1",
		ThreadID:         "thr-fin-1",
		TurnID:           "turn-fin-1",
		Status:           domainsubmission.SubmissionStatusCompleted.String(),
		Finalized:        true,
	}); err != nil {
		t.Fatalf("CreateSubmission(1): %v", err)
	}
	if _, err := a.stateView.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-fin-2",
		SessionKey:       sessionKey,
		WorkspaceID:      "default",
		ChatID:           chatID,
		TriggerMessageID: "om-fin-2",
		InputText:        "run after finalized cleanup",
		Status:           domainsubmission.SubmissionStatusQueued.String(),
	}); err != nil {
		t.Fatalf("CreateSubmission(2): %v", err)
	}

	ff.mu.Lock()
	beforeReplies := len(ff.replyCards)
	ff.mu.Unlock()
	a.bindings.Turns.FinishTurn("thr-fin-1", "turn-fin-1", "completed")

	waitForCondition(t, 3*time.Second, "queued sub-fin-2 to start after finalized sub-fin-1 cleanup", func() bool {
		cur := a.stateView.Session(sessionKey)
		return cur != nil && cur.ActiveTurnID == "turn-fin-2" && len(cur.Queue) == 0
	})
	ff.mu.Lock()
	afterReplies := len(ff.replyCards)
	ff.mu.Unlock()
	if afterReplies != beforeReplies {
		t.Fatalf("FinishTurn on finalized submission should not re-send terminal cards: before=%d after=%d", beforeReplies, afterReplies)
	}
}
