package feishuapp

import (
	"context"
	"feidex/internal/application/threadsettings"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/identity"
	frontendruntime "feidex/internal/runtime"
)

type permissionRuntimePort struct {
	backend func() string
	core    func() ClaudeCore
	dsh     func() DSHCore
	agy     func() AGYCore
}

type permissionTasksPort struct {
	lifecycle *frontendruntime.FrontendRuntime
	actors    *frontendruntime.SessionActors
	runAsync  func(func())
}

type permissionFailurePort struct {
	render     func(string) (map[string]any, error)
	frontendID identity.FrontendID
	runner     frontendruntime.EffectRunner
}

func PermissionRuntime(backend func() string, core func() ClaudeCore, extra ...any) threadsettings.PermissionRuntime {
	var dshFn func() DSHCore
	var agyFn func() AGYCore
	for _, opt := range extra {
		switch fn := opt.(type) {
		case func() DSHCore:
			dshFn = fn
		case func() AGYCore:
			agyFn = fn
		}
	}
	return permissionRuntimePort{backend: backend, core: core, dsh: dshFn, agy: agyFn}
}

func PermissionTasks(lifecycle *frontendruntime.FrontendRuntime, actors *frontendruntime.SessionActors, runAsync func(func())) threadsettings.PermissionTasks {
	return permissionTasksPort{lifecycle: lifecycle, actors: actors, runAsync: runAsync}
}

func PermissionFailure(render func(string) (map[string]any, error), frontendID string, runner frontendruntime.EffectRunner) threadsettings.PermissionFailure {
	return permissionFailurePort{render: render, frontendID: identity.FrontendID(frontendID), runner: runner}
}

func (p permissionRuntimePort) ApplyPermission(ctx context.Context, key, mode string) error {
	if p.backend == nil {
		return nil
	}
	switch p.backend() {
	case domainbackend.BackendClaude:
		if p.core == nil {
			return nil
		}
		core := p.core()
		if core == nil {
			return nil
		}
		return core.SetPermissionMode(ctx, key, mode)
	case domainbackend.BackendDSH:
		if p.dsh == nil {
			return nil
		}
		core := p.dsh()
		if core == nil {
			return nil
		}
		return core.SetPermissionMode(ctx, key, mode)
	case domainbackend.BackendAGY:
		if p.agy == nil {
			return nil
		}
		core := p.agy()
		if core == nil {
			return nil
		}
		return core.SetPermissionMode(ctx, key, mode)
	default:
		return nil
	}
}

func (p permissionTasksPort) Run(key string, fn func()) bool {
	if fn == nil || p.lifecycle == nil {
		return false
	}
	return p.lifecycle.Run(func() { runSessionOnActor(p.actors, key, fn) }, p.runAsync)
}

func (p permissionFailurePort) PermissionFailed(messageID, key string, err error) {
	patchClaudePermissionMenuRuntimeFailure(p.render, p.frontendID, p.runner, messageID, key, err)
}
