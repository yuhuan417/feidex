// Package team implements Agent Team orchestration use cases over pure domain
// aggregates and consumer-owned ports.
package team

import (
	"context"

	domainteam "feidex/internal/domain/team"
)

// Repository persists per-group team state and full worker round outputs.
type Repository interface {
	Load(chatID string) (*domainteam.ChatSnapshot, error)
	Save(chatID string, snap *domainteam.ChatSnapshot) error
	ListChatIDs() ([]string, error)
	SaveFullOutput(chatID, taskID string, round int, text string) (path string, err error)
}

// FrontendInfo describes a live frontend in the current process for a group chat.
type FrontendInfo struct {
	FrontendID   string
	BotOpenID    string
	DisplayName  string
	Backend      string
	WorkspaceID  string
	WorkspaceCwd string
	Busy         bool
}

type WorkerTaskEnqueueRequest struct {
	ChatID                 string
	TaskID                 string
	Round                  int
	MaxRounds              int
	Title                  string
	Instruction            string
	AcceptanceCriteria     string
	FreshSession           bool
	LeadFrontendID         string
	LeadHandle             string
	WorkerFrontendID       string
	WorkerHandle           string
	SourceTriggerMessageID string
}

type WorkerTaskEnqueueResult struct {
	SessionKey      string
	SubmissionID    string
	AnchorMessageID string
}

type LeadCallbackRequest struct {
	ChatID                   string
	TaskID                   string
	Round                    int
	LeadFrontendID           string
	WorkerHandle             string
	PacketText               string
	SourceTriggerMessageID   string
	FallbackTriggerMessageID string
}

type MediateRoute string

const (
	RouteHumanCard   MediateRoute = "human_card"
	RouteAutoAllow   MediateRoute = "auto_allow"
	RouteLeadWaiting MediateRoute = "lead_waiting"
)

type MediateApprovalResult struct {
	Route       MediateRoute
	Reason      string
	LeadHandle  string
	MatchedRule string
}

type LeadApprovalRequest struct {
	ChatID                   string
	TaskID                   string
	RequestID                string
	LeadFrontendID           string
	WorkerHandle             string
	PacketText               string
	SourceTriggerMessageID   string
	FallbackTriggerMessageID string
}

type WorkerApprovalDecisionRequest struct {
	WorkerFrontendID string
	ChatID           string
	TaskID           string
	RequestID        string
	LeadHandle       string
	Decision         domainteam.ApprovalDecision
	Answers          map[string][]string
	Reason           string
}

type WorkerApprovalDecisionResult struct {
	Applied bool
	Reason  string
}

type ApprovalDecideRequest struct {
	ChatID           string              `json:"chat_id"`
	CallerFrontendID string              `json:"caller_frontend_id"`
	RequestID        string              `json:"request_id"`
	Decision         string              `json:"decision"`
	RulePattern      string              `json:"rule_pattern,omitempty"`
	Answers          map[string][]string `json:"answers,omitempty"`
	Reason           string              `json:"reason,omitempty"`
}

type ApprovalDecideResponse struct {
	RequestID string `json:"request_id"`
	Outcome   string `json:"outcome"`
	Applied   bool   `json:"applied"`
	Reason    string `json:"reason,omitempty"`
	AddedRule string `json:"added_rule,omitempty"`
}

// FrontendRegistry bridges the team use case to sibling frontends in the same
// Feidex process without importing concrete runtime or Feishu packages.
type FrontendRegistry interface {
	ListForChat(chatID string) []FrontendInfo
	LookupForChat(chatID, frontendID string) (FrontendInfo, bool)
	LookupByOpenID(chatID, openID string) (FrontendInfo, bool)
	SetGroupPrimary(chatID, leadFrontendID string) error
	EnqueueWorkerTask(ctx context.Context, req WorkerTaskEnqueueRequest) (WorkerTaskEnqueueResult, error)
	EnqueueLeadCallback(ctx context.Context, req LeadCallbackRequest) error
	EnqueueLeadApproval(ctx context.Context, req LeadApprovalRequest) error
	ApplyWorkerApprovalDecision(ctx context.Context, req WorkerApprovalDecisionRequest) (WorkerApprovalDecisionResult, error)
	EscalatePendingApproval(ctx context.Context, workerFrontendID, requestID, note string) error
	CancelWorkerPendingApprovals(ctx context.Context, workerFrontendID, chatID, taskID string) error
	UpdateWorkerApprovalProgress(ctx context.Context, workerFrontendID, threadID, turnID, requestID, line string)
	InterruptWorkerTask(ctx context.Context, frontendID, chatID, taskID, submissionID string) error
	NotifyRoundLimit(ctx context.Context, leadFrontendID, chatID string, task *domainteam.Task)
	RefreshLeadMCP(ctx context.Context, leadFrontendID, chatID string)
	ScheduleAnnouncementRefresh(chatID string)
}

type GitDiffSummary struct {
	IsGit          bool
	StatusShort    string
	DiffStat       string
	InlineDiff     string
	DiffTruncated  bool
	DiffTotalLines int
}

type GitEvidenceCollector interface {
	HeadSHA(ctx context.Context, cwd string) string
	DiffSummary(ctx context.Context, cwd, baseHead string) GitDiffSummary
}

type ScopeClaims struct {
	ChatID     string
	FrontendID string
	SessionKey string
}

type ScopeTokenIssuer interface {
	Issue(claims ScopeClaims) string
	Resolve(token string) (ScopeClaims, bool)
}

type MemberView struct {
	FrontendID          string `json:"frontend_id"`
	Handle              string `json:"handle"`
	DisplayName         string `json:"display_name"`
	Role                string `json:"role"`
	Description         string `json:"description,omitempty"`
	Backend             string `json:"backend"`
	Busy                bool   `json:"busy"`
	WorkspaceID         string `json:"workspace_id"`
	WorkspaceCwd        string `json:"workspace_cwd"`
	SameWorkspaceAsLead bool   `json:"same_workspace_as_lead"`
}

type RosterView struct {
	ChatID         string       `json:"chat_id"`
	TeamState      string       `json:"team_state"`
	ApprovalPolicy string       `json:"approval_policy"`
	MaxRounds      int          `json:"max_rounds"`
	ConfigVersion  uint64       `json:"config_version"`
	Members        []MemberView `json:"members"`
}

type DispatchRequest struct {
	ChatID                 string   `json:"chat_id"`
	CallerFrontendID       string   `json:"caller_frontend_id"`
	To                     string   `json:"to"`
	Title                  string   `json:"title,omitempty"`
	Instruction            string   `json:"instruction"`
	AcceptanceCriteria     string   `json:"acceptance_criteria,omitempty"`
	TaskID                 string   `json:"task_id,omitempty"`
	ExpectedRevision       uint64   `json:"expected_revision,omitempty"`
	FreshSession           bool     `json:"fresh_session,omitempty"`
	PreapproveScopes       []string `json:"preapprove_scopes,omitempty"`
	BlockedBy              []string `json:"blocked_by,omitempty"`
	SourceTriggerMessageID string   `json:"source_trigger_message_id,omitempty"`
}

type DispatchResponse struct {
	TaskID    string `json:"task_id"`
	Revision  uint64 `json:"revision"`
	Round     int    `json:"round"`
	MaxRounds int    `json:"max_rounds"`
	Status    string `json:"status"`
	Assignee  string `json:"assignee"`
}

type StatusView struct {
	Team        *domainteam.Team                `json:"team"`
	Task        *domainteam.Task                `json:"task,omitempty"`
	Tasks       []*domainteam.Task              `json:"tasks,omitempty"`
	RecentAudit []domainteam.ApprovalAuditEntry `json:"recent_audit,omitempty"`
}

type TurnCompletedInput struct {
	ChatID              string
	FrontendID          string
	SessionKey          string
	TaskID              string
	SubmissionID        string
	Round               int
	Status              string
	FinalText           string
	LastError           string
	AutoRetrySuppressed bool
	NowUnix             int64
}
