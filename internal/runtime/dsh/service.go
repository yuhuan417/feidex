// Package dshruntime owns the frontend-scoped DSH Web bridge connection,
// live session subscriptions, bidirectional turn sync, and interactive
// request lifecycle.
package dshruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	dshadapter "feidex/internal/adapter/backend/dsh"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	domainmodelconfig "feidex/internal/domain/modelconfig"
	domainsubmission "feidex/internal/domain/submission"
	domainturn "feidex/internal/domain/turn"
	"feidex/internal/dshrpc"
	appruntime "feidex/internal/runtime"
)

const defaultRPCTimeout = 30 * time.Second

// LifecycleDeps connects DSH turn/session events to application lifecycle owners.
type LifecycleDeps struct {
	BindDSHSessionThread  func(sessionKey, turnID, threadID string)
	AdoptExternalTurn     func(sessionKey, threadID, turnID, sourceKind, promptPreview string) *domainsubmission.Submission
	FinishTurn            func(threadID, turnID, status string)
	FinishSteerSubmission func(submissionID, status string)
	FailDSHSessionWork    func(sessionKey, threadID string, err error)
}

// TurnStreamPort is the presentation boundary used by the DSH runtime.
type TurnStreamPort interface {
	NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem)
	RecordTurnError(threadID, turnID, message string)
	CompleteTurnItem(ctx context.Context, threadID, turnID string, item turnitem.ProtocolItem)
}

// UsageDeps records DSH token and context usage metrics.
type UsageDeps struct {
	RecordThreadUsage func(threadID string, usage domainturn.ClaudeThreadUsage)
}

// InteractiveDeps delivers and resolves DSH approval and user-question cards.
type InteractiveDeps struct {
	DeliverApproval     func(ctx context.Context, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification)
	DeliverUserQuestion func(ctx context.Context, sessionKey, threadID, turnID string, req dshrpc.InteractionRequestNotification)
	ResolveInteraction  func(requestID, sessionKey, threadID, source, outcome string)
}

// SessionDeps resolves desired model/permission settings and records acknowledgements.
type SessionDeps struct {
	ResolveDesiredModel      func(sessionKey string) domainmodelconfig.Snapshot
	ResolveDesiredPermission func(sessionKey string) string
	AcknowledgeModelConfig   func(sessionKey string, snap domainmodelconfig.Snapshot, applyErr string)
	LookupSubmission         func(submissionID string) *domainsubmission.Submission
}

// Deps holds all narrow ports injected into the DSH runtime service.
type Deps struct {
	Context     func() context.Context
	Cfg         config.DSHConfig
	Lifecycle   LifecycleDeps
	TurnStream  TurnStreamPort
	Usage       UsageDeps
	Interactive InteractiveDeps
	Session     SessionDeps
	AsyncRunner func(func())
}

type sessionState struct {
	SessionKey  string
	SessionID   string
	WorkspaceID string
	LastSeq     int

	ActiveTurnNumber int
	ActiveTurnID     string

	PendingSubmissionID string
	PendingRequestID    string
	PendingModelSnap    domainmodelconfig.Snapshot

	SteerSubmissionByReq map[string]string
	ActiveSteerSubIDs    []string

	PendingFinalText   string
	PendingFinalItemID string
	ToolCallByID       map[string]dshadapter.DecodedToolCall

	ExternalTurnAdopted bool
	ExternalTurnPending bool
}

// Service implements appruntime.DSHCore over a frontend-scoped dshrpc.Client.
type Service struct {
	deps Deps

	mu             sync.Mutex
	cfg            config.DSHConfig
	client         *dshrpc.Client
	starter        *backendStarter
	status         appruntime.DSHBridgeStatus
	sessionsByKey  map[string]*sessionState
	sessionKeyByID map[string]string
	closed         bool
}

// NewService constructs a DSH runtime service for one Feishu frontend.
func NewService(deps Deps) *Service {
	socketPath := dshrpc.ResolveSocketPath(deps.Cfg.SocketPath)
	return &Service{
		deps:    deps,
		cfg:     deps.Cfg,
		starter: starterFor(socketPath),
		status: appruntime.DSHBridgeStatus{
			SocketPath: socketPath,
		},
		sessionsByKey:  make(map[string]*sessionState),
		sessionKeyByID: make(map[string]string),
	}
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

func (s *Service) UpdateConfig(cfg config.DSHConfig) {
	socketPath := dshrpc.ResolveSocketPath(cfg.SocketPath)
	starter := starterFor(socketPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	s.starter = starter
	s.status.SocketPath = socketPath
}

func (s *Service) Status() appruntime.DSHBridgeStatus {
	s.mu.Lock()
	status := s.status
	cfg := s.cfg
	starter := s.starter
	s.mu.Unlock()
	if strings.TrimSpace(status.SocketPath) == "" {
		status.SocketPath = dshrpc.ResolveSocketPath(cfg.SocketPath)
	}
	status.AutoStart = appruntime.DSHStartStatus{Enabled: cfg.AutoStartEnabled()}
	if starter != nil {
		status.AutoStart = starter.status(cfg)
	}
	return status
}

func (s *Service) ensureClient(ctx context.Context) (*dshrpc.Client, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("dsh runtime is closed")
	}
	if s.client != nil && !s.client.Closed() {
		c := s.client
		s.mu.Unlock()
		return c, nil
	}
	socketPath := dshrpc.ResolveSocketPath(s.cfg.SocketPath)
	cfg := s.cfg
	starter := s.starter
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}

	client, err := s.dial(ctx, socketPath)
	if err != nil {
		var startErr error
		if starter != nil && dshrpc.IsBridgeUnavailable(err) {
			startErr = starter.ensureStarted(ctx, cfg)
			if startErr == nil {
				client, err = s.dial(ctx, socketPath)
			}
		}
		if err != nil {
			s.markDisconnected(socketPath, err)
			return nil, newBridgeUnavailableError(connectionFailureError(socketPath, err, startErr))
		}
	}

	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	initRes, err := client.Initialize(initCtx)
	if err != nil {
		_ = client.Close()
		s.markDisconnected(socketPath, err)
		return nil, newBridgeUnavailableError(fmt.Errorf("DSH Web Bridge 初始化失败: %w", err))
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = client.Close()
		return nil, errors.New("dsh runtime is closed")
	}
	if s.client != nil && !s.client.Closed() {
		existing := s.client
		s.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	s.client = client
	s.status = appruntime.DSHBridgeStatus{
		Connected:               true,
		SocketPath:              socketPath,
		ProtocolVersion:         initRes.ProtocolVersion,
		BridgeVersion:           initRes.BridgeVersion,
		PID:                     initRes.PID,
		WebURL:                  initRes.WebURL,
		DefaultPermissionPreset: initRes.DefaultPermissionPreset,
		Capabilities:            initRes.Capabilities,
	}
	resubList := make([]struct {
		id      string
		lastSeq int
	}, 0, len(s.sessionsByKey))
	for _, st := range s.sessionsByKey {
		if strings.TrimSpace(st.SessionID) != "" {
			resubList = append(resubList, struct {
				id      string
				lastSeq int
			}{id: st.SessionID, lastSeq: st.LastSeq})
		}
	}
	s.mu.Unlock()

	if len(resubList) > 0 {
		resubCtx, resubCancel := context.WithTimeout(ctx, 10*time.Second)
		defer resubCancel()
		for _, item := range resubList {
			after := item.lastSeq
			_, _ = client.SessionSubscribe(resubCtx, dshrpc.SessionSubscribeParams{
				SessionID: item.id,
				AfterSeq:  &after,
			})
		}
	}
	return client, nil
}

func (s *Service) dial(ctx context.Context, socketPath string) (*dshrpc.Client, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var created atomic.Pointer[dshrpc.Client]
	client, err := dshrpc.Dial(dialCtx, dshrpc.ClientOptions{
		SocketPath:     socketPath,
		OnNotification: s.handleNotification,
		OnTransportFailure: func(err error) {
			c := created.Load()
			if c == nil {
				return
			}
			s.handleTransportFailureFor(c, err)
		},
	})
	if err != nil {
		return nil, err
	}
	created.Store(client)
	return client, nil
}

func (s *Service) markDisconnected(socketPath string, err error) {
	s.mu.Lock()
	s.status.Connected = false
	s.status.SocketPath = socketPath
	if err != nil {
		s.status.LastError = err.Error()
	}
	s.mu.Unlock()
}

// bridgeUnavailableError keeps the transport detail while marking the failure
// as a backend availability problem: callers must retry the same durable
// session instead of replacing it with a fresh one.
type bridgeUnavailableError struct {
	err error
}

func newBridgeUnavailableError(err error) error {
	if err == nil {
		return nil
	}
	return &bridgeUnavailableError{err: err}
}

func (e *bridgeUnavailableError) Error() string { return e.err.Error() }

func (e *bridgeUnavailableError) Unwrap() error { return e.err }

func (e *bridgeUnavailableError) Is(target error) bool {
	return target == domainbackend.ErrBackendUnavailable
}

func connectionFailureError(socketPath string, dialErr, startErr error) error {
	switch {
	case startErr == nil:
		return fmt.Errorf("无法连接 DSH Web Bridge (%s): %w", socketPath, dialErr)
	case errors.Is(startErr, ErrAutoStartDisabled):
		return fmt.Errorf("无法连接 DSH Web Bridge (%s): %w（DSH 后端未运行，且自动启动已禁用；请手动运行 `npx @deepseek-ai/dsh@latest web`，或在 config.toml 设置 `[dsh] auto_start = true`）", socketPath, dialErr)
	case errors.Is(startErr, ErrBackendStarting), errors.Is(startErr, context.DeadlineExceeded), errors.Is(startErr, context.Canceled):
		return fmt.Errorf("无法连接 DSH Web Bridge (%s): %w；%v", socketPath, dialErr, startErr)
	default:
		return fmt.Errorf("无法连接 DSH Web Bridge (%s): %w；自动启动失败：%v", socketPath, dialErr, startErr)
	}
}

func (s *Service) Probe(ctx context.Context) (appruntime.DSHBridgeStatus, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return s.Status(), err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := client.Ping(pingCtx); err != nil {
		s.mu.Lock()
		s.status.Connected = false
		s.status.LastError = err.Error()
		if s.client == client {
			s.client = nil
		}
		s.mu.Unlock()
		_ = client.Close()
		return s.Status(), err
	}
	return s.Status(), nil
}

func (s *Service) Reconnect(ctx context.Context) (appruntime.DSHBridgeStatus, error) {
	s.mu.Lock()
	old := s.client
	s.client = nil
	s.status.Connected = false
	s.mu.Unlock()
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
	s.mu.Unlock()
	if client != nil {
		return client.Close()
	}
	return nil
}

func (s *Service) handleTransportFailureFor(client *dshrpc.Client, err error) {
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
		if st.ActiveTurnID != "" || st.PendingSubmissionID != "" {
			affected = append(affected, struct{ key, id string }{key: st.SessionKey, id: st.SessionID})
			st.ActiveTurnID = ""
			st.ActiveTurnNumber = 0
			st.PendingSubmissionID = ""
			st.PendingRequestID = ""
			st.PendingFinalText = ""
			st.PendingFinalItemID = ""
			st.ExternalTurnAdopted = false
			st.ExternalTurnPending = false
		}
	}
	s.mu.Unlock()

	if s.deps.Lifecycle.FailDSHSessionWork != nil {
		for _, item := range affected {
			s.deps.Lifecycle.FailDSHSessionWork(item.key, item.id, err)
		}
	}
}

func (s *Service) ListSessions(ctx context.Context, cwd string, includeAll bool) ([]dshrpc.SessionSummary, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	filterCwd := strings.TrimSpace(cwd)
	if includeAll {
		filterCwd = ""
	}
	res, err := client.SessionList(ctx, dshrpc.SessionListParams{
		CWD:             filterCwd,
		IncludeArchived: includeAll,
		Limit:           100,
	})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (s *Service) ReadSession(ctx context.Context, sessionID string) (dshrpc.SessionReadResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.SessionReadResult{}, err
	}
	return client.SessionRead(ctx, dshrpc.SessionReadParams{SessionID: strings.TrimSpace(sessionID)})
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

	var resolvedID string
	var cursor int
	var projections dshrpc.SessionProjections

	if sessionID == "" {
		var modelSel *dshrpc.ModelSelection
		if sel := s.resolveModelSelection(ctx, client, sessionKey, modelRef); sel != nil {
			modelSel = sel
		}
		permPreset := s.resolvePermissionPreset(sessionKey)
		createRes, err := client.SessionCreate(ctx, dshrpc.SessionCreateParams{
			CWD:              cwd,
			AgentPreset:      strings.TrimSpace(s.cfg.AgentPreset),
			PermissionPreset: permPreset,
			ModelSelection:   modelSel,
		})
		if err != nil {
			return "", err
		}
		resolvedID = strings.TrimSpace(createRes.SessionID)
		cursor = createRes.Cursor
		projections = createRes.Projections
	} else {
		resumeRes, err := client.SessionResume(ctx, dshrpc.SessionResumeParams{
			SessionID:   sessionID,
			ExpectedCWD: cwd,
		})
		if err != nil {
			return "", err
		}
		resolvedID = strings.TrimSpace(resumeRes.SessionID)
		cursor = resumeRes.Cursor
		projections = resumeRes.Projections
	}

	subRes, err := client.SessionSubscribe(ctx, dshrpc.SessionSubscribeParams{
		SessionID: resolvedID,
	})
	if err != nil {
		return "", err
	}
	if subRes.Cursor > cursor {
		cursor = subRes.Cursor
	}

	s.mu.Lock()
	if prev, ok := s.sessionsByKey[sessionKey]; ok && prev.SessionID != "" && prev.SessionID != resolvedID {
		delete(s.sessionKeyByID, prev.SessionID)
		oldID := prev.SessionID
		s.runAsync(func() {
			_ = client.SessionUnsubscribe(s.baseCtx(), oldID)
		})
	}
	st := &sessionState{
		SessionKey:           sessionKey,
		SessionID:            resolvedID,
		WorkspaceID:          wsID,
		LastSeq:              cursor,
		SteerSubmissionByReq: make(map[string]string),
		ToolCallByID:         make(map[string]dshadapter.DecodedToolCall),
	}
	s.sessionsByKey[sessionKey] = st
	s.sessionKeyByID[resolvedID] = sessionKey
	s.mu.Unlock()

	s.recordProjectionsUsage(resolvedID, projections)
	return resolvedID, nil
}

func (s *Service) ForkSession(ctx context.Context, sessionKey string, ws *config.Workspace, sourceSessionID, modelRef string) (string, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	forkRes, err := client.SessionFork(ctx, dshrpc.SessionForkParams{
		SessionID: strings.TrimSpace(sourceSessionID),
	})
	if err != nil {
		return "", err
	}
	return s.EnsureSession(ctx, sessionKey, ws, forkRes.SessionID, modelRef)
}

func (s *Service) ResetSession(sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	s.mu.Lock()
	st, ok := s.sessionsByKey[sessionKey]
	if ok {
		delete(s.sessionsByKey, sessionKey)
		if st.SessionID != "" {
			delete(s.sessionKeyByID, st.SessionID)
		}
	}
	client := s.client
	s.mu.Unlock()
	if ok && st.SessionID != "" && client != nil && !client.Closed() {
		_ = client.SessionUnsubscribe(s.baseCtx(), st.SessionID)
	}
	return nil
}

func (s *Service) StartTurn(ctx context.Context, sessionKey, submissionID, threadID, prompt string, imagePaths []string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)

	st, err := s.requireSubscribedSession(ctx, client, sessionKey, threadID)
	if err != nil {
		return err
	}

	var skills []domainsubmission.SubmissionSkill
	if s.deps.Session.LookupSubmission != nil {
		if sub := s.deps.Session.LookupSubmission(submissionID); sub != nil {
			skills = sub.Skills
		}
	}
	parts, err := dshadapter.BuildPromptContent(prompt, skills, imagePaths)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return errors.New("prompt content is empty")
	}

	var modelSnap domainmodelconfig.Snapshot
	var modelSel *dshrpc.ModelSelection
	if s.deps.Session.ResolveDesiredModel != nil {
		modelSnap = s.deps.Session.ResolveDesiredModel(sessionKey)
		modelSel = s.resolveModelSelection(ctx, client, sessionKey, modelSnap.Model)
		if modelSel != nil && strings.TrimSpace(modelSnap.Effort) != "" {
			modelSel.ReasoningEffort = strings.TrimSpace(modelSnap.Effort)
		}
	}
	permPreset := s.resolvePermissionPreset(sessionKey)
	requestID := "feidex-" + strings.TrimSpace(submissionID)

	s.mu.Lock()
	st.PendingSubmissionID = strings.TrimSpace(submissionID)
	st.PendingRequestID = requestID
	st.PendingModelSnap = modelSnap
	st.ExternalTurnAdopted = false
	st.ExternalTurnPending = false
	s.mu.Unlock()

	_, err = client.SessionPrompt(ctx, dshrpc.SessionPromptParams{
		SessionID:        st.SessionID,
		RequestID:        requestID,
		Mode:             "queue",
		Content:          parts,
		ModelSelection:   modelSel,
		PermissionPreset: permPreset,
	})
	if err != nil {
		s.mu.Lock()
		if st.PendingRequestID == requestID {
			st.PendingSubmissionID = ""
			st.PendingRequestID = ""
		}
		s.mu.Unlock()
		if s.deps.Session.AcknowledgeModelConfig != nil && modelSel != nil {
			s.deps.Session.AcknowledgeModelConfig(sessionKey, modelSnap, err.Error())
		}
		return err
	}

	if s.deps.Session.AcknowledgeModelConfig != nil {
		ackSnap := modelSnap
		ackSnap.Valid = true
		ackSnap.Backend = domainbackend.BackendDSH
		if modelSel != nil {
			ackSnap.Model = dshrpc.FormatModelRef(modelSel.Provider, modelSel.Model)
			ackSnap.Effort = modelSel.ReasoningEffort
		}
		s.deps.Session.AcknowledgeModelConfig(sessionKey, ackSnap, "")
	}
	return nil
}

func (s *Service) StartSteerTurn(ctx context.Context, sessionKey, submissionID, threadID, expectedTurnID, prompt string, imagePaths []string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	st, err := s.requireSubscribedSession(ctx, client, strings.TrimSpace(sessionKey), strings.TrimSpace(threadID))
	if err != nil {
		return err
	}
	var skills []domainsubmission.SubmissionSkill
	if s.deps.Session.LookupSubmission != nil {
		if sub := s.deps.Session.LookupSubmission(submissionID); sub != nil {
			skills = sub.Skills
		}
	}
	parts, err := dshadapter.BuildPromptContent(prompt, skills, imagePaths)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return errors.New("steer content is empty")
	}

	s.mu.Lock()
	expectedTurn := st.ActiveTurnNumber
	if expectedTurnID != "" && st.ActiveTurnID != "" && strings.TrimSpace(expectedTurnID) != st.ActiveTurnID {
		s.mu.Unlock()
		return fmt.Errorf("expected turn %s does not match active turn %s", expectedTurnID, st.ActiveTurnID)
	}
	requestID := "feidex-steer-" + strings.TrimSpace(submissionID)
	st.SteerSubmissionByReq[requestID] = strings.TrimSpace(submissionID)
	st.ActiveSteerSubIDs = append(st.ActiveSteerSubIDs, strings.TrimSpace(submissionID))
	s.mu.Unlock()

	_, err = client.SessionPrompt(ctx, dshrpc.SessionPromptParams{
		SessionID:    st.SessionID,
		RequestID:    requestID,
		Mode:         "steer",
		ExpectedTurn: expectedTurn,
		Content:      parts,
	})
	if err != nil {
		s.mu.Lock()
		delete(st.SteerSubmissionByReq, requestID)
		s.mu.Unlock()
		return err
	}
	return nil
}

func (s *Service) Interrupt(ctx context.Context, sessionKey string) error {
	s.mu.Lock()
	st := s.sessionsByKey[strings.TrimSpace(sessionKey)]
	var (
		sessionID string
		hasActive bool
	)
	if st != nil {
		sessionID = st.SessionID
		hasActive = strings.TrimSpace(st.ActiveTurnID) != "" || strings.TrimSpace(st.PendingSubmissionID) != ""
	}
	s.mu.Unlock()
	if sessionID == "" || !hasActive {
		return nil
	}
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	_, err = client.SessionCancel(ctx, dshrpc.SessionCancelParams{
		SessionID:  sessionID,
		ClearInbox: true,
	})
	return err
}

// HasActiveTurn reports whether the DSH runtime currently tracks an active or
// starting turn for sessionKey.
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
	return strings.TrimSpace(st.ActiveTurnID) != "" || strings.TrimSpace(st.PendingSubmissionID) != ""
}

func (s *Service) ModelCatalog(ctx context.Context) (dshrpc.ModelCatalogResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.ModelCatalogResult{}, err
	}
	return client.ModelCatalog(ctx)
}

func (s *Service) SetModel(ctx context.Context, sessionKey, modelRef string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	sel := s.resolveModelSelection(ctx, client, sessionKey, modelRef)
	if sel == nil {
		return nil
	}
	sessionID := s.sessionIDForKey(sessionKey)
	_, err = client.ModelSelect(ctx, dshrpc.ModelSelectParams{
		SessionID:       sessionID,
		Provider:        sel.Provider,
		Model:           sel.Model,
		ReasoningEffort: sel.ReasoningEffort,
	})
	return err
}

func (s *Service) SetEffort(ctx context.Context, sessionKey, effort string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	var desiredModel string
	if s.deps.Session.ResolveDesiredModel != nil {
		desiredModel = s.deps.Session.ResolveDesiredModel(sessionKey).Model
	}
	sel := s.resolveModelSelection(ctx, client, sessionKey, desiredModel)
	if sel == nil {
		return nil
	}
	sel.ReasoningEffort = strings.TrimSpace(effort)
	sessionID := s.sessionIDForKey(sessionKey)
	_, err = client.ModelSelect(ctx, dshrpc.ModelSelectParams{
		SessionID:       sessionID,
		Provider:        sel.Provider,
		Model:           sel.Model,
		ReasoningEffort: sel.ReasoningEffort,
	})
	return err
}

func (s *Service) PermissionCatalog(ctx context.Context) (dshrpc.PermissionCatalogResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.PermissionCatalogResult{}, err
	}
	return client.PermissionCatalog(ctx)
}

func (s *Service) SetPermissionMode(ctx context.Context, sessionKey, preset string) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	sessionID := s.sessionIDForKey(sessionKey)
	preset = strings.TrimSpace(preset)
	if sessionID == "" || preset == "" || strings.EqualFold(preset, "default") || strings.EqualFold(preset, "inherit") {
		return nil
	}
	_, err = client.PermissionSet(ctx, sessionID, preset)
	return err
}

func (s *Service) PlanGet(ctx context.Context, sessionID string) (dshrpc.PlanStateResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.PlanStateResult{}, err
	}
	return client.PlanGet(ctx, strings.TrimSpace(sessionID))
}

func (s *Service) PlanSet(ctx context.Context, sessionID string, enabled bool) (dshrpc.PlanStateResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.PlanStateResult{}, err
	}
	return client.PlanSet(ctx, strings.TrimSpace(sessionID), enabled)
}

func (s *Service) GoalGet(ctx context.Context, sessionID string) (*dshrpc.GoalView, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.GoalGet(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	return res.Goal, nil
}

func (s *Service) GoalCreate(ctx context.Context, sessionID, objective string, replace bool) (*dshrpc.GoalView, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.GoalCreate(ctx, strings.TrimSpace(sessionID), objective, replace)
	if err != nil {
		return nil, err
	}
	return res.Goal, nil
}

func (s *Service) GoalEdit(ctx context.Context, sessionID, objective string) (*dshrpc.GoalView, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.GoalEdit(ctx, strings.TrimSpace(sessionID), objective)
	if err != nil {
		return nil, err
	}
	return res.Goal, nil
}

func (s *Service) GoalPause(ctx context.Context, sessionID string) (*dshrpc.GoalView, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.GoalPause(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	return res.Goal, nil
}

func (s *Service) GoalResume(ctx context.Context, sessionID string) (*dshrpc.GoalView, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.GoalResume(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	return res.Goal, nil
}

func (s *Service) GoalClear(ctx context.Context, sessionID string) (bool, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return false, err
	}
	res, err := client.GoalClear(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return false, err
	}
	return res.Cleared, nil
}

func (s *Service) Compact(ctx context.Context, sessionID string) (dshrpc.CompactResult, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return dshrpc.CompactResult{}, err
	}
	return client.CompactStart(ctx, strings.TrimSpace(sessionID))
}

func (s *Service) SkillsList(ctx context.Context, sessionID, cwd string) ([]dshrpc.SkillEntry, error) {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := client.SkillsList(ctx, strings.TrimSpace(sessionID), strings.TrimSpace(cwd))
	if err != nil {
		return nil, err
	}
	return res.Skills, nil
}

func (s *Service) ResolveApproval(requestID, outcome string) error {
	ctx, cancel := context.WithTimeout(s.baseCtx(), defaultRPCTimeout)
	defer cancel()
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	_, err = client.InteractionReply(ctx, dshrpc.InteractionReplyParams{
		RequestID: strings.TrimSpace(requestID),
		Outcome:   strings.TrimSpace(outcome),
	})
	return err
}

func (s *Service) ResolveUserInput(requestID string, answers []dshrpc.AskUserQuestionAnswerItem) error {
	ctx, cancel := context.WithTimeout(s.baseCtx(), defaultRPCTimeout)
	defer cancel()
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	_, err = client.InteractionReply(ctx, dshrpc.InteractionReplyParams{
		RequestID: strings.TrimSpace(requestID),
		Answers:   answers,
	})
	return err
}

func (s *Service) AnswerAsyncQuestion(ctx context.Context, sessionID, callID string, answers []dshrpc.AskUserQuestionAnswerItem) error {
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	_, err = client.UserQuestionAnswer(ctx, dshrpc.UserQuestionAnswerParams{
		SessionID: strings.TrimSpace(sessionID),
		CallID:    strings.TrimSpace(callID),
		Answers:   answers,
	})
	return err
}

func (s *Service) CancelPending(requestID, _ string) error {
	ctx, cancel := context.WithTimeout(s.baseCtx(), defaultRPCTimeout)
	defer cancel()
	client, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	_, err = client.InteractionReply(ctx, dshrpc.InteractionReplyParams{
		RequestID: strings.TrimSpace(requestID),
		Cancelled: true,
		Outcome:   "cancelled",
	})
	return err
}

// ---------- Internal helpers ----------

func (s *Service) sessionIDForKey(sessionKey string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.sessionsByKey[strings.TrimSpace(sessionKey)]; ok {
		return st.SessionID
	}
	return ""
}

func (s *Service) requireSubscribedSession(ctx context.Context, client *dshrpc.Client, sessionKey, sessionID string) (*sessionState, error) {
	s.mu.Lock()
	if st, ok := s.sessionsByKey[sessionKey]; ok && (sessionID == "" || st.SessionID == sessionID) {
		s.mu.Unlock()
		return st, nil
	}
	s.mu.Unlock()

	if sessionID == "" {
		return nil, errors.New("dsh session not initialized")
	}
	subRes, err := client.SessionSubscribe(ctx, dshrpc.SessionSubscribeParams{SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	st := &sessionState{
		SessionKey:           sessionKey,
		SessionID:            sessionID,
		LastSeq:              subRes.Cursor,
		SteerSubmissionByReq: make(map[string]string),
		ToolCallByID:         make(map[string]dshadapter.DecodedToolCall),
	}
	s.sessionsByKey[sessionKey] = st
	s.sessionKeyByID[sessionID] = sessionKey
	s.mu.Unlock()
	return st, nil
}

func (s *Service) resolvePermissionPreset(sessionKey string) string {
	if s.deps.Session.ResolveDesiredPermission != nil {
		p := strings.TrimSpace(s.deps.Session.ResolveDesiredPermission(sessionKey))
		if p != "" && !strings.EqualFold(p, "default") && !strings.EqualFold(p, "inherit") {
			return p
		}
	}
	p := strings.TrimSpace(s.cfg.PermissionMode)
	if strings.EqualFold(p, "default") || strings.EqualFold(p, "inherit") {
		return ""
	}
	return p
}

func (s *Service) resolveModelSelection(ctx context.Context, client *dshrpc.Client, sessionKey, modelRef string) *dshrpc.ModelSelection {
	modelRef = strings.TrimSpace(modelRef)
	if modelRef == "" || strings.EqualFold(modelRef, "default") {
		return nil
	}
	provider, model := dshrpc.ParseModelRef(modelRef)
	if provider != "" && model != "" {
		sel := &dshrpc.ModelSelection{Provider: provider, Model: model}
		if s.deps.Session.ResolveDesiredModel != nil {
			sel.ReasoningEffort = strings.TrimSpace(s.deps.Session.ResolveDesiredModel(sessionKey).Effort)
		}
		return sel
	}
	// Resolve bare model ID against live DSH catalog.
	catalog, err := client.ModelCatalog(ctx)
	if err != nil {
		return nil
	}
	for _, group := range catalog.Groups {
		for _, item := range group.Models {
			if item.ID == model {
				sel := &dshrpc.ModelSelection{Provider: group.ID, Model: item.ID}
				if s.deps.Session.ResolveDesiredModel != nil {
					sel.ReasoningEffort = strings.TrimSpace(s.deps.Session.ResolveDesiredModel(sessionKey).Effort)
				}
				return sel
			}
		}
	}
	if catalog.Default != nil && catalog.Default.Provider != "" {
		sel := &dshrpc.ModelSelection{Provider: catalog.Default.Provider, Model: model}
		if s.deps.Session.ResolveDesiredModel != nil {
			sel.ReasoningEffort = strings.TrimSpace(s.deps.Session.ResolveDesiredModel(sessionKey).Effort)
		}
		return sel
	}
	return nil
}

func (s *Service) recordProjectionsUsage(sessionID string, proj dshrpc.SessionProjections) {
	if s.deps.Usage.RecordThreadUsage == nil || proj.TokenUsage == nil {
		return
	}
	var ctxWin int
	if proj.ContextPressure != nil && proj.ContextPressure.ContextWindow > 0 {
		ctxWin = int(proj.ContextPressure.ContextWindow)
	}
	var lastInput int64
	if proj.ContextPressure != nil && proj.ContextPressure.PressureTokens > 0 {
		lastInput = proj.ContextPressure.PressureTokens
	}
	s.deps.Usage.RecordThreadUsage(sessionID, domainturn.ClaudeThreadUsage{
		InputTokens:                   int(lastInput),
		CumulativeInputTokens:         int(proj.TokenUsage.UncachedInputTokens),
		CumulativeOutputTokens:        int(proj.TokenUsage.OutputTokens),
		CumulativeCacheReadTokens:     int(proj.TokenUsage.CacheReadTokens),
		CumulativeCacheCreationTokens: int(proj.TokenUsage.CacheWriteTokens),
		HasCumulativeUsage:            true,
		ContextWindow:                 ctxWin,
	})
}

// ---------- Notification Dispatcher ----------

func (s *Service) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "session/event":
		var ev dshrpc.SessionEventWire
		if err := json.Unmarshal(params, &ev); err != nil {
			return
		}
		s.handleSessionEvent(ev)
	case "session/error":
		var notif dshrpc.SessionErrorNotification
		if err := json.Unmarshal(params, &notif); err != nil {
			return
		}
		s.handleSessionError(notif)
	case "interaction/request":
		var req dshrpc.InteractionRequestNotification
		if err := json.Unmarshal(params, &req); err != nil {
			return
		}
		s.handleInteractionRequest(req)
	case "interaction/resolved":
		var res dshrpc.InteractionResolvedNotification
		if err := json.Unmarshal(params, &res); err != nil {
			return
		}
		s.handleInteractionResolved(res)
	}
}

func (s *Service) handleSessionEvent(ev dshrpc.SessionEventWire) {
	sessionID := strings.TrimSpace(ev.SessionID)
	s.mu.Lock()
	sessionKey := s.sessionKeyByID[sessionID]
	st := s.sessionsByKey[sessionKey]
	if st == nil {
		s.mu.Unlock()
		return
	}
	if ev.Seq <= st.LastSeq {
		s.mu.Unlock()
		return
	}
	st.LastSeq = ev.Seq
	s.mu.Unlock()

	switch ev.Type {
	case "turn/start":
		ts, ok := dshadapter.DecodeTurnStart(ev)
		if !ok {
			return
		}
		turnID := fmt.Sprintf("dsh-turn-%s-%d", sessionID, ts.Turn)
		s.mu.Lock()
		st.ActiveTurnNumber = ts.Turn
		st.ActiveTurnID = turnID
		st.PendingFinalText = ""
		st.PendingFinalItemID = ""
		st.ToolCallByID = make(map[string]dshadapter.DecodedToolCall)
		hasLocalPending := st.PendingSubmissionID != ""
		st.ExternalTurnPending = !hasLocalPending
		st.ExternalTurnAdopted = false
		s.mu.Unlock()

		if hasLocalPending && s.deps.Lifecycle.BindDSHSessionThread != nil {
			s.deps.Lifecycle.BindDSHSessionThread(sessionKey, turnID, sessionID)
		}

	case "user/message":
		msg, ok := dshadapter.DecodeUserMessage(ev)
		if !ok {
			return
		}
		s.mu.Lock()
		turnID := st.ActiveTurnID
		isLocal := msg.Source.RPCID != "" && msg.Source.RPCID == st.PendingRequestID
		if isLocal {
			st.PendingRequestID = ""
			st.PendingSubmissionID = ""
			st.ExternalTurnPending = false
			st.ExternalTurnAdopted = false
		}
		needAdopt := !isLocal && st.ExternalTurnPending && !st.ExternalTurnAdopted && turnID != "" &&
			dshadapter.IsExternalTurnTrigger(msg.Source.Kind)
		if needAdopt {
			st.ExternalTurnAdopted = true
			st.ExternalTurnPending = false
		}
		s.mu.Unlock()

		if needAdopt && s.deps.Lifecycle.AdoptExternalTurn != nil {
			sourceKind := "web"
			if msg.Source.Kind != "user" {
				sourceKind = msg.Source.Kind
			}
			preview := dshadapter.ExtractUserMessageText(msg)
			s.deps.Lifecycle.AdoptExternalTurn(sessionKey, sessionID, turnID, sourceKind, preview)
		}

	case "llm/retry":
		retry, ok := dshadapter.DecodeLLMRetry(ev)
		if !ok {
			return
		}
		s.mu.Lock()
		turnID := st.ActiveTurnID
		s.mu.Unlock()
		if turnID == "" && retry.Turn > 0 {
			turnID = fmt.Sprintf("dsh-turn-%s-%d", sessionID, retry.Turn)
		}
		if turnID == "" || s.deps.TurnStream == nil {
			return
		}
		slog.Info("DSH llm retry scheduled",
			"session_key", sessionKey,
			"session_id", sessionID,
			"turn_id", turnID,
			"turn", retry.Turn,
			"step", retry.Step,
			"provider", retry.Provider,
			"retry", retry.Retry,
			"max_retries", retry.MaxRetries,
			"mode", retry.Mode,
			"delay_ms", retry.DelayMs,
			"reason", retry.FailureReason(),
		)
		s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, buildDSHRetryItem(retry, ev.Seq))

	case "tool/call":
		tc, ok := dshadapter.DecodeToolCall(ev)
		if !ok {
			return
		}
		s.mu.Lock()
		turnID := st.ActiveTurnID
		// If a pending final assistant text preceded a new tool call, flush it as commentary first.
		prevText := st.PendingFinalText
		prevID := st.PendingFinalItemID
		st.PendingFinalText = ""
		st.PendingFinalItemID = ""
		st.ToolCallByID[tc.CallID] = tc
		s.mu.Unlock()

		if turnID == "" {
			return
		}
		if prevText != "" && s.deps.TurnStream != nil {
			s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.ProtocolItem{
				ID:   prevID,
				Type: "agent_message",
				Raw: map[string]any{
					"id":    prevID,
					"type":  "agent_message",
					"phase": "commentary",
					"text":  prevText,
				},
			})
		}
		if s.deps.TurnStream != nil {
			s.deps.TurnStream.NoteTurnItemStarted(sessionID, turnID, buildDSHToolItem(tc, nil))
		}

	case "tool/result":
		tr, ok := dshadapter.DecodeToolResult(ev)
		if !ok {
			return
		}
		s.mu.Lock()
		turnID := st.ActiveTurnID
		tc, hadCall := st.ToolCallByID[tr.Message.ToolCallID]
		s.mu.Unlock()

		if turnID == "" || s.deps.TurnStream == nil {
			return
		}
		if !hadCall {
			tc = dshadapter.DecodedToolCall{
				CallID: tr.Message.ToolCallID,
				Name:   tr.Message.ToolName,
			}
		}
		s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, buildDSHToolItem(tc, &tr))

	case "assistant/message":
		msg, ok := dshadapter.DecodeAssistantMessage(ev)
		if !ok {
			return
		}
		s.mu.Lock()
		turnID := st.ActiveTurnID
		// If an earlier assistant text was waiting, flush it as commentary before this new step.
		prevText := st.PendingFinalText
		prevID := st.PendingFinalItemID
		st.PendingFinalText = ""
		st.PendingFinalItemID = ""
		s.mu.Unlock()

		if turnID == "" {
			return
		}
		if prevText != "" && s.deps.TurnStream != nil {
			s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.ProtocolItem{
				ID:   prevID,
				Type: "agent_message",
				Raw: map[string]any{
					"id":    prevID,
					"type":  "agent_message",
					"phase": "commentary",
					"text":  prevText,
				},
			})
		}

		text, reasoning, hasToolCall := dshadapter.ExtractAssistantParts(msg)
		if reasoning != "" && s.deps.TurnStream != nil {
			reasonID := fmt.Sprintf("dsh-reason-%d", ev.Seq)
			s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.ProtocolItem{
				ID:   reasonID,
				Type: "reasoning",
				Raw: map[string]any{
					"id":   reasonID,
					"type": "reasoning",
					"text": reasoning,
				},
			})
		}
		if text != "" {
			itemID := fmt.Sprintf("dsh-msg-%d", ev.Seq)
			if hasToolCall {
				if s.deps.TurnStream != nil {
					s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.ProtocolItem{
						ID:   itemID,
						Type: "agent_message",
						Raw: map[string]any{
							"id":    itemID,
							"type":  "agent_message",
							"phase": "commentary",
							"text":  text,
						},
					})
				}
			} else {
				s.mu.Lock()
				st.PendingFinalText = text
				st.PendingFinalItemID = itemID
				s.mu.Unlock()
			}
		}

	case "turn/end":
		end, ok := dshadapter.DecodeTurnEnd(ev)
		if !ok {
			return
		}
		status, errText := dshadapter.MapTurnEndStatus(end)

		s.mu.Lock()
		turnID := st.ActiveTurnID
		if turnID == "" && end.Turn > 0 {
			turnID = fmt.Sprintf("dsh-turn-%s-%d", sessionID, end.Turn)
		}
		finalText := st.PendingFinalText
		finalID := st.PendingFinalItemID
		steerSubIDs := append([]string(nil), st.ActiveSteerSubIDs...)
		st.ActiveTurnID = ""
		st.ActiveTurnNumber = 0
		st.PendingSubmissionID = ""
		st.PendingRequestID = ""
		st.PendingFinalText = ""
		st.PendingFinalItemID = ""
		st.ActiveSteerSubIDs = nil
		st.SteerSubmissionByReq = make(map[string]string)
		st.ExternalTurnPending = false
		st.ExternalTurnAdopted = false
		s.mu.Unlock()

		if status == "failed" || errText != "" {
			slog.Warn("DSH turn ended with failure",
				"session_key", sessionKey,
				"session_id", sessionID,
				"turn_id", turnID,
				"reason_kind", end.Reason.Kind,
				"error", errText,
			)
		}
		if errText != "" && turnID != "" && s.deps.TurnStream != nil {
			s.deps.TurnStream.RecordTurnError(sessionID, turnID, errText)
		}
		if finalText != "" && turnID != "" && s.deps.TurnStream != nil {
			s.deps.TurnStream.CompleteTurnItem(s.baseCtx(), sessionID, turnID, turnitem.ProtocolItem{
				ID:   finalID,
				Type: "agent_message",
				Raw: map[string]any{
					"id":    finalID,
					"type":  "agent_message",
					"phase": "final_answer",
					"text":  finalText,
				},
			})
		}

		// Refresh durable token usage & context pressure asynchronously.
		s.runAsync(func() {
			statusCtx, cancel := context.WithTimeout(s.baseCtx(), 5*time.Second)
			defer cancel()
			client, err := s.ensureClient(statusCtx)
			if err != nil {
				return
			}
			res, err := client.SessionStatus(statusCtx, sessionID)
			if err != nil {
				return
			}
			s.recordProjectionsUsage(sessionID, res.Projections)
		})

		if s.deps.Lifecycle.FinishSteerSubmission != nil {
			for _, sid := range steerSubIDs {
				s.deps.Lifecycle.FinishSteerSubmission(sid, status)
			}
		}
		if turnID != "" && s.deps.Lifecycle.FinishTurn != nil {
			s.deps.Lifecycle.FinishTurn(sessionID, turnID, status)
		}
	}
}

func (s *Service) handleSessionError(notif dshrpc.SessionErrorNotification) {
	sessionID := strings.TrimSpace(notif.SessionID)
	s.mu.Lock()
	sessionKey := s.sessionKeyByID[sessionID]
	st := s.sessionsByKey[sessionKey]
	var turnID string
	if st != nil {
		turnID = st.ActiveTurnID
	}
	s.mu.Unlock()

	if turnID == "" && sessionID != "" && notif.Turn > 0 {
		turnID = fmt.Sprintf("dsh-turn-%s-%d", sessionID, notif.Turn)
	}
	msg := strings.TrimSpace(notif.Message)
	if msg != "" {
		slog.Warn("DSH session error",
			"session_key", sessionKey,
			"session_id", sessionID,
			"turn_id", turnID,
			"error", msg,
		)
	}
	if turnID != "" && msg != "" && s.deps.TurnStream != nil {
		s.deps.TurnStream.RecordTurnError(sessionID, turnID, msg)
	}
}

func (s *Service) handleInteractionRequest(req dshrpc.InteractionRequestNotification) {
	sessionID := strings.TrimSpace(req.SessionID)
	s.mu.Lock()
	sessionKey := s.sessionKeyByID[sessionID]
	st := s.sessionsByKey[sessionKey]
	var turnID string
	if st != nil {
		turnID = st.ActiveTurnID
	}
	s.mu.Unlock()
	if sessionKey == "" {
		return
	}
	if turnID == "" && req.Turn > 0 {
		turnID = fmt.Sprintf("dsh-turn-%s-%d", sessionID, req.Turn)
	}
	s.runAsync(func() {
		switch req.Kind {
		case "approval":
			if s.deps.Interactive.DeliverApproval != nil {
				s.deps.Interactive.DeliverApproval(s.baseCtx(), sessionKey, sessionID, turnID, req)
			}
		case "user_question":
			if s.deps.Interactive.DeliverUserQuestion != nil {
				s.deps.Interactive.DeliverUserQuestion(s.baseCtx(), sessionKey, sessionID, turnID, req)
			}
		default:
			slog.Warn("dsh unknown interaction request kind", "kind", req.Kind, "request_id", req.RequestID)
		}
	})
}

func (s *Service) handleInteractionResolved(res dshrpc.InteractionResolvedNotification) {
	sessionID := strings.TrimSpace(res.SessionID)
	s.mu.Lock()
	sessionKey := s.sessionKeyByID[sessionID]
	s.mu.Unlock()
	if s.deps.Interactive.ResolveInteraction != nil {
		s.runAsync(func() {
			s.deps.Interactive.ResolveInteraction(res.RequestID, sessionKey, sessionID, res.Source, res.Outcome)
		})
	}
}

func buildDSHToolItem(tc dshadapter.DecodedToolCall, result *dshadapter.DecodedToolResult) turnitem.ProtocolItem {
	itemID := strings.TrimSpace(tc.CallID)
	if itemID == "" {
		itemID = "dsh-tool"
	}
	toolName := strings.TrimSpace(tc.Name)
	var parsedArgs map[string]any
	if strings.TrimSpace(tc.Arguments) != "" {
		_ = json.Unmarshal([]byte(tc.Arguments), &parsedArgs)
	}

	outputText := ""
	status := "in_progress"
	if result != nil {
		outputText = dshadapter.ExtractToolResultText(*result)
		if result.Message.IsError {
			status = "failed"
		} else {
			status = "completed"
		}
	}

	switch strings.ToLower(toolName) {
	case "bash", "bash_persistent", "pwsh", "pwsh_persistent", "terminal", "shell":
		cmd := ""
		if parsedArgs != nil {
			for _, k := range []string{"command", "cmd", "script"} {
				if v, ok := parsedArgs[k].(string); ok && strings.TrimSpace(v) != "" {
					cmd = strings.TrimSpace(v)
					break
				}
			}
		}
		if cmd == "" {
			cmd = strings.TrimSpace(tc.Arguments)
		}
		raw := map[string]any{
			"id":                itemID,
			"type":              "command_execution",
			"command":           cmd,
			"status":            status,
			"aggregated_output": outputText,
		}
		// DSH shell tools require a human description of what the command
		// does. Carry it so quiet mode can show behavior instead of nothing.
		if description := dshToolArgString(parsedArgs, "description", "Description"); description != "" {
			raw["description"] = description
		}
		if workdir := dshToolArgString(parsedArgs, "workdir", "cwd", "Cwd"); workdir != "" {
			raw["cwd"] = workdir
		}
		return turnitem.ProtocolItem{
			ID:   itemID,
			Type: "command_execution",
			Raw:  raw,
		}
	case "apply_patch":
		patchText := dshToolArgString(parsedArgs, "input", "patch")
		if changes := turnitem.ApplyPatchChangeMaps(turnitem.ParseApplyPatchChanges(patchText)); len(changes) > 0 {
			raw := map[string]any{
				"id":      itemID,
				"type":    "file_change",
				"status":  status,
				"changes": changes,
				"output":  outputText,
			}
			return turnitem.ProtocolItem{
				ID:   itemID,
				Type: "file_change",
				Raw:  raw,
			}
		}
		fallthrough
	default:
		raw := map[string]any{
			"id":        itemID,
			"type":      "dynamic_tool_call",
			"tool":      toolName,
			"status":    status,
			"arguments": tc.Arguments,
			"output":    outputText,
		}
		if parsedArgs != nil {
			raw["input"] = parsedArgs
		}
		return turnitem.ProtocolItem{
			ID:   itemID,
			Type: "dynamic_tool_call",
			Raw:  raw,
		}
	}
}

func buildDSHRetryItem(retry dshadapter.DecodedLLMRetry, seq int) turnitem.ProtocolItem {
	itemID := strings.TrimSpace(retry.RetryID)
	if itemID == "" {
		itemID = fmt.Sprintf("retry-%d", seq)
	}
	itemID = "dsh-retry-" + itemID
	raw := map[string]any{
		"id":       itemID,
		"type":     "llm_retry",
		"status":   "retrying",
		"retry":    retry.Retry,
		"mode":     strings.TrimSpace(retry.Mode),
		"provider": strings.TrimSpace(retry.Provider),
		"delay_ms": retry.DelayMs,
	}
	if retry.MaxRetries > 0 {
		raw["max_retries"] = retry.MaxRetries
	}
	if reason := retry.FailureReason(); reason != "" {
		raw["reason"] = reason
	}
	if retry.Failure != nil {
		if code := strings.TrimSpace(retry.Failure.Code); code != "" {
			raw["failure_code"] = code
		}
		if retry.Failure.Status > 0 {
			raw["http_status"] = retry.Failure.Status
		}
	}
	return turnitem.ProtocolItem{
		ID:   itemID,
		Type: "llm_retry",
		Raw:  raw,
	}
}

func dshToolArgString(args map[string]any, keys ...string) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range keys {
		if value, ok := args[key].(string); ok {
			if text := strings.TrimSpace(value); text != "" {
				return text
			}
		}
	}
	return ""
}

var _ appruntime.DSHCore = (*Service)(nil)
var _ = conversation.Session{}
