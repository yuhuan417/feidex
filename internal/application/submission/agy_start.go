package submission

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/domain/workspace"
)

func (s SubmissionQueueService) StartNextAGYSubmissionWithFailureNotice(sessionKey string, sess *conversation.Session, sub *domainsubmission.Submission, ws *workspace.Workspace, notifyFailure bool) error {
	return s.StartNextAGYSubmissionWithFailureNoticeEx(sessionKey, sess, sub, ws, notifyFailure, false, "")
}

func (s SubmissionQueueService) StartNextAGYSubmissionWithFailureNoticeEx(sessionKey string, sess *conversation.Session, sub *domainsubmission.Submission, ws *workspace.Workspace, notifyFailure, steer bool, expectedTurnID string) error {
	a := s.Deps
	appState := a.AppState
	var agyClient QueueAGYClient
	if a.AGYClient != nil {
		agyClient = a.AGYClient()
	}
	if agyClient == nil {
		err := fmt.Errorf("agy backend not initialized")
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

	promptText := buildAGYSubmissionPrompt(sub)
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
			err := fmt.Errorf("agy steer requires an active session")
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
		err := agyClient.StartSteerTurn(turnCtx, sessionKey, threadID, expectedTurnID, promptText, sub.ID, imagePaths)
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
	agySessionID, err := agyClient.EnsureSession(ensureCtx, sessionKey, ws, threadID, snapshot.Model)
	ensureCancel()
	if err != nil && threadID != "" {
		slog.Warn("AGY session resume failed; starting fresh session",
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
		agySessionID, err = agyClient.EnsureSession(ensureCtx, sessionKey, ws, "", snapshot.Model)
		ensureCancel()
	}
	if err != nil {
		s.HandleSubmissionStartFailure(sessionKey, threadID, sub, err, notifyFailure)
		return err
	}

	turnID := fmt.Sprintf("agy-turn-%s", strings.TrimSpace(sub.ID))
	updatedSess, err := appState.UpdateSession(sessionKey, func(current *conversation.Session) {
		if current == nil {
			return
		}
		conversation.SetThreadContext(
			current,
			sub.WorkspaceID,
			agySessionID,
			firstNonEmpty(strings.TrimSpace(current.ActiveThreadName), "AGY"),
			firstNonEmpty(strings.TrimSpace(current.ActiveThreadPreview), truncate(promptText, 48)),
		)
		conversation.UpsertActiveOperation(current, conversation.SessionActiveOperation{
			Kind:         conversation.OpKindSubmission,
			SubmissionID: sub.ID,
			ThreadID:     agySessionID,
			TurnID:       turnID,
		})
		current.Status = conversation.SessionStatusTurnStarting.String()
	})
	if err != nil {
		return err
	}
	sub.ThreadID = agySessionID
	sub.TurnID = turnID
	sub.Status = domainsubmission.SubmissionStatusRunning.String()
	a.RuntimeState.BindTurnSubmission(agySessionID, turnID, sessionKey, sub.ID)
	a.RuntimeState.MarkTurnStartedAt(turnID, time.Now())
	a.RuntimeState.ClearPendingTurnBindingForSubmission(agySessionID, sub.ID)
	if err := appState.MarkSubmissionRunning(sub.ID, agySessionID, turnID); err != nil {
		a.RuntimeState.ClearTurnBinding(turnID)
		return err
	}
	a.LiveThread.MarkSessionThreadLive(sessionKey, agySessionID)
	a.ReplyContinuation.RecordSubmissionSourceLinks(sub)
	recordLegacySessionRootTurnBinding(a.ReplyContinuation, updatedSess, sub, sessionKey, agySessionID, turnID)
	a.TurnStream.NoteTurnStarted(sessionKey, sub)
	a.MarkSubmissionRunningReactions(sub)

	turnCtx, turnCancel := context.WithTimeout(a.context(), 30*time.Second)
	finalPrompt := promptText
	if prefix := s.teamPromptPrefix(sessionKey, agySessionID, sub); prefix != "" {
		finalPrompt = prefix + "\n\n" + finalPrompt
	}
	err = agyClient.StartTurn(turnCtx, sessionKey, agySessionID, turnID, finalPrompt, imagePaths)
	turnCancel()
	if err != nil {
		s.HandleSubmissionStartFailure(sessionKey, agySessionID, sub, err, notifyFailure)
		return err
	}
	return nil
}

func buildAGYSubmissionPrompt(sub *domainsubmission.Submission) string {
	if sub == nil {
		return ""
	}
	text := strings.TrimSpace(sub.InputText)
	if len(sub.Skills) == 0 {
		return text
	}
	var prefix []string
	seen := map[string]struct{}{}
	for _, sk := range sub.Skills {
		name := strings.TrimSpace(sk.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		if !strings.HasPrefix(name, "/") {
			name = "/" + name
		}
		prefix = append(prefix, name)
	}
	if len(prefix) == 0 {
		return text
	}
	if text == "" {
		return strings.Join(prefix, " ")
	}
	return strings.Join(prefix, " ") + "\n\n" + text
}
