package feishuapp

import (
	domainbackend "feidex/internal/domain/backend"
	catalog "feidex/internal/domain/modelconfig"
	domainsubmission "feidex/internal/domain/submission"

	appfeishuwrap "feidex/internal/adapter/feishu/feishuwrap"
	appconversation "feidex/internal/application/conversation"

	"context"
	appservicetiercmd "feidex/internal/adapter/feishu/servicetier"
	"feidex/internal/domain/conversation"
	"os/exec"
	"strings"
	"testing"
	"time"

	appworkspacecmd "feidex/internal/adapter/feishu/workspacecmd"
	"feidex/internal/codexrpc"
	"feidex/internal/config"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func TestWorkspaceCommandsCreateAndUpdateLocalGroupConfig(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-issue-9", MessageID: "msg-workspace", UserID: "user-1"}

	if err := a.bindings.BindingCommands.commandWorkspace(msg, nil); err != nil {
		t.Fatalf("/workspace status error = %v", err)
	}
	binding := agentBindingForChat(a.State(), "group", "chat-issue-9")
	if binding == nil {
		t.Fatal("/workspace did not create pending group config")
	}
	if binding.Status != state.AgentBindingStatusPending.String() || binding.WorkspaceID != "" {
		t.Fatalf("initial binding = %+v, want pending workspace config without primary coupling", binding)
	}
	if primary := groupPrimaryForChat(a, "group", "chat-issue-9"); primary != nil {
		t.Fatalf("/workspace should not create primary state, got %+v", primary)
	}
	if len(ff.replyCardsSnapshot()) != 1 {
		t.Fatalf("reply cards after status = %d, want 1", len(ff.replyCardsSnapshot()))
	}

	commands := []string{
		"/workspace use default",
		"/primary on",
		"/model set gpt-5-binding",
		"/model effort high",
		"/fast fast",
		"/workspace sandbox read-only",
		"/workspace policy never",
		"/workspace multiagent proactive",
		"/workspace permissions acceptEdits",
	}
	for _, raw := range commands {
		msg.Text = raw
		msg.MessageID = strings.ReplaceAll(strings.TrimPrefix(raw, "/"), " ", "-")
		if raw == "/primary on" {
			msg.MentionedOpenIDs = []string{"bot-a-open"}
		} else {
			msg.MentionedOpenIDs = nil
		}
		if err := a.bindings.Commands.Handle(msg, raw); err != nil {
			t.Fatalf("HandleInboundCommand(%q) error = %v", raw, err)
		}
	}
	binding = agentBindingForChat(a.State(), "group", "chat-issue-9")
	if binding == nil {
		t.Fatal("binding disappeared")
	}
	if binding.Status != state.AgentBindingStatusActive.String() || binding.WorkspaceID != "default" {
		t.Fatalf("activated binding = %+v", binding)
	}
	if binding.ModelOverride != "gpt-5-binding" || binding.ReasoningEffortOverride != "high" {
		t.Fatalf("binding user overrides = %+v", binding)
	}
	if primary := groupPrimaryForChat(a, "group", "chat-issue-9"); primary == nil || !primary.Enabled || !isGroupPrimary(a, "group", "chat-issue-9") {
		t.Fatalf("group primary after /primary on = %+v, want on", primary)
	}
	if binding.ServiceTierOverride != "fast" || binding.SandboxModeOverride != "read-only" || binding.ApprovalPolicyOverride != "never" || binding.MultiAgentModeOverride != "proactive" || binding.ClaudePermissionMode != "acceptEdits" {
		t.Fatalf("binding runtime overrides = %+v", binding)
	}
	if a.cfg.Codex.Model != "" || a.cfg.Codex.ReasoningEffort != "" {
		t.Fatalf("group commands should not mutate global codex config: %+v", a.cfg.Codex)
	}
}

func TestWorkspaceUnbindReturnsGroupToOnboarding(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-unbind"
	recomposeTestApp(a)
	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-unbind", MessageID: "msg-unbind", UserID: "user-1"}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          defaultBindingID(a.frontendID, "group", msg.ChatID),
		FrontendID:  a.frontendID,
		ChatType:    msg.ChatType,
		ChatID:      msg.ChatID,
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatType:                msg.ChatType,
		ChatID:                  msg.ChatID,
		WorkspaceID:             "default",
		ActiveThreadID:          "thread-unbind",
		ActiveThreadWorkspaceID: "default",
	}); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}

	if err := a.bindings.BindingCommands.commandWorkspace(msg, []string{"unbind"}); err != nil {
		t.Fatalf("commandWorkspace(unbind) error = %v", err)
	}
	binding := agentBindingForChat(a.State(), msg.ChatType, msg.ChatID)
	if binding == nil || binding.Status != state.AgentBindingStatusPending.String() || binding.WorkspaceID != "" {
		t.Fatalf("binding after unbind = %+v, want pending without workspace", binding)
	}
	sess := a.State().Session(sessionKey)
	if sess == nil || sess.WorkspaceID != "" || sess.ActiveThreadID != "" || sess.ActiveThreadWorkspaceID != "" {
		t.Fatalf("session after unbind = %+v, want cleared workspace and thread", sess)
	}
	if config.FindWorkspace(a.cfg, "default") == nil {
		t.Fatal("unbind removed the local workspace configuration")
	}
	card := a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard(sessionKey)
	labels := cardButtonLabelsByAction(card)
	if labels["workspace.delete.menu"] != "" {
		t.Fatalf("workspace menu exposed delete after unbind: %q", labels["workspace.delete.menu"])
	}
}

func TestBotGroupRemovedUnbindsGroupWorkspace(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-removed"
	recomposeTestApp(a)
	configureBotGroupEvents(testFeishuPolicyInputs(a))

	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-removed", MessageID: "msg-removed", UserID: "user-1"}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:              defaultBindingID(a.frontendID, "group", msg.ChatID),
		FrontendID:      a.frontendID,
		ChatType:        msg.ChatType,
		ChatID:          msg.ChatID,
		WorkspaceID:     "default",
		Status:          state.AgentBindingStatusActive.String(),
		PendingMessages: []*state.AgentBindingPendingMessage{{MessageID: "om-stale-pending"}},
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if _, err := writeGroupPrimaryState(a.bindings.Primary, a.frontendID, "group", msg.ChatID, true, nil); err != nil {
		t.Fatalf("writeGroupPrimaryState() error = %v", err)
	}
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatType:                msg.ChatType,
		ChatID:                  msg.ChatID,
		WorkspaceID:             "default",
		ActiveThreadID:          "thread-removed",
		ActiveThreadWorkspaceID: "default",
	}); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	if ff.onBotRemoved == nil {
		t.Fatal("configureBotGroupEvents() did not install the bot-removed handler")
	}

	ff.onBotRemoved(&feishu.BotGroupEvent{ChatID: msg.ChatID, ChatName: "removed group"})

	binding := agentBindingForChat(a.State(), msg.ChatType, msg.ChatID)
	if binding == nil || binding.Status != state.AgentBindingStatusPending.String() || binding.WorkspaceID != "" || len(binding.PendingMessages) != 0 {
		t.Fatalf("binding after bot removal = %+v, want pending without workspace or stale pending messages", binding)
	}
	if groupPrimaryEnabled(a.bindings.Primary, a.frontendID, "group", msg.ChatID) {
		t.Fatal("group primary remained enabled after bot removal")
	}
	sess := a.State().Session(sessionKey)
	if sess == nil || sess.WorkspaceID != "" || sess.ActiveThreadID != "" || sess.ActiveThreadWorkspaceID != "" {
		t.Fatalf("session after bot removal = %+v, want cleared workspace and thread", sess)
	}
	if config.FindWorkspace(a.cfg, "default") == nil {
		t.Fatal("bot removal deleted the local workspace configuration")
	}
	if record := a.State().GroupAnnouncementBlock("group", msg.ChatID); record == nil || !record.BotAbsent {
		t.Fatalf("announcement record after bot removal = %+v, want bot_absent", record)
	}
}

// A bot can be removed while a turn is still running. The binding must still be
// detached — otherwise it survives forever — but the active session keeps its
// workspace snapshot so the running turn is not disturbed.
func TestBotGroupRemovedWhileBusyOnlyDetachesBinding(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-removed-busy"
	recomposeTestApp(a)
	configureBotGroupEvents(testFeishuPolicyInputs(a))

	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-removed-busy", MessageID: "msg-removed-busy", UserID: "user-1"}
	sessionKey := a.configView().makeSessionKey(msg)
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          defaultBindingID(a.frontendID, "group", msg.ChatID),
		FrontendID:  a.frontendID,
		ChatType:    msg.ChatType,
		ChatID:      msg.ChatID,
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if err := a.State().SaveSession(&conversation.Session{
		Key:                     sessionKey,
		ChatType:                msg.ChatType,
		ChatID:                  msg.ChatID,
		WorkspaceID:             "default",
		ActiveThreadID:          "thread-busy",
		ActiveThreadWorkspaceID: "default",
		Status:                  conversation.SessionStatusTurnStarting.String(),
	}); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}

	ff.onBotRemoved(&feishu.BotGroupEvent{ChatID: msg.ChatID})

	binding := agentBindingForChat(a.State(), msg.ChatType, msg.ChatID)
	if binding == nil || binding.Status != state.AgentBindingStatusPending.String() || binding.WorkspaceID != "" {
		t.Fatalf("binding after busy bot removal = %+v, want pending without workspace", binding)
	}
	sess := a.State().Session(sessionKey)
	if sess == nil || sess.WorkspaceID != "default" || sess.ActiveThreadID != "thread-busy" {
		t.Fatalf("busy session after bot removal = %+v, want active workspace and thread preserved", sess)
	}
}

func TestGroupPrimaryAutoInitializesFromBotCountAndManualOverride(t *testing.T) {
	a, ffA, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ffA.botOpenID = "bot-a-open"
	ffA.groupBotCounts = map[string]int{"chat-primary": 1}
	fb := &fakeFeishuClient{botOpenID: "bot-b-open", groupBotCounts: map[string]int{"chat-primary": 2}}
	b := prepareTestApp(&Frontend{cfg: a.cfg, cfgPath: a.cfgPath, store: a.store, frontendID: "bot-b", feishu: appfeishuwrap.WrapFeishuClient(fb)})
	configureBotGroupEvents(testFeishuPolicyInputs(b))

	msgA := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-primary", MessageID: "msg-a", UserID: "user-1"}
	if err := a.bindings.BindingCommands.commandWorkspace(msgA, nil); err != nil {
		t.Fatalf("bot-a /workspace error = %v", err)
	}
	msgB := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-primary", MessageID: "msg-b", UserID: "user-1"}
	if err := b.bindings.BindingCommands.commandWorkspace(msgB, nil); err != nil {
		t.Fatalf("bot-b /workspace error = %v", err)
	}
	handleBotGroupAdded(testFeishuPolicyInputs(a), &feishu.BotGroupEvent{ChatID: "chat-primary"})
	handleBotGroupAdded(testFeishuPolicyInputs(b), &feishu.BotGroupEvent{ChatID: "chat-primary"})

	primary := groupPrimaryForChat(a, "group", "chat-primary")
	if primary == nil || !primary.Enabled || !isGroupPrimary(a, "group", "chat-primary") {
		t.Fatalf("bot-a primary = %+v, want primary", primary)
	}
	if isGroupPrimary(b, "group", "chat-primary") {
		t.Fatalf("bot-b primary = %+v, want non-primary", groupPrimaryForChat(b, "group", "chat-primary"))
	}

	msgB.MentionedOpenIDs = []string{"bot-b-open"}
	if err := b.bindings.BindingCommands.commandPrimary(msgB, []string{"on"}); err != nil {
		t.Fatalf("bot-b /primary on error = %v", err)
	}
	primary = groupPrimaryForChat(a, "group", "chat-primary")
	if primary == nil || !primary.Enabled || !isGroupPrimary(a, "group", "chat-primary") {
		t.Fatalf("bot-a primary after bot-b local command = %+v, want unchanged", primary)
	}
	if !isGroupPrimary(b, "group", "chat-primary") {
		t.Fatalf("bot-b primary after primary = %+v, want primary", groupPrimaryForChat(b, "group", "chat-primary"))
	}
}

func TestExplicitMentionRoutesGroupConfigToMentionedFrontend(t *testing.T) {
	a, ffA, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ffA.botOpenID = "bot-a-open"

	b, ffB, _ := newTestApp(t)
	b.frontendID = "bot-b"
	recomposeTestApp(b)
	b.store = a.store
	recomposeTestApp(b)
	b.cfg = a.cfg
	recomposeTestApp(b)
	ffB.botOpenID = "bot-b-open"

	msg := func(id string) *feishu.InboundMessage {
		return &feishu.InboundMessage{
			MessageID:        id,
			ChatID:           "chat-config-routing",
			ChatType:         "group",
			UserID:           "user-1",
			Text:             "/workspace use default",
			MentionedOpenIDs: []string{"bot-b-open"},
			RootMessageID:    id,
		}
	}

	// Both frontends receive the same event. Only the mentioned frontend may
	// create or update its frontend-scoped group configuration.
	a.HandleFeishuMessage(msg("config-routing-a"))
	b.HandleFeishuMessage(msg("config-routing-b"))

	if binding := agentBindingForChat(a.State(), "group", "chat-config-routing"); binding != nil {
		t.Fatalf("non-target frontend created group binding: %+v", binding)
	}
	binding := agentBindingForChat(b.State(), "group", "chat-config-routing")
	if binding == nil || binding.WorkspaceID != "default" || binding.FrontendID != "bot-b" {
		t.Fatalf("target frontend group binding = %+v, want bot-b/default", binding)
	}
	if cards := ffA.replyCardsSnapshot(); len(cards) != 0 {
		t.Fatalf("non-target frontend reply cards = %d, want 0", len(cards))
	}
	if cards := ffB.replyCardsSnapshot(); len(cards) != 1 {
		t.Fatalf("target frontend reply cards = %d, want 1", len(cards))
	}
}

func TestPrimaryCommandDoesNotCreateBinding(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	msg := &feishu.InboundMessage{
		ChatType:         "group",
		ChatID:           "chat-primary-only",
		MessageID:        "msg-primary",
		UserID:           "user-1",
		MentionedOpenIDs: []string{"bot-a-open"},
		MentionedSelf:    true,
	}

	if err := a.bindings.BindingCommands.commandPrimary(msg, []string{"on"}); err != nil {
		t.Fatalf("/primary on error = %v", err)
	}
	if binding := agentBindingForChat(a.State(), "group", "chat-primary-only"); binding != nil {
		t.Fatalf("/primary created binding = %+v", binding)
	}
	if primary := groupPrimaryForChat(a, "group", "chat-primary-only"); primary == nil || !primary.Enabled || !isGroupPrimary(a, "group", "chat-primary-only") {
		t.Fatalf("group primary = %+v, want on", primary)
	}
}

func TestPrimaryCommandCardsShowLocalStateAndBotName(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	ff.botName = "Feidex Bot"
	msg := &feishu.InboundMessage{
		ChatType:         "group",
		ChatID:           "chat-primary-name",
		MessageID:        "msg-primary-name",
		UserID:           "user-1",
		MentionedOpenIDs: []string{"bot-a-open"},
		MentionedSelf:    true,
	}

	if err := a.bindings.BindingCommands.commandPrimary(msg, []string{"on"}); err != nil {
		t.Fatalf("/primary on error = %v", err)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("reply cards after /primary on = %d, want 1", len(cards))
	}
	body := cardMarkdownContent(t, cards[0])
	if !strings.Contains(body, "已更新 primary: `on`") {
		t.Fatalf("/primary on body = %q, want local primary state", body)
	}
	if strings.Contains(body, "owner bot") || strings.Contains(body, "bot-a-open") {
		t.Fatalf("/primary on body = %q, should not render shared owner state", body)
	}

	msg.MessageID = "msg-primary-status"
	if err := a.bindings.BindingCommands.commandPrimary(msg, nil); err != nil {
		t.Fatalf("/primary status error = %v", err)
	}
	cards = ff.replyCardsSnapshot()
	if len(cards) != 2 {
		t.Fatalf("reply cards after status = %d, want 2", len(cards))
	}
	body = cardMarkdownContent(t, cards[1])
	if !strings.Contains(body, "当前 Bot primary: `on`") || !strings.Contains(body, "当前 Bot: `Feidex Bot`") {
		t.Fatalf("/primary status body = %q, want local state and bot name", body)
	}
	if strings.Contains(body, "owner bot") || strings.Contains(body, "bot-a-open") {
		t.Fatalf("/primary status body = %q, should not render shared owner state", body)
	}
}

func TestPrimaryOffRejectedAndKeepsOwner(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-b"
	recomposeTestApp(a)
	ff.botOpenID = "bot-b-open"
	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-primary-off", MessageID: "msg-primary-off", UserID: "user-1"}

	if _, err := setGroupPrimary(a, "group", "chat-primary-off", false); err != nil {
		t.Fatalf("seed primary state error = %v", err)
	}
	if err := a.bindings.BindingCommands.commandPrimary(msg, []string{"off"}); err == nil || !strings.Contains(err.Error(), "usage: /primary on") {
		t.Fatalf("/primary off non-owner error = %v, want usage", err)
	}
	if isGroupPrimary(a, "group", "chat-primary-off") {
		t.Fatal("primary state changed after rejected /primary off")
	}

	if _, err := setGroupPrimary(a, "group", "chat-primary-off", true); err != nil {
		t.Fatalf("seed current primary state error = %v", err)
	}
	msg.MessageID = "msg-primary-off-owner"
	if err := a.bindings.BindingCommands.commandPrimary(msg, []string{"off"}); err == nil || !strings.Contains(err.Error(), "usage: /primary on") {
		t.Fatalf("/primary off owner error = %v, want usage", err)
	}
	if !isGroupPrimary(a, "group", "chat-primary-off") {
		t.Fatal("primary state changed after rejected /primary off")
	}
}

func TestPrimaryMessageBypassesWorkspaceOnboarding(t *testing.T) {
	a, ff, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	fc.callHook = func(_ context.Context, method string, _ any, _ any) error {
		t.Fatalf("backend method %s should not run for /primary", method)
		return nil
	}

	a.HandleFeishuMessage(&feishu.InboundMessage{
		MessageID:        "msg-primary-on",
		ChatID:           "chat-primary-onboarding",
		ChatType:         "group",
		UserID:           "user-1",
		Text:             "/primary on",
		RootMessageID:    "msg-primary-on",
		MentionedOpenIDs: []string{"bot-a-open"},
		MentionedSelf:    true,
	})

	if binding := agentBindingForChat(a.State(), "group", "chat-primary-onboarding"); binding != nil {
		t.Fatalf("/primary should not create workspace binding, got %+v", binding)
	}
	if primary := groupPrimaryForChat(a, "group", "chat-primary-onboarding"); primary == nil || !primary.Enabled || !isGroupPrimary(a, "group", "chat-primary-onboarding") {
		t.Fatalf("group primary = %+v, want on", primary)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("reply cards = %d, want 1", len(cards))
	}
	body := cardMarkdownContent(t, cards[0])
	if strings.Contains(body, "当前 Bot 在本群还没有配置工作区") || strings.Contains(body, "已暂存原消息") {
		t.Fatalf("/primary reply should not be workspace onboarding card: %q", body)
	}
	if !strings.Contains(body, "已更新 primary") {
		t.Fatalf("/primary reply body = %q, want primary update", body)
	}
}

func TestPrimaryUnmentionedGroupMessageCreatesPendingWorkspaceConfig(t *testing.T) {
	a, ff, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	if _, err := setGroupPrimary(a, "group", "chat-pending-new", true); err != nil {
		t.Fatalf("setGroupPrimary() error = %v", err)
	}
	fc.callHook = func(_ context.Context, method string, _ any, _ any) error {
		t.Fatalf("backend method %s should not run before workspace config", method)
		return nil
	}

	a.HandleFeishuMessage(&feishu.InboundMessage{
		MessageID:     "orig-primary",
		ChatID:        "chat-pending-new",
		ChatType:      "group",
		UserID:        "user-1",
		Text:          "start this project",
		RootMessageID: "orig-primary",
	})

	binding := agentBindingForChat(a.State(), "group", "chat-pending-new")
	if binding == nil || binding.Status != state.AgentBindingStatusPending.String() || binding.PendingMessage == nil {
		t.Fatalf("pending binding = %+v", binding)
	}
	if binding.PendingMessage.Text != "start this project" || binding.PendingMessage.MessageID != "orig-primary" {
		t.Fatalf("pending message = %+v", binding.PendingMessage)
	}
	if cards := ff.replyCardsSnapshot(); len(cards) != 1 || !strings.Contains(cardMarkdownContent(t, cards[0]), "已暂存原消息") {
		t.Fatalf("pending cards = %+v", cards)
	}
}

func TestPendingBindingStoresAndReplaysOriginalGroupMessage(t *testing.T) {
	a, ff, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botOpenID = "bot-a-open"
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:         "binding-pending",
		FrontendID: "bot-a",
		ChatID:     "chat-pending",
		ChatType:   "group",
		Status:     state.AgentBindingStatusPending.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if _, err := setGroupPrimary(a, "group", "chat-pending", true); err != nil {
		t.Fatalf("setGroupPrimary() error = %v", err)
	}

	var methods []string
	var turnInputs []map[string]any
	fc.callHook = func(_ context.Context, method string, params any, out any) error {
		methods = append(methods, method)
		switch method {
		case "thread/start":
			result := out.(*codexrpc.ThreadStartResult)
			result.Thread.ID = "thread-pending"
			return nil
		case "turn/start":
			if got, ok := params.(map[string]any); ok {
				turnInputs, _ = got["input"].([]map[string]any)
			}
			result := out.(*codexrpc.TurnStartResult)
			result.Turn.ID = "turn-pending"
			return nil
		default:
			return nil
		}
	}

	original := &feishu.InboundMessage{
		MessageID:     "orig-1",
		ChatID:        "chat-pending",
		ChatType:      "group",
		UserID:        "user-1",
		Text:          "please inspect this project",
		RootMessageID: "orig-1",
	}
	a.HandleFeishuMessage(original)
	if len(methods) != 0 {
		t.Fatalf("pending binding should not start backend calls, got %+v", methods)
	}
	if sess := a.State().Session(a.configView().makeSessionKey(original)); sess != nil {
		t.Fatalf("pending binding should not create prompt session, got %+v", sess)
	}
	binding := agentBindingForChat(a.State(), "group", "chat-pending")
	if binding == nil || binding.PendingMessage == nil || binding.PendingMessage.Text != original.Text || binding.PendingMessage.MessageID != "orig-1" {
		t.Fatalf("pending message = %+v on binding %+v", func() *state.AgentBindingPendingMessage {
			if binding == nil {
				return nil
			}
			return binding.PendingMessage
		}(), binding)
	}
	if cards := ff.replyCardsSnapshot(); len(cards) != 1 || !strings.Contains(cardMarkdownContent(t, cards[0]), "已暂存原消息") {
		t.Fatalf("binding prompt cards = %+v", cards)
	}

	a.HandleFeishuMessage(&feishu.InboundMessage{
		MessageID:     "bind-1",
		ChatID:        "chat-pending",
		ChatType:      "group",
		UserID:        "user-1",
		Text:          "/workspace use default",
		RootMessageID: "bind-1",
		MentionedSelf: true,
	})
	a.waitAsync()

	if len(methods) != 2 || methods[0] != "thread/start" || methods[1] != "turn/start" {
		t.Fatalf("backend calls after binding = %+v, want replay thread/start then turn/start", methods)
	}
	if len(turnInputs) != 1 || turnInputs[0]["text"] != original.Text {
		t.Fatalf("replayed turn inputs = %+v, want original text", turnInputs)
	}
	binding = agentBindingForChat(a.State(), "group", "chat-pending")
	if binding == nil || binding.Status != state.AgentBindingStatusActive.String() || binding.WorkspaceID != "default" || binding.PendingMessage != nil {
		t.Fatalf("binding after replay = %+v", binding)
	}
	sess := a.State().Session(a.configView().makeSessionKey(original))
	if sess == nil || sess.BindingID != "binding-pending" || sess.WorkspaceID != "default" || sess.ActiveSubmissionID == "" {
		t.Fatalf("session after replay = %+v", sess)
	}
	sub := a.State().Submission(sess.ActiveSubmissionID)
	if sub == nil || sub.InputText != original.Text || sub.TriggerMessageID != "orig-1" || sub.BindingID != "binding-pending" {
		t.Fatalf("replayed submission = %+v", sub)
	}
}

func TestWorkspaceNewCreatesWorkspaceAndActivatesGroupConfig(t *testing.T) {
	a, _, _ := newTestApp(t)
	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-new", MessageID: "msg-new", UserID: "user-1"}
	cwd := t.TempDir() + "/client"

	if err := a.bindings.BindingCommands.commandWorkspace(msg, []string{"new", "client-x", cwd}); err != nil {
		t.Fatalf("/workspace new error = %v", err)
	}
	if ws := findWorkspaceForTest(a, "client-x"); ws == nil || ws.Cwd != cwd {
		t.Fatalf("created workspace = %+v", ws)
	}
	if binding := agentBindingForChat(a.State(), "group", "chat-new"); binding == nil || binding.WorkspaceID != "client-x" || binding.Status != state.AgentBindingStatusActive.String() {
		t.Fatalf("binding after new = %+v", binding)
	}
}

func TestWorkspaceNewWorktreeDefaultsAreGroupScoped(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botName = "Feidex Bot"
	initGitRepoForWorktreeTest(t, a.cfg.Workspaces[0].Cwd)

	for _, chatID := range []string{"chat-alpha", "chat-beta"} {
		msg := &feishu.InboundMessage{ChatType: "group", ChatID: chatID, MessageID: "msg-" + chatID, UserID: "user-1"}
		if err := a.bindings.BindingCommands.commandWorkspace(msg, []string{"new", "worktree"}); err != nil {
			t.Fatalf("/workspace new worktree(%s) error = %v", chatID, err)
		}
	}

	alpha := worktreePendingPayloadForChat(t, a, "chat-alpha")
	beta := worktreePendingPayloadForChat(t, a, "chat-beta")
	if alpha.WorkspaceID == "" || beta.WorkspaceID == "" || alpha.WorkspaceID == beta.WorkspaceID {
		t.Fatalf("workspace IDs should be populated and group-scoped: alpha=%+v beta=%+v", alpha, beta)
	}
	if alpha.BranchName == "" || beta.BranchName == "" || alpha.BranchName == beta.BranchName {
		t.Fatalf("branch names should be populated and group-scoped: alpha=%+v beta=%+v", alpha, beta)
	}
	if !strings.Contains(alpha.WorkspaceID, "feidex-bot") || !strings.Contains(beta.WorkspaceID, "feidex-bot") {
		t.Fatalf("workspace IDs should include bot-name-derived tokens: alpha=%q beta=%q", alpha.WorkspaceID, beta.WorkspaceID)
	}
	if strings.Contains(alpha.WorkspaceID, "chat-alpha") || strings.Contains(beta.WorkspaceID, "chat-beta") || strings.Contains(alpha.BranchName, "chat-alpha") || strings.Contains(beta.BranchName, "chat-beta") {
		t.Fatalf("worktree defaults should not expose chat IDs: alpha=%+v beta=%+v", alpha, beta)
	}
}

func TestWorkspaceWorktreeCardExplainsFormFields(t *testing.T) {
	a, _, _ := newTestApp(t)
	card := a.bindings.WorkspacePresentation.RenderWorkspaceWorktreeCard("feishu:chat:chat-1", "workspace-1", appworkspacecmd.WorktreePayload{
		BaseWorkspaceID: "default",
		BranchName:      "work/feidex-bot",
		WorkspaceID:     "feidex-bot",
		DirectoryName:   "feidex-bot",
	})
	body := cardMarkdownContent(t, card)
	for _, want := range []string{"下面三个输入框对应", "branch_name", "Git branch", "workspace_id", "Feidex 里显示和切换", "directory_name", "基准仓库同级目录"} {
		if !strings.Contains(body, want) {
			t.Fatalf("worktree card body missing %q:\n%s", want, body)
		}
	}
}

func TestWorkspaceNewWorktreeSubmitSwitchesPrivateWorkspace(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	ff.botName = "Feidex Bot"
	initGitRepoForWorktreeTest(t, a.cfg.Workspaces[0].Cwd)

	origWorktreeAdd := appworkspacecmd.GitWorktreeAdd
	defer func() { appworkspacecmd.GitWorktreeAdd = origWorktreeAdd }()
	var gotBranch string
	var gotTargetDir string
	appworkspacecmd.GitWorktreeAdd = func(_ context.Context, baseRepoRoot, branchName, targetDir string) error {
		if strings.TrimSpace(baseRepoRoot) == "" || strings.TrimSpace(branchName) == "" || strings.TrimSpace(targetDir) == "" {
			t.Fatalf("GitWorktreeAdd received empty args: base=%q branch=%q target=%q", baseRepoRoot, branchName, targetDir)
		}
		gotBranch = branchName
		gotTargetDir = targetDir
		return nil
	}

	msg := &feishu.InboundMessage{ChatType: "p2p", ChatID: "chat-private", MessageID: "msg-private", UserID: "user-1"}
	if err := a.bindings.WorkspaceConfiguration.CommandWorkspace(msg, []string{"new", "worktree"}, a.bindings.WorkspaceManagement); err != nil {
		t.Fatalf("/workspace new worktree(p2p) error = %v", err)
	}
	var pending *state.PendingRequest
	for _, req := range a.State().PendingRequests() {
		if req.Kind == "workspace_worktree" && strings.Contains(req.SessionKey, "chat-private") {
			pending = req
			break
		}
	}
	if pending == nil {
		t.Fatalf("missing p2p worktree pending; pending=%+v", a.State().PendingRequests())
	}
	payload := appworkspacecmd.WorktreePayloadFromPending(pending)
	resp, err := a.bindings.WorkspaceManagement.CompleteWorkspaceWorktreeSubmit(&feishu.CardAction{
		ActionValue: map[string]any{"request_id": pending.ID},
		UserID:      "user-1",
		ChatID:      "chat-private",
		MessageID:   pending.FeishuMsgID,
	})
	if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
		t.Fatalf("worktree submit(p2p) = %#v, %v", resp, err)
	}
	a.waitAsync()
	if gotBranch != payload.BranchName || gotTargetDir != payload.TargetDir {
		t.Fatalf("GitWorktreeAdd = branch %q target %q, want %q %q", gotBranch, gotTargetDir, payload.BranchName, payload.TargetDir)
	}
	if ws := findWorkspaceForTest(a, payload.WorkspaceID); ws == nil || strings.TrimSpace(ws.Cwd) != strings.TrimSpace(payload.TargetDir) {
		t.Fatalf("created private worktree workspace = %+v, payload=%+v", ws, payload)
	}
	if selected := a.bindings.WorkspaceSelection.Resolve(msg.ChatType, msg.ChatID, msg.UserID, a.State().Session(a.configView().makeSessionKey(msg))); selected != payload.WorkspaceID {
		t.Fatalf("p2p selected workspace = %q, want %q", selected, payload.WorkspaceID)
	}
}

func TestWorkspaceNewWorktreeSubmitActivatesOnlyCurrentGroupBinding(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	initGitRepoForWorktreeTest(t, a.cfg.Workspaces[0].Cwd)

	origWorktreeAdd := appworkspacecmd.GitWorktreeAdd
	defer func() { appworkspacecmd.GitWorktreeAdd = origWorktreeAdd }()
	var createdBranches []string
	appworkspacecmd.GitWorktreeAdd = func(_ context.Context, baseRepoRoot, branchName, targetDir string) error {
		if strings.TrimSpace(baseRepoRoot) == "" || strings.TrimSpace(branchName) == "" || strings.TrimSpace(targetDir) == "" {
			t.Fatalf("GitWorktreeAdd received empty args: base=%q branch=%q target=%q", baseRepoRoot, branchName, targetDir)
		}
		createdBranches = append(createdBranches, branchName)
		return nil
	}

	for _, chatID := range []string{"chat-a", "chat-b"} {
		msg := &feishu.InboundMessage{ChatType: "group", ChatID: chatID, MessageID: "msg-" + chatID, UserID: "user-1"}
		if err := a.bindings.BindingCommands.commandWorkspace(msg, []string{"new", "worktree"}); err != nil {
			t.Fatalf("/workspace new worktree(%s) error = %v", chatID, err)
		}
		pending := worktreePendingForChat(t, a, chatID)
		resp, err := a.bindings.BindingCommands.completeBindingWorkspaceWorktreeSubmit(&feishu.CardAction{
			ActionValue: map[string]any{"request_id": pending.ID},
			UserID:      "user-1",
			ChatID:      chatID,
			MessageID:   pending.FeishuMsgID,
		})
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
			t.Fatalf("worktree submit(%s) = %#v, %v", chatID, resp, err)
		}
		a.waitAsync()
	}

	if len(createdBranches) != 2 || createdBranches[0] == createdBranches[1] {
		t.Fatalf("created branches = %+v, want two distinct group-scoped branches", createdBranches)
	}
	bindA := agentBindingForChat(a.State(), "group", "chat-a")
	bindB := agentBindingForChat(a.State(), "group", "chat-b")
	if bindA == nil || bindB == nil || bindA.WorkspaceID == "" || bindB.WorkspaceID == "" || bindA.WorkspaceID == bindB.WorkspaceID {
		t.Fatalf("group bindings should point at distinct worktree workspaces: a=%+v b=%+v", bindA, bindB)
	}
	if selected := a.configView().defaultWorkspaceID(); selected != "default" {
		t.Fatalf("group worktree submit should not switch global default workspace, got %q", selected)
	}
}

func initGitRepoForWorktreeTest(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Skipf("git init unavailable for worktree test: %v", err)
	}
}

func worktreePendingForChat(t *testing.T, a *Frontend, chatID string) *state.PendingRequest {
	t.Helper()
	for _, pending := range a.State().PendingRequests() {
		if pending.Kind == "workspace_worktree" && strings.Contains(pending.SessionKey, chatID) {
			return pending
		}
	}
	t.Fatalf("missing workspace_worktree pending for chat %q; pending=%+v", chatID, a.State().PendingRequests())
	return nil
}

func worktreePendingPayloadForChat(t *testing.T, a *Frontend, chatID string) appworkspacecmd.WorktreePayload {
	t.Helper()
	return appworkspacecmd.WorktreePayloadFromPending(worktreePendingForChat(t, a, chatID))
}

func TestBindingOverridesCodexThreadAndTurnStart(t *testing.T) {
	a, _, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	a.cfg.Codex.Model = "gpt-5-global"
	a.cfg.Codex.ReasoningEffort = "medium"
	a.cfg.Workspaces[0].ApprovalPolicy = "on-request"
	a.cfg.Workspaces[0].SandboxMode = "workspace-write"
	a.cfg.Workspaces[0].MultiAgentMode = "explicitRequestOnly"

	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:                      "binding-client",
		FrontendID:              "bot-a",
		ChatID:                  "chat-1",
		ChatType:                "group",
		WorkspaceID:             "default",
		ModelOverride:           "gpt-5-binding",
		ReasoningEffortOverride: "high",
		ServiceTierOverride:     appservicetiercmd.ServiceTierFast,
		SandboxModeOverride:     "read-only",
		ApprovalPolicyOverride:  "never",
		MultiAgentModeOverride:  "proactive",
		Status:                  state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	sessionKey := "feishu:frontend:bot-a:chat:chat-1"
	subID, err := a.store.CreateSubmission(&domainsubmission.Submission{
		SessionKey:       sessionKey,
		BindingID:        "binding-client",
		WorkspaceID:      "default",
		UserID:           "user-1",
		ChatID:           "chat-1",
		TriggerMessageID: "trigger-1",
		InputText:        "hello binding",
		Status:           domainsubmission.SubmissionStatusQueued.String(),
	})
	if err != nil {
		t.Fatalf("CreateSubmission() error = %v", err)
	}
	if err := a.store.UpsertSession(&conversation.Session{
		Key:           sessionKey,
		BindingID:     "binding-client",
		WorkspaceID:   "",
		ChatID:        "chat-1",
		ChatType:      "group",
		RootMessageID: "root-1",
		Queue:         []string{subID},
		Status:        conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}

	var threadParams map[string]any
	var turnParams map[string]any
	fc.callHook = func(_ context.Context, method string, params any, out any) error {
		switch method {
		case "thread/start":
			threadParams, _ = params.(map[string]any)
			result := out.(*codexrpc.ThreadStartResult)
			result.Thread.ID = "thread-binding"
			return nil
		case "turn/start":
			turnParams, _ = params.(map[string]any)
			result := out.(*codexrpc.TurnStartResult)
			result.Turn.ID = "turn-binding"
			return nil
		default:
			return nil
		}
	}

	if err := startNextSubmission(a.bindings.Submissions, sessionKey); err != nil {
		t.Fatalf("startNextSubmission() error = %v", err)
	}
	if threadParams == nil || turnParams == nil {
		t.Fatalf("captured params = thread:%+v turn:%+v", threadParams, turnParams)
	}
	if got, _ := threadParams["model"].(string); got != "gpt-5-binding" {
		t.Fatalf("thread/start model = %q, want binding override", got)
	}
	if got, _ := threadParams["approvalPolicy"].(string); got != "never" {
		t.Fatalf("thread/start approvalPolicy = %q, want never", got)
	}
	if got, _ := threadParams["sandbox"].(string); got != "read-only" {
		t.Fatalf("thread/start sandbox = %q, want read-only", got)
	}
	if got, _ := threadParams["serviceTier"].(string); got != appservicetiercmd.ServiceTierFast {
		t.Fatalf("thread/start serviceTier = %q, want fast", got)
	}
	if got, _ := turnParams["model"].(string); got != "gpt-5-binding" {
		t.Fatalf("turn/start model = %q, want binding override", got)
	}
	if got, _ := turnParams["effort"].(string); got != "high" {
		t.Fatalf("turn/start effort = %q, want high", got)
	}
	if got, _ := turnParams["approvalPolicy"].(string); got != "never" {
		t.Fatalf("turn/start approvalPolicy = %q, want never", got)
	}
	if got, _ := turnParams["sandboxPolicy"].(map[string]any); got["type"] != "readOnly" {
		t.Fatalf("turn/start sandboxPolicy = %+v, want readOnly", got)
	}
	if got, _ := turnParams["serviceTier"].(string); got != appservicetiercmd.ServiceTierFast {
		t.Fatalf("turn/start serviceTier = %q, want fast", got)
	}
	if got, _ := turnParams["multiAgentMode"].(string); got != "proactive" {
		t.Fatalf("turn/start multiAgentMode = %q, want proactive", got)
	}
}

func TestMenuIncludesCurrentBotBindingWithoutBotSelector(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "default"
	recomposeTestApp(a)
	p2pRoot := renderCommandMenuCard(a, "feishu:frontend:default:chat:chat-1")
	p2pLabels := cardButtonLabelsByAction(p2pRoot)
	if got := p2pLabels["menu.current_bot"]; got != "" {
		t.Fatalf("p2p root menu labels = %+v, want no current bot", p2pLabels)
	}

	sessionKey := "feishu:frontend:default:chat:chat-1"
	root := renderCommandMenuCard(a, sessionKey)
	labels := cardButtonLabelsByAction(root)
	if got := labels["menu.current_bot"]; got != "" {
		t.Fatalf("group root menu labels = %+v, want no current bot", labels)
	}
	if got := labels["menu.workspace"]; !strings.Contains(got, "工作区管理") {
		t.Fatalf("group root menu labels = %+v, want workspace management", labels)
	}
	if err := a.State().SaveAgentBinding(&state.AgentBinding{ID: defaultBindingID("default", "group", "chat-1"), FrontendID: "default", ChatType: "group", ChatID: "chat-1", WorkspaceID: "default", Status: state.AgentBindingStatusActive.String()}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	workspaceMenu := a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard(sessionKey)
	menuLabels := cardButtonLabelsByAction(workspaceMenu)
	for _, wantAction := range []string{"workspace.new", "workspace.clone", "workspace.worktree", "workspace.sandbox.menu", "workspace.policy.menu", "workspace.multiagent.menu", "workspace.binding.unbind"} {
		if got := menuLabels[wantAction]; got == "" {
			t.Fatalf("workspace menu labels = %+v, want action %q", menuLabels, wantAction)
		}
	}
	if got := menuLabels["workspace.delete.menu"]; got != "" {
		t.Fatalf("group workspace menu exposed deletion action: %q", got)
	}
	for _, oldAction := range []string{"menu.current_bot", "menu.binding", "bind.choose", "bind.use", "current_workspace.choose", "current_workspace.use"} {
		if got := menuLabels[oldAction]; got != "" {
			t.Fatalf("workspace menu exposed old action %q as %q", oldAction, got)
		}
	}
	body := cardMarkdownContent(t, workspaceMenu)
	if strings.Contains(body, "target_bot") || strings.Contains(body, "选择 Bot") || strings.Contains(strings.ToLower(body), "binding") || strings.Contains(body, "component") {
		t.Fatalf("workspace menu should not expose bot selector or old binding terms: %q", body)
	}

	workspaceCard := a.bindings.BindingCommands.renderBindingStatusCard(sessionKey, agentBindingForChat(a.State(), "group", "chat-1"))
	workspaceLabels := cardButtonLabelsByAction(workspaceCard)
	for _, oldAction := range []string{"menu.current_bot", "menu.binding", "bind.choose", "bind.use", "current_workspace.choose", "current_workspace.use"} {
		if got := workspaceLabels[oldAction]; got != "" {
			t.Fatalf("workspace card exposed old action %q as %q", oldAction, got)
		}
	}
	if got := workspaceLabels["workspace.use.existing"]; !strings.Contains(got, "default") {
		t.Fatalf("workspace card labels = %+v, want workspace.use.existing", workspaceLabels)
	}
	// The back control targets the declared parent (menu.root) instead of the
	// page's own action.
	if got := workspaceLabels["menu.root"]; !strings.Contains(got, feishu.MenuBackButtonText) {
		t.Fatalf("workspace card labels = %+v, want menu.root", workspaceLabels)
	}
}

func TestGroupModelMenuActionsRenderModelCardsNotWorkspace(t *testing.T) {
	a, _, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)

	fc.callHook = func(_ context.Context, method string, _ any, out any) error {
		switch method {
		case "model/list":
			*out.(*catalog.ModelListResult) = catalog.ModelListResult{Data: []catalog.ModelListEntry{{
				ID:                     "gpt-5",
				DisplayName:            "GPT-5",
				DefaultReasoningEffort: "medium",
				SupportedReasoningEfforts: []catalog.ModelReasoningEffortEntry{
					{ReasoningEffort: "low"},
					{ReasoningEffort: "medium"},
					{ReasoningEffort: "high"},
				},
				IsDefault: true,
			}}}
		}
		return nil
	}

	sessionKey := "feishu:frontend:bot-a:chat:chat-model-menu"
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          "binding-model-menu",
		FrontendID:  "bot-a",
		ChatID:      "chat-model-menu",
		ChatType:    "group",
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}

	// menu.group.model 现在直接打开模型配置页面，不再显示中间菜单
	parentResp, err := newMenuActionService(a).completeMenuGroupModel(&feishu.CardAction{ActionValue: map[string]any{"session_key": sessionKey}, UserID: "user-1", ChatID: "chat-model-menu", MessageID: "card-parent"}, sessionKey)
	if err != nil || parentResp == nil || parentResp.Card == nil {
		t.Fatalf("completeMenuGroupModel() = %#v, %v", parentResp, err)
	}
	parentCard := parentResp.Card.Data.(map[string]any)
	parentBody := cardMarkdownContent(t, parentCard)
	// 验证直接返回的是模型配置页面
	if !strings.Contains(parentBody, "选择模型") || strings.Contains(parentBody, "工作区管理") || strings.Contains(parentBody, "当前工作区") {
		t.Fatalf("group model config body = %q", parentBody)
	}
	if selects := cardSelectStaticForTest(parentCard); len(selects) != 2 {
		t.Fatalf("group model config selects = %d, want 2", len(selects))
	}

	// 验证 menu.model 也能正常工作
	modelResp, err := newCardActionService(a).dispatch(&feishu.CardAction{ActionValue: map[string]any{"action": "menu.model", "session_key": sessionKey}, UserID: "user-1", ChatID: "chat-model-menu", MessageID: "card-model"})
	if err != nil || modelResp == nil || modelResp.Card == nil {
		t.Fatalf("dispatch(menu.model) = %#v, %v", modelResp, err)
	}
	modelCard := modelResp.Card.Data.(map[string]any)
	modelBody := cardMarkdownContent(t, modelCard)
	if !strings.Contains(modelBody, "选择模型") || strings.Contains(modelBody, "工作区管理") || strings.Contains(modelBody, "当前工作区") {
		t.Fatalf("group model config body = %q", modelBody)
	}
	if selects := cardSelectStaticForTest(modelCard); len(selects) != 2 {
		t.Fatalf("group model config selects = %d, want 2", len(selects))
	}

	fastResp, err := newCardActionService(a).dispatch(&feishu.CardAction{ActionValue: map[string]any{"action": "menu.fast", "session_key": sessionKey}, UserID: "user-1", ChatID: "chat-model-menu", MessageID: "card-fast"})
	if err != nil || fastResp == nil || fastResp.Card == nil {
		t.Fatalf("dispatch(menu.fast) = %#v, %v", fastResp, err)
	}
	fastBody := cardMarkdownContent(t, fastResp.Card.Data.(map[string]any))
	if !strings.Contains(fastBody, "当前群内响应速度") || strings.Contains(fastBody, "工作区管理") || strings.Contains(fastBody, "当前工作区") {
		t.Fatalf("group fast body = %q", fastBody)
	}
}

func TestGroupThreadMenuUsesChatScopedActiveSessionInCurrentGroupBinding(t *testing.T) {
	a, _, fc := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	chatID := "chat-thread-menu"
	bindingID := "binding-thread-menu"
	menuKey := "feishu:frontend:bot-a:chat:" + chatID
	activeKey := menuKey
	foreignFrontendKey := "feishu:frontend:bot-b:chat:" + chatID
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          bindingID,
		FrontendID:  "bot-a",
		ChatID:      chatID,
		ChatType:    "group",
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	for _, sess := range []*conversation.Session{
		{Key: activeKey, BindingID: bindingID, WorkspaceID: "default", ChatID: chatID, ChatType: "group", RootMessageID: "root-active", ActiveThreadID: "12345678abcdef", ActiveThreadWorkspaceID: "default", ActiveThreadName: "Active Thread", ActiveThreadPreview: "active preview", ActiveThreadSandboxMode: "workspace-write", ActiveThreadApprovalPolicy: "on-request", ActiveThreadMultiAgentMode: "proactive", Status: conversation.SessionStatusIdle.String()},
		{Key: foreignFrontendKey, BindingID: bindingID, WorkspaceID: "default", ChatID: chatID, ChatType: "group", RootMessageID: "root-foreign-frontend", ActiveThreadID: "eeeeeeeeeeeeeeee", ActiveThreadWorkspaceID: "default", Status: conversation.SessionStatusIdle.String()},
	} {
		if err := a.store.UpsertSession(sess); err != nil {
			t.Fatalf("UpsertSession(%s) error = %v", sess.Key, err)
		}
	}
	fc.callHook = func(_ context.Context, method string, _ any, out any) error {
		if method != "thread/list" {
			t.Fatalf("unexpected method: %s", method)
		}
		*out.(*codexrpc.ThreadListResult) = codexrpc.ThreadListResult{Data: []codexrpc.ThreadListEntry{
			{ID: "12345678abcdef", Name: "Active Thread", Preview: "active preview", UpdatedAt: 20, Cwd: a.cfg.Workspaces[0].Cwd},
			{ID: "older-thread", Name: "Older", Preview: "older preview", UpdatedAt: 10, Cwd: a.cfg.Workspaces[0].Cwd},
		}}
		return nil
	}

	if got := threadMenuEffectiveSessionKey(a.configView().normalizeSessionKey, a.bindings.BindingCommands.scope, a.bindings.ConversationQuery, menuKey); got != activeKey {
		t.Fatalf("threadMenuEffectiveSessionKey() = %q, want %q", got, activeKey)
	}
	card, ok := newMenuActionService(a).renderMenuNodeCard("menu.thread", menuKey)
	if !ok {
		t.Fatal("renderMenuNodeCard(menu.thread) should succeed")
	}
	body := cardMarkdownContent(t, card)
	if !strings.Contains(body, "`12345678abcdef`") || strings.Contains(body, "ffffffff") || strings.Contains(body, "eeeeeeee") {
		t.Fatalf("group thread menu body = %q", body)
	}
	labels := cardButtonLabelsByAction(card)
	for _, actionName := range []string{"thread.fork.start", "thread.sandbox.menu", "thread.policy.menu", "thread.multiagent.menu"} {
		if labels[actionName] == "" {
			t.Fatalf("group thread menu labels = %+v, want action %q", labels, actionName)
		}
	}
	for _, actionName := range []string{"thread.new.start", "thread.fork.start", "thread.sandbox.menu", "thread.policy.menu", "thread.multiagent.menu", "menu.root"} {
		value := firstCardActionValueForTest(card, actionName)
		if value == nil {
			t.Fatalf("missing card action value for %q in %+v", actionName, cardButtonsForTest(card))
		}
		if got, _ := value["session_key"].(string); got != activeKey {
			t.Fatalf("action %q session_key = %q, want %q", actionName, got, activeKey)
		}
	}
	selectValue := firstCardSelectActionValueForTest(card, "thread_resume_select")
	if selectValue == nil {
		t.Fatalf("missing thread resume select in %+v", cardSelectStaticForTest(card))
	}
	if got, _ := selectValue["session_key"].(string); got != activeKey {
		t.Fatalf("thread resume select session_key = %q, want %q", got, activeKey)
	}
	if got := threadMenuEffectiveSessionKey(nil, bindingSessionScope{}, appconversation.Query{}, menuKey); got != menuKey {
		t.Fatalf("nil app effective session key = %q, want original", got)
	}
}

func TestGroupClaudeSessionMenuUsesChatScopedActiveSessionInCurrentGroupBinding(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	a.cfg.Feishu.Backend = domainbackend.BackendClaude
	selectBackendForTest(a, domainbackend.BackendClaude)
	runtimeViewOf(a.runtimeOwner).setCodex(nil)
	runtimeViewOf(a.runtimeOwner).setClaudeCore(&fakeClaudeCore{})
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	sessionID := "12345678abcdef-claude"
	writeClaudeSessionFixture(t, configDir, a.cfg.Workspaces[0].Cwd, sessionID, "Claude Session", "continue work", time.Unix(100, 0))
	chatID := "chat-claude-menu"
	bindingID := "binding-claude-menu"
	menuKey := "feishu:frontend:bot-a:chat:" + chatID
	activeKey := menuKey
	if err := a.State().SaveAgentBinding(&state.AgentBinding{ID: bindingID, FrontendID: "bot-a", ChatID: chatID, ChatType: "group", WorkspaceID: "default", Status: state.AgentBindingStatusActive.String()}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	for _, sess := range []*conversation.Session{
		{Key: activeKey, BindingID: bindingID, WorkspaceID: "default", ChatID: chatID, ChatType: "group", RootMessageID: "root-active", ActiveThreadID: sessionID, ActiveThreadWorkspaceID: "default", ActiveThreadName: "Claude Session", ActiveThreadPreview: "continue work", Status: conversation.SessionStatusIdle.String()},
	} {
		if err := a.store.UpsertSession(sess); err != nil {
			t.Fatalf("UpsertSession(%s) error = %v", sess.Key, err)
		}
	}

	if got := threadMenuEffectiveSessionKey(a.configView().normalizeSessionKey, a.bindings.BindingCommands.scope, a.bindings.ConversationQuery, menuKey); got != activeKey {
		t.Fatalf("threadMenuEffectiveSessionKey() = %q, want %q", got, activeKey)
	}
	card, ok := newMenuActionService(a).renderMenuNodeCard("menu.thread", menuKey)
	if !ok {
		t.Fatal("renderMenuNodeCard(menu.thread) should succeed")
	}
	body := cardMarkdownContent(t, card)
	if !strings.Contains(body, "`"+sessionID+"`") {
		t.Fatalf("group Claude session menu body = %q", body)
	}
	labels := cardButtonLabelsByAction(card)
	for _, actionName := range []string{"thread.fork.start", "thread.permission_mode.menu"} {
		if labels[actionName] == "" {
			t.Fatalf("group Claude session menu labels = %+v, want action %q", labels, actionName)
		}
	}
	for _, actionName := range []string{"thread.sandbox.menu", "thread.policy.menu", "thread.multiagent.menu"} {
		if labels[actionName] != "" {
			t.Fatalf("group Claude session menu labels = %+v, should not include %q", labels, actionName)
		}
	}
	for _, actionName := range []string{"thread.new.start", "thread.fork.start", "thread.permission_mode.menu", "menu.root"} {
		value := firstCardActionValueForTest(card, actionName)
		if value == nil {
			t.Fatalf("missing card action value for %q in %+v", actionName, cardButtonsForTest(card))
		}
		if got, _ := value["session_key"].(string); got != activeKey {
			t.Fatalf("action %q session_key = %q, want %q", actionName, got, activeKey)
		}
	}
	selectValue := firstCardSelectActionValueForTest(card, "thread_resume_select")
	if selectValue == nil {
		t.Fatalf("missing Claude session resume select in %+v", cardSelectStaticForTest(card))
	}
	if got, _ := selectValue["session_key"].(string); got != activeKey {
		t.Fatalf("Claude session resume select session_key = %q, want %q", got, activeKey)
	}
	if selects := cardSelectStaticForTest(card); len(selects) != 1 {
		t.Fatalf("group Claude session menu selects = %+v, want 1", selects)
	}
}

func TestGroupBindingScopedCommandsUpdateBindingNotGlobalState(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	a.cfg.Codex.Model = "gpt-global"
	a.cfg.Codex.ReasoningEffort = "medium"
	a.cfg.Workspaces[0].SandboxMode = "workspace-write"
	a.cfg.Workspaces[0].ApprovalPolicy = "on-request"
	a.cfg.Workspaces[0].MultiAgentMode = "explicitRequestOnly"
	a.cfg.Workspaces = append(a.cfg.Workspaces, config.Workspace{ID: "server", Cwd: t.TempDir(), SandboxMode: "workspace-write", ApprovalPolicy: "on-request", MultiAgentMode: "explicitRequestOnly"})

	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-bind-cmd", MessageID: "msg-bind-cmd", UserID: "user-1"}
	msg.Text = "/workspace use default"
	if err := a.bindings.Commands.Handle(msg, msg.Text); err != nil {
		t.Fatalf("/workspace use default error = %v", err)
	}
	commands := []string{
		"/workspace use server",
		"/model set gpt-binding",
		"/model effort high",
		"/effort low",
		"/fast fast",
		"/workspace sandbox read-only",
		"/workspace policy never",
		"/workspace multiagent proactive",
		"/workspace permissions acceptEdits",
	}
	for _, raw := range commands {
		msg.Text = raw
		msg.MessageID = strings.ReplaceAll(strings.TrimPrefix(raw, "/"), " ", "-")
		if err := a.bindings.Commands.Handle(msg, raw); err != nil {
			t.Fatalf("HandleInboundCommand(%q) error = %v", raw, err)
		}
	}
	binding := agentBindingForChat(a.State(), "group", "chat-bind-cmd")
	if binding == nil {
		t.Fatal("binding disappeared")
	}
	if binding.WorkspaceID != "server" || binding.ModelOverride != "gpt-binding" || binding.ReasoningEffortOverride != "low" {
		t.Fatalf("binding command overrides = %+v", binding)
	}
	if binding.ServiceTierOverride != appservicetiercmd.ServiceTierFast || binding.SandboxModeOverride != "read-only" || binding.ApprovalPolicyOverride != "never" || binding.MultiAgentModeOverride != "proactive" || binding.ClaudePermissionMode != "acceptEdits" {
		t.Fatalf("binding runtime overrides = %+v", binding)
	}
	if a.cfg.Codex.Model != "gpt-global" || a.cfg.Codex.ReasoningEffort != "medium" {
		t.Fatalf("global codex config changed = %+v", a.cfg.Codex)
	}
	if ws := findWorkspaceForTest(a, "default"); ws == nil || ws.SandboxMode != "workspace-write" || ws.ApprovalPolicy != "on-request" || ws.MultiAgentMode != "explicitRequestOnly" {
		t.Fatalf("workspace defaults changed = %+v", ws)
	}
}

func TestGroupWorkspaceCommandCreatesBindingWithoutConfiguredBackend(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	selectBackendForTest(a, "")
	a.cfg.Feishu.Backend = ""

	msg := &feishu.InboundMessage{ChatType: "group", ChatID: "chat-no-backend", MessageID: "msg-workspace", UserID: "user-1", Text: "/workspace"}
	if err := a.bindings.Commands.Handle(msg, msg.Text); err != nil {
		t.Fatalf("group /workspace without backend error = %v", err)
	}
	binding := agentBindingForChat(a.State(), "group", "chat-no-backend")
	if binding == nil || binding.Status != state.AgentBindingStatusPending.String() {
		t.Fatalf("binding after group /workspace without backend = %+v", binding)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("reply cards = %d, want 1", len(cards))
	}
	body := cardMarkdownContent(t, cards[0])
	if strings.Contains(strings.ToLower(body), "binding") || strings.Contains(body, "component") || strings.Contains(body, "当前 frontend 还没有设置 backend") {
		t.Fatalf("group workspace card leaked old/onboarding terms: %q", body)
	}
	if !strings.Contains(body, "工作区管理") || !strings.Contains(body, "当前工作区: (未配置)") {
		t.Fatalf("group workspace card body = %q, want workspace management card", body)
	}

	p2pMsg := &feishu.InboundMessage{ChatType: "p2p", ChatID: "p2p-no-backend", MessageID: "msg-p2p", UserID: "user-1", Text: "/workspace"}
	if err := a.bindings.Commands.Handle(p2pMsg, p2pMsg.Text); err != nil {
		t.Fatalf("p2p /workspace without backend error = %v", err)
	}
	cards = ff.replyCardsSnapshot()
	if len(cards) != 2 {
		t.Fatalf("reply cards after p2p /workspace = %d, want 2", len(cards))
	}
	if body := cardMarkdownContent(t, cards[1]); !strings.Contains(body, "当前 frontend 还没有设置 backend") {
		t.Fatalf("p2p /workspace should keep backend-selection behavior, got %q", body)
	}
}

func TestGroupHelpScopesWorkspaceAndModelWithoutBindingTerms(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	groupKey := "feishu:frontend:bot-a:chat:chat-help"
	if err := a.State().SaveAgentBinding(&state.AgentBinding{ID: defaultBindingID("bot-a", "group", "chat-help"), FrontendID: "bot-a", ChatType: "group", ChatID: "chat-help", WorkspaceID: "default", Status: state.AgentBindingStatusActive.String()}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	groupHelp := renderHelpBodyForSession(a.bindings.BindingCommands.scope, domainbackend.BackendCodex, groupKey)
	for _, banned := range []string{"/" + "bind", "binding", "Binding", "component", "/workspace delete", "/model plan"} {
		if strings.Contains(groupHelp, banned) {
			t.Fatalf("group help should hide %q, got %q", banned, groupHelp)
		}
	}
	for _, want := range []string{"/workspace use ID", "当前 Bot 在本群内使用", "/model set <model-id>", "当前 Bot 在本群内的 model 覆盖", "/primary on"} {
		if !strings.Contains(groupHelp, want) {
			t.Fatalf("group help = %q, want %q", groupHelp, want)
		}
	}

	p2pHelp := renderHelpBodyForSession(a.bindings.BindingCommands.scope, domainbackend.BackendCodex, "feishu:frontend:bot-a:chat:p2p-help")
	for _, want := range []string{"直接设置 Bot 默认 model。", "/workspace delete ID", "/model plan"} {
		if !strings.Contains(p2pHelp, want) {
			t.Fatalf("p2p help changed unexpectedly: %q, want %q", p2pHelp, want)
		}
	}
}

func TestGroupBindingScopedCardActionsUpdateBindingNotSession(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	a.cfg.Workspaces = append(a.cfg.Workspaces, config.Workspace{ID: "server", Cwd: t.TempDir()})
	sessionKey := "feishu:frontend:bot-a:chat:chat-card"
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          "binding-card",
		FrontendID:  "bot-a",
		ChatID:      "chat-card",
		ChatType:    "group",
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if err := a.store.UpsertSession(&conversation.Session{Key: sessionKey, ChatID: "chat-card", ChatType: "group", WorkspaceID: "default"}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}

	actions := []feishu.CardAction{
		{ActionValue: map[string]any{"action": "workspace.use.select", "session_key": sessionKey}, Option: "server", UserID: "user-1", ChatID: "chat-card", MessageID: "card-1"},
		{ActionValue: map[string]any{"action": "model.config.set_model", "session_key": sessionKey, "model_id": "gpt-card"}, UserID: "user-1", ChatID: "chat-card", MessageID: "card-2"},
		{ActionValue: map[string]any{"action": "model.config.set_effort", "session_key": sessionKey, "reasoning_effort": "high"}, UserID: "user-1", ChatID: "chat-card", MessageID: "card-3"},
		{ActionValue: map[string]any{"action": "service_tier.set", "session_key": sessionKey, "service_tier": appservicetiercmd.ServiceTierFast}, UserID: "user-1", ChatID: "chat-card", MessageID: "card-4"},
		{ActionValue: map[string]any{"action": "workspace.sandbox.set", "session_key": sessionKey, "sandbox_mode": "read-only"}, UserID: "user-1", ChatID: "chat-card", MessageID: "card-5"},
		{ActionValue: map[string]any{"action": "workspace.policy.set", "session_key": sessionKey, "approval_policy": "never"}, UserID: "user-1", ChatID: "chat-card", MessageID: "card-6"},
	}
	for _, action := range actions {
		resp, err := newCardActionService(a).dispatch(&action)
		if err != nil || resp == nil || resp.Toast == nil {
			t.Fatalf("dispatch(%v) = %#v, %v", action.ActionValue["action"], resp, err)
		}
	}
	binding := agentBindingForChat(a.State(), "group", "chat-card")
	if binding == nil {
		t.Fatal("binding disappeared")
	}
	if binding.WorkspaceID != "server" || binding.ModelOverride != "gpt-card" || binding.ReasoningEffortOverride != "high" || binding.ServiceTierOverride != appservicetiercmd.ServiceTierFast || binding.SandboxModeOverride != "read-only" || binding.ApprovalPolicyOverride != "never" {
		t.Fatalf("binding after card actions = %+v", binding)
	}
	if sess := a.State().Session(sessionKey); sess == nil || sess.WorkspaceID != "default" {
		t.Fatalf("session workspace changed = %+v", sess)
	}
}

func TestWorkspaceDeletionBlockedWhenReferencedByLocalBinding(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.frontendID = "bot-a"
	recomposeTestApp(a)
	a.cfg.Workspaces = append(a.cfg.Workspaces, config.Workspace{ID: "bound", Cwd: t.TempDir()})
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          "binding-bound",
		FrontendID:  "bot-a",
		ChatID:      "chat-bound",
		ChatType:    "group",
		WorkspaceID: "bound",
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	err := a.bindings.WorkspaceConfiguration.ValidateWorkspaceDeletion("sess-1", "bound")
	if err == nil || !strings.Contains(err.Error(), "当前 Bot 工作区配置") {
		t.Fatalf("ValidateWorkspaceDeletion(bound) error = %v, want group workspace guard", err)
	}
}

func findWorkspaceForTest(a *Frontend, id string) *config.Workspace {
	return config.FindWorkspace(a.cfg, id)
}

func TestGroupModelSetSavesClaudeModelForNextTurn(t *testing.T) {
	a, _, _ := newTestApp(t)
	selectBackendForTest(a, domainbackend.BackendClaude)
	a.frontendID = "claude-test"
	recomposeTestApp(a)
	a.cfg.Feishu.Backend = domainbackend.BackendClaude
	a.cfg.Claude.Model = "opus"
	claude := &fakeClaudeCore{setModelApplied: true}
	runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)

	const chatID = "chat-hot-apply"
	sessionKey := "feishu:frontend:" + a.frontendID + ":chat:" + chatID
	bindingID := defaultBindingID(a.FrontendID(), "group", chatID)
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          bindingID,
		FrontendID:  a.frontendID,
		ChatID:      chatID,
		ChatType:    "group",
		WorkspaceID: a.cfg.Workspaces[0].ID,
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
	if err := a.store.UpsertSession(&conversation.Session{
		Key:         sessionKey,
		BindingID:   bindingID,
		ChatID:      chatID,
		ChatType:    "group",
		WorkspaceID: a.cfg.Workspaces[0].ID,
		Status:      conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}

	resp, err := a.bindings.BindingCommands.completeBindingModelSet(&feishu.CardAction{
		ActionValue: map[string]any{"session_key": sessionKey},
	}, sessionKey, "claude-fable-5")
	if err != nil {
		t.Fatalf("completeBindingModelSet() error = %v", err)
	}
	if resp == nil || resp.Toast == nil || !strings.Contains(resp.Toast.Content, "下一轮启动前应用") {
		t.Fatalf("completeBindingModelSet() toast = %#v, want deferred application", resp)
	}
	binding := agentBindingForChat(a.State(), "group", chatID)
	if binding == nil || binding.ModelOverride != "claude-fable-5" {
		t.Fatalf("group binding = %+v, want the Claude model override", binding)
	}
	if len(claude.setModelCalls) != 0 {
		t.Fatalf("Claude SetModel calls = %+v, want no apply during save", claude.setModelCalls)
	}

	// Clearing the override also waits for the next turn boundary.
	msg := &feishu.InboundMessage{
		SessionKey:    sessionKey,
		ChatID:        chatID,
		ChatType:      "group",
		MessageID:     "msg-hot-apply",
		RootMessageID: "msg-hot-apply",
		UserID:        "user-1",
		Text:          "/model set default",
	}
	if err := a.bindings.BindingCommands.commandCurrentBotGroupConfig(msg, []string{"model", "default"}); err != nil {
		t.Fatalf("commandCurrentBotGroupConfig() error = %v", err)
	}
	if binding := agentBindingForChat(a.State(), "group", chatID); binding == nil || binding.ModelOverride != "" {
		t.Fatalf("group binding after clear = %+v, want an empty override", binding)
	}
	if len(claude.setModelCalls) != 0 {
		t.Fatalf("Claude SetModel calls = %+v, want no apply during clear", claude.setModelCalls)
	}
}
