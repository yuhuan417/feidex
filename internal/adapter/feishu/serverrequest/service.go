package serverrequest

import (
	"encoding/json"
	interactionapp "feidex/internal/application/interaction"
	"feidex/internal/domain/conversation"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	"feidex/internal/state"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

// Service manages pending request operations with callbacks for app/
// dependencies. Follows the claudesupport.Service pattern.
type Service struct {
	// State access
	PendingRequests  func() []*state.PendingRequest
	Pending          func(id string) *state.PendingRequest
	Submission       func(id string) *domainsubmission.Submission
	Session          func(key string) *conversation.Session
	SessionKeysEqual func(a, b string) bool

	// Feishu
	SimpleStatusCard func(title, color, body string, buttons []feishu.Button) map[string]any
	PatchCard        func(messageID string, card map[string]any) error
	ContentCardTitle func(sessionKey, workspaceID, title string) string

	// Backend adapter factory
	AdapterForPending func(pending *state.PendingRequest) BackendAdapter

	// Root service delegation
	ClaimPendingReply    func(requestID string) bool
	ReleasePendingReply  func(requestID string)
	FinalizePendingReply func(pending *state.PendingRequest) *state.PendingRequest
	FindSubmissionByTurn func(threadID, turnID string) (string, *domainsubmission.Submission)
	DeliverPendingCard   func(sub *domainsubmission.Submission, card map[string]any, delivery PendingCardDelivery) error
	RenderApprovalCard   func(sub *domainsubmission.Submission, title, color, body string, buttons []feishu.Button) map[string]any
	PrepareMentionText   func(text, userID string) string
	ReplyCodexError      func(requestID json.RawMessage, code int, message string)
	RawCard              func(card map[string]any) *callback.Card

	// Constants
	BackendCodex  string
	BackendClaude string
}

func (s *Service) claimPendingReply(requestID string) bool {
	if s == nil || s.ClaimPendingReply == nil {
		return true
	}
	return s.ClaimPendingReply(requestID)
}

func (s *Service) releasePendingReply(requestID string) {
	if s == nil || s.ReleasePendingReply == nil {
		return
	}
	s.ReleasePendingReply(requestID)
}

type BackendAdapter = interactionapp.BackendReply

// Approval view helpers — direct imports, no wrapper vars.
var ()
