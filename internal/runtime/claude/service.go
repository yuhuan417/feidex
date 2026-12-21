// Package clauderuntime provides the Claude runtime service extracted from the
// app god package. It manages Claude CLI sessions, turns, permissions, and
// interactive tool events.
package clauderuntime

import (
	"context"
	"errors"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/textutil"

	domainmodelconfig "feidex/internal/domain/modelconfig"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	appapproval "feidex/internal/adapter/feishu/approval"

	appdelivery "feidex/internal/adapter/feishu/delivery"

	apppendingforms "feidex/internal/adapter/feishu/pendingforms"

	appruntime "feidex/internal/runtime"

	appturn "feidex/internal/adapter/feishu/turn"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/claudecli"
	"feidex/internal/codexrpc"
	"feidex/internal/config"
)

// ---------------------------------------------------------------------------
// Exported state types — mirror the unexported app/ types so the service
// can work with them directly.
// ---------------------------------------------------------------------------

// SessionState holds the runtime state for a single Claude CLI session.
type SessionState struct {
	SessionKey  string
	WorkspaceID string
	Session     *claudecli.Session
	Ctx         context.Context
	Cancel      context.CancelFunc
	StartedAt   time.Time
	MCPCleanup  func()

	Mu                          sync.Mutex
	SessionID                   string
	Model                       string
	AppliedModelConfig          domainmodelconfig.Snapshot
	PreserveResumeOnFailure     bool
	AuxiliarySmallModel         string
	AuxiliarySubagentModel      string
	ReadyCh                     chan struct{}
	ReadyOnce                   sync.Once
	CurrentTurnNumber           int
	InterruptPending            bool
	Turns                       map[int]*TurnState
	BackgroundTasks             map[string]*BackgroundTaskState
	PendingBackgroundAgentCount int
	PendingWorkflowCount        int
	BackgroundWorkflow          *BackgroundWorkflowState
	LastTurnDurationMs          int64
	LastTurnBudgetTokens        int
	LastTurnBudgetLimit         int
	LastTurnBudgetNudges        int
	LastTurnMessageCount        int
	LastPlanFilePath            string
}

// BackgroundTaskTarget identifies the Feishu conversation that started a
// background Claude Agent task. The originating submission may be cleaned up
// before Claude emits task_notification, so this target intentionally stores
// the delivery fields needed after turn completion.
type BackgroundTaskTarget struct {
	SessionKey       string
	SubmissionID     string
	WorkspaceID      string
	ChatID           string
	TriggerMessageID string
	UserID           string
	ThreadID         string
	TurnID           string
	TaskID           string
	ToolUseID        string
	TaskType         string
	Description      string
	Ambient          bool
	IsBackgrounded   bool
}

// BackgroundTaskState tracks one background task until its completion
// notification is delivered.
type BackgroundTaskState struct {
	Target                 BackgroundTaskTarget
	Completion             *claudecli.BackgroundTaskEvent
	Notified               bool
	Live                   bool
	ConsumedByContinuation bool
}

type BackgroundWorkflowState struct {
	SubmissionID       string
	ThreadID           string
	TurnID             string
	SteerSubmissionIDs []string
	SteerInputs        []BackgroundWorkflowSteerInput
	Waiting            bool
	Continuing         bool
}

type BackgroundWorkflowSteerInput struct {
	SubmissionID string
	Text         string
}

// TurnState holds the runtime state for a single turn within a session.
type TurnState struct {
	TurnNumber int
	TurnID     string
	Thinking   string

	LastAssistantText        string
	LastTextChunks           []appdelivery.SentReplyChunk
	DeliveredAnyText         bool
	SuppressFailedCompletion bool

	// SteerSubmissionID is set when this turn was created to send a steer
	// message. The steer submission shares this turn's conversation round
	// and is finalized together with the turn.
	SteerSubmissionID string
}

// PendingInteraction represents a pending interactive request (approval,
// question, plan feedback) waiting for user response.
type PendingInteraction struct {
	Kind                     string
	Session                  *SessionState
	Tool                     string
	SessionPermissionUpdates []SessionPermissionUpdate
	RespCh                   chan PendingResponse
}

// PendingResponse is the response sent back through a PendingInteraction channel.
type PendingResponse struct {
	Approval *claudecli.PermissionResponse
	Answers  map[string]string
	Feedback string
	Err      error
}

// InteractionTarget is the Feishu delivery anchor for an interactive request.
//
// Background agents keep running after the turn that spawned them completes,
// so a permission or question request can arrive when no submission is left
// to deliver it. The anchor is captured while the turn is still live and
// reused afterwards. A nil Submission means the request is detached from any
// live turn: the card is still delivered and answerable because the
// Claude-side request stays open until its control response is written.
type InteractionTarget struct {
	SessionKey       string
	WorkspaceID      string
	ChatID           string
	TriggerMessageID string
	UserID           string
	ThreadID         string
	TurnID           string
	Submission       *domainsubmission.Submission
}

// Detached reports whether the request outlived the submission that produced it.
func (t InteractionTarget) Detached() bool {
	return t.Submission == nil
}

type LifecycleDeps struct {
	BindClaudeSessionThread       func(sessionKey, turnID, threadID string)
	FinishTurn                    func(threadID, turnID, status string)
	FinishSteerSubmission         func(submissionID, status string)
	SuspendTurnForBackgroundTasks func(threadID, turnID string) bool
	FailBackgroundWorkflow        func(sessionKey, threadID, submissionID, message string)
	CancelBackgroundWorkflow      func(sessionKey, threadID, submissionID string)
	FailClaudeSessionWork         func(sessionKey, threadID string, err error)
	FailBackendActiveWork         func(backend, sessionKey, threadID, message string)
}

type TurnStreamDeps struct {
	Port TurnStreamPort
}

// TurnStreamPort is the presentation boundary used by the Claude runtime.
type TurnStreamPort interface {
	NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem)
	UpdateInFlightTurnItem(ctx context.Context, threadID, turnID, itemID string, item turnitem.ProtocolItem)
	RecordTurnError(threadID, turnID, message string)
	CompleteTurnItem(ctx context.Context, threadID, turnID, itemID string, item turnitem.ProtocolItem)
	PrepareTurnStreamQuietBoundary(turnID string) string
	PrepareTurnStreamQuietUpdate(sessionKey string, sub *domainsubmission.Submission, threadID, itemID string, item turnitem.ProtocolItem, workspaceCwd string) appturn.QuietWorkingCardOp
	MarkTurnStreamFinal(turnID string)
}

type UsageDeps struct {
	RecordClaudeThreadUsage       func(threadID string, usage claudecli.TurnUsage)
	RecordTurnTokenUsage          func(threadID, turnID string, usage codexrpc.ThreadTokenUsage)
	RecordTurnContextUsagePercent func(turnID string, percent float64)
	TurnFinalFooterLines          func(turnID string, completedAt time.Time) []string
}

type DeliveryDeps struct {
	ExecuteQuietWorkingCardOp      func(ctx context.Context, sub *domainsubmission.Submission, op appturn.QuietWorkingCardOp)
	UpdateOutputSegment            func(ctx context.Context, threadID, turnID, body, reuseMessageID string) ([]appdelivery.SentReplyChunk, bool)
	FinalizeOutputSegment          func(ctx context.Context, threadID, turnID, body string) bool
	SendFinalMessages              func(ctx context.Context, sub *domainsubmission.Submission, text string, footerLines []string, inThread bool, reuseMessageIDs []string) []appdelivery.SentReplyChunk
	ReplyInThread                  func(sub *domainsubmission.Submission) bool
	SendBackgroundTaskNotification func(context.Context, BackgroundTaskTarget, claudecli.BackgroundTaskEvent)
	ContinueBackgroundWorkflow     func(context.Context, string, string, string, string) error
}

type InteractiveDeps struct {
	SendClaudeApprovalCard      func(requestID, sessionKey string, sub *domainsubmission.Submission, presentation appapproval.Presentation) error
	SendClaudeUserInputCard     func(requestID, sessionKey string, sub *domainsubmission.Submission, payload apppendingforms.ToolUserInputPayload) error
	SendClaudeUserInputFormCard func(requestID, sessionKey string, sub *domainsubmission.Submission, payload apppendingforms.ToolUserInputPayload) error
	SendClaudePlanModeCard      func(requestID, sessionKey string, sub *domainsubmission.Submission, threadID, turnID, body string) error
	// Detached variants deliver cards for requests whose producing turn is
	// already gone (background agents outlive their parent submission).
	SendDetachedApprovalCard      func(requestID string, target InteractionTarget, presentation appapproval.Presentation) error
	SendDetachedUserInputCard     func(requestID string, target InteractionTarget, payload apppendingforms.ToolUserInputPayload) error
	SendDetachedUserInputFormCard func(requestID string, target InteractionTarget, payload apppendingforms.ToolUserInputPayload) error
	SendDetachedPlanModeCard      func(requestID string, target InteractionTarget, body string) error
	// ExpireInteractionCards closes out cards whose backend request died with
	// the session. An empty requestIDs slice means every open interaction of
	// that session.
	ExpireInteractionCards func(sessionKey string, requestIDs []string, reason string)
}

type LookupDeps struct {
	FindSubmissionByTurn    func(threadID, turnID string) (string, *domainsubmission.Submission)
	GetSession              func(sessionKey string) *conversation.Session
	SessionHasActiveOps     func(sess *conversation.Session) bool
	SessionHasForegroundOps func(sess *conversation.Session) bool
	NextLocalID             func(prefix string) (string, error)
	WorkspaceCwd            func(workspaceID string) string
}

type PermissionDeps struct {
	EffectivePermissionMode func(sess *conversation.Session, ws *config.Workspace, cfg config.ClaudeConfig) string
	QuietWorkingCardEnabled func() bool
}

type Deps struct {
	Context                func() context.Context
	Cfg                    config.ClaudeConfig
	Lifecycle              LifecycleDeps
	TurnStream             TurnStreamDeps
	Usage                  UsageDeps
	Delivery               DeliveryDeps
	Interactive            InteractiveDeps
	Lookup                 LookupDeps
	Permission             PermissionDeps
	PrepareClaudeMCPConfig func(sessionKey string) (configPath string, env []string, cleanup func(), err error)
	AuxiliaryModels        func(sessionKey string) (smallModel, subagentModel string)
	ModelSettings          func(sessionKey string) domainmodelconfig.Snapshot
	ModelSettingsApplied   func(sessionKey string, settings domainmodelconfig.Snapshot)
}

// Service provides Claude CLI session management. All exported methods
// satisfy the appruntime.ClaudeCore interface.
type Service struct {
	Cfg  config.ClaudeConfig
	deps Deps

	mu            sync.Mutex
	sessions      map[string]*SessionState
	pending       map[string]*PendingInteraction
	configLocks   sync.Map
	configPending sync.Map
}

// NewService creates a new Service.
func NewService(deps Deps) *Service {
	return &Service{
		Cfg:      deps.Cfg,
		deps:     deps,
		sessions: map[string]*SessionState{},
		pending:  map[string]*PendingInteraction{},
	}
}

func (s *Service) BindClaudeSessionThread(sessionKey, turnID, threadID string) {
	if s != nil && s.deps.Lifecycle.BindClaudeSessionThread != nil {
		s.deps.Lifecycle.BindClaudeSessionThread(sessionKey, turnID, threadID)
	}
}

func (s *Service) FinishTurn(threadID, turnID, status string) {
	if s != nil && s.deps.Lifecycle.FinishTurn != nil {
		s.deps.Lifecycle.FinishTurn(threadID, turnID, status)
	}
}

func (s *Service) FinishSteerSubmission(submissionID, status string) {
	if s != nil && s.deps.Lifecycle.FinishSteerSubmission != nil {
		s.deps.Lifecycle.FinishSteerSubmission(submissionID, status)
	}
}

func (s *Service) SuspendTurnForBackgroundTasks(threadID, turnID string) bool {
	return s != nil && s.deps.Lifecycle.SuspendTurnForBackgroundTasks != nil &&
		s.deps.Lifecycle.SuspendTurnForBackgroundTasks(threadID, turnID)
}

func (s *Service) FailBackgroundWorkflow(sessionKey, threadID, submissionID, message string) {
	if s != nil && s.deps.Lifecycle.FailBackgroundWorkflow != nil {
		s.deps.Lifecycle.FailBackgroundWorkflow(sessionKey, threadID, submissionID, message)
	}
}

func (s *Service) CancelBackgroundWorkflow(sessionKey, submissionID string) bool {
	if s == nil || s.deps.Lifecycle.CancelBackgroundWorkflow == nil {
		return false
	}
	s.mu.Lock()
	state := s.sessions[strings.TrimSpace(sessionKey)]
	s.mu.Unlock()
	if state == nil {
		return false
	}
	state.Mu.Lock()
	workflow := state.BackgroundWorkflow
	if workflow == nil || workflow.SubmissionID != strings.TrimSpace(submissionID) {
		state.Mu.Unlock()
		return false
	}
	threadID := strings.TrimSpace(workflow.ThreadID)
	state.BackgroundWorkflow = nil
	state.Mu.Unlock()
	s.deps.Lifecycle.CancelBackgroundWorkflow(strings.TrimSpace(sessionKey), threadID, strings.TrimSpace(submissionID))
	return true
}

func (s *Service) AddBackgroundWorkflowSteer(sessionKey, threadID string, sub *domainsubmission.Submission) bool {
	if s == nil || sub == nil || strings.TrimSpace(sub.ID) == "" || strings.TrimSpace(sub.InputText) == "" {
		return false
	}
	s.mu.Lock()
	state := s.sessions[strings.TrimSpace(sessionKey)]
	s.mu.Unlock()
	if state == nil {
		return false
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	workflow := state.BackgroundWorkflow
	if workflow == nil || !workflow.Waiting || workflow.Continuing || strings.TrimSpace(workflow.ThreadID) != strings.TrimSpace(threadID) {
		return false
	}
	workflow.SteerSubmissionIDs = append(workflow.SteerSubmissionIDs, strings.TrimSpace(sub.ID))
	workflow.SteerInputs = append(workflow.SteerInputs, BackgroundWorkflowSteerInput{
		SubmissionID: strings.TrimSpace(sub.ID), Text: strings.TrimSpace(sub.InputText),
	})
	return true
}

func (s *Service) FailClaudeSessionWork(sessionKey, threadID string, err error) {
	if s != nil && s.deps.Lifecycle.FailClaudeSessionWork != nil {
		s.deps.Lifecycle.FailClaudeSessionWork(sessionKey, threadID, err)
	}
}

func (s *Service) FailBackendActiveWork(backend, sessionKey, threadID, message string) {
	if s != nil && s.deps.Lifecycle.FailBackendActiveWork != nil {
		s.deps.Lifecycle.FailBackendActiveWork(backend, sessionKey, threadID, message)
	}
}

func (s *Service) RecordTurnError(threadID, turnID, message string) {
	if s != nil && s.deps.TurnStream.Port != nil {
		s.deps.TurnStream.Port.RecordTurnError(threadID, turnID, message)
	}
}

func (s *Service) CompleteTurnItem(ctx context.Context, threadID, turnID, itemID string, item map[string]any) {
	s.CompleteTurnItemPayload(ctx, threadID, turnID, itemID, turnitem.NewProtocolItemWithID(itemID, item))
}

func (s *Service) CompleteTurnItemPayload(ctx context.Context, threadID, turnID, itemID string, item turnitem.ProtocolItem) {
	if s != nil && s.deps.TurnStream.Port != nil {
		s.deps.TurnStream.Port.CompleteTurnItem(ctx, threadID, turnID, itemID, item)
	}
}

func (s *Service) PrepareTurnStreamQuietBoundary(turnID string) string {
	if s != nil && s.deps.TurnStream.Port != nil {
		return s.deps.TurnStream.Port.PrepareTurnStreamQuietBoundary(turnID)
	}
	return ""
}

func (s *Service) PrepareTurnStreamQuietUpdate(sessionKey string, sub *domainsubmission.Submission, threadID, itemID string, item map[string]any, workspaceCwd string) appturn.QuietWorkingCardOp {
	return s.PrepareTurnStreamQuietUpdatePayload(sessionKey, sub, threadID, itemID, turnitem.NewProtocolItemWithID(itemID, item), workspaceCwd)
}

func (s *Service) PrepareTurnStreamQuietUpdatePayload(sessionKey string, sub *domainsubmission.Submission, threadID, itemID string, item turnitem.ProtocolItem, workspaceCwd string) appturn.QuietWorkingCardOp {
	if s != nil && s.deps.TurnStream.Port != nil {
		return s.deps.TurnStream.Port.PrepareTurnStreamQuietUpdate(sessionKey, sub, threadID, itemID, item, workspaceCwd)
	}
	return appturn.QuietWorkingCardOp{}
}

func (s *Service) MarkTurnStreamFinal(turnID string) {
	if s != nil && s.deps.TurnStream.Port != nil {
		s.deps.TurnStream.Port.MarkTurnStreamFinal(turnID)
	}
}

func (s *Service) RecordClaudeThreadUsage(threadID string, usage claudecli.TurnUsage) {
	if s != nil && s.deps.Usage.RecordClaudeThreadUsage != nil {
		s.deps.Usage.RecordClaudeThreadUsage(threadID, usage)
	}
}

func (s *Service) RecordTurnTokenUsage(threadID, turnID string, usage codexrpc.ThreadTokenUsage) {
	if s != nil && s.deps.Usage.RecordTurnTokenUsage != nil {
		s.deps.Usage.RecordTurnTokenUsage(threadID, turnID, usage)
	}
}

func (s *Service) RecordTurnContextUsagePercent(turnID string, percent float64) {
	if s != nil && s.deps.Usage.RecordTurnContextUsagePercent != nil {
		s.deps.Usage.RecordTurnContextUsagePercent(turnID, percent)
	}
}

func (s *Service) TurnFinalFooterLines(turnID string, completedAt time.Time) []string {
	if s == nil || s.deps.Usage.TurnFinalFooterLines == nil {
		return nil
	}
	return s.deps.Usage.TurnFinalFooterLines(turnID, completedAt)
}

func (s *Service) ExecuteQuietWorkingCardOp(ctx context.Context, sub *domainsubmission.Submission, op appturn.QuietWorkingCardOp) {
	if s != nil && s.deps.Delivery.ExecuteQuietWorkingCardOp != nil {
		s.deps.Delivery.ExecuteQuietWorkingCardOp(ctx, sub, op)
	}
}

func (s *Service) UpdateOutputSegment(ctx context.Context, threadID, turnID, body, reuseMessageID string) ([]appdelivery.SentReplyChunk, bool) {
	if s == nil || s.deps.Delivery.UpdateOutputSegment == nil {
		return nil, false
	}
	return s.deps.Delivery.UpdateOutputSegment(ctx, threadID, turnID, body, reuseMessageID)
}

func (s *Service) FinalizeOutputSegment(ctx context.Context, threadID, turnID, body string) bool {
	if s == nil || s.deps.Delivery.FinalizeOutputSegment == nil {
		return false
	}
	return s.deps.Delivery.FinalizeOutputSegment(ctx, threadID, turnID, body)
}

func (s *Service) SendFinalMessages(ctx context.Context, sub *domainsubmission.Submission, text string, footerLines []string, inThread bool, reuseMessageIDs []string) []appdelivery.SentReplyChunk {
	if s == nil || s.deps.Delivery.SendFinalMessages == nil {
		return nil
	}
	return s.deps.Delivery.SendFinalMessages(ctx, sub, text, footerLines, inThread, reuseMessageIDs)
}

func (s *Service) ReplyInThread(sub *domainsubmission.Submission) bool {
	if s == nil || s.deps.Delivery.ReplyInThread == nil {
		return false
	}
	return s.deps.Delivery.ReplyInThread(sub)
}

func (s *Service) SendBackgroundTaskNotification(ctx context.Context, target BackgroundTaskTarget, event claudecli.BackgroundTaskEvent) {
	if s != nil && s.deps.Delivery.SendBackgroundTaskNotification != nil {
		s.deps.Delivery.SendBackgroundTaskNotification(ctx, target, event)
	}
}

func (s *Service) ContinueBackgroundWorkflow(ctx context.Context, sessionKey, threadID, submissionID, prompt string) error {
	if s == nil || s.deps.Delivery.ContinueBackgroundWorkflow == nil {
		return fmt.Errorf("Claude background workflow continuation unavailable")
	}
	return s.deps.Delivery.ContinueBackgroundWorkflow(ctx, sessionKey, threadID, submissionID, prompt)
}

func (s *Service) SendClaudeApprovalCard(requestID, sessionKey string, sub *domainsubmission.Submission, presentation appapproval.Presentation) error {
	if s == nil || s.deps.Interactive.SendClaudeApprovalCard == nil {
		return fmt.Errorf("approval card delivery unavailable")
	}
	return s.deps.Interactive.SendClaudeApprovalCard(requestID, sessionKey, sub, presentation)
}

func (s *Service) SendClaudeUserInputCard(requestID, sessionKey string, sub *domainsubmission.Submission, payload apppendingforms.ToolUserInputPayload) error {
	if s == nil || s.deps.Interactive.SendClaudeUserInputCard == nil {
		return fmt.Errorf("question card delivery unavailable")
	}
	return s.deps.Interactive.SendClaudeUserInputCard(requestID, sessionKey, sub, payload)
}

func (s *Service) SendClaudeUserInputFormCard(requestID, sessionKey string, sub *domainsubmission.Submission, payload apppendingforms.ToolUserInputPayload) error {
	if s == nil || s.deps.Interactive.SendClaudeUserInputFormCard == nil {
		return fmt.Errorf("question card delivery unavailable")
	}
	return s.deps.Interactive.SendClaudeUserInputFormCard(requestID, sessionKey, sub, payload)
}

func (s *Service) SendClaudePlanModeCard(requestID, sessionKey string, sub *domainsubmission.Submission, threadID, turnID, body string) error {
	if s == nil || s.deps.Interactive.SendClaudePlanModeCard == nil {
		return fmt.Errorf("plan card delivery unavailable")
	}
	return s.deps.Interactive.SendClaudePlanModeCard(requestID, sessionKey, sub, threadID, turnID, body)
}

func (s *Service) FindSubmissionByTurn(threadID, turnID string) (string, *domainsubmission.Submission) {
	if s == nil || s.deps.Lookup.FindSubmissionByTurn == nil {
		return "", nil
	}
	return s.deps.Lookup.FindSubmissionByTurn(threadID, turnID)
}

func (s *Service) GetSession(sessionKey string) *conversation.Session {
	if s == nil || s.deps.Lookup.GetSession == nil {
		return nil
	}
	return s.deps.Lookup.GetSession(sessionKey)
}

func (s *Service) SessionHasActiveOps(sess *conversation.Session) bool {
	if s == nil || s.deps.Lookup.SessionHasActiveOps == nil {
		return false
	}
	return s.deps.Lookup.SessionHasActiveOps(sess)
}

func (s *Service) SessionHasForegroundOps(sess *conversation.Session) bool {
	if s == nil || s.deps.Lookup.SessionHasForegroundOps == nil {
		return s.SessionHasActiveOps(sess)
	}
	return s.deps.Lookup.SessionHasForegroundOps(sess)
}

func (s *Service) NextLocalID(prefix string) (string, error) {
	if s == nil || s.deps.Lookup.NextLocalID == nil {
		return "", nil
	}
	return s.deps.Lookup.NextLocalID(prefix)
}

func (s *Service) WorkspaceCwd(workspaceID string) string {
	if s == nil || s.deps.Lookup.WorkspaceCwd == nil {
		return ""
	}
	return s.deps.Lookup.WorkspaceCwd(workspaceID)
}

func (s *Service) EffectivePermissionMode(sess *conversation.Session, ws *config.Workspace, cfg config.ClaudeConfig) string {
	if s == nil || s.deps.Permission.EffectivePermissionMode == nil {
		return ""
	}
	return s.deps.Permission.EffectivePermissionMode(sess, ws, cfg)
}

func (s *Service) QuietWorkingCardEnabled() bool {
	if s == nil || s.deps.Permission.QuietWorkingCardEnabled == nil {
		return false
	}
	return s.deps.Permission.QuietWorkingCardEnabled()
}

// ---------------------------------------------------------------------------
// Exported methods — satisfy appruntime.ClaudeCore
// ---------------------------------------------------------------------------

// UpdateConfig updates the Claude configuration.
func (s *Service) UpdateConfig(cfg config.ClaudeConfig) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.Cfg = cfg
	s.mu.Unlock()
}

// EnsureSession returns an existing session for the given key or starts a new one.
func (s *Service) EnsureSession(ctx context.Context, sessionKey string, ws *config.Workspace, resumeID, model string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("claude runtime not initialized")
	}
	if ctx == nil {
		ctx = s.context()
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return "", fmt.Errorf("missing session key")
	}
	if ws == nil {
		return "", fmt.Errorf("workspace not found")
	}
	lock, _ := s.configLocks.LoadOrStore(sessionKey, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	s.mu.Lock()
	runtimeCfg := s.Cfg
	current := s.sessions[sessionKey]
	s.mu.Unlock()
	desired := s.desiredModelSettings(sessionKey, runtimeCfg, model)
	model = desired.Model
	runtimeCfg.Effort = desired.Effort
	runtimeCfg.SmallModel, runtimeCfg.SubagentModel = desired.SmallModel, desired.SubagentModel
	resumeID = strings.TrimSpace(resumeID)
	if current != nil && current.WorkspaceID == ws.ID {
		current.Mu.Lock()
		currentID, applied := strings.TrimSpace(current.SessionID), current.AppliedModelConfig
		current.Mu.Unlock()
		stopped := current.Session != nil && current.Session.Stopped()
		sameConversation := resumeID == "" || currentID == resumeID
		if !stopped && sameConversation {
			if desired == applied {
				s.noteModelSettingsApplied(current, desired)
				return currentID, nil
			}
			if reason := s.modelChangeBlockedReason(current); reason != "" {
				return "", fmt.Errorf("%w: %s", claudecli.ErrModelConfigApply, reason)
			}
			restart := !applied.Valid || desired.SmallModel != applied.SmallModel || desired.SubagentModel != applied.SubagentModel ||
				(desired.Effort != applied.Effort && desired.Effort == "") ||
				(desired.Model != applied.Model && (!isClaudeBuiltinModel(desired.Model) || !isClaudeBuiltinModel(applied.Model)))
			s.configPending.Store(sessionKey, true)
			if !restart {
				if err := applyModelSettings(ctx, current.Session, applied, desired); err != nil {
					current.Mu.Lock()
					current.AppliedModelConfig.Valid = false
					current.Mu.Unlock()
					return "", fmt.Errorf("%w: %v", claudecli.ErrModelConfigApply, err)
				}
				s.noteModelSettingsApplied(current, desired)
				return currentID, nil
			}
			// Reinitialize only this idle process, retaining its conversation ID.
			if currentID != "" {
				resumeID = currentID
			}
		}
	}
	if err := s.ResetSession(sessionKey); err != nil {
		return "", fmt.Errorf("%w: %v", claudecli.ErrModelConfigApply, err)
	}
	id, err := s.startSession(ctx, sessionKey, ws, runtimeCfg, model, resumeID, false)
	if err != nil {
		if _, pending := s.configPending.Load(sessionKey); pending {
			return "", fmt.Errorf("%w: %v", claudecli.ErrModelConfigApply, err)
		}
		return "", err
	}
	if current, stateErr := s.sessionState(sessionKey); stateErr == nil {
		if _, changed := s.configPending.Load(sessionKey); changed && resumeID != "" {
			current.Mu.Lock()
			current.PreserveResumeOnFailure = true
			current.Mu.Unlock()
		}
		s.noteModelSettingsApplied(current, desired)
	}
	return id, nil
}

// sessionRestartReason reports why a live session cannot serve the desired
// model and auxiliary models, and must be rebuilt instead of reused. The
// primary model only reaches a Claude process at launch (--model plus the
// ANTHROPIC_* environment), so a changed model needs a fresh process. It
// returns "" when the live session can be reused.
func sessionRestartReason(state *SessionState, stopped bool, model, smallModel, subagentModel string) string {
	if stopped {
		return "process_stopped"
	}
	if state == nil {
		return ""
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	if strings.TrimSpace(state.Model) != strings.TrimSpace(model) {
		return "primary_model_changed"
	}
	if state.AuxiliarySmallModel != strings.TrimSpace(smallModel) || state.AuxiliarySubagentModel != strings.TrimSpace(subagentModel) {
		return "auxiliary_models_changed"
	}
	return ""
}

// ForkSession starts a new session forked from an existing one.
func (s *Service) ForkSession(ctx context.Context, sessionKey string, ws *config.Workspace, sourceSessionID, model string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("claude runtime not initialized")
	}
	if ctx == nil {
		ctx = s.context()
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return "", fmt.Errorf("missing session key")
	}
	if ws == nil {
		return "", fmt.Errorf("workspace not found")
	}
	sourceSessionID = strings.TrimSpace(sourceSessionID)
	if sourceSessionID == "" {
		return "", fmt.Errorf("missing Claude source session id")
	}
	s.mu.Lock()
	runtimeCfg := s.Cfg
	s.mu.Unlock()
	settings := s.desiredModelSettings(sessionKey, runtimeCfg, model)
	model, runtimeCfg.Effort = settings.Model, settings.Effort
	runtimeCfg.SmallModel, runtimeCfg.SubagentModel = settings.SmallModel, settings.SubagentModel

	_ = s.ResetSession(sessionKey)
	forkedID, err := s.startSession(ctx, sessionKey, ws, runtimeCfg, model, sourceSessionID, true)
	if err != nil {
		return "", err
	}
	if forkedID != "" && forkedID == sourceSessionID {
		_ = s.ResetSession(sessionKey)
		return "", fmt.Errorf("Claude fork did not create a new session")
	}
	return forkedID, nil
}

// StartTurn sends a prompt to the named session and waits for the turn to be ready.
func (s *Service) StartTurn(ctx context.Context, sessionKey, threadID, turnID, prompt string) error {
	state, err := s.sessionState(sessionKey)
	if err != nil {
		return err
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return fmt.Errorf("empty Claude prompt")
	}
	turnNumber, err := state.Session.SendMessage(ctx, prompt)
	if err != nil {
		return err
	}
	state.Mu.Lock()
	turn := state.Turns[turnNumber]
	if turn == nil {
		turn = &TurnState{TurnNumber: turnNumber}
		state.Turns[turnNumber] = turn
	}
	turn.TurnID = strings.TrimSpace(turnID)
	turn.SuppressFailedCompletion = true
	state.Mu.Unlock()
	if err := s.waitForTurnReady(ctx, state, threadID); err != nil {
		return err
	}
	state.Mu.Lock()
	state.PreserveResumeOnFailure = false
	if turn := state.Turns[turnNumber]; turn != nil {
		turn.SuppressFailedCompletion = false
	}
	state.Mu.Unlock()
	return nil
}

// StartSteerTurn sends a steer message into the current conversation without
// creating a separate CLI turn. The message is written to the CLI's stdin and
// processed as part of the current conversation round. steerSubmissionID is
// recorded so that handleTurnComplete can finalize the steer submission when
// the turn finishes.
func (s *Service) StartSteerTurn(ctx context.Context, sessionKey, threadID, turnID, prompt, steerSubmissionID string) error {
	state, err := s.sessionState(sessionKey)
	if err != nil {
		return err
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return fmt.Errorf("empty Claude steer prompt")
	}
	state.Mu.Lock()
	retirePreSteerTurnOutputLocked(state)
	state.Mu.Unlock()
	if err := state.Session.SendSteerInput(ctx, prompt); err != nil {
		return err
	}
	// Record the steer submission ID on the current turn so that
	// handleTurnComplete can finalize it together with the turn.
	state.Mu.Lock()
	if turn := state.Turns[state.CurrentTurnNumber]; turn != nil {
		turn.SteerSubmissionID = strings.TrimSpace(steerSubmissionID)
	}
	state.Mu.Unlock()
	return nil
}

func retirePreSteerTurnOutputLocked(state *SessionState) {
	if state == nil {
		return
	}
	if turn := state.Turns[state.CurrentTurnNumber]; turn != nil {
		turn.LastTextChunks = nil
	}
}

// Interrupt interrupts the current turn for the named session.
func (s *Service) Interrupt(ctx context.Context, sessionKey string) error {
	state, err := s.sessionState(sessionKey)
	if err != nil {
		return err
	}
	state.Mu.Lock()
	state.InterruptPending = true
	// Preserve /stop bookkeeping cleanup. Interrupt terminates background
	// agents, but shell tasks may continue without being re-reported. Model
	// configuration waits only for foreground completion, independently of
	// these background counters; InterruptPending stays set until completion.
	state.PendingBackgroundAgentCount = 0
	state.PendingWorkflowCount = 0
	for _, task := range state.BackgroundTasks {
		if task != nil {
			task.Live = false
		}
	}
	state.Mu.Unlock()
	return state.Session.Interrupt(ctx)
}

// SetModel hot-applies a model change to the named session.
func (s *Service) SetModel(ctx context.Context, sessionKey, model string) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("claude runtime not initialized")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return false, fmt.Errorf("missing session key")
	}
	state, err := s.sessionState(sessionKey)
	if err != nil {
		slog.Debug("skip Claude model hot apply; runtime session not initialized",
			"session_key", sessionKey,
			"model", strings.TrimSpace(model),
		)
		return false, nil
	}
	if state.Session == nil {
		slog.Debug("skip Claude model hot apply; session handle missing",
			"session_key", sessionKey,
			"model", strings.TrimSpace(model),
		)
		return false, nil
	}
	model = strings.TrimSpace(model)
	if err := state.Session.SetModel(ctx, model); err != nil {
		return true, err
	}
	// The live process now runs this model, so a later EnsureSession must not
	// rebuild it for the same value.
	state.Mu.Lock()
	state.Model = model
	state.Mu.Unlock()
	return true, nil
}

// SetEffort hot-applies an effort change to the named session.
func (s *Service) SetEffort(ctx context.Context, sessionKey, effort string) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("claude runtime not initialized")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return false, fmt.Errorf("missing session key")
	}
	state, err := s.sessionState(sessionKey)
	if err != nil {
		slog.Debug("skip Claude effort hot apply; runtime session not initialized",
			"session_key", sessionKey,
			"effort", strings.TrimSpace(effort),
		)
		return false, nil
	}
	if state.Session == nil {
		slog.Debug("skip Claude effort hot apply; session handle missing",
			"session_key", sessionKey,
			"effort", strings.TrimSpace(effort),
		)
		return false, nil
	}
	return true, state.Session.SetEffort(ctx, strings.TrimSpace(effort))
}

// SetPermissionMode hot-applies a permission mode change to the named session.
func (s *Service) SetPermissionMode(ctx context.Context, sessionKey, mode string) error {
	if s == nil {
		return fmt.Errorf("claude runtime not initialized")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return fmt.Errorf("missing session key")
	}
	state, err := s.sessionState(sessionKey)
	if err != nil {
		slog.Debug("skip Claude permission mode hot apply; runtime session not initialized",
			"session_key", sessionKey,
			"mode", strings.TrimSpace(mode),
		)
		return nil
	}
	if state.Session == nil {
		slog.Debug("skip Claude permission mode hot apply; session handle missing",
			"session_key", sessionKey,
			"mode", strings.TrimSpace(mode),
		)
		return nil
	}
	return state.Session.SetPermissionMode(ctx, PermissionModeValue(mode))
}

// ResetSession stops and removes the named session.
func (s *Service) ResetSession(sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	s.mu.Lock()
	state := s.sessions[sessionKey]
	delete(s.sessions, sessionKey)
	s.mu.Unlock()

	// The Claude process is going away, so any request it is still waiting on
	// can never be answered. Close those interactions out and let the frontend
	// replace the now dead cards instead of leaving them clickable.
	s.expireSessionInteractions(sessionKey, "session reset")

	if state == nil {
		return nil
	}
	state.Cancel()
	if state.MCPCleanup != nil {
		state.MCPCleanup()
	}
	return state.Session.Stop()
}

// expireSessionInteractions releases in-memory interactions for a session that
// is going away. It returns the request IDs it released.
func (s *Service) expireSessionInteractions(sessionKey, reason string) []string {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	s.mu.Lock()
	requestIDs := make([]string, 0, 4)
	for requestID, pending := range s.pending {
		if pending == nil || pending.Session == nil {
			continue
		}
		if strings.TrimSpace(pending.Session.SessionKey) != sessionKey {
			continue
		}
		delete(s.pending, requestID)
		requestIDs = append(requestIDs, requestID)
		select {
		case pending.RespCh <- PendingResponse{Err: errors.New(reason)}:
		default:
		}
	}
	s.mu.Unlock()
	if len(requestIDs) > 0 && s.deps.Interactive.ExpireInteractionCards != nil {
		s.deps.Interactive.ExpireInteractionCards(sessionKey, requestIDs, reason)
	}
	return requestIDs
}

// ResolveApproval resolves a pending permission approval request.
func (s *Service) ResolveApproval(requestID string, resolution appruntime.ClaudeApprovalResolution) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return fmt.Errorf("missing request id")
	}
	pending := s.takePending(requestID)
	if pending == nil {
		return fmt.Errorf("approval request %q not found", requestID)
	}
	resp := &claudecli.PermissionResponse{}
	switch strings.TrimSpace(resolution.Behavior) {
	case "allow":
		resp.Behavior = claudecli.PermissionAllow
		resp.UpdatedPermissions = CopyPermissionUpdates(resolution.UpdatedPermissions)
		if strings.TrimSpace(resolution.Scope) == "session" && len(resp.UpdatedPermissions) == 0 {
			resp.UpdatedPermissions = MapSessionPermissionUpdates(pending.SessionPermissionUpdates)
		}
	default:
		resp.Behavior = claudecli.PermissionDeny
		resp.Message = textutil.FirstNonEmpty(strings.TrimSpace(resolution.Message), "Declined by user")
		resp.Interrupt = resolution.Interrupt
	}
	pending.RespCh <- PendingResponse{Approval: resp}
	return nil
}

// ResolveUserInput resolves a pending user input request.
func (s *Service) ResolveUserInput(requestID string, answers map[string]string) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return fmt.Errorf("missing request id")
	}
	pending := s.takePending(requestID)
	if pending == nil {
		return fmt.Errorf("user input request %q not found", requestID)
	}
	pending.RespCh <- PendingResponse{Answers: answers}
	return nil
}

// ResolvePlanFeedback resolves a pending plan feedback request.
func (s *Service) ResolvePlanFeedback(requestID, feedback string) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return fmt.Errorf("missing request id")
	}
	pending := s.takePending(requestID)
	if pending == nil {
		return fmt.Errorf("plan request %q not found", requestID)
	}
	pending.RespCh <- PendingResponse{Feedback: strings.TrimSpace(feedback)}
	return nil
}

// CancelPending cancels a pending interactive request.
func (s *Service) CancelPending(requestID, message string) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return fmt.Errorf("missing request id")
	}
	pending := s.takePending(requestID)
	if pending == nil {
		return fmt.Errorf("pending request %q not found", requestID)
	}
	message = textutil.FirstNonEmpty(strings.TrimSpace(message), "cancelled by user")
	pending.RespCh <- PendingResponse{Err: errors.New(message)}
	return nil
}

// SessionStopped reports whether the named session has stopped.
func (s *Service) SessionStopped(sessionKey string) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	state := s.sessions[strings.TrimSpace(sessionKey)]
	s.mu.Unlock()
	if state == nil || state.Session == nil {
		return true
	}
	return state.Session.Stopped()
}

// Close stops all active sessions.
func (s *Service) Close() error {
	s.mu.Lock()
	keys := make([]string, 0, len(s.sessions))
	for key := range s.sessions {
		keys = append(keys, key)
	}
	s.mu.Unlock()
	var firstErr error
	for _, key := range keys {
		if err := s.ResetSession(key); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ---------------------------------------------------------------------------
// Exported accessors — for test and wrapper compatibility
// ---------------------------------------------------------------------------

// SessionState returns the session state for the given key.
func (s *Service) SessionState(sessionKey string) (*SessionState, error) {
	return s.sessionState(sessionKey)
}

// HandleTurnComplete handles a turn-complete event. Exported for test access.
func (s *Service) HandleTurnComplete(state *SessionState, event claudecli.TurnCompleteEvent) {
	s.handleTurnComplete(state, event)
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

func (s *Service) sessionState(sessionKey string) (*SessionState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[strings.TrimSpace(sessionKey)]
	if state == nil {
		return nil, fmt.Errorf("claude session %q not initialized", sessionKey)
	}
	return state, nil
}

func (s *Service) takePending(requestID string) *PendingInteraction {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := s.pending[requestID]
	delete(s.pending, requestID)
	return pending
}

func (s *Service) storePending(requestID string, pending *PendingInteraction) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[requestID] = pending
}

// ---------------------------------------------------------------------------
// Session lifecycle
// ---------------------------------------------------------------------------

func (s *Service) startSession(ctx context.Context, sessionKey string, ws *config.Workspace, runtimeCfg config.ClaudeConfig, model, resumeID string, fork bool) (string, error) {
	sessionCtx, cancel := context.WithCancel(s.context())
	initialSessionID := resumeID
	if fork {
		initialSessionID = ""
	}
	state := &SessionState{
		SessionKey:      sessionKey,
		WorkspaceID:     ws.ID,
		Ctx:             sessionCtx,
		Cancel:          cancel,
		StartedAt:       time.Now(),
		SessionID:       initialSessionID,
		Model:           model,
		ReadyCh:         make(chan struct{}),
		Turns:           map[int]*TurnState{},
		BackgroundTasks: map[string]*BackgroundTaskState{},
	}
	state.AuxiliarySmallModel, state.AuxiliarySubagentModel = runtimeCfg.SmallModel, runtimeCfg.SubagentModel
	state.AppliedModelConfig = modelSettingsFromConfig(runtimeCfg, model)
	permissionMode := s.permissionModeForSession(ctx, sessionKey, ws, runtimeCfg)
	mcpConfigPath, mcpEnv, mcpCleanup, err := s.prepareClaudeMCPConfig(sessionKey)
	if err != nil {
		cancel()
		return "", err
	}
	state.MCPCleanup = mcpCleanup
	mcpEnv = withClaudeModelEnv(mcpEnv, model, runtimeCfg.SmallModel, runtimeCfg.SubagentModel)
	opts := []claudecli.SessionOption{
		claudecli.WithCLIPath(textutil.FirstNonEmpty(strings.TrimSpace(runtimeCfg.Command), "claude")),
		claudecli.WithWorkDir(ws.Cwd),
		claudecli.WithModel(model),
		claudecli.WithEnv(mcpEnv),
		claudecli.WithMCPConfigPath(mcpConfigPath),
		claudecli.WithPermissionMode(permissionMode),
		claudecli.WithStderrHandler(func(buf []byte) {
			text := strings.TrimSpace(string(buf))
			if text == "" {
				return
			}
			slog.Debug("Claude CLI stderr",
				"session_key", sessionKey,
				"workspace_id", ws.ID,
				"output", text,
			)
		}),
		claudecli.WithPermissionHandler(claudecli.PermissionHandlerFunc(func(reqCtx context.Context, req *claudecli.PermissionRequest) (*claudecli.PermissionResponse, error) {
			return s.handlePermission(reqCtx, state, req)
		})),
		claudecli.WithInteractiveToolHandler(&interactiveHandler{
			askQuestion: func(reqCtx context.Context, questions []claudecli.Question) (map[string]string, error) {
				return s.handleAskUserQuestion(reqCtx, state, questions)
			},
			exitPlan: func(reqCtx context.Context, plan claudecli.PlanInfo) (string, error) {
				return s.HandleExitPlanMode(reqCtx, state, plan)
			},
		}),
	}
	if runtimeCfg.DangerouslySkipPermissions {
		opts = append(opts, claudecli.WithDangerouslySkipPermissions())
	}
	effort := strings.TrimSpace(runtimeCfg.Effort)
	if effort != "" {
		opts = append(opts, claudecli.WithEffort(effort))
	}
	if runtimeCfg.PermissionPromptToolStdio {
		opts = append(opts, claudecli.WithPermissionPromptToolStdio())
	}
	if runtimeCfg.DisablePlugins {
		opts = append(opts, claudecli.WithDisablePlugins())
	}
	if strings.TrimSpace(runtimeCfg.SystemPrompt) != "" {
		opts = append(opts, claudecli.WithSystemPrompt(strings.TrimSpace(runtimeCfg.SystemPrompt)))
	}
	if resumeID != "" {
		opts = append(opts, claudecli.WithResume(resumeID))
	}
	if fork {
		opts = append(opts, claudecli.WithForkSession())
	}
	session := claudecli.NewSession(opts...)
	state.Session = session

	if err := session.Start(sessionCtx); err != nil {
		if state.MCPCleanup != nil {
			state.MCPCleanup()
		}
		cancel()
		return "", err
	}

	s.mu.Lock()
	s.sessions[sessionKey] = state
	s.mu.Unlock()

	go s.runSession(state)

	if err := session.Initialize(ctx); err != nil {
		_ = s.ResetSession(sessionKey)
		return "", err
	}
	state.Mu.Lock()
	sessionID := strings.TrimSpace(state.SessionID)
	state.Mu.Unlock()

	if fork {
		return sessionID, nil
	}

	if sessionID != "" {
		return sessionID, nil
	}
	if resumeID != "" {
		return resumeID, nil
	}
	return "", nil
}

func withClaudeModelEnv(env []string, model, smallModel, subagentModel string) []string {
	model = strings.TrimSpace(model)
	smallModel = strings.TrimSpace(smallModel)
	subagentModel = strings.TrimSpace(subagentModel)
	if model != "" {
		env = upsertEnvValue(env, "ANTHROPIC_MODEL", model)
		if !isClaudeBuiltinModel(model) {
			env = upsertEnvValue(env, "ANTHROPIC_DEFAULT_OPUS_MODEL", model)
			env = upsertEnvValue(env, "ANTHROPIC_DEFAULT_SONNET_MODEL", model)
			if smallModel == "" {
				smallModel = model
			}
			if subagentModel == "" {
				subagentModel = model
			}
		}
	}
	if smallModel != "" {
		env = upsertEnvValue(env, "ANTHROPIC_DEFAULT_HAIKU_MODEL", smallModel)
	}
	if subagentModel != "" {
		env = upsertEnvValue(env, "CLAUDE_CODE_SUBAGENT_MODEL", subagentModel)
	}
	return env
}

func isClaudeBuiltinModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return model == "opus" || model == "sonnet" || model == "haiku" || strings.HasPrefix(model, "claude-")
}

func upsertEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				result = append(result, prefix+value)
				replaced = true
			}
			continue
		}
		result = append(result, entry)
	}
	if !replaced {
		result = append(result, prefix+value)
	}
	return result
}

func (s *Service) permissionModeForSession(ctx context.Context, sessionKey string, ws *config.Workspace, cfg config.ClaudeConfig) claudecli.PermissionMode {
	_ = ctx
	_ = sessionKey
	var sess *conversation.Session
	if s != nil {
		sess = s.GetSession(sessionKey)
	}
	return PermissionModeValue(s.effectivePermissionMode(sess, ws, cfg))
}

func (s *Service) effectivePermissionMode(sess *conversation.Session, ws *config.Workspace, cfg config.ClaudeConfig) string {
	return s.EffectivePermissionMode(sess, ws, cfg)
}

func (s *Service) prepareClaudeMCPConfig(sessionKey string) (string, []string, func(), error) {
	if s == nil || s.deps.PrepareClaudeMCPConfig == nil {
		return "", nil, nil, nil
	}
	return s.deps.PrepareClaudeMCPConfig(strings.TrimSpace(sessionKey))
}

// ---------------------------------------------------------------------------
// Turn readiness
// ---------------------------------------------------------------------------

func (s *Service) waitForTurnReady(ctx context.Context, state *SessionState, threadID string) error {
	if state == nil {
		return fmt.Errorf("claude session state missing")
	}
	state.Mu.Lock()
	readyCh := state.ReadyCh
	state.Mu.Unlock()
	if readyCh == nil {
		return nil
	}
	select {
	case <-readyCh:
	case <-ctx.Done():
		if state.Session != nil && state.Session.Stopped() {
			return s.claudeSessionStoppedError(state, threadID)
		}
		return ctx.Err()
	}
	if state.Session != nil && state.Session.Stopped() {
		return s.claudeSessionStoppedError(state, threadID)
	}
	return nil
}

func (s *Service) claudeSessionStoppedError(state *SessionState, threadID string) error {
	if state == nil || state.Session == nil {
		return fmt.Errorf("claude session stopped")
	}
	state.Mu.Lock()
	sessionID := strings.TrimSpace(state.SessionID)
	state.Mu.Unlock()
	exitErr := state.Session.ExitError()
	message := "Claude session stopped before initialization"
	if strings.TrimSpace(threadID) != "" && strings.TrimSpace(sessionID) == strings.TrimSpace(threadID) {
		message = "Claude resume session became unavailable"
	}
	if exitErr != nil {
		return &claudecli.ProcessError{Message: message, Cause: exitErr}
	}
	return &claudecli.ProcessError{Message: message}
}

// ---------------------------------------------------------------------------
// Event loop
// ---------------------------------------------------------------------------

func (s *Service) runSession(state *SessionState) {
	for event := range state.Session.Events() {
		switch e := event.(type) {
		case claudecli.ReadyEvent:
			state.Mu.Lock()
			state.SessionID = strings.TrimSpace(e.Info.SessionID)
			sessionKey := strings.TrimSpace(state.SessionKey)
			threadID := strings.TrimSpace(state.SessionID)
			state.Mu.Unlock()
			s.BindClaudeSessionThread(sessionKey, "", threadID)
			state.ReadyOnce.Do(func() { close(state.ReadyCh) })
		case claudecli.TurnStartedEvent:
			state.Mu.Lock()
			state.CurrentTurnNumber = e.TurnNumber
			turn := state.Turns[e.TurnNumber]
			threadID := strings.TrimSpace(state.SessionID)
			sessionKey := strings.TrimSpace(state.SessionKey)
			turnID := ""
			if turn != nil {
				turnID = strings.TrimSpace(turn.TurnID)
			}
			state.Mu.Unlock()
			if threadID != "" && turnID != "" {
				s.BindClaudeSessionThread(sessionKey, turnID, threadID)
			}
		case claudecli.TextEvent:
			s.HandleTextEvent(state, e)
		case claudecli.ThinkingEvent:
			s.HandleThinkingEvent(state, e)
		case claudecli.ToolStartedEvent:
			s.HandleToolStarted(state, e)
		case claudecli.ToolCompleteEvent:
			s.HandleToolComplete(state, e)
		case claudecli.BackgroundTaskEvent:
			s.HandleBackgroundTaskEvent(state, e)
		case claudecli.BackgroundTasksChangedEvent:
			s.HandleBackgroundTasksChanged(state, e)
		case claudecli.TurnDurationEvent:
			s.HandleTurnDuration(state, e)
		case claudecli.TurnCompleteEvent:
			s.handleTurnComplete(state, e)
		case claudecli.ErrorEvent:
			s.HandleSessionError(state, e)
		}
	}
	state.ReadyOnce.Do(func() { close(state.ReadyCh) })
	s.cleanupStaleSessionOps(state)
}

// HandleBackgroundTaskEvent records background Agent task lifecycle events
// and delivers a completion card after Claude reports task_notification.
func (s *Service) HandleBackgroundTaskEvent(state *SessionState, event claudecli.BackgroundTaskEvent) {
	if state == nil {
		return
	}
	switch strings.TrimSpace(event.Subtype) {
	case "task_started":
		s.recordBackgroundTaskStarted(state, event)
	case "task_updated":
		s.updateBackgroundTask(state, event)
	case "task_notification":
		s.notifyBackgroundTaskCompleted(state, event)
		s.continueBackgroundWorkflowIfReady(state)
	}
}

// HandleBackgroundTasksChanged reconciles Claude's full live-task snapshot.
// It intentionally does not infer a Feishu destination for an ID-only entry;
// that destination is captured only from task_started.
func (s *Service) HandleBackgroundTasksChanged(state *SessionState, event claudecli.BackgroundTasksChangedEvent) {
	if state == nil {
		return
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	if state.BackgroundTasks == nil {
		state.BackgroundTasks = map[string]*BackgroundTaskState{}
	}
	live := make(map[string]struct{}, len(event.TaskIDs))
	for _, rawTaskID := range event.TaskIDs {
		taskID := strings.TrimSpace(rawTaskID)
		if taskID == "" {
			continue
		}
		live[taskID] = struct{}{}
		task := state.BackgroundTasks[taskID]
		if task == nil {
			task = &BackgroundTaskState{Target: BackgroundTaskTarget{
				SessionKey: strings.TrimSpace(state.SessionKey),
				ThreadID:   strings.TrimSpace(state.SessionID),
				TaskID:     taskID,
			}}
			state.BackgroundTasks[taskID] = task
		}
		task.Live = true
	}
	for taskID, task := range state.BackgroundTasks {
		if _, ok := live[taskID]; ok {
			continue
		}
		if task == nil || task.Notified {
			delete(state.BackgroundTasks, taskID)
			continue
		}
		// Keep an unnotified task target until task_notification arrives. Claude
		// does not guarantee snapshot/bookend ordering.
		task.Live = false
	}
	if len(live) == 0 {
		// An empty replacement live set makes the last turn-end background
		// counts stale. Reconcile them independently of model configuration.
		state.PendingBackgroundAgentCount = 0
		state.PendingWorkflowCount = 0
	}
}

// HandleTurnDuration stores Claude's end-of-turn metadata. Pending counts are
// deliberately separate from turn completion: background work may outlive
// the parent turn and still produce a later task_notification.
func (s *Service) HandleTurnDuration(state *SessionState, event claudecli.TurnDurationEvent) {
	if state == nil {
		return
	}
	state.Mu.Lock()
	state.LastTurnDurationMs = event.DurationMs
	state.LastTurnBudgetTokens = event.BudgetTokens
	state.LastTurnBudgetLimit = event.BudgetLimit
	state.LastTurnBudgetNudges = event.BudgetNudges
	state.LastTurnMessageCount = event.MessageCount
	state.PendingBackgroundAgentCount = event.PendingBackgroundAgentCount
	state.PendingWorkflowCount = event.PendingWorkflowCount
	state.Mu.Unlock()
}

func (s *Service) recordBackgroundTaskStarted(state *SessionState, event claudecli.BackgroundTaskEvent) {
	taskKey := strings.TrimSpace(event.TaskID)
	if taskKey == "" {
		taskKey = strings.TrimSpace(event.ToolUseID)
	}
	if taskKey == "" {
		return
	}

	state.Mu.Lock()
	threadID := strings.TrimSpace(state.SessionID)
	turn := state.Turns[state.CurrentTurnNumber]
	turnID := ""
	if turn != nil {
		turnID = strings.TrimSpace(turn.TurnID)
	}
	sessionKey := strings.TrimSpace(state.SessionKey)
	state.Mu.Unlock()

	target := BackgroundTaskTarget{
		SessionKey:     sessionKey,
		ThreadID:       threadID,
		TurnID:         turnID,
		TaskID:         strings.TrimSpace(event.TaskID),
		ToolUseID:      strings.TrimSpace(event.ToolUseID),
		TaskType:       strings.TrimSpace(event.TaskType),
		Description:    strings.TrimSpace(event.Description),
		IsBackgrounded: event.IsBackgrounded,
	}
	if turnID != "" {
		if _, sub := s.FindSubmissionByTurn(threadID, turnID); sub != nil {
			target.SubmissionID = strings.TrimSpace(sub.ID)
			target.WorkspaceID = strings.TrimSpace(sub.WorkspaceID)
			target.ChatID = strings.TrimSpace(sub.ChatID)
			target.TriggerMessageID = strings.TrimSpace(sub.TriggerMessageID)
			target.UserID = strings.TrimSpace(sub.UserID)
		}
	}
	if target.ChatID == "" && target.TriggerMessageID == "" {
		// The task was registered without a live turn — a resumed subagent is
		// always registered in the background, and its permission requests can
		// arrive much later. Capture the session's own Feishu anchors now so
		// the request can still be attributed to this task.
		//
		// The session's active turn is deliberately NOT copied: this task did
		// not start in that turn, and binding to it would mis-attribute the
		// card.
		if s.deps.Lookup.GetSession != nil && target.SessionKey != "" {
			if sess := s.deps.Lookup.GetSession(target.SessionKey); sess != nil {
				target.WorkspaceID = textutil.FirstNonEmpty(strings.TrimSpace(sess.WorkspaceID), target.WorkspaceID)
				target.ChatID = strings.TrimSpace(sess.ChatID)
				target.TriggerMessageID = strings.TrimSpace(sess.RootMessageID)
				target.UserID = strings.TrimSpace(sess.OwnerUserID)
				if target.ThreadID == "" {
					target.ThreadID = strings.TrimSpace(sess.ActiveThreadID)
				}
			}
		}
	}

	state.Mu.Lock()
	if state.BackgroundTasks == nil {
		state.BackgroundTasks = map[string]*BackgroundTaskState{}
	}
	task := state.BackgroundTasks[taskKey]
	if task == nil {
		task = &BackgroundTaskState{}
		state.BackgroundTasks[taskKey] = task
	}
	task.Target = target
	task.Live = true
	task.Notified = false
	task.Completion = nil
	task.ConsumedByContinuation = false
	state.Mu.Unlock()
}

func (s *Service) updateBackgroundTask(state *SessionState, event claudecli.BackgroundTaskEvent) {
	task := s.backgroundTask(state, event)
	if task == nil {
		return
	}
	state.Mu.Lock()
	if strings.TrimSpace(event.Description) != "" {
		task.Target.Description = strings.TrimSpace(event.Description)
	}
	if strings.TrimSpace(event.TaskType) != "" {
		task.Target.TaskType = strings.TrimSpace(event.TaskType)
	}
	if event.IsBackgrounded {
		task.Target.IsBackgrounded = true
	}
	state.Mu.Unlock()
}

func (s *Service) notifyBackgroundTaskCompleted(state *SessionState, event claudecli.BackgroundTaskEvent) {
	task := s.backgroundTask(state, event)
	if task == nil {
		return
	}
	state.Mu.Lock()
	if task.Notified || (!task.Target.IsBackgrounded && !event.IsBackgrounded) {
		state.Mu.Unlock()
		return
	}
	task.Notified = true
	completion := event
	task.Completion = &completion
	if event.IsBackgrounded {
		task.Target.IsBackgrounded = true
	}
	target := task.Target
	state.Mu.Unlock()

	if strings.TrimSpace(event.Description) == "" {
		event.Description = target.Description
	}
	s.SendBackgroundTaskNotification(s.context(), target, event)
}

func (s *Service) continueBackgroundWorkflowIfReady(state *SessionState) {
	if state == nil {
		return
	}
	state.Mu.Lock()
	workflow := state.BackgroundWorkflow
	if workflow == nil || !workflow.Waiting || workflow.Continuing {
		state.Mu.Unlock()
		return
	}
	var pending int
	var completed []claudecli.BackgroundTaskEvent
	var consumed []*BackgroundTaskState
	for _, task := range state.BackgroundTasks {
		if task == nil || task.Target.SubmissionID != workflow.SubmissionID || !task.Target.IsBackgrounded {
			continue
		}
		if !task.Notified {
			pending++
			continue
		}
		if task.Completion != nil && !task.ConsumedByContinuation {
			completed = append(completed, *task.Completion)
			consumed = append(consumed, task)
		}
	}
	if pending != 0 {
		state.Mu.Unlock()
		return
	}
	for _, task := range consumed {
		task.ConsumedByContinuation = true
	}
	workflow.Continuing = true
	sessionKey := strings.TrimSpace(state.SessionKey)
	threadID := strings.TrimSpace(workflow.ThreadID)
	submissionID := strings.TrimSpace(workflow.SubmissionID)
	steerInputs := append([]BackgroundWorkflowSteerInput(nil), workflow.SteerInputs...)
	state.Mu.Unlock()
	sort.Slice(completed, func(i, j int) bool { return completed[i].TaskID < completed[j].TaskID })

	prompt := backgroundWorkflowContinuationPrompt(completed, steerInputs)
	if err := s.ContinueBackgroundWorkflow(s.context(), sessionKey, threadID, submissionID, prompt); err != nil {
		slog.Error("Claude background workflow continuation failed",
			"session_key", sessionKey,
			"thread_id", threadID,
			"submission_id", submissionID,
			"error", err,
		)
		s.FailBackgroundWorkflow(sessionKey, threadID, submissionID, err.Error())
		state.Mu.Lock()
		if state.BackgroundWorkflow == workflow {
			state.BackgroundWorkflow = nil
		}
		state.Mu.Unlock()
		return
	}
	state.Mu.Lock()
	if state.BackgroundWorkflow == workflow {
		workflow.Waiting = false
		workflow.Continuing = false
	}
	state.Mu.Unlock()
}

func (s *Service) hasPendingBackgroundTasks(state *SessionState, submissionID string) bool {
	if state == nil || strings.TrimSpace(submissionID) == "" {
		return false
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	for _, task := range state.BackgroundTasks {
		if task != nil && strings.TrimSpace(task.Target.SubmissionID) == strings.TrimSpace(submissionID) &&
			task.Target.IsBackgrounded && !task.Notified {
			return true
		}
	}
	return false
}

func backgroundWorkflowContinuationPrompt(events []claudecli.BackgroundTaskEvent, steerInputs []BackgroundWorkflowSteerInput) string {
	var lines []string
	for i, event := range events {
		status := strings.TrimSpace(event.Status)
		if status == "" {
			status = "completed"
		}
		lines = append(lines, fmt.Sprintf("%d. 状态：%s", i+1, status))
		if description := strings.TrimSpace(event.Description); description != "" {
			lines = append(lines, "   任务："+description)
		}
		if summary := strings.TrimSpace(event.Summary); summary != "" {
			lines = append(lines, "   结果："+summary)
		}
		if outputFile := strings.TrimSpace(event.OutputFile); outputFile != "" {
			lines = append(lines, "   输出文件："+outputFile)
		}
	}
	if len(steerInputs) > 0 {
		lines = append(lines, "用户在同一工作流继续期间补充的要求：")
		for i, input := range steerInputs {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, strings.TrimSpace(input.Text)))
		}
	}
	return "上一轮启动的后台 Agent 任务已经结束。请读取并核对下列结果（必要时查看输出文件），继续完成用户原始请求。上一轮的答复不是整个工作流的最终答复。完成剩余工作后再给用户最终答复。\n\n" + strings.Join(lines, "\n")
}

func (s *Service) backgroundTask(state *SessionState, event claudecli.BackgroundTaskEvent) *BackgroundTaskState {
	if state == nil {
		return nil
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	for _, task := range state.BackgroundTasks {
		if task == nil {
			continue
		}
		if strings.TrimSpace(event.TaskID) != "" && task.Target.TaskID == strings.TrimSpace(event.TaskID) {
			return task
		}
		if strings.TrimSpace(event.ToolUseID) != "" && task.Target.ToolUseID == strings.TrimSpace(event.ToolUseID) {
			return task
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Event handlers
// ---------------------------------------------------------------------------

func (s *Service) HandleThinkingEvent(state *SessionState, event claudecli.ThinkingEvent) {
	var (
		threadID string
		turnID   string
	)

	state.Mu.Lock()
	turn := state.Turns[event.TurnNumber]
	if turn == nil {
		turn = &TurnState{TurnNumber: event.TurnNumber}
		state.Turns[event.TurnNumber] = turn
	}
	turn.Thinking = strings.TrimSpace(event.FullThinking)
	threadID = strings.TrimSpace(state.SessionID)
	turnID = strings.TrimSpace(turn.TurnID)
	state.Mu.Unlock()

	if s == nil || turnID == "" {
		return
	}
	quietEnabled := s.QuietWorkingCardEnabled()
	if !quietEnabled {
		return
	}
	sessionKey, sub := s.FindSubmissionByTurn(threadID, turnID)
	if sub == nil {
		return
	}
	workspaceCwd := s.WorkspaceCwd(sub.WorkspaceID)
	op := s.PrepareTurnStreamQuietUpdate(sessionKey, sub, threadID, "claude-thinking-"+turnID, map[string]any{
		"type": "reasoning",
	}, workspaceCwd)
	s.ExecuteQuietWorkingCardOp(s.context(), sub, op)
}

func (s *Service) HandleTextEvent(state *SessionState, event claudecli.TextEvent) {
	body := strings.TrimSpace(event.Text)
	if body == "" {
		return
	}

	var (
		threadID string
		turnID   string
	)

	state.Mu.Lock()
	turn := state.Turns[event.TurnNumber]
	if turn == nil {
		turn = &TurnState{TurnNumber: event.TurnNumber}
		state.Turns[event.TurnNumber] = turn
	}
	turn.LastAssistantText = body
	threadID = strings.TrimSpace(state.SessionID)
	turnID = strings.TrimSpace(turn.TurnID)
	state.Mu.Unlock()
	if turnID == "" {
		return
	}
	sub, reuseMessageID := s.prepareQuietWorkingBoundary(threadID, turnID)
	if sub != nil {
		s.ExecuteQuietWorkingCardOp(s.context(), sub, appturn.QuietWorkingCardOp{})
	}
	chunks, ok := s.UpdateOutputSegment(s.context(), threadID, turnID, body, reuseMessageID)
	if !ok {
		return
	}
	state.Mu.Lock()
	if turn := state.Turns[event.TurnNumber]; turn != nil {
		if len(chunks) > 0 {
			turn.DeliveredAnyText = true
			turn.LastTextChunks = append([]appdelivery.SentReplyChunk(nil), chunks...)
		}
	}
	state.Mu.Unlock()
}

func (s *Service) HandleToolStarted(state *SessionState, event claudecli.ToolStartedEvent) {
	state.Mu.Lock()
	if planFilePath := PlanFilePathFromTool(event.Name, event.Input); planFilePath != "" {
		state.LastPlanFilePath = planFilePath
	}
	threadID := strings.TrimSpace(state.SessionID)
	turn := state.Turns[event.TurnNumber]
	state.Mu.Unlock()
	if IsInternalTool(event.Name) || turn == nil || strings.TrimSpace(turn.TurnID) == "" {
		return
	}
	if turnitem.ClassifyDynamicTool(strings.TrimSpace(event.Name)) != turnitem.DynamicToolMCPCategory {
		item := turnitem.NewProtocolItemWithID(strings.TrimSpace(event.ID), map[string]any{
			"type":   "dynamic_tool_call",
			"id":     strings.TrimSpace(event.ID),
			"tool":   strings.TrimSpace(event.Name),
			"status": "completed",
			"input":  event.Input,
		})
		s.CompleteTurnItemPayload(s.context(), threadID, turn.TurnID, strings.TrimSpace(event.ID), item)
		return
	}
	item := turnitem.NewProtocolItemWithID(strings.TrimSpace(event.ID), map[string]any{
		"type":   "dynamic_tool_call",
		"id":     strings.TrimSpace(event.ID),
		"tool":   strings.TrimSpace(event.Name),
		"status": "in_progress",
		"input":  event.Input,
	})
	s.NoteTurnItemStarted(threadID, turn.TurnID, item)
	s.UpdateInFlightTurnItem(s.context(), threadID, turn.TurnID, strings.TrimSpace(event.ID), item)
}

func (s *Service) HandleToolComplete(state *SessionState, event claudecli.ToolCompleteEvent) {
	state.Mu.Lock()
	threadID := strings.TrimSpace(state.SessionID)
	turn := state.Turns[event.TurnNumber]
	state.Mu.Unlock()
	if IsInternalTool(event.Name) || turn == nil || strings.TrimSpace(turn.TurnID) == "" {
		return
	}
	if turnitem.ClassifyDynamicTool(strings.TrimSpace(event.Name)) != turnitem.DynamicToolMCPCategory {
		return
	}
	item := turnitem.NewProtocolItemWithID(strings.TrimSpace(event.ID), map[string]any{
		"type":   "dynamic_tool_call",
		"id":     strings.TrimSpace(event.ID),
		"tool":   strings.TrimSpace(event.Name),
		"status": "completed",
		"input":  event.Input,
	})
	s.CompleteTurnItemPayload(s.context(), threadID, turn.TurnID, strings.TrimSpace(event.ID), item)
}

func (s *Service) NoteTurnItemStarted(threadID, turnID string, item turnitem.ProtocolItem) {
	if s != nil && s.deps.TurnStream.Port != nil {
		s.deps.TurnStream.Port.NoteTurnItemStarted(threadID, turnID, item)
	}
}

func (s *Service) UpdateInFlightTurnItem(ctx context.Context, threadID, turnID, itemID string, item turnitem.ProtocolItem) {
	if s != nil && s.deps.TurnStream.Port != nil {
		s.deps.TurnStream.Port.UpdateInFlightTurnItem(ctx, threadID, turnID, itemID, item)
	}
}

func (s *Service) handleTurnComplete(state *SessionState, event claudecli.TurnCompleteEvent) {
	completedAt := time.Now()
	state.Mu.Lock()
	turn := state.Turns[event.TurnNumber]
	threadID := strings.TrimSpace(state.SessionID)
	turnID := ""
	suppressFailedCompletion := false
	deliveredAnyText := false
	lastAssistantText := ""
	lastTextChunks := []appdelivery.SentReplyChunk(nil)
	if turn != nil {
		turnID = strings.TrimSpace(turn.TurnID)
		suppressFailedCompletion = turn.SuppressFailedCompletion && !event.Success
		deliveredAnyText = turn.DeliveredAnyText
		lastAssistantText = strings.TrimSpace(turn.LastAssistantText)
		lastTextChunks = append([]appdelivery.SentReplyChunk(nil), turn.LastTextChunks...)
	}
	if suppressFailedCompletion {
		delete(state.Turns, event.TurnNumber)
		if state.CurrentTurnNumber == event.TurnNumber {
			state.CurrentTurnNumber = 0
		}
		state.InterruptPending = false
		state.Mu.Unlock()
		slog.Warn("suppressing Claude failed completion during turn start",
			"session_key", state.SessionKey,
			"thread_id", threadID,
			"turn_id", turnID,
			"turn_number", event.TurnNumber,
			"error", event.Error,
		)
		return
	}
	interruptPending := state.InterruptPending
	delete(state.Turns, event.TurnNumber)
	if state.CurrentTurnNumber == event.TurnNumber {
		state.CurrentTurnNumber = 0
	}
	state.InterruptPending = false
	state.Mu.Unlock()
	slog.Debug("handleTurnComplete lookup",
		"session_key", state.SessionKey,
		"thread_id", threadID,
		"turn_number", event.TurnNumber,
		"turn_id", turnID,
		"turn_found", turn != nil,
		"success", event.Success,
	)
	if turn == nil || strings.TrimSpace(turn.TurnID) == "" {
		return
	}
	_, completedSubmission := s.FindSubmissionByTurn(threadID, turn.TurnID)

	// Record usage
	s.RecordClaudeThreadUsage(threadID, event.Usage)
	s.RecordTurnTokenUsage(threadID, turn.TurnID, TurnUsageAsThreadUsage(event.Usage))
	if percentage, ok := TurnContextUsagePercent(event.Usage); ok {
		s.RecordTurnContextUsagePercent(turn.TurnID, percentage)
	}
	if event.Error != nil {
		s.RecordTurnError(threadID, turn.TurnID, event.Error.Error())
	}
	if event.Success {
		if sessionKey, sub := s.FindSubmissionByTurn(threadID, turn.TurnID); sub != nil && s.hasPendingBackgroundTasks(state, sub.ID) {
			if s.SuspendTurnForBackgroundTasks(threadID, turn.TurnID) {
				state.Mu.Lock()
				var steerSubmissionIDs []string
				var steerInputs []BackgroundWorkflowSteerInput
				if current := state.BackgroundWorkflow; current != nil && current.SubmissionID == strings.TrimSpace(sub.ID) {
					steerSubmissionIDs = append(steerSubmissionIDs, current.SteerSubmissionIDs...)
					steerInputs = append(steerInputs, current.SteerInputs...)
				}
				state.BackgroundWorkflow = &BackgroundWorkflowState{
					SubmissionID:       strings.TrimSpace(sub.ID),
					ThreadID:           threadID,
					TurnID:             strings.TrimSpace(turn.TurnID),
					SteerSubmissionIDs: steerSubmissionIDs,
					SteerInputs:        steerInputs,
					Waiting:            true,
				}
				if steerID := strings.TrimSpace(turn.SteerSubmissionID); steerID != "" {
					state.BackgroundWorkflow.SteerSubmissionIDs = append(state.BackgroundWorkflow.SteerSubmissionIDs, steerID)
				}
				state.Mu.Unlock()
				slog.Info("Claude foreground turn completed with background agents; keeping submission open",
					"session_key", sessionKey,
					"submission_id", sub.ID,
					"thread_id", threadID,
					"turn_id", turn.TurnID,
				)
				return
			}
		}
	}

	// Handle delivered text completion (both success and error with prior streamed text)
	if deliveredAnyText {
		resultText := strings.TrimSpace(event.Result)
		var finalText string
		if event.Success {
			finalText = strings.TrimSpace(textutil.FirstNonEmpty(lastAssistantText, resultText))
		} else {
			finalText = strings.TrimSpace(textutil.FirstNonEmpty(resultText, lastAssistantText))
		}
		if finalText != "" {
			sub, reuseMessageID := s.prepareQuietWorkingBoundary(threadID, turn.TurnID)
			if sub != nil {
				s.ExecuteQuietWorkingCardOp(s.context(), sub, appturn.QuietWorkingCardOp{})
				reuseMessageIDs := []string(nil)
				if id := strings.TrimSpace(reuseMessageID); id != "" {
					reuseMessageIDs = append(reuseMessageIDs, id)
				} else {
					reuseMessageIDs = make([]string, 0, len(lastTextChunks))
					for _, chunk := range lastTextChunks {
						if id := strings.TrimSpace(chunk.MessageID); id != "" {
							reuseMessageIDs = append(reuseMessageIDs, id)
						}
					}
				}
				footerLines := s.turnFinalFooterLines(turn.TurnID, completedAt)
				inThread := s.ReplyInThread(sub)
				results := s.SendFinalMessages(s.context(), sub, finalText, footerLines, inThread, reuseMessageIDs)
				if len(results) > 0 {
					s.MarkTurnStreamFinal(turn.TurnID)
				} else if !s.FinalizeOutputSegment(s.context(), threadID, turn.TurnID, finalText) {
					s.CompleteTurnItem(s.context(), threadID, turn.TurnID, "claude-agent-"+turn.TurnID, map[string]any{
						"type":  "agent_message",
						"id":    "claude-agent-" + turn.TurnID,
						"text":  finalText,
						"phase": "final_answer",
					})
				}
			}
		}
	}

	// Handle non-delivered text completion
	if !deliveredAnyText {
		finalText := strings.TrimSpace(textutil.FirstNonEmpty(strings.TrimSpace(event.Result), lastAssistantText))
		if finalText != "" {
			sub, reuseMessageID := s.prepareQuietWorkingBoundary(threadID, turn.TurnID)
			if sub != nil {
				s.ExecuteQuietWorkingCardOp(s.context(), sub, appturn.QuietWorkingCardOp{})
				reuseMessageIDs := []string(nil)
				if id := strings.TrimSpace(reuseMessageID); id != "" {
					reuseMessageIDs = append(reuseMessageIDs, id)
				}
				footerLines := s.turnFinalFooterLines(turn.TurnID, completedAt)
				inThread := s.ReplyInThread(sub)
				results := s.SendFinalMessages(s.context(), sub, finalText, footerLines, inThread, reuseMessageIDs)
				if len(results) > 0 {
					s.MarkTurnStreamFinal(turn.TurnID)
				} else if !s.FinalizeOutputSegment(s.context(), threadID, turn.TurnID, finalText) {
					s.CompleteTurnItem(s.context(), threadID, turn.TurnID, "claude-agent-"+turn.TurnID, map[string]any{
						"type":  "agent_message",
						"id":    "claude-agent-" + turn.TurnID,
						"text":  finalText,
						"phase": "final_answer",
					})
				}
			} else if !s.FinalizeOutputSegment(s.context(), threadID, turn.TurnID, finalText) {
				s.CompleteTurnItem(s.context(), threadID, turn.TurnID, "claude-agent-"+turn.TurnID, map[string]any{
					"type":  "agent_message",
					"id":    "claude-agent-" + turn.TurnID,
					"text":  finalText,
					"phase": "final_answer",
				})
			}
		}
	}

	// Determine turn status
	status := "completed"
	if !event.Success {
		if interruptPending {
			status = "interrupted"
		} else {
			status = "failed"
		}
	}
	s.FinishTurn(threadID, turn.TurnID, status)
	state.Mu.Lock()
	var completedSteerSubmissionIDs []string
	if workflow := state.BackgroundWorkflow; workflow != nil && completedSubmission != nil && workflow.SubmissionID == strings.TrimSpace(completedSubmission.ID) {
		completedSteerSubmissionIDs = append(completedSteerSubmissionIDs, workflow.SteerSubmissionIDs...)
		state.BackgroundWorkflow = nil
	}
	state.Mu.Unlock()

	// Finalize the steer submission if one was attached to this turn.
	// The steer message was processed as part of this conversation round,
	// so its submission completes together with the turn.
	if steerID := strings.TrimSpace(turn.SteerSubmissionID); steerID != "" {
		s.FinishSteerSubmission(steerID, status)
	}
	for _, steerID := range completedSteerSubmissionIDs {
		s.FinishSteerSubmission(steerID, status)
	}
}

func (s *Service) HandleSessionError(state *SessionState, event claudecli.ErrorEvent) {
	state.Mu.Lock()
	sessionKey := strings.TrimSpace(state.SessionKey)
	threadID := strings.TrimSpace(state.SessionID)
	turn := state.Turns[event.TurnNumber]
	turnID := ""
	if turn != nil {
		turnID = strings.TrimSpace(turn.TurnID)
	}
	state.Mu.Unlock()
	slog.Warn("Claude session event error",
		"session_key", sessionKey,
		"thread_id", threadID,
		"turn_id", turnID,
		"turn_number", event.TurnNumber,
		"context", event.Context,
		"error", event.Error,
	)
	if turn == nil || strings.TrimSpace(turn.TurnID) == "" {
		if IsFatalSessionErrorFromState(state, event) {
			s.FailClaudeSessionWork(sessionKey, threadID, event.Error)
		}
		return
	}
	if event.Error != nil {
		s.RecordTurnError(threadID, turn.TurnID, event.Error.Error())
	}
	if IsFatalSessionErrorFromState(state, event) {
		s.FailClaudeSessionWork(sessionKey, threadID, event.Error)
	}
}

func (s *Service) cleanupStaleSessionOps(state *SessionState) {
	if s == nil || state == nil {
		return
	}
	state.Mu.Lock()
	sessionKey := strings.TrimSpace(state.SessionKey)
	threadID := strings.TrimSpace(state.SessionID)
	state.Mu.Unlock()
	if sessionKey == "" {
		return
	}
	// The event loop only exits when the CLI process is gone, so any request
	// still waiting for an answer died with it — including requests whose turn
	// already completed (background agents).
	s.expireSessionInteractions(sessionKey, "session ended")

	sess := s.GetSession(sessionKey)
	if sess == nil || !s.SessionHasActiveOps(sess) {
		return
	}
	slog.Warn("Claude event loop exited with stale active operations, forcing cleanup",
		"session_key", sessionKey,
		"thread_id", threadID,
	)
	for _, op := range sess.ActiveOperations {
		tID := strings.TrimSpace(op.TurnID)
		if tID != "" {
			s.FinishTurn(threadID, tID, "failed")
		}
	}
	sess = s.GetSession(sessionKey)
	if sess != nil && s.SessionHasActiveOps(sess) {
		s.FailBackendActiveWork("claude", sessionKey, threadID, "Claude 会话事件循环异常退出")
	}
}

// ---------------------------------------------------------------------------
// Permission and interactive tool handlers
// ---------------------------------------------------------------------------

// currentTurnID returns the turn the session's stream is currently inside.
func (s *Service) currentTurnID(state *SessionState) (threadID, turnID string) {
	state.Mu.Lock()
	defer state.Mu.Unlock()
	threadID = strings.TrimSpace(state.SessionID)
	if turn := state.Turns[state.CurrentTurnNumber]; turn != nil {
		turnID = strings.TrimSpace(turn.TurnID)
	}
	return threadID, turnID
}

// interactionTarget resolves where an interactive card must be delivered.
//
// A live submission bound to the turn wins, which keeps foreground approvals
// in the same reply context as their turn. When the producing turn is already
// gone (background agents, or a turn that completed while the user was
// deciding) the session's durable Feishu anchors are used instead, so the
// request is still shown to the user rather than denied.
func (s *Service) interactionTarget(state *SessionState, sessionKey string, sub *domainsubmission.Submission, threadID, turnID string) InteractionTarget {
	target := InteractionTarget{
		SessionKey: strings.TrimSpace(sessionKey),
		ThreadID:   strings.TrimSpace(threadID),
		TurnID:     strings.TrimSpace(turnID),
	}
	if state != nil {
		if target.SessionKey == "" {
			target.SessionKey = strings.TrimSpace(state.SessionKey)
		}
		if target.ThreadID == "" {
			target.ThreadID = strings.TrimSpace(state.SessionID)
		}
		target.WorkspaceID = strings.TrimSpace(state.WorkspaceID)
	}
	if sub != nil {
		target.Submission = sub
		target.WorkspaceID = textutil.FirstNonEmpty(strings.TrimSpace(sub.WorkspaceID), target.WorkspaceID)
		target.ChatID = strings.TrimSpace(sub.ChatID)
		target.TriggerMessageID = strings.TrimSpace(sub.TriggerMessageID)
		target.UserID = strings.TrimSpace(sub.UserID)
		return target
	}
	if s != nil && s.deps.Lookup.GetSession != nil && target.SessionKey != "" {
		if sess := s.deps.Lookup.GetSession(target.SessionKey); sess != nil {
			target.WorkspaceID = textutil.FirstNonEmpty(strings.TrimSpace(sess.WorkspaceID), target.WorkspaceID)
			target.ChatID = strings.TrimSpace(sess.ChatID)
			target.TriggerMessageID = strings.TrimSpace(sess.RootMessageID)
			target.UserID = strings.TrimSpace(sess.OwnerUserID)
			if target.ThreadID == "" {
				target.ThreadID = strings.TrimSpace(sess.ActiveThreadID)
			}
			if target.TurnID == "" {
				target.TurnID = strings.TrimSpace(sess.ActiveTurnID)
			}
		}
	}
	return target
}

// backgroundTaskTargetForAgent resolves the task that spawned a subagent.
//
// can_use_tool carries agent_id for subagent-originated requests, and the CLI
// uses the same id as system/task_started's task_id (verified against
// claude 2.1.285). Matching them gives the request the exact turn, chat and
// trigger message of the task that produced it, instead of guessing from
// whichever turn happens to be current.
func (s *Service) backgroundTaskTargetForAgent(state *SessionState, agentID string) (BackgroundTaskTarget, bool) {
	agentID = strings.TrimSpace(agentID)
	if state == nil || agentID == "" {
		return BackgroundTaskTarget{}, false
	}
	state.Mu.Lock()
	defer state.Mu.Unlock()
	task := state.BackgroundTasks[agentID]
	if task == nil {
		return BackgroundTaskTarget{}, false
	}
	return task.Target, true
}

// interactionTargetForTask builds the delivery anchor from a background task's
// captured target. The spawning turn's submission is used when it is still
// live (foreground subagents), otherwise the request is delivered detached to
// the conversation that started the task.
func (s *Service) interactionTargetForTask(state *SessionState, task BackgroundTaskTarget) InteractionTarget {
	target := InteractionTarget{
		SessionKey:       strings.TrimSpace(task.SessionKey),
		WorkspaceID:      strings.TrimSpace(task.WorkspaceID),
		ChatID:           strings.TrimSpace(task.ChatID),
		TriggerMessageID: strings.TrimSpace(task.TriggerMessageID),
		UserID:           strings.TrimSpace(task.UserID),
		ThreadID:         strings.TrimSpace(task.ThreadID),
		TurnID:           strings.TrimSpace(task.TurnID),
	}
	// Only a task that recorded its own turn may bind a live submission. A task
	// registered without one (resumed subagent) must not be bound to whatever
	// turn happens to be running.
	if target.TurnID != "" {
		if sessionKey, sub := s.FindSubmissionByTurn(target.ThreadID, target.TurnID); sub != nil {
			target.Submission = sub
			if trimmed := strings.TrimSpace(sessionKey); trimmed != "" {
				target.SessionKey = trimmed
			}
			target.WorkspaceID = textutil.FirstNonEmpty(strings.TrimSpace(sub.WorkspaceID), target.WorkspaceID)
		}
	}
	if state != nil && target.SessionKey == "" {
		target.SessionKey = strings.TrimSpace(state.SessionKey)
	}
	return target
}

// deliverable reports whether the target can reach the user at all. A live
// submission is always attempted; a detached request needs an actual chat or
// message to reply to (a session key alone is not a destination).
func (t InteractionTarget) deliverable() bool {
	if t.Submission != nil {
		return true
	}
	return strings.TrimSpace(t.ChatID) != "" || strings.TrimSpace(t.TriggerMessageID) != ""
}

// releaseUnansweredInteraction releases a pending interaction whose wait ended
// without an answer and closes out its card.
//
// A withdrawn request means the CLI stopped waiting — typically a turn that was
// interrupted while the card was still open. The card is expired so it cannot
// be answered afterwards, and nothing is written back: the CLI ignores
// responses for withdrawn requests. Any other cause is a session teardown,
// where expireSessionInteractions owns the same cleanup.
func (s *Service) releaseUnansweredInteraction(state *SessionState, requestID string, ctx context.Context) {
	reason := "session reset"
	if errors.Is(context.Cause(ctx), claudecli.ErrControlRequestWithdrawn) {
		reason = "request withdrawn"
	}
	_ = s.CancelPending(requestID, reason)
	if s == nil || s.deps.Interactive.ExpireInteractionCards == nil || state == nil {
		return
	}
	sessionKey := strings.TrimSpace(state.SessionKey)
	if sessionKey == "" {
		return
	}
	s.deps.Interactive.ExpireInteractionCards(sessionKey, []string{requestID}, reason)
}

func (s *Service) sendApprovalCard(requestID string, target InteractionTarget, presentation appapproval.Presentation) error {
	if !target.Detached() {
		return s.SendClaudeApprovalCard(requestID, target.SessionKey, target.Submission, presentation)
	}
	if s.deps.Interactive.SendDetachedApprovalCard == nil {
		return fmt.Errorf("claude approval delivery unavailable")
	}
	return s.deps.Interactive.SendDetachedApprovalCard(requestID, target, presentation)
}

func (s *Service) sendUserInputCard(requestID string, target InteractionTarget, payload apppendingforms.ToolUserInputPayload) error {
	if !target.Detached() {
		return s.SendClaudeUserInputCard(requestID, target.SessionKey, target.Submission, payload)
	}
	if s.deps.Interactive.SendDetachedUserInputCard == nil {
		return fmt.Errorf("claude question delivery unavailable")
	}
	return s.deps.Interactive.SendDetachedUserInputCard(requestID, target, payload)
}

func (s *Service) sendUserInputFormCard(requestID string, target InteractionTarget, payload apppendingforms.ToolUserInputPayload) error {
	if !target.Detached() {
		return s.SendClaudeUserInputFormCard(requestID, target.SessionKey, target.Submission, payload)
	}
	if s.deps.Interactive.SendDetachedUserInputFormCard == nil {
		return fmt.Errorf("claude question delivery unavailable")
	}
	return s.deps.Interactive.SendDetachedUserInputFormCard(requestID, target, payload)
}

func (s *Service) sendPlanModeCard(requestID string, target InteractionTarget, body string) error {
	if !target.Detached() {
		return s.SendClaudePlanModeCard(requestID, target.SessionKey, target.Submission, target.ThreadID, target.TurnID, body)
	}
	if s.deps.Interactive.SendDetachedPlanModeCard == nil {
		return fmt.Errorf("claude plan confirmation unavailable")
	}
	return s.deps.Interactive.SendDetachedPlanModeCard(requestID, target, body)
}

func (s *Service) handlePermission(ctx context.Context, state *SessionState, req *claudecli.PermissionRequest) (*claudecli.PermissionResponse, error) {
	if state == nil || req == nil {
		return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: "invalid permission request"}, nil
	}
	threadID, turnID := s.currentTurnID(state)

	sessionKey, sub := s.FindSubmissionByTurn(threadID, turnID)
	target := s.interactionTarget(state, sessionKey, sub, threadID, turnID)
	// A subagent request is attributed to the task that spawned it: agent_id is
	// the CLI's task_id, so the card is delivered to the turn and conversation
	// that actually produced it rather than to whatever turn is current.
	sourceTask := BackgroundTaskTarget{}
	if task, ok := s.backgroundTaskTargetForAgent(state, req.AgentID); ok {
		if taskTarget := s.interactionTargetForTask(state, task); taskTarget.deliverable() {
			target = taskTarget
			sourceTask = task
		}
	}
	if !target.deliverable() {
		// No live turn and no conversation to ask (warmup or probe sessions):
		// the only case where a permission request is denied without asking.
		slog.Warn("claude permission request has no delivery target",
			"session_key", state.SessionKey,
			"thread_id", threadID,
			"turn_id", turnID,
			"tool", req.ToolName,
			"agent_id", req.AgentID,
		)
		return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: "no active submission for approval"}, nil
	}

	requestID := strings.TrimSpace(req.RequestID)
	sessionUpdates := SafeClaudeSessionPermissionUpdates(req.PermissionSuggestions)
	sessionLabel := DescribeClaudeSessionPermissionUpdates(sessionUpdates)
	presentation := s.approvalPresentation(target.WorkspaceID, req)
	presentation.ThreadID = target.ThreadID
	presentation.TurnID = target.TurnID
	presentation.ItemID = requestID
	presentation.Payload.SessionActionLabel = sessionLabel
	if strings.TrimSpace(req.AgentID) != "" {
		// Subagent-originated request: record which agent asked, which task it
		// belongs to, and whether it could still be bound to that turn.
		slog.Debug("claude subagent permission request",
			"session_key", target.SessionKey,
			"thread_id", target.ThreadID,
			"turn_id", target.TurnID,
			"agent_id", req.AgentID,
			"tool_use_id", req.ToolUseID,
			"tool", req.ToolName,
			"detached", target.Detached(),
			"attributed_task", sourceTask.TaskID,
		)
	}
	if description := strings.TrimSpace(sourceTask.Description); description != "" {
		label := "子 Agent"
		if sourceTask.IsBackgrounded {
			label = "后台 Agent"
		}
		presentation.Body = strings.TrimSpace(presentation.Body) + "\n\n来源：" + label + "「" + description + "」"
	}

	pending := &PendingInteraction{
		Kind:                     presentation.Kind.String(),
		Session:                  state,
		Tool:                     req.ToolName,
		SessionPermissionUpdates: CopySessionPermissionUpdates(sessionUpdates),
		RespCh:                   make(chan PendingResponse, 1),
	}
	// Register before delivering the card so an immediate click can never
	// race the delivery.
	s.storePending(requestID, pending)
	if err := s.sendApprovalCard(requestID, target, presentation); err != nil {
		_ = s.takePending(requestID)
		slog.Error("claude approval card delivery failed, denying request",
			"session_key", target.SessionKey,
			"thread_id", target.ThreadID,
			"turn_id", target.TurnID,
			"request_id", requestID,
			"agent_id", req.AgentID,
			"tool_use_id", req.ToolUseID,
			"detached", target.Detached(),
			"error", err,
		)
		return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: err.Error()}, nil
	}
	select {
	case <-ctx.Done():
		s.releaseUnansweredInteraction(state, requestID, ctx)
		return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: ctx.Err().Error()}, nil
	case resp := <-pending.RespCh:
		if resp.Err != nil {
			return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: resp.Err.Error()}, nil
		}
		if resp.Approval == nil {
			return &claudecli.PermissionResponse{Behavior: claudecli.PermissionDeny, Message: "approval response missing"}, nil
		}
		return resp.Approval, nil
	}
}

func (s *Service) handleAskUserQuestion(ctx context.Context, state *SessionState, questions []claudecli.Question) (map[string]string, error) {
	threadID, turnID := s.currentTurnID(state)

	sessionKey, sub := s.FindSubmissionByTurn(threadID, turnID)
	target := s.interactionTarget(state, sessionKey, sub, threadID, turnID)
	if !target.deliverable() {
		return nil, fmt.Errorf("no active submission for question")
	}

	requestID := "claude-question-" + strings.TrimSpace(turnID)
	if nextID, err := s.NextLocalID("claude-question"); err == nil && strings.TrimSpace(nextID) != "" {
		requestID = nextID
	}
	payload := apppendingforms.ToolUserInputPayload{
		ThreadID:  target.ThreadID,
		TurnID:    target.TurnID,
		ItemID:    requestID,
		Questions: QuestionsAsToolUserInput(questions),
	}
	if len(payload.Questions) == 0 {
		return nil, fmt.Errorf("Claude question payload was empty")
	}

	pending := &PendingInteraction{
		Kind:   "question",
		RespCh: make(chan PendingResponse, 1),
	}
	// Register before delivering the card so an immediate click can never
	// race the delivery.
	s.storePending(requestID, pending)

	var err error
	if len(payload.Questions) == 1 && len(payload.Questions[0].Options) > 0 && len(payload.Questions[0].Options) <= 3 && !payload.Questions[0].MultiSelect && !payload.Questions[0].IsOther {
		err = s.sendUserInputCard(requestID, target, payload)
	} else {
		err = s.sendUserInputFormCard(requestID, target, payload)
	}
	if err != nil {
		_ = s.takePending(requestID)
		return nil, err
	}
	select {
	case <-ctx.Done():
		s.releaseUnansweredInteraction(state, requestID, ctx)
		return nil, ctx.Err()
	case resp := <-pending.RespCh:
		if resp.Err != nil {
			return nil, resp.Err
		}
		if resp.Answers == nil {
			return nil, fmt.Errorf("question response missing answers")
		}
		return resp.Answers, nil
	}
}

func (s *Service) HandleExitPlanMode(ctx context.Context, state *SessionState, plan claudecli.PlanInfo) (string, error) {
	threadID, turnID := s.currentTurnID(state)

	state.Mu.Lock()
	workspaceID := strings.TrimSpace(state.WorkspaceID)
	planFilePath := strings.TrimSpace(state.LastPlanFilePath)
	startedAt := state.StartedAt
	state.Mu.Unlock()

	sessionKey, sub := s.FindSubmissionByTurn(threadID, turnID)
	target := s.interactionTarget(state, sessionKey, sub, threadID, turnID)
	if !target.deliverable() {
		return "", fmt.Errorf("no active submission for plan confirmation")
	}

	workspaceID = textutil.FirstNonEmpty(target.WorkspaceID, workspaceID)
	workspaceCwdVal := s.WorkspaceCwd(workspaceID)
	plan = EnrichPlanForDisplay(plan, planFilePath, workspaceCwdVal, startedAt)

	requestID := "claude-plan-" + strings.TrimSpace(turnID)
	if nextID, err := s.NextLocalID("claude-plan"); err == nil && strings.TrimSpace(nextID) != "" {
		requestID = nextID
	}

	pending := &PendingInteraction{
		Kind:   "plan",
		RespCh: make(chan PendingResponse, 1),
	}
	// Register before delivering the card so an immediate click can never
	// race the delivery.
	s.storePending(requestID, pending)
	if err := s.sendPlanModeCard(requestID, target, PlanModeBody(plan)); err != nil {
		_ = s.takePending(requestID)
		return "", err
	}
	select {
	case <-ctx.Done():
		s.releaseUnansweredInteraction(state, requestID, ctx)
		return "", ctx.Err()
	case resp := <-pending.RespCh:
		if resp.Err != nil {
			return "", resp.Err
		}
		if strings.TrimSpace(resp.Feedback) == "" {
			return "", fmt.Errorf("plan feedback is required")
		}
		return strings.TrimSpace(resp.Feedback), nil
	}
}

// ---------------------------------------------------------------------------
// Approval presentation
// ---------------------------------------------------------------------------

func (s *Service) approvalPresentation(workspaceID string, req *claudecli.PermissionRequest) appapproval.Presentation {
	workspaceCwdFunc := func(wsID string) string {
		return s.WorkspaceCwd(wsID)
	}
	return RenderApprovalPresentation(workspaceID, req, workspaceCwdFunc)
}

// ---------------------------------------------------------------------------
// Quiet working card helpers
// ---------------------------------------------------------------------------

func (s *Service) prepareQuietWorkingBoundary(threadID, turnID string) (*domainsubmission.Submission, string) {
	if s == nil || strings.TrimSpace(turnID) == "" {
		return nil, ""
	}
	_, sub := s.FindSubmissionByTurn(threadID, turnID)
	if sub == nil {
		return nil, ""
	}
	return sub, s.PrepareTurnStreamQuietBoundary(turnID)
}

func (s *Service) turnFinalFooterLines(turnID string, completedAt time.Time) []string {
	return s.TurnFinalFooterLines(turnID, completedAt)
}

// ---------------------------------------------------------------------------
// Interactive handler — bridges claudecli callbacks to service methods
// ---------------------------------------------------------------------------

type interactiveHandler struct {
	askQuestion func(context.Context, []claudecli.Question) (map[string]string, error)
	exitPlan    func(context.Context, claudecli.PlanInfo) (string, error)
}

func (h *interactiveHandler) HandleAskUserQuestion(ctx context.Context, questions []claudecli.Question) (map[string]string, error) {
	if h == nil || h.askQuestion == nil {
		return nil, errors.New("interactive handler not configured")
	}
	return h.askQuestion(ctx, questions)
}

func (h *interactiveHandler) HandleExitPlanMode(ctx context.Context, plan claudecli.PlanInfo) (string, error) {
	if h == nil || h.exitPlan == nil {
		return "", errors.New("interactive handler not configured")
	}
	return h.exitPlan(ctx, plan)
}

// ---------------------------------------------------------------------------
// Fatal session error check
// ---------------------------------------------------------------------------

// IsFatalSessionErrorFromState checks if the event is a fatal session error.
func IsFatalSessionErrorFromState(state *SessionState, event claudecli.ErrorEvent) bool {
	stopped := false
	exitErr := false
	if state != nil && state.Session != nil {
		stopped = state.Session.Stopped()
		exitErr = state.Session.ExitError() != nil
	}
	return IsFatalSessionError(stopped, exitErr, event.Error)
}

// CanRetryFreshSession keeps a configuration-driven resume failure from silently
// discarding context. A successful first turn releases this extra protection.
func (s *Service) CanRetryFreshSession(sessionKey string) bool {
	current, err := s.sessionState(sessionKey)
	if err != nil {
		return true
	}
	current.Mu.Lock()
	defer current.Mu.Unlock()
	return !current.PreserveResumeOnFailure
}

func (s *Service) context() context.Context {
	if s != nil && s.deps.Context != nil {
		return s.deps.Context()
	}
	return context.Background()
}
