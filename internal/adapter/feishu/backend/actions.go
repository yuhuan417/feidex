package backend

import (
	"context"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"fmt"
	"strings"

	"feidex/internal/feishu"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

type CompactRunner interface {
	StartThreadCompaction(sessionKey string) (*conversation.Session, error)
}

type ActionCommandDeps struct {
	CommandMessageFromAction   func(action *feishu.CardAction, sessionKey, rawCommand string) *feishu.InboundMessage
	CompleteMenuCommand        func(action *feishu.CardAction, sessionKey, rawCommand, parentAction string) (*callback.CardActionTriggerResponse, error)
	CompleteAsyncCommandAction func(
		action *feishu.CardAction,
		sessionKey, rawCommand, fallbackAction, toastText string,
		preparingCard map[string]any,
		successCardFromText func(sessionKey, text string) map[string]any,
		failureCard func(sessionKey, errText string) map[string]any,
		patchWarnMsg string,
	) (*callback.CardActionTriggerResponse, error)
}

type ActionRenderDeps struct {
	RenderInterruptPreparingCard func(sessionKey, parentAction string) map[string]any
	RenderInterruptResultCard    func(sessionKey, parentAction, text string) map[string]any
	RenderInterruptFailedCard    func(sessionKey, parentAction, targetTurnID, errText string) map[string]any
}

type ActionExecutionDeps struct {
	EnqueueSubmission         func(msg *feishu.InboundMessage) error
	EnqueuePassthroughCommand func(msg *feishu.InboundMessage, rawCommand string) error
	ReplyText                 func(ctx context.Context, msgID, text string, inThread bool) error
	ReplyInThreadEnabled      func(chatType string) bool
}

type ActionDeps struct {
	Backend    func() string
	SessionKey func(*feishu.InboundMessage) string
	Commands   ActionCommandDeps
	Render     ActionRenderDeps
	Execution  ActionExecutionDeps
}

type ActionService struct {
	deps ActionDeps
}

func NewActionService(deps ActionDeps) ActionService {
	return ActionService{deps: deps}
}

func (s ActionService) RunMenuCompactAction(action *feishu.CardAction, sessionKey string, runner CompactRunner) error {
	if s.deps.Backend == nil {
		return nil
	}
	switch s.deps.Backend() {
	case domainbackend.BackendClaude:
		if s.deps.Commands.CommandMessageFromAction == nil || s.deps.Execution.EnqueueSubmission == nil {
			return fmt.Errorf("backend compact action not configured")
		}
		msg := s.deps.Commands.CommandMessageFromAction(action, sessionKey, "/compact")
		return s.deps.Execution.EnqueueSubmission(msg)
	case domainbackend.BackendCodex, domainbackend.BackendDSH, domainbackend.BackendAGY:
		if runner == nil {
			return fmt.Errorf("compact runner not configured")
		}
		_, err := runner.StartThreadCompaction(sessionKey)
		return err
	default:
		return unsupportedBackendError(s.deps.Backend())
	}
}

func (s ActionService) HandleCompactCommand(msg *feishu.InboundMessage, runner CompactRunner) error {
	if s.deps.Backend == nil || msg == nil {
		return nil
	}
	switch s.deps.Backend() {
	case domainbackend.BackendClaude:
		if s.deps.Execution.EnqueuePassthroughCommand == nil {
			return fmt.Errorf("passthrough command handler not configured")
		}
		return s.deps.Execution.EnqueuePassthroughCommand(msg, "/compact")
	case domainbackend.BackendCodex, domainbackend.BackendDSH, domainbackend.BackendAGY:
		if runner == nil {
			return fmt.Errorf("compact runner not configured")
		}
		sessionKey := strings.TrimSpace(s.deps.SessionKey(msg))
		if _, err := runner.StartThreadCompaction(sessionKey); err != nil {
			return err
		}
		if s.deps.Execution.ReplyText == nil || s.deps.Execution.ReplyInThreadEnabled == nil {
			return nil
		}
		reply := "已请求压缩当前线程上下文。"
		if s.deps.Backend() == domainbackend.BackendDSH || s.deps.Backend() == domainbackend.BackendAGY {
			reply = "已请求压缩当前会话上下文。"
		}
		return s.deps.Execution.ReplyText(context.Background(), msg.MessageID, reply, s.deps.Execution.ReplyInThreadEnabled(msg.ChatType))
	default:
		return unsupportedBackendError(s.deps.Backend())
	}
}

func (s ActionService) CompleteMenuInterrupt(action *feishu.CardAction, sessionKey, targetTurnID string) (*callback.CardActionTriggerResponse, error) {
	parentAction := actionStringValue(action, "parent_action")
	switch s.deps.Backend() {
	case domainbackend.BackendClaude, domainbackend.BackendDSH, domainbackend.BackendAGY:
		if s.deps.Commands.CompleteAsyncCommandAction == nil || s.deps.Render.RenderInterruptPreparingCard == nil || s.deps.Render.RenderInterruptResultCard == nil || s.deps.Render.RenderInterruptFailedCard == nil {
			return nil, fmt.Errorf("interrupt action not configured")
		}
		return s.deps.Commands.CompleteAsyncCommandAction(
			action,
			sessionKey,
			"/stop",
			parentAction,
			"正在请求中断当前任务",
			s.deps.Render.RenderInterruptPreparingCard(sessionKey, parentAction),
			func(sessionKey, text string) map[string]any {
				return s.deps.Render.RenderInterruptResultCard(sessionKey, parentAction, text)
			},
			func(sessionKey, errText string) map[string]any {
				return s.deps.Render.RenderInterruptFailedCard(sessionKey, parentAction, targetTurnID, errText)
			},
			"interrupt patch failed",
		)
	case domainbackend.BackendCodex:
		if s.deps.Commands.CompleteMenuCommand == nil {
			return nil, fmt.Errorf("interrupt action not configured")
		}
		return s.deps.Commands.CompleteMenuCommand(action, sessionKey, "/stop", parentAction)
	default:
		return unsupportedBackendActionResponse(s.deps.Backend()), nil
	}
}

func (s ActionService) CompleteAsyncCommandAction(
	action *feishu.CardAction,
	sessionKey, rawCommand, fallbackAction, toastText string,
	preparingCard map[string]any,
	successCardFromText func(sessionKey, text string) map[string]any,
	failureCard func(sessionKey, errText string) map[string]any,
	patchWarnMsg string,
) (*callback.CardActionTriggerResponse, error) {
	if s.deps.Commands.CompleteAsyncCommandAction == nil {
		return nil, fmt.Errorf("async command action not configured")
	}
	return s.deps.Commands.CompleteAsyncCommandAction(
		action,
		sessionKey,
		rawCommand,
		fallbackAction,
		toastText,
		preparingCard,
		successCardFromText,
		failureCard,
		patchWarnMsg,
	)
}

func actionStringValue(action *feishu.CardAction, key string) string {
	if action == nil {
		return ""
	}
	value, _ := action.ActionValue[key].(string)
	return strings.TrimSpace(value)
}
