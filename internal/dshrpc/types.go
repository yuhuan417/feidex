package dshrpc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultSocketPath resolves the default DSH Feidex bridge Unix socket path,
// matching plugins/dsh-feidex-bridge/bridge.mjs.
func DefaultSocketPath() string {
	if env := strings.TrimSpace(os.Getenv("DSH_FEIDEX_BRIDGE_SOCKET")); env != "" {
		return expandHomePath(env)
	}
	if dshHome := strings.TrimSpace(os.Getenv("DSH_HOME")); dshHome != "" {
		return filepath.Join(expandHomePath(dshHome), "feidex-bridge.sock")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".dsh", "feidex-bridge.sock")
	}
	return filepath.Join(home, ".dsh", "feidex-bridge.sock")
}

// ResolveSocketPath returns configured if non-empty (with ~ expanded), otherwise DefaultSocketPath().
func ResolveSocketPath(configured string) string {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		return expandHomePath(trimmed)
	}
	return DefaultSocketPath()
}

func expandHomePath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// FormatModelRef formats a DSH (provider, model) route as a single unambiguous Feidex model id.
func FormatModelRef(provider, model string) string {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" {
		return model
	}
	if model == "" {
		return ""
	}
	return provider + "::" + model
}

// ParseModelRef splits a Feidex DSH model id into (provider, model).
// Accepts canonical "provider::model". If no "::" separator is present, returns ("", raw).
func ParseModelRef(ref string) (provider, model string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", ""
	}
	if idx := strings.Index(ref, "::"); idx > 0 {
		return strings.TrimSpace(ref[:idx]), strings.TrimSpace(ref[idx+2:])
	}
	return "", ref
}

// RPCError represents a JSON-RPC error returned by the DSH bridge plugin.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.Data) > 0 {
		return fmt.Sprintf("dsh bridge rpc error (%d): %s (%s)", e.Code, e.Message, string(e.Data))
	}
	return fmt.Sprintf("dsh bridge rpc error (%d): %s", e.Code, e.Message)
}

// IsSteerRejected reports whether the error is a stale/non-running steer rejection (-32010).
func IsSteerRejected(err error) bool {
	if err == nil {
		return false
	}
	if rpcErr, ok := err.(*RPCError); ok {
		return rpcErr.Code == -32010
	}
	return false
}

// BridgeCapabilities advertises feature availability from the live DSH bridge.
type BridgeCapabilities struct {
	Steer              bool `json:"steer"`
	Interrupt          bool `json:"interrupt"`
	Fork               bool `json:"fork"`
	History            bool `json:"history"`
	Usage              bool `json:"usage"`
	ModelCatalog       bool `json:"modelCatalog"`
	Permissions        bool `json:"permissions"`
	Plan               bool `json:"plan"`
	Goal               bool `json:"goal"`
	Compact            bool `json:"compact"`
	Skills             bool `json:"skills"`
	Approvals          bool `json:"approvals"`
	UserQuestions      bool `json:"userQuestions"`
	AsyncUserQuestions bool `json:"asyncUserQuestions"`
}

// InitializeResult is returned by bridge/initialize.
type InitializeResult struct {
	ProtocolVersion         int                `json:"protocolVersion"`
	BridgeVersion           string             `json:"bridgeVersion"`
	PID                     int                `json:"pid"`
	SocketPath              string             `json:"socketPath"`
	WebURL                  string             `json:"webUrl,omitempty"`
	DefaultPermissionPreset string             `json:"defaultPermissionPreset,omitempty"`
	Capabilities            BridgeCapabilities `json:"capabilities"`
}

// PingResult is returned by bridge/ping.
type PingResult struct {
	OK   bool  `json:"ok"`
	Time int64 `json:"time"`
}

// ModelSelection identifies a DSH LLM route and optional reasoning effort.
type ModelSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// ModelSelectionProjection holds the session's recorded model selection state.
type ModelSelectionProjection struct {
	LastUsed *ModelSelection `json:"lastUsed"`
	Next     *ModelSelection `json:"next"`
}

// PermissionSelection holds the session's current permission preset.
type PermissionSelection struct {
	CurrentValue string `json:"currentValue"`
}

// PlanProjection holds the session's plan mode state.
type PlanProjection struct {
	Active  bool `json:"active"`
	Pending bool `json:"pending"`
}

// GoalBlockReason describes why a goal is blocked.
type GoalBlockReason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// GoalView represents the live or projected goal state on a DSH session.
type GoalView struct {
	ID            string           `json:"id"`
	Revision      int              `json:"revision"`
	Objective     string           `json:"objective"`
	Phase         string           `json:"phase"`
	BlockedReason *GoalBlockReason `json:"blockedReason,omitempty"`
	MaxGoalRounds int              `json:"maxGoalRounds"`
	RoundsStarted int              `json:"roundsStarted"`
	CreatedAt     int64            `json:"createdAt"`
	UpdatedAt     int64            `json:"updatedAt"`
	Activation    string           `json:"activation,omitempty"`
}

// GoalProjection wraps GoalSnapshot in the projection payload.
type GoalProjection struct {
	Goal          GoalView `json:"goal"`
	RoundsStarted int      `json:"roundsStarted"`
	CreatedAt     int64    `json:"createdAt"`
	UpdatedAt     int64    `json:"updatedAt"`
}

// TokenUsageProjection holds cumulative session token counts.
type TokenUsageProjection struct {
	UncachedInputTokens int64 `json:"uncachedInputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	CacheReadTokens     int64 `json:"cacheReadTokens"`
	CacheWriteTokens    int64 `json:"cacheWriteTokens"`
}

// ContextPressureProjection holds latest context window pressure.
type ContextPressureProjection struct {
	PressureTokens  int64 `json:"pressureTokens,omitempty"`
	ProjectedTokens int64 `json:"projectedTokens,omitempty"`
	ContextWindow   int64 `json:"contextWindow,omitempty"`
}

// SessionProjections aggregates normalized DSH projections for a session.
type SessionProjections struct {
	Title            string                     `json:"title,omitempty"`
	WorkingDirectory string                     `json:"workingDirectory,omitempty"`
	AgentPreset      string                     `json:"agentPreset,omitempty"`
	ModelSelection   *ModelSelectionProjection  `json:"modelSelection,omitempty"`
	Permissions      *PermissionSelection       `json:"permissions,omitempty"`
	Plan             *PlanProjection            `json:"plan,omitempty"`
	Goal             *GoalProjection            `json:"goal,omitempty"`
	TokenUsage       *TokenUsageProjection      `json:"tokenUsage,omitempty"`
	ContextPressure  *ContextPressureProjection `json:"contextPressure,omitempty"`
}

// SessionSummary is one row from session/list.
type SessionSummary struct {
	SessionID      string             `json:"sessionId"`
	Title          string             `json:"title"`
	CWD            string             `json:"cwd"`
	WorkspaceID    string             `json:"workspaceId"`
	UpdatedAt      int64              `json:"updatedAt"`
	Running        bool               `json:"running"`
	Blank          bool               `json:"blank"`
	Archived       bool               `json:"archived"`
	AgentAvailable bool               `json:"agentAvailable"`
	Projections    SessionProjections `json:"projections"`
}

// SessionListParams configures session/list.
type SessionListParams struct {
	CWD             string `json:"cwd,omitempty"`
	IncludeArchived bool   `json:"includeArchived,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

// SessionListResult is returned by session/list.
type SessionListResult struct {
	Items []SessionSummary `json:"items"`
}

// SessionCreateParams configures session/create.
type SessionCreateParams struct {
	CWD              string          `json:"cwd,omitempty"`
	AgentPreset      string          `json:"agentPreset,omitempty"`
	PermissionPreset string          `json:"permissionPreset,omitempty"`
	ModelSelection   *ModelSelection `json:"modelSelection,omitempty"`
}

// SessionCreateResult is returned by session/create.
type SessionCreateResult struct {
	SessionID   string             `json:"sessionId"`
	WorkspaceID string             `json:"workspaceId"`
	CWD         string             `json:"cwd"`
	AgentPreset string             `json:"agentPreset"`
	Cursor      int                `json:"cursor"`
	Running     bool               `json:"running"`
	OpenTurn    int                `json:"openTurn"`
	Projections SessionProjections `json:"projections"`
}

// SessionResumeParams configures session/resume.
type SessionResumeParams struct {
	SessionID   string `json:"sessionId"`
	ExpectedCWD string `json:"expectedCwd,omitempty"`
}

// SessionResumeResult is returned by session/resume.
type SessionResumeResult struct {
	SessionID   string             `json:"sessionId"`
	CWD         string             `json:"cwd"`
	Running     bool               `json:"running"`
	OpenTurn    int                `json:"openTurn"`
	Cursor      int                `json:"cursor"`
	Projections SessionProjections `json:"projections"`
}

// SessionForkParams configures session/fork.
type SessionForkParams struct {
	SessionID string `json:"sessionId"`
	AtSeq     *int   `json:"atSeq,omitempty"`
}

// SessionForkResult is returned by session/fork.
type SessionForkResult struct {
	SessionID   string             `json:"sessionId"`
	CWD         string             `json:"cwd"`
	Cursor      int                `json:"cursor"`
	Projections SessionProjections `json:"projections"`
}

// SessionEventWire is one durable session event pushed or read over the bridge.
type SessionEventWire struct {
	SessionID string          `json:"sessionId"`
	Seq       int             `json:"seq"`
	Time      int64           `json:"time"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
	Ignorable bool            `json:"ignorable,omitempty"`
}

// SessionReadParams configures session/read.
type SessionReadParams struct {
	SessionID string `json:"sessionId"`
	AfterSeq  *int   `json:"afterSeq,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// SessionHeaderWire holds metadata from a session header.
type SessionHeaderWire struct {
	Version     int    `json:"version"`
	ID          string `json:"id"`
	CreatedAt   int64  `json:"createdAt"`
	CWD         string `json:"cwd,omitempty"`
	AgentPreset string `json:"agentPreset,omitempty"`
}

// SessionReadResult is returned by session/read.
type SessionReadResult struct {
	SessionID   string             `json:"sessionId"`
	Header      SessionHeaderWire  `json:"header"`
	Cursor      int                `json:"cursor"`
	HasMore     bool               `json:"hasMore"`
	Projections SessionProjections `json:"projections"`
	Events      []SessionEventWire `json:"events"`
}

// SessionStatusResult is returned by session/status.
type SessionStatusResult struct {
	SessionID    string             `json:"sessionId"`
	Active       bool               `json:"active"`
	Running      bool               `json:"running"`
	OpenTurn     int                `json:"openTurn"`
	Cursor       int                `json:"cursor"`
	PendingInput []string           `json:"pendingInput"`
	QueueLength  int                `json:"queueLength"`
	Projections  SessionProjections `json:"projections"`
}

// PromptContentPart is one content block in session/prompt.
type PromptContentPart struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	MediaType string `json:"mediaType,omitempty"`
	Data      string `json:"data,omitempty"`
	Name      string `json:"name,omitempty"`
}

// SessionPromptParams configures session/prompt.
type SessionPromptParams struct {
	SessionID        string              `json:"sessionId"`
	RequestID        string              `json:"requestId,omitempty"`
	Mode             string              `json:"mode"` // "queue" | "steer"
	ExpectedTurn     int                 `json:"expectedTurn,omitempty"`
	Content          []PromptContentPart `json:"content"`
	ModelSelection   *ModelSelection     `json:"modelSelection,omitempty"`
	PermissionPreset string              `json:"permissionPreset,omitempty"`
	ClientTimeZone   string              `json:"clientTimeZone,omitempty"`
}

// SessionPromptResult is returned by session/prompt.
type SessionPromptResult struct {
	Accepted  bool   `json:"accepted"`
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	Mode      string `json:"mode"`
	OpenTurn  int    `json:"openTurn"`
	Cursor    int    `json:"cursor"`
}

// SessionCancelParams configures session/cancel.
type SessionCancelParams struct {
	SessionID    string `json:"sessionId"`
	ExpectedTurn int    `json:"expectedTurn,omitempty"`
	ClearInbox   bool   `json:"clearInbox,omitempty"`
}

// SessionCancelResult is returned by session/cancel.
type SessionCancelResult struct {
	Accepted bool `json:"accepted"`
	Running  bool `json:"running"`
	OpenTurn int  `json:"openTurn"`
}

// SessionSubscribeParams configures session/subscribe.
type SessionSubscribeParams struct {
	SessionID string `json:"sessionId"`
	AfterSeq  *int   `json:"afterSeq,omitempty"`
}

// SessionSubscribeResult is returned by session/subscribe.
type SessionSubscribeResult struct {
	Subscribed  bool               `json:"subscribed"`
	SessionID   string             `json:"sessionId"`
	Running     bool               `json:"running"`
	OpenTurn    int                `json:"openTurn"`
	Cursor      int                `json:"cursor"`
	Projections SessionProjections `json:"projections"`
}

// ModelReasoningEffort describes one effort option for a model.
type ModelReasoningEffort struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModelReasoning describes reasoning options for a model.
type ModelReasoning struct {
	Efforts       []ModelReasoningEffort `json:"efforts"`
	DefaultEffort string                 `json:"defaultEffort,omitempty"`
}

// ModelCatalogModel describes one model entry in a provider group.
type ModelCatalogModel struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Reasoning   *ModelReasoning `json:"reasoning,omitempty"`
}

// ModelProviderGroup groups models under a provider.
type ModelProviderGroup struct {
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	Models []ModelCatalogModel `json:"models"`
}

// ModelCatalogFailure describes a provider whose catalog failed to load.
type ModelCatalogFailure struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// ModelCatalogResult is returned by model/catalog.
type ModelCatalogResult struct {
	Default           *ModelSelection       `json:"default,omitempty"`
	RoutableProviders []string              `json:"routableProviders"`
	Groups            []ModelProviderGroup  `json:"groups"`
	Failures          []ModelCatalogFailure `json:"failures"`
}

// ModelSelectParams configures model/select.
type ModelSelectParams struct {
	SessionID       string `json:"sessionId,omitempty"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// ModelSelectResult is returned by model/select.
type ModelSelectResult struct {
	Selected ModelSelection `json:"selected"`
}

// PermissionPresetOption describes one DSH permission preset.
type PermissionPresetOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// PermissionCatalogResult is returned by permission/catalog.
type PermissionCatalogResult struct {
	Options        []PermissionPresetOption `json:"options"`
	DefaultOptions []PermissionPresetOption `json:"defaultOptions"`
	DefaultPreset  string                   `json:"defaultPreset"`
}

// PermissionSetResult is returned by permission/set.
type PermissionSetResult struct {
	SessionID    string `json:"sessionId"`
	CurrentValue string `json:"currentValue"`
}

// PlanStateResult is returned by plan/get and plan/set.
type PlanStateResult struct {
	SessionID string `json:"sessionId"`
	Available bool   `json:"available"`
	Active    bool   `json:"active"`
	Pending   bool   `json:"pending"`
	Text      string `json:"text,omitempty"`
}

// GoalResult is returned by goal/get, create, edit, pause, resume.
type GoalResult struct {
	SessionID string    `json:"sessionId"`
	Goal      *GoalView `json:"goal"`
}

// GoalClearResult is returned by goal/clear.
type GoalClearResult struct {
	SessionID string `json:"sessionId"`
	Cleared   bool   `json:"cleared"`
}

// CompactResult is returned by compact/start.
type CompactResult struct {
	SessionID      string `json:"sessionId"`
	CommandID      string `json:"commandId"`
	Text           string `json:"text"`
	SourceEventSeq *int   `json:"sourceEventSeq,omitempty"`
}

// SkillEntry describes one user-invocable DSH skill.
type SkillEntry struct {
	Name           string `json:"name"`
	Path           string `json:"path,omitempty"`
	Description    string `json:"description"`
	WhenToUse      string `json:"whenToUse,omitempty"`
	ModelInvocable bool   `json:"modelInvocable"`
}

// SkillsListResult is returned by skills/list.
type SkillsListResult struct {
	Skills []SkillEntry `json:"skills"`
}

// AskUserQuestionOption is one selectable choice in a user question.
type AskUserQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskUserQuestionIntent describes a specialized presentation intent (plan-review / approval).
type AskUserQuestionIntent struct {
	Kind    string `json:"kind"`
	Approve string `json:"approve,omitempty"`
	Reject  string `json:"reject,omitempty"`
	Always  string `json:"always,omitempty"`
	CallID  string `json:"callId,omitempty"`
}

// AskUserQuestionItem is one question inside a user_question interaction.
type AskUserQuestionItem struct {
	ID          string                  `json:"id"`
	Question    string                  `json:"question"`
	Detail      string                  `json:"detail,omitempty"`
	Header      string                  `json:"header,omitempty"`
	Options     []AskUserQuestionOption `json:"options,omitempty"`
	MultiSelect bool                    `json:"multiSelect,omitempty"`
	Intent      *AskUserQuestionIntent  `json:"intent,omitempty"`
}

// AskUserQuestionAnswerItem is one answered question.
type AskUserQuestionAnswerItem struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

// InteractionRequestNotification is pushed by the bridge for approval/user_question.
type InteractionRequestNotification struct {
	RequestID     string                `json:"requestId"`
	SessionID     string                `json:"sessionId"`
	Kind          string                `json:"kind"` // "approval" | "user_question"
	Turn          int                   `json:"turn"`
	ToolName      string                `json:"toolName,omitempty"`
	CallID        string                `json:"callId,omitempty"`
	Reason        string                `json:"reason,omitempty"`
	ToolArguments string                `json:"toolArguments,omitempty"`
	Timed         bool                  `json:"timed,omitempty"`
	Questions     []AskUserQuestionItem `json:"questions,omitempty"`
}

// InteractionResolvedNotification is pushed when an interaction settles (from bridge, web, or cancel).
type InteractionResolvedNotification struct {
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	Kind      string `json:"kind"`
	Source    string `json:"source"` // "bridge" | "web" | "cancelled" | "disconnected"
	Outcome   string `json:"outcome"`
}

// SessionStatusNotification is pushed on agent/status transitions.
type SessionStatusNotification struct {
	SessionID string `json:"sessionId"`
	Running   bool   `json:"running"`
	OpenTurn  int    `json:"openTurn"`
	Cursor    int    `json:"cursor"`
}

// SessionErrorNotification is pushed on agent/error.
type SessionErrorNotification struct {
	SessionID string `json:"sessionId"`
	Turn      int    `json:"turn"`
	Step      int    `json:"step"`
	Message   string `json:"message"`
}

// GoalChangedNotification is pushed on goal/activation-changed.
type GoalChangedNotification struct {
	SessionID string    `json:"sessionId"`
	Goal      *GoalView `json:"goal"`
}

// InteractionReplyParams answers a pending approval or user_question interaction.
type InteractionReplyParams struct {
	RequestID string                      `json:"requestId"`
	Outcome   string                      `json:"outcome,omitempty"`
	Answers   []AskUserQuestionAnswerItem `json:"answers,omitempty"`
	Cancelled bool                        `json:"cancelled,omitempty"`
}

// InteractionReplyResult is returned by interaction/reply.
type InteractionReplyResult struct {
	Accepted bool   `json:"accepted"`
	Outcome  string `json:"outcome"`
}

// UserQuestionAnswerParams answers a continued/timed async question.
type UserQuestionAnswerParams struct {
	SessionID string                      `json:"sessionId"`
	CallID    string                      `json:"callId"`
	Answers   []AskUserQuestionAnswerItem `json:"answers"`
}

// UserQuestionAnswerResult is returned by userQuestions/answer.
type UserQuestionAnswerResult struct {
	Accepted bool `json:"accepted"`
}
