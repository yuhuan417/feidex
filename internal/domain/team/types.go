// Package team owns pure Agent Team domain state, CAS invariants, DAG checks,
// and state transitions. It has no external dependencies.
package team

import "errors"

type TeamState string

const (
	TeamStateActive    TeamState = "active"
	TeamStatePaused    TeamState = "paused"
	TeamStateDisbanded TeamState = "disbanded"
)

type MemberRole string

const (
	RoleLead   MemberRole = "lead"
	RoleWorker MemberRole = "worker"
)

type ApprovalPolicy string

const (
	ApprovalPolicyLead  ApprovalPolicy = "lead"
	ApprovalPolicyHuman ApprovalPolicy = "human"
)

type TaskStatus string

const (
	TaskPending          TaskStatus = "pending"
	TaskRunning          TaskStatus = "running"
	TaskAwaitingReview   TaskStatus = "awaiting_review"
	TaskCompleted        TaskStatus = "completed"
	TaskFailed           TaskStatus = "failed"
	TaskCancelledByLead  TaskStatus = "cancelled_by_lead"
	TaskCancelledByHuman TaskStatus = "cancelled_by_human"
	TaskPausedRoundLimit TaskStatus = "paused_round_limit"
)

const (
	DefaultMaxRounds              = 3
	MinMaxRounds                  = 1
	MaxAllowedRounds              = 10
	DefaultLeadApprovalTimeoutSec = 90
	MaxTaskSummaryRunes           = 4000
	MaxAuditEntries               = 200
)

var (
	ErrTeamNotFound            = errors.New("team not found")
	ErrTeamNotActive           = errors.New("team is not active")
	ErrConflictRevision        = errors.New("task revision conflict")
	ErrMemberNotFound          = errors.New("team member not found")
	ErrNotLead                 = errors.New("only the team lead can perform this action")
	ErrInvalidRole             = errors.New("invalid team member role")
	ErrInvalidApprovalPolicy   = errors.New("invalid approval policy")
	ErrInvalidApprovalDecision = errors.New("invalid approval decision")
	ErrInvalidMaxRounds        = errors.New("max rounds must be between 1 and 10")
	ErrRoundLimitExceeded      = errors.New("task reached max round limit")
	ErrTaskNotFound            = errors.New("team task not found")
	ErrTaskBusy                = errors.New("team task is currently running")
	ErrCycleDetected           = errors.New("task dependency cycle detected")
	ErrLeadCannotLeave         = errors.New("team lead cannot be removed directly; switch lead or disband team")
	ErrWorkspaceRequired       = errors.New("workspace binding is required for all team members")
	ErrLeadSwitchBusy          = errors.New("cannot switch lead while team tasks are running")
	ErrInvalidTeam             = errors.New("invalid team configuration")
	ErrInvalidTask             = errors.New("invalid task")
	ErrWorkerNotFound          = errors.New("target worker is not in this team")
	ErrInvalidTransition       = errors.New("invalid task status transition")
)

type Team struct {
	ChatID                 string         `json:"chat_id"`
	State                  TeamState      `json:"state"`
	LeadFrontendID         string         `json:"lead_frontend_id"`
	Members                []Member       `json:"members"`
	ApprovalPolicy         ApprovalPolicy `json:"approval_policy"`
	MaxRounds              int            `json:"max_rounds"`
	LeadApprovalTimeoutSec int            `json:"lead_approval_timeout_sec"`
	ConfigVersion          uint64         `json:"config_version"`
	NextTaskSeq            uint64         `json:"next_task_seq"`
	CreatedAt              int64          `json:"created_at"`
	UpdatedAt              int64          `json:"updated_at"`
}

type Member struct {
	FrontendID   string     `json:"frontend_id"`
	Handle       string     `json:"handle"`
	BotOpenID    string     `json:"bot_open_id"`
	DisplayName  string     `json:"display_name"`
	Role         MemberRole `json:"role"`
	Description  string     `json:"description,omitempty"`
	WorkspaceID  string     `json:"workspace_id"`
	WorkspaceCwd string     `json:"workspace_cwd"`
	JoinedAt     int64      `json:"joined_at"`

	// Backend is populated dynamically from the live FrontendRegistry.
	Backend string `json:"-"`
}

type Task struct {
	ID                     string            `json:"id"`
	Revision               uint64            `json:"revision"`
	ChatID                 string            `json:"chat_id"`
	Title                  string            `json:"title"`
	Instruction            string            `json:"instruction"`
	AcceptanceCriteria     string            `json:"acceptance_criteria,omitempty"`
	CreatorFrontendID      string            `json:"creator_frontend_id"`
	AssigneeFrontendID     string            `json:"assignee_frontend_id"`
	Status                 TaskStatus        `json:"status"`
	Round                  int               `json:"round"`
	MaxRounds              int               `json:"max_rounds"`
	BaseGitHead            string            `json:"base_git_head,omitempty"`
	FreshSession           bool              `json:"fresh_session,omitempty"`
	PreapprovedScopes      []string          `json:"preapproved_scopes,omitempty"`
	DynamicRules           []ApprovalRule    `json:"dynamic_rules,omitempty"`
	BlockedBy              []string          `json:"blocked_by,omitempty"`
	SourceTriggerMessageID string            `json:"source_trigger_message_id,omitempty"`
	WorkerSessionKey       string            `json:"worker_session_key,omitempty"`
	WorkerSubmissionID     string            `json:"worker_submission_id,omitempty"`
	WorkerAnchorMsgID      string            `json:"worker_anchor_msg_id,omitempty"`
	PauseReason            string            `json:"pause_reason,omitempty"`
	LastResult             *TaskResult       `json:"last_result,omitempty"`
	History                []TaskRoundRecord `json:"history,omitempty"`
	CreatedAt              int64             `json:"created_at"`
	UpdatedAt              int64             `json:"updated_at"`
}

type TaskResult struct {
	Round          int        `json:"round"`
	Status         TaskStatus `json:"status"`
	DurationSec    int64      `json:"duration_sec"`
	Summary        string     `json:"summary"`
	FullOutputPath string     `json:"full_output_path"`
	SameWorkspace  bool       `json:"same_workspace"`
	GitStatusShort string     `json:"git_status_short,omitempty"`
	GitDiffStat    string     `json:"git_diff_stat,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
}

type TaskRoundRecord struct {
	Round       int        `json:"round"`
	Instruction string     `json:"instruction"`
	Status      TaskStatus `json:"status"`
	Summary     string     `json:"summary,omitempty"`
	StartedAt   int64      `json:"started_at"`
	FinishedAt  int64      `json:"finished_at"`
}

type ApprovalRule struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Scope        string `json:"scope"`
	Pattern      string `json:"pattern"`
	AddedByActor string `json:"added_by_actor"`
	AddedAt      int64  `json:"added_at"`
}

type ApprovalTier string

const (
	TierLevel0Auto  ApprovalTier = "level0_auto"
	TierLevel1Lead  ApprovalTier = "level1_lead"
	TierLevel2Human ApprovalTier = "level2_human"
)

type ApprovalAuditEntry struct {
	RequestID        string       `json:"request_id"`
	TaskID           string       `json:"task_id"`
	WorkerFrontendID string       `json:"worker_frontend_id"`
	Kind             string       `json:"kind"`
	Summary          string       `json:"summary"`
	Tier             ApprovalTier `json:"tier"`
	Decision         string       `json:"decision"`
	Actor            string       `json:"actor"`
	Reason           string       `json:"reason,omitempty"`
	DecidedAt        int64        `json:"decided_at"`
}

// ChatSnapshot is the durable per-group team state written to disk.
type ChatSnapshot struct {
	Team  *Team                `json:"team,omitempty"`
	Tasks []*Task              `json:"tasks,omitempty"`
	Audit []ApprovalAuditEntry `json:"audit,omitempty"`
}

func (s TaskStatus) IsTerminal() bool {
	switch s {
	case TaskCompleted, TaskCancelledByLead, TaskCancelledByHuman:
		return true
	default:
		return false
	}
}
