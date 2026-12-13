package workspace

import (
	"context"
	"errors"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	"feidex/internal/domain/routing"
	"fmt"
	"strings"
)

const removedBotUnbindMaxAttempts = 5

type GroupRepository interface {
	Session(string) *conversation.Session
}

// GroupBindingRepository exposes the current frontend's persisted group
// bindings. It is separate from GroupRepository so the existing session-only
// implementations (and test fakes) keep their contract.
type GroupBindingRepository interface {
	AgentBindingsForChat(string, string) []*routing.AgentBinding
}

type GroupService struct {
	Frontend   identity.FrontendID
	Repository GroupRepository
	Bindings   GroupBindingRepository
	Creation   *CreationService
	Planning   *PlanningService
	Effects    EffectService
}

func (s GroupService) Request(binding *routing.AgentBinding) (SwitchRequest, error) {
	if binding == nil {
		return SwitchRequest{}, fmt.Errorf("binding is required")
	}
	key := identity.CanonicalSessionKey(string(s.Frontend), "feishu:chat:"+binding.ChatID)
	return SwitchRequest{Session: s.Repository.Session(key), Binding: binding}, nil
}
func (s GroupService) Select(binding *routing.AgentBinding, id string) (*routing.AgentBinding, error) {
	req, err := s.Request(binding)
	if err != nil {
		return nil, err
	}
	req.WorkspaceID = id
	effects, err := s.Creation.Lifecycle.Switch(req)
	if err == nil {
		s.Effects.Apply(effects)
	}
	return effects.Binding, err
}
func (s GroupService) Unbind(key string, binding *routing.AgentBinding) error {
	effects, err := s.Creation.Lifecycle.Switch(SwitchRequest{Session: s.Repository.Session(key), Binding: binding, Unbind: true})
	if err == nil {
		s.Effects.Apply(effects)
	}
	return err
}

// UnbindRemovedBot drops the current Bot's workspace association with a group
// chat it was just removed from. This is not a user-initiated unbind: the bot
// can no longer receive input in that chat, so waiting for an idle boundary
// would leave the binding stale forever. It only clears the workspace
// association; local workspace definitions and directories are untouched.
func (s GroupService) UnbindRemovedBot(chatID string) error {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" || s.Bindings == nil {
		return nil
	}
	key := identity.CanonicalSessionKey(string(s.Frontend), "feishu:chat:"+chatID)
	var lastErr error
	for attempt := 0; attempt < removedBotUnbindMaxAttempts; attempt++ {
		var binding *routing.AgentBinding
		for _, candidate := range s.Bindings.AgentBindingsForChat("group", chatID) {
			if candidate != nil {
				binding = candidate
				break
			}
		}
		if binding == nil || (strings.TrimSpace(binding.WorkspaceID) == "" && len(binding.PendingMessages) == 0 && binding.PendingMessage == nil) {
			return nil
		}
		effects, err := s.Creation.Lifecycle.UnbindRemovedBotGroup(s.Repository.Session(key), binding)
		if err == nil {
			s.Effects.Apply(effects)
			return nil
		}
		if !errors.Is(err, ErrStateConflict) {
			return err
		}
		lastErr = err
	}
	return lastErr
}
func (s GroupService) New(binding *routing.AgentBinding, id, name, cwd string) (CreationResult, error) {
	req, err := s.Request(binding)
	if err != nil {
		return CreationResult{}, err
	}
	result, err := s.Creation.CreateAndSwitch(req, id, name, cwd)
	if err == nil {
		s.Effects.Apply(result.Effects)
	}
	return result, err
}
func (s GroupService) Clone(ctx context.Context, binding *routing.AgentBinding, args []string) (CreationResult, error) {
	req, err := s.Request(binding)
	if err != nil {
		return CreationResult{}, err
	}
	repo, id, parent, err := ParseCloneArgs(append([]string{"clone"}, args...))
	if err != nil {
		return CreationResult{}, err
	}
	if strings.TrimSpace(parent) == "" {
		parent = s.Planning.DefaultWorkspaceCloneParent(s.Planning.WorkspaceByID(binding.WorkspaceID))
	}
	plan, err := s.Planning.PrepareWorkspaceClone(repo, id, s.Creation.Filesystem.ResolvePath(parent))
	if err != nil {
		return CreationResult{}, err
	}
	result, err := s.Creation.Clone(ctx, req, repo, plan, nil)
	if err == nil {
		s.Effects.Apply(result.Effects)
	}
	return result, err
}
