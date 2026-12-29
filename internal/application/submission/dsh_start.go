package submission

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/domain/workspace"
)

// StartNextDSHSubmissionWithFailureNotice starts a non-steer DSH submission.
func (s SubmissionQueueService) StartNextDSHSubmissionWithFailureNotice(sessionKey string, sess *conversation.Session, sub *domainsubmission.Submission, ws *workspace.Workspace, notifyFailure bool) error {
	return s.StartNextDSHSubmissionWithFailureNoticeEx(sessionKey, sess, sub, ws, notifyFailure, false, "")
}

// StartNextDSHSubmissionWithFailureNoticeEx handles DSH submission startup and steer.
func (s SubmissionQueueService) StartNextDSHSubmissionWithFailureNoticeEx(sessionKey string, sess *conversation.Session, sub *domainsubmission.Submission, ws *workspace.Workspace, notifyFailure, steer bool, expectedTurnID string) error {
	a := s.Deps
	appState := a.AppState
	var dshClient QueueDSHClient
	if a.DSHClient != nil {
		dshClient = a.DSHClient()
	}
	if dshClient == nil {
		err := fmt.Errorf("dsh backend not initialized")
		threadID := ""
		if sess != nil {
			threadID = strings.TrimSpace(sess.ActiveThreadID)
		}
		s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
		return err
	}

	threadID := strings.TrimSpace(sess.ActiveThreadID)
	if !steer && !(sub != nil && conversation.CanResumeThreadForWorkspace(sess, sub.WorkspaceID)) {
		threadID = ""
		conversation.ClearThreadContext(sess)
	}

	promptText := strings.TrimSpace(sub.InputText)
	imagePaths := make([]string, 0, len(sub.Attachments))
	for _, att := range sub.Attachments {
		if strings.TrimSpace(att.LocalPath) != "" {
			if strings.EqualFold(strings.TrimSpace(att.Kind), "image") {
				imagePaths = append(imagePaths, strings.TrimSpace(att.LocalPath))
			} else if strings.TrimSpace(att.Name) != "" {
				if promptText != "" {
					promptText += "\n"
				}
				promptText += fmt.Sprintf("[附件 %s: %s]", att.Name, att.LocalPath)
			}
		}
	}
	if promptText == "" && len(imagePaths) == 0 {
		err := fmt.Errorf("submission %q has no input", sub.ID)
		s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
		return err
	}

	if steer {
		if threadID == "" {
			err := fmt.Errorf("dsh steer requires an active session")
			s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
			return err
		}
		if expectedTurnID == "" {
			expectedTurnID = strings.TrimSpace(sess.ActiveTurnID)
		}
		if a.TurnStream != nil && expectedTurnID != "" {
			a.TurnStream.NoteTurnSteered(expectedTurnID)
		}
		turnCtx, turnCancel := context.WithTimeout(a.context(), 30*time.Second)
		err := dshClient.StartSteerTurn(turnCtx, sessionKey, sub.ID, threadID, expectedTurnID, promptText, imagePaths)
		turnCancel()
		if err != nil {
			s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
			return err
		}
		sub.ThreadID = threadID
		sub.TurnID = expectedTurnID
		sub.Status = domainsubmission.SubmissionStatusRunning.String()
		_ = appState.MarkSubmissionRunning(sub.ID, threadID, expectedTurnID)
		a.ReplyContinuation.RecordSubmissionSourceLinks(sub)
		a.MarkSubmissionRunningReactions(sub)
		return nil
	}

	snapshot, err := s.modelSnapshot(sess, sub)
	if err != nil {
		s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
		return err
	}

	ensureCtx, ensureCancel := context.WithTimeout(a.context(), 30*time.Second)
	dshSessionID, err := dshClient.EnsureSession(ensureCtx, sessionKey, ws, threadID, snapshot.Model)
	ensureCancel()
	// A backend that is merely down or still starting is not a session-level
	// failure: retrying here would silently replace the durable DSH session with
	// an empty one. Keep the lineage and let the caller retry after recovery.
	if err != nil && threadID != "" && !errors.Is(err, domainbackend.ErrBackendUnavailable) {
		slog.Warn("DSH session resume failed; starting fresh session",
			"session_key", sessionKey,
			"submission_id", sub.ID,
			"session_id", threadID,
			"error", err,
		)
		conversation.ClearThreadContext(sess)
		_, _ = appState.UpdateSession(sessionKey, func(current *conversation.Session) {
			if current == nil {
				return
			}
			conversation.ClearThreadContext(current)
		})
		ensureCtx, ensureCancel = context.WithTimeout(a.context(), 30*time.Second)
		dshSessionID, err = dshClient.EnsureSession(ensureCtx, sessionKey, ws, "", snapshot.Model)
		ensureCancel()
	}
	if err != nil {
		s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
		return err
	}

	sub.ThreadID = dshSessionID
	sub.Status = domainsubmission.SubmissionStatusRunning.String()
	a.RuntimeState.NotePendingTurnBinding(dshSessionID, sessionKey, sub.ID)
	if _, err := appState.UpdateSession(sessionKey, func(current *conversation.Session) {
		if current == nil {
			return
		}
		conversation.SetThreadContext(
			current,
			sub.WorkspaceID,
			dshSessionID,
			firstNonEmpty(strings.TrimSpace(current.ActiveThreadName), "DSH"),
			firstNonEmpty(strings.TrimSpace(current.ActiveThreadPreview), truncate(promptText, 48)),
		)
		conversation.UpsertActiveOperation(current, conversation.SessionActiveOperation{
			Kind:         conversation.OpKindSubmission,
			SubmissionID: sub.ID,
			ThreadID:     dshSessionID,
		})
		current.Status = conversation.SessionStatusTurnStarting.String()
	}); err != nil {
		a.RuntimeState.ClearPendingTurnBindingForSubmission(dshSessionID, sub.ID)
		return err
	}
	if err := appState.MarkSubmissionRunning(sub.ID, dshSessionID, ""); err != nil {
		a.RuntimeState.ClearPendingTurnBindingForSubmission(dshSessionID, sub.ID)
		return err
	}
	a.LiveThread.MarkSessionThreadLive(sessionKey, dshSessionID)
	a.ReplyContinuation.RecordSubmissionSourceLinks(sub)
	a.MarkSubmissionRunningReactions(sub)

	turnCtx, turnCancel := context.WithTimeout(a.context(), 30*time.Second)
	finalPrompt := promptText
	if prefix := s.teamPromptPrefix(sessionKey, dshSessionID, sub); prefix != "" {
		finalPrompt = prefix + "\n\n" + finalPrompt
	}
	err = dshClient.StartTurn(turnCtx, sessionKey, sub.ID, dshSessionID, finalPrompt, imagePaths)
	turnCancel()
	if err != nil {
		s.HandleSubmissionStartFailure(sessionKey, dshSessionID, sub, err, notifyFailure)
		return err
	}
	return nil
}
