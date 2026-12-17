package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/interaction"
)

type agyRuntimeFacade struct{}

func (agyRuntimeFacade) Kind() string { return domainbackend.BackendAGY }

func (agyRuntimeFacade) DisplayName() string { return "AGY" }

func (agyRuntimeFacade) ConfiguredCommand(ctx BackendContext) string {
	if ctx.Cfg == nil || strings.TrimSpace(ctx.Cfg.AGY.Command) == "" {
		return "agy"
	}
	return strings.TrimSpace(ctx.Cfg.AGY.Command)
}

func (agyRuntimeFacade) IsActive(ctx BackendContext) bool {
	return ctx.Backend == domainbackend.BackendAGY
}

func (agyRuntimeFacade) RuntimeReady(ctx BackendContext) bool {
	return ctx.AGY != nil
}

func (agyRuntimeFacade) BeginStartupRecoveryScope(BackendContext) func() {
	return func() {}
}

func (agyRuntimeFacade) ReconcileCompletedTurnFromFinalOutput(_ BackendContext, _ string, sess *conversation.Session) *conversation.Session {
	return sess
}

func (agyRuntimeFacade) ClearActiveOperationsAfterInterruptContext(ctx BackendContext, sessionKey string, sess *conversation.Session) *conversation.Session {
	if ctx.ClearActiveOperations == nil || sess == nil {
		return sess
	}
	if ctx.AGY != nil && ctx.AGY.HasActiveTurn(sessionKey) {
		return sess
	}
	return ctx.ClearActiveOperations(sessionKey, sess)
}

func (agyRuntimeFacade) BuildRuntime(ctx BackendContext) *BackendHandle {
	if ctx.NewAGYCore == nil {
		return &BackendHandle{Backend: domainbackend.BackendAGY}
	}
	return &BackendHandle{
		Backend: domainbackend.BackendAGY,
		AGY:     ctx.NewAGYCore(),
	}
}

func (agyRuntimeFacade) StartRuntime(ctx context.Context, _ BackendContext, handle *BackendHandle) error {
	if handle == nil || handle.AGY == nil {
		return nil
	}
	// Best-effort probe at startup: connect eagerly when agy is installed and
	// authenticated, but keep startup non-fatal so feidex still boots if agy is
	// temporarily unavailable or requires login.
	if _, err := handle.AGY.Probe(ctx); err != nil {
		slog.Warn("agy acp initial probe failed (will retry lazily)", "error", err)
	}
	return nil
}

func (agyRuntimeFacade) MaintenanceActive(ctx BackendContext) bool {
	return ctx.AGYMaintenanceActive != nil && ctx.AGYMaintenanceActive()
}

func (agyRuntimeFacade) MaintenanceBlocksCommand(ctx BackendContext, raw string) error {
	if ctx.MaintenanceBlocksCommand == nil {
		return nil
	}
	return ctx.MaintenanceBlocksCommand(raw)
}

func (agyRuntimeFacade) IdleMaintenanceBlockedReason() string {
	return "当前正在执行 AGY 维护，请稍后再切换 backend"
}

func (agyRuntimeFacade) ResolvesPendingLocally(kind string) bool {
	return !interaction.IsServerResolvedPendingKind(kind)
}

func (agyRuntimeFacade) DeferQueuedSubmissionsDuringRecovery(BackendContext) bool {
	return false
}

func (agyRuntimeFacade) DropThreadLineageAfterStartFailure(BackendContext, error) bool {
	return false
}

func (agyRuntimeFacade) FailsStandaloneCompaction() bool {
	return false
}

func (agyRuntimeFacade) HandleTransportFailure(ctx BackendContext, sessionKey, threadID string, err error) {
	if ctx.HandleTransportFailure == nil {
		return
	}
	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)
	message := "AGY ACP 服务连接异常断开。"
	if detail := strings.TrimSpace(backendErrorText(err)); detail != "" {
		message = "AGY ACP 服务连接异常断开：" + detail
	}
	slog.Warn("agy acp transport failed",
		"session_key", sessionKey,
		"thread_id", threadID,
		"error", err,
	)
	ctx.HandleTransportFailure(sessionKey, threadID, fmt.Errorf("%s", message))
}
