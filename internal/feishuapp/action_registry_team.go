package feishuapp

import (
	"context"
	"strconv"
	"strings"

	domainteam "feidex/internal/domain/team"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

type TeamCardActionInputs struct {
	Team        *TeamService
	Lifecycle   *frontendruntime.FrontendRuntime
	AsyncRunner func(func())
	Context     func() context.Context
}

func teamCardActionHandlers(inputs TeamCardActionInputs) map[string]cardActionPortHandler {
	runAsyncOp := func(action *feishu.CardAction, toastText string, op func(ctx context.Context, sessionKey, chatID string) error) (*callback.CardActionTriggerResponse, error) {
		sessionKey := actionSessionKey(action)
		if inputs.Team == nil || inputs.Team.Hub() == nil {
			return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "团队服务未就绪"}}, nil
		}
		_, chatID := sessionChatInfo(inputs.Team.state, sessionKey)
		if strings.TrimSpace(chatID) == "" {
			chatID = strings.TrimSpace(action.ChatID)
		}
		ctx := context.Background()
		if inputs.Context != nil && inputs.Context() != nil {
			ctx = inputs.Context()
		}
		if err := op(ctx, sessionKey, chatID); err != nil {
			return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: err.Error()}}, nil
		}
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "success", Content: toastText},
			Card:  rawCard(inputs.Team.RenderPageCard(sessionKey)),
		}, nil
	}

	return map[string]cardActionPortHandler{
		"menu.team": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			sessionKey := actionSessionKey(action)
			if inputs.Team == nil {
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "团队服务未就绪"}}, nil
			}
			return &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "info", Content: "已打开团队协作"},
				Card:  rawCard(inputs.Team.RenderPageCard(sessionKey)),
			}, nil
		},
		"team.start.select_lead": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "已选择 Lead", func(_ context.Context, sessionKey, _ string) error {
				id := strings.TrimSpace(actionStringValue(action, "frontend_id"))
				draft := inputs.Team.draftFor(sessionKey)
				draft.LeadID = id
				delete(draft.Workers, id)
				return nil
			})
		},
		"team.start.toggle_worker": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "已更新 Worker 选择", func(_ context.Context, sessionKey, _ string) error {
				id := strings.TrimSpace(actionStringValue(action, "frontend_id"))
				draft := inputs.Team.draftFor(sessionKey)
				if draft.Workers[id] {
					delete(draft.Workers, id)
				} else if id != draft.LeadID {
					draft.Workers[id] = true
				}
				return nil
			})
		},
		"team.start.confirm": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "团队已组建", func(ctx context.Context, sessionKey, chatID string) error {
				leadID := strings.TrimSpace(actionStringValue(action, "lead_id"))
				rawWorkers := strings.TrimSpace(actionStringValue(action, "worker_ids"))
				var workerIDs []string
				for _, part := range strings.Split(rawWorkers, ",") {
					if trimmed := strings.TrimSpace(part); trimmed != "" {
						workerIDs = append(workerIDs, trimmed)
					}
				}
				if _, err := inputs.Team.Hub().Service.StartTeamByFrontendIDs(ctx, chatID, leadID, workerIDs); err != nil {
					return err
				}
				inputs.Team.clearDraft(sessionKey)
				return nil
			})
		},
		"team.pause": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "团队已暂停", func(_ context.Context, _, chatID string) error {
				_, err := inputs.Team.Hub().Service.Pause(chatID)
				return err
			})
		},
		"team.resume": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "团队已恢复", func(ctx context.Context, _, chatID string) error {
				_, err := inputs.Team.Hub().Service.Resume(ctx, chatID)
				return err
			})
		},
		"team.disband": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			sessionKey := actionSessionKey(action)
			if inputs.Team == nil || inputs.Team.Hub() == nil {
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "团队服务未就绪"}}, nil
			}
			_, chatID := sessionChatInfo(inputs.Team.state, sessionKey)
			if strings.TrimSpace(chatID) == "" {
				chatID = strings.TrimSpace(action.ChatID)
			}
			if inputs.Lifecycle != nil && strings.TrimSpace(action.MessageID) != "" {
				inputs.Lifecycle.Run(func() {
					ctx := context.Background()
					if inputs.Context != nil && inputs.Context() != nil {
						ctx = inputs.Context()
					}
					_, _ = inputs.Team.Hub().Service.Disband(ctx, chatID)
					if inputs.Team.feishu != nil {
						_ = inputs.Team.feishu.PatchCard(ctx, action.MessageID, inputs.Team.RenderPageCard(sessionKey))
					}
				}, inputs.AsyncRunner)
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "info", Content: "正在解散团队..."}}, nil
			}
			return runAsyncOp(action, "团队已解散", func(ctx context.Context, _, chatID string) error {
				_, err := inputs.Team.Hub().Service.Disband(ctx, chatID)
				return err
			})
		},
		"team.approval.set": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "已更新审批策略", func(_ context.Context, _, chatID string) error {
				policy, err := domainteam.ParseApprovalPolicy(actionStringValue(action, "policy"))
				if err != nil {
					return err
				}
				_, err = inputs.Team.Hub().Service.SetApprovalPolicy(chatID, policy)
				return err
			})
		},
		"team.rounds.set": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "已更新默认轮次", func(_ context.Context, _, chatID string) error {
				n, err := strconv.Atoi(strings.TrimSpace(actionStringValue(action, "rounds")))
				if err != nil {
					return err
				}
				_, err = inputs.Team.Hub().Service.SetMaxRounds(chatID, n)
				return err
			})
		},
		"team.task.extend": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			return runAsyncOp(action, "已追加轮次", func(_ context.Context, _, chatID string) error {
				taskID := strings.TrimSpace(actionStringValue(action, "task_id"))
				delta, err := strconv.Atoi(strings.TrimSpace(actionStringValue(action, "delta")))
				if err != nil || delta <= 0 {
					delta = 2
				}
				_, err = inputs.Team.Hub().Service.ExtendTaskRounds(chatID, taskID, delta)
				return err
			})
		},
		"team.task.cancel": func(action *feishu.CardAction) (*callback.CardActionTriggerResponse, error) {
			sessionKey := actionSessionKey(action)
			if inputs.Team == nil || inputs.Team.Hub() == nil {
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "warning", Content: "团队服务未就绪"}}, nil
			}
			_, chatID := sessionChatInfo(inputs.Team.state, sessionKey)
			if strings.TrimSpace(chatID) == "" {
				chatID = strings.TrimSpace(action.ChatID)
			}
			taskID := strings.TrimSpace(actionStringValue(action, "task_id"))
			if inputs.Lifecycle != nil && strings.TrimSpace(action.MessageID) != "" {
				inputs.Lifecycle.Run(func() {
					ctx := context.Background()
					if inputs.Context != nil && inputs.Context() != nil {
						ctx = inputs.Context()
					}
					_, _ = inputs.Team.Hub().Service.Cancel(ctx, chatID, inputs.Team.frontendID, taskID, "cancelled from card")
					if inputs.Team.feishu != nil {
						_ = inputs.Team.feishu.PatchCard(ctx, action.MessageID, inputs.Team.RenderPageCard(sessionKey))
					}
				}, inputs.AsyncRunner)
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "info", Content: "正在取消任务..."}}, nil
			}
			return runAsyncOp(action, "已取消任务", func(ctx context.Context, _, chatID string) error {
				_, err := inputs.Team.Hub().Service.Cancel(ctx, chatID, inputs.Team.frontendID, taskID, "cancelled from card")
				return err
			})
		},
	}
}
