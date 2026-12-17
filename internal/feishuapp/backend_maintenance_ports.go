package feishuapp

import (
	"context"
	"errors"
	appbackend "feidex/internal/adapter/feishu/backend"
	"feidex/internal/application/backendmaintenance"
	"feidex/internal/config"
	"feidex/internal/domain/identity"
	frontendruntime "feidex/internal/runtime"
	clauderuntime "feidex/internal/runtime/claude"
	codexruntime "feidex/internal/runtime/codex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

type backendMaintenanceRuntime struct {
	kind              string
	codexUpgrade      codexruntime.UpgradeService
	claudeMaintenance *clauderuntime.Maintenance
	dshActive         func() bool
	dshCore           func() DSHCore
	dshSmoke          func(context.Context) error
	agyActive         func() bool
	agyCore           func() AGYCore
	agySmoke          func(context.Context) error
}

func (p backendMaintenanceRuntime) Refresh(ctx context.Context) (bool, error) {
	switch p.kind {
	case "claude":
		if p.claudeMaintenance == nil {
			return false, nil
		}
		return p.claudeMaintenance.Refresh(ctx)
	case "dsh":
		if p.dshActive != nil && !p.dshActive() {
			if p.dshSmoke == nil {
				return false, nil
			}
			return false, p.dshSmoke(ctx)
		}
		if p.dshCore == nil {
			return false, fmt.Errorf("DSH runtime 未初始化")
		}
		core := p.dshCore()
		if core == nil {
			return false, fmt.Errorf("DSH runtime 未初始化")
		}
		return core.Refresh(ctx)
	case "agy":
		if p.agyActive == nil || !p.agyActive() {
			if p.agySmoke == nil {
				return false, nil
			}
			return false, p.agySmoke(ctx)
		}
		if p.agyCore == nil {
			return false, fmt.Errorf("AGY runtime 未初始化")
		}
		core := p.agyCore()
		if core == nil {
			return false, fmt.Errorf("AGY runtime 未初始化")
		}
		return core.Refresh(ctx)
	}
	return p.codexUpgrade.RefreshRuntimeAfterMaintenance(ctx)
}

type backendMaintenancePublisher struct {
	frontend      identity.FrontendID
	kind          string
	renderUpgrade func(string, appbackend.BackendUpgradeSnapshot) map[string]any
	renderRestart func(string, appbackend.BackendRestartSnapshot) map[string]any
	patchCard     func(context.Context, string, map[string]any) error
}

func (p backendMaintenancePublisher) Publish(ctx context.Context, progress backendmaintenance.Progress) {
	var card map[string]any
	if progress.Upgrade != nil && p.renderUpgrade != nil {
		card = p.renderUpgrade(progress.Operation.SessionKey, *progress.Upgrade)
	}
	if progress.Restart != nil && p.renderRestart != nil {
		card = p.renderRestart(progress.Operation.SessionKey, *progress.Restart)
	}
	if strings.TrimSpace(progress.Operation.MessageID) == "" || card == nil || p.patchCard == nil {
		return
	}
	if err := p.patchCard(ctx, progress.Operation.MessageID, card); err != nil {
		slog.Warn("backend maintenance progress patch failed",
			"frontend_id", string(p.frontend), "kind", p.kind,
			"message_id", progress.Operation.MessageID, "error", err)
	}
}

type BackendMaintenancePortValues struct {
	Config            *config.Config
	ConfigMu          *sync.RWMutex
	Kind              string
	Frontend          identity.FrontendID
	State             backendmaintenance.MaintenanceStateService
	CodexUpgrade      codexruntime.UpgradeService
	ClaudeMaintenance *clauderuntime.Maintenance
	DSHActive         func() bool
	DSHCore           func() DSHCore
	DSHSmoke          func(context.Context) error
	AGYActive         func() bool
	AGYCore           func() AGYCore
	AGYSmoke          func(context.Context) error
	RenderUpgrade     func(string, appbackend.BackendUpgradeSnapshot) map[string]any
	RenderRestart     func(string, appbackend.BackendRestartSnapshot) map[string]any
	PatchCard         func(context.Context, string, map[string]any) error
}

func BackendMaintenancePorts(values BackendMaintenancePortValues) (func() backendmaintenance.Installer, func() string, backendmaintenance.Runtime, backendmaintenance.Publisher) {
	command := func() string {
		if values.Config == nil {
			return ""
		}
		if values.ConfigMu != nil {
			values.ConfigMu.RLock()
			defer values.ConfigMu.RUnlock()
		}
		switch values.Kind {
		case "claude":
			return values.Config.Claude.Command
		case "dsh":
			return values.Config.DSH.StartCommand
		case "agy":
			return values.Config.AGY.Command
		}
		return values.Config.Codex.Command
	}
	installer := func() backendmaintenance.Installer {
		switch values.Kind {
		case "claude":
			return newClaudeInstallManager(command())
		case "dsh":
			cfg := config.DSHConfig{}
			if values.Config != nil {
				if values.ConfigMu != nil {
					values.ConfigMu.RLock()
					cfg = values.Config.DSH
					values.ConfigMu.RUnlock()
				} else {
					cfg = values.Config.DSH
				}
			}
			return newDSHInstallManager(cfg)
		case "agy":
			return newAGYInstallManager(command())
		}
		return newCodexInstallManager(command())
	}
	busy := func() string {
		switch values.Kind {
		case "claude":
			return values.State.ClaudeUpgradeRuntimeBusyReason()
		case "dsh":
			return values.State.DSHUpgradeRuntimeBusyReason()
		case "agy":
			return values.State.AGYUpgradeRuntimeBusyReason()
		}
		return values.State.CodexUpgradeRuntimeBusyReason()
	}
	runtime := backendMaintenanceRuntime{
		kind: values.Kind, codexUpgrade: values.CodexUpgrade,
		claudeMaintenance: values.ClaudeMaintenance,
		dshActive:         values.DSHActive, dshCore: values.DSHCore, dshSmoke: values.DSHSmoke,
		agyActive: values.AGYActive, agyCore: values.AGYCore, agySmoke: values.AGYSmoke,
	}
	publisher := backendMaintenancePublisher{
		frontend: values.Frontend, kind: values.Kind,
		renderUpgrade: values.RenderUpgrade, renderRestart: values.RenderRestart,
		patchCard: values.PatchCard,
	}
	return installer, busy, runtime, publisher
}

// DSHMaintenancePorts exposes the non-destructive CLI smoke check, active
// backend check, and current runtime for DSH upgrade/restart maintenance.
func DSHMaintenancePorts(cfg *config.Config, mu *sync.RWMutex, owner *frontendruntime.FrontendOwner, frontendConfigIndex int) (func(context.Context) error, func() bool, func() DSHCore) {
	view := frontendConfigView{cfg: cfg, mu: mu, frontendConfigIndex: frontendConfigIndex}
	smoke := func(ctx context.Context) error {
		dshCfg := config.DSHConfig{}
		if cfg != nil {
			if mu != nil {
				mu.RLock()
				dshCfg = cfg.DSH
				mu.RUnlock()
			} else {
				dshCfg = cfg.DSH
			}
		}
		probe, err := newDSHInstallManager(dshCfg).Probe(ctx)
		if err != nil {
			return err
		}
		if !probe.Supported {
			if reason := strings.TrimSpace(probe.Reason); reason != "" {
				return errors.New(reason)
			}
			return errors.New("未找到可用的 DSH CLI")
		}
		return nil
	}
	active := func() bool {
		current := view
		if owner != nil {
			current.backend = owner.Backend()
		}
		return current.configuredBackend() == "dsh"
	}
	current := func() DSHCore {
		if owner == nil {
			return nil
		}
		return owner.DSHCore()
	}
	return smoke, active, current
}

// AGYMaintenancePorts exposes the AGY smoke test, active backend check, and
// current runtime for upgrade/restart maintenance.
func AGYMaintenancePorts(cfg *config.Config, mu *sync.RWMutex, owner *frontendruntime.FrontendOwner, frontendConfigIndex int, createCore func(config.AGYConfig) AGYCore) (func(context.Context) error, func() bool, func() AGYCore) {
	view := frontendConfigView{cfg: cfg, mu: mu, frontendConfigIndex: frontendConfigIndex}
	snapshot := func() *config.Config {
		if cfg == nil {
			return nil
		}
		if mu != nil {
			mu.RLock()
			defer mu.RUnlock()
		}
		return config.Clone(cfg)
	}
	smoke := func(ctx context.Context) error {
		if createCore == nil {
			return nil
		}
		cfgSnapshot := snapshot()
		agyCfg := config.AGYConfig{}
		if cfgSnapshot != nil {
			agyCfg = cfgSnapshot.AGY
		}
		core := createCore(agyCfg)
		if core == nil {
			return fmt.Errorf("AGY runtime 未初始化")
		}
		defer func() { _ = core.Close() }()
		_, err := core.Probe(ctx)
		return err
	}
	active := func() bool {
		current := view
		if owner != nil {
			current.backend = owner.Backend()
		}
		return current.configuredBackend() == "agy"
	}
	current := func() AGYCore {
		if owner == nil {
			return nil
		}
		return owner.AGYCore()
	}
	return smoke, active, current
}

func AsyncExecutor(asyncrunner func(func())) func(func()) { return asyncrunner }

func ClaudeMaintenancePorts(cfg *config.Config, mu *sync.RWMutex, contextFn func() context.Context, owner *frontendruntime.FrontendOwner, frontendConfigIndex int, createCore func(config.ClaudeConfig) ClaudeCore) (func(context.Context) error, func() bool, func() interface{ Close() error }, func()) {
	view := frontendConfigView{cfg: cfg, mu: mu, frontendConfigIndex: frontendConfigIndex}
	snapshot := func() *config.Config {
		if cfg == nil {
			return nil
		}
		if mu != nil {
			mu.RLock()
			defer mu.RUnlock()
		}
		return config.Clone(cfg)
	}
	smoke := func(ctx context.Context) error {
		current := snapshot()
		lifetime := context.Background()
		if contextFn != nil {
			lifetime = contextFn()
		}
		if current == nil {
			return clauderuntime.Smoke(ctx, lifetime, config.ClaudeConfig{}, ".")
		}
		workdir := "."
		for _, ws := range current.Workspaces {
			if cwd := strings.TrimSpace(ws.Cwd); cwd != "" {
				workdir = cwd
				break
			}
		}
		return clauderuntime.Smoke(ctx, lifetime, current.Claude, workdir)
	}
	active := func() bool {
		current := view
		if owner != nil {
			current.backend = owner.Backend()
		}
		return current.configuredBackend() == "claude"
	}
	currentCore := func() interface{ Close() error } {
		if owner == nil {
			return nil
		}
		return owner.ClaudeCore()
	}
	create := func() {
		current := snapshot()
		if current != nil && owner != nil && createCore != nil {
			owner.SetClaudeCore(createCore(current.Claude))
		}
	}
	return smoke, active, currentCore, create
}
