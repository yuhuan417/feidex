// Package agyruntime owns the frontend-scoped Antigravity (AGY) ACP stdio
// connection, session/turn lifecycle, mid-turn steer handoff, ask_question
// pause/resume, and bidirectional permission approval requests.
package agyruntime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/agycli"
	"feidex/internal/agyrpc"
	"feidex/internal/config"
	domainmodelconfig "feidex/internal/domain/modelconfig"
	domainsubmission "feidex/internal/domain/submission"
	domainturn "feidex/internal/domain/turn"
	"feidex/internal/filetype"
	appruntime "feidex/internal/runtime"
)

const defaultRPCTimeout = 30 * time.Second

type LifecycleDeps struct {
	BindAGYSessionThread  func(sessionKey, turnID, threadID string)
	FinishTurn            func(threadID, turnID, status string)
	FinishSteerSubmission func(submissionID, status string)
	FailAGYSessionWork    func(sessionKey, threadID string, err error)
}

type TurnStreamPort interface {
	NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem)
	RecordTurnError(threadID, turnID, message string)
	CompleteTurnItem(ctx context.Context, threadID, turnID string, item turnitem.ProtocolItem)
}

type UsageDeps struct {
	RecordThreadUsage func(threadID string, usage domainturn.ClaudeThreadUsage)
}

type InteractiveDeps struct {
	DeliverApproval     func(ctx context.Context, sessionKey, threadID, turnID, requestID string, req agyrpc.PermissionRequestParams)
	DeliverUserQuestion func(ctx context.Context, sessionKey, threadID, turnID, requestID string, req agyrpc.AskQuestionInput)
	ResolveInteraction  func(requestID, sessionKey, threadID, source, outcome string)
}

type SessionDeps struct {
	ResolveDesiredModel      func(sessionKey string) domainmodelconfig.Snapshot
	ResolveDesiredPermission func(sessionKey string) string
	AcknowledgeModelConfig   func(sessionKey string, snap domainmodelconfig.Snapshot, applyErr string)
	LookupSubmission         func(submissionID string) *domainsubmission.Submission
	PrepareMCPServers        func(sessionKey string) []any
}

type Deps struct {
	Context       func() context.Context
	Cfg           config.AGYConfig
	Lifecycle     LifecycleDeps
	TurnStream    TurnStreamPort
	Usage         UsageDeps
	Interactive   InteractiveDeps
	Session       SessionDeps
	AsyncRunner   func(func())
	ClientFactory func(context.Context, agyrpc.ClientOptions) (*agyrpc.Client, error)
	// QuotaRunner executes `agy usage --json`; nil uses the real CLI.
	QuotaRunner agycli.Runner
}

type pendingPermission struct {
	requestID  string
	sessionKey string
	sessionID  string
	options    []agyrpc.PermissionOption
	decisionCh chan agyrpc.PermissionResponse
	once       sync.Once
}

func (p *pendingPermission) resolve(resp agyrpc.PermissionResponse) {
	p.once.Do(func() {
		p.decisionCh <- resp
	})
}

type pendingAskQuestion struct {
	requestID  string
	toolCallID string
	sessionKey string
	sessionID  string
	turnID     string
	input      agyrpc.AskQuestionInput
}

type historyCollector struct {
	messages []appruntime.AGYHistoryMessage
	title    string
	used     int64
	size     int64
}

type sessionState struct {
	SessionKey  string
	SessionID   string
	WorkspaceID string
	CWD         string

	ActiveTurnID      string
	InFlightPromptSeq uint64
	SteerSubIDs       []string
	PendingModelSnap  domainmodelconfig.Snapshot

	AssistantItemID string
	AssistantText   strings.Builder
	ThoughtItemID   string
	ThoughtText     strings.Builder
	ToolStarted     map[string]bool
	ToolCalls       map[string]agyrpc.SessionUpdate

	CurrentModel      string
	CurrentEffort     string
	CurrentMode       string
	PrePlanMode       string
	Title             string
	UsageUsed         int64
	UsageSize         int64
	TierName          string
	AvailableCommands []agyrpc.AvailableCommand

	PendingAsk *pendingAskQuestion
	CancelFunc context.CancelFunc
}

type Service struct {
	deps Deps

	mu              sync.Mutex
	cfg             config.AGYConfig
	client          *agyrpc.Client
	status          appruntime.AGYStatus
	catalog         appruntime.AGYModelCatalog
	cachedCommands  []agyrpc.AvailableCommand
	sessionsByKey   map[string]*sessionState
	sessionKeyByID  map[string]string
	replaySuppress  map[string]bool
	replayCollector map[string]*historyCollector
	pendingPerms    map[string]*pendingPermission
	pendingAsks     map[string]*pendingAskQuestion
	closed          bool

	quota        quotaState
	quotaTimeout time.Duration

	seqCounter atomic.Uint64
}

func NewService(deps Deps) *Service {
	cmd := strings.TrimSpace(deps.Cfg.Command)
	if cmd == "" {
		cmd = "agy"
	}
	service := &Service{
		deps: deps,
		cfg:  deps.Cfg,
		status: appruntime.AGYStatus{
			Command:         cmd,
			SkipPermissions: deps.Cfg.SkipPermissions(),
			Sandbox:         deps.Cfg.Sandbox,
		},
		sessionsByKey:   make(map[string]*sessionState),
		sessionKeyByID:  make(map[string]string),
		replaySuppress:  make(map[string]bool),
		replayCollector: make(map[string]*historyCollector),
		pendingPerms:    make(map[string]*pendingPermission),
		pendingAsks:     make(map[string]*pendingAskQuestion),
		quotaTimeout:    defaultAGYQuotaTimeout,
	}
	service.quota.ttl = defaultAGYQuotaTTL
	service.quota.errTTL = defaultAGYQuotaErrorTTL
	return service
}

func (s *Service) baseCtx() context.Context {
	if s.deps.Context != nil {
		if ctx := s.deps.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func (s *Service) runAsync(fn func()) {
	if s.deps.AsyncRunner != nil {
		s.deps.AsyncRunner(fn)
		return
	}
	go fn()
}

func (s *Service) Status() appruntime.AGYStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Service) UpdateConfig(cfg config.AGYConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	cmd := strings.TrimSpace(cfg.Command)
	if cmd == "" {
		cmd = "agy"
	}
	s.status.Command = cmd
	s.status.SkipPermissions = cfg.SkipPermissions()
	s.status.Sandbox = cfg.Sandbox
}

func (s *Service) ensureClient(ctx context.Context) (*agyrpc.Client, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("agy runtime closed")
	}
	if s.client != nil {
		client := s.client
		s.mu.Unlock()
		return client, nil
	}
	cfg := s.cfg
	factory := s.deps.ClientFactory
	s.mu.Unlock()

	if ctx == nil {
		ctx = s.baseCtx()
	}
	client, err := s.startClient(ctx, cfg, factory)
	if err != nil {
		s.mu.Lock()
		s.status.Connected = false
		s.status.LastError = err.Error()
		s.mu.Unlock()
		return nil, err
	}

	initInfo := client.InitInfo()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = client.Close()
		return nil, errors.New("agy runtime closed")
	}
	if s.client != nil {
		existing := s.client
		s.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	s.client = client
	s.status.Connected = true
	s.status.AgentName = strings.TrimSpace(initInfo.AgentInfo.Name)
	s.status.AgentVersion = strings.TrimSpace(initInfo.AgentInfo.Version)
	s.status.PID = client.PID()
	s.status.LastError = ""
	s.mu.Unlock()
	return client, nil
}

func (s *Service) clientOptions(cfg config.AGYConfig, onDisconnect func(error)) agyrpc.ClientOptions {
	if onDisconnect == nil {
		onDisconnect = s.handleTransportFailure
	}
	return agyrpc.ClientOptions{
		Command:                    cfg.Command,
		Args:                       cfg.Args,
		DangerouslySkipPermissions: cfg.SkipPermissions(),
		Sandbox:                    cfg.Sandbox,
		ProcessPerSession:          cfg.ProcessPerSession,
		Agent:                      cfg.Agent,
		ClientName:                 "feidex",
		OnSessionUpdate:            s.handleSessionUpdate,
		OnPermissionRequest:        s.handlePermissionRequest,
		OnDisconnect:               onDisconnect,
	}
}

func (s *Service) startClient(ctx context.Context, cfg config.AGYConfig, factory func(context.Context, agyrpc.ClientOptions) (*agyrpc.Client, error)) (*agyrpc.Client, error) {
	startCtx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	defer cancel()
	var created atomic.Pointer[agyrpc.Client]
	opts := s.clientOptions(cfg, func(err error) {
		c := created.Load()
		if c == nil {
			return
		}
		s.handleTransportFailureFor(c, err)
	})
	var (
		client *agyrpc.Client
		err    error
	)
	if factory != nil {
		client, err = factory(startCtx, opts)
	} else {
		client, err = agyrpc.Start(startCtx, opts)
	}
	if err != nil {
		return nil, err
	}
	created.Store(client)
	return client, nil
}

// resetClientSessionsLocked clears in-memory session bindings and pending
// interactive state that belonged to the previous ACP process so the next turn
// re-opens sessions on the new process via session/resume or session/load.
func (s *Service) resetClientSessionsLocked() ([]*pendingPermission, []context.CancelFunc) {
	cancels := make([]context.CancelFunc, 0, len(s.sessionsByKey))
	for _, st := range s.sessionsByKey {
		if st != nil && st.CancelFunc != nil {
			cancels = append(cancels, st.CancelFunc)
		}
	}
	s.sessionsByKey = make(map[string]*sessionState)
	s.sessionKeyByID = make(map[string]string)

	perms := make([]*pendingPermission, 0, len(s.pendingPerms))
	for _, p := range s.pendingPerms {
		perms = append(perms, p)
	}
	s.pendingPerms = make(map[string]*pendingPermission)
	s.pendingAsks = make(map[string]*pendingAskQuestion)
	return perms, cancels
}

// Refresh starts a new ACP client with the currently installed CLI, swaps it in
// after initialization succeeds, then closes the old process. A failed start
// leaves the existing client untouched.
func (s *Service) Refresh(ctx context.Context) (bool, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false, errors.New("agy runtime closed")
	}
	cfg := s.cfg
	factory := s.deps.ClientFactory
	s.mu.Unlock()
	if ctx == nil {
		ctx = s.baseCtx()
	}
	next, err := s.startClient(ctx, cfg, factory)
	if err != nil {
		return false, err
	}
	initInfo := next.InitInfo()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = next.Close()
		return false, errors.New("agy runtime closed")
	}
	old := s.client
	s.client = next
	s.status.Connected = true
	s.status.AgentName = strings.TrimSpace(initInfo.AgentInfo.Name)
	s.status.AgentVersion = strings.TrimSpace(initInfo.AgentInfo.Version)
	s.status.PID = next.PID()
	s.status.LastError = ""
	perms, cancels := s.resetClientSessionsLocked()
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	for _, p := range perms {
		p.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
	}
	if old != nil {
		_ = old.Close()
	}
	return true, nil
}

func (s *Service) Probe(ctx context.Context) (appruntime.AGYStatus, error) {
	if _, err := s.ensureClient(ctx); err != nil {
		return s.Status(), err
	}
	return s.Status(), nil
}

func (s *Service) Reconnect(ctx context.Context) (appruntime.AGYStatus, error) {
	s.mu.Lock()
	old := s.client
	s.client = nil
	s.status.Connected = false
	perms, cancels := s.resetClientSessionsLocked()
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	for _, p := range perms {
		p.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
	}
	if old != nil {
		_ = old.Close()
	}
	return s.Probe(ctx)
}

func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	client := s.client
	s.client = nil
	s.status.Connected = false
	perms, cancels := s.resetClientSessionsLocked()
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, p := range perms {
		p.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
	}
	if client != nil {
		return client.Close()
	}
	return nil
}

func (s *Service) handleTransportFailure(err error) {
	s.handleTransportFailureFor(nil, err)
}

func (s *Service) handleTransportFailureFor(client *agyrpc.Client, err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if client != nil && s.client != client {
		s.mu.Unlock()
		return
	}
	s.client = nil
	s.status.Connected = false
	if err != nil {
		s.status.LastError = err.Error()
	}

	var affected []struct{ key, id string }
	for _, st := range s.sessionsByKey {
		if st.ActiveTurnID != "" || st.PendingAsk != nil {
			affected = append(affected, struct{ key, id string }{key: st.SessionKey, id: st.SessionID})
		}
	}
	perms, cancels := s.resetClientSessionsLocked()
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, p := range perms {
		p.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
	}
	if s.deps.Lifecycle.FailAGYSessionWork != nil {
		for _, item := range affected {
			s.deps.Lifecycle.FailAGYSessionWork(item.key, item.id, err)
		}
	}
}

func (s *Service) ListSessions(ctx context.Context, cwd string, includeAll bool) ([]agyrpc.SessionSummary, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	filterCwd := strings.TrimSpace(cwd)
	if includeAll {
		filterCwd = ""
	}
	res, err := client.SessionList(ctx, agyrpc.SessionListParams{CWD: filterCwd})
	if err != nil {
		return nil, err
	}
	return res.Sessions, nil
}

func (s *Service) ReadSession(ctx context.Context, sessionID, cwd string) (appruntime.AGYSessionSnapshot, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return appruntime.AGYSessionSnapshot{}, errors.New("agy session id is required")
	}
	client, err := s.ensureClient(ctx)
	if err != nil {
		return appruntime.AGYSessionSnapshot{}, err
	}

	s.mu.Lock()
	_, alreadyBound := s.sessionKeyByID[sessionID]
	collector := &historyCollector{}
	s.replayCollector[sessionID] = collector
	s.replaySuppress[sessionID] = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.replayCollector, sessionID)
		delete(s.replaySuppress, sessionID)
		s.mu.Unlock()
	}()

	loadCwd := strings.TrimSpace(cwd)
	if loadCwd == "" {
		loadCwd, _ = os.Getwd()
	}
	loadRes, err := client.SessionLoad(ctx, agyrpc.SessionLoadParams{
		SessionID:  sessionID,
		CWD:        loadCwd,
		MCPServers: []any{},
	})
	if err != nil {
		return appruntime.AGYSessionSnapshot{}, err
	}

	if !alreadyBound {
		_ = client.SessionClose(ctx, sessionID)
	}

	s.mu.Lock()
	msgs := append([]appruntime.AGYHistoryMessage(nil), collector.messages...)
	title := collector.title
	used := collector.used
	size := collector.size
	s.mu.Unlock()

	snap := appruntime.AGYSessionSnapshot{
		SessionID: sessionID,
		CWD:       loadCwd,
		Title:     title,
		UsageUsed: used,
		UsageSize: size,
		Messages:  msgs,
	}
	applyConfigSnapshotToHistory(&snap, loadRes.ConfigOptions, loadRes.Modes, loadRes.Meta)
	return snap, nil
}

func (s *Service) EnsureSession(ctx context.Context, sessionKey string, ws *config.Workspace, sessionID, modelRef string) (string, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	sessionID = strings.TrimSpace(sessionID)
	cwd := ""
	wsID := ""
	if ws != nil {
		cwd = strings.TrimSpace(ws.Cwd)
		wsID = strings.TrimSpace(ws.ID)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// Fast path: already bound and open on the current client.
	s.mu.Lock()
	if existing, ok := s.sessionsByKey[sessionKey]; ok && existing.SessionID != "" {
		if sessionID == "" || existing.SessionID == sessionID {
			resolved := existing.SessionID
			s.mu.Unlock()
			s.applyDesiredConfig(ctx, client, sessionKey, resolved, modelRef)
			return resolved, nil
		}
	}
	s.mu.Unlock()

	var (
		resolvedID    string
		models        *agyrpc.ModelsState
		modes         *agyrpc.ModesState
		configOptions []agyrpc.ConfigOption
		meta          *agyrpc.SessionMeta
	)

	mcpServers := s.prepareMCPServers(sessionKey)
	if sessionID == "" {
		newRes, err := client.SessionNew(ctx, agyrpc.SessionNewParams{
			CWD:        cwd,
			MCPServers: mcpServers,
		})
		if err != nil {
			return "", err
		}
		resolvedID = strings.TrimSpace(newRes.SessionID)
		models = newRes.Models
		modes = newRes.Modes
		configOptions = newRes.ConfigOptions
		meta = newRes.Meta
	} else {
		resumeRes, err := client.SessionResume(ctx, agyrpc.SessionResumeParams{
			SessionID:  sessionID,
			CWD:        cwd,
			MCPServers: mcpServers,
		})
		if err != nil {
			// Fallback to session/load (suppressing replay notifications).
			s.mu.Lock()
			s.replaySuppress[sessionID] = true
			s.mu.Unlock()
			loadRes, loadErr := client.SessionLoad(ctx, agyrpc.SessionLoadParams{
				SessionID:  sessionID,
				CWD:        cwd,
				MCPServers: mcpServers,
			})
			s.mu.Lock()
			delete(s.replaySuppress, sessionID)
			s.mu.Unlock()
			if loadErr != nil {
				return "", fmt.Errorf("resume agy session %s failed (%v); load failed: %w", sessionID, err, loadErr)
			}
			resolvedID = sessionID
			models = loadRes.Models
			modes = loadRes.Modes
			configOptions = loadRes.ConfigOptions
			meta = loadRes.Meta
		} else {
			resolvedID = sessionID
			models = resumeRes.Models
			modes = resumeRes.Modes
			configOptions = resumeRes.ConfigOptions
			meta = resumeRes.Meta
		}
	}

	s.mu.Lock()
	if prev, ok := s.sessionsByKey[sessionKey]; ok && prev.SessionID != "" && prev.SessionID != resolvedID {
		delete(s.sessionKeyByID, prev.SessionID)
		oldID := prev.SessionID
		s.runAsync(func() {
			_ = client.SessionClose(s.baseCtx(), oldID)
		})
	}
	st := &sessionState{
		SessionKey:  sessionKey,
		SessionID:   resolvedID,
		WorkspaceID: wsID,
		CWD:         cwd,
		ToolStarted: make(map[string]bool),
		ToolCalls:   make(map[string]agyrpc.SessionUpdate),
	}
	s.applySessionMetadataLocked(st, models, modes, configOptions, meta)
	s.sessionsByKey[sessionKey] = st
	s.sessionKeyByID[resolvedID] = sessionKey
	s.mu.Unlock()

	s.applyDesiredConfig(ctx, client, sessionKey, resolvedID, modelRef)
	return resolvedID, nil
}

func (s *Service) prepareMCPServers(sessionKey string) []any {
	if s.deps.Session.PrepareMCPServers != nil {
		if servers := s.deps.Session.PrepareMCPServers(strings.TrimSpace(sessionKey)); len(servers) > 0 {
			return servers
		}
	}
	return []any{}
}

// RefreshSessionMCP closes an idle cached ACP session so the next turn
// transparently resumes it with freshly computed MCP server entries.
func (s *Service) RefreshSessionMCP(ctx context.Context, sessionKey string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return
	}
	s.mu.Lock()
	st, ok := s.sessionsByKey[sessionKey]
	if !ok || st == nil || st.SessionID == "" || strings.TrimSpace(st.ActiveTurnID) != "" {
		s.mu.Unlock()
		return
	}
	client := s.client
	sessionID := st.SessionID
	delete(s.sessionsByKey, sessionKey)
	delete(s.sessionKeyByID, sessionID)
	s.mu.Unlock()

	if client != nil {
		_ = client.SessionClose(ctx, sessionID)
	}
}

func (s *Service) applySessionMetadataLocked(st *sessionState, models *agyrpc.ModelsState, modes *agyrpc.ModesState, configOptions []agyrpc.ConfigOption, meta *agyrpc.SessionMeta) {
	if models != nil && len(models.AvailableModels) > 0 {
		s.catalog.AvailableModels = append([]agyrpc.ModelInfo(nil), models.AvailableModels...)
	}
	if modes != nil {
		if len(modes.AvailableModes) > 0 {
			s.catalog.Modes = append([]agyrpc.ModeInfo(nil), modes.AvailableModes...)
		}
		if strings.TrimSpace(modes.CurrentModeID) != "" {
			st.CurrentMode = strings.TrimSpace(modes.CurrentModeID)
			s.catalog.CurrentMode = st.CurrentMode
		}
	}
	if meta != nil && meta.Antigravity != nil && meta.Antigravity.Tier != nil {
		if tierName := strings.TrimSpace(meta.Antigravity.Tier.Name); tierName != "" {
			st.TierName = tierName
			s.catalog.TierName = tierName
			s.status.TierName = tierName
		}
	}
	s.applyConfigOptionsLocked(st, configOptions)
}

func (s *Service) applyConfigOptionsLocked(st *sessionState, opts []agyrpc.ConfigOption) {
	for _, opt := range opts {
		switch strings.TrimSpace(opt.ID) {
		case "model":
			if len(opt.Options) > 0 {
				s.catalog.Models = append([]agyrpc.ConfigOptionValue(nil), opt.Options...)
			}
			if val := strings.TrimSpace(opt.CurrentValue); val != "" {
				if st != nil {
					st.CurrentModel = val
				}
				s.catalog.CurrentModel = val
			}
		case "thought_level":
			if len(opt.Options) > 0 {
				s.catalog.Efforts = append([]agyrpc.ConfigOptionValue(nil), opt.Options...)
			}
			if val := strings.TrimSpace(opt.CurrentValue); val != "" {
				if st != nil {
					st.CurrentEffort = val
				}
				s.catalog.CurrentEffort = val
			}
		case "mode":
			if val := strings.TrimSpace(opt.CurrentValue); val != "" {
				if st != nil {
					st.CurrentMode = val
				}
				s.catalog.CurrentMode = val
			}
		}
	}
}

func (s *Service) applyDesiredConfig(ctx context.Context, client *agyrpc.Client, sessionKey, sessionID, modelRef string) {
	var desiredModel, desiredEffort string
	if s.deps.Session.ResolveDesiredModel != nil {
		snap := s.deps.Session.ResolveDesiredModel(sessionKey)
		desiredModel = strings.TrimSpace(snap.Model)
		desiredEffort = strings.TrimSpace(snap.Effort)
	}
	if strings.TrimSpace(modelRef) != "" {
		desiredModel = strings.TrimSpace(modelRef)
	}
	if desiredModel == "" {
		s.mu.Lock()
		desiredModel = strings.TrimSpace(s.cfg.Model)
		s.mu.Unlock()
	}
	if desiredEffort == "" {
		s.mu.Lock()
		desiredEffort = strings.TrimSpace(s.cfg.ReasoningEffort)
		s.mu.Unlock()
	}

	desiredMode := ""
	if s.deps.Session.ResolveDesiredPermission != nil {
		desiredMode = strings.TrimSpace(s.deps.Session.ResolveDesiredPermission(sessionKey))
	}
	if desiredMode == "" {
		s.mu.Lock()
		desiredMode = strings.TrimSpace(s.cfg.PermissionMode)
		s.mu.Unlock()
	}

	s.mu.Lock()
	st := s.sessionsByKey[sessionKey]
	curModel, curEffort, curMode := "", "", ""
	if st != nil {
		curModel = st.CurrentModel
		curEffort = st.CurrentEffort
		curMode = st.CurrentMode
	}
	s.mu.Unlock()

	if desiredModel != "" && !strings.EqualFold(desiredModel, curModel) {
		if res, err := client.SessionSetConfigOption(ctx, sessionID, "model", desiredModel); err == nil {
			s.mu.Lock()
			s.applyConfigOptionsLocked(s.sessionsByKey[sessionKey], res.ConfigOptions)
			s.mu.Unlock()
		}
	}
	if desiredEffort != "" && !strings.EqualFold(desiredEffort, curEffort) {
		if res, err := client.SessionSetConfigOption(ctx, sessionID, "thought_level", desiredEffort); err == nil {
			s.mu.Lock()
			s.applyConfigOptionsLocked(s.sessionsByKey[sessionKey], res.ConfigOptions)
			s.mu.Unlock()
		}
	}
	if desiredMode != "" && !strings.EqualFold(desiredMode, "inherit") && !strings.EqualFold(desiredMode, curMode) {
		if res, err := client.SessionSetConfigOption(ctx, sessionID, "mode", desiredMode); err == nil {
			s.mu.Lock()
			s.applyConfigOptionsLocked(s.sessionsByKey[sessionKey], res.ConfigOptions)
			s.mu.Unlock()
		}
	}
}

func (s *Service) ResetSession(sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	s.mu.Lock()
	st, ok := s.sessionsByKey[sessionKey]
	var sessionID string
	var client *agyrpc.Client
	if ok {
		sessionID = st.SessionID
		delete(s.sessionsByKey, sessionKey)
		if sessionID != "" {
			delete(s.sessionKeyByID, sessionID)
		}
		if st.CancelFunc != nil {
			st.CancelFunc()
		}
		if st.PendingAsk != nil {
			delete(s.pendingAsks, st.PendingAsk.requestID)
		}
		client = s.client
	}
	s.mu.Unlock()

	if client != nil && sessionID != "" {
		closeCtx, cancel := context.WithTimeout(s.baseCtx(), 5*time.Second)
		defer cancel()
		_ = client.SessionClose(closeCtx, sessionID)
	}
	return nil
}

func (s *Service) StartTurn(ctx context.Context, sessionKey, threadID, turnID, prompt string, imagePaths []string) error {
	return s.dispatchPrompt(ctx, sessionKey, threadID, turnID, prompt, "", imagePaths, false)
}

func (s *Service) StartSteerTurn(ctx context.Context, sessionKey, threadID, turnID, prompt, steerSubmissionID string, imagePaths []string) error {
	return s.dispatchPrompt(ctx, sessionKey, threadID, turnID, prompt, steerSubmissionID, imagePaths, true)
}

func (s *Service) dispatchPrompt(ctx context.Context, sessionKey, threadID, turnID, prompt, steerSubmissionID string, imagePaths []string, isSteer bool) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	blocks, err := buildPromptBlocks(prompt, imagePaths)
	if err != nil {
		return err
	}

	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)
	turnID = strings.TrimSpace(turnID)

	var modelSnap domainmodelconfig.Snapshot
	if s.deps.Session.ResolveDesiredModel != nil {
		modelSnap = s.deps.Session.ResolveDesiredModel(sessionKey)
	}

	seq := s.seqCounter.Add(1)
	s.mu.Lock()
	st := s.sessionsByKey[sessionKey]
	if st == nil {
		if threadID == "" {
			s.mu.Unlock()
			return errors.New("agy session not initialized")
		}
		st = &sessionState{
			SessionKey:  sessionKey,
			SessionID:   threadID,
			ToolStarted: make(map[string]bool),
			ToolCalls:   make(map[string]agyrpc.SessionUpdate),
		}
		s.sessionsByKey[sessionKey] = st
		s.sessionKeyByID[threadID] = sessionKey
	}
	if threadID == "" {
		threadID = st.SessionID
	}
	if !isSteer {
		st.ActiveTurnID = turnID
		st.AssistantItemID = ""
		st.AssistantText.Reset()
		st.ThoughtItemID = ""
		st.ThoughtText.Reset()
		st.ToolStarted = make(map[string]bool)
		st.ToolCalls = make(map[string]agyrpc.SessionUpdate)
		st.SteerSubIDs = nil
		st.PendingModelSnap = modelSnap
		st.PendingAsk = nil
	} else {
		if st.ActiveTurnID == "" {
			st.ActiveTurnID = turnID
		}
		if subID := strings.TrimSpace(steerSubmissionID); subID != "" {
			st.SteerSubIDs = append(st.SteerSubIDs, subID)
		}
	}
	activeTurnID := st.ActiveTurnID
	st.InFlightPromptSeq = seq
	promptCtx, cancel := context.WithCancel(s.baseCtx())
	st.CancelFunc = cancel
	s.mu.Unlock()

	if !isSteer && s.deps.Lifecycle.BindAGYSessionThread != nil {
		bindFn := s.deps.Lifecycle.BindAGYSessionThread
		s.runAsync(func() {
			bindFn(sessionKey, activeTurnID, threadID)
		})
	}
	if !isSteer && s.deps.Session.AcknowledgeModelConfig != nil && modelSnap.Valid {
		s.deps.Session.AcknowledgeModelConfig(sessionKey, modelSnap, "")
	}

	s.runAsync(func() {
		defer cancel()
		s.executePrompt(promptCtx, client, sessionKey, threadID, activeTurnID, seq, blocks)
	})
	return nil
}

func (s *Service) executePrompt(ctx context.Context, client *agyrpc.Client, sessionKey, sessionID, turnID string, seq uint64, blocks []agyrpc.ContentBlock) {
	res, err := client.SessionPrompt(ctx, agyrpc.SessionPromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	})

	s.mu.Lock()
	st := s.sessionsByKey[sessionKey]
	if st == nil || st.SessionID != sessionID {
		s.mu.Unlock()
		return
	}
	// If a newer steer prompt or ask_question resume prompt has taken ownership
	// of this turn, absorb the handed-off prompt response without finalizing the turn.
	if st.InFlightPromptSeq != seq {
		s.mu.Unlock()
		return
	}

	// If ask_question is pending user answer, the ACP turn yields cleanly here
	// and waits for ResolveUserInput to send the answer via a follow-up session/prompt.
	if err == nil && st.PendingAsk != nil {
		s.mu.Unlock()
		return
	}

	assistantItemID, finalText := drainAssistantSegmentLocked(st)
	thoughtItemID, thoughtText := drainThoughtSegmentLocked(st)
	steerSubIDs := append([]string(nil), st.SteerSubIDs...)
	st.ActiveTurnID = ""
	st.InFlightPromptSeq = 0
	st.SteerSubIDs = nil
	st.PendingAsk = nil
	used := st.UsageUsed
	size := st.UsageSize
	s.mu.Unlock()

	if res.Usage != nil && s.deps.Usage.RecordThreadUsage != nil {
		inputTok := int(res.Usage.InputTokens)
		if inputTok == 0 && used > 0 {
			inputTok = int(used)
		}
		s.deps.Usage.RecordThreadUsage(sessionID, domainturn.ClaudeThreadUsage{
			InputTokens:     inputTok,
			OutputTokens:    int(res.Usage.OutputTokens),
			CacheReadTokens: int(res.Usage.CachedReadTokens),
			ContextWindow:   int(size),
		})
	}

	s.emitCompletedSegment(sessionID, turnID, thoughtItemID, "reasoning", "", thoughtText)
	s.emitCompletedSegment(sessionID, turnID, assistantItemID, "agentMessage", "final_answer", finalText)

	status := "completed"
	if err != nil {
		if errors.Is(err, context.Canceled) {
			status = "interrupted"
		} else {
			status = "failed"
			if s.deps.TurnStream != nil {
				s.deps.TurnStream.RecordTurnError(sessionID, turnID, err.Error())
			}
		}
	} else if strings.EqualFold(strings.TrimSpace(res.StopReason), "cancelled") {
		status = "interrupted"
	}

	if s.deps.Lifecycle.FinishSteerSubmission != nil {
		for _, subID := range steerSubIDs {
			s.deps.Lifecycle.FinishSteerSubmission(subID, status)
		}
	}
	if s.deps.Lifecycle.FinishTurn != nil {
		s.deps.Lifecycle.FinishTurn(sessionID, turnID, status)
	}
}

func (s *Service) Interrupt(ctx context.Context, sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	s.mu.Lock()
	st := s.sessionsByKey[sessionKey]
	client := s.client
	var (
		sessionID  string
		pendingAsk *pendingAskQuestion
		turnID     string
		inFlight   bool
		perms      []*pendingPermission
	)
	if st != nil {
		sessionID = st.SessionID
		turnID = st.ActiveTurnID
		inFlight = st.InFlightPromptSeq != 0
		pendingAsk = st.PendingAsk
		st.PendingAsk = nil
		for id, p := range s.pendingPerms {
			if p.sessionKey == sessionKey {
				perms = append(perms, p)
				delete(s.pendingPerms, id)
			}
		}
		if pendingAsk != nil {
			delete(s.pendingAsks, pendingAsk.requestID)
			st.ActiveTurnID = ""
			st.InFlightPromptSeq = 0
		}
	}
	s.mu.Unlock()

	for _, p := range perms {
		p.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
	}
	if pendingAsk != nil && s.deps.Lifecycle.FinishTurn != nil && sessionID != "" && turnID != "" {
		finishFn := s.deps.Lifecycle.FinishTurn
		s.runAsync(func() {
			finishFn(sessionID, turnID, "interrupted")
		})
	}
	if client != nil && sessionID != "" && inFlight {
		return client.SessionCancel(ctx, sessionID)
	}
	return nil
}

// HasActiveTurn reports whether the AGY runtime currently owns an in-flight
// prompt or pending ask_question for sessionKey.
func (s *Service) HasActiveTurn(sessionKey string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessionsByKey[strings.TrimSpace(sessionKey)]
	if st == nil {
		return false
	}
	return st.InFlightPromptSeq != 0 || st.PendingAsk != nil
}

func (s *Service) handleSessionUpdate(params agyrpc.SessionUpdateParams) {
	sessionID := strings.TrimSpace(params.SessionID)
	upd := params.Update

	s.mu.Lock()
	if collector, ok := s.replayCollector[sessionID]; ok {
		recordHistoryUpdate(collector, upd)
	}
	if s.replaySuppress[sessionID] {
		s.mu.Unlock()
		return
	}
	sessionKey := s.sessionKeyByID[sessionID]
	st := s.sessionsByKey[sessionKey]

	switch upd.SessionUpdate {
	case "available_commands_update":
		cmds := append([]agyrpc.AvailableCommand(nil), upd.AvailableCommands...)
		s.cachedCommands = cmds
		if st != nil {
			st.AvailableCommands = cmds
		}
		s.mu.Unlock()
		return

	case "config_option_update":
		s.applyConfigOptionsLocked(st, upd.ConfigOptions)
		s.mu.Unlock()
		return

	case "current_mode_update":
		if modeID := strings.TrimSpace(upd.CurrentModeID); modeID != "" {
			if st != nil {
				st.CurrentMode = modeID
			}
			s.catalog.CurrentMode = modeID
		}
		s.mu.Unlock()
		return

	case "session_info_update":
		if st != nil && strings.TrimSpace(upd.Title) != "" {
			st.Title = strings.TrimSpace(upd.Title)
		}
		s.mu.Unlock()
		return

	case "usage_update":
		if st != nil {
			st.UsageUsed = upd.Used
			if upd.Size > 0 {
				st.UsageSize = upd.Size
			}
		}
		used, size := upd.Used, upd.Size
		s.mu.Unlock()
		if s.deps.Usage.RecordThreadUsage != nil && sessionID != "" && (used > 0 || size > 0) {
			s.deps.Usage.RecordThreadUsage(sessionID, domainturn.ClaudeThreadUsage{
				InputTokens:   int(used),
				ContextWindow: int(size),
			})
		}
		return
	}

	if st == nil || st.ActiveTurnID == "" {
		s.mu.Unlock()
		return
	}
	turnID := st.ActiveTurnID

	switch upd.SessionUpdate {
	case "agent_thought_chunk":
		chunk := upd.TextContent()
		if chunk == "" {
			s.mu.Unlock()
			return
		}
		prevMsgID, prevMsgText := drainAssistantSegmentLocked(st)
		started := false
		if st.ThoughtItemID == "" {
			st.ThoughtItemID = fmt.Sprintf("agy-thought-%d", s.seqCounter.Add(1))
			started = true
		}
		st.ThoughtText.WriteString(chunk)
		itemID := st.ThoughtItemID
		text := st.ThoughtText.String()
		s.mu.Unlock()
		s.emitCompletedSegment(sessionID, turnID, prevMsgID, "agentMessage", "commentary", prevMsgText)
		if s.deps.TurnStream != nil && started {
			s.deps.TurnStream.NoteTurnItemStarted(sessionID, turnID, turnitem.NewProtocolItemWithID(itemID, map[string]any{
				"type":    "reasoning",
				"summary": []string{text},
			}))
		}
		return

	case "agent_message_chunk":
		chunk := upd.TextContent()
		if chunk == "" {
			s.mu.Unlock()
			return
		}
		prevThoughtID, prevThoughtText := drainThoughtSegmentLocked(st)
		started := false
		if st.AssistantItemID == "" {
			st.AssistantItemID = fmt.Sprintf("agy-msg-%d", s.seqCounter.Add(1))
			started = true
		}
		st.AssistantText.WriteString(chunk)
		itemID := st.AssistantItemID
		text := st.AssistantText.String()
		s.mu.Unlock()
		s.emitCompletedSegment(sessionID, turnID, prevThoughtID, "reasoning", "", prevThoughtText)
		if s.deps.TurnStream != nil && started {
			s.deps.TurnStream.NoteTurnItemStarted(sessionID, turnID, turnitem.NewProtocolItemWithID(itemID, map[string]any{
				"type":  "agentMessage",
				"phase": "commentary",
				"text":  text,
			}))
		}
		return

	case "plan":
		prevThoughtID, prevThoughtText := drainThoughtSegmentLocked(st)
		prevMsgID, prevMsgText := drainAssistantSegmentLocked(st)
		s.mu.Unlock()
		s.emitCompletedSegment(sessionID, turnID, prevThoughtID, "reasoning", "", prevThoughtText)
		s.emitCompletedSegment(sessionID, turnID, prevMsgID, "agentMessage", "commentary", prevMsgText)
		return

	case "tool_call", "tool_call_update":
		prevThoughtID, prevThoughtText := drainThoughtSegmentLocked(st)
		prevMsgID, prevMsgText := drainAssistantSegmentLocked(st)
		// Handle interactive ask_question tool pause.
		if strings.EqualFold(strings.TrimSpace(upd.Name), "ask_question") && strings.EqualFold(strings.TrimSpace(upd.Status), "pending") {
			if parsed, ok := agyrpc.ParseAskQuestionInput(upd.Args, upd.RawInput); ok {
				reqID := "agy-ask-" + strings.TrimSpace(upd.ToolCallID)
				if reqID == "agy-ask-" {
					reqID = fmt.Sprintf("agy-ask-%d", s.seqCounter.Add(1))
				}
				if _, exists := s.pendingAsks[reqID]; !exists {
					ask := &pendingAskQuestion{
						requestID:  reqID,
						toolCallID: strings.TrimSpace(upd.ToolCallID),
						sessionKey: sessionKey,
						sessionID:  sessionID,
						turnID:     turnID,
						input:      parsed,
					}
					st.PendingAsk = ask
					s.pendingAsks[reqID] = ask
					s.mu.Unlock()
					s.emitCompletedSegment(sessionID, turnID, prevThoughtID, "reasoning", "", prevThoughtText)
					s.emitCompletedSegment(sessionID, turnID, prevMsgID, "agentMessage", "commentary", prevMsgText)
					if s.deps.Interactive.DeliverUserQuestion != nil {
						s.deps.Interactive.DeliverUserQuestion(s.baseCtx(), sessionKey, sessionID, turnID, reqID, parsed)
					}
					return
				}
			}
			s.mu.Unlock()
			s.emitCompletedSegment(sessionID, turnID, prevThoughtID, "reasoning", "", prevThoughtText)
			s.emitCompletedSegment(sessionID, turnID, prevMsgID, "agentMessage", "commentary", prevMsgText)
			return
		}

		toolID := strings.TrimSpace(upd.ToolCallID)
		if toolID == "" {
			toolID = fmt.Sprintf("agy-tool-%d", s.seqCounter.Add(1))
		}
		if st.ToolCalls == nil {
			st.ToolCalls = make(map[string]agyrpc.SessionUpdate)
		}
		mergedUpd := mergeToolCallUpdate(st.ToolCalls[toolID], upd)
		st.ToolCalls[toolID] = mergedUpd
		item := mapToolCallToProtocolItem(toolID, mergedUpd)
		status := strings.ToLower(strings.TrimSpace(mergedUpd.Status))
		alreadyStarted := st.ToolStarted[toolID]
		if !alreadyStarted {
			st.ToolStarted[toolID] = true
		}
		if status == "completed" || status == "failed" || status == "error" || status == "cancelled" {
			delete(st.ToolCalls, toolID)
		}
		s.mu.Unlock()

		s.emitCompletedSegment(sessionID, turnID, prevThoughtID, "reasoning", "", prevThoughtText)
		s.emitCompletedSegment(sessionID, turnID, prevMsgID, "agentMessage", "commentary", prevMsgText)
		if s.deps.TurnStream != nil {
			if !alreadyStarted {
				s.deps.TurnStream.NoteTurnItemStarted(sessionID, turnID, item)
			}
			if status == "completed" || status == "failed" || status == "error" || status == "cancelled" {
				s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, item)
			}
		}
		return
	}

	s.mu.Unlock()
}

func drainAssistantSegmentLocked(st *sessionState) (itemID, text string) {
	if st == nil {
		return "", ""
	}
	text = strings.TrimSpace(st.AssistantText.String())
	itemID = st.AssistantItemID
	st.AssistantItemID = ""
	st.AssistantText.Reset()
	if text == "" {
		return "", ""
	}
	return itemID, text
}

func drainThoughtSegmentLocked(st *sessionState) (itemID, text string) {
	if st == nil {
		return "", ""
	}
	text = strings.TrimSpace(st.ThoughtText.String())
	itemID = st.ThoughtItemID
	st.ThoughtItemID = ""
	st.ThoughtText.Reset()
	if text == "" {
		return "", ""
	}
	return itemID, text
}

func (s *Service) emitCompletedSegment(sessionID, turnID, itemID, kind, phase, text string) {
	if s == nil || s.deps.TurnStream == nil || itemID == "" || strings.TrimSpace(text) == "" {
		return
	}
	switch kind {
	case "reasoning":
		s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.NewProtocolItemWithID(itemID, map[string]any{
			"type":    "reasoning",
			"summary": []string{text},
		}))
	case "agentMessage":
		s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.NewProtocolItemWithID(itemID, map[string]any{
			"type":  "agentMessage",
			"phase": phase,
			"text":  text,
		}))
	}
}

func (s *Service) handlePermissionRequest(ctx context.Context, req agyrpc.PermissionRequestParams) (agyrpc.PermissionResponse, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	s.mu.Lock()
	sessionKey := s.sessionKeyByID[sessionID]
	st := s.sessionsByKey[sessionKey]
	turnID := ""
	if st != nil {
		turnID = st.ActiveTurnID
	}
	reqID := fmt.Sprintf("agy-perm-%d", s.seqCounter.Add(1))
	pending := &pendingPermission{
		requestID:  reqID,
		sessionKey: sessionKey,
		sessionID:  sessionID,
		options:    append([]agyrpc.PermissionOption(nil), req.Options...),
		decisionCh: make(chan agyrpc.PermissionResponse, 1),
	}
	s.pendingPerms[reqID] = pending
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pendingPerms, reqID)
		s.mu.Unlock()
	}()

	if s.deps.Interactive.DeliverApproval != nil && sessionKey != "" {
		s.deps.Interactive.DeliverApproval(s.baseCtx(), sessionKey, sessionID, turnID, reqID, req)
	} else {
		// No interactive handler registered: fail closed by cancelling.
		return agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}}, nil
	}

	select {
	case resp := <-pending.decisionCh:
		return resp, nil
	case <-ctx.Done():
		return agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}}, nil
	}
}

func (s *Service) ResolveApproval(requestID, decision string) error {
	requestID = strings.TrimSpace(requestID)
	s.mu.Lock()
	pending, ok := s.pendingPerms[requestID]
	if ok {
		delete(s.pendingPerms, requestID)
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("agy approval request %q not found", requestID)
	}

	resp := mapPermissionDecision(decision, pending.options)
	pending.resolve(resp)
	return nil
}

func (s *Service) ResolveUserInput(requestID string, answers map[string]string) error {
	requestID = strings.TrimSpace(requestID)
	s.mu.Lock()
	ask, ok := s.pendingAsks[requestID]
	if ok {
		delete(s.pendingAsks, requestID)
		if st := s.sessionsByKey[ask.sessionKey]; st != nil && st.PendingAsk == ask {
			st.PendingAsk = nil
		}
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("agy ask_question request %q not found", requestID)
	}

	formatted := formatAskQuestionAnswers(ask.input, answers)
	return s.dispatchPrompt(s.baseCtx(), ask.sessionKey, ask.sessionID, ask.turnID, formatted, "", nil, true)
}

func (s *Service) CancelPending(requestID, reason string) error {
	requestID = strings.TrimSpace(requestID)
	s.mu.Lock()
	if perm, ok := s.pendingPerms[requestID]; ok {
		delete(s.pendingPerms, requestID)
		s.mu.Unlock()
		perm.resolve(agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}})
		return nil
	}
	if ask, ok := s.pendingAsks[requestID]; ok {
		delete(s.pendingAsks, requestID)
		if st := s.sessionsByKey[ask.sessionKey]; st != nil && st.PendingAsk == ask {
			st.PendingAsk = nil
			st.ActiveTurnID = ""
			st.InFlightPromptSeq = 0
		}
		s.mu.Unlock()
		if s.deps.Lifecycle.FinishTurn != nil && ask.sessionID != "" && ask.turnID != "" {
			finishFn := s.deps.Lifecycle.FinishTurn
			sessID, tID := ask.sessionID, ask.turnID
			s.runAsync(func() {
				finishFn(sessID, tID, "interrupted")
			})
		}
		return nil
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) ModelCatalog(ctx context.Context, cwd string) (appruntime.AGYModelCatalog, error) {
	s.mu.Lock()
	if len(s.catalog.Models) > 0 || len(s.catalog.AvailableModels) > 0 {
		cat := s.catalog
		s.mu.Unlock()
		return cat, nil
	}
	s.mu.Unlock()

	if err := s.probeCatalog(ctx, cwd); err != nil {
		return appruntime.AGYModelCatalog{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.catalog, nil
}

func (s *Service) probeCatalog(ctx context.Context, cwd string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cwd) == "" {
		cwd, _ = os.Getwd()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	newRes, err := client.SessionNew(probeCtx, agyrpc.SessionNewParams{
		CWD:        cwd,
		MCPServers: []any{},
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	dummy := &sessionState{}
	s.applySessionMetadataLocked(dummy, newRes.Models, newRes.Modes, newRes.ConfigOptions, newRes.Meta)
	s.mu.Unlock()

	// Brief wait so available_commands_update can arrive before closing probe session.
	if newRes.SessionID != "" {
		_ = client.SessionClose(probeCtx, newRes.SessionID)
	}
	return nil
}

func (s *Service) SetModel(ctx context.Context, sessionKey, model string) error {
	return s.setSessionConfig(ctx, sessionKey, "model", model)
}

func (s *Service) SetEffort(ctx context.Context, sessionKey, effort string) error {
	return s.setSessionConfig(ctx, sessionKey, "thought_level", effort)
}

func (s *Service) SetPermissionMode(ctx context.Context, sessionKey, mode string) error {
	mode = strings.TrimSpace(mode)
	if mode == "" || strings.EqualFold(mode, "inherit") {
		return nil
	}
	return s.setSessionConfig(ctx, sessionKey, "mode", mode)
}

func (s *Service) setSessionConfig(ctx context.Context, sessionKey, configID, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	s.mu.Lock()
	st := s.sessionsByKey[strings.TrimSpace(sessionKey)]
	sessionID := ""
	if st != nil {
		sessionID = st.SessionID
	}
	s.mu.Unlock()
	if sessionID == "" {
		return nil
	}
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	res, err := client.SessionSetConfigOption(ctx, sessionID, configID, value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.applyConfigOptionsLocked(s.sessionsByKey[strings.TrimSpace(sessionKey)], res.ConfigOptions)
	s.mu.Unlock()
	return nil
}

func (s *Service) PlanGet(_ context.Context, sessionKey string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.sessionsByKey[strings.TrimSpace(sessionKey)]; st != nil {
		return strings.EqualFold(st.CurrentMode, "plan"), nil
	}
	return false, nil
}

func (s *Service) PlanSet(ctx context.Context, sessionKey string, active bool) (bool, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	s.mu.Lock()
	st := s.sessionsByKey[sessionKey]
	if st == nil || st.SessionID == "" {
		s.mu.Unlock()
		return false, errors.New("当前还没有活跃的 AGY 会话，请先发送一条消息")
	}
	targetMode := "plan"
	if active {
		if st.CurrentMode != "" && !strings.EqualFold(st.CurrentMode, "plan") {
			st.PrePlanMode = st.CurrentMode
		}
	} else {
		targetMode = strings.TrimSpace(st.PrePlanMode)
		if targetMode == "" || strings.EqualFold(targetMode, "plan") {
			targetMode = strings.TrimSpace(s.cfg.PermissionMode)
		}
		if targetMode == "" || strings.EqualFold(targetMode, "plan") {
			targetMode = "default"
		}
	}
	s.mu.Unlock()

	if err := s.setSessionConfig(ctx, sessionKey, "mode", targetMode); err != nil {
		return false, err
	}
	return active, nil
}

func (s *Service) Compact(ctx context.Context, sessionKeyOrID string) error {
	sessionKeyOrID = strings.TrimSpace(sessionKeyOrID)
	s.mu.Lock()
	sessionID := ""
	if st := s.sessionsByKey[sessionKeyOrID]; st != nil {
		sessionID = st.SessionID
	} else if key := s.sessionKeyByID[sessionKeyOrID]; key != "" {
		sessionID = sessionKeyOrID
	} else if sessionKeyOrID != "" {
		sessionID = sessionKeyOrID
	}
	s.mu.Unlock()
	if sessionID == "" {
		return errors.New("当前没有可压缩的 AGY 会话")
	}
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	compactCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err = client.SessionPrompt(compactCtx, agyrpc.SessionPromptParams{
		SessionID: sessionID,
		Prompt:    []agyrpc.ContentBlock{{Type: "text", Text: "/compact"}},
	})
	return err
}

func (s *Service) SkillsList(ctx context.Context, sessionKey string) ([]agyrpc.AvailableCommand, error) {
	s.mu.Lock()
	if st := s.sessionsByKey[strings.TrimSpace(sessionKey)]; st != nil && len(st.AvailableCommands) > 0 {
		out := append([]agyrpc.AvailableCommand(nil), st.AvailableCommands...)
		s.mu.Unlock()
		return out, nil
	}
	if len(s.cachedCommands) > 0 {
		out := append([]agyrpc.AvailableCommand(nil), s.cachedCommands...)
		s.mu.Unlock()
		return out, nil
	}
	s.mu.Unlock()

	if err := s.probeCatalog(ctx, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agyrpc.AvailableCommand(nil), s.cachedCommands...), nil
}

func (s *Service) StartGoal(ctx context.Context, sessionKey, threadID, turnID, goalPrompt string) error {
	goalPrompt = strings.TrimSpace(goalPrompt)
	if goalPrompt == "" {
		return errors.New("goal prompt is required")
	}
	return s.StartTurn(ctx, sessionKey, threadID, turnID, "/goal "+goalPrompt, nil)
}

func buildPromptBlocks(prompt string, imagePaths []string) ([]agyrpc.ContentBlock, error) {
	var references []string
	images := make([]agyrpc.ContentBlock, 0, len(imagePaths))
	for _, imgPath := range imagePaths {
		imgPath = strings.TrimSpace(imgPath)
		if imgPath == "" {
			continue
		}
		raw, err := os.ReadFile(imgPath)
		if err != nil {
			slog.Warn("agy: failed to read image attachment", "path", imgPath, "error", err)
			continue
		}
		mediaType, ok := filetype.ImageMediaType(raw)
		if !ok {
			// ACP forwards image bytes to the model; a non-image file must be
			// referenced by path instead of being mislabeled as image/png.
			references = append(references, fmt.Sprintf("[附件 %s: %s]", filepath.Base(imgPath), imgPath))
			continue
		}
		images = append(images, agyrpc.ContentBlock{
			Type:     "image",
			Data:     base64.StdEncoding.EncodeToString(raw),
			MimeType: mediaType,
		})
	}
	if len(references) > 0 {
		if trimmed := strings.TrimSpace(prompt); trimmed != "" {
			prompt = strings.Join(references, "\n") + "\n" + trimmed
		} else {
			prompt = strings.Join(references, "\n")
		}
	}
	blocks := make([]agyrpc.ContentBlock, 0, 1+len(images))
	if text := strings.TrimSpace(prompt); text != "" {
		blocks = append(blocks, agyrpc.ContentBlock{Type: "text", Text: prompt})
	}
	blocks = append(blocks, images...)
	if len(blocks) == 0 {
		blocks = append(blocks, agyrpc.ContentBlock{Type: "text", Text: prompt})
	}
	return blocks, nil
}

func hasNonEmptyJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}" && s != "[]"
}

func mergeToolCallUpdate(prev, next agyrpc.SessionUpdate) agyrpc.SessionUpdate {
	merged := prev
	if strings.TrimSpace(next.ToolCallID) != "" {
		merged.ToolCallID = next.ToolCallID
	}
	if strings.TrimSpace(next.Name) != "" {
		merged.Name = next.Name
	}
	if strings.TrimSpace(next.Title) != "" {
		merged.Title = next.Title
	}
	if strings.TrimSpace(next.Kind) != "" {
		merged.Kind = next.Kind
	}
	if strings.TrimSpace(next.Status) != "" {
		merged.Status = next.Status
	}
	if hasNonEmptyJSON(next.Args) {
		merged.Args = next.Args
	}
	if hasNonEmptyJSON(next.RawInput) {
		merged.RawInput = next.RawInput
	}
	if hasNonEmptyJSON(next.RawOutput) {
		merged.RawOutput = next.RawOutput
	}
	return merged
}

func mapToolCallToProtocolItem(toolID string, upd agyrpc.SessionUpdate) turnitem.ProtocolItem {
	name := strings.TrimSpace(upd.Name)
	baseName := strings.TrimPrefix(strings.ToLower(name), "default_api:")
	title := strings.TrimSpace(upd.Title)
	kind := strings.ToLower(strings.TrimSpace(upd.Kind))
	raw := map[string]any{
		"status": strings.TrimSpace(upd.Status),
	}

	if kind == "execute" || baseName == "run_command" {
		raw["type"] = "commandExecution"
		cmd := extractJSONField(upd.Args, "CommandLine", "command", "cmd", "script")
		if cmd == "" {
			cmd = extractJSONField(upd.RawInput, "CommandLine", "command", "cmd", "script")
		}
		if cmd == "" {
			cmd = title
		}
		raw["command"] = cmd
		desc := extractJSONField(upd.Args, "toolSummary", "description", "Description")
		if desc == "" {
			desc = extractJSONField(upd.RawInput, "toolSummary", "description", "Description")
		}
		if desc == "" && title != "" && title != cmd && !strings.ContainsAny(title, "\r\n") {
			desc = title
		}
		if desc != "" {
			raw["description"] = desc
		}
		cwd := extractJSONField(upd.Args, "Cwd", "cwd", "workdir")
		if cwd == "" {
			cwd = extractJSONField(upd.RawInput, "Cwd", "cwd", "workdir")
		}
		if cwd != "" {
			raw["cwd"] = cwd
		}
		if out := extractToolOutputText(upd.RawOutput); out != "" {
			raw["aggregatedOutput"] = out
		}
		return turnitem.NewProtocolItemWithID(toolID, raw)
	}

	if kind == "edit" ||
		strings.EqualFold(name, "edit_file") ||
		strings.EqualFold(name, "write_file") ||
		strings.EqualFold(name, "write_to_file") ||
		strings.EqualFold(name, "replace_file_content") ||
		strings.EqualFold(name, "multi_replace_file_content") {
		raw["type"] = "fileChange"
		p := extractJSONField(upd.Args, "Path", "TargetFile", "path", "file_path")
		if p == "" {
			p = extractJSONField(upd.RawInput, "Path", "TargetFile", "path", "file_path")
		}
		if p != "" {
			raw["changes"] = []map[string]any{{"path": p, "kind": "update"}}
		}
		if title != "" {
			raw["text"] = title
		}
		return turnitem.NewProtocolItemWithID(toolID, raw)
	}

	raw["type"] = "dynamicToolCall"
	toolName := name
	if toolName == "" {
		toolName = title
	}
	raw["tool"] = toolName
	if kind != "" {
		raw["kind"] = kind
	}
	if input := parseJSONMap(upd.Args, upd.RawInput); len(input) > 0 {
		raw["input"] = input
	}
	if out := extractToolOutputText(upd.RawOutput); out != "" {
		raw["output"] = out
	}
	if title != "" {
		raw["text"] = title
	}
	return turnitem.NewProtocolItemWithID(toolID, raw)
}

func parseJSONMap(raws ...json.RawMessage) map[string]any {
	for _, raw := range raws {
		if len(raw) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err == nil && len(m) > 0 {
			return m
		}
	}
	return nil
}

func extractJSONField(raw json.RawMessage, keys ...string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extractToolOutputText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if s := extractJSONField(raw, "output", "stdout", "text", "result"); s != "" {
		return s
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func mapPermissionDecision(decision string, options []agyrpc.PermissionOption) agyrpc.PermissionResponse {
	normalized := strings.ToLower(strings.TrimSpace(decision))
	if normalized == "cancel" || normalized == "cancelled" || normalized == "approval.command.cancel" || normalized == "approval.file.cancel" {
		return agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}}
	}

	preferredKinds := []string{"reject_once", "reject_always"}
	switch normalized {
	case "accept", "approve", "allow", "allow_once", "approval.command.accept", "approval.file.accept":
		preferredKinds = []string{"allow_once", "allow_always"}
	case "accept_for_session", "acceptforsession", "allow_always", "approval.command.accept_for_session", "approval.file.accept_for_session":
		preferredKinds = []string{"allow_always", "allow_once"}
	case "decline", "deny", "reject", "reject_once", "approval.command.decline", "approval.file.decline":
		preferredKinds = []string{"reject_once", "reject_always"}
	default:
		// Check direct optionId match first.
		for _, opt := range options {
			if strings.EqualFold(opt.OptionID, normalized) {
				return agyrpc.PermissionResponse{
					Outcome: agyrpc.PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID},
				}
			}
		}
	}

	for _, kind := range preferredKinds {
		for _, opt := range options {
			if strings.EqualFold(opt.Kind, kind) {
				return agyrpc.PermissionResponse{
					Outcome: agyrpc.PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID},
				}
			}
		}
	}
	if len(options) > 0 && (preferredKinds[0] == "allow_once" || preferredKinds[0] == "allow_always") {
		return agyrpc.PermissionResponse{
			Outcome: agyrpc.PermissionOutcome{Outcome: "selected", OptionID: options[0].OptionID},
		}
	}
	return agyrpc.PermissionResponse{Outcome: agyrpc.PermissionOutcome{Outcome: "cancelled"}}
}

func formatAskQuestionAnswers(input agyrpc.AskQuestionInput, answers map[string]string) string {
	if len(answers) == 0 {
		return ""
	}
	if len(input.Questions) == 1 {
		q := input.Questions[0]
		if v := strings.TrimSpace(answers[q.Question]); v != "" {
			return v
		}
		if v := strings.TrimSpace(answers["q0"]); v != "" {
			return v
		}
		for _, v := range answers {
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}

	var lines []string
	used := map[string]bool{}
	for idx, q := range input.Questions {
		val := strings.TrimSpace(answers[q.Question])
		if val == "" {
			key := fmt.Sprintf("q%d", idx)
			val = strings.TrimSpace(answers[key])
			used[key] = true
		} else {
			used[q.Question] = true
		}
		if val != "" {
			lines = append(lines, fmt.Sprintf("%s: %s", q.Question, val))
		}
	}
	if len(lines) == 0 {
		keys := make([]string, 0, len(answers))
		for k := range answers {
			if !used[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := strings.TrimSpace(answers[k]); v != "" {
				lines = append(lines, fmt.Sprintf("%s: %s", k, v))
			}
		}
	}
	return strings.Join(lines, "\n")
}

func recordHistoryUpdate(c *historyCollector, upd agyrpc.SessionUpdate) {
	switch upd.SessionUpdate {
	case "session_info_update":
		if strings.TrimSpace(upd.Title) != "" {
			c.title = strings.TrimSpace(upd.Title)
		}
	case "usage_update":
		c.used = upd.Used
		if upd.Size > 0 {
			c.size = upd.Size
		}
	case "user_message_chunk":
		text := upd.TextContent()
		if text == "" {
			return
		}
		if n := len(c.messages); n > 0 && c.messages[n-1].Role == "user" {
			c.messages[n-1].Text += text
		} else {
			c.messages = append(c.messages, appruntime.AGYHistoryMessage{Role: "user", Text: text})
		}
	case "agent_message_chunk":
		text := upd.TextContent()
		if text == "" {
			return
		}
		if n := len(c.messages); n > 0 && c.messages[n-1].Role == "assistant" {
			c.messages[n-1].Text += text
		} else {
			c.messages = append(c.messages, appruntime.AGYHistoryMessage{Role: "assistant", Text: text})
		}
	case "tool_call":
		c.messages = append(c.messages, appruntime.AGYHistoryMessage{
			Role:      "tool",
			ToolName:  strings.TrimSpace(upd.Name),
			ToolTitle: strings.TrimSpace(upd.Title),
			Status:    strings.TrimSpace(upd.Status),
		})
	}
}

func applyConfigSnapshotToHistory(snap *appruntime.AGYSessionSnapshot, opts []agyrpc.ConfigOption, modes *agyrpc.ModesState, meta *agyrpc.SessionMeta) {
	if modes != nil && strings.TrimSpace(modes.CurrentModeID) != "" {
		snap.Mode = strings.TrimSpace(modes.CurrentModeID)
	}
	if meta != nil && meta.Antigravity != nil && meta.Antigravity.Tier != nil {
		snap.TierName = strings.TrimSpace(meta.Antigravity.Tier.Name)
	}
	for _, opt := range opts {
		switch strings.TrimSpace(opt.ID) {
		case "model":
			snap.Model = strings.TrimSpace(opt.CurrentValue)
		case "thought_level":
			snap.Effort = strings.TrimSpace(opt.CurrentValue)
		case "mode":
			if strings.TrimSpace(opt.CurrentValue) != "" {
				snap.Mode = strings.TrimSpace(opt.CurrentValue)
			}
		}
	}
}
