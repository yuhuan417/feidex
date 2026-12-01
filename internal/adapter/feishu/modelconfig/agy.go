package modelconfig

import (
	"context"
	"fmt"
	"strings"
	"time"

	"feidex/internal/adapter/feishu/cards"
	appmenuutil "feidex/internal/adapter/feishu/menuutil"
	applicationmodelconfig "feidex/internal/application/modelconfig"
	"feidex/internal/config"
	catalog "feidex/internal/domain/modelconfig"
	"feidex/internal/domain/routing"
	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

const AGYModelCommandUsage = "/model | /model set <model-id|default> | /model effort <low|medium|high|xhigh|default> | /model option add|remove MODEL_ID"

func ConfiguredAGYModel(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.AGY.Model)
}

func ConfiguredAGYEffort(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.AGY.ReasoningEffort)
}

func ConfiguredAGYModelOptions(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	return NormalizeModelOptions(cfg.AGY.ModelOptions)
}

func MergeAGYModelOptions(result catalog.ModelListResult, cfg *config.Config) catalog.ModelListResult {
	extras := ConfiguredAGYModelOptions(cfg)
	if len(extras) == 0 {
		return result
	}
	seen := make(map[string]struct{}, len(result.Data)+len(extras))
	merged := make([]catalog.ModelListEntry, 0, len(result.Data)+len(extras))
	for _, item := range result.Data {
		seen[item.ID] = struct{}{}
		seen[item.Model] = struct{}{}
		merged = append(merged, item)
	}
	for _, model := range extras {
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		merged = append(merged, catalog.ModelListEntry{
			ID:          model,
			Model:       model,
			DisplayName: model,
			Description: "配置的候选模型（来自 model_options）",
		})
	}
	return catalog.ModelListResult{Data: merged}
}

func (s ModelConfigService) fetchAGYModelCatalog(ctx context.Context) catalog.ModelListResult {
	var result catalog.ModelListResult
	if s.FetchAGYModelList != nil {
		if fetched, err := s.FetchAGYModelList(ctx); err == nil {
			result = fetched
		}
	}
	return MergeAGYModelOptions(result, s.configSnapshot())
}

func (s ModelConfigService) RenderAGYModelConfigCard(result catalog.ModelListResult, sessionKey, menuAction string) map[string]any {
	menuAction = strings.TrimSpace(menuAction)
	if menuAction == "" {
		menuAction = "menu.model"
	}
	cfg := s.configForSession(sessionKey)
	modelValue := ConfiguredAGYModel(cfg)
	effortValue := ConfiguredAGYEffort(cfg)
	selectedModel := FindModelEntry(result, modelValue)
	currentModelLabel := firstNonEmpty(modelValue, "(follow AGY default)")
	if selectedModel != nil {
		currentModelLabel = firstNonEmpty(selectedModel.DisplayName, selectedModel.ID, selectedModel.Model)
	}
	currentEffortLabel := firstNonEmpty(effortValue, "(follow AGY default)")

	elements := []map[string]any{
		{
			"tag": "markdown",
			"content": "当前 backend: `agy`\n" +
				"当前模型: `" + currentModelLabel + "`\n" +
				"当前思考深度: `" + currentEffortLabel + "`\n\n" +
				"支持从 Antigravity ACP 在线模型目录选择，或通过 `/model set <model-id|default>` 设置。",
		},
		{"tag": "markdown", "content": "选择模型"},
	}

	modelOptions := []cards.SelectStaticOption{{
		Text: func() string {
			if modelValue == "" {
				return "当前 · 跟随 AGY 默认"
			}
			return "跟随 AGY 默认"
		}(),
		Value: DefaultOptionValue,
	}}
	modelInitial := DefaultOptionValue
	seenModel := map[string]struct{}{}
	for _, item := range result.Data {
		id := firstNonEmpty(strings.TrimSpace(item.ID), strings.TrimSpace(item.Model))
		if id == "" {
			continue
		}
		if _, dup := seenModel[id]; dup {
			continue
		}
		seenModel[id] = struct{}{}
		label := firstNonEmpty(strings.TrimSpace(item.DisplayName), id)
		if modelValue != "" && (id == modelValue || (selectedModel != nil && id == selectedModel.ID)) {
			label = "当前 · " + label
			modelInitial = id
		}
		modelOptions = append(modelOptions, cards.SelectStaticOption{Text: label, Value: id})
	}
	if modelValue != "" && modelInitial == DefaultOptionValue {
		modelOptions = append(modelOptions, cards.SelectStaticOption{
			Text:  "当前 · 自定义 (`" + modelValue + "`)",
			Value: modelValue,
		})
		modelInitial = modelValue
	}
	elements = append(elements, cards.BuildSelectStaticElement(
		"agy_model_config_select_model",
		"选择模型",
		map[string]any{"action": "model.config.select_model", "session_key": sessionKey, "menu_action": menuAction},
		modelOptions,
		modelInitial,
	))

	effortOptions := []cards.SelectStaticOption{{
		Text: func() string {
			if effortValue == "" {
				return "当前 · 跟随默认"
			}
			return "跟随默认"
		}(),
		Value: DefaultOptionValue,
	}}
	effortInitial := DefaultOptionValue
	if effortValue != "" {
		effortInitial = effortValue
	}
	supportedEfforts := config.SupportedAGYEfforts()
	if selectedModel != nil && len(selectedModel.SupportedReasoningEfforts) > 0 {
		supportedEfforts = make([]string, 0, len(selectedModel.SupportedReasoningEfforts))
		for _, opt := range selectedModel.SupportedReasoningEfforts {
			if v := strings.TrimSpace(opt.ReasoningEffort); v != "" {
				supportedEfforts = append(supportedEfforts, v)
			}
		}
	}
	seenEffort := map[string]struct{}{}
	for _, effort := range supportedEfforts {
		if _, dup := seenEffort[effort]; dup {
			continue
		}
		seenEffort[effort] = struct{}{}
		label := effort
		if effortValue != "" && effort == effortValue {
			label = "当前 · " + label
		}
		effortOptions = append(effortOptions, cards.SelectStaticOption{Text: label, Value: effort})
	}
	elements = append(elements,
		map[string]any{"tag": "markdown", "content": "选择思考深度"},
		cards.BuildSelectStaticElement(
			"agy_model_config_select_effort",
			"选择思考深度",
			map[string]any{"action": "model.config.select_effort", "session_key": sessionKey, "menu_action": menuAction},
			effortOptions,
			effortInitial,
		),
	)
	elements = append(elements, RenderAGYModelOptionConfigElements(cfg, sessionKey, menuAction)...)
	return appmenuutil.MarkdownPageCard{
		Node: menuAction, SessionKey: sessionKey, Title: "模型配置", Color: "blue",
		Elements: elements,
		Tail:     s.applyStatusTail(sessionKey),
	}.Render()
}

func RenderAGYModelOptionConfigElements(cfg *config.Config, sessionKey, menuAction string) []map[string]any {
	return modelOptionConfigElements(cfg, sessionKey, menuAction, "agy", ConfiguredAGYModelOptions(cfg))
}

func (s ModelConfigService) RenderAGYModelConfigCardForSession(sessionKey, menuAction string) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.RenderAGYModelConfigCard(s.fetchAGYModelCatalog(ctx), sessionKey, menuAction)
}

func (s ModelConfigService) CompleteAGYModelSet(action *feishu.CardAction, modelID string) (*callback.CardActionTriggerResponse, error) {
	sessionKey := actionSessionKey(action)
	menuAction := firstNonEmpty(actionStringValue(action, "menu_action"), "menu.model")
	value := normalizeClearableValue(modelID)
	if err := s.Defaults.Set(applicationmodelconfig.DefaultsCommand{
		Backend: "agy",
		Values:  map[routing.Setting]string{routing.Model: value},
	}); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已保存 AGY 模型；下一轮启动前应用"},
		Card:  rawCard(s.RenderAGYModelConfigCardForSession(sessionKey, menuAction)),
	}, nil
}

func (s ModelConfigService) CompleteAGYEffortSet(action *feishu.CardAction, effort string) (*callback.CardActionTriggerResponse, error) {
	sessionKey := actionSessionKey(action)
	menuAction := firstNonEmpty(actionStringValue(action, "menu_action"), "menu.model")
	value := normalizeClearableValue(effort)
	if err := s.Defaults.Set(applicationmodelconfig.DefaultsCommand{
		Backend: "agy",
		Values:  map[routing.Setting]string{routing.Effort: value},
	}); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已保存 AGY 思考深度；下一轮启动前应用"},
		Card:  rawCard(s.RenderAGYModelConfigCardForSession(sessionKey, menuAction)),
	}, nil
}

func (s ModelConfigService) CompleteAGYModelOptionAdd(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	sessionKey := actionSessionKey(action)
	menuAction := firstNonEmpty(actionStringValue(action, "menu_action"), "menu.model")
	model := strings.TrimSpace(actionSelectedStringValue(action, "model_id"))
	if model == "" {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "请输入 model id"}}, nil
	}
	if err := s.Options.Set(model, true); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已添加 AGY 候选模型 `" + model + "`"},
		Card:  rawCard(s.RenderAGYModelConfigCardForSession(sessionKey, menuAction)),
	}, nil
}

func (s ModelConfigService) CompleteAGYModelOptionRemove(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
	sessionKey := actionSessionKey(action)
	menuAction := firstNonEmpty(actionStringValue(action, "menu_action"), "menu.model")
	model := strings.TrimSpace(actionSelectedStringValue(action, "model_id", "agy_model_option_remove_select"))
	if model == "" {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "请选择要移除的 model id"}}, nil
	}
	if err := s.Options.Set(model, false); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已移除 AGY 候选模型 `" + model + "`"},
		Card:  rawCard(s.RenderAGYModelConfigCardForSession(sessionKey, menuAction)),
	}, nil
}

func (s ModelConfigService) CommandAGYModel(msg *feishu.InboundMessage, args []string) error {
	if msg == nil {
		return nil
	}
	sessionKey := s.MakeSessionKey(msg)
	if len(args) > 0 {
		action := CommandActionFromMessage(msg, map[string]any{
			"menu_action": "menu.model",
			"session_key": sessionKey,
		})
		switch strings.TrimSpace(args[0]) {
		case "set":
			if len(args) != 2 {
				return fmt.Errorf("usage: %s", AGYModelCommandUsage)
			}
			resp, err := s.CompleteAGYModelSet(action, strings.TrimSpace(args[1]))
			if err != nil {
				return err
			}
			return s.ReplyCommandActionResponse(msg, resp)
		case "effort":
			if len(args) != 2 {
				return fmt.Errorf("usage: %s", AGYModelCommandUsage)
			}
			resp, err := s.CompleteAGYEffortSet(action, strings.TrimSpace(args[1]))
			if err != nil {
				return err
			}
			return s.ReplyCommandActionResponse(msg, resp)
		case "option":
			if len(args) != 3 {
				return fmt.Errorf("usage: %s", AGYModelCommandUsage)
			}
			switch strings.TrimSpace(args[1]) {
			case "add":
				action.FormValue = map[string]any{"model_id": strings.TrimSpace(args[2])}
				resp, err := s.CompleteAGYModelOptionAdd(action)
				if err != nil {
					return err
				}
				return s.ReplyCommandActionResponse(msg, resp)
			case "remove", "delete", "rm":
				action.FormValue = map[string]any{"model_id": strings.TrimSpace(args[2])}
				resp, err := s.CompleteAGYModelOptionRemove(action)
				if err != nil {
					return err
				}
				return s.ReplyCommandActionResponse(msg, resp)
			default:
				return fmt.Errorf("usage: %s", AGYModelCommandUsage)
			}
		default:
			return fmt.Errorf("usage: %s", AGYModelCommandUsage)
		}
	}
	card := s.RenderAGYModelConfigCardForSession(sessionKey, "menu.model")
	_, err := s.ReplyCard(context.Background(), msg.MessageID, card, s.ReplyInThreadEnabled(msg.ChatType))
	return err
}
