package workspace

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	"feidex/internal/domain/routing"
	domain "feidex/internal/domain/workspace"
	"feidex/internal/textutil"
)

// ViewSource is one detached revision of the current frontend's workspace scope.
type ViewSource struct {
	Backend              string
	ClaudePermissionMode string
	ClaudeBypassEnabled  bool
	DSHPermissionMode    string
	DSHPermissionOptions []domain.SettingOption
	AGYPermissionMode    string
	Session              *conversation.Session
	Selection            *conversation.Session
	Binding              *routing.AgentBinding
	Profile              *routing.BotProfile
	Group                bool
	Workspaces           []domain.Workspace
	ConfigDirectory      string
}

type ViewRepository interface {
	WorkspaceViewSource(identity.FrontendID, string) ViewSource
}

type View struct {
	Backend              string
	ClaudePermissionMode string
	ClaudeBypassEnabled  bool
	DSHPermissionMode    string
	DSHPermissionOptions []domain.SettingOption
	AGYPermissionMode    string
	CurrentID            string
	Current              *domain.Workspace
	SettingsWorkspace    *domain.Workspace
	Workspaces           []domain.Workspace
	DeletableWorkspaces  []domain.Workspace
	Group                bool
	Unbound              bool
	PendingCount         int
	PendingPreview       string
	ConfigActions        []string
	CloneRoot            string
	CloneParent          string
}

type ViewService struct {
	Frontend   identity.FrontendID
	Repository ViewRepository
}

func (s ViewService) Snapshot(key string) View {
	if s.Repository == nil {
		return View{}
	}
	source := s.Repository.WorkspaceViewSource(s.Frontend, key)
	view := View{Backend: source.Backend, ClaudePermissionMode: source.ClaudePermissionMode, ClaudeBypassEnabled: source.ClaudeBypassEnabled, DSHPermissionMode: source.DSHPermissionMode, DSHPermissionOptions: append([]domain.SettingOption(nil), source.DSHPermissionOptions...), AGYPermissionMode: source.AGYPermissionMode, Workspaces: SortByName(source.Workspaces), Group: source.Group, CloneRoot: "/", CloneParent: source.ConfigDirectory}
	view.ConfigActions = WorkspaceConfigActions(view.Backend)
	if view.CloneParent == "" {
		view.CloneParent = "."
	}
	if source.Group {
		if source.Binding != nil {
			view.CurrentID = strings.TrimSpace(source.Binding.WorkspaceID)
			view.PendingCount = len(source.Binding.PendingMessages)
			pending := source.Binding.PendingMessage
			if view.PendingCount > 0 {
				pending = source.Binding.PendingMessages[0]
			}
			view.PendingPreview = PendingPreview(pending)
		}
		view.Unbound = view.CurrentID == ""
	} else {
		view.CurrentID = selectedWorkspace(source)
	}
	for _, ws := range view.Workspaces {
		if ws.ID == view.CurrentID {
			value := ws
			view.Current = &value
		}
		if !view.Group && strings.TrimSpace(ws.ID) != "" && ws.ID != view.CurrentID {
			view.DeletableWorkspaces = append(view.DeletableWorkspaces, ws)
		}
	}
	view.SettingsWorkspace = view.Current
	if view.SettingsWorkspace == nil && view.Group {
		// Legacy machine-default selectors can be opened before group onboarding.
		// Group-scoped setting commands still use the binding override workflow.
		id := selectedWorkspace(source)
		for _, ws := range view.Workspaces {
			if ws.ID == id {
				value := ws
				view.SettingsWorkspace = &value
				break
			}
		}
	}
	if view.Current != nil && strings.TrimSpace(view.Current.Cwd) != "" {
		view.CloneParent = filepath.Dir(strings.TrimSpace(view.Current.Cwd))
	}
	return view
}

func selectedWorkspace(source ViewSource) string {
	if source.Selection != nil && strings.TrimSpace(source.Selection.WorkspaceID) != "" {
		return strings.TrimSpace(source.Selection.WorkspaceID)
	}
	if source.Session != nil && source.Session.ChatType != "" && !strings.EqualFold(source.Session.ChatType, "group") && source.Profile != nil && strings.TrimSpace(source.Profile.WorkspaceID) != "" {
		return strings.TrimSpace(source.Profile.WorkspaceID)
	}
	if source.Session != nil && strings.TrimSpace(source.Session.WorkspaceID) != "" {
		return strings.TrimSpace(source.Session.WorkspaceID)
	}
	if len(source.Workspaces) > 0 {
		return source.Workspaces[0].ID
	}
	return "default"
}

func PendingPreview(pending *routing.AgentBindingPendingMessage) string {
	if pending == nil {
		return ""
	}
	preview := textutil.Truncate(strings.TrimSpace(pending.Text), 80)
	if preview == "" && len(pending.Attachments) > 0 {
		preview = fmt.Sprintf("%d 个附件", len(pending.Attachments))
	}
	if preview == "" {
		preview = strings.TrimSpace(pending.MessageID)
	}
	return preview
}

func WorkspaceConfigActions(kind string) []string {
	if kind == "claude" || kind == "dsh" || kind == "agy" {
		return []string{"workspace.permission_mode.menu"}
	}
	return []string{"workspace.sandbox.menu", "workspace.policy.menu", "workspace.multiagent.menu"}
}

func (v View) DeleteTarget(id string) (*domain.Workspace, error) {
	if v.Group {
		return nil, fmt.Errorf("群聊不能移除本机 workspace 配置；请使用 /workspace unbind")
	}
	id = strings.TrimSpace(id)
	for _, ws := range v.Workspaces {
		if ws.ID == id {
			value := ws
			return &value, nil
		}
	}
	return nil, fmt.Errorf("workspace %q 不存在", id)
}

// SortByName returns workspaces ordered by display name (Name, falling back to
// ID), case-insensitively, with ID as the deterministic tie-breaker. Every
// workspace list selector uses this order so users can find an entry by name.
func SortByName(workspaces []domain.Workspace) []domain.Workspace {
	result := append([]domain.Workspace(nil), workspaces...)
	sort.SliceStable(result, func(i, j int) bool {
		return compareWorkspaceByName(result[i], result[j]) < 0
	})
	return result
}

func compareWorkspaceByName(a, b domain.Workspace) int {
	aID, bID := strings.TrimSpace(a.ID), strings.TrimSpace(b.ID)
	aName, bName := strings.TrimSpace(a.Name), strings.TrimSpace(b.Name)
	if aName == "" {
		aName = aID
	}
	if bName == "" {
		bName = bID
	}
	if c := strings.Compare(strings.ToLower(aName), strings.ToLower(bName)); c != 0 {
		return c
	}
	if c := strings.Compare(strings.ToLower(aID), strings.ToLower(bID)); c != 0 {
		return c
	}
	return strings.Compare(aID, bID)
}
