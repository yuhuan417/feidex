package feishuapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	appmenuutil "feidex/internal/adapter/feishu/menuutil"
	"feidex/internal/config"
	"feidex/internal/dshrpc"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

// DSHStatusInputs wires /dsh status, probe, and reconnect commands/cards.
type DSHStatusInputs struct {
	Config         *config.Config
	RuntimeOwner   *frontendruntime.FrontendOwner
	Context        func() context.Context
	FrontendID     string
	EffectRunner   frontendruntime.EffectRunner
	AsyncRunner    func(func())
	MakeSessionKey func(*feishu.InboundMessage) string
	ReplyInThread  bool
}

// DSHStatusService handles /dsh, /dsh check, /dsh reconnect, and card callbacks.
type DSHStatusService struct {
	inputs DSHStatusInputs
}

func BuildDSHStatus(inputs DSHStatusInputs) DSHStatusService {
	return DSHStatusService{inputs: inputs}
}

func (s DSHStatusService) baseCtx() context.Context {
	if s.inputs.Context != nil {
		if ctx := s.inputs.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func (s DSHStatusService) currentCore() DSHCore {
	if s.inputs.RuntimeOwner == nil {
		return nil
	}
	return s.inputs.RuntimeOwner.DSHCore()
}

func (s DSHStatusService) RenderCard(sessionKey, notice string) map[string]any {
	socketPath := ""
	if s.inputs.Config != nil {
		socketPath = dshrpc.ResolveSocketPath(s.inputs.Config.DSH.SocketPath)
	} else {
		socketPath = dshrpc.ResolveSocketPath("")
	}
	status := frontendruntime.DSHBridgeStatus{SocketPath: socketPath}
	if core := s.currentCore(); core != nil {
		status = core.Status()
		if strings.TrimSpace(status.SocketPath) == "" {
			status.SocketPath = socketPath
		}
	}

	connText := "未连接"
	color := "orange"
	if status.Connected {
		connText = "已连接"
		color = "green"
	}
	lines := []string{
		"DSH Web Bridge 连接状态：",
		"",
		"连接状态: `" + connText + "`",
		"Socket: `" + status.SocketPath + "`",
	}
	if v := strings.TrimSpace(status.BridgeVersion); v != "" {
		lines = append(lines, "Bridge 版本: `"+v+"`")
	}
	if u := strings.TrimSpace(status.WebURL); u != "" {
		lines = append(lines, "DSH Web URL: `"+u+"`")
	}
	if p := strings.TrimSpace(status.DefaultPermissionPreset); p != "" {
		lines = append(lines, "默认权限预设: `"+p+"`")
	}
	if status.PID > 0 {
		lines = append(lines, fmt.Sprintf("DSH Web PID: `%d`", status.PID))
	}
	if status.AutoStart.Enabled {
		lines = append(lines, "自动启动: `已启用`")
	} else {
		lines = append(lines, "自动启动: `已禁用`")
	}
	if cmd := strings.TrimSpace(status.AutoStart.Command); cmd != "" {
		lines = append(lines, "启动命令: `"+cmd+"`")
	}
	if logPath := strings.TrimSpace(status.AutoStart.LogPath); logPath != "" {
		lines = append(lines, "启动日志: `"+logPath+"`")
	}
	if status.AutoStart.PID > 0 {
		lines = append(lines, fmt.Sprintf("自动启动 PID: `%d`", status.AutoStart.PID))
	}
	if errText := strings.TrimSpace(status.LastError); errText != "" && !status.Connected {
		lines = append(lines, "最近错误: "+errText)
	}
	if startErr := strings.TrimSpace(status.AutoStart.LastError); startErr != "" && !status.Connected {
		lines = append(lines, "自动启动错误: "+startErr)
	}
	if !status.Connected {
		if status.AutoStart.Enabled {
			lines = append(lines,
				"",
				"连接失败时 Feidex 会自动启动 `dsh web` 并等待 Bridge socket；也可手动运行 `npx @deepseek-ai/dsh@latest web`。",
			)
		} else {
			lines = append(lines,
				"",
				"自动启动已关闭；请手动启动 `npx @deepseek-ai/dsh@latest web`，或在 config.toml 设置 `[dsh] auto_start = true`。",
			)
		}
	}
	if trimmed := strings.TrimSpace(notice); trimmed != "" {
		lines = append(lines, "", trimmed)
		if strings.Contains(trimmed, "失败") {
			color = "red"
		}
	}
	buttons := []feishu.Button{
		{
			Text:  commandLabel("重新连接", "/dsh reconnect"),
			Type:  "primary",
			Value: map[string]any{"action": "dsh.reconnect", "session_key": sessionKey},
		},
		{
			Text:  commandLabel("刷新状态", "/dsh check"),
			Type:  "default",
			Value: map[string]any{"action": "menu.dsh_status", "session_key": sessionKey},
		},
		{
			Text:  submenuCommandLabel("管理升级", "/dsh upgrade"),
			Type:  "default",
			Value: map[string]any{"action": "menu.dsh_upgrade", "session_key": sessionKey},
		},
	}
	return appmenuutil.PageCard{
		Node:       "menu.dsh_status",
		SessionKey: sessionKey,
		Title:      "DSH Bridge 状态",
		Color:      color,
		Body:       strings.Join(lines, "\n"),
		Buttons:    buttons,
	}.Render()
}

func (s DSHStatusService) CommandDSH(msg *feishu.InboundMessage, args []string) error {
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
				return fmt.Errorf("usage: /dsh | /dsh check | /dsh reconnect | /dsh upgrade [check] | /dsh restart")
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
				notice = "DSH runtime 未初始化。"
			}
		case "reconnect":
			if len(args) > 1 {
				return fmt.Errorf("usage: /dsh | /dsh check | /dsh reconnect | /dsh upgrade [check] | /dsh restart")
			}
			if core := s.currentCore(); core != nil {
				ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
				defer cancel()
				if _, err := core.Reconnect(ctx); err != nil {
					notice = "重连失败: " + err.Error()
				} else {
					notice = "已重新连接到 DSH Web Bridge。"
				}
			} else {
				notice = "DSH runtime 未初始化。"
			}
		default:
			return fmt.Errorf("usage: /dsh | /dsh check | /dsh reconnect | /dsh upgrade [check] | /dsh restart")
		}
	}
	card := s.RenderCard(sessionKey, notice)
	_, err := replyCardWithIDEffect(s.baseCtx(), s.inputs.EffectRunner, s.inputs.FrontendID, msg.MessageID, card, s.inputs.ReplyInThread)
	return err
}

func (s DSHStatusService) CompleteMenuDSHStatus(action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	if core := s.currentCore(); core != nil {
		ctx, cancel := context.WithTimeout(s.baseCtx(), 5*time.Second)
		_, _ = core.Probe(ctx)
		cancel()
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "已刷新 DSH Bridge 状态"},
		Card:  rawCard(s.RenderCard(sessionKey, "")),
	}, nil
}

func (s DSHStatusService) CompleteDSHReconnect(action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	if action == nil || strings.TrimSpace(action.MessageID) == "" {
		notice := "DSH runtime 未初始化。"
		toastType := "warning"
		if core := s.currentCore(); core != nil {
			ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
			_, err := core.Reconnect(ctx)
			cancel()
			if err != nil {
				notice = "重连失败: " + err.Error()
				toastType = "error"
			} else {
				notice = "已重新连接到 DSH Web Bridge。"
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
			notice := "DSH runtime 未初始化。"
			if core := s.currentCore(); core != nil {
				ctx, cancel := context.WithTimeout(s.baseCtx(), 15*time.Second)
				_, err := core.Reconnect(ctx)
				cancel()
				if err != nil {
					notice = "重连失败: " + err.Error()
				} else {
					notice = "已重新连接到 DSH Web Bridge。"
				}
			}
			_ = patchCardEffect(s.baseCtx(), s.inputs.EffectRunner, s.inputs.FrontendID, messageID, s.RenderCard(sessionKey, notice))
		})
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "正在重新连接 DSH Web Bridge"},
		Card:  rawCard(s.RenderCard(sessionKey, "正在重新连接 DSH Web Bridge...")),
	}, nil
}
