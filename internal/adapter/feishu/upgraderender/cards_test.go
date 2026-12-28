package upgraderender

import (
	"strings"
	"testing"

	"feidex/internal/feishu"
)

func cardMarkdownBody(card map[string]any) string {
	body, _ := card["body"].(map[string]any)
	elements, _ := body["elements"].([]map[string]any)
	for _, element := range elements {
		if content, ok := element["content"].(string); ok {
			return content
		}
	}
	return ""
}

func cardButtonLabels(card map[string]any) []string {
	body, _ := card["body"].(map[string]any)
	elements, _ := body["elements"].([]map[string]any)
	labels := make([]string, 0, 4)
	for _, element := range elements {
		columns, _ := element["columns"].([]map[string]any)
		for _, column := range columns {
			children, _ := column["elements"].([]map[string]any)
			for _, child := range children {
				if tag, _ := child["tag"].(string); tag != "button" {
					continue
				}
				text, _ := child["text"].(map[string]any)
				label, _ := text["content"].(string)
				labels = append(labels, label)
			}
		}
	}
	return labels
}

func cardBackAction(card map[string]any) string {
	body, _ := card["body"].(map[string]any)
	elements, _ := body["elements"].([]map[string]any)
	for _, element := range elements {
		columns, _ := element["columns"].([]map[string]any)
		for _, column := range columns {
			children, _ := column["elements"].([]map[string]any)
			for _, child := range children {
				if tag, _ := child["tag"].(string); tag != "button" {
					continue
				}
				text, _ := child["text"].(map[string]any)
				label, _ := text["content"].(string)
				if !feishu.IsMenuBackButtonText(label) {
					continue
				}
				behaviors, _ := child["behaviors"].([]map[string]any)
				if len(behaviors) == 0 {
					return ""
				}
				value, _ := behaviors[0]["value"].(map[string]any)
				action, _ := value["action"].(string)
				return action
			}
		}
	}
	return ""
}

func assertDeclaredBackPage(t *testing.T, name string, card map[string]any, wantBack string) {
	t.Helper()
	if body := cardMarkdownBody(card); !strings.Contains(body, "当前位置：") {
		t.Fatalf("%s card body = %q, want a declared breadcrumb", name, body)
	}
	labels := cardButtonLabels(card)
	backCount := 0
	for i, label := range labels {
		if !feishu.IsMenuBackButtonText(label) {
			continue
		}
		backCount++
		if i != len(labels)-1 {
			t.Fatalf("%s card buttons = %q, want back control at final index", name, labels)
		}
	}
	if backCount != 1 {
		t.Fatalf("%s card buttons = %q, want exactly 1 back control", name, labels)
	}
	if got := cardBackAction(card); got != wantBack {
		t.Fatalf("%s card back action = %q, want %q", name, got, wantBack)
	}
}

// TestUpgradeStatusCardIsTheDeclaredPage pins the page side of the upgrade
// surface across all four backends: status, confirm, failed, and running or
// finished upgrade/restart cards all claim their declared breadcrumb and end
// with a single back control targeting the declared parent node.
func TestUpgradeStatusCardIsTheDeclaredPage(t *testing.T) {
	cases := []struct {
		name     string
		spec     Spec
		wantBack string
	}{
		{name: "codex", spec: CodexSpec, wantBack: "menu.group.backend"},
		{name: "claude", spec: ClaudeSpec, wantBack: "menu.group.backend"},
		{name: "dsh", spec: DSHSpec, wantBack: "menu.dsh_status"},
		{name: "agy", spec: AGYSpec, wantBack: "menu.agy_status"},
	}
	for _, tc := range cases {
		cards := map[string]map[string]any{
			"status":                  RenderUpgradeStatusCard(tc.spec, "sess-1", UpgradeView{}, false),
			"confirm":                 RenderUpgradeConfirmCard(tc.spec, "sess-1", "req-1", "1.0.0", "1.1.0", "update"),
			"failed":                  RenderUpgradeFailedCard(tc.spec, "sess-1", "boom"),
			"upgrade running":         RenderUpgradeOperationCard(tc.spec, "sess-1", BackendUpgradeSnapshot{Running: true}),
			"upgrade success":         RenderUpgradeOperationCard(tc.spec, "sess-1", BackendUpgradeSnapshot{Result: "success"}),
			"upgrade failed":          RenderUpgradeOperationCard(tc.spec, "sess-1", BackendUpgradeSnapshot{Result: "failed"}),
			"upgrade rolled_back":     RenderUpgradeOperationCard(tc.spec, "sess-1", BackendUpgradeSnapshot{Result: "rolled_back"}),
			"upgrade rollback_failed": RenderUpgradeOperationCard(tc.spec, "sess-1", BackendUpgradeSnapshot{Result: "rollback_failed"}),
			"restart running":         RenderRestartOperationCard(tc.spec, "sess-1", BackendRestartSnapshot{Running: true}),
			"restart success":         RenderRestartOperationCard(tc.spec, "sess-1", BackendRestartSnapshot{Result: "success"}),
			"restart failed":          RenderRestartOperationCard(tc.spec, "sess-1", BackendRestartSnapshot{Result: "failed"}),
		}
		for cardName, card := range cards {
			assertDeclaredBackPage(t, tc.name+" "+cardName, card, tc.wantBack)
		}
	}
}

// TestUpgradePreparingCardKeepsBreadcrumbWithoutBackControl pins the transient
// transition contract: preparing cards keep their declared breadcrumb so the
// header does not jump on patch, and omit back controls while the short async
// check/prepare request is in flight.
func TestUpgradePreparingCardKeepsBreadcrumbWithoutBackControl(t *testing.T) {
	for name, spec := range map[string]Spec{"codex": CodexSpec, "claude": ClaudeSpec, "dsh": DSHSpec, "agy": AGYSpec} {
		card := RenderUpgradePreparingCard(spec, "")
		if body := cardMarkdownBody(card); !strings.Contains(body, "当前位置：") {
			t.Fatalf("%s preparing card body = %q, want a declared breadcrumb", name, body)
		}
		if labels := cardButtonLabels(card); len(labels) != 0 {
			t.Fatalf("%s preparing card buttons = %q, want none", name, labels)
		}
	}
}
