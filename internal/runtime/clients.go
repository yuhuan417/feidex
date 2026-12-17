package runtime

import (
	"context"
	"encoding/json"

	"feidex/internal/agycli"
	"feidex/internal/agyrpc"
	"feidex/internal/codexrpc"
	"feidex/internal/config"
	"feidex/internal/dshrpc"
)

// CodexClient is the interface for the Codex RPC client.
type CodexClient interface {
	SetHandlers(func(string, json.RawMessage), func(codexrpc.RequestEnvelope))
	Start(context.Context, bool) error
	Close() error
	Call(context.Context, string, any, any) error
	Reply(json.RawMessage, any) error
	ReplyError(json.RawMessage, int, string) error
}

// ClaudeCore is the interface for the Claude runtime.
type ClaudeCore interface {
	EnsureSession(context.Context, string, *config.Workspace, string, string) (string, error)
	ForkSession(context.Context, string, *config.Workspace, string, string) (string, error)
	UpdateConfig(config.ClaudeConfig)
	ResetSession(string) error
	StartTurn(context.Context, string, string, string, string) error
	StartSteerTurn(context.Context, string, string, string, string, string) error
	Interrupt(context.Context, string) error
	SetModel(context.Context, string, string) (bool, error)
	SetEffort(context.Context, string, string) (bool, error)
	SetPermissionMode(context.Context, string, string) error
	ResolveApproval(string, ClaudeApprovalResolution) error
	ResolveUserInput(string, map[string]string) error
	ResolvePlanFeedback(string, string) error
	CancelPending(string, string) error
	SessionStopped(string) bool
	Close() error
}

// DSHStartStatus summarizes Feidex-managed auto-start of `dsh web`.
type DSHStartStatus struct {
	Enabled   bool
	Command   string
	LogPath   string
	PID       int
	LastError string
}

// DSHBridgeStatus summarizes the live connection state to the DSH Web bridge plugin.
type DSHBridgeStatus struct {
	Connected               bool
	SocketPath              string
	ProtocolVersion         int
	BridgeVersion           string
	PID                     int
	WebURL                  string
	DefaultPermissionPreset string
	Capabilities            dshrpc.BridgeCapabilities
	LastError               string
	AutoStart               DSHStartStatus
}

// DSHCore is the interface for the DSH Web bridge runtime service.
type DSHCore interface {
	Probe(context.Context) (DSHBridgeStatus, error)
	Reconnect(context.Context) (DSHBridgeStatus, error)
	Refresh(context.Context) (bool, error)
	Status() DSHBridgeStatus
	UpdateConfig(config.DSHConfig)

	ListSessions(context.Context, string, bool) ([]dshrpc.SessionSummary, error)
	ReadSession(context.Context, string) (dshrpc.SessionReadResult, error)
	EnsureSession(context.Context, string, *config.Workspace, string, string) (string, error)
	ForkSession(context.Context, string, *config.Workspace, string, string) (string, error)
	ResetSession(string) error

	StartTurn(context.Context, string, string, string, string, []string) error
	StartSteerTurn(context.Context, string, string, string, string, string, []string) error
	Interrupt(context.Context, string) error
	HasActiveTurn(string) bool

	ModelCatalog(context.Context) (dshrpc.ModelCatalogResult, error)
	SetModel(context.Context, string, string) error
	SetEffort(context.Context, string, string) error

	PermissionCatalog(context.Context) (dshrpc.PermissionCatalogResult, error)
	SetPermissionMode(context.Context, string, string) error

	PlanGet(context.Context, string) (dshrpc.PlanStateResult, error)
	PlanSet(context.Context, string, bool) (dshrpc.PlanStateResult, error)

	GoalGet(context.Context, string) (*dshrpc.GoalView, error)
	GoalCreate(context.Context, string, string, bool) (*dshrpc.GoalView, error)
	GoalEdit(context.Context, string, string) (*dshrpc.GoalView, error)
	GoalPause(context.Context, string) (*dshrpc.GoalView, error)
	GoalResume(context.Context, string) (*dshrpc.GoalView, error)
	GoalClear(context.Context, string) (bool, error)

	Compact(context.Context, string) (dshrpc.CompactResult, error)
	SkillsList(context.Context, string, string) ([]dshrpc.SkillEntry, error)

	ResolveApproval(string, string) error
	ResolveUserInput(string, []dshrpc.AskUserQuestionAnswerItem) error
	AnswerAsyncQuestion(context.Context, string, string, []dshrpc.AskUserQuestionAnswerItem) error
	CancelPending(string, string) error

	Close() error
}

// AGYStatus summarizes the live connection state to the Antigravity ACP server.
type AGYStatus struct {
	Connected       bool
	Command         string
	AgentName       string
	AgentVersion    string
	PID             int
	TierName        string
	SkipPermissions bool
	Sandbox         bool
	LastError       string
}

type AGYHistoryMessage struct {
	Role      string
	Text      string
	ToolName  string
	ToolTitle string
	Status    string
}

type AGYSessionSnapshot struct {
	SessionID string
	CWD       string
	Title     string
	UpdatedAt string
	Model     string
	Effort    string
	Mode      string
	TierName  string
	UsageUsed int64
	UsageSize int64
	Messages  []AGYHistoryMessage
}

type AGYModelCatalog struct {
	Models          []agyrpc.ConfigOptionValue
	Efforts         []agyrpc.ConfigOptionValue
	Modes           []agyrpc.ModeInfo
	AvailableModels []agyrpc.ModelInfo
	CurrentModel    string
	CurrentEffort   string
	CurrentMode     string
	TierName        string
}

// AGYQuota is one account quota snapshot reported by the agy CLI. It covers
// the weekly and five-hour limits that `agy usage` prints, not the per-session
// context window usage carried by ACP.
type AGYQuota = agycli.Report

// AGYCore is the interface for the Antigravity ACP runtime service.
type AGYCore interface {
	Probe(context.Context) (AGYStatus, error)
	Reconnect(context.Context) (AGYStatus, error)
	Refresh(context.Context) (bool, error)
	Status() AGYStatus
	UpdateConfig(config.AGYConfig)

	ListSessions(context.Context, string, bool) ([]agyrpc.SessionSummary, error)
	ReadSession(context.Context, string, string) (AGYSessionSnapshot, error)
	EnsureSession(context.Context, string, *config.Workspace, string, string) (string, error)
	ResetSession(string) error

	StartTurn(context.Context, string, string, string, string, []string) error
	StartSteerTurn(context.Context, string, string, string, string, string, []string) error
	Interrupt(context.Context, string) error
	HasActiveTurn(string) bool

	ModelCatalog(context.Context, string) (AGYModelCatalog, error)
	SetModel(context.Context, string, string) error
	SetEffort(context.Context, string, string) error
	SetPermissionMode(context.Context, string, string) error
	PlanGet(context.Context, string) (bool, error)
	PlanSet(context.Context, string, bool) (bool, error)

	Compact(context.Context, string) error
	SkillsList(context.Context, string) ([]agyrpc.AvailableCommand, error)
	StartGoal(context.Context, string, string, string, string) error
	// Quota returns the account-wide weekly/five-hour quota reported by
	// `agy usage`. It is cached by the runtime and does not require a live ACP
	// connection.
	Quota(context.Context) (AGYQuota, error)

	ResolveApproval(string, string) error
	ResolveUserInput(string, map[string]string) error
	CancelPending(string, string) error

	Close() error
}
