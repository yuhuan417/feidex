package workspacecmd

import (
	"context"
	"errors"
	appworkspace "feidex/internal/application/workspace"
	"feidex/internal/domain/conversation"
	"fmt"
	"strings"

	appbackend "feidex/internal/adapter/feishu/backend"
	"feidex/internal/config"
	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

// CommandWorkspace dispatches the /workspace command.
func (s *ConfigService) CommandWorkspace(msg *feishu.InboundMessage, args []string, mgmt *ManagementService) error {
	if len(args) == 0 {
		return s.ShowWorkspaceMenu(msg)
	}
	sessionKey := makeSessionKey(s.Deps, msg)
	if args[0] == "list" {
		return s.ShowWorkspaceMenu(msg)
	}
	if args[0] == "new" {
		if len(args) >= 2 && strings.EqualFold(strings.TrimSpace(args[1]), "worktree") {
			branchName, workspaceID, err := ParseWorktreeArgs(args)
			if err != nil {
				return err
			}
			return mgmt.BeginWorkspaceWorktree(msg, branchName, workspaceID)
		}
		return mgmt.BeginWorkspaceNew(msg)
	}
	if args[0] == "clone" {
		if len(args) == 1 {
			action := s.CommandActionFromMessage(msg, map[string]any{"session_key": sessionKey})
			resp, err := mgmt.CompleteWorkspaceClone(action, sessionKey)
			if err != nil {
				return err
			}
			return s.ReplyCommandActionResponse(msg, resp)
		}
		repoURL, workspaceID, parentDir, err := ParseCloneArgs(args)
		if err != nil {
			return err
		}
		if parentDir != "" {
			err = mgmt.CloneWorkspaceAndSwitchInSelectedParent(msg, repoURL, workspaceID, parentDir)
		} else {
			err = mgmt.CloneWorkspaceAndSwitch(msg, repoURL, workspaceID)
		}
		var existingDirErr *CloneExistingDirError
		if errors.As(err, &existingDirErr) {
			return mgmt.BeginWorkspaceNewWithPayload(msg, sessionKey, NewTakeoverPayloadWithNotice(existingDirErr.WorkspaceID, existingDirErr.TargetDir, NewTakeoverNotice(existingDirErr.TargetDir)))
		}
		var existingWorkspaceErr *CloneExistingWorkspaceError
		if errors.As(err, &existingWorkspaceErr) {
			return s.ReplyCommandActionResponse(msg, &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "info", Content: "目标目录已经由现有工作区接管，可直接切换"},
				Card:  rawCard(s.RenderCloneSwitchExistingCard(sessionKey, existingWorkspaceErr.WorkspaceID, existingWorkspaceErr.TargetDir)),
			})
		}
		return err
	}
	if args[0] == "delete" {
		workspaceID, force, err := appworkspace.ParseDeleteArgs(args[1:])
		if err != nil {
			return err
		}
		if workspaceID == "" {
			return s.ShowWorkspaceDeleteMenu(msg)
		}
		if force {
			return s.ShowWorkspaceForceDeleteConfirm(msg, workspaceID)
		}
		if err := s.DeleteWorkspace(sessionKey, workspaceID); err != nil {
			var blocked *DeletionBlockedError
			if errors.As(err, &blocked) && s.deps.Render.RenderDeleteBlockedCard != nil {
				_, replyErr := s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, s.deps.Render.RenderDeleteBlockedCard(sessionKey, workspaceID, blocked.Reason), false)
				return replyErr
			}
			return err
		}
		reply := "已删除工作区 " + workspaceID + "，仅移除配置，未删除目录"
		return s.Deps.OutboundCapability().ReplyText(context.Background(), msg.MessageID, reply, false)
	}
	if args[0] == "permissions" || args[0] == "sandbox" || args[0] == "policy" || args[0] == "multiagent" {
		return s.Deps.PermissionDriver().HandleWorkspaceCommand(appbackend.WorkspacePermissionCommandRequest{
			Message:    msg,
			Args:       args,
			SessionKey: sessionKey,
			CurrentWorkspace: func(msg *feishu.InboundMessage) (string, *conversation.Session, *config.Workspace) {
				return s.CurrentWorkspaceForMessage(msg)
			},
			ShowWorkspaceSandboxMenu: func(msg *feishu.InboundMessage) error {
				return s.ShowWorkspaceSandboxMenu(msg)
			},
			ShowWorkspacePolicyMenu: func(msg *feishu.InboundMessage) error {
				return s.ShowWorkspacePolicyMenu(msg)
			},
			ShowWorkspacePermissionModeMenu: func(msg *feishu.InboundMessage) error {
				card, err := s.Deps.SettingsRenderer.RenderWorkspacePermissionModeMenuCard(sessionKey)
				if err != nil {
					return err
				}
				_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
				return err
			},
			ShowWorkspaceMultiAgentMenu: func(msg *feishu.InboundMessage) error {
				return s.ShowWorkspaceMultiAgentMenu(msg)
			},
			CompleteWorkspaceSandboxSet: func(action *feishu.CardAction, sessionKey, workspaceID, sandboxMode string) (*callback.CardActionTriggerResponse, error) {
				return mgmt.CompleteWorkspaceSandboxSet(action, sessionKey, workspaceID, sandboxMode)
			},
			CompleteWorkspacePolicySet: func(action *feishu.CardAction, sessionKey, workspaceID, approvalPolicy string) (*callback.CardActionTriggerResponse, error) {
				return mgmt.CompleteWorkspacePolicySet(action, sessionKey, workspaceID, approvalPolicy)
			},
			CompleteWorkspacePermissionModeSet: func(action *feishu.CardAction, sessionKey, workspaceID, rawMode string) (*callback.CardActionTriggerResponse, error) {
				return mgmt.CompleteWorkspacePermissionModeSet(action, sessionKey, workspaceID, rawMode)
			},
			CompleteWorkspaceMultiAgentSet: func(action *feishu.CardAction, sessionKey, workspaceID, mode string) (*callback.CardActionTriggerResponse, error) {
				return mgmt.CompleteWorkspaceMultiAgentSet(action, sessionKey, workspaceID, mode)
			},
			ReplyCommandActionResponse: s.ReplyCommandActionResponse,
			CommandActionFromMessage:   s.CommandActionFromMessage,
		})
	}
	if args[0] == "choose" {
		return s.ShowWorkspaceChooseMenu(msg)
	}
	if len(args) >= 2 && args[0] == "use" {
		ws := config.FindWorkspace(s.Deps.Config(), args[1])
		if ws == nil {
			return fmt.Errorf("workspace %q not found", args[1])
		}
		sess := s.GetSession(sessionKey)
		if sess == nil {
			sess = &conversation.Session{Key: sessionKey, ChatID: msg.ChatID, ChatType: msg.ChatType, OwnerUserID: msg.UserID}
		}
		reply := "已切换工作区到 " + ws.ID
		out, err := s.Deps.Workflow.Switch(appworkspace.SwitchRequest{Session: sess, WorkspaceID: ws.ID}, false)
		if err != nil {
			return err
		}
		if out.BindingError != nil {
			// Log warning but don't fail
			reply += s.BackendWorkspaceSwitchBindingFailureNotice()
			return s.Deps.OutboundCapability().ReplyText(context.Background(), msg.MessageID, reply, false)
		}
		reply += s.BackendWorkspaceSwitchBindingNotice(out.Binding)
		return s.Deps.OutboundCapability().ReplyText(context.Background(), msg.MessageID, reply, false)
	}
	return fmt.Errorf("usage: %s", s.BackendWorkspaceCommandUsage())
}

// ShowWorkspaceMenu shows the workspace management menu.
func (s *ConfigService) ShowWorkspaceMenu(msg *feishu.InboundMessage) error {
	card := s.RenderMenuCard(makeSessionKey(s.Deps, msg))
	_, err := s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// ShowWorkspaceChooseMenu shows the workspace choose card with buttons.
func (s *ConfigService) ShowWorkspaceChooseMenu(msg *feishu.InboundMessage) error {
	card := s.RenderChooseMenuCard(makeSessionKey(s.Deps, msg))
	if card == nil {
		return s.ShowWorkspaceMenu(msg)
	}
	_, err := s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// CurrentWorkspaceForMessage returns the session key, session, and workspace for a message.
func (s *ConfigService) CurrentWorkspaceForMessage(msg *feishu.InboundMessage) (sessionKey string, sess *conversation.Session, ws *config.Workspace) {
	sessionKey = makeSessionKey(s.Deps, msg)
	sess = s.GetSession(sessionKey)
	workspaceID := selectedWorkspaceIDForMessage(s.Deps, msg, sess)
	return sessionKey, sess, config.FindWorkspace(s.Deps.Config(), workspaceID)
}

// ShowWorkspaceSandboxMenu shows the sandbox configuration menu.
func (s *ConfigService) ShowWorkspaceSandboxMenu(msg *feishu.InboundMessage) error {
	card, err := s.RenderSandboxMenuCard(makeSessionKey(s.Deps, msg))
	if err != nil {
		return err
	}
	_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// ShowWorkspacePolicyMenu shows the policy configuration menu.
func (s *ConfigService) ShowWorkspacePolicyMenu(msg *feishu.InboundMessage) error {
	card, err := s.RenderPolicyMenuCard(makeSessionKey(s.Deps, msg))
	if err != nil {
		return err
	}
	_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// ShowWorkspaceMultiAgentMenu shows the multi-agent mode configuration menu.
func (s *ConfigService) ShowWorkspaceMultiAgentMenu(msg *feishu.InboundMessage) error {
	card, err := s.RenderMultiAgentMenuCard(makeSessionKey(s.Deps, msg))
	if err != nil {
		return err
	}
	_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// ShowWorkspaceDeleteMenu shows the workspace delete menu.
func (s *ConfigService) ShowWorkspaceDeleteMenu(msg *feishu.InboundMessage) error {
	card, err := s.RenderDeleteMenuCard(makeSessionKey(s.Deps, msg))
	if err != nil {
		return err
	}
	_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, card, false)
	return err
}

// ShowWorkspaceForceDeleteConfirm returns the explicit force-delete
// confirmation card. The slash command never deletes directly: the user must
// confirm on the card that lists every binding/session that will be detached.
func (s *ConfigService) ShowWorkspaceForceDeleteConfirm(msg *feishu.InboundMessage, workspaceID string) error {
	sessionKey := makeSessionKey(s.Deps, msg)
	impact, err := s.Deps.Workflow.DeletionImpact(workspaceID)
	if err != nil {
		return err
	}
	if s.deps.Render.RenderDeleteForceConfirmCard == nil {
		return fmt.Errorf("强制删除确认卡片不可用")
	}
	_, err = s.Deps.OutboundCapability().ReplyCard(context.Background(), msg.MessageID, s.deps.Render.RenderDeleteForceConfirmCard(sessionKey, impact), false)
	return err
}

// ValidateWorkspaceDeletion validates that a workspace can be deleted.
func (s *ConfigService) ValidateWorkspaceDeletion(sessionKey, workspaceID string) error {
	return s.Deps.Workflow.ValidateDeletion(sessionKey, workspaceID)
}

// DeleteWorkspace commits reference cleanup and configuration deletion before
// runtime cleanup or success cards can be published.
func (s *ConfigService) DeleteWorkspace(sessionKey, workspaceID string) error {
	return s.Deps.Workflow.Delete(sessionKey, workspaceID)
}

// CompleteWorkspaceDeleteMenu handles the workspace delete menu action.
func (s *ConfigService) CompleteWorkspaceDeleteMenu(sessionKey string) (*callback.CardActionTriggerResponse, error) {
	card, err := s.RenderDeleteMenuCard(sessionKey)
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "请选择要删除的工作区"},
		Card:  rawCard(card),
	}, nil
}

// CompleteWorkspaceDeletePrompt handles the workspace delete prompt action.
func (s *ConfigService) CompleteWorkspaceDeletePrompt(action *feishu.CardAction, sessionKey, workspaceID string) (*callback.CardActionTriggerResponse, error) {
	return s.WorkspaceDeleteActions().CompleteWorkspaceDeletePrompt(action, sessionKey, workspaceID)
}

// CompleteWorkspaceDeleteConfirm handles the workspace delete confirm action.
func (s *ConfigService) CompleteWorkspaceDeleteConfirm(sessionKey, workspaceID string) (*callback.CardActionTriggerResponse, error) {
	return s.WorkspaceDeleteActions().CompleteWorkspaceDeleteConfirm(sessionKey, workspaceID)
}

// CompleteWorkspaceDeleteForcePrompt handles the force-delete prompt action.
func (s *ConfigService) CompleteWorkspaceDeleteForcePrompt(sessionKey, workspaceID string) (*callback.CardActionTriggerResponse, error) {
	return s.WorkspaceDeleteActions().CompleteWorkspaceDeleteForcePrompt(sessionKey, workspaceID)
}

// CompleteWorkspaceDeleteForceConfirm handles the force-delete confirm action.
func (s *ConfigService) CompleteWorkspaceDeleteForceConfirm(sessionKey, workspaceID string) (*callback.CardActionTriggerResponse, error) {
	return s.WorkspaceDeleteActions().CompleteWorkspaceDeleteForceConfirm(sessionKey, workspaceID)
}

// CompleteMenuWorkspace handles the menu.workspace action.
func (s *ConfigService) CompleteMenuWorkspace(action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	return completeMenuWorkspaceImpl(s, action, sessionKey)
}

func completeMenuWorkspaceImpl(s *ConfigService, action *feishu.CardAction, sessionKey string) (*callback.CardActionTriggerResponse, error) {
	resp, err := s.CompleteMenuCommand(action, sessionKey, "/workspace", "menu.root")
	if err != nil {
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
	}
	if resp != nil {
		return resp, nil
	}
	card := s.RenderMenuCard(sessionKey)
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "info", Content: "已执行 /workspace"},
		Card:  rawCard(card),
	}, nil
}
