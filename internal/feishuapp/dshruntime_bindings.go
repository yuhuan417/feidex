package feishuapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	appapproval "feidex/internal/adapter/feishu/approval"
	"feidex/internal/adapter/feishu/claudesupport"
	appdebugviewcmd "feidex/internal/adapter/feishu/debugviewcmd"
	apppendingforms "feidex/internal/adapter/feishu/pendingforms"
	"feidex/internal/adapter/feishu/turnitem"
	appturnstream "feidex/internal/adapter/feishu/turnstream"
	applicationbackendfailure "feidex/internal/application/backendfailure"
	applicationconversation "feidex/internal/application/conversation"
	applicationmodelconfig "feidex/internal/application/modelconfig"
	"feidex/internal/application/submission"
	applicationturn "feidex/internal/application/turn"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	domainmodelconfig "feidex/internal/domain/modelconfig"
	domainsubmission "feidex/internal/domain/submission"
	domainturn "feidex/internal/domain/turn"
	"feidex/internal/dshrpc"
	"feidex/internal/feishu"
	apputil "feidex/internal/formatutil"
	frontendruntime "feidex/internal/runtime"
	dshruntime "feidex/internal/runtime/dsh"
	"feidex/internal/state"
	"feidex/internal/textutil"
)

// DSHRuntimePortInputs aggregates the frontend dependencies required by the DSH runtime service.
type DSHRuntimePortInputs struct {
	Runtime               BackendRuntimeDeps
	Config                config.DSHConfig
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
	AsyncRunner           func(func())
}

type dshTurnStreamPort struct {
	itemContext       appapproval.ItemContext
	turnPresentation  *appturnstream.Service
	sessionActors     *frontendruntime.SessionActors
	conversationQuery applicationconversation.Query
}

func (p dshTurnStreamPort) NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem) {
	p.itemContext.Start(threadID, turnID, item)
}

func (p dshTurnStreamPort) RecordTurnError(threadID, turnID, message string) {
	sessionKey := p.conversationQuery.SessionForBackendThread(threadID)
	runSessionOnActor(p.sessionActors, sessionKey, func() {
		p.turnPresentation.RecordTurnError(threadID, turnID, message)
	})
}

func (p dshTurnStreamPort) CompleteTurnItem(ctx context.Context, threadID, turnID string, item turnitem.ProtocolItem) {
	p.turnPresentation.CompleteTurnItem(ctx, threadID, turnID, item.ID, item)
}

// DSHRuntimePorts adapts frontend services into dshruntime.Deps.
func DSHRuntimePorts(inputs DSHRuntimePortInputs) dshruntime.Deps {
	runtimeDeps := inputs.Runtime
	runtimeOwner := runtimeDeps.runtime.owner
	stateStore := runtimeDeps.stateView
	sessionActors := runtimeDeps.sessionActors
	contextFn := runtimeOwner.Lifecycle.Context
	effectRunner := newEffectRunner(runtimeOwner)
	frontendID := runtimeDeps.frontendID

	return dshruntime.Deps{
		Context: contextFn,
		Cfg:     inputs.Config,
		AsyncRunner: func(fn func()) {
			if fn == nil {
				return
			}
			runtimeOwner.Lifecycle.Run(fn, inputs.AsyncRunner)
		},
		Lifecycle: dshruntime.LifecycleDeps{
			BindDSHSessionThread: func(sessionKey, turnID, threadID string) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					if inputs.Turns != nil && strings.TrimSpace(turnID) != "" {
						inputs.Turns.OnTurnStartedNotification(threadID, turnID)
					}
					if inputs.Conversations != nil {
						if err := inputs.Conversations.BindBackendSessionThread(sessionKey, turnID, threadID, "DSH"); err != nil {
							slog.Error("DSH session thread binding failed", "session_key", sessionKey, "turn_id", turnID, "thread_id", threadID, "error", err)
						}
					}
				})
			},
			AdoptExternalTurn: func(sessionKey, threadID, turnID, sourceKind, promptPreview string) *domainsubmission.Submission {
				var adopted *domainsubmission.Submission
				runSessionOnActor(sessionActors, sessionKey, func() {
					adopted = adoptDSHExternalTurn(inputs, sessionKey, threadID, turnID, sourceKind, promptPreview)
				})
				return adopted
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
			FailDSHSessionWork: func(sessionKey, threadID string, err error) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					if inputs.BackendFailure != nil {
						inputs.BackendFailure.FailDSHSessionActiveWork(sessionKey, threadID, err)
					}
				})
			},
		},
		TurnStream: dshTurnStreamPort{
			itemContext:       inputs.ItemContext,
			turnPresentation:  inputs.TurnPresentation,
			sessionActors:     sessionActors,
			conversationQuery: inputs.ConversationQuery,
		},
		Usage: dshruntime.UsageDeps{
			RecordThreadUsage: func(threadID string, usage domainturn.ClaudeThreadUsage) {
				inputs.Usage.RecordClaudeThreadUsage(threadID, usage)
			},
		},
		Interactive: dshruntime.InteractiveDeps{
			DeliverApproval: func(ctx context.Context, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					deliverDSHApprovalCard(inputs, sessionKey, threadID, turnID, req)
				})
			},
			DeliverUserQuestion: func(ctx context.Context, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					deliverDSHUserQuestionCard(inputs, sessionKey, threadID, turnID, req)
				})
			},
			ResolveInteraction: func(requestID, sessionKey, threadID, source, outcome string) {
				runSessionOnActor(sessionActors, sessionKey, func() {
					resolveDSHExternalInteraction(inputs, effectRunner, frontendID, requestID, source, outcome)
				})
			},
		},
		Session: dshruntime.SessionDeps{
			ResolveDesiredModel: func(sessionKey string) domainmodelconfig.Snapshot {
				view := runtimeDeps.currentBackend().view
				sess := stateStore.Session(view.normalizeSessionKey(sessionKey))
				return modelConfigSnapshot(inputs.ModelSnapshots, sess, domainbackend.BackendDSH)
			},
			ResolveDesiredPermission: func(sessionKey string) string {
				view := runtimeDeps.currentBackend().view
				sess := stateStore.Session(view.normalizeSessionKey(sessionKey))
				return effectiveDSHPermissionForSession(stateStore, runtimeDeps.cfg, sess)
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
					slog.Warn("record DSH model settings failed", "session_key", sessionKey, "error", err)
				}
			},
			LookupSubmission: func(submissionID string) *domainsubmission.Submission {
				return stateStore.Submission(submissionID)
			},
		},
	}
}

func effectiveDSHPermissionForSession(stateStore interface {
	AgentBinding(string) *state.AgentBinding
	BotProfile() *state.BotProfile
}, cfg *config.Config, sess *conversation.Session) string {
	if sess != nil {
		if mode := strings.TrimSpace(sess.ActiveClaudePermissionMode); mode != "" && mode != "default" {
			return mode
		}
		if stateStore != nil && strings.TrimSpace(sess.BindingID) != "" {
			if binding := stateStore.AgentBinding(sess.BindingID); binding != nil {
				if mode := strings.TrimSpace(binding.DSHPermissionMode); mode != "" && mode != "default" {
					return mode
				}
			}
		}
		if cfg != nil && strings.TrimSpace(sess.WorkspaceID) != "" {
			if ws := config.FindWorkspace(cfg, sess.WorkspaceID); ws != nil {
				if mode := strings.TrimSpace(ws.DSHPermissionMode); mode != "" && mode != "default" {
					return mode
				}
			}
		}
	}
	if stateStore != nil {
		if profile := stateStore.BotProfile(); profile != nil {
			if mode := strings.TrimSpace(profile.DSHPermissionMode); mode != "" && mode != "default" {
				return mode
			}
		}
	}
	if cfg != nil {
		if mode := strings.TrimSpace(cfg.DSH.PermissionMode); mode != "" && mode != "default" {
			return mode
		}
	}
	return ""
}

func adoptDSHExternalTurn(inputs DSHRuntimePortInputs, sessionKey, threadID, turnID, sourceKind, promptPreview string) *domainsubmission.Submission {
	stateStore := inputs.Runtime.stateView
	owner := inputs.Runtime.runtime.owner
	if stateStore == nil || owner == nil {
		return nil
	}
	sess := stateStore.Session(sessionKey)
	if sess == nil || strings.TrimSpace(sess.ChatID) == "" {
		return nil
	}
	// If this turn already has a submission, reuse it.
	if _, existing := inputs.SubmissionLookup.FindSubmissionByTurn(threadID, turnID); existing != nil {
		return existing
	}

	title := "DSH Web 对话同步"
	headerLine := "检测到在 DSH Web 端发起的新一轮对话，以下内容实时同步。"
	switch sourceKind {
	case "goal":
		title = "DSH Goal 自动续跑"
		headerLine = "DSH Goal 正在自动续跑新一轮任务。"
	case "agent-message":
		title = "DSH 后台子任务消息"
		headerLine = "DSH 后台子任务发来消息并触发了新一轮回复，以下内容实时同步。"
	case "subagent-settled":
		title = "DSH 后台子任务完成"
		headerLine = "DSH 后台子任务已结束并触发了新一轮回复，以下内容实时同步。"
	case "team-message":
		title = "DSH 团队消息"
		headerLine = "DSH Agent Team 发来消息并触发了新一轮回复，以下内容实时同步。"
	case "tool-jobs":
		title = "DSH 后台任务通知"
		headerLine = "DSH 后台任务状态更新并触发了新一轮回复，以下内容实时同步。"
	case "webhook":
		title = "DSH 外部事件通知"
		headerLine = "DSH 收到外部事件并触发了新一轮回复，以下内容实时同步。"
	case "schedule":
		title = "DSH 定时任务通知"
		headerLine = "DSH 定时任务触发了新一轮回复，以下内容实时同步。"
	case "cordis-host-runner":
		title = "DSH 插件通知"
		headerLine = "DSH 插件状态更新并触发了新一轮回复，以下内容实时同步。"
	case "retry":
		title = "DSH 续跑"
		headerLine = "DSH 正在续跑上一轮回复，以下内容实时同步。"
	}
	bodyLines := []string{headerLine}
	if preview := strings.TrimSpace(promptPreview); preview != "" {
		bodyLines = append(bodyLines, "", "输入：", textutil.Truncate(preview, 400))
	}
	bodyLines = append(bodyLines, "", "直接回复此卡片可向本轮追加引导（steer）。")

	var rootCardMsgID string
	if inputs.Feishu != nil {
		cardTitle := contentCardTitleForSession(stateStore, inputs.Runtime.cfg != nil, sessionKey, sess.WorkspaceID, title)
		card := inputs.Feishu.SimpleStatusCard(cardTitle, "blue", strings.Join(bodyLines, "\n"), nil)
		msgID, err := sendCardWithIDEffect(owner.Lifecycle.Context(), newEffectRunner(owner), inputs.Runtime.frontendID, sess.ChatID, card)
		if err != nil {
			slog.Warn("send DSH external turn anchor card failed", "session_key", sessionKey, "thread_id", threadID, "turn_id", turnID, "error", err)
		} else {
			rootCardMsgID = strings.TrimSpace(msgID)
		}
	}

	subID, err := stateStore.NextLocalID("dsh-ext")
	if err != nil {
		subID = fmt.Sprintf("dsh-ext-%d", time.Now().UnixNano())
	}
	nowUnix := time.Now().Unix()
	sub := &domainsubmission.Submission{
		ID:               subID,
		SessionKey:       sessionKey,
		WorkspaceID:      strings.TrimSpace(sess.WorkspaceID),
		ChatID:           strings.TrimSpace(sess.ChatID),
		UserID:           strings.TrimSpace(sess.OwnerUserID),
		TriggerMessageID: rootCardMsgID,
		InputText:        strings.TrimSpace(promptPreview),
		Status:           domainsubmission.SubmissionStatusRunning.String(),
		ThreadID:         strings.TrimSpace(threadID),
		TurnID:           strings.TrimSpace(turnID),
		CreatedAt:        nowUnix,
		UpdatedAt:        nowUnix,
	}
	if _, err := stateStore.CreateSubmission(sub); err != nil {
		slog.Warn("create DSH external submission failed", "session_key", sessionKey, "turn_id", turnID, "error", err)
		return nil
	}
	sess.ActiveThreadID = strings.TrimSpace(threadID)
	sess.ActiveTurnID = strings.TrimSpace(turnID)
	sess.Status = "running"
	sess.ActiveOperations = append(sess.ActiveOperations, conversation.SessionActiveOperation{
		Kind:         conversation.OpKindTurn,
		ThreadID:     strings.TrimSpace(threadID),
		TurnID:       strings.TrimSpace(turnID),
		SubmissionID: sub.ID,
		StartedAt:    nowUnix,
	})
	_ = stateStore.SaveSession(sess)

	owner.TurnBindings.BindTurnSubmission(threadID, turnID, sessionKey, sub.ID)
	if rootCardMsgID != "" {
		_ = stateStore.SaveMessageLink(&state.MessageLink{
			FrontendID:   inputs.Runtime.frontendID,
			Backend:      domainbackend.BackendDSH,
			MessageID:    rootCardMsgID,
			SessionKey:   sessionKey,
			ThreadID:     strings.TrimSpace(threadID),
			TurnID:       strings.TrimSpace(turnID),
			SubmissionID: sub.ID,
		})
	}
	return sub
}

func deliverDSHApprovalCard(inputs DSHRuntimePortInputs, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification) {
	requestKey := strings.TrimSpace(req.RequestID)
	if requestKey == "" || inputs.Feishu == nil {
		return
	}
	stateStore := inputs.Runtime.stateView
	if stateStore != nil && stateStore.Pending(requestKey) != nil {
		return
	}
	_, sub := inputs.SubmissionLookup.FindSubmissionByTurn(threadID, turnID)
	kind := classifyDSHApprovalKind(req)
	body := formatDSHApprovalBody(req)
	// DSH only supports allowed-once / rejected / cancelled (no session-level allow),
	// so pass empty sessionActionLabel to omit the accept_session button.
	title, payload := claudesupport.BuildApprovalContent(kind, body, map[string]any{
		"toolName":      req.ToolName,
		"callId":        req.CallID,
		"reason":        req.Reason,
		"toolArguments": req.ToolArguments,
	}, "")
	buttons := claudesupport.ClaudeApprovalButtons(kind, requestKey, "")

	if sub != nil {
		card := renderApprovalCard(stateStore, inputs.Feishu, sub, title, "orange", body, buttons)
		if err := inputs.PendingCards.Deliver(anchorForSubmission(sub), card, pendingCardDelivery{
			requestKey:      requestKey,
			requestIDStored: claudesupport.ClaudeRequestIDStored(requestKey),
			backend:         domainbackend.BackendDSH,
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
			slog.Warn("deliver DSH approval card failed", "request_id", requestKey, "error", err)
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
		backend:         domainbackend.BackendDSH,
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
		slog.Warn("deliver detached DSH approval card failed", "request_id", requestKey, "error", err)
	}
}

func deliverDSHUserQuestionCard(inputs DSHRuntimePortInputs, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification) {
	requestKey := strings.TrimSpace(req.RequestID)
	if requestKey == "" || inputs.Feishu == nil || len(req.Questions) == 0 {
		return
	}
	stateStore := inputs.Runtime.stateView
	if stateStore != nil && stateStore.Pending(requestKey) != nil {
		return
	}
	payload := buildDSHUserInputPayload(req)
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

	useQuickCard := len(payload.Questions) == 1 && !payload.Questions[0].MultiSelect && !payload.Questions[0].IsOther && len(payload.Questions[0].Options) > 0 && len(payload.Questions[0].Options) <= 4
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
		cardTitle := "需要补充输入"
		if len(req.Questions) > 0 && req.Questions[0].Intent != nil && strings.EqualFold(strings.TrimSpace(req.Questions[0].Intent.Kind), "plan-review") {
			cardTitle = "Plan 审查确认"
		}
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
		backend:         domainbackend.BackendDSH,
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
		slog.Warn("deliver DSH user question card failed", "request_id", requestKey, "error", err)
	}
}

func resolveDSHExternalInteraction(inputs DSHRuntimePortInputs, runner frontendruntime.EffectRunner, frontendID, requestID, source, outcome string) {
	stateStore := inputs.Runtime.stateView
	if stateStore == nil || strings.TrimSpace(requestID) == "" {
		return
	}
	pending := stateStore.Pending(strings.TrimSpace(requestID))
	if pending == nil {
		return
	}
	resolved := inputs.PendingReplies.Resolve(pending.ID)
	if resolved != nil {
		inputs.PendingReplies.Resume(resolved)
	}
	messageID := strings.TrimSpace(pending.FeishuMsgID)
	if messageID == "" || inputs.Feishu == nil {
		return
	}
	label := "已在外部处理"
	color := "grey"
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "web":
		label = "已在 DSH Web 端处理"
		color = "green"
	case "cancel", "cancelled":
		label = "请求已取消"
	case "timeout", "timed-out":
		label = "请求已超时"
	case "feidex":
		// Already patched synchronously by Feishu card callback.
		return
	}
	body := label
	if trimmed := strings.TrimSpace(outcome); trimmed != "" {
		body += "\n结果: `" + trimmed + "`"
	}
	card := inputs.Feishu.SimpleStatusCard("交互已结束", color, body, nil)
	if err := patchCardEffect(context.Background(), runner, frontendID, messageID, card); err != nil {
		slog.Warn("patch externally resolved DSH interaction card failed", "request_id", requestID, "message_id", messageID, "error", err)
	}
}

func classifyDSHApprovalKind(req dshrpc.InteractionRequestNotification) string {
	tool := strings.ToLower(strings.TrimSpace(req.ToolName))
	switch {
	case strings.Contains(tool, "write") || strings.Contains(tool, "edit") || strings.Contains(tool, "patch") || strings.Contains(tool, "file"):
		return appapproval.KindFile.String()
	default:
		return appapproval.KindCommand.String()
	}
}

func formatDSHApprovalBody(req dshrpc.InteractionRequestNotification) string {
	lines := []string{}
	if tool := strings.TrimSpace(req.ToolName); tool != "" {
		lines = append(lines, "工具: `"+tool+"`")
	}
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		lines = append(lines, "原因: "+reason)
	}
	if rawArgs := strings.TrimSpace(req.ToolArguments); rawArgs != "" {
		lines = append(lines, "参数:\n```json\n"+textutil.Truncate(rawArgs, 600)+"\n```")
	}
	if len(lines) == 0 {
		lines = append(lines, "DSH 请求执行敏感操作，请确认是否允许本次执行。")
	}
	lines = append(lines, "", "_DSH 仅支持「允许一次」或「拒绝」；也可在 DSH Web 端同步处理。_")
	return strings.Join(lines, "\n")
}

func buildDSHUserInputPayload(req dshrpc.InteractionRequestNotification) apppendingforms.ToolUserInputPayload {
	questions := make([]apppendingforms.ToolUserInputQuestion, 0, len(req.Questions))
	for i, q := range req.Questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			id = fmt.Sprintf("q%d", i+1)
		}
		header := strings.TrimSpace(q.Header)
		if header == "" {
			if q.Intent != nil && strings.EqualFold(strings.TrimSpace(q.Intent.Kind), "plan-review") {
				header = "Plan 审查"
			} else {
				header = id
			}
		}
		questionText := strings.TrimSpace(q.Question)
		if detail := strings.TrimSpace(q.Detail); detail != "" {
			if questionText != "" {
				questionText += "\n" + detail
			} else {
				questionText = detail
			}
		}
		if questionText == "" {
			questionText = header
		}
		opts := make([]apppendingforms.ToolUserInputOption, 0, len(q.Options))
		for _, o := range q.Options {
			label := strings.TrimSpace(o.Label)
			if label == "" {
				continue
			}
			opts = append(opts, apppendingforms.ToolUserInputOption{
				Label:       label,
				Description: strings.TrimSpace(o.Description),
			})
		}
		questions = append(questions, apppendingforms.ToolUserInputQuestion{
			ID:          id,
			Header:      header,
			Question:    questionText,
			IsOther:     true,
			MultiSelect: q.MultiSelect,
			Options:     opts,
		})
	}
	return apppendingforms.ToolUserInputPayload{Questions: questions}
}
