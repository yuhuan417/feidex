package teamhub

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

// FrontendHandle exposes one local frontend's live team integration callbacks
// to the shared in-process Hub.
type FrontendHandle struct {
	FrontendID                   string
	InfoForChat                  func(chatID string) teamapp.FrontendInfo
	SetGroupPrimary              func(chatID string, enabled bool) error
	EnqueueWorkerTask            func(ctx context.Context, req teamapp.WorkerTaskEnqueueRequest) (teamapp.WorkerTaskEnqueueResult, error)
	EnqueueLeadCallback          func(ctx context.Context, req teamapp.LeadCallbackRequest) error
	EnqueueLeadApproval          func(ctx context.Context, req teamapp.LeadApprovalRequest) error
	ApplyWorkerApprovalDecision  func(ctx context.Context, req teamapp.WorkerApprovalDecisionRequest) (teamapp.WorkerApprovalDecisionResult, error)
	EscalatePendingApproval      func(ctx context.Context, requestID, note string) error
	CancelWorkerPendingApprovals func(ctx context.Context, chatID, taskID string) error
	UpdateWorkerApprovalProgress func(ctx context.Context, threadID, turnID, requestID, line string)
	InterruptWorkerTask          func(ctx context.Context, chatID, taskID, submissionID string) error
	NotifyRoundLimit             func(ctx context.Context, chatID string, task *domainteam.Task)
	RefreshLeadMCP               func(ctx context.Context, chatID string)
	ScheduleAnnouncementRefresh  func(chatID string)
}

// LocalRegistry tracks all frontends running inside the current Feidex process.
type LocalRegistry struct {
	mu      sync.RWMutex
	handles map[string]FrontendHandle
}

func NewLocalRegistry() *LocalRegistry {
	return &LocalRegistry{handles: make(map[string]FrontendHandle)}
}

func (r *LocalRegistry) Register(h FrontendHandle) {
	id := strings.TrimSpace(h.FrontendID)
	if id == "" {
		return
	}
	h.FrontendID = id
	r.mu.Lock()
	r.handles[id] = h
	r.mu.Unlock()
}

func (r *LocalRegistry) snapshot() []FrontendHandle {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.handles))
	for id := range r.handles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]FrontendHandle, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.handles[id])
	}
	return out
}

func (r *LocalRegistry) lookup(frontendID string) (FrontendHandle, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.handles[strings.TrimSpace(frontendID)]
	return h, ok
}

func (r *LocalRegistry) ListForChat(chatID string) []teamapp.FrontendInfo {
	handles := r.snapshot()
	out := make([]teamapp.FrontendInfo, 0, len(handles))
	for _, h := range handles {
		if h.InfoForChat != nil {
			out = append(out, h.InfoForChat(chatID))
		}
	}
	return out
}

func (r *LocalRegistry) LookupForChat(chatID, frontendID string) (teamapp.FrontendInfo, bool) {
	h, ok := r.lookup(frontendID)
	if !ok || h.InfoForChat == nil {
		return teamapp.FrontendInfo{}, false
	}
	return h.InfoForChat(chatID), true
}

func (r *LocalRegistry) LookupByOpenID(chatID, openID string) (teamapp.FrontendInfo, bool) {
	target := strings.TrimSpace(openID)
	if target == "" {
		return teamapp.FrontendInfo{}, false
	}
	for _, h := range r.snapshot() {
		if h.InfoForChat == nil {
			continue
		}
		info := h.InfoForChat(chatID)
		if strings.TrimSpace(info.BotOpenID) == target {
			return info, true
		}
	}
	return teamapp.FrontendInfo{}, false
}

func (r *LocalRegistry) SetGroupPrimary(chatID, leadFrontendID string) error {
	leadFrontendID = strings.TrimSpace(leadFrontendID)
	var firstErr error
	// Demote non-leads first, then promote the lead.
	for _, h := range r.snapshot() {
		if h.SetGroupPrimary == nil || h.FrontendID == leadFrontendID {
			continue
		}
		if err := h.SetGroupPrimary(chatID, false); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if lead, ok := r.lookup(leadFrontendID); ok && lead.SetGroupPrimary != nil {
		if err := lead.SetGroupPrimary(chatID, true); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (r *LocalRegistry) EnqueueWorkerTask(ctx context.Context, req teamapp.WorkerTaskEnqueueRequest) (teamapp.WorkerTaskEnqueueResult, error) {
	h, ok := r.lookup(req.WorkerFrontendID)
	if !ok || h.EnqueueWorkerTask == nil {
		return teamapp.WorkerTaskEnqueueResult{}, fmt.Errorf("worker frontend %q unavailable", req.WorkerFrontendID)
	}
	return h.EnqueueWorkerTask(ctx, req)
}

func (r *LocalRegistry) EnqueueLeadCallback(ctx context.Context, req teamapp.LeadCallbackRequest) error {
	h, ok := r.lookup(req.LeadFrontendID)
	if !ok || h.EnqueueLeadCallback == nil {
		return fmt.Errorf("lead frontend %q unavailable", req.LeadFrontendID)
	}
	return h.EnqueueLeadCallback(ctx, req)
}

func (r *LocalRegistry) EnqueueLeadApproval(ctx context.Context, req teamapp.LeadApprovalRequest) error {
	h, ok := r.lookup(req.LeadFrontendID)
	if !ok || h.EnqueueLeadApproval == nil {
		return fmt.Errorf("lead frontend %q unavailable for approval", req.LeadFrontendID)
	}
	return h.EnqueueLeadApproval(ctx, req)
}

func (r *LocalRegistry) ApplyWorkerApprovalDecision(ctx context.Context, req teamapp.WorkerApprovalDecisionRequest) (teamapp.WorkerApprovalDecisionResult, error) {
	h, ok := r.lookup(req.WorkerFrontendID)
	if !ok || h.ApplyWorkerApprovalDecision == nil {
		return teamapp.WorkerApprovalDecisionResult{}, fmt.Errorf("worker frontend %q unavailable for approval decision", req.WorkerFrontendID)
	}
	return h.ApplyWorkerApprovalDecision(ctx, req)
}

func (r *LocalRegistry) EscalatePendingApproval(ctx context.Context, workerFrontendID, requestID, note string) error {
	h, ok := r.lookup(workerFrontendID)
	if !ok || h.EscalatePendingApproval == nil {
		return fmt.Errorf("worker frontend %q unavailable for escalation", workerFrontendID)
	}
	return h.EscalatePendingApproval(ctx, requestID, note)
}

func (r *LocalRegistry) CancelWorkerPendingApprovals(ctx context.Context, workerFrontendID, chatID, taskID string) error {
	h, ok := r.lookup(workerFrontendID)
	if !ok || h.CancelWorkerPendingApprovals == nil {
		return nil
	}
	return h.CancelWorkerPendingApprovals(ctx, chatID, taskID)
}

func (r *LocalRegistry) UpdateWorkerApprovalProgress(ctx context.Context, workerFrontendID, threadID, turnID, requestID, line string) {
	if h, ok := r.lookup(workerFrontendID); ok && h.UpdateWorkerApprovalProgress != nil {
		h.UpdateWorkerApprovalProgress(ctx, threadID, turnID, requestID, line)
	}
}

func (r *LocalRegistry) InterruptWorkerTask(ctx context.Context, frontendID, chatID, taskID, submissionID string) error {
	h, ok := r.lookup(frontendID)
	if !ok || h.InterruptWorkerTask == nil {
		return nil
	}
	return h.InterruptWorkerTask(ctx, chatID, taskID, submissionID)
}

func (r *LocalRegistry) NotifyRoundLimit(ctx context.Context, leadFrontendID, chatID string, task *domainteam.Task) {
	if h, ok := r.lookup(leadFrontendID); ok && h.NotifyRoundLimit != nil {
		h.NotifyRoundLimit(ctx, chatID, task)
	}
}

func (r *LocalRegistry) RefreshLeadMCP(ctx context.Context, leadFrontendID, chatID string) {
	if h, ok := r.lookup(leadFrontendID); ok && h.RefreshLeadMCP != nil {
		h.RefreshLeadMCP(ctx, chatID)
	}
}

func (r *LocalRegistry) ScheduleAnnouncementRefresh(chatID string) {
	for _, h := range r.snapshot() {
		if h.ScheduleAnnouncementRefresh != nil {
			h.ScheduleAnnouncementRefresh(chatID)
		}
	}
}
