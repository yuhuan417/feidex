package debugviewcmd

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	workspaceapp "feidex/internal/application/workspace"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"feidex/internal/state"
)

type usageTestConfigProvider struct {
	backend string
	cfg     *config.Config
}

func (p usageTestConfigProvider) Config() *config.Config   { return p.cfg }
func (p usageTestConfigProvider) ConfigMu() *sync.RWMutex  { return &sync.RWMutex{} }
func (p usageTestConfigProvider) Backend() string          { return p.backend }
func (p usageTestConfigProvider) FrontendID() string       { return "test" }
func (p usageTestConfigProvider) FrontendConfigIndex() int { return 0 }
func (p usageTestConfigProvider) Store() *state.Store      { return nil }
func (p usageTestConfigProvider) WorkspaceSelection() workspaceapp.SelectionService {
	return workspaceapp.SelectionService{}
}

type usageTestProvider struct {
	body  string
	color string
}

func (p usageTestProvider) RenderUsageBody(*conversation.Session) string { return p.body }
func (p usageTestProvider) UsageCardColor(*conversation.Session) string  { return p.color }

type usageTestState struct{ sess *conversation.Session }

func (s usageTestState) Session(string) *conversation.Session { return s.sess }

func TestRenderUsageCardUsesQuotaColorAndRefreshButton(t *testing.T) {
	service := NewUsageService(Dependencies{
		ConfigProvider:              usageTestConfigProvider{backend: domainbackend.BackendAGY},
		StateProvider:               usageTestState{},
		ConversationBackendProvider: usageTestProvider{body: "**账户配额**\n- 每周: `2%`", color: "orange"},
	})
	card := service.RenderUsageCard("sk")
	header, _ := card["header"].(map[string]any)
	if header["template"] != "orange" {
		t.Fatalf("header template = %v, want orange", header["template"])
	}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "账户配额") {
		t.Fatalf("card body missing quota section: %s", text)
	}
	refresh := strings.Index(text, "刷新配额")
	back := strings.Index(text, "返回上一级")
	if refresh < 0 {
		t.Fatalf("card missing 刷新配额 button: %s", text)
	}
	if back < 0 || back < refresh {
		t.Fatalf("back control must come last: %s", text)
	}
}

func TestRenderUsageCardKeepsDefaultColorForOtherBackends(t *testing.T) {
	service := NewUsageService(Dependencies{
		ConfigProvider:              usageTestConfigProvider{backend: domainbackend.BackendCodex},
		StateProvider:               usageTestState{},
		ConversationBackendProvider: usageTestProvider{body: "当前线程暂无 token usage 数据。"},
	})
	card := service.RenderUsageCard("sk")
	header, _ := card["header"].(map[string]any)
	if header["template"] != "blue" {
		t.Fatalf("header template = %v, want blue", header["template"])
	}
	raw, _ := json.Marshal(card)
	if strings.Contains(string(raw), "刷新配额") {
		t.Fatalf("non-AGY card must not offer quota refresh: %s", raw)
	}
}
