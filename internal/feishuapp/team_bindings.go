package feishuapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"feidex/internal/adapter/feishu/mcpbridge"
	"feidex/internal/adapter/feishu/serverrequest"
	"feidex/internal/adapter/feishu/teamcmd"
	"feidex/internal/adapter/feishu/turnstream"
	"feidex/internal/adapter/teamhub"
	"feidex/internal/application"
	approuting "feidex/internal/application/routing"
	"feidex/internal/application/submission"
	teamapp "feidex/internal/application/team"
	applicationturn "feidex/internal/application/turn"
	"feidex/internal/config"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	domaininteraction "feidex/internal/domain/interaction"
	domainrouting "feidex/internal/domain/routing"
	domainsubmission "feidex/internal/domain/submission"
	domainteam "feidex/internal/domain/team"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"
)

// TeamService coordinates local /team commands, card selection drafts, MCP tool
// calls, submission prompt injection, and turn completion callbacks for one frontend.
type TeamService struct {
	hub        *teamhub.Hub
	frontendID string
	state      *teamStateAdapter
	backend    func() string
	feishu     FeishuClient
	cfg        *config.Config
	cfgMu      *sync.RWMutex
	runner     frontendruntime.EffectRunner
	context    func() context.Context

	mu         sync.Mutex
	drafts     map[string]*teamStartDraft
	escalators map[string]func(context.Context, string) error
	regInputs  TeamRegisterInputs
	cancelFn   func(context.Context, string, string, string) error
}

type teamStartDraft struct {
	LeadID  string
	Workers map[string]bool
}

type teamStateAdapter struct {
	Session         func(string) *conversation.Session
	Submission      func(string) *domainsubmission.Submission
	Pending         func(string) *domaininteraction.PendingRequest
	PendingRequests func() []*domaininteraction.PendingRequest
	AgentBinding    func(string) *domainrouting.AgentBinding
	BindingsForChat func(string, string) []*domainrouting.AgentBinding
}

func NewTeamService(hub *teamhub.Hub, frontendID string, backend func() string, client FeishuClient, cfg *config.Config, cfgMu *sync.RWMutex, runner frontendruntime.EffectRunner, ctxFn func() context.Context, stateAdapter *teamStateAdapter) *TeamService {
	return &TeamService{
		hub:        hub,
		frontendID: strings.TrimSpace(frontendID),
		backend:    backend,
		feishu:     client,
		cfg:        cfg,
		cfgMu:      cfgMu,
		runner:     runner,
		context:    ctxFn,
		state:      stateAdapter,
		drafts:     make(map[string]*teamStartDraft),
		escalators: make(map[string]func(context.Context, string) error),
	}
}

func (s *TeamService) Hub() *teamhub.Hub {
	if s == nil {
		return nil
	}
	return s.hub
}

func (s *TeamService) Service() *teamapp.Service {
	if s == nil || s.hub == nil {
		return nil
	}
	return s.hub.Service
}

func (s *TeamService) SetCancelHandler(fn func(ctx context.Context, chatID, taskID, submissionID string) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cancelFn = fn
	s.mu.Unlock()
}

func (s *TeamService) draftFor(sessionKey string) *teamStartDraft {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.drafts[sessionKey]
	if !ok {
		d = &teamStartDraft{Workers: make(map[string]bool)}
		s.drafts[sessionKey] = d
	}
	return d
}

func (s *TeamService) clearDraft(sessionKey string) {
	s.mu.Lock()
	delete(s.drafts, sessionKey)
	s.mu.Unlock()
}

func (s *TeamService) activeWorkspaceForChat(chatID string) (wsID, cwd string) {
	if s == nil || s.state == nil || s.state.BindingsForChat == nil {
		return "", ""
	}
	for _, binding := range s.state.BindingsForChat("group", chatID) {
		if binding == nil || strings.TrimSpace(binding.WorkspaceID) == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(binding.Status), "active") && binding.Status != "" {
			continue
		}
		wsID = strings.TrimSpace(binding.WorkspaceID)
		if s.cfg != nil {
			if s.cfgMu != nil {
				s.cfgMu.RLock()
			}
			for _, ws := range s.cfg.Workspaces {
				if strings.TrimSpace(ws.ID) == wsID {
					cwd = strings.TrimSpace(ws.Cwd)
					break
				}
			}
			if s.cfgMu != nil {
				s.cfgMu.RUnlock()
			}
		}
		return wsID, cwd
	}
	return "", ""
}

func (s *TeamService) frontendInfoForChat(chatID string) teamapp.FrontendInfo {
	wsID, cwd := s.activeWorkspaceForChat(chatID)
	sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+strings.TrimSpace(chatID))
	busy := false
	if s.state != nil && s.state.Session != nil {
		if sess := s.state.Session(sessionKey); sess != nil {
			busy = conversation.HasInFlightSubmission(sess)
		}
	}
	backend := ""
	if s.backend != nil {
		backend = strings.TrimSpace(s.backend())
	}
	openID := ""
	name := ""
	if s.feishu != nil {
		openID = strings.TrimSpace(currentBotOpenID(s.feishu))
		name = strings.TrimSpace(s.feishu.BotName())
	}
	if name == "" {
		name = s.frontendID
	}
	return teamapp.FrontendInfo{
		FrontendID:   s.frontendID,
		BotOpenID:    openID,
		DisplayName:  name,
		Backend:      backend,
		WorkspaceID:  wsID,
		WorkspaceCwd: cwd,
		Busy:         busy,
	}
}

func (s *TeamService) RegisterWithHub(inputs TeamRegisterInputs) {
	if s == nil || s.hub == nil {
		return
	}
	if inputs.SessionKey == nil {
		fid := s.frontendID
		inputs.SessionKey = func(chatID string) string {
			return identity.CanonicalSessionKey(fid, "feishu:chat:"+strings.TrimSpace(chatID))
		}
	}
	s.mu.Lock()
	s.regInputs = inputs
	s.mu.Unlock()
	s.hub.Registry.Register(teamhub.FrontendHandle{
		FrontendID:  s.frontendID,
		InfoForChat: s.frontendInfoForChat,
		SetGroupPrimary: func(chatID string, enabled bool) error {
			if inputs.Primary.Repository == nil {
				return nil
			}
			_, err := inputs.Primary.SetPrimary(approuting.ChangePrimary{
				Frontend: identity.FrontendID(s.frontendID),
				Chat:     identity.ChatRef{Type: identity.ChatType("group"), ID: strings.TrimSpace(chatID)},
				Enabled:  enabled,
			})
			return err
		},
		EnqueueWorkerTask: func(ctx context.Context, req teamapp.WorkerTaskEnqueueRequest) (teamapp.WorkerTaskEnqueueResult, error) {
			return s.enqueueWorkerTask(ctx, inputs, req)
		},
		EnqueueLeadCallback: func(ctx context.Context, req teamapp.LeadCallbackRequest) error {
			return s.enqueueLeadCallback(ctx, inputs, req)
		},
		EnqueueLeadApproval: func(ctx context.Context, req teamapp.LeadApprovalRequest) error {
			return s.enqueueLeadApproval(ctx, inputs, req)
		},
		ApplyWorkerApprovalDecision: func(ctx context.Context, req teamapp.WorkerApprovalDecisionRequest) (teamapp.WorkerApprovalDecisionResult, error) {
			return s.applyWorkerApprovalDecision(ctx, req)
		},
		EscalatePendingApproval: func(ctx context.Context, requestID, note string) error {
			return s.escalatePendingApproval(ctx, requestID, note)
		},
		CancelWorkerPendingApprovals: func(ctx context.Context, chatID, taskID string) error {
			return s.cancelWorkerPendingApprovals(ctx, chatID, taskID)
		},
		UpdateWorkerApprovalProgress: func(ctx context.Context, threadID, turnID, requestID, line string) {
			s.updateWorkerApprovalProgress(ctx, threadID, turnID, requestID, line)
		},
		InterruptWorkerTask: func(ctx context.Context, chatID, taskID, submissionID string) error {
			s.mu.Lock()
			fn := s.cancelFn
			s.mu.Unlock()
			if fn != nil {
				return fn(ctx, chatID, taskID, submissionID)
			}
			if inputs.InterruptSession != nil {
				sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+strings.TrimSpace(chatID))
				return inputs.InterruptSession(ctx, sessionKey)
			}
			return nil
		},
		NotifyRoundLimit: func(ctx context.Context, chatID string, task *domainteam.Task) {
			sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+strings.TrimSpace(chatID))
			card := teamcmd.RenderRoundLimitCard(sessionKey, task)
			if card == nil || s.feishu == nil {
				return
			}
			target := strings.TrimSpace(task.SourceTriggerMessageID)
			if target == "" {
				target = strings.TrimSpace(chatID)
				_, _ = s.feishu.SendCard(ctx, target, card)
				return
			}
			_, _ = s.feishu.ReplyCard(ctx, target, card, false)
		},
		RefreshLeadMCP: func(ctx context.Context, chatID string) {
			if inputs.RefreshSessionMCP != nil {
				sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+strings.TrimSpace(chatID))
				inputs.RefreshSessionMCP(ctx, sessionKey)
			}
		},
		ScheduleAnnouncementRefresh: func(chatID string) {
			if inputs.Announcements != nil {
				scheduleGroupAnnouncementStatusRefresh(inputs.Announcements, chatID)
			}
		},
	})
}

type TeamRegisterInputs struct {
	Primary           approuting.Service
	Submissions       *submission.SubmissionQueueService
	SubmissionLookup  submission.SubmissionLookupService
	ServerRequests    *serverrequest.Service
	PendingReplies    PendingReplyAdapter
	TurnPresentation  *turnstream.Service
	ClaudeCore        func() ClaudeCore
	SessionActors     *frontendruntime.SessionActors
	Lifecycle         *frontendruntime.FrontendRuntime
	AsyncRunner       func(func())
	SessionKey        func(chatID string) string
	InterruptSession  func(ctx context.Context, sessionKey string) error
	RefreshSessionMCP func(ctx context.Context, sessionKey string)
	Announcements     *frontendruntime.CoalescedRefresh
}

func (s *TeamService) enqueueWorkerTask(ctx context.Context, inputs TeamRegisterInputs, req teamapp.WorkerTaskEnqueueRequest) (teamapp.WorkerTaskEnqueueResult, error) {
	if inputs.Submissions == nil {
		return teamapp.WorkerTaskEnqueueResult{}, fmt.Errorf("worker submission queue unavailable")
	}
	chatID := strings.TrimSpace(req.ChatID)
	sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+chatID)
	wsID, _ := s.activeWorkspaceForChat(chatID)
	if wsID == "" {
		return teamapp.WorkerTaskEnqueueResult{}, fmt.Errorf("%w: %s", domainteam.ErrWorkspaceRequired, s.frontendID)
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

	anchorMsgID := ""
	if s.feishu != nil {
		card := teamcmd.RenderWorkerAnchorCard(req)
		if id, err := s.feishu.SendCard(ctx, chatID, card); err == nil {
			anchorMsgID = strings.TrimSpace(id)
		} else {
			slog.Warn("worker anchor card send failed", "chat_id", chatID, "task_id", req.TaskID, "error", err)
		}
	}
	workerSessRoot := ""
	if s.state != nil && s.state.Session != nil {
		if sess := s.state.Session(sessionKey); sess != nil {
			workerSessRoot = strings.TrimSpace(sess.RootMessageID)
		}
	}
	triggerMsgID := firstNonEmptyString(anchorMsgID, req.SourceTriggerMessageID, workerSessRoot)

	var prompt strings.Builder
	fmt.Fprintf(&prompt, "[Feidex Team 任务 %s · 第 %d/%d 轮（来自 @%s）]\n", req.TaskID, req.Round, req.MaxRounds, req.LeadHandle)
	if strings.TrimSpace(req.Title) != "" {
		fmt.Fprintf(&prompt, "标题: %s\n", strings.TrimSpace(req.Title))
	}
	if req.Round > 1 {
		fmt.Fprintf(&prompt, "注意：这是第 %d/%d 轮返工，请聚焦修复 Lead 本轮指出的具体问题，避免原地打转；若到达第 %d 轮仍未达标将暂停交由人类介入。\n", req.Round, req.MaxRounds, req.MaxRounds)
	}
	fmt.Fprintf(&prompt, "\n%s\n", strings.TrimSpace(req.Instruction))
	if acc := strings.TrimSpace(req.AcceptanceCriteria); acc != "" {
		fmt.Fprintf(&prompt, "\n验收标准:\n%s\n", acc)
	}
	prompt.WriteString("\n执行纪律:\n")
	prompt.WriteString("- 严格控制范围：只修改本任务必要的文件，不要顺手改动无关代码或配置。\n")
	prompt.WriteString("- 严禁作弊：禁止删除、跳过或弱化现有测试/断言以强行通过，禁止硬编码假返回值或掩盖错误。\n")
	prompt.WriteString("- 如实汇报：只报告实际运行过的验证命令与真实输出结果（未运行请明确写“未运行”），禁止编造。\n")
	prompt.WriteString("- 阻塞直报：遇到卡点、环境缺失或需求歧义时，直接说明阻塞原因与已尝试方案，禁止假装完成。\n")
	prompt.WriteString("\n完成后请输出简洁的最终总结：1）改动文件与核心变更；2）实际执行的验证命令与真实结果；3）遗留风险或阻塞。")

	sub := &domainsubmission.Submission{
		SessionKey:           sessionKey,
		BindingID:            bindingID,
		WorkspaceID:          wsID,
		ChatID:               chatID,
		TriggerMessageID:     triggerMsgID,
		SourceMessageIDs:     nonEmptySlice(triggerMsgID),
		SourceRootMessageIDs: nonEmptySlice(triggerMsgID),
		InputText:            prompt.String(),
		Kind:                 "team_task",
		TeamTaskID:           req.TaskID,
		TeamChatID:           chatID,
		TeamRound:            req.Round,
		TeamSenderFrontendID: req.LeadFrontendID,
		TeamFreshSession:     req.FreshSession,
		Status:               domainsubmission.SubmissionStatusQueued.String(),
	}

	var (
		subID string
		enErr error
	)
	run := func() {
		subID, enErr = inputs.Submissions.EnqueueTeamSubmission(sub)
	}
	if inputs.SessionActors != nil {
		runSessionOnActor(inputs.SessionActors, sessionKey, run)
	} else {
		run()
	}
	if enErr != nil {
		return teamapp.WorkerTaskEnqueueResult{}, enErr
	}
	return teamapp.WorkerTaskEnqueueResult{
		SessionKey:      sessionKey,
		SubmissionID:    subID,
		AnchorMessageID: anchorMsgID,
	}, nil
}

func (s *TeamService) enqueueLeadCallback(_ context.Context, inputs TeamRegisterInputs, req teamapp.LeadCallbackRequest) error {
	if inputs.Submissions == nil {
		return fmt.Errorf("lead submission queue unavailable")
	}
	chatID := strings.TrimSpace(req.ChatID)
	sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+chatID)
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
		Kind:                 "team_callback",
		TeamTaskID:           req.TaskID,
		TeamChatID:           chatID,
		TeamRound:            req.Round,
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

// ObserveTurnCompleted implements turn.TeamObserver.
func (s *TeamService) ObserveTurnCompleted(sessionKey string, sub *domainsubmission.Submission, status string, flush applicationturn.TurnStreamFlushResult, autoRetrySuppressed bool) {
	if s == nil || s.hub == nil || sub == nil {
		return
	}
	if strings.TrimSpace(sub.Kind) != "team_task" || strings.TrimSpace(sub.TeamTaskID) == "" {
		return
	}
	chatID := strings.TrimSpace(sub.TeamChatID)
	if chatID == "" {
		chatID = strings.TrimSpace(sub.ChatID)
	}
	ctx := context.Background()
	if s.context != nil {
		if c := s.context(); c != nil {
			ctx = c
		}
	}
	s.hub.Service.ObserveTurnCompleted(ctx, teamapp.TurnCompletedInput{
		ChatID:              chatID,
		FrontendID:          s.frontendID,
		SessionKey:          strings.TrimSpace(sessionKey),
		TaskID:              strings.TrimSpace(sub.TeamTaskID),
		SubmissionID:        strings.TrimSpace(sub.ID),
		Round:               sub.TeamRound,
		Status:              strings.TrimSpace(status),
		FinalText:           flush.EffectiveFinalText(),
		LastError:           flush.LastError,
		AutoRetrySuppressed: autoRetrySuppressed,
	})
}

// PrepareTeamPrompt implements submission.Dependencies.PrepareTeamPrompt.
func (s *TeamService) PrepareTeamPrompt(sessionKey, threadID string, sub *domainsubmission.Submission) string {
	if s == nil || s.hub == nil || sub == nil {
		return ""
	}
	if strings.TrimSpace(sub.Kind) == "team_task" {
		return ""
	}
	chatID := strings.TrimSpace(sub.ChatID)
	if chatID == "" {
		_, _, chatID, _, _ = identity.ParseSessionKey(sessionKey)
	}
	if chatID == "" {
		return ""
	}
	backend := ""
	if s.backend != nil {
		backend = strings.TrimSpace(s.backend())
	}
	hasMCP := backend == "codex" || backend == "claude" || backend == "agy"
	return s.hub.Service.LeadPromptPrefix(chatID, s.frontendID, sessionKey, threadID, hasMCP)
}

func (s *TeamService) MarkSessionCompacted(sessionKey string) {
	if s == nil || s.hub == nil || s.hub.Service == nil {
		return
	}
	s.hub.Service.MarkSessionCompacted(sessionKey)
}

func (s *TeamService) HandleBotRemoved(ctx context.Context, chatID string) {
	if s == nil || s.hub == nil {
		return
	}
	if err := s.hub.Service.HandleBotRemoved(ctx, chatID, s.frontendID); err != nil {
		slog.Warn("team handle bot removed failed", "frontend_id", s.frontendID, "chat_id", chatID, "error", err)
	}
}

func (s *TeamService) AnnouncementSummary(chatID string) string {
	if s == nil || s.hub == nil {
		return ""
	}
	return s.hub.Service.AnnouncementSummary(chatID)
}

func (s *TeamService) RenderPageCard(sessionKey string) map[string]any {
	chatType, chatID := sessionChatInfo(s.state, sessionKey)
	if s == nil || s.hub == nil {
		return teamcmd.RenderTeamPageCard(sessionKey, chatType, chatID, nil, nil, "", nil)
	}
	snap, _ := s.hub.Service.GetSnapshot(chatID)
	candidates := s.hub.Registry.ListForChat(chatID)
	draft := s.draftFor(sessionKey)
	return teamcmd.RenderTeamPageCard(sessionKey, chatType, chatID, snap, candidates, draft.LeadID, draft.Workers)
}

func (s *TeamService) ObserveGroupMessageMentions(input feishu.GroupMessagePolicyInput) {
	if s == nil || s.hub == nil || s.hub.Mentions == nil || s.feishu == nil {
		return
	}
	s.hub.Mentions.ObserveMessage(input.MessageID, s.frontendID, currentBotOpenID(s.feishu), input.Mentions)
}

func (s *TeamService) CommandTeam(msg *feishu.InboundMessage, args []string) error {
	if msg == nil {
		return nil
	}
	sessionKey := identity.CanonicalSessionKey(s.frontendID, "feishu:chat:"+strings.TrimSpace(msg.ChatID))
	if strings.ToLower(strings.TrimSpace(msg.ChatType)) != "group" {
		return replyCardEffect(s.runner, s.frontendID, false, msg, s.RenderPageCard(sessionKey))
	}
	if s == nil || s.hub == nil {
		return fmt.Errorf("team hub unavailable")
	}
	chatID := strings.TrimSpace(msg.ChatID)
	ctx := context.Background()
	if s.context != nil && s.context() != nil {
		ctx = s.context()
	}

	if len(args) == 0 || strings.EqualFold(args[0], "status") {
		return replyCardEffect(s.runner, s.frontendID, false, msg, s.RenderPageCard(sessionKey))
	}
	mentions := messageMentions(msg)
	selfOpenID := ""
	if s.feishu != nil {
		selfOpenID = strings.TrimSpace(currentBotOpenID(s.feishu))
	}
	if s.hub.Mentions != nil {
		s.hub.Mentions.ObserveMessage(msg.MessageID, s.frontendID, selfOpenID, mentions)
	}
	resolveDeadline := func() time.Time {
		if s.hub.Mentions == nil {
			return time.Time{}
		}
		if wait := s.hub.Mentions.WaitTimeout(); wait > 0 {
			return time.Now().Add(wait)
		}
		return time.Time{}
	}
	resolveMention := func(slotIdx int, mention application.Mention, deadline time.Time) (teamapp.FrontendInfo, error) {
		return s.hub.Mentions.ResolveMention(ctx, s.hub.Registry, chatID, s.frontendID, msg.MessageID, slotIdx, mention, deadline)
	}

	verb := strings.ToLower(strings.TrimSpace(args[0]))
	switch verb {
	case "start":
		if len(mentions) < 2 {
			return fmt.Errorf("usage: /team start @Lead @Worker1 [@Worker2 ...]")
		}
		deadline := resolveDeadline()
		leadInfo, err := resolveMention(0, mentions[0], deadline)
		if err != nil {
			return err
		}
		workerIDs := make([]string, 0, len(mentions)-1)
		seen := map[string]bool{leadInfo.FrontendID: true}
		for i, m := range mentions[1:] {
			info, err := resolveMention(i+1, m, deadline)
			if err != nil {
				return err
			}
			if seen[info.FrontendID] {
				continue
			}
			seen[info.FrontendID] = true
			workerIDs = append(workerIDs, info.FrontendID)
		}
		if _, err := s.hub.Service.StartTeamByFrontendIDs(ctx, chatID, leadInfo.FrontendID, workerIDs); err != nil {
			return err
		}
		s.clearDraft(sessionKey)
	case "add":
		slotIdx, target, ok := targetTeamMention(mentions, selfOpenID)
		if !ok {
			return fmt.Errorf("usage: /team add @Bot [职责说明]")
		}
		info, err := resolveMention(slotIdx, target, resolveDeadline())
		if err != nil {
			return err
		}
		desc := joinNonMentionArgs(args[1:])
		if _, err := s.hub.Service.AddWorker(ctx, chatID, info.FrontendID, desc); err != nil {
			return err
		}
	case "remove":
		slotIdx, target, ok := targetTeamMention(mentions, selfOpenID)
		if !ok {
			return fmt.Errorf("usage: /team remove @Bot")
		}
		info, err := resolveMention(slotIdx, target, resolveDeadline())
		if err != nil {
			return err
		}
		if _, err := s.hub.Service.RemoveMember(ctx, chatID, info.FrontendID); err != nil {
			return err
		}
	case "role":
		slotIdx, target, ok := targetTeamMention(mentions, selfOpenID)
		if !ok {
			return fmt.Errorf("usage: /team role @Bot lead|worker [职责说明]")
		}
		rest := joinNonMentionSlice(args[1:])
		if len(rest) == 0 {
			return fmt.Errorf("usage: /team role @Bot lead|worker [职责说明]")
		}
		role, err := domainteam.ParseMemberRole(rest[0])
		if err != nil {
			return err
		}
		desc := strings.Join(rest[1:], " ")
		info, err := resolveMention(slotIdx, target, resolveDeadline())
		if err != nil {
			return err
		}
		if _, err := s.hub.Service.SetRole(ctx, chatID, info.FrontendID, role, desc); err != nil {
			return err
		}
	case "approval":
		if len(args) != 2 {
			return fmt.Errorf("usage: /team approval lead|human")
		}
		policy, err := domainteam.ParseApprovalPolicy(args[1])
		if err != nil {
			return err
		}
		if _, err := s.hub.Service.SetApprovalPolicy(chatID, policy); err != nil {
			return err
		}
	case "rounds":
		if len(args) != 2 {
			return fmt.Errorf("usage: /team rounds <1-10>")
		}
		n, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil {
			return fmt.Errorf("usage: /team rounds <1-10>")
		}
		if _, err := s.hub.Service.SetMaxRounds(chatID, n); err != nil {
			return err
		}
	case "pause":
		if _, err := s.hub.Service.Pause(chatID); err != nil {
			return err
		}
	case "resume":
		if _, err := s.hub.Service.Resume(ctx, chatID); err != nil {
			return err
		}
	case "disband":
		if _, err := s.hub.Service.Disband(ctx, chatID); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported /team subcommand %q", verb)
	}
	return replyCardEffect(s.runner, s.frontendID, false, msg, s.RenderPageCard(sessionKey))
}

// MCPTeamToolProvider adapts teamapp.Service to mcpbridge.TeamToolProvider.
type MCPTeamToolProvider struct {
	svc        *teamapp.Service
	frontendID string
	state      *teamStateAdapter
	backend    func() string
}

func (s *TeamService) MCPTools() mcpbridge.TeamToolProvider {
	if s == nil || s.hub == nil {
		return nil
	}
	return MCPTeamToolProvider{
		svc:        s.hub.Service,
		frontendID: s.frontendID,
		state:      s.state,
		backend:    s.backend,
	}
}

func (p MCPTeamToolProvider) chatIDForSession(sessionKey string) string {
	_, chatID := sessionChatInfo(p.state, sessionKey)
	return chatID
}

func (p MCPTeamToolProvider) ToolsForSession(sessionKey string) []mcpbridge.ToolDefinition {
	if p.svc == nil {
		return nil
	}
	trimmedKey := strings.TrimSpace(sessionKey)
	if trimmedKey == "" {
		// Codex performs a global startup tools/list without ?session_key=.
		// Expose team_* definitions so Codex Lead turns can call them; CallTool
		// still enforces active Lead membership per session.
		if p.backend == nil || !strings.EqualFold(strings.TrimSpace(p.backend()), "codex") {
			return nil
		}
	} else {
		chatID := p.chatIDForSession(trimmedKey)
		if chatID == "" || !p.svc.IsActiveLead(chatID, p.frontendID) {
			return nil
		}
	}
	return []mcpbridge.ToolDefinition{
		{
			Name:        "team_roster",
			Description: "List members of the current Feishu group Agent Team, their roles, backends, busy status, and workspace paths.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "team_dispatch",
			Description: "Asynchronously dispatch a new task or redispatch an existing task to a team worker. Returns immediately without waiting for completion.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":                  map[string]any{"type": "string", "description": "Target worker handle"},
					"title":               map[string]any{"type": "string", "description": "Short task title (required for new tasks)"},
					"instruction":         map[string]any{"type": "string", "description": "Detailed task instruction"},
					"acceptance_criteria": map[string]any{"type": "string", "description": "Optional acceptance criteria"},
					"task_id":             map[string]any{"type": "string", "description": "Existing task id to redispatch"},
					"expected_revision":   map[string]any{"type": "integer", "description": "Optional CAS revision"},
					"fresh_session":       map[string]any{"type": "boolean", "description": "Start worker on a fresh session"},
					"preapprove_scopes":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"to", "instruction"},
			},
		},
		{
			Name:        "team_status",
			Description: "Inspect status, rounds, and last result summary for one task or all tasks in the current team.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "team_complete",
			Description: "Mark a reviewed team task as completed.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":           map[string]any{"type": "string"},
					"expected_revision": map[string]any{"type": "integer"},
					"summary":           map[string]any{"type": "string"},
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "team_cancel",
			Description: "Cancel an active or pending team task and interrupt the worker if running.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string"},
					"reason":  map[string]any{"type": "string"},
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "team_approval_decide",
			Description: "Decide a pending Level 1 Worker approval or user-input request. Use allow_for_task for safe repeatable commands/edits within the task, or escalate when unsure.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id":   map[string]any{"type": "string"},
					"decision":     map[string]any{"type": "string", "enum": []string{"allow_once", "allow_for_task", "deny", "escalate"}},
					"rule_pattern": map[string]any{"type": "string"},
					"answers":      map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
					"reason":       map[string]any{"type": "string"},
				},
				"required": []string{"request_id", "decision"},
			},
		},
	}
}

func (p MCPTeamToolProvider) CallTool(ctx context.Context, sessionKey, toolName string, args map[string]any) (any, *mcpbridge.ToolError) {
	if p.svc == nil {
		return nil, &mcpbridge.ToolError{Code: "team_unavailable", Message: "team service unavailable"}
	}
	chatID := p.chatIDForSession(sessionKey)
	if chatID == "" {
		return nil, &mcpbridge.ToolError{Code: "chat_not_found", Message: "could not resolve chat id for team tool call"}
	}
	sourceMsgID := ""
	if p.state != nil && p.state.Session != nil {
		if sess := p.state.Session(sessionKey); sess != nil {
			if p.state.Submission != nil {
				conversation.EnsureActiveOperations(sess)
				for _, op := range sess.ActiveOperations {
					if subID := strings.TrimSpace(op.SubmissionID); subID != "" {
						if sub := p.state.Submission(subID); sub != nil {
							if trig := strings.TrimSpace(sub.TriggerMessageID); trig != "" {
								sourceMsgID = trig
								break
							}
						}
					}
				}
			}
			if sourceMsgID == "" {
				sourceMsgID = strings.TrimSpace(sess.RootMessageID)
			}
		}
	}
	raw, _ := json.Marshal(args)
	switch toolName {
	case "team_roster":
		res, err := p.svc.Roster(chatID, p.frontendID)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_error", Message: err.Error()}
		}
		return res, nil
	case "team_dispatch":
		var req teamapp.DispatchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &mcpbridge.ToolError{Code: "invalid_params", Message: err.Error()}
		}
		req.ChatID = chatID
		req.CallerFrontendID = p.frontendID
		if req.SourceTriggerMessageID == "" {
			req.SourceTriggerMessageID = sourceMsgID
		}
		res, err := p.svc.Dispatch(ctx, req)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_dispatch_failed", Message: err.Error()}
		}
		return res, nil
	case "team_status":
		var req struct {
			TaskID string `json:"task_id"`
		}
		_ = json.Unmarshal(raw, &req)
		res, err := p.svc.Status(chatID, p.frontendID, req.TaskID)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_error", Message: err.Error()}
		}
		return res, nil
	case "team_complete":
		var req struct {
			TaskID           string `json:"task_id"`
			ExpectedRevision uint64 `json:"expected_revision"`
			Summary          string `json:"summary"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &mcpbridge.ToolError{Code: "invalid_params", Message: err.Error()}
		}
		res, err := p.svc.Complete(ctx, chatID, p.frontendID, req.TaskID, req.ExpectedRevision, req.Summary)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_error", Message: err.Error()}
		}
		return res, nil
	case "team_cancel":
		var req struct {
			TaskID string `json:"task_id"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &mcpbridge.ToolError{Code: "invalid_params", Message: err.Error()}
		}
		res, err := p.svc.Cancel(ctx, chatID, p.frontendID, req.TaskID, req.Reason)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_error", Message: err.Error()}
		}
		return res, nil
	case "team_approval_decide":
		var req teamapp.ApprovalDecideRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &mcpbridge.ToolError{Code: "invalid_params", Message: err.Error()}
		}
		req.ChatID = chatID
		req.CallerFrontendID = p.frontendID
		res, err := p.svc.DecideApproval(ctx, req)
		if err != nil {
			return nil, &mcpbridge.ToolError{Code: "team_error", Message: err.Error()}
		}
		return res, nil
	default:
		return nil, &mcpbridge.ToolError{Code: "unknown_tool", Message: "unknown team tool"}
	}
}

func sessionChatInfo(state *teamStateAdapter, sessionKey string) (chatType, chatID string) {
	if state != nil && state.Session != nil {
		if sess := state.Session(sessionKey); sess != nil {
			chatType = strings.TrimSpace(sess.ChatType)
			chatID = strings.TrimSpace(sess.ChatID)
		}
	}
	if chatID == "" {
		_, parsedType, parsedID, _, _ := identity.ParseSessionKey(sessionKey)
		if chatType == "" {
			chatType = parsedType
		}
		chatID = strings.TrimSpace(parsedID)
	}
	return chatType, chatID
}

func joinNonMentionSlice(args []string) []string {
	var out []string
	for _, a := range args {
		a = strings.TrimSpace(a)
		if a == "" || strings.HasPrefix(a, "@") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func joinNonMentionArgs(args []string) string {
	return strings.Join(joinNonMentionSlice(args), " ")
}

func nonEmptySlice(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return []string{value}
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *TeamService) resolveLeadTriggerMessageID(sessionKey, sourceMsgID, fallbackMsgID string) string {
	leadRoot := ""
	if s != nil && s.state != nil && s.state.Session != nil {
		if sess := s.state.Session(sessionKey); sess != nil {
			leadRoot = strings.TrimSpace(sess.RootMessageID)
		}
	}
	return firstNonEmptyString(sourceMsgID, leadRoot, fallbackMsgID)
}

func messageMentions(msg *feishu.InboundMessage) []application.Mention {
	if msg == nil {
		return nil
	}
	if len(msg.Mentions) > 0 {
		out := make([]application.Mention, len(msg.Mentions))
		copy(out, msg.Mentions)
		return out
	}
	if len(msg.MentionedOpenIDs) == 0 {
		return nil
	}
	out := make([]application.Mention, 0, len(msg.MentionedOpenIDs))
	for _, id := range msg.MentionedOpenIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, application.Mention{OpenID: trimmed})
		}
	}
	return out
}

func targetTeamMention(mentions []application.Mention, selfOpenID string) (int, application.Mention, bool) {
	type indexedMention struct {
		idx     int
		mention application.Mention
	}
	cleaned := make([]indexedMention, 0, len(mentions))
	for i, m := range mentions {
		if strings.TrimSpace(m.OpenID) != "" {
			cleaned = append(cleaned, indexedMention{idx: i, mention: m})
		}
	}
	switch len(cleaned) {
	case 1:
		return cleaned[0].idx, cleaned[0].mention, true
	case 2:
		if strings.TrimSpace(selfOpenID) != "" && strings.TrimSpace(cleaned[0].mention.OpenID) == strings.TrimSpace(selfOpenID) {
			return cleaned[1].idx, cleaned[1].mention, true
		}
	}
	return 0, application.Mention{}, false
}

func TeamAnnouncementSummary(service *TeamService, chatID string) string {
	if service == nil {
		return ""
	}
	return service.AnnouncementSummary(chatID)
}

func EnsureTeamAnnouncementLine(lines []string, service *TeamService, chatID string) []string {
	if summary := strings.TrimSpace(TeamAnnouncementSummary(service, chatID)); summary != "" {
		return append(lines, groupAnnouncementField("Team", summary))
	}
	return lines
}

func NewTeamStateAdapter(repo interface {
	Session(string) *conversation.Session
	Submission(string) *domainsubmission.Submission
	Pending(string) *domaininteraction.PendingRequest
	PendingRequests() []*domaininteraction.PendingRequest
	AgentBinding(string) *domainrouting.AgentBinding
	AgentBindingsForChat(string, string) []*domainrouting.AgentBinding
}) *teamStateAdapter {
	return &teamStateAdapter{
		Session:         repo.Session,
		Submission:      repo.Submission,
		Pending:         repo.Pending,
		PendingRequests: repo.PendingRequests,
		AgentBinding:    repo.AgentBinding,
		BindingsForChat: repo.AgentBindingsForChat,
	}
}
