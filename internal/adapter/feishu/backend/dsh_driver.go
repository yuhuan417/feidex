package backend

import (
	"fmt"
	"strings"

	"feidex/internal/adapter/feishu/cardactions"
	appmenuutil "feidex/internal/adapter/feishu/menuutil"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/routing"
	domainworkspace "feidex/internal/domain/workspace"
	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

type dshPermissionDriver struct{}

func (dshDriver) Kind() string { return domainbackend.BackendDSH }

func (dshDriver) Capabilities() CapabilitySet {
	return CapabilitySet{
		Kind: domainbackend.BackendDSH,
		Conversation: ConversationCapabilities{
			Slash:        "/session",
			Noun:         "会话",
			SummaryLabel: "session",
		},
		Permissions: PermissionCapabilities{
			Scopes: []PermissionScope{PermissionScopeGlobal, PermissionScopeWorkspace, PermissionScopeConversation},
		},
	}
}

func (dshDriver) Runtime() RuntimeDriver {
	return backendRuntimeDriver{displayName: "DSH", autoRetry: "DSH 自动重试"}
}

func (dshDriver) Conversation() ConversationDriver { return claudeConversationDriver{} }
func (dshDriver) Permission() PermissionDriver     { return dshPermissionDriver{} }

func (dshPermissionDriver) SupportedScopes() []PermissionScope {
	return []PermissionScope{PermissionScopeGlobal, PermissionScopeWorkspace, PermissionScopeConversation}
}

func (dshPermissionDriver) WorkspaceCommandUsage() string {
	return ClaudeWorkspaceCommandUsage
}

func effectiveDSHPermissionMode(sess *conversation.Session, ws *config.Workspace, cfg config.DSHConfig) string {
	if sess != nil {
		if mode := strings.TrimSpace(sess.ActiveClaudePermissionMode); mode != "" && mode != "default" {
			return mode
		}
	}
	if ws != nil {
		if mode := strings.TrimSpace(ws.DSHPermissionMode); mode != "" && mode != "default" {
			return mode
		}
	}
	if mode := strings.TrimSpace(cfg.PermissionMode); mode != "" {
		return mode
	}
	return "default"
}

func dshPermissionModeLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = "default"
	}
	return "`" + value + "`"
}

func (dshPermissionDriver) AppendStatusLines(app PermissionDependencies, lines []string, sess *conversation.Session, ws *config.Workspace) []string {
	if app == nil || app.Config() == nil {
		return lines
	}
	workspacePermission := "-"
	sessionPermission := "跟随工作区"
	effectivePermission := "-"
	if ws != nil {
		workspacePermission = dshPermissionModeLabel(effectiveDSHPermissionMode(nil, ws, app.Config().DSH))
		effectivePermission = dshPermissionModeLabel(effectiveDSHPermissionMode(sess, ws, app.Config().DSH))
	}
	if sess != nil && strings.TrimSpace(sess.ActiveClaudePermissionMode) != "" {
		sessionPermission = dshPermissionModeLabel(sess.ActiveClaudePermissionMode)
	}
	return append(lines,
		"workspace permission mode: "+workspacePermission,
		"session permission mode: "+sessionPermission,
		"effective permission mode: "+effectivePermission,
	)
}

func (d dshPermissionDriver) HandleWorkspaceCommand(req WorkspacePermissionCommandRequest) error {
	if len(req.Args) == 1 {
		return req.ShowWorkspacePermissionModeMenu(req.Message)
	}
	if len(req.Args) != 2 {
		return fmt.Errorf("usage: /workspace permissions [MODE|inherit]")
	}
	_, _, ws := req.CurrentWorkspace(req.Message)
	if ws == nil {
		return fmt.Errorf("workspace not found")
	}
	resp, err := req.CompleteWorkspacePermissionModeSet(req.CommandActionFromMessage(req.Message, nil), req.SessionKey, ws.ID, strings.TrimSpace(req.Args[1]))
	if err != nil {
		return err
	}
	return req.ReplyCommandActionResponse(req.Message, resp)
}

func (d dshPermissionDriver) CompleteWorkspacePermissionModeSet(sessionKey, workspaceID, rawMode string, deps WorkspacePermissionModeUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	if err := deps.Settings.Set(sessionKey, workspaceID, routing.Permissions, rawMode); err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: err.Error()}}, nil
	}
	card, err := deps.RenderPermissionMenu(sessionKey)
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已更新 DSH 工作区权限模式"},
		Card:  RawCard(card),
	}, nil
}

func (d dshPermissionDriver) CompleteWorkspaceSandboxSet(string, string, string, WorkspacePermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /workspace sandbox"}}, nil
}

func (d dshPermissionDriver) CompleteWorkspacePolicySet(string, string, string, WorkspacePermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /workspace policy"}}, nil
}

func (d dshPermissionDriver) CompleteWorkspaceMultiAgentSet(string, string, string, WorkspacePermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /workspace multiagent"}}, nil
}

func (d dshPermissionDriver) HandleConversationCommand(req ConversationPermissionCommandRequest) error {
	if len(req.Args) == 1 {
		return req.ShowConversationPermissionModeMenu(req.Message)
	}
	if len(req.Args) != 2 {
		return fmt.Errorf("usage: /session permissions [MODE|inherit]")
	}
	_, _, _, threadID, err := req.CurrentThread(req.Message)
	if err != nil {
		return err
	}
	resp, err := req.CompleteConversationPermissionModeSet(req.CommandActionFromMessage(req.Message, nil), req.SessionKey, threadID, strings.TrimSpace(req.Args[1]))
	if err != nil {
		return err
	}
	return req.ReplyCommandActionResponse(req.Message, resp)
}

func (d dshPermissionDriver) RenderConversationPermissionModeMenu(sessionKey string, deps ConversationPermissionRenderDeps) (map[string]any, error) {
	if deps.Permissions == nil || deps.Session == nil || deps.Permissions.Config() == nil {
		return nil, fmt.Errorf("app not configured")
	}
	sess := deps.Session(sessionKey)
	workspaceID := defaultWorkspaceIDFromConfig(deps.Permissions.Config())
	if sess != nil && strings.TrimSpace(sess.WorkspaceID) != "" {
		workspaceID = sess.WorkspaceID
	}
	ws := config.FindWorkspace(deps.Permissions.Config(), workspaceID)
	if sess == nil || strings.TrimSpace(sess.ActiveThreadID) == "" {
		return nil, fmt.Errorf("当前没有活动会话")
	}
	threadID := strings.TrimSpace(sess.ActiveThreadID)
	effective := effectiveDSHPermissionMode(sess, ws, deps.Permissions.Config().DSH)
	override := strings.TrimSpace(sess.ActiveClaudePermissionMode)
	bodyLines := []string{
		"配置当前 DSH 会话权限模式。",
		"",
		"session: `" + threadID + "`",
		"生效值: " + dshPermissionModeLabel(effective),
	}
	if override == "" {
		bodyLines = append(bodyLines, "当前覆盖: 跟随工作区")
	} else {
		bodyLines = append(bodyLines, "当前覆盖: "+dshPermissionModeLabel(override))
	}
	options := defaultDSHPermissionOptions()
	if deps.DSHPermissionOptions != nil {
		if fetched := deps.DSHPermissionOptions(); len(fetched) > 0 {
			options = fetched
		}
	}
	buttons := make([]feishu.Button, 0, len(options)+1)
	followType := "default"
	followLabel := "跟随工作区"
	if override == "" {
		followType = "primary"
		followLabel = "当前 · 跟随工作区"
	}
	buttons = append(buttons, feishu.Button{
		Text: followLabel,
		Type: followType,
		Value: cardactions.ThreadActionValue{
			Action:     "thread.permission_mode.set",
			SessionKey: sessionKey,
			ThreadID:   threadID,
		}.Map(),
	})
	for _, opt := range options {
		btnType := "default"
		label := firstNonEmpty(opt.Label, opt.Value)
		if opt.Value == override {
			btnType = "primary"
			label = "当前 · " + label
		}
		buttons = append(buttons, feishu.Button{
			Text: label,
			Type: btnType,
			Value: cardactions.ThreadActionValue{
				Action:     "thread.permission_mode.set",
				SessionKey: sessionKey,
				ThreadID:   threadID,
				Mode:       opt.Value,
			}.Map(),
		})
	}
	return appmenuutil.PageCard{
		Node: "thread.permission_mode.menu", SessionKey: sessionKey, Title: "配置会话权限", Color: "blue",
		Body: strings.Join(bodyLines, "\n"), Buttons: buttons,
	}.Render(), nil
}

func (d dshPermissionDriver) RenderConversationSandboxMenu(string, ConversationPermissionRenderDeps) (map[string]any, error) {
	return nil, fmt.Errorf("当前 backend 不支持 /thread sandbox")
}

func (d dshPermissionDriver) RenderConversationPolicyMenu(string, ConversationPermissionRenderDeps) (map[string]any, error) {
	return nil, fmt.Errorf("当前 backend 不支持 /thread policy")
}

func (d dshPermissionDriver) RenderConversationMultiAgentMenu(string, ConversationPermissionRenderDeps) (map[string]any, error) {
	return nil, fmt.Errorf("当前 backend 不支持 /thread multiagent")
}

func (d dshPermissionDriver) CompleteConversationPermissionModeSet(sessionKey, threadID, rawMode string, deps ConversationPermissionModeUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	_, err := deps.Settings.Set(sessionKey, threadID, rawMode, deps.MessageID, deps.Async)
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	card, err := deps.RenderPermissionMenu(sessionKey)
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "已更新 DSH 会话权限模式"},
		Card:  RawCard(card),
	}, nil
}

func (d dshPermissionDriver) CompleteConversationSandboxSet(string, string, string, ConversationPermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /thread sandbox"}}, nil
}

func (d dshPermissionDriver) CompleteConversationPolicySet(string, string, string, ConversationPermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /thread policy"}}, nil
}

func (d dshPermissionDriver) CompleteConversationMultiAgentSet(string, string, string, ConversationPermissionUpdateDeps) (*callback.CardActionTriggerResponse, error) {
	return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "当前 backend 不支持 /thread multiagent"}}, nil
}

func defaultDSHPermissionOptions() []domainworkspace.SettingOption {
	return []domainworkspace.SettingOption{
		{Value: "workspace-write", Label: "workspace-write"},
		{Value: "danger-full-access", Label: "danger-full-access"},
		{Value: "auto", Label: "auto"},
	}
}
