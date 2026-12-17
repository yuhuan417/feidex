package feishuapp

import (
	"context"
	"errors"
	"strings"
	"time"

	feishuoutbound "feidex/internal/adapter/feishu/outbound"
	"feidex/internal/adapter/feishu/upgraderender"
	"feidex/internal/application"
	"feidex/internal/application/backendmaintenance"
	"feidex/internal/application/interaction"
	"feidex/internal/domain/identity"
	"feidex/internal/feishu"
	"feidex/internal/runtime"
	codexruntime "feidex/internal/runtime/codex"
	"feidex/internal/runtime/maintenance"
)

// backendUpgradeService is the shared entry point for the /claude and /codex
// upgrade commands.
type backendUpgradeService struct {
	sessionKey         func(*feishu.InboundMessage) string
	replyInThread      func() bool
	frontendID         identity.FrontendID
	runner             runtime.EffectRunner
	lifecycle          *runtime.FrontendRuntime
	asyncRunner        func(func())
	backendMaintenance map[string]*backendmaintenance.Service
	maintenanceRunners map[string]maintenance.OperationRunner
	maintenance        backendmaintenance.MaintenanceStateService
	presentation       upgradeRenderService
	forms              *interaction.FormService
	codexUpgrade       codexruntime.UpgradeService
}

type BackendUpgradeInputs struct {
	SessionKey         func(*feishu.InboundMessage) string
	ReplyInThread      func() bool
	FrontendID         identity.FrontendID
	Runner             runtime.EffectRunner
	Lifecycle          *runtime.FrontendRuntime
	AsyncRunner        func(func())
	BackendMaintenance map[string]*backendmaintenance.Service
	MaintenanceRunners map[string]maintenance.OperationRunner
	Maintenance        backendmaintenance.MaintenanceStateService
	Presentation       upgradeRenderService
	Forms              *interaction.FormService
	CodexUpgrade       codexruntime.UpgradeService
}

func BuildBackendUpgrades(inputs BackendUpgradeInputs) backendUpgradeService {
	return backendUpgradeService{
		sessionKey: inputs.SessionKey, replyInThread: inputs.ReplyInThread,
		frontendID: inputs.FrontendID, runner: inputs.Runner,
		lifecycle: inputs.Lifecycle, asyncRunner: inputs.AsyncRunner,
		backendMaintenance: inputs.BackendMaintenance, maintenanceRunners: inputs.MaintenanceRunners,
		maintenance: inputs.Maintenance, presentation: inputs.Presentation,
		forms: inputs.Forms, codexUpgrade: inputs.CodexUpgrade,
	}
}

func (s backendUpgradeService) replyCard(ctx context.Context, messageID string, card map[string]any, inThread bool) (string, error) {
	return s.runner.RunSendCard(ctx, application.SendCard{
		Frontend:       s.frontendID,
		ReplyMessageID: messageID,
		View:           feishuoutbound.Card(card),
		InThread:       inThread,
	})
}

func (s backendUpgradeService) replyCardWithID(ctx context.Context, parentMessageID string, card map[string]any, inThread bool) (string, error) {
	return s.runner.RunSendCard(ctx, application.SendCard{
		Frontend: s.frontendID, ReplyMessageID: parentMessageID,
		View: feishuoutbound.Card(card), InThread: inThread,
	})
}

const (
	claudeUpgradePendingKind  = "claude_self_upgrade"
	codexUpgradePendingKind   = "codex_self_upgrade"
	dshUpgradePendingKind     = "dsh_self_upgrade"
	agyUpgradePendingKind     = "agy_self_upgrade"
	claudeUpgradeCommandUsage = "usage: /claude | /claude check | /claude upgrade | /claude restart"
	codexUpgradeCommandUsage  = "usage: /codex | /codex check | /codex upgrade | /codex restart"
	dshUpgradeCommandUsage    = "usage: /dsh upgrade [check] | /dsh restart"
	agyUpgradeCommandUsage    = "usage: /agy upgrade [check] | /agy restart"
)

func (s backendUpgradeService) commandClaude(msg *feishu.InboundMessage, args []string) error {
	if msg == nil {
		return nil
	}
	if len(args) > 1 {
		return errors.New(claudeUpgradeCommandUsage)
	}
	includeLatest := false
	prepareUpgrade := false
	if len(args) == 1 {
		switch strings.TrimSpace(args[0]) {
		case "check":
			includeLatest = true
		case "upgrade":
			includeLatest = true
			prepareUpgrade = true
		case "restart":
			return s.startClaudeRestartFromMessage(msg)
		default:
			return errors.New(claudeUpgradeCommandUsage)
		}
	}
	sessionKey := s.sessionKey(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, err := s.loadClaudeUpgradeView(ctx, includeLatest)
	if err != nil {
		return err
	}
	if !prepareUpgrade {
		card := s.presentation.renderUpgradeStatusCard(upgraderender.ClaudeSpec, sessionKey, view, includeLatest)
		_, err = s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
		return err
	}
	card, pendingID, err := s.presentation.prepareUpgradeCard(upgraderender.ClaudeSpec, claudeUpgradePendingKind, "claude-upgrade", sessionKey, msg.UserID, view)
	if err != nil {
		return err
	}
	msgID, err := s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
	if err != nil {
		return err
	}
	if strings.TrimSpace(pendingID) != "" {
		if err := s.forms.SaveDraft(pendingID, nil, "", 0, msgID); err != nil {
			return err
		}
	}
	return nil
}

func (s backendUpgradeService) loadClaudeUpgradeView(ctx context.Context, includeLatest bool) (upgraderender.UpgradeView, error) {
	view, err := s.backendMaintenance["claude"].View(ctx, includeLatest)
	return upgraderender.UpgradeView{Probe: view.Probe, BusyReason: view.BusyReason, Snapshot: view.Snapshot, Restart: view.Restart, LatestVersion: view.LatestVersion, LatestError: view.LatestError}, err
}

func (s backendUpgradeService) loadCodexUpgradeView(ctx context.Context, includeLatest bool) (upgraderender.UpgradeView, error) {
	view, err := s.backendMaintenance["codex"].View(ctx, includeLatest)
	return upgraderender.UpgradeView{Probe: view.Probe, BusyReason: view.BusyReason, Snapshot: view.Snapshot, Restart: view.Restart, LatestVersion: view.LatestVersion, LatestError: view.LatestError}, err
}

func (s backendUpgradeService) loadDSHUpgradeView(ctx context.Context, includeLatest bool) (upgraderender.UpgradeView, error) {
	view, err := s.backendMaintenance["dsh"].View(ctx, includeLatest)
	return upgraderender.UpgradeView{Probe: view.Probe, BusyReason: view.BusyReason, Snapshot: view.Snapshot, Restart: view.Restart, LatestVersion: view.LatestVersion, LatestError: view.LatestError}, err
}

func (s backendUpgradeService) loadAGYUpgradeView(ctx context.Context, includeLatest bool) (upgraderender.UpgradeView, error) {
	view, err := s.backendMaintenance["agy"].View(ctx, includeLatest)
	return upgraderender.UpgradeView{Probe: view.Probe, BusyReason: view.BusyReason, Snapshot: view.Snapshot, Restart: view.Restart, LatestVersion: view.LatestVersion, LatestError: view.LatestError}, err
}

func (s backendUpgradeService) commandDSH(msg *feishu.InboundMessage, args []string) error {
	return s.commandBridgeUpgrade(msg, args, dshUpgradeCommandUsage, dshUpgradePendingKind, "dsh-upgrade",
		upgraderender.DSHSpec, s.loadDSHUpgradeView, s.startDSHRestartFromMessage)
}

func (s backendUpgradeService) commandAGY(msg *feishu.InboundMessage, args []string) error {
	return s.commandBridgeUpgrade(msg, args, agyUpgradeCommandUsage, agyUpgradePendingKind, "agy-upgrade",
		upgraderender.AGYSpec, s.loadAGYUpgradeView, s.startAGYRestartFromMessage)
}

func (s backendUpgradeService) commandBridgeUpgrade(
	msg *feishu.InboundMessage,
	args []string,
	usage, pendingKind, idPrefix string,
	spec upgraderender.Spec,
	loadView func(context.Context, bool) (upgraderender.UpgradeView, error),
	restart func(*feishu.InboundMessage) error,
) error {
	if msg == nil {
		return nil
	}
	if len(args) == 0 || len(args) > 2 {
		return errors.New(usage)
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "restart":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return restart(msg)
	case "upgrade":
	default:
		return errors.New(usage)
	}
	prepareUpgrade := true
	if len(args) == 2 {
		if strings.ToLower(strings.TrimSpace(args[1])) != "check" {
			return errors.New(usage)
		}
		prepareUpgrade = false
	}
	sessionKey := s.sessionKey(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, err := loadView(ctx, true)
	if err != nil {
		return err
	}
	if !prepareUpgrade {
		card := s.presentation.renderUpgradeStatusCard(spec, sessionKey, view, true)
		_, err = s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
		return err
	}
	card, pendingID, err := s.presentation.prepareUpgradeCard(spec, pendingKind, idPrefix, sessionKey, msg.UserID, view)
	if err != nil {
		return err
	}
	msgID, err := s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
	if err != nil {
		return err
	}
	if strings.TrimSpace(pendingID) != "" {
		if err := s.forms.SaveDraft(pendingID, nil, "", 0, msgID); err != nil {
			return err
		}
	}
	return nil
}

func isBackendUpgradeArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "upgrade", "restart":
		return true
	default:
		return false
	}
}

func (s backendUpgradeService) commandCodex(msg *feishu.InboundMessage, args []string) error {
	if msg == nil {
		return nil
	}
	if len(args) > 1 {
		return errors.New(codexUpgradeCommandUsage)
	}
	includeLatest := false
	prepareUpgrade := false
	if len(args) == 1 {
		switch strings.TrimSpace(args[0]) {
		case "check":
			includeLatest = true
		case "upgrade":
			includeLatest = true
			prepareUpgrade = true
		case "restart":
			return s.startCodexRestartFromMessage(msg)
		default:
			return errors.New(codexUpgradeCommandUsage)
		}
	}
	sessionKey := s.sessionKey(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, err := s.loadCodexUpgradeView(ctx, includeLatest)
	if err != nil {
		return err
	}
	if !prepareUpgrade {
		card := s.presentation.renderUpgradeStatusCard(upgraderender.CodexSpec, sessionKey, view, includeLatest)
		_, err = s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
		return err
	}
	card, pendingID, err := s.presentation.prepareUpgradeCard(upgraderender.CodexSpec, codexUpgradePendingKind, "codex-upgrade", sessionKey, msg.UserID, view)
	if err != nil {
		return err
	}
	msgID, err := s.replyCard(context.Background(), msg.MessageID, card, s.replyInThread())
	if err != nil {
		return err
	}
	if strings.TrimSpace(pendingID) != "" {
		if err := s.forms.SaveDraft(pendingID, nil, "", 0, msgID); err != nil {
			return err
		}
	}
	return nil
}
