package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/interaction"
	"feidex/internal/dshrpc"
)

type dshRuntimeFacade struct{}

func (dshRuntimeFacade) Kind() string { return domainbackend.BackendDSH }

func (dshRuntimeFacade) DisplayName() string { return "DSH" }

func (dshRuntimeFacade) ConfiguredCommand(ctx BackendContext) string {
	if ctx.Cfg == nil {
		return dshrpc.DefaultSocketPath()
	}
	return dshrpc.ResolveSocketPath(ctx.Cfg.DSH.SocketPath)
}

func (dshRuntimeFacade) IsActive(ctx BackendContext) bool {
	return ctx.Backend == domainbackend.BackendDSH
}

func (dshRuntimeFacade) RuntimeReady(ctx BackendContext) bool {
	return ctx.DSH != nil
}

func (dshRuntimeFacade) BeginStartupRecoveryScope(BackendContext) func() {
	return func() {}
}

func (dshRuntimeFacade) ReconcileCompletedTurnFromFinalOutput(_ BackendContext, _ string, sess *conversation.Session) *conversation.Session {
	return sess
}

func (dshRuntimeFacade) ClearActiveOperationsAfterInterruptContext(ctx BackendContext, sessionKey string, sess *conversation.Session) *conversation.Session {
	// DSH cancel only requests interruption when a live turn exists; finalization waits for durable turn/end.
	// If the runtime no longer tracks an active turn (e.g., stale/ghost state), clear local active operations so /stop recovers the session.
	if ctx.ClearActiveOperations == nil || sess == nil {
		return sess
	}
	if ctx.DSH != nil && ctx.DSH.HasActiveTurn(sessionKey) {
		return sess
	}
	return ctx.ClearActiveOperations(sessionKey, sess)
}

func (dshRuntimeFacade) BuildRuntime(ctx BackendContext) *BackendHandle {
	if ctx.NewDSHCore == nil {
		return &BackendHandle{Backend: domainbackend.BackendDSH}
	}
	return &BackendHandle{
		Backend: domainbackend.BackendDSH,
		DSH:     ctx.NewDSHCore(),
	}
}

func (dshRuntimeFacade) StartRuntime(ctx context.Context, _ BackendContext, handle *BackendHandle) error {
	if handle == nil || handle.DSH == nil {
		return nil
	}
	// Best-effort probe at startup: if dsh web is already running, connect eagerly so
	// bound sessions receive Web-initiated turns right away; if not yet started,
	// keep startup non-fatal and connect lazily on first use or /dsh reconnect.
	if _, err := handle.DSH.Probe(ctx); err != nil {
		slog.Warn("dsh bridge initial probe failed (will retry lazily)", "error", err)
	}
	return nil
}

func (dshRuntimeFacade) MaintenanceActive(ctx BackendContext) bool {
	return ctx.DSHMaintenanceActive != nil && ctx.DSHMaintenanceActive()
}

func (dshRuntimeFacade) MaintenanceBlocksCommand(ctx BackendContext, raw string) error {
	if ctx.MaintenanceBlocksCommand == nil {
		return nil
	}
	return ctx.MaintenanceBlocksCommand(raw)
}

func (dshRuntimeFacade) IdleMaintenanceBlockedReason() string {
	return "当前正在执行 DSH 维护，请稍后再切换 backend"
}

func (dshRuntimeFacade) ResolvesPendingLocally(kind string) bool {
	return !interaction.IsServerResolvedPendingKind(kind)
}

func (dshRuntimeFacade) DeferQueuedSubmissionsDuringRecovery(BackendContext) bool {
	return false
}

func (dshRuntimeFacade) DropThreadLineageAfterStartFailure(BackendContext, error) bool {
	return false
}

func (dshRuntimeFacade) FailsStandaloneCompaction() bool {
	return false
}

func (dshRuntimeFacade) HandleTransportFailure(ctx BackendContext, sessionKey, threadID string, err error) {
	if ctx.HandleTransportFailure == nil {
		return
	}
	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)
	message := "DSH Web Bridge 连接异常断开。"
	if detail := strings.TrimSpace(backendErrorText(err)); detail != "" {
		message = "DSH Web Bridge 连接异常断开：" + detail
	}
	slog.Warn("dsh bridge transport failed",
		"session_key", sessionKey,
		"thread_id", threadID,
		"error", err,
	)
	ctx.HandleTransportFailure(sessionKey, threadID, fmt.Errorf("%s", message))
}
