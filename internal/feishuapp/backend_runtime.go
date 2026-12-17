package feishuapp

import (
	"context"
	"fmt"
	"time"

	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	backendruntime "feidex/internal/runtime"
)

func backendRuntimeContextForApp(d BackendRuntimeDeps) backendruntime.BackendContext {
	ctx := backendruntime.BackendContext{
		Backend:    d.view.configuredBackend(),
		FrontendID: d.frontendID,
		Cfg:        d.cfg,
		// Do not ask RecoveryService for its current client while recovery is
		// holding its mutex (startup recovery calls back into this context).
		Codex:  d.runtime.getCodex(),
		Claude: d.runtime.currentClaudeCore(),
		DSH:    d.runtime.currentDSHCore(),
		AGY:    d.runtime.currentAGYCore(),
	}
	ctx.BeginStartupRecoveryScope = func() func() { return beginCodexAutoThreadRecoveryScope(d.codexRecovery) }
	ctx.ReconcileCompletedTurn = func(key string, sess *conversation.Session) *conversation.Session {
		if d.turnReconciliation == nil {
			return sess
		}
		return reconcileCompletedCodexTurnFromFinalOutput(*d.turnReconciliation, key, sess)
	}
	ctx.ReconcileClaudeCompletedTurn = func(key string, sess *conversation.Session) *conversation.Session {
		if d.claudeReconciliation == nil {
			return sess
		}
		return d.claudeReconciliation.Reconcile(key, sess)
	}
	ctx.ClearActiveOperations = func(key string, sess *conversation.Session) *conversation.Session {
		return d.conversations.ClearInterruptedOperations(key, sess)
	}
	ctx.BuildCodexClient = func() CodexClient {
		if d.cfg == nil {
			return nil
		}
		return newCodexClient(d.cfg.Codex)
	}
	ctx.ConfigureCodexClient = func(client CodexClient) { configureCodexClientRuntime(d, client) }
	ctx.NewClaudeCore = func() ClaudeCore {
		if d.cfg == nil {
			return nil
		}
		return newClaudeCore(d.claudeFactory, d.cfg.Claude)
	}
	ctx.NewDSHCore = func() DSHCore {
		if d.cfg == nil {
			return nil
		}
		return newDSHCore(d.dshFactory, d.cfg.DSH)
	}
	ctx.NewAGYCore = func() AGYCore {
		if d.cfg == nil {
			return nil
		}
		return newAGYCore(d.agyFactory, d.cfg.AGY)
	}
	ctx.StartCodex = func(startCtx context.Context, client CodexClient) error {
		if client == nil || d.cfg == nil {
			return nil
		}
		return client.Start(startCtx, d.cfg.Codex.ExperimentalAPI)
	}
	ctx.CodexMaintenanceActive = func() bool { return d.maintenance.CodexMaintenanceActive() }
	ctx.ClaudeMaintenanceActive = func() bool { return d.maintenance.ClaudeMaintenanceActive() }
	ctx.DSHMaintenanceActive = func() bool { return d.maintenance.DSHMaintenanceActive() }
	ctx.AGYMaintenanceActive = func() bool { return d.maintenance.AGYMaintenanceActive() }
	ctx.MaintenanceBlocksCommand = func(raw string) error {
		switch d.view.configuredBackend() {
		case domainbackend.BackendClaude:
			return d.maintenance.ClaudeMaintenanceBlocksCommand(raw)
		case domainbackend.BackendDSH:
			return d.maintenance.DSHMaintenanceBlocksCommand(raw)
		case domainbackend.BackendAGY:
			return d.maintenance.AGYMaintenanceBlocksCommand(raw)
		default:
			return d.maintenance.CodexMaintenanceBlocksCommand(raw)
		}
	}
	ctx.DeferQueuedSubmissionsRecovery = func() bool { return codexRuntimeRecovering(d.codexRecovery) }
	ctx.DropThreadLineageAfterFailure = func(err error) bool {
		return domainbackend.DropCodexLineageAfterFailure(codexRuntimeRecovering(d.codexRecovery), errorText(err))
	}
	ctx.HandleTransportFailure = func(sessionKey, threadID string, err error) {
		switch d.view.configuredBackend() {
		case domainbackend.BackendClaude:
			failClaudeSessionActiveWork(d.backendFailure, sessionKey, threadID, err)
			return
		case domainbackend.BackendDSH:
			if d.backendFailure != nil {
				d.backendFailure.FailDSHSessionActiveWork(sessionKey, threadID, err)
			}
			return
		case domainbackend.BackendAGY:
			if d.backendFailure != nil {
				d.backendFailure.FailAGYSessionActiveWork(sessionKey, threadID, err)
			}
			return
		}
		failBackendActiveWork(d, domainbackend.BackendCodex, sessionKey, threadID, errorText(err))
	}
	return ctx
}

func backendRuntime(backend string) backendruntime.BackendFacade {
	return backendruntime.BackendForKind(backend)
}

func currentBackendRuntimeHandle(backend string, view runtimeView) *backendruntime.BackendHandle {
	return &backendruntime.BackendHandle{
		Backend: backend, Codex: view.currentCodexClient(), Claude: view.currentClaudeCore(), DSH: view.currentDSHCore(), AGY: view.currentAGYCore(),
	}
}

func installBackendRuntime(deps BackendRuntimeDeps, h *backendruntime.BackendHandle) {
	owner := deps.runtime.ensureRuntimeOwner()
	if owner == nil {
		return
	}
	backend := ""
	var codex CodexClient
	var claude ClaudeCore
	var dsh DSHCore
	var agy AGYCore
	if h == nil {
		backend = ""
	} else {
		backend = h.Backend
		codex = h.Codex
		claude = h.Claude
		dsh = h.DSH
		agy = h.AGY
	}
	owner.SetBackend(normalizeRuntimeBackend(backend))
	if deps.stateView != nil {
		deps.stateView.SetBackend(owner.Backend())
	}
	replaceCodexClient(deps.codexRecovery, codex)
	deps.runtime.setClaudeCore(claude)
	deps.runtime.setDSHCore(dsh)
	deps.runtime.setAGYCore(agy)
}

func buildBackendRuntimeHandle(deps BackendRuntimeDeps, target string) (*backendruntime.BackendHandle, error) {
	backend := backendruntime.BackendForKind(target)
	if backend == nil {
		return nil, fmt.Errorf("unsupported backend %q", target)
	}
	return backend.BuildRuntime(backendRuntimeContextForApp(deps)), nil
}

func startPreparedBackendRuntime(deps BackendRuntimeDeps, ctx context.Context, handle *backendruntime.BackendHandle) error {
	if handle == nil {
		return nil
	}
	backend := backendruntime.BackendForKind(handle.Backend)
	if backend == nil {
		return nil
	}
	return backend.StartRuntime(ctx, backendRuntimeContextForApp(deps), handle)
}

func prepareBackendRuntime(deps BackendRuntimeDeps, ctx context.Context, target string) (*backendruntime.BackendHandle, error) {
	handle, err := buildBackendRuntimeHandle(deps, target)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := startPreparedBackendRuntime(deps, startCtx, handle); err != nil {
		_ = handle.Close()
		return nil, err
	}
	return handle, nil
}
