package feishuapp

import (
	"context"
	agyadapter "feidex/internal/adapter/backend/agy"
	codexadapter "feidex/internal/adapter/backend/codex"
	dshadapter "feidex/internal/adapter/backend/dsh"
	history "feidex/internal/adapter/feishu/history"
	feishuoutbound "feidex/internal/adapter/feishu/outbound"
	"feidex/internal/application"
	historyapp "feidex/internal/application/history"
	"feidex/internal/compositionkit"
	"feidex/internal/domain/identity"
	"feidex/internal/feishu"
	"feidex/internal/runtime"
)

type historyOutbound struct {
	frontend identity.FrontendID
	runner   runtime.EffectRunner
}

func (o historyOutbound) ReplyCard(ctx context.Context, messageID string, card map[string]any, inThread bool) (string, error) {
	return o.runner.RunSendCard(ctx, application.SendCard{
		Frontend: o.frontend, ReplyMessageID: messageID,
		View: feishuoutbound.Card(card), InThread: inThread,
	})
}

func BuildHistory(frontend identity.FrontendID, repository historyapp.Repository, backend func() string, codexClient func() codexadapter.RPCClient, ctx func() context.Context, runner runtime.EffectRunner, sessionKey func(*feishu.InboundMessage) string, replyInThread func(string) bool, extra ...any) history.Service {
	var dshFn func() dshadapter.SessionReadClient
	var agyFn func() agyadapter.SessionReadClient
	for _, opt := range extra {
		switch fn := opt.(type) {
		case func() dshadapter.SessionReadClient:
			dshFn = fn
		case func() agyadapter.SessionReadClient:
			agyFn = fn
		}
	}
	return compositionkit.NewHistory(compositionkit.HistoryDependencies{
		Frontend: frontend, Context: ctx, Outbound: historyOutbound{frontend: frontend, runner: runner},
		Repository: repository, Backend: backend, CodexClient: codexClient, DSHClient: dshFn, AGYClient: agyFn,
		SessionKey: sessionKey, ReplyInThread: replyInThread,
	})
}
