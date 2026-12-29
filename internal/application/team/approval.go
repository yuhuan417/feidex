package team

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	domainteam "feidex/internal/domain/team"
)

type pendingTeamApproval struct {
	RequestID    string
	ChatID       string
	TaskID       string
	LeadID       string
	LeadHandle   string
	Info         domainteam.ApprovalRequestInfo
	State        string // "waiting_lead", "deciding", "decided", "escalated", "closed", "cancelled"
	ClosedReason string
	Timer        *time.Timer
}

// HandleWorkerApproval evaluates a Worker approval or question request against
// Level 0 redlines/allowlists, routing to human (Level 2), auto-allow (Level 0),
// or Lead mediation (Level 1) with an automatic timeout fallback.
func (s *Service) HandleWorkerApproval(ctx context.Context, req domainteam.ApprovalRequestInfo) (MediateApprovalResult, error) {
	chatID := strings.TrimSpace(req.ChatID)
	reqID := strings.TrimSpace(req.RequestID)
	taskID := strings.TrimSpace(req.TaskID)
	if chatID == "" || reqID == "" || taskID == "" {
		return MediateApprovalResult{Route: RouteHumanCard}, nil
	}

	now := s.nowUnix()
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return MediateApprovalResult{Route: RouteHumanCard, Reason: err.Error()}, err
	}
	if snap.Team == nil || snap.Team.State != domainteam.TeamStateActive || snap.Team.ApprovalPolicy != domainteam.ApprovalPolicyLead {
		mu.Unlock()
		return MediateApprovalResult{Route: RouteHumanCard}, nil
	}
	task := findTask(snap.Tasks, taskID)
	if task == nil || task.Status.IsTerminal() {
		mu.Unlock()
		return MediateApprovalResult{Route: RouteHumanCard}, nil
	}
	leadID := strings.TrimSpace(snap.Team.LeadFrontendID)
	leadMember, _, leadOK := snap.Team.MemberByFrontend(leadID)
	if !leadOK {
		mu.Unlock()
		return MediateApprovalResult{Route: RouteHumanCard}, nil
	}
	leadHandle := strings.TrimSpace(leadMember.Handle)
	if leadHandle == "" {
		leadHandle = leadID
	}
	workerMember, _, workerOK := snap.Team.MemberByFrontend(req.WorkerFrontendID)
	if workerOK {
		if strings.TrimSpace(req.WorkerHandle) == "" {
			req.WorkerHandle = workerMember.Handle
		}
		if strings.TrimSpace(req.WorkspaceCwd) == "" {
			req.WorkspaceCwd = workerMember.WorkspaceCwd
		}
	}
	if strings.TrimSpace(req.WorkerHandle) == "" {
		req.WorkerHandle = req.WorkerFrontendID
	}
	sourceTrigger := strings.TrimSpace(task.SourceTriggerMessageID)
	fallbackTrigger := strings.TrimSpace(task.WorkerAnchorMsgID)
	timeoutSec := snap.Team.LeadApprovalTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = domainteam.DefaultLeadApprovalTimeoutSec
	}

	verdict := domainteam.EvaluateLevel0(task, req)
	summary := shortApprovalSummary(req)
	switch verdict.Outcome {
	case domainteam.Level0Redline:
		snap.AppendAudit(domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: req.WorkerFrontendID,
			Kind:             req.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_redline",
			Actor:            "level0",
			Reason:           verdict.Reason,
			DecidedAt:        now,
		})
		_ = s.saveSnapshot(chatID, snap)
		mu.Unlock()
		return MediateApprovalResult{
			Route:      RouteHumanCard,
			Reason:     verdict.Reason,
			LeadHandle: leadHandle,
		}, nil
	case domainteam.Level0AutoAllow:
		snap.AppendAudit(domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: req.WorkerFrontendID,
			Kind:             req.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel0Auto,
			Decision:         string(domainteam.DecisionAllowOnce),
			Actor:            "level0",
			Reason:           verdict.MatchedRule,
			DecidedAt:        now,
		})
		_ = s.saveSnapshot(chatID, snap)
		mu.Unlock()
		return MediateApprovalResult{
			Route:       RouteAutoAllow,
			LeadHandle:  leadHandle,
			MatchedRule: verdict.MatchedRule,
		}, nil
	}
	mu.Unlock()

	if s.registry == nil {
		s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: req.WorkerFrontendID,
			Kind:             req.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_lead_unavailable",
			Actor:            "system",
			Reason:           "team frontend registry unavailable",
			DecidedAt:        s.nowUnix(),
		})
		return MediateApprovalResult{Route: RouteHumanCard, Reason: "Lead 不可用，已转人类审批"}, nil
	}

	timeout := time.Duration(timeoutSec) * time.Second
	if s.overrideTimeout > 0 {
		timeout = s.overrideTimeout
	}
	afterFn := s.afterFunc
	if afterFn == nil {
		afterFn = time.AfterFunc
	}

	entry := &pendingTeamApproval{
		RequestID:  reqID,
		ChatID:     chatID,
		TaskID:     taskID,
		LeadID:     leadID,
		LeadHandle: leadHandle,
		Info:       req,
		State:      "waiting_lead",
	}
	s.approvalMu.Lock()
	if existing := s.pendingApprovals[reqID]; existing != nil && existing.Timer != nil {
		existing.Timer.Stop()
	}
	entry.Timer = afterFn(timeout, func() {
		s.HandleApprovalTimeout(reqID)
	})
	s.pendingApprovals[reqID] = entry
	s.approvalMu.Unlock()

	s.registry.UpdateWorkerApprovalProgress(ctx, req.WorkerFrontendID, req.ThreadID, req.TurnID, reqID,
		fmt.Sprintf("⏳ 等待 Lead(@%s) 审批：%s", leadHandle, summary))

	packet := formatLeadApprovalPacket(req, timeoutSec)
	if err := s.registry.EnqueueLeadApproval(ctx, LeadApprovalRequest{
		ChatID:                   chatID,
		TaskID:                   taskID,
		RequestID:                reqID,
		LeadFrontendID:           leadID,
		WorkerHandle:             req.WorkerHandle,
		PacketText:               packet,
		SourceTriggerMessageID:   sourceTrigger,
		FallbackTriggerMessageID: fallbackTrigger,
	}); err != nil {
		s.approvalMu.Lock()
		if cur := s.pendingApprovals[reqID]; cur == entry && cur.State == "waiting_lead" {
			if cur.Timer != nil {
				cur.Timer.Stop()
				cur.Timer = nil
			}
			cur.State = "escalated"
			cur.ClosedReason = err.Error()
		}
		s.approvalMu.Unlock()
		reason := "Lead 审批投递失败，已转人类审批"
		s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: req.WorkerFrontendID,
			Kind:             req.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_lead_unavailable",
			Actor:            "system",
			Reason:           err.Error(),
			DecidedAt:        s.nowUnix(),
		})
		return MediateApprovalResult{Route: RouteHumanCard, Reason: reason, LeadHandle: leadHandle}, nil
	}

	return MediateApprovalResult{
		Route:      RouteLeadWaiting,
		LeadHandle: leadHandle,
	}, nil
}

// DecideApproval handles a Lead decision for a pending Level 1 approval request.
func (s *Service) DecideApproval(ctx context.Context, req ApprovalDecideRequest) (ApprovalDecideResponse, error) {
	chatID := strings.TrimSpace(req.ChatID)
	callerID := strings.TrimSpace(req.CallerFrontendID)
	reqID := strings.TrimSpace(req.RequestID)

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return ApprovalDecideResponse{}, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return ApprovalDecideResponse{}, domainteam.ErrTeamNotFound
	}
	if snap.Team.State != domainteam.TeamStateActive {
		mu.Unlock()
		return ApprovalDecideResponse{}, domainteam.ErrTeamNotActive
	}
	if strings.TrimSpace(snap.Team.LeadFrontendID) != callerID {
		mu.Unlock()
		return ApprovalDecideResponse{}, domainteam.ErrNotLead
	}
	leadMember, _, _ := snap.Team.MemberByFrontend(callerID)
	leadHandle := strings.TrimSpace(leadMember.Handle)
	if leadHandle == "" {
		leadHandle = callerID
	}
	mu.Unlock()

	decision, err := domainteam.ParseApprovalDecision(req.Decision)
	if err != nil {
		return ApprovalDecideResponse{}, err
	}

	s.approvalMu.Lock()
	entry := s.pendingApprovals[reqID]
	if entry == nil || entry.ChatID != chatID {
		s.approvalMu.Unlock()
		return ApprovalDecideResponse{
			RequestID: reqID,
			Outcome:   "not_found",
			Applied:   false,
			Reason:    "approval request not found or already closed",
		}, nil
	}
	if entry.State != "waiting_lead" {
		state := entry.State
		reason := entry.ClosedReason
		s.approvalMu.Unlock()
		return ApprovalDecideResponse{
			RequestID: reqID,
			Outcome:   state,
			Applied:   false,
			Reason:    reason,
		}, nil
	}
	kind := strings.ToLower(strings.TrimSpace(entry.Info.Kind))
	if (kind == "tool_request_user_input" || kind == "tool_request_user_input_form") &&
		(decision == domainteam.DecisionAllowOnce || decision == domainteam.DecisionAllowForTask) &&
		len(req.Answers) == 0 {
		s.approvalMu.Unlock()
		return ApprovalDecideResponse{}, fmt.Errorf("answers required for user input request")
	}
	entry.State = "deciding"
	if entry.Timer != nil {
		entry.Timer.Stop()
		entry.Timer = nil
	}
	info := entry.Info
	taskID := entry.TaskID
	s.approvalMu.Unlock()

	summary := shortApprovalSummary(info)
	actor := "lead:@" + leadHandle

	if decision == domainteam.DecisionEscalate {
		s.approvalMu.Lock()
		entry.State = "escalated"
		entry.ClosedReason = strings.TrimSpace(req.Reason)
		s.approvalMu.Unlock()
		note := fmt.Sprintf("Lead(@%s) 已升级人工审批", leadHandle)
		if r := strings.TrimSpace(req.Reason); r != "" {
			note += "：" + r
		}
		s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: info.WorkerFrontendID,
			Kind:             info.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_by_lead",
			Actor:            actor,
			Reason:           strings.TrimSpace(req.Reason),
			DecidedAt:        s.nowUnix(),
		})
		if s.registry != nil {
			_ = s.registry.EscalatePendingApproval(ctx, info.WorkerFrontendID, reqID, note)
		}
		return ApprovalDecideResponse{
			RequestID: reqID,
			Outcome:   "escalated",
			Applied:   true,
			Reason:    strings.TrimSpace(req.Reason),
		}, nil
	}

	if s.registry == nil {
		s.approvalMu.Lock()
		entry.State = "escalated"
		entry.ClosedReason = "registry unavailable"
		s.approvalMu.Unlock()
		return ApprovalDecideResponse{}, fmt.Errorf("team frontend registry unavailable")
	}

	res, applyErr := s.registry.ApplyWorkerApprovalDecision(ctx, WorkerApprovalDecisionRequest{
		WorkerFrontendID: info.WorkerFrontendID,
		ChatID:           chatID,
		TaskID:           taskID,
		RequestID:        reqID,
		LeadHandle:       leadHandle,
		Decision:         decision,
		Answers:          req.Answers,
		Reason:           strings.TrimSpace(req.Reason),
	})
	if applyErr != nil {
		s.approvalMu.Lock()
		entry.State = "escalated"
		entry.ClosedReason = applyErr.Error()
		s.approvalMu.Unlock()
		s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: info.WorkerFrontendID,
			Kind:             info.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_apply_failed",
			Actor:            "system",
			Reason:           applyErr.Error(),
			DecidedAt:        s.nowUnix(),
		})
		_ = s.registry.EscalatePendingApproval(ctx, info.WorkerFrontendID, reqID, "Lead 决策写回失败，已转人类审批："+applyErr.Error())
		return ApprovalDecideResponse{}, applyErr
	}
	if !res.Applied {
		s.approvalMu.Lock()
		entry.State = "closed"
		entry.ClosedReason = res.Reason
		s.approvalMu.Unlock()
		return ApprovalDecideResponse{
			RequestID: reqID,
			Outcome:   "already_handled",
			Applied:   false,
			Reason:    res.Reason,
		}, nil
	}

	s.approvalMu.Lock()
	entry.State = "decided"
	s.approvalMu.Unlock()

	addedPattern := ""
	now := s.nowUnix()
	mu.Lock()
	snap2, loadErr := s.loadOrEmpty(chatID)
	if loadErr == nil {
		if decision == domainteam.DecisionAllowForTask {
			if task := findTask(snap2.Tasks, taskID); task != nil && !task.Status.IsTerminal() {
				if rule, ok := domainteam.DeriveSafeDynamicRule(info, req.RulePattern, actor, now); ok {
					task.AddDynamicRule(rule)
					addedPattern = rule.Pattern
				}
			}
		}
		snap2.AppendAudit(domainteam.ApprovalAuditEntry{
			RequestID:        reqID,
			TaskID:           taskID,
			WorkerFrontendID: info.WorkerFrontendID,
			Kind:             info.Kind,
			Summary:          summary,
			Tier:             domainteam.TierLevel1Lead,
			Decision:         string(decision),
			Actor:            actor,
			Reason:           strings.TrimSpace(req.Reason),
			DecidedAt:        now,
		})
		_ = s.saveSnapshot(chatID, snap2)
	}
	mu.Unlock()

	return ApprovalDecideResponse{
		RequestID: reqID,
		Outcome:   string(decision),
		Applied:   true,
		Reason:    strings.TrimSpace(req.Reason),
		AddedRule: addedPattern,
	}, nil
}

// HandleApprovalTimeout escalates a waiting Level 1 approval to Level 2 when
// Lead does not respond before LeadApprovalTimeoutSec.
func (s *Service) HandleApprovalTimeout(requestID string) {
	reqID := strings.TrimSpace(requestID)
	s.approvalMu.Lock()
	entry := s.pendingApprovals[reqID]
	if entry == nil || entry.State != "waiting_lead" {
		s.approvalMu.Unlock()
		return
	}
	entry.State = "escalated"
	entry.ClosedReason = "lead approval timed out"
	entry.Timer = nil
	chatID := entry.ChatID
	taskID := entry.TaskID
	info := entry.Info
	leadHandle := entry.LeadHandle
	s.approvalMu.Unlock()

	s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
		RequestID:        reqID,
		TaskID:           taskID,
		WorkerFrontendID: info.WorkerFrontendID,
		Kind:             info.Kind,
		Summary:          shortApprovalSummary(info),
		Tier:             domainteam.TierLevel2Human,
		Decision:         "escalated_timeout",
		Actor:            "system",
		Reason:           "lead approval timed out",
		DecidedAt:        s.nowUnix(),
	})
	if s.registry != nil {
		note := fmt.Sprintf("Lead(@%s) 审批超时，已转交人类审批", leadHandle)
		if err := s.registry.EscalatePendingApproval(context.Background(), info.WorkerFrontendID, reqID, note); err != nil {
			slog.Warn("escalate timed-out team approval failed", "request_id", reqID, "error", err)
		}
	}
}

// NotifyApprovalClosed marks a pending Level 1 approval closed and stops its timer.
func (s *Service) NotifyApprovalClosed(requestID, reason string) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return
	}
	s.approvalMu.Lock()
	if entry := s.pendingApprovals[reqID]; entry != nil && entry.State == "waiting_lead" {
		if entry.Timer != nil {
			entry.Timer.Stop()
			entry.Timer = nil
		}
		entry.State = "closed"
		entry.ClosedReason = strings.TrimSpace(reason)
	}
	s.approvalMu.Unlock()
}

// EscalateChatApprovals escalates every waiting Level 1 approval in a chat to Level 2.
func (s *Service) EscalateChatApprovals(ctx context.Context, chatID, reason string) {
	chatID = strings.TrimSpace(chatID)
	var entries []*pendingTeamApproval
	s.approvalMu.Lock()
	for _, entry := range s.pendingApprovals {
		if entry.ChatID == chatID && entry.State == "waiting_lead" {
			if entry.Timer != nil {
				entry.Timer.Stop()
				entry.Timer = nil
			}
			entry.State = "escalated"
			entry.ClosedReason = strings.TrimSpace(reason)
			entries = append(entries, entry)
		}
	}
	s.approvalMu.Unlock()

	for _, entry := range entries {
		s.appendAudit(chatID, domainteam.ApprovalAuditEntry{
			RequestID:        entry.RequestID,
			TaskID:           entry.TaskID,
			WorkerFrontendID: entry.Info.WorkerFrontendID,
			Kind:             entry.Info.Kind,
			Summary:          shortApprovalSummary(entry.Info),
			Tier:             domainteam.TierLevel2Human,
			Decision:         "escalated_policy",
			Actor:            "system",
			Reason:           strings.TrimSpace(reason),
			DecidedAt:        s.nowUnix(),
		})
		if s.registry != nil {
			_ = s.registry.EscalatePendingApproval(ctx, entry.Info.WorkerFrontendID, entry.RequestID, reason)
		}
	}
}

// CancelTaskApprovals stops timers and closes waiting Level 1 approvals for a task.
func (s *Service) CancelTaskApprovals(chatID, taskID, reason string) {
	chatID = strings.TrimSpace(chatID)
	taskID = strings.TrimSpace(taskID)
	s.approvalMu.Lock()
	for _, entry := range s.pendingApprovals {
		if entry.ChatID == chatID && entry.TaskID == taskID && entry.State == "waiting_lead" {
			if entry.Timer != nil {
				entry.Timer.Stop()
				entry.Timer = nil
			}
			entry.State = "cancelled"
			entry.ClosedReason = strings.TrimSpace(reason)
		}
	}
	s.approvalMu.Unlock()
}

// StopAllApprovalTimers stops all pending timers cleanly on Hub shutdown.
func (s *Service) StopAllApprovalTimers() {
	s.approvalMu.Lock()
	for id, entry := range s.pendingApprovals {
		if entry != nil && entry.Timer != nil {
			entry.Timer.Stop()
			entry.Timer = nil
		}
		delete(s.pendingApprovals, id)
	}
	s.approvalMu.Unlock()
}

func (s *Service) appendAudit(chatID string, entry domainteam.ApprovalAuditEntry) {
	mu := s.chatMutex(chatID)
	mu.Lock()
	defer mu.Unlock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		return
	}
	snap.AppendAudit(entry)
	_ = s.saveSnapshot(chatID, snap)
}

func shortApprovalSummary(req domainteam.ApprovalRequestInfo) string {
	if sum := strings.TrimSpace(req.Summary); sum != "" {
		return truncateInline(sum, 120)
	}
	if cmd := strings.TrimSpace(req.Command); cmd != "" {
		return truncateInline(cmd, 120)
	}
	if len(req.FilePaths) > 0 {
		return truncateInline(strings.Join(req.FilePaths, ", "), 120)
	}
	if len(req.Questions) > 0 {
		return truncateInline(req.Questions[0].Question, 120)
	}
	if tool := strings.TrimSpace(req.ToolName); tool != "" {
		return truncateInline(tool, 120)
	}
	return strings.TrimSpace(req.Kind)
}

func truncateInline(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func formatLeadApprovalPacket(req domainteam.ApprovalRequestInfo, timeoutSec int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Feidex Team · 待审批请求]\n")
	fmt.Fprintf(&b, "Request: %s | Task: %s | Worker: @%s (%s) | Kind: %s\n",
		req.RequestID, req.TaskID, req.WorkerHandle, req.WorkerBackend, req.Kind)
	if strings.TrimSpace(req.ToolName) != "" {
		fmt.Fprintf(&b, "Tool: %s\n", strings.TrimSpace(req.ToolName))
	}
	if strings.TrimSpace(req.Command) != "" {
		fmt.Fprintf(&b, "Command: %s\n", strings.TrimSpace(req.Command))
	}
	if strings.TrimSpace(req.CommandCwd) != "" {
		fmt.Fprintf(&b, "Cwd: %s\n", strings.TrimSpace(req.CommandCwd))
	}
	if len(req.FilePaths) > 0 {
		fmt.Fprintf(&b, "Files: %s\n", strings.Join(req.FilePaths, ", "))
	}
	if len(req.Questions) > 0 {
		b.WriteString("Questions:\n")
		for _, q := range req.Questions {
			fmt.Fprintf(&b, "- [%s] %s", q.ID, q.Question)
			if len(q.Options) > 0 {
				fmt.Fprintf(&b, " (options: %s)", strings.Join(q.Options, " / "))
			}
			b.WriteByte('\n')
		}
	}
	if strings.TrimSpace(req.Summary) != "" && strings.TrimSpace(req.Command) == "" && len(req.FilePaths) == 0 && len(req.Questions) == 0 {
		fmt.Fprintf(&b, "Summary: %s\n", truncateInline(req.Summary, 400))
	}
	fmt.Fprintf(&b, "\n请在 %ds 内调用 team_approval_decide(request_id=%q, decision=...)（超时将自动转交人类审批）：\n", timeoutSec, req.RequestID)
	b.WriteString("- allow_once: 允许这一次；\n")
	b.WriteString("- allow_for_task: 允许本次并追加任务级安全白名单（后续同类请求 0 Token 自动放行）；\n")
	b.WriteString("- deny: 拒绝并附带 reason；\n")
	b.WriteString("- escalate: 拿不准或风险偏高时附带 reason 升级人类审批。\n")
	if len(req.Questions) > 0 {
		b.WriteString("提问类请求同意时请传入 answers: {\"<question_id>\": [\"<答案>\"]}。\n")
	}
	b.WriteString("决策完成后请简短结束本轮等待 Worker 继续执行。")
	return b.String()
}
