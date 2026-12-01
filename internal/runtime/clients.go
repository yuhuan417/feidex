package runtime

import (
	"context"
	"encoding/json"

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
}

// DSHCore is the interface for the DSH Web bridge runtime service.
type DSHCore interface {
	Probe(context.Context) (DSHBridgeStatus, error)
	Reconnect(context.Context) (DSHBridgeStatus, error)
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
