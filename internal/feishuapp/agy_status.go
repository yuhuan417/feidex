package feishuapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	appmenuutil "feidex/internal/adapter/feishu/menuutil"
	"feidex/internal/config"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

type AGYStatusInputs struct {
	Config         *config.Config
	RuntimeOwner   *frontendruntime.FrontendOwner
	Context        func() context.Context
	FrontendID     string
	EffectRunner   frontendruntime.EffectRunner
	AsyncRunner    func(func())
	MakeSessionKey func(*feishu.InboundMessage) string
	ReplyInThread  bool
}

type AGYStatusService struct {
	inputs AGYStatusInputs
}

func BuildAGYStatus(inputs AGYStatusInputs) AGYStatusService {
	return AGYStatusService{inputs: inputs}
}

func (s AGYStatusService) baseCtx() context.Context {
	if s.inputs.Context != nil {
		if ctx := s.inputs.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func (s AGYStatusService) currentCore() AGYCore {
	if s.inputs.RuntimeOwner == nil {
		return nil
	}
	return s.inputs.RuntimeOwner.AGYCore()
}

func (s AGYStatusService) RenderCard(sessionKey, notice string) map[string]any {
	command := "agy"
	skipPerms := true
	sandbox := false
	if s.inputs.Config != nil {
		if c := strings.TrimSpace(s.inputs.Config.AGY.Command); c != "" {
			command = c
		}
		skipPerms = s.inputs.Config.AGY.SkipPermissions()
		sandbox = s.inputs.Config.AGY.Sandbox
	}
	status := frontendruntime.AGYStatus{
		Command:         command,
		SkipPermissions: skipPerms,
		Sandbox:         sandbox,
	}
	if core := s.currentCore(); core != nil {
		status = core.Status()
		if strings.TrimSpace(status.Command) == "" {
			status.Command = command
		}
	}

	connText := "未连接"
	color := "orange"
	if status.Connected {
		connText = "已连接"
		color = "green"
	}
	lines := []string{
		"Antigravity (AGY) ACP 服务状态：",
		"",
		"连接状态: `" + connText + "`",
		"命令: `" + status.Command + " acp --stdio`",
		"skip permissions: `" + map[bool]string{true: "on", false: "off"}[status.SkipPermissions] + "`",
		"sandbox: `" + map[bool]string{true: "on", false: "off"}[status.Sandbox] + "`",
	}
	if v := strings.TrimSpace(status.AgentVersion); v != "" {
		lines = append(lines, "AGY 版本: `"+v+"`")
	}
	if tier := strings.TrimSpace(status.TierName); tier != "" {
		lines = append(lines, "账户层级: `"+tier+"`")
	}
	if status.PID > 0 {
		lines = append(lines, fmt.Sprintf("ACP PID: `%d`", status.PID))
	}
	if errText := strings.TrimSpace(status.LastError); errText != "" && !status.Connected {
		lines = append(lines, "最近错误: "+errText)
	}
	if !status.Connected {
		lines = append(lines,
			"",
			"请确认已安装 `agy` CLI 并完成登录（`agy acp --login`）。",
		)
	}
	if trimmed := strings.TrimSpace(notice); trimmed != "" {
		lines = append(lines, "", trimmed)
		if strings.Contains(trimmed, "失败") {
			color = "red"
		}
	}
	buttons := []feishu.Button{
		{
			Text:  commandLabel("重新连接", "/agy reconnect"),
			Type:  "primary",
			Value: map[string]any{"action": "agy.reconnect", "session_key": sessionKey},
		},
		{
			Text:  commandLabel("刷新状态", "/agy check"),
			Type:  "default",
			Value: map[string]any{"action": "menu.agy_status", "session_key": sessionKey},
		},
		{
			Text:  submenuCommandLabel("管理升级", "/agy upgrade"),
			Type:  "default",
			Value: map[string]any{"action": "menu.agy_upgrade", "session_key": sessionKey},
		},
	}
	return appmenuutil.PageCard{
		Node:       "menu.agy_status",
		SessionKey: sessionKey,
		Title:      "AGY ACP 状态",
		Color:      color,
		Body:       strings.Join(lines, "\n"),
		Buttons:    buttons,
	}.Render()
}

func (s AGYStatusService) CommandAGY(msg *feishu.InboundMessage, args []string) error {
	if msg == nil {
		return nil
	}
	sessionKey := ""
	if s.inputs.MakeSessionKey != nil {
		sessionKey = s.inputs.MakeSessionKey(msg)
	}
	notice := ""
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "check", "status":
			if len(args) > 1 {
				return fmt.Errorf("usage: /agy | /agy check | /agy reconnect | /agy upgrade [check] | /agy restart")
			}
			if core := s.currentCore(); core != nil {
				ctx, cancel := context.WithTimeout(s.baseCtx(), 10*time.Second)
				defer cancel()
				if _, err := core.Probe(ctx); err != nil {
					notice = "连接探测失败: " + err.Error()
				} else {
					notice = "连接探测正常。"
				}
			} else {
				notice = "AGY runtime 未初始化。"
			}
		case "reconnect":
			if len(args) > 1 {
				return fmt.Errorf("usage: /agy | /agy check | /agy reconnect | /agy upgrade [check] | /agy restart")
			}
			if core := s.currentCore(); core != nil {
				ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
				defer cancel()
				if _, err := core.Reconnect(ctx); err != nil {
					notice = "重连失败: " + err.Error()
				} else {
					notice = "已重新启动并连接到 AGY ACP 服务。"
				}
			} else {
				notice = "AGY runtime 未初始化。"
			}
		default:
			return fmt.Errorf("usage: /agy | /agy check | /agy reconnect | /agy upgrade [check] | /agy restart")
		}
	}
	card := s.RenderCard(sessionKey, notice)
	_, err := replyCardWithIDEffect(s.baseCtx(), s.inputs.EffectRunner, s.inputs.FrontendID, msg.MessageID, card, s.inputs.ReplyInThread)
	return err
}

func (s AGYStatusService) CompleteMenuAGYStatus(action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	if core := s.currentCore(); core != nil {
		ctx, cancel := context.WithTimeout(s.baseCtx(), 5*time.Second)
		_, _ = core.Probe(ctx)
		cancel()
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "已刷新 AGY ACP 状态"},
		Card:  rawCard(s.RenderCard(sessionKey, "")),
	}, nil
}

func (s AGYStatusService) CompleteAGYReconnect(action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	if action == nil || strings.TrimSpace(action.MessageID) == "" {
		notice := "AGY runtime 未初始化。"
		toastType := "warning"
		if core := s.currentCore(); core != nil {
			ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
			_, err := core.Reconnect(ctx)
			cancel()
			if err != nil {
				notice = "重连失败: " + err.Error()
				toastType = "error"
			} else {
				notice = "已重新连接到 AGY ACP 服务。"
				toastType = "success"
			}
		}
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: toastType, Content: notice},
			Card:  rawCard(s.RenderCard(sessionKey, notice)),
		}, nil
	}
	messageID := strings.TrimSpace(action.MessageID)
	if s.inputs.RuntimeOwner != nil {
		runAsync(&s.inputs.RuntimeOwner.Lifecycle, s.inputs.AsyncRunner, func() {
			notice := "AGY runtime 未初始化。"
			if core := s.currentCore(); core != nil {
				ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
				_, err := core.Reconnect(ctx)
				cancel()
				if err != nil {
					notice = "重连失败: " + err.Error()
				} else {
					notice = "已重新连接到 AGY ACP 服务。"
				}
			}
			_ = patchCardEffect(s.baseCtx(), s.inputs.EffectRunner, s.inputs.FrontendID, messageID, s.RenderCard(sessionKey, notice))
		})
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "正在重新连接 AGY ACP 服务"},
		Card:  rawCard(s.RenderCard(sessionKey, "正在重新连接 AGY ACP 服务...")),
	}, nil
}
