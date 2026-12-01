package feishuapp

import (
	"context"
	codexadapter "feidex/internal/adapter/backend/codex"
	"feidex/internal/adapter/feishu/goalcmd"
	feishuoutbound "feidex/internal/adapter/feishu/outbound"
	"feidex/internal/adapter/feishu/planmode"
	"feidex/internal/application"
	"feidex/internal/application/announcement"
	"feidex/internal/application/backendops"
	goalapp "feidex/internal/application/goal"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/identity"
	"feidex/internal/dshrpc"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"
	"fmt"
	"strings"
	"time"
)

type goalOutbound struct {
	frontend identity.FrontendID
	runner   frontendruntime.EffectRunner
}

func (o goalOutbound) ReplyCard(ctx context.Context, messageID string, card map[string]any, inThread bool) (string, error) {
	return o.runner.RunSendCard(ctx, application.SendCard{
		Frontend: o.frontend, ReplyMessageID: messageID,
		View: feishuoutbound.Card(card), InThread: inThread,
	})
}

func (o goalOutbound) ReplyText(ctx context.Context, messageID, text string, inThread bool) error {
	return o.runner.Run(ctx, []application.Effect{application.SendMessage{
		Frontend: o.frontend, ReplyMessageID: messageID, Text: text, InThread: inThread,
	}})
}

func (o goalOutbound) SendCard(ctx context.Context, chatID string, card map[string]any) (string, error) {
	return o.runner.RunSendCard(ctx, application.SendCard{
		Frontend: o.frontend, Chat: identity.ChatRef{ID: chatID}, View: feishuoutbound.Card(card),
	})
}

func GoalCommandOutbound(frontend identity.FrontendID, runner frontendruntime.EffectRunner) goalcmd.Outbound {
	return goalOutbound{frontend: frontend, runner: runner}
}

func GoalContinuationPresenter(outbound goalcmd.Outbound) goalapp.AnchorPresenter {
	return goalAnchorPresenter{outbound: outbound}
}

func GoalContinuationLiveThreads(tracker *frontendruntime.LiveThreads, state planmode.SessionStateProvider, announcement announcement.Query, refreshes *frontendruntime.CoalescedRefresh) goalapp.LiveThreads {
	return liveThreadMarker{tracker: tracker, state: state, announcement: announcement, refreshes: refreshes}
}

func commandGoalRaw(goalcommands *goalcmd.Service, msg *feishu.InboundMessage, raw string, args []string) error {
	return goalcommands.CommandGoal(msg, raw, args)
}

func goalTrackerForApp(tracker *goalapp.Tracker) *goalapp.Tracker {
	return tracker
}

func actionReplyInThreadForSession(session func(string) *conversation.Session, sessionKey string, enabled bool) bool {
	return enabled && strings.TrimSpace(sessionKey) != "" && session != nil && session(sessionKey) != nil
}

func RequireCodexGoalGateway(client CodexClient) (goalapp.Gateway, error) {
	if client == nil {
		return nil, fmt.Errorf("codex client not initialized")
	}
	return codexadapter.Gateway{Client: client}, nil
}

func RequireGoalGateway(backend string, codex CodexClient, dsh DSHCore, agy ...AGYCore) (goalapp.Gateway, error) {
	switch domainbackend.NormalizeBackend(backend) {
	case domainbackend.BackendDSH:
		if dsh == nil {
			return nil, fmt.Errorf("DSH runtime not initialized")
		}
		return dshGoalGateway{core: dsh}, nil
	case domainbackend.BackendAGY:
		var agyCore AGYCore
		if len(agy) > 0 {
			agyCore = agy[0]
		}
		if agyCore == nil {
			return nil, fmt.Errorf("AGY runtime not initialized")
		}
		return agyGoalGateway{core: agyCore}, nil
	}
	return RequireCodexGoalGateway(codex)
}

type agyGoalGateway struct{ core AGYCore }

func (g agyGoalGateway) GetGoal(_ context.Context, _ string) (backendops.GoalLookup, error) {
	return backendops.GoalLookup{}, nil
}

func (g agyGoalGateway) SetGoal(ctx context.Context, update backendops.GoalUpdate) (backendops.GoalResult, error) {
	objective := ""
	if update.Objective != nil {
		objective = strings.TrimSpace(*update.Objective)
	}
	if objective == "" {
		return backendops.GoalResult{}, fmt.Errorf("AGY 仅支持通过 `/goal <目标描述>` 启动新目标任务")
	}
	if err := g.core.StartGoal(ctx, "", update.ThreadID, fmt.Sprintf("agy-goal-%d", time.Now().UnixNano()), objective); err != nil {
		return backendops.GoalResult{}, err
	}
	now := time.Now().Unix()
	return backendops.GoalResult{
		Goal: conversation.ThreadGoal{
			ThreadID:  strings.TrimSpace(update.ThreadID),
			Objective: objective,
			Status:    conversation.ThreadGoalStatusActive,
			CreatedAt: now,
			UpdatedAt: now,
		},
	}, nil
}

func (g agyGoalGateway) ClearGoal(_ context.Context, _ string) (backendops.GoalCleared, error) {
	return backendops.GoalCleared{}, fmt.Errorf("AGY 暂不支持清除或暂停已启动的 `/goal`，如需终止请使用 `/stop`")
}

type dshGoalGateway struct{ core DSHCore }

func (g dshGoalGateway) GetGoal(ctx context.Context, threadID string) (backendops.GoalLookup, error) {
	rec, err := g.core.GoalGet(ctx, threadID)
	if err != nil {
		return backendops.GoalLookup{}, err
	}
	if rec == nil {
		return backendops.GoalLookup{}, nil
	}
	converted := dshGoalViewToThreadGoal(threadID, *rec)
	return backendops.GoalLookup{Goal: &converted}, nil
}

func (g dshGoalGateway) SetGoal(ctx context.Context, update backendops.GoalUpdate) (backendops.GoalResult, error) {
	existing, _ := g.core.GoalGet(ctx, update.ThreadID)
	objective := ""
	if update.Objective != nil {
		objective = strings.TrimSpace(*update.Objective)
	}
	var status conversation.ThreadGoalStatus
	if update.Status != nil {
		status = *update.Status
	}

	var (
		rec *dshrpc.GoalView
		err error
	)
	switch {
	case existing == nil && objective != "":
		rec, err = g.core.GoalCreate(ctx, update.ThreadID, objective, false)
	case existing != nil && objective != "" && objective != strings.TrimSpace(existing.Objective):
		rec, err = g.core.GoalEdit(ctx, update.ThreadID, objective)
	case existing != nil && status == conversation.ThreadGoalStatusPaused:
		rec, err = g.core.GoalPause(ctx, update.ThreadID)
	case existing != nil && status == conversation.ThreadGoalStatusActive:
		rec, err = g.core.GoalResume(ctx, update.ThreadID)
	case existing != nil:
		rec = existing
	default:
		return backendops.GoalResult{}, fmt.Errorf("goal objective is required")
	}
	if err != nil {
		return backendops.GoalResult{}, err
	}
	if rec == nil {
		return backendops.GoalResult{}, fmt.Errorf("DSH goal response missing goal")
	}
	return backendops.GoalResult{Goal: dshGoalViewToThreadGoal(update.ThreadID, *rec)}, nil
}

func (g dshGoalGateway) ClearGoal(ctx context.Context, threadID string) (backendops.GoalCleared, error) {
	cleared, err := g.core.GoalClear(ctx, threadID)
	if err != nil {
		return backendops.GoalCleared{}, err
	}
	return backendops.GoalCleared{Cleared: cleared}, nil
}

func dshGoalViewToThreadGoal(threadID string, rec dshrpc.GoalView) conversation.ThreadGoal {
	status := conversation.ThreadGoalStatusActive
	switch strings.ToLower(strings.TrimSpace(rec.Phase)) {
	case "active", "running":
		status = conversation.ThreadGoalStatusActive
	case "paused":
		status = conversation.ThreadGoalStatusPaused
	case "complete", "completed", "done":
		status = conversation.ThreadGoalStatusComplete
	case "blocked":
		status = conversation.ThreadGoalStatusBlocked
	case "usagelimited", "usage_limited", "usage-limited":
		status = conversation.ThreadGoalStatusUsageLimited
	}
	return conversation.ThreadGoal{
		ThreadID:  strings.TrimSpace(threadID),
		Objective: strings.TrimSpace(rec.Objective),
		Status:    status,
		CreatedAt: rec.CreatedAt,
		UpdatedAt: rec.UpdatedAt,
	}
}

func GoalCommandSessionKey(frontendID string, msg *feishu.InboundMessage) string {
	return (frontendConfigView{frontendID: frontendID}).makeSessionKey(msg)
}

type goalAnchorPresenter struct{ outbound goalcmd.Outbound }

func (p goalAnchorPresenter) SendContinuationAnchor(ctx context.Context, chatID string, goal conversation.ThreadGoal, ordinal int) (string, error) {
	return p.outbound.SendCard(ctx, chatID, goalcmd.RenderContinuationCard(goal, ordinal))
}
