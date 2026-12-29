package team

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	domainteam "feidex/internal/domain/team"
)

type leadContextState struct {
	chatID        string
	threadID      string
	configVersion uint64
	needsInject   bool
}

// Service coordinates Agent Team lifecycle, task dispatch, verification packet
// assembly, and KV-cache friendly lead context injection.
type Service struct {
	repo     Repository
	registry FrontendRegistry
	git      GitEvidenceCollector
	tokens   ScopeTokenIssuer
	now      func() time.Time

	mu               sync.Mutex
	chatLocks        map[string]*sync.Mutex
	leadContext      map[string]leadContextState
	cliBin           string
	socketPath       string
	approvalMu       sync.Mutex
	pendingApprovals map[string]*pendingTeamApproval
	afterFunc        func(time.Duration, func()) *time.Timer
	overrideTimeout  time.Duration
}

// SetCLIConfig configures the binary path and Unix socket path printed in
// LeadPromptPrefix when a non-MCP backend acts as Lead.
func (s *Service) SetCLIConfig(binPath, socketPath string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cliBin = strings.TrimSpace(binPath)
	s.socketPath = strings.TrimSpace(socketPath)
	s.mu.Unlock()
}

func NewService(repo Repository, registry FrontendRegistry, git GitEvidenceCollector, tokens ScopeTokenIssuer) *Service {
	return &Service{
		repo:             repo,
		registry:         registry,
		git:              git,
		tokens:           tokens,
		now:              time.Now,
		chatLocks:        make(map[string]*sync.Mutex),
		leadContext:      make(map[string]leadContextState),
		pendingApprovals: make(map[string]*pendingTeamApproval),
		afterFunc:        time.AfterFunc,
	}
}

func (s *Service) chatMutex(chatID string) *sync.Mutex {
	key := strings.TrimSpace(chatID)
	s.mu.Lock()
	defer s.mu.Unlock()
	mu, ok := s.chatLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		s.chatLocks[key] = mu
	}
	return mu
}

func (s *Service) nowUnix() int64 {
	if s.now != nil {
		return s.now().Unix()
	}
	return time.Now().Unix()
}

func (s *Service) loadOrEmpty(chatID string) (*domainteam.ChatSnapshot, error) {
	if s.repo == nil {
		return &domainteam.ChatSnapshot{}, nil
	}
	snap, err := s.repo.Load(strings.TrimSpace(chatID))
	if err != nil {
		return nil, err
	}
	if snap == nil {
		snap = &domainteam.ChatSnapshot{}
	}
	return snap, nil
}

func (s *Service) saveSnapshot(chatID string, snap *domainteam.ChatSnapshot) error {
	if s.repo == nil {
		return nil
	}
	return s.repo.Save(strings.TrimSpace(chatID), snap)
}

func (s *Service) hydrateTeam(chatID string, tm *domainteam.Team) {
	if tm == nil || s.registry == nil {
		return
	}
	for i := range tm.Members {
		if info, ok := s.registry.LookupForChat(chatID, tm.Members[i].FrontendID); ok {
			tm.Members[i].Backend = strings.TrimSpace(info.Backend)
			if name := strings.TrimSpace(info.DisplayName); name != "" {
				tm.Members[i].DisplayName = name
			}
			if openID := strings.TrimSpace(info.BotOpenID); openID != "" {
				tm.Members[i].BotOpenID = openID
			}
			if wsID := strings.TrimSpace(info.WorkspaceID); wsID != "" {
				tm.Members[i].WorkspaceID = wsID
				tm.Members[i].WorkspaceCwd = strings.TrimSpace(info.WorkspaceCwd)
			}
		}
	}
}

func memberFromInfo(info FrontendInfo, role domainteam.MemberRole) (domainteam.Member, error) {
	if strings.TrimSpace(info.WorkspaceID) == "" {
		return domainteam.Member{}, fmt.Errorf("%w: %s", domainteam.ErrWorkspaceRequired, info.FrontendID)
	}
	preferred := info.Backend
	if strings.TrimSpace(preferred) == "" {
		preferred = info.DisplayName
	}
	if strings.TrimSpace(preferred) == "" {
		preferred = info.FrontendID
	}
	return domainteam.Member{
		FrontendID:   strings.TrimSpace(info.FrontendID),
		Handle:       preferred,
		BotOpenID:    strings.TrimSpace(info.BotOpenID),
		DisplayName:  strings.TrimSpace(info.DisplayName),
		Role:         role,
		WorkspaceID:  strings.TrimSpace(info.WorkspaceID),
		WorkspaceCwd: strings.TrimSpace(info.WorkspaceCwd),
		Backend:      strings.TrimSpace(info.Backend),
	}, nil
}

func (s *Service) StartTeamByOpenIDs(ctx context.Context, chatID, leadOpenID string, workerOpenIDs []string) (*domainteam.Team, error) {
	if s.registry == nil {
		return nil, fmt.Errorf("team frontend registry unavailable")
	}
	leadInfo, ok := s.registry.LookupByOpenID(chatID, leadOpenID)
	if !ok {
		return nil, fmt.Errorf("%w: lead open_id %s not found in local process", domainteam.ErrMemberNotFound, leadOpenID)
	}
	workerIDs := make([]string, 0, len(workerOpenIDs))
	seen := map[string]bool{leadInfo.FrontendID: true}
	for _, oid := range workerOpenIDs {
		oid = strings.TrimSpace(oid)
		if oid == "" {
			continue
		}
		info, ok := s.registry.LookupByOpenID(chatID, oid)
		if !ok {
			return nil, fmt.Errorf("%w: worker open_id %s not found in local process", domainteam.ErrMemberNotFound, oid)
		}
		if seen[info.FrontendID] {
			continue
		}
		seen[info.FrontendID] = true
		workerIDs = append(workerIDs, info.FrontendID)
	}
	return s.StartTeamByFrontendIDs(ctx, chatID, leadInfo.FrontendID, workerIDs)
}

func (s *Service) StartTeamByFrontendIDs(ctx context.Context, chatID, leadFrontendID string, workerFrontendIDs []string) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	if s.registry == nil {
		return nil, fmt.Errorf("team frontend registry unavailable")
	}
	leadInfo, ok := s.registry.LookupForChat(chatID, leadFrontendID)
	if !ok {
		return nil, fmt.Errorf("%w: lead %s", domainteam.ErrMemberNotFound, leadFrontendID)
	}
	leadMember, err := memberFromInfo(leadInfo, domainteam.RoleLead)
	if err != nil {
		return nil, err
	}
	workers := make([]domainteam.Member, 0, len(workerFrontendIDs))
	seen := map[string]bool{leadMember.FrontendID: true}
	for _, wid := range workerFrontendIDs {
		wid = strings.TrimSpace(wid)
		if wid == "" || seen[wid] {
			continue
		}
		seen[wid] = true
		info, ok := s.registry.LookupForChat(chatID, wid)
		if !ok {
			return nil, fmt.Errorf("%w: worker %s", domainteam.ErrMemberNotFound, wid)
		}
		member, err := memberFromInfo(info, domainteam.RoleWorker)
		if err != nil {
			return nil, err
		}
		workers = append(workers, member)
	}
	tm, err := domainteam.NewTeam(chatID, leadMember, workers, s.nowUnix())
	if err != nil {
		return nil, err
	}

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team != nil && snap.Team.NextTaskSeq > 0 {
		tm.NextTaskSeq = snap.Team.NextTaskSeq
	}
	if snap.Team != nil && snap.Team.ConfigVersion > 0 {
		tm.ConfigVersion = snap.Team.ConfigVersion + 1
	}
	snap.Team = tm
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(tm)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if err := s.registry.SetGroupPrimary(chatID, out.LeadFrontendID); err != nil {
		slog.Warn("team primary sync failed", "chat_id", chatID, "lead_frontend_id", out.LeadFrontendID, "error", err)
	}
	s.registry.RefreshLeadMCP(ctx, out.LeadFrontendID, chatID)
	s.registry.ScheduleAnnouncementRefresh(chatID)
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) AddWorker(ctx context.Context, chatID, frontendID, description string) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	if s.registry == nil {
		return nil, fmt.Errorf("team frontend registry unavailable")
	}
	info, ok := s.registry.LookupForChat(chatID, frontendID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", domainteam.ErrMemberNotFound, frontendID)
	}
	member, err := memberFromInfo(info, domainteam.RoleWorker)
	if err != nil {
		return nil, err
	}
	member.Description = strings.TrimSpace(description)

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	if _, err := snap.Team.AddWorker(member, s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	s.registry.ScheduleAnnouncementRefresh(chatID)
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) RemoveMember(ctx context.Context, chatID, frontendID string) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	frontendID = strings.TrimSpace(frontendID)
	now := s.nowUnix()

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	if _, err := snap.Team.RemoveMember(frontendID, now); err != nil {
		mu.Unlock()
		return nil, err
	}
	var toInterrupt []*domainteam.Task
	for _, task := range snap.Tasks {
		if task != nil && task.Status == domainteam.TaskRunning && strings.TrimSpace(task.AssigneeFrontendID) == frontendID {
			cp := domainteam.CloneTask(task)
			toInterrupt = append(toInterrupt, cp)
			_ = task.CancelByHuman("worker removed from team", now)
		}
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	if s.registry != nil {
		for _, task := range toInterrupt {
			s.CancelTaskApprovals(chatID, task.ID, "worker removed from team")
			_ = s.registry.CancelWorkerPendingApprovals(ctx, task.AssigneeFrontendID, chatID, task.ID)
			if err := s.registry.InterruptWorkerTask(ctx, task.AssigneeFrontendID, chatID, task.ID, task.WorkerSubmissionID); err != nil {
				slog.Warn("interrupt removed worker task failed", "chat_id", chatID, "task_id", task.ID, "error", err)
			}
		}
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	s.ResetLeadContext(chatID)
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) SetRole(ctx context.Context, chatID, frontendID string, role domainteam.MemberRole, description string) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	oldLead := snap.Team.LeadFrontendID
	if err := snap.Team.SetRole(frontendID, role, description, domainteam.HasRunningTasks(snap), s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if s.registry != nil {
		if out.LeadFrontendID != oldLead {
			if err := s.registry.SetGroupPrimary(chatID, out.LeadFrontendID); err != nil {
				slog.Warn("team primary sync after role change failed", "chat_id", chatID, "lead_frontend_id", out.LeadFrontendID, "error", err)
			}
			s.registry.RefreshLeadMCP(ctx, oldLead, chatID)
			s.registry.RefreshLeadMCP(ctx, out.LeadFrontendID, chatID)
		}
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) SetApprovalPolicy(chatID string, policy domainteam.ApprovalPolicy) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := snap.Team.SetApprovalPolicy(policy, s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if policy == domainteam.ApprovalPolicyHuman {
		s.EscalateChatApprovals(context.Background(), chatID, "审批策略已切换为人类审批")
	}
	if s.registry != nil {
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) SetMaxRounds(chatID string, n int) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := snap.Team.SetMaxRounds(n, s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if s.registry != nil {
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) Pause(chatID string) (*domainteam.Team, error) {
	return s.setTeamState(context.Background(), chatID, domainteam.TeamStatePaused)
}

func (s *Service) Resume(ctx context.Context, chatID string) (*domainteam.Team, error) {
	return s.setTeamState(ctx, chatID, domainteam.TeamStateActive)
}

func (s *Service) Disband(ctx context.Context, chatID string) (*domainteam.Team, error) {
	return s.setTeamState(ctx, chatID, domainteam.TeamStateDisbanded)
}

func (s *Service) setTeamState(ctx context.Context, chatID string, state domainteam.TeamState) (*domainteam.Team, error) {
	chatID = strings.TrimSpace(chatID)
	now := s.nowUnix()
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	switch state {
	case domainteam.TeamStatePaused:
		err = snap.Team.Pause(now)
	case domainteam.TeamStateActive:
		err = snap.Team.Resume(now)
	case domainteam.TeamStateDisbanded:
		err = snap.Team.Disband(now)
	}
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	var toInterrupt []*domainteam.Task
	if state == domainteam.TeamStateDisbanded {
		for _, task := range snap.Tasks {
			if task != nil && task.Status == domainteam.TaskRunning {
				toInterrupt = append(toInterrupt, domainteam.CloneTask(task))
				_ = task.CancelByHuman("team disbanded", now)
			}
		}
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTeam(snap.Team)
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if state == domainteam.TeamStatePaused || state == domainteam.TeamStateDisbanded {
		reason := "团队已暂停，已转交人类审批"
		if state == domainteam.TeamStateDisbanded {
			reason = "团队已解散，已转交人类审批"
		}
		s.EscalateChatApprovals(ctx, chatID, reason)
	}
	if s.registry != nil {
		for _, task := range toInterrupt {
			s.CancelTaskApprovals(chatID, task.ID, "team disbanded")
			_ = s.registry.CancelWorkerPendingApprovals(ctx, task.AssigneeFrontendID, chatID, task.ID)
			if err := s.registry.InterruptWorkerTask(ctx, task.AssigneeFrontendID, chatID, task.ID, task.WorkerSubmissionID); err != nil {
				slog.Warn("interrupt task on disband failed", "chat_id", chatID, "task_id", task.ID, "error", err)
			}
		}
		s.registry.RefreshLeadMCP(ctx, out.LeadFrontendID, chatID)
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	s.hydrateTeam(chatID, out)
	return out, nil
}

func (s *Service) ExtendTaskRounds(chatID, taskID string, delta int) (*domainteam.Task, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	defer mu.Unlock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		return nil, err
	}
	task := findTask(snap.Tasks, taskID)
	if task == nil {
		return nil, domainteam.ErrTaskNotFound
	}
	if err := task.ExtendMaxRounds(delta, s.nowUnix()); err != nil {
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		return nil, err
	}
	return domainteam.CloneTask(task), nil
}

func (s *Service) HandleBotRemoved(ctx context.Context, chatID, frontendID string) error {
	chatID = strings.TrimSpace(chatID)
	frontendID = strings.TrimSpace(frontendID)
	now := s.nowUnix()

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil
	}
	member, _, ok := snap.Team.MemberByFrontend(frontendID)
	if !ok {
		mu.Unlock()
		return nil
	}
	var toInterrupt []*domainteam.Task
	if member.Role == domainteam.RoleLead || snap.Team.LeadFrontendID == frontendID {
		_ = snap.Team.Pause(now)
	} else {
		_, _ = snap.Team.RemoveMember(frontendID, now)
		for _, task := range snap.Tasks {
			if task != nil && task.Status == domainteam.TaskRunning && strings.TrimSpace(task.AssigneeFrontendID) == frontendID {
				toInterrupt = append(toInterrupt, domainteam.CloneTask(task))
				_ = task.CancelByHuman("worker left group", now)
			}
		}
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return err
	}
	mu.Unlock()

	s.ResetLeadContext(chatID)
	if member.Role == domainteam.RoleLead {
		s.EscalateChatApprovals(ctx, chatID, "Lead 已离群，已转交人类审批")
	}
	if s.registry != nil {
		for _, task := range toInterrupt {
			s.CancelTaskApprovals(chatID, task.ID, "worker left group")
			_ = s.registry.CancelWorkerPendingApprovals(ctx, task.AssigneeFrontendID, chatID, task.ID)
			_ = s.registry.InterruptWorkerTask(ctx, task.AssigneeFrontendID, chatID, task.ID, task.WorkerSubmissionID)
		}
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	return nil
}

func (s *Service) GetSnapshot(chatID string) (*domainteam.ChatSnapshot, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	mu.Unlock()
	if err != nil {
		return nil, err
	}
	cp := domainteam.CloneSnapshot(snap)
	s.hydrateTeam(chatID, cp.Team)
	return cp, nil
}

func (s *Service) RecoverOnStartup(_ context.Context) error {
	if s.repo == nil {
		return nil
	}
	chatIDs, err := s.repo.ListChatIDs()
	if err != nil {
		return err
	}
	now := s.nowUnix()
	for _, chatID := range chatIDs {
		mu := s.chatMutex(chatID)
		mu.Lock()
		snap, err := s.loadOrEmpty(chatID)
		if err == nil && domainteam.RecoverRunningTasksOnRestart(snap, now) {
			if saveErr := s.saveSnapshot(chatID, snap); saveErr != nil {
				slog.Warn("save recovered team snapshot failed", "chat_id", chatID, "error", saveErr)
			}
		}
		mu.Unlock()
	}
	return nil
}

func (s *Service) AnnouncementSummary(chatID string) string {
	snap, err := s.GetSnapshot(chatID)
	if err != nil || snap == nil || snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		return ""
	}
	leadHandle := snap.Team.LeadFrontendID
	workers := make([]string, 0, len(snap.Team.Members))
	for _, m := range snap.Team.Members {
		if m.Role == domainteam.RoleLead {
			leadHandle = "@" + m.Handle
		} else {
			workers = append(workers, "@"+m.Handle)
		}
	}
	running := 0
	for _, t := range snap.Tasks {
		if t != nil && t.Status == domainteam.TaskRunning {
			running++
		}
	}
	return fmt.Sprintf("%s | Lead: %s | Workers: %s | Tasks: %d running",
		snap.Team.State, leadHandle, strings.Join(workers, ","), running)
}

func (s *Service) IsActiveLead(chatID, frontendID string) bool {
	snap, err := s.GetSnapshot(chatID)
	if err != nil || snap == nil || snap.Team == nil {
		return false
	}
	return snap.Team.State == domainteam.TeamStateActive && strings.TrimSpace(snap.Team.LeadFrontendID) == strings.TrimSpace(frontendID)
}

func (s *Service) Roster(chatID, callerFrontendID string) (RosterView, error) {
	snap, err := s.GetSnapshot(chatID)
	if err != nil {
		return RosterView{}, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		return RosterView{}, domainteam.ErrTeamNotFound
	}
	if _, _, ok := snap.Team.MemberByFrontend(callerFrontendID); !ok {
		return RosterView{}, domainteam.ErrMemberNotFound
	}
	leadCwd := ""
	if lead, _, ok := snap.Team.MemberByFrontend(snap.Team.LeadFrontendID); ok {
		leadCwd = normalizedCwd(lead.WorkspaceCwd)
	}
	members := make([]MemberView, 0, len(snap.Team.Members))
	for _, m := range snap.Team.Members {
		busy := false
		wsID := m.WorkspaceID
		wsCwd := m.WorkspaceCwd
		backend := m.Backend
		if s.registry != nil {
			if info, ok := s.registry.LookupForChat(chatID, m.FrontendID); ok {
				busy = info.Busy
				if strings.TrimSpace(info.WorkspaceID) != "" {
					wsID = info.WorkspaceID
					wsCwd = info.WorkspaceCwd
				}
				if strings.TrimSpace(info.Backend) != "" {
					backend = info.Backend
				}
			}
		}
		sameWS := leadCwd != "" && normalizedCwd(wsCwd) == leadCwd
		members = append(members, MemberView{
			FrontendID:          m.FrontendID,
			Handle:              m.Handle,
			DisplayName:         m.DisplayName,
			Role:                string(m.Role),
			Description:         m.Description,
			Backend:             backend,
			Busy:                busy,
			WorkspaceID:         wsID,
			WorkspaceCwd:        wsCwd,
			SameWorkspaceAsLead: sameWS,
		})
	}
	return RosterView{
		ChatID:         snap.Team.ChatID,
		TeamState:      string(snap.Team.State),
		ApprovalPolicy: string(snap.Team.ApprovalPolicy),
		MaxRounds:      snap.Team.MaxRounds,
		ConfigVersion:  snap.Team.ConfigVersion,
		Members:        members,
	}, nil
}

func (s *Service) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResponse, error) {
	chatID := strings.TrimSpace(req.ChatID)
	callerID := strings.TrimSpace(req.CallerFrontendID)
	if s.registry == nil {
		return DispatchResponse{}, fmt.Errorf("team frontend registry unavailable")
	}

	now := s.nowUnix()
	var (
		task         *domainteam.Task
		leadMember   domainteam.Member
		workerMember domainteam.Member
		roundLimit   bool
		baseHead     string
	)

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return DispatchResponse{}, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return DispatchResponse{}, domainteam.ErrTeamNotFound
	}
	if snap.Team.State != domainteam.TeamStateActive {
		mu.Unlock()
		return DispatchResponse{}, domainteam.ErrTeamNotActive
	}
	if strings.TrimSpace(snap.Team.LeadFrontendID) != callerID {
		mu.Unlock()
		return DispatchResponse{}, domainteam.ErrNotLead
	}
	leadMember, _, _ = snap.Team.MemberByFrontend(callerID)
	target, _, ok := snap.Team.MemberByHandle(req.To)
	if !ok {
		mu.Unlock()
		return DispatchResponse{}, fmt.Errorf("%w: %s", domainteam.ErrWorkerNotFound, req.To)
	}
	workerMember = target
	workerInfo, infoOK := s.registry.LookupForChat(chatID, workerMember.FrontendID)
	if !infoOK || strings.TrimSpace(workerInfo.WorkspaceID) == "" {
		mu.Unlock()
		return DispatchResponse{}, fmt.Errorf("%w: worker @%s", domainteam.ErrWorkspaceRequired, workerMember.Handle)
	}
	workerMember.WorkspaceID = strings.TrimSpace(workerInfo.WorkspaceID)
	workerMember.WorkspaceCwd = strings.TrimSpace(workerInfo.WorkspaceCwd)

	if s.git != nil && workerMember.WorkspaceCwd != "" {
		baseHead = s.git.HeadSHA(ctx, workerMember.WorkspaceCwd)
	}

	if taskID := strings.TrimSpace(req.TaskID); taskID != "" {
		existing := findTask(snap.Tasks, taskID)
		if existing == nil {
			mu.Unlock()
			return DispatchResponse{}, domainteam.ErrTaskNotFound
		}
		if err := existing.Redispatch(req.Instruction, req.AcceptanceCriteria, req.ExpectedRevision, req.FreshSession, req.PreapproveScopes, req.SourceTriggerMessageID, now); err != nil {
			if errors.Is(err, domainteam.ErrRoundLimitExceeded) {
				_ = s.saveSnapshot(chatID, snap)
				task = domainteam.CloneTask(existing)
				roundLimit = true
				mu.Unlock()
				if roundLimit {
					s.registry.NotifyRoundLimit(ctx, callerID, chatID, task)
				}
				return DispatchResponse{}, fmt.Errorf("%w: task %s 已连续 %d/%d 轮未完成并暂停等待人类介入（已发送飞书介入卡片）；请勿另起新 task_id 绕过限制，请向人类汇总卡点、已尝试方案与建议后停下来等待指示", domainteam.ErrRoundLimitExceeded, task.ID, task.Round, task.MaxRounds)
			}
			mu.Unlock()
			return DispatchResponse{}, err
		}
		existing.AssigneeFrontendID = workerMember.FrontendID
		if strings.TrimSpace(existing.BaseGitHead) == "" && baseHead != "" {
			existing.BaseGitHead = baseHead
		}
		task = existing
	} else {
		if src := strings.TrimSpace(req.SourceTriggerMessageID); src != "" {
			for _, existing := range snap.Tasks {
				if existing != nil && existing.Status == domainteam.TaskPausedRoundLimit && strings.TrimSpace(existing.SourceTriggerMessageID) == src {
					mu.Unlock()
					return DispatchResponse{}, fmt.Errorf("%w: task %s 已达轮次上限并暂停等待人类介入，禁止在同一请求内新建任务绕过上限，请先向人类汇报卡点等待指示", domainteam.ErrRoundLimitExceeded, existing.ID)
				}
			}
		}
		if err := domainteam.ValidateTaskDAG(snap.Tasks, "", req.BlockedBy); err != nil {
			mu.Unlock()
			return DispatchResponse{}, err
		}
		created, err := domainteam.NewTask(snap.Team, callerID, workerMember.FrontendID, req.Title, req.Instruction, req.AcceptanceCriteria, req.FreshSession, req.PreapproveScopes, req.BlockedBy, req.SourceTriggerMessageID, now)
		if err != nil {
			mu.Unlock()
			return DispatchResponse{}, err
		}
		created.BaseGitHead = baseHead
		snap.Tasks = append(snap.Tasks, created)
		task = created
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return DispatchResponse{}, err
	}
	dispatchTask := domainteam.CloneTask(task)
	mu.Unlock()

	res, enqueueErr := s.registry.EnqueueWorkerTask(ctx, WorkerTaskEnqueueRequest{
		ChatID:                 chatID,
		TaskID:                 dispatchTask.ID,
		Round:                  dispatchTask.Round,
		MaxRounds:              dispatchTask.MaxRounds,
		Title:                  dispatchTask.Title,
		Instruction:            dispatchTask.Instruction,
		AcceptanceCriteria:     dispatchTask.AcceptanceCriteria,
		FreshSession:           dispatchTask.FreshSession,
		LeadFrontendID:         leadMember.FrontendID,
		LeadHandle:             leadMember.Handle,
		WorkerFrontendID:       workerMember.FrontendID,
		WorkerHandle:           workerMember.Handle,
		SourceTriggerMessageID: dispatchTask.SourceTriggerMessageID,
	})

	mu.Lock()
	snap2, loadErr := s.loadOrEmpty(chatID)
	if loadErr == nil {
		if stored := findTask(snap2.Tasks, dispatchTask.ID); stored != nil {
			if enqueueErr != nil {
				stored.ApplyWorkerResult(domainteam.TaskResult{
					Status:    domainteam.TaskFailed,
					LastError: enqueueErr.Error(),
				}, s.nowUnix())
			} else {
				stored.WorkerSessionKey = strings.TrimSpace(res.SessionKey)
				stored.WorkerSubmissionID = strings.TrimSpace(res.SubmissionID)
				stored.WorkerAnchorMsgID = strings.TrimSpace(res.AnchorMessageID)
				stored.UpdatedAt = s.nowUnix()
			}
			_ = s.saveSnapshot(chatID, snap2)
			dispatchTask = domainteam.CloneTask(stored)
		}
	}
	mu.Unlock()

	s.registry.ScheduleAnnouncementRefresh(chatID)
	if enqueueErr != nil {
		return DispatchResponse{}, enqueueErr
	}
	return DispatchResponse{
		TaskID:    dispatchTask.ID,
		Revision:  dispatchTask.Revision,
		Round:     dispatchTask.Round,
		MaxRounds: dispatchTask.MaxRounds,
		Status:    string(dispatchTask.Status),
		Assignee:  workerMember.Handle,
	}, nil
}

func (s *Service) Status(chatID, callerFrontendID, taskID string) (StatusView, error) {
	snap, err := s.GetSnapshot(chatID)
	if err != nil {
		return StatusView{}, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		return StatusView{}, domainteam.ErrTeamNotFound
	}
	if _, _, ok := snap.Team.MemberByFrontend(callerFrontendID); !ok {
		return StatusView{}, domainteam.ErrMemberNotFound
	}
	view := StatusView{Team: snap.Team}
	if id := strings.TrimSpace(taskID); id != "" {
		task := findTask(snap.Tasks, id)
		if task == nil {
			return StatusView{}, domainteam.ErrTaskNotFound
		}
		view.Task = task
		var filtered []domainteam.ApprovalAuditEntry
		for _, entry := range snap.Audit {
			if strings.TrimSpace(entry.TaskID) == id {
				filtered = append(filtered, entry)
			}
		}
		if len(filtered) > 10 {
			filtered = filtered[len(filtered)-10:]
		}
		view.RecentAudit = filtered
		return view, nil
	}
	view.Tasks = snap.Tasks
	if len(snap.Audit) > 10 {
		view.RecentAudit = append([]domainteam.ApprovalAuditEntry(nil), snap.Audit[len(snap.Audit)-10:]...)
	} else if len(snap.Audit) > 0 {
		view.RecentAudit = append([]domainteam.ApprovalAuditEntry(nil), snap.Audit...)
	}
	return view, nil
}

func (s *Service) Complete(_ context.Context, chatID, callerFrontendID, taskID string, expectedRev uint64, summary string) (*domainteam.Task, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	if strings.TrimSpace(snap.Team.LeadFrontendID) != strings.TrimSpace(callerFrontendID) {
		mu.Unlock()
		return nil, domainteam.ErrNotLead
	}
	task := findTask(snap.Tasks, taskID)
	if task == nil {
		mu.Unlock()
		return nil, domainteam.ErrTaskNotFound
	}
	if err := task.Complete(expectedRev, summary, s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTask(task)
	mu.Unlock()

	if s.registry != nil {
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	return out, nil
}

func (s *Service) Cancel(ctx context.Context, chatID, callerFrontendID, taskID, reason string) (*domainteam.Task, error) {
	chatID = strings.TrimSpace(chatID)
	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		mu.Unlock()
		return nil, domainteam.ErrTeamNotFound
	}
	if strings.TrimSpace(snap.Team.LeadFrontendID) != strings.TrimSpace(callerFrontendID) {
		mu.Unlock()
		return nil, domainteam.ErrNotLead
	}
	task := findTask(snap.Tasks, taskID)
	if task == nil {
		mu.Unlock()
		return nil, domainteam.ErrTaskNotFound
	}
	wasRunning := task.Status == domainteam.TaskRunning
	workerID := task.AssigneeFrontendID
	subID := task.WorkerSubmissionID
	if err := task.CancelByLead(reason, s.nowUnix()); err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		return nil, err
	}
	out := domainteam.CloneTask(task)
	mu.Unlock()

	if s.registry != nil {
		if wasRunning {
			s.CancelTaskApprovals(chatID, out.ID, "task cancelled by lead")
			_ = s.registry.CancelWorkerPendingApprovals(ctx, workerID, chatID, out.ID)
			if err := s.registry.InterruptWorkerTask(ctx, workerID, chatID, out.ID, subID); err != nil {
				slog.Warn("interrupt worker task on cancel failed", "chat_id", chatID, "task_id", out.ID, "error", err)
			}
		}
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	return out, nil
}

func (s *Service) ObserveTurnCompleted(ctx context.Context, input TurnCompletedInput) {
	if strings.TrimSpace(input.TaskID) == "" || input.AutoRetrySuppressed {
		return
	}
	chatID := strings.TrimSpace(input.ChatID)
	if chatID == "" {
		return
	}
	now := input.NowUnix
	if now <= 0 {
		now = s.nowUnix()
	}

	mu := s.chatMutex(chatID)
	mu.Lock()
	snap, err := s.loadOrEmpty(chatID)
	if err != nil || snap.Team == nil {
		mu.Unlock()
		return
	}
	task := findTask(snap.Tasks, input.TaskID)
	if task == nil || task.Status.IsTerminal() {
		mu.Unlock()
		return
	}
	// Stale turn callback from an older round.
	if input.Round > 0 && task.Round != input.Round {
		mu.Unlock()
		return
	}
	leadID := snap.Team.LeadFrontendID
	leadMember, _, _ := snap.Team.MemberByFrontend(leadID)
	workerMember, _, _ := snap.Team.MemberByFrontend(input.FrontendID)
	baseHead := task.BaseGitHead
	round := task.Round
	startedAt := task.UpdatedAt
	if n := len(task.History); n > 0 && task.History[n-1].Round == round && task.History[n-1].StartedAt > 0 {
		startedAt = task.History[n-1].StartedAt
	}
	mu.Unlock()

	if strings.EqualFold(strings.TrimSpace(input.Status), "interrupted") {
		s.CancelTaskApprovals(chatID, input.TaskID, "turn interrupted")
		mu.Lock()
		snap, err = s.loadOrEmpty(chatID)
		if err == nil {
			if stored := findTask(snap.Tasks, input.TaskID); stored != nil && !stored.Status.IsTerminal() {
				_ = stored.CancelByHuman("interrupted by human /stop", now)
				_ = s.saveSnapshot(chatID, snap)
			}
		}
		mu.Unlock()
		if s.registry != nil {
			s.registry.ScheduleAnnouncementRefresh(chatID)
		}
		return
	}

	workerCwd := workerMember.WorkspaceCwd
	leadCwd := leadMember.WorkspaceCwd
	workerBackend := workerMember.Backend
	if s.registry != nil {
		if info, ok := s.registry.LookupForChat(chatID, input.FrontendID); ok {
			if strings.TrimSpace(info.WorkspaceCwd) != "" {
				workerCwd = info.WorkspaceCwd
			}
			if strings.TrimSpace(info.Backend) != "" {
				workerBackend = info.Backend
			}
		}
		if info, ok := s.registry.LookupForChat(chatID, leadID); ok && strings.TrimSpace(info.WorkspaceCwd) != "" {
			leadCwd = info.WorkspaceCwd
		}
	}

	fullText := strings.TrimSpace(input.FinalText)
	fullOutputPath := ""
	if s.repo != nil && fullText != "" {
		if savedPath, saveErr := s.repo.SaveFullOutput(chatID, input.TaskID, round, fullText); saveErr == nil {
			fullOutputPath = savedPath
		}
	}
	summary, truncated := truncateRunes(fullText, domainteam.MaxTaskSummaryRunes)
	sameWS := normalizedCwd(leadCwd) != "" && normalizedCwd(leadCwd) == normalizedCwd(workerCwd)
	var diff GitDiffSummary
	if sameWS && s.git != nil {
		diff = s.git.DiffSummary(ctx, workerCwd, baseHead)
	}
	resultStatus := domainteam.TaskCompleted
	if strings.EqualFold(strings.TrimSpace(input.Status), "failed") {
		resultStatus = domainteam.TaskFailed
	}
	duration := now - startedAt
	if duration < 0 {
		duration = 0
	}
	result := domainteam.TaskResult{
		Round:          round,
		Status:         resultStatus,
		DurationSec:    duration,
		Summary:        summary,
		FullOutputPath: fullOutputPath,
		SameWorkspace:  sameWS,
		GitStatusShort: diff.StatusShort,
		GitDiffStat:    diff.DiffStat,
		LastError:      strings.TrimSpace(input.LastError),
	}

	mu.Lock()
	snap, err = s.loadOrEmpty(chatID)
	if err != nil {
		mu.Unlock()
		return
	}
	task = findTask(snap.Tasks, input.TaskID)
	if task == nil || task.Status.IsTerminal() {
		mu.Unlock()
		return
	}
	task.ApplyWorkerResult(result, now)
	if resultStatus == domainteam.TaskFailed && task.Round >= task.MaxRounds {
		reason := strings.TrimSpace(result.LastError)
		if reason == "" {
			reason = fmt.Sprintf("Worker 连续 %d 轮执行失败", task.Round)
		}
		task.PauseForRoundLimit(reason, now)
	}
	if err := s.saveSnapshot(chatID, snap); err != nil {
		mu.Unlock()
		slog.Warn("save team worker result failed", "chat_id", chatID, "task_id", input.TaskID, "error", err)
		return
	}
	callbackTask := domainteam.CloneTask(task)
	teamActive := snap.Team != nil && snap.Team.State == domainteam.TeamStateActive
	mu.Unlock()

	s.CancelTaskApprovals(chatID, input.TaskID, "turn completed")
	if s.registry != nil {
		s.registry.ScheduleAnnouncementRefresh(chatID)
	}
	if !teamActive || s.registry == nil {
		return
	}
	if callbackTask.Status == domainteam.TaskPausedRoundLimit {
		s.registry.NotifyRoundLimit(ctx, leadID, chatID, callbackTask)
	}
	packet := formatVerificationPacket(callbackTask, workerMember.Handle, workerBackend, workerCwd, result, diff, truncated)
	if err := s.registry.EnqueueLeadCallback(ctx, LeadCallbackRequest{
		ChatID:                   chatID,
		TaskID:                   callbackTask.ID,
		Round:                    callbackTask.Round,
		LeadFrontendID:           leadID,
		WorkerHandle:             workerMember.Handle,
		PacketText:               packet,
		SourceTriggerMessageID:   callbackTask.SourceTriggerMessageID,
		FallbackTriggerMessageID: callbackTask.WorkerAnchorMsgID,
	}); err != nil {
		slog.Warn("enqueue lead verification callback failed", "chat_id", chatID, "task_id", callbackTask.ID, "error", err)
	}
}

func (s *Service) LeadPromptPrefix(chatID, frontendID, sessionKey, threadID string, hasMCP bool) string {
	chatID = strings.TrimSpace(chatID)
	frontendID = strings.TrimSpace(frontendID)
	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)
	if chatID == "" || frontendID == "" || sessionKey == "" {
		return ""
	}
	snap, err := s.GetSnapshot(chatID)
	if err != nil || snap == nil || snap.Team == nil || snap.Team.State != domainteam.TeamStateActive {
		return ""
	}
	if strings.TrimSpace(snap.Team.LeadFrontendID) != frontendID {
		return ""
	}

	s.mu.Lock()
	prev, exists := s.leadContext[sessionKey]
	shouldInject := !exists || prev.needsInject || prev.configVersion != snap.Team.ConfigVersion || (threadID != "" && prev.threadID != threadID) || (prev.threadID == "" && threadID == "")
	if !shouldInject {
		s.mu.Unlock()
		return ""
	}
	s.leadContext[sessionKey] = leadContextState{
		chatID:        chatID,
		threadID:      threadID,
		configVersion: snap.Team.ConfigVersion,
		needsInject:   false,
	}
	s.mu.Unlock()

	leadCwd := ""
	if lead, _, ok := snap.Team.MemberByFrontend(frontendID); ok {
		leadCwd = normalizedCwd(lead.WorkspaceCwd)
	}
	var lines []string
	lines = append(lines, "<feidex-team-context>")
	lines = append(lines, fmt.Sprintf("你是本飞书群团队的 Lead（config_version=%d, approval_policy=%s, max_rounds=%d）。", snap.Team.ConfigVersion, snap.Team.ApprovalPolicy, snap.Team.MaxRounds))
	lines = append(lines, "队友名单:")
	for _, m := range snap.Team.Members {
		if m.FrontendID == frontendID {
			continue
		}
		sameWS := leadCwd != "" && normalizedCwd(m.WorkspaceCwd) == leadCwd
		desc := ""
		if strings.TrimSpace(m.Description) != "" {
			desc = " — " + strings.TrimSpace(m.Description)
		}
		lines = append(lines, fmt.Sprintf("- @%s (role=%s, backend=%s, same_workspace=%t)%s", m.Handle, m.Role, m.Backend, sameWS, desc))
	}
	lines = append(lines, "协作准则:")
	lines = append(lines, "- 简单问答与纯讨论直接回复人类，不要派单。")
	lines = append(lines, "- 大面积仓库检索、代码实现、测试编译修补循环优先委派给 Worker；陌生大需求可先派只读调研再派修改。")
	lines = append(lines, "- 严禁信任 Worker 自述：Worker 可能幻觉、偷懒、漏测、删弱测试或改动范围外文件；凡涉及代码或文件改动，必须基于真实 diff 与可复核的验证证据逐条核对验收标准后，才可调用 team_complete。")
	lines = append(lines, "- 验收发现不达标、证据不足或偏离需求时，直接指出具体文件/问题调用 team_dispatch(task_id=...) 打回返工；不要放水通过。")
	lines = append(lines, "- 同一个任务到达轮次上限（默认 3 轮）仍未完成时，说明 Worker 可能已陷入死循环：严禁新建 task_id 绕过限制，必须停下来向人类汇总卡点、已尝试方案与介入建议。")
	lines = append(lines, "- 派单为异步：调用派单工具后会立即返回，请简短告知人类已派单并结束本轮等待自动回推。")
	lines = append(lines, "- 收到 Worker 待审批请求时优先调用 team_approval_decide；可安全复用的同类命令/编辑请用 allow_for_task，红线或不确定时用 escalate。")
	if hasMCP {
		lines = append(lines, "可用 MCP 工具: team_roster, team_dispatch, team_status, team_complete, team_cancel, team_approval_decide。")
	} else {
		token := s.IssueScopeToken(chatID, frontendID, sessionKey)
		s.mu.Lock()
		cliBin := s.cliBin
		socketPath := s.socketPath
		s.mu.Unlock()
		if cliBin == "" {
			cliBin = "feidex"
		}
		if socketPath != "" {
			lines = append(lines, fmt.Sprintf("可用 CLI 工具: %s team --socket %s --scope %s <roster|dispatch|status|complete|cancel|approval decide> ...", cliBin, socketPath, token))
		} else {
			lines = append(lines, fmt.Sprintf("可用 CLI 工具: %s team --scope %s <roster|dispatch|status|complete|cancel|approval decide> ...", cliBin, token))
		}
	}
	lines = append(lines, "</feidex-team-context>")
	return strings.Join(lines, "\n")
}

func (s *Service) MarkSessionCompacted(sessionKey string) {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return
	}
	s.mu.Lock()
	if st, ok := s.leadContext[key]; ok {
		st.needsInject = true
		s.leadContext[key] = st
	}
	s.mu.Unlock()
}

func (s *Service) ResetLeadContext(chatID string) {
	chatID = strings.TrimSpace(chatID)
	s.mu.Lock()
	for key, st := range s.leadContext {
		if st.chatID == chatID {
			delete(s.leadContext, key)
		}
	}
	s.mu.Unlock()
}

func (s *Service) IssueScopeToken(chatID, frontendID, sessionKey string) string {
	if s.tokens == nil {
		return ""
	}
	return s.tokens.Issue(ScopeClaims{
		ChatID:     strings.TrimSpace(chatID),
		FrontendID: strings.TrimSpace(frontendID),
		SessionKey: strings.TrimSpace(sessionKey),
	})
}

func (s *Service) ResolveScopeToken(token string) (ScopeClaims, bool) {
	if s.tokens == nil {
		return ScopeClaims{}, false
	}
	return s.tokens.Resolve(token)
}

func formatVerificationPacket(task *domainteam.Task, workerHandle, workerBackend, workerCwd string, res domainteam.TaskResult, diff GitDiffSummary, truncated bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Feidex Team · 任务回调]\n")
	fmt.Fprintf(&b, "Task: %s (round %d/%d) | Worker: @%s (%s) | Status: %s | Duration: %s\n",
		task.ID, task.Round, task.MaxRounds, workerHandle, workerBackend, res.Status, formatDuration(res.DurationSec))
	if title := strings.TrimSpace(task.Title); title != "" {
		fmt.Fprintf(&b, "Title: %s\n", title)
	}
	if strings.TrimSpace(workerCwd) != "" {
		fmt.Fprintf(&b, "Workspace: %s (same_workspace=%t)\n", workerCwd, res.SameWorkspace)
	}
	if acc := strings.TrimSpace(task.AcceptanceCriteria); acc != "" {
		b.WriteString("\n## 验收标准（派单时约定，须逐条核对）\n")
		b.WriteString(acc + "\n")
	} else if len(task.History) > 0 && strings.TrimSpace(task.History[0].Instruction) != "" {
		origGoal, _ := truncateRunes(strings.TrimSpace(task.History[0].Instruction), 600)
		b.WriteString("\n## 原始任务目标\n")
		b.WriteString(origGoal + "\n")
	}
	if res.SameWorkspace {
		b.WriteString("\n## Git Status / Diff Stat (Feidex 本地采集)\n")
		if !diff.IsGit {
			b.WriteString("(not a git repository)\n")
		} else {
			if strings.TrimSpace(res.GitStatusShort) == "" && strings.TrimSpace(res.GitDiffStat) == "" {
				b.WriteString("(no working tree changes)\n")
			} else {
				if strings.TrimSpace(res.GitStatusShort) != "" {
					b.WriteString(strings.TrimSpace(res.GitStatusShort) + "\n")
				}
				if strings.TrimSpace(res.GitDiffStat) != "" {
					b.WriteString(strings.TrimSpace(res.GitDiffStat) + "\n")
				}
			}
			b.WriteString("\n## 实际代码 Diff（Feidex 本地采集，以此为准而非 Worker 自述）\n")
			if strings.TrimSpace(diff.InlineDiff) != "" {
				b.WriteString("```diff\n")
				b.WriteString(diff.InlineDiff)
				if !strings.HasSuffix(diff.InlineDiff, "\n") {
					b.WriteByte('\n')
				}
				b.WriteString("```\n")
				if diff.DiffTruncated {
					cmd := "git diff -- <file>"
					if base := strings.TrimSpace(task.BaseGitHead); base != "" {
						cmd = fmt.Sprintf("git diff %s -- <file>", base)
					}
					fmt.Fprintf(&b, "（Diff 共 %d 行，已按上限截断；请对未展示的关键文件执行 `%s` 核对）\n", diff.DiffTotalLines, cmd)
				}
			} else {
				b.WriteString("(no tracked/untracked text diff)\n")
			}
		}
	}
	if res.LastError != "" {
		fmt.Fprintf(&b, "\n## 错误信息\n%s\n", res.LastError)
	}
	b.WriteString("\n## Worker 最终汇报")
	if truncated && res.FullOutputPath != "" {
		fmt.Fprintf(&b, "（超 %d 字符已截断，完整原文见 %s）", domainteam.MaxTaskSummaryRunes, res.FullOutputPath)
	}
	b.WriteString("\n")
	if strings.TrimSpace(res.Summary) == "" {
		b.WriteString("(无最终文本输出)\n")
	} else {
		b.WriteString(strings.TrimSpace(res.Summary) + "\n")
	}
	b.WriteString("\n⚠️ 验收铁律：严禁轻信 Worker 自述！请逐条核对上方「验收标准」与「实际代码 Diff」，重点检查是否漏实现、删弱测试断言、伪造输出或改动范围外文件；如测试证据不足，请亲自运行关键验证命令。\n")
	switch {
	case task.Status == domainteam.TaskPausedRoundLimit:
		fmt.Fprintf(&b, "- 任务 %s 已连续 %d/%d 轮未完成并暂停等待人类介入（已发送飞书介入卡片）。\n", task.ID, task.Round, task.MaxRounds)
		b.WriteString("- 严禁再次派单或新建 task_id 绕过限制；请立即向人类汇总各轮卡点、已尝试方案与介入建议，然后停下来等待指示。")
	case task.Round >= task.MaxRounds:
		fmt.Fprintf(&b, "⚠️ 本轮为最后 1 轮（%d/%d）：\n", task.Round, task.MaxRounds)
		fmt.Fprintf(&b, "- 验收通过：调用 team_complete(task_id=%q) 并向人类输出简洁最终总结；\n", task.ID)
		fmt.Fprintf(&b, "- 仍未达标：调用 team_dispatch(task_id=%q, instruction=\"具体卡点...\") 以暂停并发送人类介入卡片（不要新建 task_id），随后向人类汇总各轮卡点、已尝试方案与介入建议，停下来等待人类指示。", task.ID)
	default:
		fmt.Fprintf(&b, "- 验收通过：调用 team_complete(task_id=%q) 并向人类输出简洁最终总结；\n", task.ID)
		fmt.Fprintf(&b, "- 仍未达标：调用 team_dispatch(task_id=%q, instruction=\"具体文件与修改点...\") 打回续改（Worker 保留原上下文），然后结束本轮等待。", task.ID)
	}
	return b.String()
}

func formatDuration(sec int64) string {
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%ds", sec/60, sec%60)
}

func truncateRunes(text string, limit int) (string, bool) {
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text, false
	}
	runes := []rune(text)
	return string(runes[:limit]) + "\n...(truncated)", true
}

func normalizedCwd(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	return filepath.Clean(cwd)
}

func findTask(tasks []*domainteam.Task, id string) *domainteam.Task {
	id = strings.TrimSpace(id)
	for _, task := range tasks {
		if task != nil && strings.TrimSpace(task.ID) == id {
			return task
		}
	}
	return nil
}
