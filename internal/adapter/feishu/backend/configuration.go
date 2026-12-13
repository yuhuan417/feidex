package backend

import (
	"context"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	catalog "feidex/internal/domain/modelconfig"
	"feidex/internal/textutil"
	"fmt"
	"strings"
	"sync"

	appdebugview "feidex/internal/adapter/feishu/debugview"
	appquietmode "feidex/internal/adapter/feishu/quietmode"
	appthreadview "feidex/internal/adapter/feishu/threadview"
	"feidex/internal/buildinfo"
	"feidex/internal/config"
	"feidex/internal/feishu"
	appruntime "feidex/internal/runtime"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

const (
	// ClaudeWorkspaceCommandUsage is the usage string for /workspace in Claude mode.
	ClaudeWorkspaceCommandUsage = "/workspace | /workspace list | /workspace new | /workspace new worktree [BRANCH] [ID] | /workspace clone GIT_URL [ID] [--parent DIR] | /workspace use ID | /workspace delete [ID] | /workspace delete --force ID | /workspace permissions [MODE|inherit]"
)

// ConfigurationService handles backend-specific configuration display and
// model/workspace configuration card rendering.
type configSource interface {
	Config() *config.Config
	ConfigMu() *sync.RWMutex
	Backend() string
	FrontendConfigIndex() int
}

type ConfigurationService struct {
	Permissions PermissionDependencies
	deps        ConfigurationDeps
}

type ConfigurationCommandDeps struct {
	HandleCodexModelCommand  func(msg *feishu.InboundMessage, args []string) error
	HandleClaudeModelCommand func(msg *feishu.InboundMessage, args []string) error
	HandleDSHModelCommand    func(msg *feishu.InboundMessage, args []string) error
	HandleAGYModelCommand    func(msg *feishu.InboundMessage, args []string) error
}

type ConfigurationClaudeDeps struct {
	CompleteModelSet          func(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionAdd    func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionRemove func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteEffortSet         func(action *feishu.CardAction, effort string) (*callback.CardActionTriggerResponse, error)
}

type ConfigurationDSHDeps struct {
	CompleteModelSet          func(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionAdd    func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionRemove func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteEffortSet         func(action *feishu.CardAction, effort string) (*callback.CardActionTriggerResponse, error)
}

type ConfigurationAGYDeps struct {
	CompleteModelSet          func(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionAdd    func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionRemove func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteEffortSet         func(action *feishu.CardAction, effort string) (*callback.CardActionTriggerResponse, error)
}

type ConfigurationCodexDeps struct {
	CompleteCodexGlobalModelSet           func(*feishu.CardAction, string) (*callback.CardActionTriggerResponse, error)
	CompleteCodexGlobalReasoningEffortSet func(*feishu.CardAction, string) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionAdd                func(*feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	CompleteModelOptionRemove             func(*feishu.CardAction) (*callback.CardActionTriggerResponse, error)
	FetchModelList                        func(ctx context.Context) (catalog.ModelListResult, error)
	FetchPlanCollaborationModePreset      func(ctx context.Context) (*catalog.CollaborationModeMask, error)
	RenderModelConfigCard                 func(result catalog.ModelListResult, planPreset *catalog.CollaborationModeMask, sessionKey, menuAction string) map[string]any
}

type ConfigurationDeps struct {
	Permissions PermissionDependencies
	Driver      Driver
	Commands    ConfigurationCommandDeps
	Claude      ConfigurationClaudeDeps
	DSH         ConfigurationDSHDeps
	AGY         ConfigurationAGYDeps
	Codex       ConfigurationCodexDeps
}

// NewConfigurationService creates a new ConfigurationService.
func NewConfigurationService(deps ConfigurationDeps) ConfigurationService {
	if deps.Driver == nil && deps.Permissions != nil {
		deps.Driver = DriverForKind(configuredBackend(deps.Permissions))
	}
	return ConfigurationService{Permissions: deps.Permissions, deps: deps}
}

func (s ConfigurationService) HandleModelCommand(msg *feishu.InboundMessage, args []string) error {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		if s.deps.Commands.HandleCodexModelCommand == nil {
			return fmt.Errorf("Codex model command handler not configured")
		}
		return s.deps.Commands.HandleCodexModelCommand(msg, args)
	case domainbackend.BackendClaude:
		if s.deps.Commands.HandleClaudeModelCommand == nil {
			return fmt.Errorf("Claude model command handler not configured")
		}
		return s.deps.Commands.HandleClaudeModelCommand(msg, args)
	case domainbackend.BackendDSH:
		if s.deps.Commands.HandleDSHModelCommand == nil {
			return fmt.Errorf("DSH model command handler not configured")
		}
		return s.deps.Commands.HandleDSHModelCommand(msg, args)
	case domainbackend.BackendAGY:
		if s.deps.Commands.HandleAGYModelCommand == nil {
			return fmt.Errorf("AGY model command handler not configured")
		}
		return s.deps.Commands.HandleAGYModelCommand(msg, args)
	default:
		return unsupportedBackendError(configuredBackend(s.Permissions))
	}
}

func (s ConfigurationService) CompleteClaudeModelSet(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error) {
	if s.deps.Claude.CompleteModelSet == nil {
		return nil, fmt.Errorf("Claude model set handler not configured")
	}
	return s.deps.Claude.CompleteModelSet(action, modelID)
}

func (s ConfigurationService) CompleteClaudeEffortSet(action *feishu.CardAction, effort string) (*callback.CardActionTriggerResponse, error) {
	if s.deps.Claude.CompleteEffortSet == nil {
		return nil, fmt.Errorf("Claude effort set handler not configured")
	}
	return s.deps.Claude.CompleteEffortSet(action, effort)
}

func (s ConfigurationService) CompleteClaudeModelOptionAdd(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	if configuredBackend(s.Permissions) != domainbackend.BackendClaude {
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
	if s.deps.Claude.CompleteModelOptionAdd == nil {
		return nil, fmt.Errorf("Claude model option add handler not configured")
	}
	return s.deps.Claude.CompleteModelOptionAdd(action)
}

func (s ConfigurationService) CompleteClaudeModelOptionRemove(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	if configuredBackend(s.Permissions) != domainbackend.BackendClaude {
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
	if s.deps.Claude.CompleteModelOptionRemove == nil {
		return nil, fmt.Errorf("Claude model option remove handler not configured")
	}
	return s.deps.Claude.CompleteModelOptionRemove(action)
}

// CompleteModelOptionAdd completes a candidate-model add action, dispatching
// by backend so each backend's card manages its own candidate list.
func (s ConfigurationService) CompleteModelOptionAdd(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		if s.deps.Codex.CompleteModelOptionAdd == nil {
			return nil, fmt.Errorf("Codex model operations not configured")
		}
		return s.deps.Codex.CompleteModelOptionAdd(action)
	case domainbackend.BackendClaude:
		return s.CompleteClaudeModelOptionAdd(action)
	case domainbackend.BackendDSH:
		if s.deps.DSH.CompleteModelOptionAdd == nil {
			return nil, fmt.Errorf("DSH model option add handler not configured")
		}
		return s.deps.DSH.CompleteModelOptionAdd(action)
	case domainbackend.BackendAGY:
		if s.deps.AGY.CompleteModelOptionAdd == nil {
			return nil, fmt.Errorf("AGY model option add handler not configured")
		}
		return s.deps.AGY.CompleteModelOptionAdd(action)
	default:
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
}

// CompleteModelOptionRemove completes a candidate-model remove action,
// dispatching by backend.
func (s ConfigurationService) CompleteModelOptionRemove(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		if s.deps.Codex.CompleteModelOptionRemove == nil {
			return nil, fmt.Errorf("Codex model operations not configured")
		}
		return s.deps.Codex.CompleteModelOptionRemove(action)
	case domainbackend.BackendClaude:
		return s.CompleteClaudeModelOptionRemove(action)
	case domainbackend.BackendDSH:
		if s.deps.DSH.CompleteModelOptionRemove == nil {
			return nil, fmt.Errorf("DSH model option remove handler not configured")
		}
		return s.deps.DSH.CompleteModelOptionRemove(action)
	case domainbackend.BackendAGY:
		if s.deps.AGY.CompleteModelOptionRemove == nil {
			return nil, fmt.Errorf("AGY model option remove handler not configured")
		}
		return s.deps.AGY.CompleteModelOptionRemove(action)
	default:
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
}

func (s ConfigurationService) FetchModelList(ctx context.Context) (catalog.ModelListResult, error) {
	if s.deps.Codex.FetchModelList == nil {
		return catalog.ModelListResult{}, fmt.Errorf("Codex model list fetcher not configured")
	}
	return s.deps.Codex.FetchModelList(ctx)
}

func (s ConfigurationService) RenderModelConfigCard(result catalog.ModelListResult, sessionKey, menuAction string) map[string]any {
	if s.deps.Codex.RenderModelConfigCard == nil {
		return nil
	}
	return s.deps.Codex.RenderModelConfigCard(result, nil, sessionKey, menuAction)
}

// ---------------------------------------------------------------------------
// Pure helpers reimplemented in this package
// ---------------------------------------------------------------------------

func firstNonEmpty(values ...string) string {
	return textutil.FirstNonEmpty(values...)
}

func normalizeClaudePermissionModeValue(value string) string {
	switch strings.TrimSpace(value) {
	case "", "default":
		// Unset and the legacy "default" both mean the unattended posture, so
		// a session that selected "default" resolves like every other layer.
		return string(appruntime.ClaudePermissionModeBypass)
	case string(appruntime.ClaudePermissionModeAcceptEdits):
		return string(appruntime.ClaudePermissionModeAcceptEdits)
	case string(appruntime.ClaudePermissionModeBypass):
		return string(appruntime.ClaudePermissionModeBypass)
	case string(appruntime.ClaudePermissionModePlan):
		return string(appruntime.ClaudePermissionModePlan)
	default:
		return strings.TrimSpace(value)
	}
}

func effectiveClaudePermissionMode(sess *conversation.Session, ws *config.Workspace, cfg config.ClaudeConfig) string {
	if sess != nil {
		if mode := explicitClaudePermissionMode(sess.ActiveClaudePermissionMode); mode != "" {
			return mode
		}
	}
	if ws != nil {
		if mode := explicitClaudePermissionMode(ws.ClaudePermissionMode); mode != "" {
			return mode
		}
	}
	return normalizeClaudePermissionModeValue(cfg.PermissionMode)
}

// explicitClaudePermissionMode returns the mode a layer pins. Unset and the
// literal "default" both mean "follow the layer above", so they report empty
// and the caller keeps walking up the chain.
func explicitClaudePermissionMode(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "default" {
		return ""
	}
	return normalizeClaudePermissionModeValue(value)
}

func claudePermissionModeLabel(value string) string {
	value = normalizeClaudePermissionModeValue(value)
	if value == "" {
		value = string(appruntime.ClaudePermissionModeDefault)
	}
	return "`" + value + "`"
}

func autoRetryEnabled(app configSource) bool {
	cfg := feishuConfig(app)
	return cfg != nil && cfg.AutoRetry
}

func (s ConfigurationService) backendRequiredStatusBody() string {
	return strings.Join([]string{
		"backend: `" + firstNonEmpty(configuredBackend(s.Permissions), "unset") + "`",
		unsupportedBackendUserMessage(configuredBackend(s.Permissions)),
	}, "\n")
}

// ---------------------------------------------------------------------------
// Exported methods
// ---------------------------------------------------------------------------

// BackendWorkspaceCommandUsage returns the /workspace usage string for the
// active backend.
func (s ConfigurationService) BackendWorkspaceCommandUsage() string {
	return s.deps.Driver.Permission().WorkspaceCommandUsage()
}

// HandleBackendModelCommand dispatches model commands for the active backend.
func (s ConfigurationService) HandleBackendModelCommand(msg *feishu.InboundMessage, args []string) error {
	return s.HandleModelCommand(msg, args)
}

// BackendWorkspaceSwitchInFlightNotice returns the notice text for a
// workspace switch that is in flight.
func (s ConfigurationService) BackendWorkspaceSwitchInFlightNotice() string {
	return s.deps.Driver.Conversation().WorkspaceSwitchInFlightNotice()
}

// BackendWorkspaceSwitchBindingFailureNotice returns the notice text for a
// workspace switch binding failure.
func (s ConfigurationService) BackendWorkspaceSwitchBindingFailureNotice() string {
	return s.deps.Driver.Conversation().WorkspaceSwitchBindingFailureNotice()
}

// BackendWorkspaceSwitchBindingNotice returns the notice text for a
// workspace switch binding result.
func (s ConfigurationService) BackendWorkspaceSwitchBindingNotice(binding *conversation.ThreadBinding) string {
	return s.deps.Driver.Conversation().WorkspaceSwitchBindingNotice(binding)
}

// CompleteGlobalModelSet completes a global model set action, dispatching
// by backend.
func (s ConfigurationService) CompleteGlobalModelSet(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error) {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		return s.CompleteCodexGlobalModelSet(action, modelID)
	case domainbackend.BackendClaude:
		if s.deps.Claude.CompleteModelSet != nil {
			return s.CompleteClaudeModelSet(action, modelID)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "Claude model set handler not configured"}}, nil
	case domainbackend.BackendDSH:
		if s.deps.DSH.CompleteModelSet != nil {
			return s.deps.DSH.CompleteModelSet(action, modelID)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "DSH model set handler not configured"}}, nil
	case domainbackend.BackendAGY:
		if s.deps.AGY.CompleteModelSet != nil {
			return s.deps.AGY.CompleteModelSet(action, modelID)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "AGY model set handler not configured"}}, nil
	default:
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
}

// CompleteCodexGlobalModelSet completes a Codex global model set action.
func (s ConfigurationService) CompleteCodexGlobalModelSet(action *feishu.CardAction, value string) (*callback.CardActionTriggerResponse, error) {
	if s.deps.Codex.CompleteCodexGlobalModelSet == nil {
		return nil, fmt.Errorf("Codex model operations not configured")
	}
	return s.deps.Codex.CompleteCodexGlobalModelSet(action, value)
}

// CompleteGlobalReasoningEffortSet completes a global reasoning effort set
// action, dispatching by backend.
func (s ConfigurationService) CompleteGlobalReasoningEffortSet(action *feishu.CardAction, reasoningEffort string) (*callback.CardActionTriggerResponse, error) {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		return s.CompleteCodexGlobalReasoningEffortSet(action, reasoningEffort)
	case domainbackend.BackendClaude:
		if s.deps.Claude.CompleteEffortSet != nil {
			return s.CompleteClaudeEffortSet(action, reasoningEffort)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "Claude effort set handler not configured"}}, nil
	case domainbackend.BackendDSH:
		if s.deps.DSH.CompleteEffortSet != nil {
			return s.deps.DSH.CompleteEffortSet(action, reasoningEffort)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "DSH effort set handler not configured"}}, nil
	case domainbackend.BackendAGY:
		if s.deps.AGY.CompleteEffortSet != nil {
			return s.deps.AGY.CompleteEffortSet(action, reasoningEffort)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "AGY effort set handler not configured"}}, nil
	default:
		return unsupportedBackendActionResponse(configuredBackend(s.Permissions)), nil
	}
}

// CompleteCodexGlobalReasoningEffortSet completes a Codex global reasoning
// effort set action.
func (s ConfigurationService) CompleteCodexGlobalReasoningEffortSet(action *feishu.CardAction, value string) (*callback.CardActionTriggerResponse, error) {
	if s.deps.Codex.CompleteCodexGlobalReasoningEffortSet == nil {
		return nil, fmt.Errorf("Codex model operations not configured")
	}
	return s.deps.Codex.CompleteCodexGlobalReasoningEffortSet(action, value)
}

// StatusCardBody returns the status card body text for the given session,
// dispatching by backend.
func (s ConfigurationService) StatusCardBody(sess *conversation.Session) string {
	switch configuredBackend(s.Permissions) {
	case domainbackend.BackendCodex:
		return s.RenderCodexStatusBody(sess)
	case domainbackend.BackendClaude:
		return s.RenderClaudeStatusBody(sess)
	case domainbackend.BackendDSH:
		return s.RenderDSHStatusBody(sess)
	case domainbackend.BackendAGY:
		return s.RenderAGYStatusBody(sess)
	default:
		return s.backendRequiredStatusBody()
	}
}

// RenderDSHStatusBody renders the DSH status card body.
func (s ConfigurationService) RenderDSHStatusBody(sess *conversation.Session) string {
	workspaceID := defaultWorkspaceID(s.Permissions)
	conversationLabel := "-"
	conversationID := "-"
	status := "idle"
	queueLen := 0
	var ws *config.Workspace
	if sess != nil {
		if strings.TrimSpace(sess.WorkspaceID) != "" {
			workspaceID = sess.WorkspaceID
		}
		conversationLabel = appthreadview.CurrentThreadLabel(sess.ActiveThreadName, sess.ActiveThreadPreview, sess.ActiveThreadID)
		conversationID = firstNonEmpty(sess.ActiveThreadID, "-")
		status = firstNonEmpty(sess.Status, "idle")
		queueLen = len(sess.Queue)
	}
	cfg := configurationSnapshot(s.Permissions)
	ws = config.FindWorkspace(cfg, workspaceID)
	model := firstNonEmpty(configuredDSHModel(cfg), "(follow DSH default)")
	effort := firstNonEmpty(configuredDSHEffort(cfg), "(follow DSH default)")
	feishuCfg := feishuConfig(s.Permissions)
	lines := []string{
		"状态: `" + status + "`",
		"backend: `" + firstNonEmpty(configuredBackend(s.Permissions), "unset") + "`",
		"版本: `" + buildinfo.CurrentVersion() + "`",
		"log level: " + appdebugview.RenderRuntimeLogLevelValue(),
		"工作区: `" + workspaceID + "`",
		"会话: " + conversationLabel,
		"session_id: `" + conversationID + "`",
		"DSH model: `" + model + "`",
		"DSH effort: `" + effort + "`",
		"auto retry: `" + map[bool]string{true: "on", false: "off"}[autoRetryEnabled(s.Permissions)] + "`",
		"quiet: `" + appquietmode.StatusText(appquietmode.Mode(feishuCfg)) + "`",
		"queue_len: `" + fmt.Sprintf("%d", queueLen) + "`",
	}
	lines = s.deps.Driver.Permission().AppendStatusLines(s.Permissions, lines[:len(lines)-1], sess, ws)
	lines = append(lines, "queue_len: `"+fmt.Sprintf("%d", queueLen)+"`")
	return strings.Join(lines, "\n")
}

// RenderAGYStatusBody renders the AGY status card body.
func (s ConfigurationService) RenderAGYStatusBody(sess *conversation.Session) string {
	workspaceID := defaultWorkspaceID(s.Permissions)
	conversationLabel := "-"
	conversationID := "-"
	status := "idle"
	queueLen := 0
	var ws *config.Workspace
	if sess != nil {
		if strings.TrimSpace(sess.WorkspaceID) != "" {
			workspaceID = sess.WorkspaceID
		}
		conversationLabel = appthreadview.CurrentThreadLabel(sess.ActiveThreadName, sess.ActiveThreadPreview, sess.ActiveThreadID)
		if strings.TrimSpace(sess.ActiveThreadID) != "" {
			conversationID = sess.ActiveThreadID
		}
		if strings.TrimSpace(sess.Status) != "" {
			status = sess.Status
		}
		queueLen = len(sess.Queue)
	}
	cfg := configurationSnapshot(s.Permissions)
	ws = config.FindWorkspace(cfg, workspaceID)
	model := firstNonEmpty(configuredAGYModel(cfg), "(follow AGY default)")
	effort := firstNonEmpty(configuredAGYEffort(cfg), "(follow AGY default)")
	feishuCfg := feishuConfig(s.Permissions)
	lines := []string{
		"状态: `" + status + "`",
		"backend: `" + firstNonEmpty(configuredBackend(s.Permissions), "unset") + "`",
		"版本: `" + buildinfo.CurrentVersion() + "`",
		"log level: " + appdebugview.RenderRuntimeLogLevelValue(),
		"工作区: `" + workspaceID + "`",
		"会话: " + conversationLabel,
		"session_id: `" + conversationID + "`",
		"AGY model: `" + model + "`",
		"AGY thought_level: `" + effort + "`",
		"auto retry: `" + map[bool]string{true: "on", false: "off"}[autoRetryEnabled(s.Permissions)] + "`",
		"quiet: `" + appquietmode.StatusText(appquietmode.Mode(feishuCfg)) + "`",
		"queue_len: `" + fmt.Sprintf("%d", queueLen) + "`",
	}
	lines = s.deps.Driver.Permission().AppendStatusLines(s.Permissions, lines[:len(lines)-1], sess, ws)
	lines = append(lines, "queue_len: `"+fmt.Sprintf("%d", queueLen)+"`")
	return strings.Join(lines, "\n")
}

// RenderClaudeStatusBody renders the Claude status card body.
func (s ConfigurationService) RenderClaudeStatusBody(sess *conversation.Session) string {
	workspaceID := defaultWorkspaceID(s.Permissions)
	conversationLabel := "-"
	conversationID := "-"
	status := "idle"
	queueLen := 0
	var ws *config.Workspace
	if sess != nil {
		if strings.TrimSpace(sess.WorkspaceID) != "" {
			workspaceID = sess.WorkspaceID
		}
		conversationLabel = appthreadview.CurrentThreadLabel(sess.ActiveThreadName, sess.ActiveThreadPreview, sess.ActiveThreadID)
		conversationID = firstNonEmpty(sess.ActiveThreadID, "-")
		status = firstNonEmpty(sess.Status, "idle")
		queueLen = len(sess.Queue)
	}
	cfg := configurationSnapshot(s.Permissions)
	ws = config.FindWorkspace(cfg, workspaceID)
	model := firstNonEmpty(configuredClaudeModel(cfg), claudeDefaultModelAlias)
	effort := firstNonEmpty(configuredClaudeEffort(cfg), "(follow Claude default)")
	feishuCfg := feishuConfig(s.Permissions)
	lines := []string{
		"状态: `" + status + "`",
		"backend: `" + firstNonEmpty(configuredBackend(s.Permissions), "unset") + "`",
		"版本: `" + buildinfo.CurrentVersion() + "`",
		"log level: " + appdebugview.RenderRuntimeLogLevelValue(),
		"工作区: `" + workspaceID + "`",
		"会话: " + conversationLabel,
		"session_id: `" + conversationID + "`",
		"Claude model: `" + model + "`",
		"Claude effort: `" + effort + "`",
		"auto retry: `" + map[bool]string{true: "on", false: "off"}[autoRetryEnabled(s.Permissions)] + "`",
		"quiet: `" + appquietmode.StatusText(appquietmode.Mode(feishuCfg)) + "`",
		"queue_len: `" + fmt.Sprintf("%d", queueLen) + "`",
	}
	lines = s.deps.Driver.Permission().AppendStatusLines(s.Permissions, lines[:len(lines)-1], sess, ws)
	lines = append(lines, "queue_len: `"+fmt.Sprintf("%d", queueLen)+"`")
	return strings.Join(lines, "\n")
}

// RenderCodexStatusBody renders the Codex status card body.
func (s ConfigurationService) RenderCodexStatusBody(sess *conversation.Session) string {
	workspaceID := defaultWorkspaceID(s.Permissions)
	conversationLabel := "-"
	conversationID := "-"
	status := "idle"
	queueLen := 0
	var ws *config.Workspace
	if sess != nil {
		if strings.TrimSpace(sess.WorkspaceID) != "" {
			workspaceID = sess.WorkspaceID
		}
		conversationLabel = appthreadview.CurrentThreadLabel(sess.ActiveThreadName, sess.ActiveThreadPreview, sess.ActiveThreadID)
		conversationID = firstNonEmpty(sess.ActiveThreadID, "-")
		status = firstNonEmpty(sess.Status, "idle")
		queueLen = len(sess.Queue)
	}
	cfg := configurationSnapshot(s.Permissions)
	ws = config.FindWorkspace(cfg, workspaceID)
	model := configuredGlobalModel(cfg)
	effort := configuredGlobalReasoningEffort(cfg)
	if model == "" {
		model = "(follow app-server default)"
	}
	if effort == "" {
		effort = "(follow model default)"
	}
	feishuCfg := feishuConfig(s.Permissions)
	lines := []string{
		"状态: `" + status + "`",
		"backend: `" + firstNonEmpty(configuredBackend(s.Permissions), "unset") + "`",
		"版本: `" + buildinfo.CurrentVersion() + "`",
		"log level: " + appdebugview.RenderRuntimeLogLevelValue(),
		"工作区: `" + workspaceID + "`",
		"线程: " + conversationLabel,
		"thread_id: `" + conversationID + "`",
		"Bot 默认模型: `" + model + "`",
		"Bot 默认推理强度: `" + effort + "`",
		"auto retry: `" + map[bool]string{true: "on", false: "off"}[autoRetryEnabled(s.Permissions)] + "`",
		"quiet: `" + appquietmode.StatusText(appquietmode.Mode(feishuCfg)) + "`",
		"queue_len: `" + fmt.Sprintf("%d", queueLen) + "`",
	}
	lines = s.deps.Driver.Permission().AppendStatusLines(s.Permissions, lines[:len(lines)-1], sess, ws)
	lines = append(lines, "queue_len: `"+fmt.Sprintf("%d", queueLen)+"`")
	return strings.Join(lines, "\n")
}

func configurationSnapshot(app configSource) *config.Config {
	if app == nil || app.ConfigMu() == nil {
		return nil
	}
	app.ConfigMu().RLock()
	defer app.ConfigMu().RUnlock()
	return config.Clone(app.Config())
}

const claudeDefaultModelAlias = "sonnet"

func configuredBackend(source configSource) string {
	if source == nil || source.ConfigMu() == nil {
		return ""
	}
	source.ConfigMu().RLock()
	defer source.ConfigMu().RUnlock()
	if value := strings.TrimSpace(source.Backend()); value != "" {
		return domainbackend.NormalizeBackend(value)
	}
	if cfg := activeFeishuConfig(source); cfg != nil {
		return domainbackend.NormalizeBackend(cfg.Backend)
	}
	return ""
}
func activeFeishuConfig(source configSource) *config.FeishuConfig {
	if source == nil || source.Config() == nil {
		return nil
	}
	cfg := source.Config()
	index := source.FrontendConfigIndex()
	if index >= 0 && index < len(cfg.Frontends) {
		return &cfg.Frontends[index].FeishuConfig
	}
	return &cfg.Feishu
}
func feishuConfig(source configSource) *config.FeishuConfig {
	if source == nil || source.ConfigMu() == nil {
		return nil
	}
	source.ConfigMu().RLock()
	defer source.ConfigMu().RUnlock()
	return activeFeishuConfig(source)
}
func defaultWorkspaceID(source configSource) string {
	if source == nil || source.ConfigMu() == nil {
		return "default"
	}
	source.ConfigMu().RLock()
	defer source.ConfigMu().RUnlock()
	if cfg := source.Config(); cfg != nil && len(cfg.Workspaces) > 0 && strings.TrimSpace(cfg.Workspaces[0].ID) != "" {
		return cfg.Workspaces[0].ID
	}
	return "default"
}
func configuredClaudeModel(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Claude.Model)
}
func configuredClaudeEffort(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Claude.Effort)
}
func configuredGlobalModel(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Codex.Model)
}
func configuredGlobalReasoningEffort(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Codex.ReasoningEffort)
}
func configuredDSHModel(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.DSH.Model)
}
func configuredDSHEffort(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.DSH.ReasoningEffort)
}
func configuredAGYModel(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.AGY.Model)
}
func configuredAGYEffort(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.AGY.ReasoningEffort)
}
