package feishuapp

import (
	"context"
	"feidex/internal/application/backendmaintenance"
	"strings"
	"time"

	appbackend "feidex/internal/adapter/feishu/backend"
	"feidex/internal/adapter/feishu/upgraderender"
	appfeatures "feidex/internal/application/features"
	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

// backendUpgradeKind selects which backend's runtime hooks an upgrade card
// action targets. The Claude and Codex card actions are otherwise identical,
// so they share one implementation driven by these hooks.
type backendUpgradeKind string

const (
	backendUpgradeClaude backendUpgradeKind = "claude"
	backendUpgradeCodex  backendUpgradeKind = "codex"
	backendUpgradeDSH    backendUpgradeKind = "dsh"
	backendUpgradeAGY    backendUpgradeKind = "agy"
)

// backendUpgradeHooks are the per-backend runtime operations the shared card
// actions call. Everything else is derived from spec.
type backendUpgradeHooks struct {
	spec           upgraderender.Spec
	pendingKind    string
	statusCommand  string
	checkCommand   string
	prepareCommand string
	patchLog       string
	loadView       func(ctx context.Context, includeLatest bool) (upgraderender.UpgradeView, error)
}

type upgradeActionCommandCompleter func(
	action *feishu.CardAction,
	sessionKey, rawCommand, fallbackAction, toastText string,
	preparingCard map[string]any,
	failureCard func(sessionKey, errText string) map[string]any,
	patchLog string,
) (*callback.CardActionTriggerResponse, error)

func upgradeHooksFor(backendupgrades backendUpgradeService, kind backendUpgradeKind) backendUpgradeHooks {
	svc := backendupgrades
	switch kind {
	case backendUpgradeClaude:
		return backendUpgradeHooks{
			spec:           upgraderender.ClaudeSpec,
			pendingKind:    claudeUpgradePendingKind,
			statusCommand:  "/claude",
			checkCommand:   "/claude check",
			prepareCommand: "/claude upgrade",
			patchLog:       "claude upgrade panel patch failed",
			loadView:       svc.loadClaudeUpgradeView,
		}
	case backendUpgradeDSH:
		return backendUpgradeHooks{
			spec:           upgraderender.DSHSpec,
			pendingKind:    dshUpgradePendingKind,
			checkCommand:   "/dsh upgrade check",
			prepareCommand: "/dsh upgrade",
			patchLog:       "dsh upgrade panel patch failed",
			loadView:       svc.loadDSHUpgradeView,
		}
	case backendUpgradeAGY:
		return backendUpgradeHooks{
			spec:           upgraderender.AGYSpec,
			pendingKind:    agyUpgradePendingKind,
			checkCommand:   "/agy upgrade check",
			prepareCommand: "/agy upgrade",
			patchLog:       "agy upgrade panel patch failed",
			loadView:       svc.loadAGYUpgradeView,
		}
	}
	return backendUpgradeHooks{
		spec:           upgraderender.CodexSpec,
		pendingKind:    codexUpgradePendingKind,
		statusCommand:  "/codex",
		checkCommand:   "/codex check",
		prepareCommand: "/codex upgrade",
		patchLog:       "codex upgrade panel patch failed",
		loadView:       svc.loadCodexUpgradeView,
	}
}

func (s backendUpgradeService) completeMenuUpgrade(kind backendUpgradeKind, action *feishu.CardAction, complete upgradeActionCommandCompleter) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	return s.completeUpgradeAsyncAction(h, action,
		h.statusCommand,
		"正在加载 "+h.spec.Name+" 状态",
		"正在读取本机 "+h.spec.Name+" 状态，请稍候。", complete)
}

func (s backendUpgradeService) completeUpgradeRefresh(kind backendUpgradeKind, action *feishu.CardAction, complete upgradeActionCommandCompleter) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	if strings.TrimSpace(h.statusCommand) == "" {
		return s.completeLocalUpgradeRefresh(h, action)
	}
	return s.completeUpgradeAsyncAction(h, action,
		h.statusCommand,
		"正在刷新 "+h.spec.Name+" 状态",
		"正在刷新本机 "+h.spec.Name+" 状态，请稍候。", complete)
}

func (s backendUpgradeService) completeLocalUpgradeRefresh(h backendUpgradeHooks, action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	render := s.presentation
	sessionKey := actionSessionKey(action)
	if action == nil || strings.TrimSpace(action.MessageID) == "" {
		ctx, cancel := context.WithTimeout(s.lifecycle.Context(), 20*time.Second)
		defer cancel()
		view, err := h.loadView(ctx, false)
		if err != nil {
			return &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "error", Content: err.Error()},
				Card:  rawCard(render.renderUpgradeFailedCard(h.spec, sessionKey, err.Error())),
			}, nil
		}
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "info", Content: "已刷新 " + h.spec.Name + " 状态"},
			Card:  rawCard(render.renderUpgradeStatusCard(h.spec, sessionKey, view, false)),
		}, nil
	}
	messageID := strings.TrimSpace(action.MessageID)
	s.lifecycle.Run(func() {
		ctx, cancel := context.WithTimeout(s.lifecycle.Context(), 20*time.Second)
		defer cancel()
		view, err := h.loadView(ctx, false)
		if err != nil {
			patchMaintenanceCard(s.lifecycle.Context(), string(s.frontendID), s.runner, messageID, render.renderUpgradeFailedCard(h.spec, sessionKey, err.Error()), h.patchLog)
			return
		}
		patchMaintenanceCard(s.lifecycle.Context(), string(s.frontendID), s.runner, messageID, render.renderUpgradeStatusCard(h.spec, sessionKey, view, false), h.patchLog)
	}, s.asyncRunner)
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "正在刷新 " + h.spec.Name + " 状态"},
		Card:  rawCard(render.renderUpgradePreparingCard(h.spec, "正在刷新本机 "+h.spec.Name+" 状态，请稍候。")),
	}, nil
}

func (s backendUpgradeService) completeUpgradeCheck(kind backendUpgradeKind, action *feishu.CardAction, complete upgradeActionCommandCompleter) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	return s.completeUpgradeAsyncAction(h, action,
		h.checkCommand,
		"正在检查 "+h.spec.Name+" 自升级命令",
		"正在检查 "+h.spec.Name+" 自升级命令，请稍候。", complete)
}

func (s backendUpgradeService) completeUpgradePrepare(kind backendUpgradeKind, action *feishu.CardAction, complete upgradeActionCommandCompleter) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	return s.completeUpgradeAsyncAction(h, action,
		h.prepareCommand,
		"正在准备自升级确认",
		"正在准备自升级确认，请稍候。", complete)
}

func (s backendUpgradeService) completeRestartRun(kind backendUpgradeKind, action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	service := s.backendMaintenance[string(kind)]
	render := s.presentation
	return completeMaintenanceRestartRun(
		action,
		service.BeginRestart,
		func(messageID, sessionKey string) {
			_ = s.maintenanceRunners[string(kind)].Start(backendmaintenance.Operation{MessageID: messageID, SessionKey: sessionKey, Restart: true})
		},
		func(sessionKey string, snapshot appbackend.BackendRestartSnapshot) map[string]any {
			return render.renderRestartOperationCard(h.spec, sessionKey, snapshot)
		},
		func(ctx context.Context) (map[string]any, error) {
			view, err := h.loadView(ctx, false)
			if err != nil {
				return nil, err
			}
			return render.renderUpgradeStatusCard(h.spec, actionSessionKey(action), view, false), nil
		},
		func(sessionKey, errText string) map[string]any {
			return render.renderUpgradeFailedCard(h.spec, sessionKey, errText)
		},
		"正在重启 "+h.spec.Name+" runtime",
	)
}

func (s backendUpgradeService) completeUpgradeAsyncAction(h backendUpgradeHooks, action *feishu.CardAction, rawCommand, toastText, preparingText string, complete upgradeActionCommandCompleter) (*callback.CardActionTriggerResponse, error) {
	render := s.presentation
	sessionKey := actionSessionKey(action)
	fallbackAction := appfeatures.MenuBackAction(h.spec.MenuAction)
	return complete(action, sessionKey, rawCommand, fallbackAction, toastText,
		render.renderUpgradePreparingCard(h.spec, preparingText),
		func(key, errText string) map[string]any {
			return render.renderUpgradeFailedCard(h.spec, key, errText)
		},
		h.patchLog,
	)
}

func (s backendUpgradeService) completeUpgradeAction(kind backendUpgradeKind, action *feishu.CardAction, actionName string) (*callback.CardActionTriggerResponse, error) {
	h := upgradeHooksFor(s, kind)
	render := s.presentation
	service := s.backendMaintenance[string(kind)]
	requestID := actionStringValue(action, "request_id")
	if actionName == h.spec.ActionPrefix+".cancel" {
		request, err := service.Cancel(requestID, action.UserID)
		if err != nil {
			return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
		}
		sessionKey := request.SessionKey
		if strings.TrimSpace(action.MessageID) == "" {
			ctx, cancel := context.WithTimeout(s.lifecycle.Context(), 20*time.Second)
			defer cancel()
			view, err := h.loadView(ctx, false)
			if err != nil {
				return &callback.CardActionTriggerResponse{
					Toast: &callback.Toast{Type: "warning", Content: "已取消升级"},
					Card:  rawCard(render.renderUpgradeFailedCard(h.spec, sessionKey, err.Error())),
				}, nil
			}
			return &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "success", Content: "已取消升级"},
				Card:  rawCard(render.renderUpgradeStatusCard(h.spec, sessionKey, view, false)),
			}, nil
		}
		s.lifecycle.Run(func() {
			ctx, cancel := context.WithTimeout(s.lifecycle.Context(), 20*time.Second)
			defer cancel()
			view, err := h.loadView(ctx, false)
			if err != nil {
				patchMaintenanceCard(s.lifecycle.Context(), string(s.frontendID), s.runner, action.MessageID, render.renderUpgradeFailedCard(h.spec, sessionKey, err.Error()), h.patchLog)
				return
			}
			patchMaintenanceCard(s.lifecycle.Context(), string(s.frontendID), s.runner, action.MessageID, render.renderUpgradeStatusCard(h.spec, sessionKey, view, false), h.patchLog)
		}, s.asyncRunner)
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "success", Content: "已取消升级"}, Card: rawCard(render.renderUpgradePreparingCard(h.spec, "已取消升级"))}, nil
	}
	operation, err := service.Confirm(requestID, action.UserID, action.MessageID)
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	snapshot := service.State.UpgradeState()
	if err := s.maintenanceRunners[string(kind)].Start(operation); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "info", Content: h.spec.Name + " 升级已开始"}, Card: rawCard(render.renderUpgradeOperationCard(h.spec, operation.SessionKey, snapshot))}, nil
}
