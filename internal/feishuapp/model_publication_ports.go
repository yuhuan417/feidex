package feishuapp

import (
	"sync"

	"feidex/internal/config"
	frontendruntime "feidex/internal/runtime"
)

type modelDefaultsPublisher struct {
	runtimeOwner *frontendruntime.FrontendOwner
	cfg          *config.Config
	configMu     *sync.RWMutex
}

func ModelDefaultsPublisher(owner *frontendruntime.FrontendOwner, cfg *config.Config, configMu *sync.RWMutex) interface{ PublishDefaults(string) } {
	return modelDefaultsPublisher{runtimeOwner: owner, cfg: cfg, configMu: configMu}
}

func (p modelDefaultsPublisher) PublishDefaults(backend string) {
	switch backend {
	case "claude":
		if core := (runtimeView{owner: p.runtimeOwner}).currentClaudeCore(); core != nil {
			p.configMu.RLock()
			cfg := p.cfg.Claude
			p.configMu.RUnlock()
			core.UpdateConfig(cfg)
		}
	case "dsh":
		if core := (runtimeView{owner: p.runtimeOwner}).currentDSHCore(); core != nil {
			p.configMu.RLock()
			cfg := p.cfg.DSH
			p.configMu.RUnlock()
			core.UpdateConfig(cfg)
		}
	case "agy":
		if core := (runtimeView{owner: p.runtimeOwner}).currentAGYCore(); core != nil {
			p.configMu.RLock()
			cfg := p.cfg.AGY
			p.configMu.RUnlock()
			core.UpdateConfig(cfg)
		}
	}
}
