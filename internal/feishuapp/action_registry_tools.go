package feishuapp

import (
	"strings"

	"feidex/internal/adapter/feishu/menuutil"
	"feidex/internal/adapter/feishu/planmode"
	"feidex/internal/adapter/feishu/quietmode"
	"feidex/internal/adapter/feishu/skills"
	"feidex/internal/application/runtimeconfig"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

type ToolsCardActionInputs struct {
	CompleteMenuCommand func(*feishu.CardAction, string, string, string) (*callback.CardActionTriggerResponse, error)
	AsyncActions        AsyncCardActionService
	Skills              *skills.Service
	Backend             func() string
	State               planmode.SessionStateProvider
	Renderer            bindingCardRenderer
	RuntimeSettings     runtimeconfig.Service
	QuietMode           func() config.QuietMode
}

func toolsCardActionHandlers(inputs ToolsCardActionInputs) map[string]cardActionPortHandler {
	return map[string]cardActionPortHandler{
		"menu.quiet": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return inputs.CompleteMenuCommand(action, actionSessionKey(action), "/quiet config", "menu.tools")
		},
		"quiet.set": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			sessionKey := actionSessionKey(action)
			mode := config.QuietMode(actionStringValue(action, "mode"))
			if err := updateQuietMode(inputs.RuntimeSettings, mode); err != nil {
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
			}
			return &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "success", Content: "已更新 quiet 模式为 " + quietmode.StatusText(mode)},
				Card:  rawCard(renderQuietModeMenuCard(inputs.QuietMode(), sessionKey, planModeTitleForSession(inputs.State, true, sessionKey, "Quiet Mode"))),
			}, nil
		},
		"menu.history": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return inputs.CompleteMenuCommand(action, actionSessionKey(action), "/history", "menu.tools")
		},
		"menu.usage": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			sessionKey := actionSessionKey(action)
			// The AGY usage page queries `agy usage`, which costs a network
			// round trip. Keep the callback short: acknowledge with a
			// preparing card and patch the result in through the async path.
			if inputs.Backend() == domainbackend.BackendAGY && inputs.AsyncActions.ready() {
				backend := inputs.Backend()
				return inputs.AsyncActions.CompleteCommand(action, sessionKey, "/usage", "menu.tools",
					"正在查询账户配额…",
					renderUsagePreparingCard(backend, sessionKey),
					nil,
					func(key, errText string) map[string]any {
						return renderUsageFailureCard(backend, key, errText)
					},
					"更新配额卡片失败，请重新发送 /usage。")
			}
			return inputs.CompleteMenuCommand(action, sessionKey, "/usage", "menu.tools")
		},
		"menu.download": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return inputs.CompleteMenuCommand(action, actionSessionKey(action), "/download", "menu.tools")
		},
		"menu.skills": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			if !menuActionVisibleForBackend("menu.skills", inputs.Backend()) {
				return inputs.CompleteMenuCommand(action, actionSessionKey(action), "/skills", "menu.tools")
			}
			return inputs.Skills.CompleteSkillsOpen(action, actionSessionKey(action))
		},
		"skills.select": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return inputs.Skills.CompleteSkillsSelect(action, actionSessionKey(action), action.Option)
		},
		"skills.reload": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return inputs.Skills.CompleteSkillsReload(action, actionSessionKey(action))
		},
	}
}

// renderUsagePreparingCard acknowledges the AGY quota lookup before the slow
// `agy usage` call completes.
func renderUsagePreparingCard(backend, sessionKey string) map[string]any {
	return menuutil.PageCard{
		Node: "menu.usage", Backend: backend, SessionKey: sessionKey,
		Title: "Token Usage", Color: "blue",
		Body: "正在查询账户配额…\n\n首次查询需要几秒，完成后卡片会自动更新。",
	}.Render()
}

func renderUsageFailureCard(backend, sessionKey, errText string) map[string]any {
	errText = strings.TrimSpace(errText)
	if errText == "" {
		errText = "未知错误"
	}
	return menuutil.PageCard{
		Node: "menu.usage", Backend: backend, SessionKey: sessionKey,
		Title: "Token Usage", Color: "red",
		Body: "查询失败：" + errText,
	}.Render()
}
