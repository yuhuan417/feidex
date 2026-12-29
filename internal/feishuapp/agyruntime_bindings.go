package feishuapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	appapproval "feidex/internal/adapter/feishu/approval"
	"feidex/internal/adapter/feishu/claudesupport"
	appdebugviewcmd "feidex/internal/adapter/feishu/debugviewcmd"
	"feidex/internal/adapter/feishu/mcpbridge"
	apppendingforms "feidex/internal/adapter/feishu/pendingforms"
	"feidex/internal/adapter/feishu/turnitem"
	appturnstream "feidex/internal/adapter/feishu/turnstream"
	"feidex/internal/agyrpc"
	applicationbackendfailure "feidex/internal/application/backendfailure"
	applicationconversation "feidex/internal/application/conversation"
	applicationmodelconfig "feidex/internal/application/modelconfig"
	"feidex/internal/application/submission"
	applicationturn "feidex/internal/application/turn"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	domaininteraction "feidex/internal/domain/interaction"
	domainmodelconfig "feidex/internal/domain/modelconfig"
	domainsubmission "feidex/internal/domain/submission"
	domainturn "feidex/internal/domain/turn"
	"feidex/internal/feishu"
	apputil "feidex/internal/formatutil"
	agyruntime "feidex/internal/runtime/agy"
	"feidex/internal/state"
	"feidex/internal/textutil"
)

type AGYRuntimePortInputs struct {
	Runtime               BackendRuntimeDeps
	Config                config.AGYConfig
	Feishu                FeishuClient
	PendingCards          PendingCardDeliveryService
	PendingReplies        PendingReplyAdapter
	SubmissionLookup      submission.SubmissionLookupService
	ModelSnapshots        applicationmodelconfig.SnapshotService
	ModelAcknowledgements applicationmodelconfig.AcknowledgementService
	ItemContext           appapproval.ItemContext
	TurnPresentation      *appturnstream.Service
	Turns                 *applicationturn.Service
	BackendFailure        *applicationbackendfailure.BackendFailureService
	Usage                 appdebugviewcmd.UsageService
	ConversationQuery     applicationconversation.Query
	Conversations         *applicationconversation.Service
	MCP                   *feidexMCPService
	AsyncRunner           func(func())
	ClientFactory         func(context.Context, agyrpc.ClientOptions) (*agyrpc.Client, error)
}

type agyTurnStreamPort struct {
	itemContext      appapproval.ItemContext
	turnPresentation *appturnstream.Service
}

func (p agyTurnStreamPort) NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem) {
	p.itemContext.Start(threadID, turnID, item)
}

func (p agyTurnStreamPort) RecordTurnError(threadID, turnID, message string) {
	p.turnPresentation.RecordTurnError(threadID, turnID, message)
}

func (p agyTurnStreamPort) CompleteTurnItem(ctx context.Context, threadID, turnID string, item turnitem.ProtocolItem) {
	p.turnPresentation.CompleteTurnItem(ctx, threadID, turnID, item.ID, item)
}

func AGYRuntimePorts(inputs AGYRuntimePortInputs) agyruntime.Deps {
	runtimeDeps := inputs.Runtime
	runtimeOwner := runtimeDeps.runtime.owner
	stateStore := runtimeDeps.stateView
	sessionActors := runtimeDeps.sessionActors
	contextFn := runtimeOwner.Lifecycle.Context

	return agyruntime.Deps{
		Context:       contextFn,
		Cfg:           inputs.Config,
		ClientFactory: inputs.ClientFactory,
		AsyncRunner: func(fn func()) {
			if fn == nil {
				return
			}
			runtimeOwner.Lifecycle.Run(fn, inputs.AsyncRunner)
		},
		Lifecycle: agyruntime.LifecycleDeps{
			BindAGYSessionThread: func(sessionKey, turnID, threadID string) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					if inputs.Conversations != nil {
						if err := inputs.Conversations.BindBackendSessionThread(sessionKey, turnID, threadID, "AGY"); err != nil {
							slog.Error("AGY session thread binding failed", "session_key", sessionKey, "turn_id", turnID, "thread_id", threadID, "error", err)
						}
					}
				})
			},
			FinishTurn: func(threadID, turnID, status string) {
				sessionKey := inputs.ConversationQuery.SessionForBackendThread(threadID)
				runSessionOnActor(sessionActors, sessionKey, func() {
					finishTurn(inputs.Turns, threadID, turnID, status)
				})
			},
			FinishSteerSubmission: func(submissionID, status string) {
				sessionKey := ""
				if sub := stateStore.Submission(submissionID); sub != nil {
					sessionKey = sub.SessionKey
				}
				runSessionOnActor(sessionActors, sessionKey, func() {
					inputs.Turns.FinishSteerSubmission(submissionID, status)
				})
			},
			FailAGYSessionWork: func(sessionKey, threadID string, err error) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					if inputs.BackendFailure != nil {
						inputs.BackendFailure.FailAGYSessionActiveWork(sessionKey, threadID, err)
					}
				})
			},
		},
		TurnStream: agyTurnStreamPort{
			itemContext:      inputs.ItemContext,
			turnPresentation: inputs.TurnPresentation,
		},
		Usage: agyruntime.UsageDeps{
			RecordThreadUsage: func(threadID string, usage domainturn.ClaudeThreadUsage) {
				inputs.Usage.RecordClaudeThreadUsage(threadID, usage)
			},
		},
		Interactive: agyruntime.InteractiveDeps{
			DeliverApproval: func(ctx context.Context, sessionKey, threadID, turnID, requestID string, req agyrpc.PermissionRequestParams) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					deliverAGYApprovalCard(inputs, sessionKey, threadID, turnID, requestID, req)
				})
			},
			DeliverUserQuestion: func(ctx context.Context, sessionKey, threadID, turnID, requestID string, req agyrpc.AskQuestionInput) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					deliverAGYUserQuestionCard(inputs, sessionKey, threadID, turnID, requestID, req)
				})
			},
		},
		Session: agyruntime.SessionDeps{
			ResolveDesiredModel: func(sessionKey string) domainmodelconfig.Snapshot {
				view := runtimeDeps.currentBackend().view
				sess := stateStore.Session(view.normalizeSessionKey(sessionKey))
				return modelConfigSnapshot(inputs.ModelSnapshots, sess, domainbackend.BackendAGY)
			},
			ResolveDesiredPermission: func(sessionKey string) string {
				view := runtimeDeps.currentBackend().view
				sess := stateStore.Session(view.normalizeSessionKey(sessionKey))
				return effectiveAGYPermissionForSession(stateStore, runtimeDeps.cfg, sess)
			},
			AcknowledgeModelConfig: func(sessionKey string, snap domainmodelconfig.Snapshot, applyErr string) {
				if strings.TrimSpace(applyErr) != "" {
					if stateStore != nil {
						_, _ = stateStore.UpdateSession(sessionKey, func(sess *conversation.Session) {
							if sess != nil {
								sess.ModelConfigError = strings.TrimSpace(applyErr)
							}
						})
					}
					return
				}
				if err := inputs.ModelAcknowledgements.Applied(sessionKey, snap); err != nil {
					slog.Warn("record AGY model settings failed", "session_key", sessionKey, "error", err)
				}
			},
			LookupSubmission: func(submissionID string) *domainsubmission.Submission {
				return stateStore.Submission(submissionID)
			},
			PrepareMCPServers: func(sessionKey string) []any {
				return mcpbridge.PrepareAGYMCPServers(currentMCPPublicationFor(runtimeOwner, inputs.MCP), sessionKey)
			},
		},
	}
}

func effectiveAGYPermissionForSession(stateStore interface {
	AgentBinding(string) *state.AgentBinding
	BotProfile() *state.BotProfile
}, cfg *config.Config, sess *conversation.Session) string {
	if sess != nil {
		if mode := strings.TrimSpace(sess.ActiveClaudePermissionMode); mode != "" && mode != "inherit" {
			return mode
		}
		if stateStore != nil && strings.TrimSpace(sess.BindingID) != "" {
			if binding := stateStore.AgentBinding(sess.BindingID); binding != nil {
				if mode := strings.TrimSpace(binding.AGYPermissionMode); mode != "" && mode != "inherit" {
					return mode
				}
			}
		}
		if cfg != nil && strings.TrimSpace(sess.WorkspaceID) != "" {
			if ws := config.FindWorkspace(cfg, sess.WorkspaceID); ws != nil {
				if mode := strings.TrimSpace(ws.AGYPermissionMode); mode != "" && mode != "inherit" {
					return mode
				}
			}
		}
	}
	if stateStore != nil {
		if profile := stateStore.BotProfile(); profile != nil {
			if mode := strings.TrimSpace(profile.AGYPermissionMode); mode != "" && mode != "inherit" {
				return mode
			}
		}
	}
	if cfg != nil {
		if mode := strings.TrimSpace(cfg.AGY.PermissionMode); mode != "" && mode != "inherit" {
			return mode
		}
	}
	return ""
}

func deliverAGYApprovalCard(inputs AGYRuntimePortInputs, sessionKey, threadID, turnID, requestKey string, req agyrpc.PermissionRequestParams) {
	requestKey = strings.TrimSpace(requestKey)
	if requestKey == "" || inputs.Feishu == nil {
		return
	}
	stateStore := inputs.Runtime.stateView
	if stateStore != nil && stateStore.Pending(requestKey) != nil {
		return
	}

	toolName := textutil.FirstNonEmpty(strings.TrimSpace(req.ToolCall.Name), "tool")
	titleText := strings.TrimSpace(req.ToolCall.Title)
	isFile := strings.EqualFold(strings.TrimSpace(req.ToolCall.Kind), "edit") || strings.EqualFold(toolName, "edit_file") || strings.EqualFold(toolName, "write_file")
	kind := appapproval.KindCommand.String()
	if isFile {
		kind = appapproval.KindFile.String()
	}

	bodyLines := []string{"AGY 请求执行以下操作：", "", "工具: `" + toolName + "`"}
	if titleText != "" {
		bodyLines = append(bodyLines, "摘要: `"+textutil.Truncate(titleText, 300)+"`")
	}
	body := strings.Join(bodyLines, "\n")

	sessionActionLabel := ""
	for _, opt := range req.Options {
		if strings.EqualFold(opt.Kind, "allow_always") {
			sessionActionLabel = "本会话允许"
			break
		}
	}
	title, payload := claudesupport.BuildApprovalContent(kind, body, map[string]any{
		"toolName":   toolName,
		"toolCallId": req.ToolCall.ToolCallID,
		"title":      titleText,
		"kind":       req.ToolCall.Kind,
	}, sessionActionLabel)
	buttons := claudesupport.ClaudeApprovalButtons(kind, requestKey, sessionActionLabel)
	_, sub := inputs.SubmissionLookup.FindSubmissionByTurn(threadID, turnID)
	if sub != nil {
		card := renderApprovalCard(stateStore, inputs.Feishu, sub, title, "orange", body, buttons)
		if err := inputs.PendingCards.Deliver(anchorForSubmission(sub), card, pendingCardDelivery{
			requestKey:      requestKey,
			requestIDStored: claudesupport.ClaudeRequestIDStored(requestKey),
			backend:         domainbackend.BackendAGY,
			kind:            kind,
			sessionKey:      sessionKey,
			threadID:        threadID,
			turnID:          turnID,
			itemID:          requestKey,
			ownerUserID:     strings.TrimSpace(sub.UserID),
			payloadJSON:     payload.MarshalJSONText(),
			waitingStatus:   domainsubmission.SubmissionStatusWaitingApproval.String(),
			linkKind:        "approval_card",
		}); err != nil {
			slog.Warn("deliver AGY approval card failed", "request_id", requestKey, "error", err)
		}
		return
	}

	sess := stateStore.Session(sessionKey)
	if sess == nil || strings.TrimSpace(sess.ChatID) == "" {
		return
	}
	cardTitle := contentCardTitleForSession(stateStore, inputs.Runtime.cfg != nil, sessionKey, sess.WorkspaceID, title)
	card := inputs.Feishu.SimpleStatusCard(cardTitle, "orange", apputil.PrependAttentionMentionMarkdown(body, sess.OwnerUserID), buttons)
	if err := inputs.PendingCards.Deliver(pendingCardAnchor{
		sessionKey:  sessionKey,
		chatID:      sess.ChatID,
		threadID:    threadID,
		turnID:      turnID,
		ownerUserID: strings.TrimSpace(sess.OwnerUserID),
	}, card, pendingCardDelivery{
		requestKey:      requestKey,
		requestIDStored: claudesupport.ClaudeRequestIDStored(requestKey),
		backend:         domainbackend.BackendAGY,
		kind:            kind,
		sessionKey:      sessionKey,
		threadID:        threadID,
		turnID:          turnID,
		itemID:          requestKey,
		ownerUserID:     strings.TrimSpace(sess.OwnerUserID),
		payloadJSON:     payload.MarshalJSONText(),
		linkKind:        "approval_card",
		nonBlocking:     true,
	}); err != nil {
		slog.Warn("deliver detached AGY approval card failed", "request_id", requestKey, "error", err)
	}
}

func deliverAGYUserQuestionCard(inputs AGYRuntimePortInputs, sessionKey, threadID, turnID, requestKey string, req agyrpc.AskQuestionInput) {
	requestKey = strings.TrimSpace(requestKey)
	if requestKey == "" || inputs.Feishu == nil || len(req.Questions) == 0 {
		return
	}
	stateStore := inputs.Runtime.stateView
	if stateStore != nil && stateStore.Pending(requestKey) != nil {
		return
	}

	payload := buildAGYUserInputPayload(req)
	if len(payload.Questions) == 0 {
		return
	}
	payloadBytes, _ := json.Marshal(payload)

	_, sub := inputs.SubmissionLookup.FindSubmissionByTurn(threadID, turnID)
	ownerUserID := ""
	var anchor pendingCardAnchor
	nonBlocking := false
	waitingStatus := ""
	if sub != nil {
		ownerUserID = strings.TrimSpace(sub.UserID)
		anchor = anchorForSubmission(sub)
		waitingStatus = domainsubmission.SubmissionStatusWaitingUserInput.String()
	} else {
		sess := stateStore.Session(sessionKey)
		if sess == nil || strings.TrimSpace(sess.ChatID) == "" {
			return
		}
		ownerUserID = strings.TrimSpace(sess.OwnerUserID)
		anchor = pendingCardAnchor{
			sessionKey:  sessionKey,
			chatID:      sess.ChatID,
			threadID:    threadID,
			turnID:      turnID,
			ownerUserID: ownerUserID,
		}
		nonBlocking = true
	}

	useQuickCard := len(payload.Questions) == 1 && !payload.Questions[0].MultiSelect && len(payload.Questions[0].Options) > 0 && len(payload.Questions[0].Options) <= 4
	var card map[string]any
	kind := "tool_request_user_input_form"
	if useQuickCard {
		kind = "tool_request_user_input"
		q := payload.Questions[0]
		buttons := make([]feishu.Button, 0, len(q.Options))
		for _, opt := range q.Options {
			buttons = append(buttons, feishu.Button{
				Text: opt.Label,
				Type: "default",
				Value: map[string]any{
					"action":      "user_input.answer",
					"request_id":  requestKey,
					"question_id": q.ID,
					"answer":      opt.Label,
				},
			})
		}
		cardTitle := "AGY 需要补充输入"
		if sub != nil {
			card = renderApprovalCard(stateStore, inputs.Feishu, sub, cardTitle, "orange", apppendingforms.RenderToolUserInputQuickBody(q), buttons)
		} else {
			card = inputs.Feishu.SimpleStatusCard(cardTitle, "orange", apputil.PrependAttentionMentionMarkdown(apppendingforms.RenderToolUserInputQuickBody(q), ownerUserID), buttons)
		}
	} else {
		card = apppendingforms.RenderToolUserInputFormCard(requestKey, payload, apppendingforms.FormDrafts{}, ownerUserID)
	}

	if err := inputs.PendingCards.Deliver(anchor, card, pendingCardDelivery{
		requestKey:      requestKey,
		requestIDStored: claudesupport.ClaudeRequestIDStored(requestKey),
		backend:         domainbackend.BackendAGY,
		kind:            kind,
		sessionKey:      sessionKey,
		threadID:        threadID,
		turnID:          turnID,
		itemID:          requestKey,
		ownerUserID:     ownerUserID,
		payloadJSON:     string(payloadBytes),
		waitingStatus:   waitingStatus,
		linkKind:        "user_input_card",
		nonBlocking:     nonBlocking,
	}); err != nil {
		slog.Warn("deliver AGY user question card failed", "request_id", requestKey, "error", err)
	}
}

func buildAGYUserInputPayload(req agyrpc.AskQuestionInput) domaininteraction.ToolUserInputPayload {
	questions := make([]domaininteraction.ToolUserInputQuestion, 0, len(req.Questions))
	for i, q := range req.Questions {
		qText := strings.TrimSpace(q.Question)
		if qText == "" {
			continue
		}
		opts := make([]domaininteraction.ToolUserInputOption, 0, len(q.Options))
		for _, label := range q.Options {
			label = strings.TrimSpace(label)
			if label == "" {
				continue
			}
			opts = append(opts, domaininteraction.ToolUserInputOption{Label: label})
		}
		questions = append(questions, domaininteraction.ToolUserInputQuestion{
			ID:          fmt.Sprintf("q%d", i),
			Header:      qText,
			Question:    qText,
			Options:     opts,
			MultiSelect: q.IsMultiSelect,
			IsOther:     len(opts) == 0,
		})
	}
	return domaininteraction.ToolUserInputPayload{Questions: questions}
}
