package feishuapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"feidex/internal/agycli"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/feishu"
	frontendruntime "feidex/internal/runtime"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

func agyQuotaTestAdapter(report frontendruntime.AGYQuota, err error) debugConversationBackendAdapter {
	return debugConversationBackendAdapter{
		backend:      func() string { return domainbackend.BackendAGY },
		missingLabel: func(backend string) string { return "缺少主会话（" + backend + "）" },
		agyQuota: func(context.Context) (frontendruntime.AGYQuota, error) {
			return report, err
		},
		context: func() context.Context { return context.Background() },
	}
}

func TestRenderAGYUsageBodyIncludesQuota(t *testing.T) {
	report := frontendruntime.AGYQuota{FetchedAt: time.Now()}
	report.Groups = append(report.Groups, agycli.Group{
		Name: "Gemini Models",
		Buckets: []agycli.Bucket{
			{ID: "gemini-weekly", Window: "weekly", RemainingFraction: 0.02, ResetTime: time.Now().Add(96 * time.Hour)},
			{ID: "gemini-5h", Window: "5h", RemainingFraction: 1, ResetTime: time.Now().Add(30 * time.Minute)},
		},
	})
	adapter := agyQuotaTestAdapter(report, nil)
	body := adapter.RenderUsageBody(nil)
	for _, want := range []string{"**账户配额**", "**Gemini Models**", "每周:", "5 小时:", "剩余 `2%`", "缺少主会话（agy）"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	if color := adapter.UsageCardColor(nil); color != "orange" {
		t.Fatalf("color = %q, want orange", color)
	}
}

func TestRenderAGYUsageBodyReportsQuotaFailure(t *testing.T) {
	adapter := agyQuotaTestAdapter(frontendruntime.AGYQuota{}, errors.New("Authentication required"))
	body := adapter.RenderUsageBody(nil)
	if !strings.Contains(body, "配额刷新失败") || !strings.Contains(body, "Authentication required") {
		t.Fatalf("body = %s", body)
	}
	if !strings.Contains(body, "暂无可查询的配额数据") {
		t.Fatalf("body should still render the section: %s", body)
	}
	if color := adapter.UsageCardColor(nil); color != "grey" {
		t.Fatalf("color = %q, want grey", color)
	}
}

func TestRenderAGYUsageBodyWithoutQuotaSource(t *testing.T) {
	adapter := debugConversationBackendAdapter{
		backend:      func() string { return domainbackend.BackendAGY },
		missingLabel: func(string) string { return "缺少主会话" },
	}
	if body := adapter.RenderUsageBody(nil); !strings.Contains(body, "**账户配额**") {
		t.Fatalf("body = %s", body)
	}
	if color := adapter.UsageCardColor(nil); color != "grey" {
		t.Fatalf("color = %q, want grey", color)
	}
}

func TestUsageCardColorEmptyForOtherBackends(t *testing.T) {
	adapter := debugConversationBackendAdapter{backend: func() string { return domainbackend.BackendCodex }}
	if color := adapter.UsageCardColor(nil); color != "" {
		t.Fatalf("color = %q, want empty", color)
	}
}

func TestMenuUsageFallsBackToSyncWithoutAsyncActions(t *testing.T) {
	called := false
	handlers := toolsCardActionHandlers(ToolsCardActionInputs{
		Backend: func() string { return domainbackend.BackendAGY },
		CompleteMenuCommand: func(_ *feishu.CardAction, _, raw, parent string) (*callback.CardActionTriggerResponse, error) {
			called = true
			if raw != "/usage" || parent != "menu.tools" {
				t.Fatalf("raw=%q parent=%q", raw, parent)
			}
			return &callback.CardActionTriggerResponse{}, nil
		},
	})
	action := &feishu.CardAction{ActionValue: map[string]any{"action": "menu.usage", "session_key": "sk"}}
	if _, err := handlers["menu.usage"](action); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if !called {
		t.Fatal("expected sync fallback when async actions are not wired")
	}
}

func TestRenderUsagePreparingCardShape(t *testing.T) {
	card := renderUsagePreparingCard(domainbackend.BackendAGY, "sk")
	body, _ := card["body"].(map[string]any)
	elements, _ := body["elements"].([]map[string]any)
	if len(elements) == 0 {
		t.Fatal("preparing card has no body elements")
	}
	content, _ := elements[0]["content"].(string)
	if !strings.Contains(content, "正在查询账户配额") {
		t.Fatalf("preparing card content = %q", content)
	}
}
