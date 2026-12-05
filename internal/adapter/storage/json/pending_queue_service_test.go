package json

import (
	"context"
	appsubmission "feidex/internal/application/submission"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	"feidex/internal/state"
	"testing"
	"time"
)

func TestPendingQueueServiceStageInboundImagesForSession(t *testing.T) {
	app := newPendingQueueTestApp(t)
	svc := appsubmission.NewPendingQueueService(appsubmission.PendingDependencies{
		State: app.PendingQueueAppState(), Maintenance: app.PendingQueueRuntimeMaintenance(),
		DefaultWorkspaceID: app.PendingQueueDefaultWorkspaceID,
		AddReaction:        app.PendingQueueAddReaction, RemoveReaction: app.PendingQueueRemoveReaction,
		LogSessionState: app.PendingQueueLogSessionState,
	})

	msg := &feishu.InboundMessage{
		MessageID:     "img-1",
		ChatID:        "chat-1",
		ChatType:      "group",
		UserID:        "user-1",
		RootMessageID: "root-1",
		Attachments:   []feishu.Attachment{{Kind: "image", ResourceKey: "img-key"}},
	}
	if !svc.ShouldStageInboundImages(msg) {
		t.Fatal("ShouldStageInboundImages() should accept image-only message")
	}
	if svc.ShouldStageInboundImages(&feishu.InboundMessage{Text: "hello", Attachments: msg.Attachments}) {
		t.Fatal("ShouldStageInboundImages() should reject text+image message")
	}
	if !svc.ShouldStageInboundImages(&feishu.InboundMessage{
		MessageID:   "file-1",
		ChatID:      "chat-1",
		ChatType:    "group",
		UserID:      "user-1",
		Attachments: []feishu.Attachment{{Kind: "file", ResourceKey: "file-key"}},
	}) {
		t.Fatal("ShouldStageInboundImages() should accept file-only message")
	}

	if err := svc.StageInboundImagesForSession(msg, "sess-1", func(_ *feishu.InboundMessage, _, _ string) ([]domainsubmission.SubmissionAttachment, error) {
		return []domainsubmission.SubmissionAttachment{{Kind: "image", Name: "image.png", LocalPath: "/tmp/image.png"}}, nil
	}); err != nil {
		t.Fatalf("StageInboundImagesForSession() error = %v", err)
	}

	sess := app.store.GetSession("sess-1")
	if sess == nil || len(sess.StagedImages) != 1 || sess.Status != "queued" {
		t.Fatalf("session after stage = %+v", sess)
	}
	if sess.StagedImages[0].Kind != "image" {
		t.Fatalf("staged kind = %q, want image", sess.StagedImages[0].Kind)
	}

	fileMsg := &feishu.InboundMessage{
		MessageID:     "file-2",
		ChatID:        "chat-1",
		ChatType:      "group",
		UserID:        "user-1",
		RootMessageID: "root-2",
		Attachments:   []feishu.Attachment{{Kind: "file", ResourceKey: "file-key"}},
	}
	if err := svc.StageInboundImagesForSession(fileMsg, "sess-2", func(_ *feishu.InboundMessage, _, _ string) ([]domainsubmission.SubmissionAttachment, error) {
		return []domainsubmission.SubmissionAttachment{{Kind: "file", Name: "debug.tar.gz", LocalPath: "/tmp/debug.tar.gz"}}, nil
	}); err != nil {
		t.Fatalf("StageInboundImagesForSession(file) error = %v", err)
	}
	stagedFile := app.store.GetSession("sess-2")
	if stagedFile == nil || len(stagedFile.StagedImages) != 1 || stagedFile.StagedImages[0].Kind != "file" {
		t.Fatalf("staged file = %+v", stagedFile)
	}
	if len(app.added) == 0 || app.added[0] != "img-1:"+appsubmission.QueueReactionEmoji {
		t.Fatalf("added reactions = %+v, want queue reaction", app.added)
	}
}

func TestPendingQueueServiceReactionWrappersAndDiscardSession(t *testing.T) {
	app := newPendingQueueTestApp(t)
	svc := appsubmission.NewPendingQueueService(appsubmission.PendingDependencies{
		State: app.PendingQueueAppState(), Maintenance: app.PendingQueueRuntimeMaintenance(),
		DefaultWorkspaceID: app.PendingQueueDefaultWorkspaceID,
		AddReaction:        app.PendingQueueAddReaction, RemoveReaction: app.PendingQueueRemoveReaction,
		LogSessionState: app.PendingQueueLogSessionState,
	})

	if err := app.store.UpsertSession(&conversation.Session{
		Key:         "sess-1",
		WorkspaceID: "default",
		Status:      "queued",
		Queue:       []string{"sub-1"},
		StagedImages: []conversation.SessionStagedImage{
			{SourceMessageID: "img-1", CreatedAt: time.Now().Unix()},
		},
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}
	if _, err := app.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-1",
		SessionKey:       "sess-1",
		WorkspaceID:      "default",
		TriggerMessageID: "msg-1",
		SourceMessageIDs: []string{"src-1"},
		Status:           "queued",
	}); err != nil {
		t.Fatalf("CreateSubmission() error = %v", err)
	}

	sub := app.store.GetSubmission("sub-1")
	svc.MarkSubmissionQueuedReactions(sub)
	svc.MarkSubmissionRunningReactions(sub)
	svc.ClearSubmissionProcessingReactions(sub)
	if len(app.added) == 0 || len(app.removed) == 0 {
		t.Fatalf("reaction wrappers did not call client: added=%+v removed=%+v", app.added, app.removed)
	}

	if discarded := svc.DiscardSessionPendingInputs("sess-1"); discarded != 2 {
		t.Fatalf("DiscardSessionPendingInputs() = %d, want 2", discarded)
	}
	sess := app.store.GetSession("sess-1")
	if sess == nil || sess.Status != "idle" || len(sess.Queue) != 0 || len(sess.StagedImages) != 0 {
		t.Fatalf("session after discard = %+v", sess)
	}
}

func TestPendingQueueServiceDiscardPendingInputByMessageID(t *testing.T) {
	app := newPendingQueueTestApp(t)
	svc := appsubmission.NewPendingQueueService(appsubmission.PendingDependencies{
		State: app.PendingQueueAppState(), Maintenance: app.PendingQueueRuntimeMaintenance(),
		DefaultWorkspaceID: app.PendingQueueDefaultWorkspaceID,
		AddReaction:        app.PendingQueueAddReaction, RemoveReaction: app.PendingQueueRemoveReaction,
		LogSessionState: app.PendingQueueLogSessionState,
	})
	sessionKey := "feishu:chat:chat"

	if err := app.store.UpsertSession(&conversation.Session{
		Key:         sessionKey,
		WorkspaceID: "default",
		ChatID:      "chat",
		ChatType:    "p2p",
		OwnerUserID: "user",
		Status:      "queued",
		Queue:       []string{"sub-1"},
		StagedImages: []conversation.SessionStagedImage{
			{
				SourceMessageID: "img-staged",
				Name:            "image.png",
				LocalPath:       "/tmp/image.png",
				CreatedAt:       time.Now().Unix(),
			},
		},
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}
	if _, err := app.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-1",
		SessionKey:       sessionKey,
		WorkspaceID:      "default",
		TriggerMessageID: "msg-queued",
		SourceMessageIDs: []string{"msg-queued", "img-bound"},
		Status:           "queued",
	}); err != nil {
		t.Fatalf("CreateSubmission() error = %v", err)
	}

	if !svc.DiscardPendingInputByMessageID("img-staged") {
		t.Fatal("expected staged image discard to succeed")
	}
	sess := app.store.GetSession(sessionKey)
	if sess == nil || len(sess.StagedImages) != 0 {
		t.Fatalf("expected staged images to be removed, got %#v", sess)
	}

	if !svc.DiscardPendingInputByMessageID("msg-queued") {
		t.Fatal("expected queued submission discard to succeed")
	}
	sess = app.store.GetSession(sessionKey)
	if sess == nil {
		t.Fatal("expected session")
	}
	if len(sess.Queue) != 0 || sess.Status != "idle" {
		t.Fatalf("expected session to become idle, got %#v", sess)
	}
	if sub := app.store.GetSubmission("sub-1"); sub != nil {
		t.Fatalf("expected queued submission to be released from runtime store, got %#v", sub)
	}
}

func TestDiscardQueuedSubmissionFromSessionSnapshotPreservesCurrentSessionState(t *testing.T) {
	app := newPendingQueueTestApp(t)
	svc := appsubmission.NewPendingQueueService(appsubmission.PendingDependencies{
		State: app.PendingQueueAppState(), Maintenance: app.PendingQueueRuntimeMaintenance(),
		DefaultWorkspaceID: app.PendingQueueDefaultWorkspaceID,
		AddReaction:        app.PendingQueueAddReaction, RemoveReaction: app.PendingQueueRemoveReaction,
		LogSessionState: app.PendingQueueLogSessionState,
	})

	if err := app.store.UpsertSession(&conversation.Session{
		Key:                "sess-1",
		WorkspaceID:        "default",
		ActiveThreadID:     "thread-1",
		ActiveTurnID:       "turn-running",
		ActiveSubmissionID: "sub-running",
		Status:             "queued",
		Queue:              []string{"sub-queued"},
		ActiveOperations: []conversation.SessionActiveOperation{
			{
				Kind:         "submission",
				SubmissionID: "sub-running",
				ThreadID:     "thread-1",
				TurnID:       "turn-running",
				StartedAt:    time.Now().Unix(),
			},
		},
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}
	if _, err := app.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-queued",
		SessionKey:       "sess-1",
		WorkspaceID:      "default",
		TriggerMessageID: "msg-queued",
		SourceMessageIDs: []string{"msg-queued"},
		Status:           "queued",
	}); err != nil {
		t.Fatalf("CreateSubmission() error = %v", err)
	}

	staleSnapshot := app.store.GetSession("sess-1")
	queuedSub := app.store.GetSubmission("sub-queued")
	if staleSnapshot == nil || queuedSub == nil {
		t.Fatalf("missing stale snapshot or queued submission: %+v / %+v", staleSnapshot, queuedSub)
	}

	if _, err := app.store.UpdateSession("sess-1", func(current *conversation.Session) {
		current.ActiveOperations = nil
		current.ActiveTurnID = ""
		current.ActiveSubmissionID = ""
		current.Status = "idle"
	}); err != nil {
		t.Fatalf("UpdateSession() error = %v", err)
	}

	if !svc.DiscardQueuedSubmissionFromSessionSnapshot(staleSnapshot, "sub-queued", queuedSub) {
		t.Fatal("DiscardQueuedSubmissionFromSessionSnapshot() should discard queued submission")
	}

	sess := app.store.GetSession("sess-1")
	if sess == nil {
		t.Fatal("expected session")
	}
	if sess.ActiveSubmissionID != "" || len(sess.ActiveOperations) != 0 {
		t.Fatalf("session should not restore stale in-flight submission state: %+v", sess)
	}
	if len(sess.Queue) != 0 || sess.Status != "idle" {
		t.Fatalf("session after discard = %+v, want idle with empty queue", sess)
	}
	if got := app.store.GetSubmission("sub-queued"); got != nil {
		t.Fatalf("queued submission after discard = %+v, want runtime cleanup", got)
	}
}

func TestDiscardQueuedSubmissionRestoresActiveStatusWhileTurnRunning(t *testing.T) {
	app := newPendingQueueTestApp(t)
	svc := appsubmission.NewPendingQueueService(appsubmission.PendingDependencies{
		State: app.PendingQueueAppState(), Maintenance: app.PendingQueueRuntimeMaintenance(),
		DefaultWorkspaceID: app.PendingQueueDefaultWorkspaceID,
		AddReaction:        app.PendingQueueAddReaction, RemoveReaction: app.PendingQueueRemoveReaction,
		LogSessionState: app.PendingQueueLogSessionState,
	})

	if err := app.store.UpsertSession(&conversation.Session{
		Key:                "sess-active",
		WorkspaceID:        "default",
		ActiveThreadID:     "thread-1",
		ActiveTurnID:       "turn-1",
		ActiveSubmissionID: "sub-1",
		Status:             conversation.SessionStatusQueued.String(),
		Queue:              []string{"sub-2"},
		ActiveOperations: []conversation.SessionActiveOperation{
			{
				Kind:         conversation.OpKindSubmission,
				SubmissionID: "sub-1",
				ThreadID:     "thread-1",
				TurnID:       "turn-1",
				StartedAt:    time.Now().Unix(),
			},
		},
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}
	if _, err := app.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-2",
		SessionKey:       "sess-active",
		WorkspaceID:      "default",
		TriggerMessageID: "msg-2",
		SourceMessageIDs: []string{"msg-2"},
		Status:           domainsubmission.SubmissionStatusQueued.String(),
	}); err != nil {
		t.Fatalf("CreateSubmission() error = %v", err)
	}

	if !svc.DiscardPendingInputByMessageID("msg-2") {
		t.Fatal("expected queued submission recall to succeed")
	}
	sess := app.store.GetSession("sess-active")
	if sess == nil {
		t.Fatal("expected session")
	}
	if len(sess.Queue) != 0 {
		t.Fatalf("expected queue to be empty, got %+v", sess.Queue)
	}
	if sess.Status != conversation.SessionStatusTurnInProgress.String() {
		t.Fatalf("session status = %q, want %q", sess.Status, conversation.SessionStatusTurnInProgress.String())
	}
}

type pendingQueueTestApp struct {
	store *state.Store

	added   []string
	removed []string
}

func newPendingQueueTestApp(t *testing.T) *pendingQueueTestApp {
	t.Helper()
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("Open(store) error = %v", err)
	}
	return &pendingQueueTestApp{store: store}
}

func (a *pendingQueueTestApp) PendingQueueAppState() appsubmission.PendingQueueStateProvider {
	return pendingQueueTestState{store: a.store}
}

func (a *pendingQueueTestApp) PendingQueueRuntimeMaintenance() appsubmission.PendingQueueRuntimeMaintenanceProvider {
	return pendingQueueTestRuntimeMaintenance{store: a.store}
}

func (a *pendingQueueTestApp) PendingQueueDefaultWorkspaceID() string {
	return "default"
}

func (a *pendingQueueTestApp) PendingQueueAddReaction(_ context.Context, messageID, emoji string) error {
	a.added = append(a.added, messageID+":"+emoji)
	return nil
}

func (a *pendingQueueTestApp) PendingQueueRemoveReaction(_ context.Context, messageID, emoji string) error {
	a.removed = append(a.removed, messageID+":"+emoji)
	return nil
}

func (a *pendingQueueTestApp) PendingQueueLogSessionState(_, _ string, _ *conversation.Session) {}

type pendingQueueTestState struct {
	store *state.Store
}

func (s pendingQueueTestState) Session(key string) *conversation.Session {
	return s.store.GetSession(key)
}

func (s pendingQueueTestState) Sessions() []*conversation.Session {
	return s.store.AllSessions()
}

func (s pendingQueueTestState) Submission(id string) *domainsubmission.Submission {
	return s.store.GetSubmission(id)
}

func (s pendingQueueTestState) SaveSession(sess *conversation.Session) error {
	return s.store.UpsertSession(sess)
}

func (s pendingQueueTestState) UpdateSession(key string, mutate func(*conversation.Session)) (*conversation.Session, error) {
	return s.store.UpdateSession(key, mutate)
}

func (s pendingQueueTestState) UpdateSubmission(id string, mutate func(*domainsubmission.Submission)) error {
	return s.store.UpdateSubmission(id, mutate)
}

type pendingQueueTestRuntimeMaintenance struct {
	store *state.Store
}

func (m pendingQueueTestRuntimeMaintenance) CleanupSubmissionRuntimeState(sub *domainsubmission.Submission) {
	if sub == nil {
		return
	}
	m.store.DeleteSubmission(sub.ID)
}
