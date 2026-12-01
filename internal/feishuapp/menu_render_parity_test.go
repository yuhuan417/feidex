package feishuapp

import (
	"context"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	catalog "feidex/internal/domain/modelconfig"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"feidex/internal/codexrpc"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func TestCommonMenuFamiliesRenderEquallyForP2PAndGroup(t *testing.T) {
	a, _, fc := newTestApp(t)
	a.frontendID = "bot-menu-parity"
	recomposeTestApp(a)
	p2pMsg := &feishu.InboundMessage{ChatID: "p2p-menu-parity", ChatType: "p2p", UserID: "user-1"}
	groupMsg := &feishu.InboundMessage{ChatID: "group-menu-parity", ChatType: "group", UserID: "user-1", RootMessageID: "root-1"}
	p2pKey := a.configView().makeSessionKey(p2pMsg)
	groupKey := a.configView().makeSessionKey(groupMsg)
	for _, sess := range []*conversation.Session{
		{Key: p2pKey, ChatID: p2pMsg.ChatID, ChatType: p2pMsg.ChatType, WorkspaceID: "default", ActiveThreadID: "thread-p2p", ActiveThreadWorkspaceID: "default"},
		{Key: groupKey, ChatID: groupMsg.ChatID, ChatType: groupMsg.ChatType, WorkspaceID: "default", ActiveThreadID: "thread-group", ActiveThreadWorkspaceID: "default"},
	} {
		if err := a.State().SaveSession(sess); err != nil {
			t.Fatalf("SaveSession(%q): %v", sess.Key, err)
		}
	}
	binding := &state.AgentBinding{
		ID:          defaultBindingID(a.frontendID, "group", groupMsg.ChatID),
		FrontendID:  a.frontendID,
		ChatID:      groupMsg.ChatID,
		ChatType:    "group",
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}
	if err := a.State().SaveAgentBinding(binding); err != nil {
		t.Fatalf("SaveAgentBinding(): %v", err)
	}
	fc.callHook = func(_ context.Context, method string, _ any, out any) error {
		if method == "thread/list" {
			*out.(*codexrpc.ThreadListResult) = codexrpc.ThreadListResult{}
			return nil
		}
		return fmt.Errorf("unexpected method %q", method)
	}

	p2pWorkspace := a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard(p2pKey)
	groupWorkspace := a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard(groupKey)
	p2pThread, err := renderThreadsCardForTest(a, p2pKey, false)
	if err != nil {
		t.Fatalf("render p2p thread menu: %v", err)
	}
	groupThread, err := renderThreadsCardForTest(a, groupKey, false)
	if err != nil {
		t.Fatalf("render group thread menu: %v", err)
	}
	p2pModelConfig := a.bindings.ModelCommands.RenderModelConfigCard(catalog.ModelListResult{Data: []catalog.ModelListEntry{{ID: "gpt-5", DisplayName: "GPT-5", DefaultReasoningEffort: "medium"}}}, nil, p2pKey, "menu.model")
	groupModelConfig := a.bindings.BindingCommands.renderBindingCodexModelConfigCard(groupKey, binding, catalog.ModelListResult{Data: []catalog.ModelListEntry{{ID: "gpt-5", DisplayName: "GPT-5", DefaultReasoningEffort: "medium"}}})
	for _, card := range []map[string]any{p2pModelConfig, groupModelConfig} {
		if !containsMenuAction(card, "menu.fast") {
			t.Fatal("Codex model configuration must link to /fast config")
		}
		if labels := strings.Join(menuCardSignature(t, card).ButtonTexts, " "); !strings.Contains(labels, "/fast config") {
			t.Fatalf("Codex model configuration lacks visible /fast config label: %q", labels)
		}
	}

	families := []struct {
		name  string
		p2p   map[string]any
		group map[string]any
	}{
		{name: "root", p2p: renderCommandMenuCard(a, p2pKey), group: renderCommandMenuCard(a, groupKey)},
		{name: "tools", p2p: renderToolsMenuCard(a, p2pKey), group: renderToolsMenuCard(a, groupKey)},
		{name: "system", p2p: renderSystemMenuCard(a, p2pKey), group: renderSystemMenuCard(a, groupKey)},
		{name: "backend", p2p: renderBackendMenuCard(a, p2pKey), group: renderBackendMenuCard(a, groupKey)},
		{name: "workspace", p2p: p2pWorkspace, group: groupWorkspace},
		{name: "service tier", p2p: renderServiceTierMenuCard(a.State(), p2pKey), group: a.bindings.BindingCommands.renderBindingFastCard(groupKey, binding)},
		{name: "thread/session", p2p: p2pThread, group: groupThread},
		{name: "model config", p2p: p2pModelConfig, group: groupModelConfig},
	}
	for _, family := range families {
		t.Run(family.name, func(t *testing.T) {
			p2p := menuCardSignature(t, family.p2p)
			group := menuCardSignature(t, family.group)
			if family.name == "workspace" {
				if containsMenuAction(family.group, "workspace.delete.menu") {
					t.Fatal("group workspace menu must not expose workspace deletion")
				}
				if !containsMenuAction(family.group, "workspace.binding.unbind") {
					t.Fatal("group workspace menu must expose workspace unbinding")
				}
				assertBackActionIsLast(t, family.p2p)
				assertBackActionIsLast(t, family.group)
				return
			}
			if !reflect.DeepEqual(p2p, group) {
				t.Fatalf("p2p/group menu rendering differs:\np2p:   %#v\ngroup: %#v", p2p, group)
			}
			assertBackActionIsLast(t, family.p2p)
			assertBackActionIsLast(t, family.group)
		})
	}

	selectBackendForTest(a, domainbackend.BackendClaude)
	a.cfg.Feishu.Backend = domainbackend.BackendClaude
	p2pClaudeModelConfig := a.bindings.ModelCommands.RenderClaudeModelConfigCard(p2pKey, "menu.model")
	groupClaudeModelConfig := a.bindings.BindingCommands.renderBindingClaudeModelConfigCard(groupKey, binding)
	for _, card := range []map[string]any{p2pClaudeModelConfig, groupClaudeModelConfig} {
		if containsMenuAction(card, "menu.fast") {
			t.Fatal("Claude model configuration must omit /fast config")
		}
	}
	if p2p := menuCardSignature(t, p2pClaudeModelConfig); !reflect.DeepEqual(p2p, menuCardSignature(t, groupClaudeModelConfig)) {
		t.Fatalf("p2p/group Claude model configuration differs:\np2p:   %#v\ngroup: %#v", p2p, menuCardSignature(t, groupClaudeModelConfig))
	}
	assertBackActionIsLast(t, p2pClaudeModelConfig)
	assertBackActionIsLast(t, groupClaudeModelConfig)

	selectBackendForTest(a, domainbackend.BackendDSH)
	a.cfg.Feishu.Backend = domainbackend.BackendDSH
	p2pDSHModelConfig := a.bindings.ModelCommands.RenderDSHModelConfigCard(catalog.ModelListResult{}, p2pKey, "menu.model")
	groupDSHModelConfig := a.bindings.BindingCommands.renderBindingDSHModelConfigCard(groupKey, binding)
	for _, card := range []map[string]any{p2pDSHModelConfig, groupDSHModelConfig} {
		if containsMenuAction(card, "menu.fast") {
			t.Fatal("DSH model configuration must omit /fast config")
		}
		if containsMenuAction(card, "menu.model_auxiliary") {
			t.Fatal("DSH model configuration must omit auxiliary model config")
		}
	}
	if p2p := menuCardSignature(t, p2pDSHModelConfig); !reflect.DeepEqual(p2p, menuCardSignature(t, groupDSHModelConfig)) {
		t.Fatalf("p2p/group DSH model configuration differs:\np2p:   %#v\ngroup: %#v", p2p, menuCardSignature(t, groupDSHModelConfig))
	}
	assertBackActionIsLast(t, p2pDSHModelConfig)
	assertBackActionIsLast(t, groupDSHModelConfig)

	selectBackendForTest(a, domainbackend.BackendAGY)
	a.cfg.Feishu.Backend = domainbackend.BackendAGY
	p2pAGYModelConfig := a.bindings.ModelCommands.RenderAGYModelConfigCard(catalog.ModelListResult{}, p2pKey, "menu.model")
	groupAGYModelConfig := a.bindings.BindingCommands.renderBindingAGYModelConfigCard(groupKey, binding)
	for _, card := range []map[string]any{p2pAGYModelConfig, groupAGYModelConfig} {
		if containsMenuAction(card, "menu.fast") {
			t.Fatal("AGY model configuration must omit /fast config")
		}
		if containsMenuAction(card, "menu.model_auxiliary") {
			t.Fatal("AGY model configuration must omit auxiliary model config")
		}
	}
	if p2p := menuCardSignature(t, p2pAGYModelConfig); !reflect.DeepEqual(p2p, menuCardSignature(t, groupAGYModelConfig)) {
		t.Fatalf("p2p/group AGY model configuration differs:\np2p:   %#v\ngroup: %#v", p2p, menuCardSignature(t, groupAGYModelConfig))
	}
	assertBackActionIsLast(t, p2pAGYModelConfig)
	assertBackActionIsLast(t, groupAGYModelConfig)
}

func containsMenuAction(card map[string]any, actionName string) bool {
	for _, button := range cardButtonsForTest(card) {
		value, _ := button["value"].(map[string]any)
		if action, _ := value["action"].(string); action == actionName {
			return true
		}
		behaviors, _ := button["behaviors"].([]map[string]any)
		for _, behavior := range behaviors {
			value, _ := behavior["value"].(map[string]any)
			if action, _ := value["action"].(string); action == actionName {
				return true
			}
		}
	}
	return false
}

type menuSignature struct {
	Title       string
	Breadcrumb  string
	ElementTags []string
	Selects     []menuSelectSignature
	ButtonTexts []string
}

type menuSelectSignature struct {
	Name        string
	Placeholder string
}

func menuCardSignature(t *testing.T, card map[string]any) menuSignature {
	t.Helper()
	signature := menuSignature{Title: cardHeaderTitle(t, card)}
	for _, elem := range cardElementsForTest(card) {
		tag, _ := elem["tag"].(string)
		signature.ElementTags = append(signature.ElementTags, tag)
		if tag == "markdown" && signature.Breadcrumb == "" {
			content, _ := elem["content"].(string)
			if strings.HasPrefix(content, "当前位置：") {
				signature.Breadcrumb = strings.SplitN(content, "\n", 2)[0]
			}
		}
		if tag == "select_static" {
			placeholder, _ := elem["placeholder"].(map[string]any)
			signature.Selects = append(signature.Selects, menuSelectSignature{
				Name:        fmt.Sprint(elem["name"]),
				Placeholder: fmt.Sprint(placeholder["content"]),
			})
		}
	}
	for _, button := range cardButtonsForTest(card) {
		textValue, _ := button["text"].(map[string]any)
		label, _ := textValue["content"].(string)
		signature.ButtonTexts = append(signature.ButtonTexts, label)
	}
	return signature
}

func assertBackActionIsLast(t *testing.T, card map[string]any) {
	t.Helper()
	elements := cardElementsForTest(card)
	buttons := cardButtonsForTest(card)
	if len(buttons) == 0 {
		return
	}
	backElementIndex := -1
	backButtonIndex := -1
	buttonIndex := 0
	for i, element := range elements {
		for _, button := range cardButtonsForElement(element) {
			textValue, _ := button["text"].(map[string]any)
			if label, _ := textValue["content"].(string); label == "返回上一级" {
				backElementIndex = i
				backButtonIndex = buttonIndex
			}
			buttonIndex++
		}
	}
	if backElementIndex < 0 {
		return
	}
	if backButtonIndex != len(buttons)-1 {
		t.Fatalf("返回上一级 button index = %d, want last button index %d", backButtonIndex, len(buttons)-1)
	}
	for i := backElementIndex + 1; i < len(elements); i++ {
		if isMenuInteractiveElement(elements[i]) {
			t.Fatalf("返回上一级 is not the final menu action: element %d follows it", i)
		}
	}
}

func cardButtonsForElement(element map[string]any) []map[string]any {
	var buttons []map[string]any
	if actions, ok := element["actions"].([]map[string]any); ok {
		buttons = append(buttons, actions...)
	}
	if columns, ok := element["columns"].([]map[string]any); ok {
		for _, column := range columns {
			children, _ := column["elements"].([]map[string]any)
			for _, child := range children {
				if child["tag"] == "button" {
					buttons = append(buttons, child)
				}
			}
		}
	}
	return buttons
}

func isMenuInteractiveElement(element map[string]any) bool {
	switch element["tag"] {
	case "button", "action", "action_set", "column_set", "input", "select_static", "select_person", "date_picker", "picker_datetime", "checkbox", "radio_group", "form":
		return true
	default:
		return len(cardButtonsForElement(element)) > 0
	}
}
