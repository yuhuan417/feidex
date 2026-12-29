package feishuapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	appapproval "feidex/internal/adapter/feishu/approval"
	teamapp "feidex/internal/application/team"
	"feidex/internal/domain/identity"
	domaininteraction "feidex/internal/domain/interaction"
	domainsubmission "feidex/internal/domain/submission"
	domainteam "feidex/internal/domain/team"
)

func (s *TeamService) ShouldMediatePendingInteraction(anchor pendingCardAnchor, delivery pendingCardDelivery) bool {
	if s == nil || s.hub == nil || s.state == nil || s.state.Submission == nil {
		return false
	}
	subID := strings.TrimSpace(anchor.submissionID)
	if subID == "" {
		return false
	}
	sub := s.state.Submission(subID)
	if sub == nil || strings.TrimSpace(sub.Kind) != "team_task" || strings.TrimSpace(sub.TeamTaskID) == "" {
		return false
	}
	chatID := strings.TrimSpace(sub.TeamChatID)
	if chatID == "" {
		chatID = strings.TrimSpace(anchor.chatID)
	}
	if chatID == "" {
		return false
	}
	snap, err := s.hub.Service.GetSnapshot(chatID)
	if err != nil || snap == nil || snap.Team == nil {
		return false
	}
	return snap.Team.State == domainteam.TeamStateActive && snap.Team.ApprovalPolicy == domainteam.ApprovalPolicyLead
}

func (s *TeamService) MediatePendingInteraction(ctx context.Context, anchor pendingCardAnchor, delivery pendingCardDelivery, escalate func(ctx context.Context, note string) error) error {
	if s == nil || s.hub == nil {
		return escalate(ctx, "")
	}
	sub := s.state.Submission(strings.TrimSpace(anchor.submissionID))
	if sub == nil || strings.TrimSpace(sub.TeamTaskID) == "" {
		return escalate(ctx, "")
	}
	chatID := strings.TrimSpace(sub.TeamChatID)
	if chatID == "" {
		chatID = strings.TrimSpace(anchor.chatID)
	}
	_, wsCwd := s.activeWorkspaceForChat(chatID)
	info := extractTeamApprovalRequestInfo(chatID, sub.TeamTaskID, s.frontendID, wsCwd, delivery)

	reqKey := strings.TrimSpace(delivery.requestKey)
	// Register escalator BEFORE calling HandleWorkerApproval so a fast Lead
	// escalate or instant timeout cannot race with storing the callback.
	s.mu.Lock()
	if s.escalators == nil {
		s.escalators = make(map[string]func(context.Context, string) error)
	}
	s.escalators[reqKey] = escalate
	s.mu.Unlock()
	removeEscalator := func() {
		s.mu.Lock()
		delete(s.escalators, reqKey)
		s.mu.Unlock()
	}

	res, err := s.hub.Service.HandleWorkerApproval(ctx, info)
	if err != nil {
		removeEscalator()
		slog.Warn("team approval mediation failed; escalating to human card", "request_id", delivery.requestKey, "error", err)
		return escalate(ctx, "团队审批路由异常，已转交人类审批")
	}

	switch res.Route {
	case teamapp.RouteHumanCard:
		removeEscalator()
		note := "需要人类审批"
		if strings.TrimSpace(res.Reason) != "" {
			note = "红线/策略转人工：" + strings.TrimSpace(res.Reason)
		}
		return escalate(ctx, note)
	case teamapp.RouteAutoAllow:
		removeEscalator()
		applyRes, applyErr := s.applyWorkerApprovalDecision(ctx, teamapp.WorkerApprovalDecisionRequest{
			WorkerFrontendID: s.frontendID,
			ChatID:           chatID,
			TaskID:           sub.TeamTaskID,
			RequestID:        delivery.requestKey,
			LeadHandle:       res.LeadHandle,
			Decision:         domainteam.DecisionAllowOnce,
			Reason:           res.MatchedRule,
		})
		if applyErr != nil || !applyRes.Applied {
			slog.Warn("level0 auto-allow reply failed; escalating to human card", "request_id", delivery.requestKey, "error", applyErr, "reason", applyRes.Reason)
			return escalate(ctx, "自动放行写回失败，已转交人类审批")
		}
		s.updateWorkerApprovalProgress(ctx, delivery.threadID, delivery.turnID, delivery.requestKey,
			fmt.Sprintf("⚡ 自动放行（%s）：%s", res.MatchedRule, shortTeamApprovalLabel(info)))
		return nil
	case teamapp.RouteLeadWaiting:
		return nil
	default:
		removeEscalator()
		return escalate(ctx, "")
	}
}

func (s *TeamService) NotifyApprovalClosed(requestID, reason string) {
	if s == nil || s.hub == nil {
		return
	}
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return
	}
	s.mu.Lock()
	delete(s.escalators, reqID)
	s.mu.Unlock()
	s.hub.Service.NotifyApprovalClosed(reqID, reason)
}

func (s *TeamService) getRegInputs() TeamRegisterInputs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.regInputs
}

func (s *TeamService) enqueueLeadApproval(_ context.Context, inputs TeamRegisterInputs, req teamapp.LeadApprovalRequest) error {
	if inputs.Submissions == nil {
		return fmt.Errorf("lead submission queue unavailable")
	}
	chatID := strings.TrimSpace(req.ChatID)
	sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+chatID)
	if inputs.SessionKey != nil {
		sessionKey = inputs.SessionKey(chatID)
	}
	wsID, _ := s.activeWorkspaceForChat(chatID)
	if wsID == "" {
		return fmt.Errorf("%w: %s", domainteam.ErrWorkspaceRequired, s.frontendID)
	}
	bindingID := ""
	if s.state != nil && s.state.BindingsForChat != nil {
		for _, b := range s.state.BindingsForChat("group", chatID) {
			if b != nil {
				bindingID = strings.TrimSpace(b.ID)
				break
			}
		}
	}
	trigger := s.resolveLeadTriggerMessageID(sessionKey, req.SourceTriggerMessageID, req.FallbackTriggerMessageID)
	sub := &domainsubmission.Submission{
		SessionKey:           sessionKey,
		BindingID:            bindingID,
		WorkspaceID:          wsID,
		ChatID:               chatID,
		TriggerMessageID:     trigger,
		SourceMessageIDs:     nonEmptySlice(trigger),
		SourceRootMessageIDs: nonEmptySlice(trigger),
		InputText:            req.PacketText,
		Kind:                 "team_approval",
		TeamTaskID:           req.TaskID,
		TeamChatID:           chatID,
		TeamSenderFrontendID: req.WorkerHandle,
		Status:               domainsubmission.SubmissionStatusQueued.String(),
	}
	var enErr error
	run := func() {
		_, enErr = inputs.Submissions.EnqueueTeamSubmission(sub)
	}
	if inputs.SessionActors != nil {
		runSessionOnActor(inputs.SessionActors, sessionKey, run)
	} else {
		run()
	}
	return enErr
}

func (s *TeamService) applyWorkerApprovalDecision(ctx context.Context, req teamapp.WorkerApprovalDecisionRequest) (teamapp.WorkerApprovalDecisionResult, error) {
	if s == nil || s.state == nil || s.state.Pending == nil {
		return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("worker pending store unavailable")
	}
	reqID := strings.TrimSpace(req.RequestID)
	pending := s.state.Pending(reqID)
	if pending == nil {
		return teamapp.WorkerApprovalDecisionResult{Applied: false, Reason: "pending request not found"}, nil
	}
	if strings.TrimSpace(pending.Status) != "pending" {
		return teamapp.WorkerApprovalDecisionResult{Applied: false, Reason: "request status is " + pending.Status}, nil
	}

	inputs := s.getRegInputs()
	if !inputs.PendingReplies.Claim(reqID) {
		return teamapp.WorkerApprovalDecisionResult{Applied: false, Reason: "request already claimed or resolved"}, nil
	}

	var replyErr error
	kind := appapproval.NormalizeKind(pending.Kind)
	switch kind {
	case appapproval.KindCommand, appapproval.KindFile:
		if inputs.ServerRequests == nil {
			inputs.PendingReplies.ReleaseClaim(reqID)
			return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("server request service unavailable")
		}
		// Both allow_once and allow_for_task send single-execution allow to the backend;
		// Feidex owns task-scoped allowlists so permissions never leak across tasks.
		decision := "decline"
		actionName := "approval." + kind.String() + ".decline"
		if req.Decision == domainteam.DecisionAllowOnce || req.Decision == domainteam.DecisionAllowForTask {
			decision = "accept"
			actionName = "approval." + kind.String() + ".accept"
		}
		payload, _ := json.Marshal(map[string]any{"decision": decision})
		adapter := inputs.ServerRequests.AdapterForPending(pending)
		replyErr = adapter.ReplyApproval(pending, actionName, payload)
	case "tool_request_user_input", "tool_request_user_input_form":
		if inputs.ServerRequests == nil {
			inputs.PendingReplies.ReleaseClaim(reqID)
			return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("server request service unavailable")
		}
		adapter := inputs.ServerRequests.AdapterForPending(pending)
		if req.Decision == domainteam.DecisionDeny {
			replyErr = adapter.CancelPending(pending)
		} else {
			var payload domaininteraction.ToolUserInputPayload
			if err := json.Unmarshal([]byte(pending.PayloadJSON), &payload); err != nil {
				inputs.PendingReplies.ReleaseClaim(reqID)
				return teamapp.WorkerApprovalDecisionResult{}, err
			}
			selections := make(map[string]string, len(req.Answers))
			for qID, vals := range req.Answers {
				selections[strings.TrimSpace(qID)] = strings.Join(vals, ", ")
			}
			_, replyErr = adapter.ReplyFormUserInput(pending, payload, selections)
		}
	case "claude_exit_plan_mode":
		if req.Decision == domainteam.DecisionDeny {
			if inputs.ServerRequests == nil {
				inputs.PendingReplies.ReleaseClaim(reqID)
				return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("server request service unavailable")
			}
			replyErr = inputs.ServerRequests.AdapterForPending(pending).CancelPending(pending)
		} else {
			if inputs.ClaudeCore == nil || inputs.ClaudeCore() == nil {
				inputs.PendingReplies.ReleaseClaim(reqID)
				return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("claude runtime unavailable")
			}
			replyErr = inputs.ClaudeCore().ResolvePlanFeedback(pending.ID, "Approve")
		}
	default:
		inputs.PendingReplies.ReleaseClaim(reqID)
		return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("unsupported mediated request kind %q", pending.Kind)
	}

	if replyErr != nil {
		inputs.PendingReplies.ReleaseClaim(reqID)
		return teamapp.WorkerApprovalDecisionResult{}, replyErr
	}

	_ = inputs.PendingReplies.Finalize(pending)
	s.mu.Lock()
	delete(s.escalators, reqID)
	s.mu.Unlock()

	if req.Decision == domainteam.DecisionAllowOnce || req.Decision == domainteam.DecisionAllowForTask {
		line := fmt.Sprintf("✅ Lead(@%s) 已批准", req.LeadHandle)
		if req.Decision == domainteam.DecisionAllowForTask {
			line = fmt.Sprintf("✅ Lead(@%s) 已批准（本任务同类免批）", req.LeadHandle)
		}
		if r := strings.TrimSpace(req.Reason); r != "" {
			line += "：" + r
		}
		s.updateWorkerApprovalProgress(ctx, pending.ThreadID, pending.TurnID, reqID, line)
	} else {
		line := fmt.Sprintf("❌ Lead(@%s) 已拒绝", req.LeadHandle)
		if r := strings.TrimSpace(req.Reason); r != "" {
			line += "：" + r
		}
		s.updateWorkerApprovalProgress(ctx, pending.ThreadID, pending.TurnID, reqID, line)
	}
	return teamapp.WorkerApprovalDecisionResult{Applied: true}, nil
}

func (s *TeamService) escalatePendingApproval(ctx context.Context, requestID, note string) error {
	reqID := strings.TrimSpace(requestID)
	s.mu.Lock()
	esc := s.escalators[reqID]
	delete(s.escalators, reqID)
	s.mu.Unlock()

	if s.state != nil && s.state.Pending != nil {
		if pending := s.state.Pending(reqID); pending != nil {
			s.updateWorkerApprovalProgress(ctx, pending.ThreadID, pending.TurnID, reqID, "📤 已转交人类审批："+strings.TrimSpace(note))
		}
	}
	if esc == nil {
		return nil
	}
	return esc(ctx, note)
}

func (s *TeamService) cancelWorkerPendingApprovals(ctx context.Context, chatID, taskID string) error {
	if s == nil || s.state == nil || s.state.PendingRequests == nil {
		return nil
	}
	inputs := s.getRegInputs()
	targetTask := strings.TrimSpace(taskID)
	for _, pending := range s.state.PendingRequests() {
		if pending == nil || !domaininteraction.IsPendingRequestOpen(pending.Status) {
			continue
		}
		var sub *domainsubmission.Submission
		if inputs.SubmissionLookup.State != nil {
			_, sub = inputs.SubmissionLookup.FindSubmissionByTurn(pending.ThreadID, pending.TurnID)
		}
		if sub == nil || strings.TrimSpace(sub.TeamTaskID) != targetTask {
			continue
		}
		if chatID != "" && strings.TrimSpace(sub.TeamChatID) != "" && strings.TrimSpace(sub.TeamChatID) != strings.TrimSpace(chatID) {
			continue
		}
		s.NotifyApprovalClosed(pending.ID, "task cancelled")
		if inputs.PendingReplies.Claim(pending.ID) {
			if inputs.ServerRequests != nil {
				if err := inputs.ServerRequests.AdapterForPending(pending).CancelPending(pending); err != nil {
					slog.Warn("cancel pending worker request failed", "request_id", pending.ID, "task_id", taskID, "error", err)
					inputs.PendingReplies.ReleaseClaim(pending.ID)
					continue
				}
			}
			_ = inputs.PendingReplies.Finalize(pending)
		}
		_ = ctx
	}
	return nil
}

func (s *TeamService) updateWorkerApprovalProgress(ctx context.Context, threadID, turnID, requestID, line string) {
	inputs := s.getRegInputs()
	if inputs.TurnPresentation == nil {
		return
	}
	inputs.TurnPresentation.UpdateTeamApprovalStatus(ctx, threadID, turnID, requestID, line)
}

func extractTeamApprovalRequestInfo(chatID, taskID, workerFrontendID, workspaceCwd string, delivery pendingCardDelivery) domainteam.ApprovalRequestInfo {
	info := domainteam.ApprovalRequestInfo{
		RequestID:        strings.TrimSpace(delivery.requestKey),
		ChatID:           strings.TrimSpace(chatID),
		TaskID:           strings.TrimSpace(taskID),
		WorkerFrontendID: strings.TrimSpace(workerFrontendID),
		WorkspaceCwd:     strings.TrimSpace(workspaceCwd),
		Kind:             strings.TrimSpace(delivery.kind),
		ThreadID:         strings.TrimSpace(delivery.threadID),
		TurnID:           strings.TrimSpace(delivery.turnID),
	}
	kind := strings.ToLower(info.Kind)
	switch kind {
	case "tool_request_user_input", "tool_request_user_input_form":
		var payload domaininteraction.ToolUserInputPayload
		if json.Unmarshal([]byte(delivery.payloadJSON), &payload) == nil {
			for _, q := range payload.Questions {
				opts := make([]string, 0, len(q.Options))
				for _, opt := range q.Options {
					if label := strings.TrimSpace(opt.Label); label != "" {
						opts = append(opts, label)
					}
				}
				if q.IsSecret {
					info.HasSecretQuestion = true
				}
				info.Questions = append(info.Questions, domainteam.ApprovalQuestion{
					ID:          q.ID,
					Header:      q.Header,
					Question:    q.Question,
					Options:     opts,
					MultiSelect: q.MultiSelect,
					IsOther:     q.IsOther,
					IsSecret:    q.IsSecret,
				})
			}
			if len(info.Questions) > 0 {
				info.Summary = info.Questions[0].Question
			}
		}
		return info
	case "claude_exit_plan_mode":
		var payload struct {
			Body string `json:"body"`
		}
		if json.Unmarshal([]byte(delivery.payloadJSON), &payload) == nil {
			info.Summary = strings.TrimSpace(payload.Body)
		}
		return info
	case "mcp_elicitation_url", "mcp_elicitation_form":
		return info
	}

	payload := appapproval.ParseStoredPayload(delivery.payloadJSON)
	info.Summary = strings.TrimSpace(payload.Body)
	reqMap := payload.Request
	if len(reqMap) == 0 {
		return info
	}
	info.ToolName = strings.TrimSpace(stringFromAny(reqMap["toolName"], reqMap["tool_name"], reqMap["tool"]))
	info.Command = strings.TrimSpace(stringFromAny(reqMap["command"], reqMap["commandLine"], reqMap["command_line"]))
	info.CommandCwd = strings.TrimSpace(stringFromAny(reqMap["cwd"], reqMap["workingDirectory"], reqMap["working_directory"]))
	info.NetworkTarget = strings.TrimSpace(appapproval.CommandNetworkTarget(reqMap))
	if grantRoot, ok := reqMap["grantRoot"].(string); ok {
		info.GrantRoot = strings.TrimSpace(grantRoot)
	}
	if rawArgs, ok := reqMap["toolArguments"].(string); ok && strings.TrimSpace(rawArgs) != "" {
		var argMap map[string]any
		if json.Unmarshal([]byte(rawArgs), &argMap) == nil {
			if info.Command == "" {
				info.Command = strings.TrimSpace(stringFromAny(argMap["command"], argMap["cmd"]))
			}
			if info.CommandCwd == "" {
				info.CommandCwd = strings.TrimSpace(stringFromAny(argMap["cwd"], argMap["working_directory"], argMap["workingDirectory"]))
			}
			for _, key := range []string{"path", "file_path", "filePath", "target_file", "targetPath"} {
				if p := strings.TrimSpace(stringFromAny(argMap[key])); p != "" {
					info.FilePaths = append(info.FilePaths, p)
				}
			}
		}
	}
	// AGY permission requests carry tool summary in title and tool kind in kind.
	if info.Command == "" && kind == "command" {
		if title := strings.TrimSpace(stringFromAny(reqMap["title"])); title != "" {
			if info.Summary == "" {
				info.Summary = title
			}
			if strings.Contains(strings.ToLower(info.ToolName), "command") || strings.Contains(strings.ToLower(info.ToolName), "shell") {
				info.Command = title
			}
		}
	}
	if kind == "file" {
		// Collect raw paths without workspace-relative conversion so boundary checks see absolute/symlink paths.
		for _, entry := range appapproval.CollectFileEntriesWithWorkspace(reqMap, "") {
			if p := strings.TrimSpace(entry.Path); p != "" {
				info.FilePaths = append(info.FilePaths, p)
			}
			ek := strings.ToLower(strings.TrimSpace(entry.Kind))
			if strings.Contains(ek, "delete") || strings.Contains(ek, "remove") {
				info.HasDelete = true
			}
		}
	}
	return info
}

func stringFromAny(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func shortTeamApprovalLabel(info domainteam.ApprovalRequestInfo) string {
	if cmd := strings.TrimSpace(info.Command); cmd != "" {
		return cmd
	}
	if len(info.FilePaths) > 0 {
		return strings.Join(info.FilePaths, ", ")
	}
	if sum := strings.TrimSpace(info.Summary); sum != "" {
		return sum
	}
	return info.Kind
}
