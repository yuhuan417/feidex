package feishuapp

import (
	domainbackend "feidex/internal/domain/backend"
	domainsubmission "feidex/internal/domain/submission"

	appdebugviewcmd "feidex/internal/adapter/feishu/debugviewcmd"

	appfeishuwrap "feidex/internal/adapter/feishu/feishuwrap"

	"context"
	appservicetiercmd "feidex/internal/adapter/feishu/servicetier"
	"feidex/internal/domain/conversation"
	"io"
	"log/slog"
	"strings"
	"testing"

	"feidex/internal/codexrpc"
	"feidex/internal/config"
	"feidex/internal/feishu"
	"feidex/internal/logcontrol"
	"feidex/internal/state"
)

func testCodexConfig() *config.Config {
	cfg := config.Default()
	cfg.Feishu.Backend = domainbackend.BackendCodex
	return cfg
}

func TestCommandNewRejectsRunningTurn(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	a := prepareTestApp(&Frontend{store: store})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:            "feishu:chat:chat",
		WorkspaceID:    "default",
		ActiveThreadID: "thread-1",
		ActiveTurnID:   "turn-1",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	err = a.bindings.ThreadMenu.CommandThreadsNew(&feishu.InboundMessage{
		ChatID:   "chat",
		ChatType: "p2p",
		UserID:   "user",
	})
	if err == nil {
		t.Fatal("expected running turn to block /new")
	}
	if !strings.Contains(err.Error(), "仍在运行") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHandleCommandStopClearsQueuedInputsBeforeInterrupt(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	a := prepareTestApp(&Frontend{store: store, cfg: testCodexConfig(), runtimeOwner: testOwnerWithCodex(codexrpc.New(config.CodexConfig{}))})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:            "feishu:chat:chat",
		WorkspaceID:    "default",
		ActiveThreadID: "thread-1",
		ActiveTurnID:   "turn-1",
		Queue:          []string{"sub-queued"},
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	if _, err := a.store.CreateSubmission(&domainsubmission.Submission{
		ID:               "sub-queued",
		SessionKey:       "feishu:chat:chat",
		WorkspaceID:      "default",
		TriggerMessageID: "msg-queued",
		SourceMessageIDs: []string{"msg-queued"},
		Status:           "queued",
	}); err != nil {
		t.Fatalf("create submission: %v", err)
	}

	err = a.bindings.Commands.Handle(&feishu.InboundMessage{
		ChatID:   "chat",
		ChatType: "p2p",
		UserID:   "user",
	}, "/stop")
	if err == nil {
		t.Fatal("expected /stop to route to interrupt command")
	}
	if !strings.Contains(err.Error(), "client not started") {
		t.Fatalf("unexpected /stop error: %v", err)
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil {
		t.Fatal("expected session to remain")
	}
	if len(sess.Queue) != 0 {
		t.Fatalf("expected /stop to clear queued inputs, got %#v", sess.Queue)
	}
}

func TestHandleCommandBlockedWhileBackendSwitching(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.runtimeOwner.BackendTransition.BeginBackendSwitchState(domainbackend.BackendCodex)

	msg := &feishu.InboundMessage{
		MessageID: "msg-1",
		ChatID:    "chat-1",
		ChatType:  "p2p",
		UserID:    "user-1",
		Text:      "/quiet",
	}
	err := a.bindings.Commands.Handle(msg, "/quiet")
	if err == nil || !strings.Contains(err.Error(), "当前正在切换到 Codex backend") {
		t.Fatalf("HandleInboundCommand() error = %v, want backend switch block", err)
	}
}

func TestHandleCommandWorkspaceUseRejectsRunningTurn(t *testing.T) {
	a, _, _ := newTestApp(t)
	a.cfg.Workspaces = append(a.cfg.Workspaces, config.Workspace{ID: "alt", Cwd: t.TempDir()})
	sessionKey := "feishu:chat:chat"
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                     sessionKey,
		WorkspaceID:             "default",
		ChatID:                  "chat",
		ChatType:                "p2p",
		OwnerUserID:             "user",
		ActiveThreadID:          "thread-1",
		ActiveThreadWorkspaceID: "default",
		ActiveTurnID:            "turn-1",
		ActiveSubmissionID:      "sub-1",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	err := a.bindings.Commands.Handle(&feishu.InboundMessage{
		MessageID: "m-1",
		ChatID:    "chat",
		ChatType:  "p2p",
		UserID:    "user",
	}, "/workspace use alt")
	if err == nil || !strings.Contains(err.Error(), "当前任务仍在运行") {
		t.Fatalf("HandleInboundCommand(/workspace use alt) error = %v, want running-turn block", err)
	}

	sess := a.store.GetSession(sessionKey)
	if sess == nil || sess.WorkspaceID != "default" || sess.ActiveThreadID != "thread-1" || sess.ActiveThreadWorkspaceID != "default" {
		t.Fatalf("session after blocked workspace switch = %+v", sess)
	}
	if selection := a.store.GetSession(makeWorkspaceSelectionKey(a.FrontendID(), "p2p", "chat", "user")); selection != nil {
		t.Fatalf("workspace selection session = %+v, want unchanged", selection)
	}
}

func TestHandleCommandWorkspaceUseClearsIdleThreadLineage(t *testing.T) {
	a, ff, fc := newTestApp(t)
	a.cfg.Workspaces = append(a.cfg.Workspaces, config.Workspace{ID: "alt", Cwd: t.TempDir()})
	sessionKey := "feishu:chat:chat"
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                     sessionKey,
		WorkspaceID:             "default",
		ChatID:                  "chat",
		ChatType:                "p2p",
		OwnerUserID:             "user",
		ActiveThreadID:          "thread-old",
		ActiveThreadWorkspaceID: "default",
		ActiveThreadCollaborationMode: &conversation.SessionCollaborationMode{
			Mode:            "plan",
			Model:           "gpt-5.4",
			ReasoningEffort: "high",
		},
		Status: conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	markSessionThreadLive(a, sessionKey, "thread-old")

	fc.callHook = func(_ context.Context, method string, _ any, out any) error {
		switch method {
		case "thread/list":
			*out.(*codexrpc.ThreadListResult) = codexrpc.ThreadListResult{
				Data: []codexrpc.ThreadListEntry{
					{ID: "thread-alt-new", UpdatedAt: 20, Name: "Alt Thread", Preview: "Alt Preview", Cwd: a.cfg.Workspaces[1].Cwd},
				},
			}
		case "thread/resume":
			result := out.(*codexrpc.ThreadStartResult)
			result.Thread.ID = "thread-alt-new"
			result.Thread.Name = "Alt Thread"
			result.Thread.Preview = "Alt Preview"
		default:
			t.Fatalf("unexpected codex method: %s", method)
		}
		return nil
	}

	if err := a.bindings.Commands.Handle(&feishu.InboundMessage{
		MessageID: "m-1",
		ChatID:    "chat",
		ChatType:  "p2p",
		UserID:    "user",
	}, "/workspace use alt"); err != nil {
		t.Fatalf("HandleInboundCommand(/workspace use alt) error = %v", err)
	}

	sess := a.store.GetSession(sessionKey)
	if sess == nil || sess.WorkspaceID != "alt" || sess.ActiveThreadID != "thread-alt-new" || sess.ActiveThreadWorkspaceID != "alt" {
		t.Fatalf("session after workspace switch = %+v", sess)
	}
	if sess.ActiveThreadCollaborationMode != nil {
		t.Fatalf("plan mode after workspace switch = %+v, want nil", sess.ActiveThreadCollaborationMode)
	}
	if sessionHasLiveThread(a, sessionKey, "thread-old") {
		t.Fatal("expected old live thread binding to be cleared")
	}
	selection := a.store.GetSession(makeWorkspaceSelectionKey(a.FrontendID(), "p2p", "chat", "user"))
	if selection == nil || selection.WorkspaceID != "alt" {
		t.Fatalf("workspace selection session = %+v, want alt", selection)
	}
	if len(ff.replyTexts) != 1 || !strings.Contains(ff.replyTexts[0], "已切换工作区到 alt") || !strings.Contains(ff.replyTexts[0], "已自动恢复该工作区最近使用的线程") {
		t.Fatalf("workspace switch reply = %+v", ff.replyTexts)
	}
}

func TestIsLocalCommand(t *testing.T) {
	cases := map[string]bool{
		"/menu":                          true,
		"/help":                          true,
		"/backend":                       true,
		"/history":                       true,
		"/history detail 1":              true,
		"/skills":                        true,
		"/skills reload":                 true,
		"/model":                         true,
		"/model set gpt-5":               true,
		"/model set default":             true,
		"/model effort high":             true,
		"/model effort default":          true,
		"/model plan":                    true,
		"/model plan set gpt-5":          true,
		"/model plan set default":        true,
		"/model plan effort high":        true,
		"/model plan effort default":     true,
		"/effort":                        true,
		"/effort high":                   true,
		"/effort default":                true,
		"/quiet":                         true,
		"/quiet config":                  true,
		"/plan":                          true,
		"/plan on":                       true,
		"/plan off":                      true,
		"/debug":                         true,
		"/debug on":                      true,
		"/debug logs":                    true,
		"/download":                      true,
		"/compact":                       true,
		"/fork":                          true,
		"/new":                           true,
		"/threads":                       true,
		"/thread":                        true,
		"/thread list":                   true,
		"/thread new":                    true,
		"/thread resume thread-1":        true,
		"/thread sandbox read-only":      true,
		"/thread policy never":           true,
		"/interrupt":                     true,
		"/stop":                          true,
		"/workspace":                     true,
		"/workspace choose":              true,
		"/workspace delete":              true,
		"/workspace delete default":      true,
		"/workspace delete --force drop": true,
		"/workspace delete drop --force": true,
		"/workspace new worktree":        true,
		"/workspace new worktree work/bot/chat/default":       true,
		"/workspace new worktree work/bot/chat/default repo2": true,
		"/workspace clone": true,
		"/workspace clone https://github.com/example/repo.git":                         true,
		"/workspace clone git@github.com:example/repo.git repo-copy":                   true,
		"/workspace clone https://github.com/example/repo.git --parent /home/yuhuan":   true,
		"/workspace clone https://github.com/example/repo.git repo-copy --parent /tmp": true,
		"/workspace sandbox workspace-write":                                           true,
		"/workspace policy never":                                                      true,
		"/workspace permissions":                                                       true,
		"/workspace permissions inherit":                                               true,
		"/status":                                                                      true,
		"/upgrade":                                                                     true,
		"/upgrade dev":                                                                 true,
		"/fast config":                                                                 true,
		"/upgrade local":                                                               true,
		"/upgrade path ./dist/feidex-linux-amd64":                                      true,
		"/upgrade v0.3.0":                                                              true,
		"/review custom 请重点看并发安全":                                                      true,
		"/append hello":                                                                false,
		"/history detail":                                                              false,
		"/model plan set":                                                              false,
		"/model plan effort":                                                           false,
		"/new 和 /fork 之后能不能跑 /review 你不用管":                                             false,
		"/review 你不用管":                                                                 false,
		"/thread new please":                                                           false,
		"/thread resume":                                                               false,
		"/workspace use default extra":                                                 false,
		"/workspace delete default extra":                                              false,
		"/workspace delete --force":                                                    false,
		"/workspace delete --force drop extra":                                         false,
		"/workspace new worktree work/bot/chat/default repo2 extra":                    false,
		"/workspace clone https://github.com/example/repo.git repo-copy extra": false,
		"/workspace clone https://github.com/example/repo.git --parent":        false,
		"/workspace clone https://github.com/example/repo.git repo-copy /tmp":  false,
		"/upgrade dev please": false,
		"/effort high extra":  false,
		"/model plan extra":   false,
		"/quiet 随便说说":         false,
		"/debug hello":        false,
		"/":                   false,
		"/unknown value":      false,
	}
	for input, want := range cases {
		if got := isLocalCommand(input); got != want {
			t.Fatalf("isLocalCommand(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestHandleCommandWorkspaceCloneWithoutURLOpensForm(t *testing.T) {
	a, ff, _ := newTestApp(t)
	msg := &feishu.InboundMessage{MessageID: "msg-clone", ChatID: "chat-clone", ChatType: "p2p", UserID: "user-1"}
	ff.replyCardIDs = []string{"p2p-clone-form-card"}
	if err := a.bindings.Commands.Handle(msg, "/workspace clone"); err != nil {
		t.Fatalf("HandleInboundCommand(/workspace clone) error = %v", err)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("reply cards = %d, want clone form card", len(cards))
	}
	if body := cardMarkdownContent(t, cards[0]); !strings.Contains(body, "从仓库创建") || !strings.Contains(body, "Git 地址") {
		t.Fatalf("/workspace clone reply body = %q, want clone form", body)
	}
	// Progress and result cards patch this request's own message, and Feishu
	// only patches cards. The delivered form is a fresh reply here — the
	// slash-command entry is not a card action, so action.MessageID is the
	// user's text message ("msg-clone") and must not be stored as the patch
	// target. Seeding it made every later patch fail with 230001
	// "This message is NOT a card". The form's own message id is only known
	// once the user clicks submit on it; see
	// TestWorkspaceCloneSubmitRecordsFormCardMessageID.
	foundPending := false
	for _, pending := range a.State().PendingRequests() {
		if pending.Kind != "workspace_clone" || !strings.Contains(pending.SessionKey, "chat-clone") {
			continue
		}
		foundPending = true
		if pending.FeishuMsgID != "" {
			t.Fatalf("pending FeishuMsgID = %q, want empty at open (it would be the command message %q, which is not a card)", pending.FeishuMsgID, msg.MessageID)
		}
	}
	if !foundPending {
		t.Fatalf("missing workspace_clone pending request: %+v", a.State().PendingRequests())
	}
}

func TestIsLocalCommandForClaudeBackend(t *testing.T) {
	cases := map[string]bool{
		"/history":                           true,
		"/compact":                           true,
		"/session":                           true,
		"/session list":                      true,
		"/session list all":                  true,
		"/session new":                       true,
		"/session fork":                      true,
		"/session resume session-1":          true,
		"/session permissions":               true,
		"/session permissions default":       true,
		"/workspace permissions":             true,
		"/workspace permissions inherit":     true,
		"/workspace choose":                  true,
		"/workspace clone":                   true,
		"/review":                            false,
		"/review custom 请重点看":                false,
		"/skills":                            false,
		"/skills reload":                     false,
		"/fast":                              false,
		"/fast config":                       false,
		"/plan":                              false,
		"/plan on":                           false,
		"/plan off":                          false,
		"/goal":                              false,
		"/goal improve benchmark coverage":   false,
		"/model plan":                        false,
		"/model plan set gpt-5":              false,
		"/thread":                            false,
		"/thread list":                       false,
		"/thread sandbox":                    false,
		"/thread sandbox read-only":          false,
		"/thread policy":                     false,
		"/thread policy never":               false,
		"/workspace sandbox":                 false,
		"/workspace sandbox workspace-write": false,
		"/workspace policy":                  false,
		"/workspace policy never":            false,
		"/workspace use default extra":       false,
	}
	for input, want := range cases {
		if got := isLocalCommandForBackend(domainbackend.BackendClaude, input); got != want {
			t.Fatalf("isLocalCommandForBackend(claude, %q) = %v, want %v", input, got, want)
		}
	}
}

func TestRenderHelpBodyFromRegistryForClaudeBackend(t *testing.T) {
	body := renderHelpBodyFromRegistry(domainbackend.BackendClaude)
	for _, banned := range []string{
		"/review",
		"/skills",
		"/fast",
		"/plan",
		"/goal",
		"/thread",
		"/threads",
		"/workspace sandbox",
		"/workspace policy",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("Claude help body should hide %q, got %q", banned, body)
		}
	}
	for _, want := range []string{
		"/history",
		"/compact",
		"/session fork",
		"/session resume SESSION_ID",
		"/session permissions",
		"/workspace permissions",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Claude help body = %q, want %q", body, want)
		}
	}
}

func TestRenderHelpBodyFromRegistryForCodexBackend(t *testing.T) {
	body := renderHelpBodyFromRegistry(domainbackend.BackendCodex)
	for _, banned := range []string{
		"/workspace permissions",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("Codex help body should hide %q, got %q", banned, body)
		}
	}
	for _, want := range []string{
		"切换当前 thread 的 `plan` collaboration mode。",
		"/plan on",
		"/plan off",
		"/goal <objective>",
		"/workspace sandbox",
		"/workspace policy",
		"/workspace choose",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Codex help body = %q, want %q", body, want)
		}
	}
}

func TestHandleCommandPassthroughsUnsupportedLocalCommandsToClaude(t *testing.T) {
	for _, raw := range []string{
		"/review",
		"/skills",
		"/fast config",
		"/plan",
		"/goal",
		"/thread",
		"/thread sandbox read-only",
		"/thread policy never",
	} {
		t.Run(raw, func(t *testing.T) {
			a, _, _ := newTestApp(t)
			a.cfg.Feishu.Backend = domainbackend.BackendClaude
			runtimeViewOf(a.runtimeOwner).setCodex(nil)
			claude := &fakeClaudeCore{}
			runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)

			msg := &feishu.InboundMessage{
				MessageID: "m-1",
				ChatID:    "chat",
				ChatType:  "p2p",
				UserID:    "user",
				Text:      raw,
			}
			if err := a.bindings.Commands.Handle(msg, raw); err != nil {
				t.Fatalf("HandleInboundCommand(%q) error = %v", raw, err)
			}
			if len(claude.startTurnCalls) != 1 {
				t.Fatalf("Claude startTurn calls = %#v, want 1", claude.startTurnCalls)
			}
			if got := claude.startTurnCalls[0].prompt; got != raw {
				t.Fatalf("Claude passthrough prompt = %q, want %q", got, raw)
			}
			sess := a.store.GetSession("feishu:chat:chat")
			if sess == nil || strings.TrimSpace(sess.ActiveSubmissionID) == "" {
				t.Fatalf("session after Claude passthrough = %+v", sess)
			}
			sub := a.store.GetSubmission(strings.TrimSpace(sess.ActiveSubmissionID))
			if sub == nil || sub.InputText != raw {
				t.Fatalf("Claude passthrough submission = %+v, want input %q", sub, raw)
			}
		})
	}
}

func TestHandleCommandWorkspacePermissionsIsLocalOnCodex(t *testing.T) {
	a, _, _ := newTestApp(t)
	msg := &feishu.InboundMessage{
		MessageID: "m-1",
		ChatID:    "chat",
		ChatType:  "p2p",
		UserID:    "user",
		Text:      "/workspace permissions inherit",
	}
	err := a.bindings.Commands.Handle(msg, msg.Text)
	if err == nil {
		t.Fatal("expected /workspace permissions to be handled locally on Codex")
	}
	if !strings.Contains(err.Error(), "usage: /workspace") {
		t.Fatalf("unexpected /workspace permissions error: %v", err)
	}
}

func TestSendCommandMenuListsTopLevelCommands(t *testing.T) {
	a := prepareTestApp(&Frontend{feishu: feishu.New(config.Default().Feishu)})
	msg := &feishu.InboundMessage{MessageID: "m1", ChatType: "p2p", ChatID: "chat", UserID: "user"}
	card := a.feishu.SimpleStatusCard("命令菜单", "blue", "选择命令执行。", nil)
	elements := cardElementsForTest(card)
	if len(elements) == 0 {
		t.Fatalf("unexpected card elements: %#v", card)
	}
	body, _ := elements[0]["content"].(string)
	for _, alias := range []string{"/menu", "/help", "/history", "/download", "/compact", "/fork", "/new", "/stop", "/model", "/quiet", "/debug", "/fast", "/thread", "/threads", "/interrupt", "/status", "/workspace", "/upgrade"} {
		if strings.Contains(body, alias) {
			t.Fatalf("expected menu body to omit command text %q, got %q", alias, body)
		}
	}
	_ = msg
}

func TestStartupReadyChatIDsDeduplicatesP2PChats(t *testing.T) {
	ids := startupReadyChatIDs([]*conversation.Session{
		{ChatID: "chat-b", ChatType: "p2p"},
		{ChatID: "chat-a", ChatType: "p2p"},
		{ChatID: "chat-b", ChatType: "p2p"},
		{Key: "feishu:frontend:default:chat:chat-key", ChatType: "p2p"},
		{ChatID: "chat-group", ChatType: "group"},
		{Key: "feishu:frontend:default:chat:chat-key-group", ChatType: "group"},
		{ChatID: "chat-legacy"},
		{ChatID: ""},
		nil,
	})
	if len(ids) != 3 {
		t.Fatalf("unexpected chat id count: %#v", ids)
	}
	if ids[0] != "chat-a" || ids[1] != "chat-b" || ids[2] != "chat-key" {
		t.Fatalf("unexpected sorted chat ids: %#v", ids)
	}
}

func TestCommandFastTogglesAndSupportsConfigCard(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{store: store, feishu: ff})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                     "feishu:chat:chat",
		WorkspaceID:             "default",
		ActiveThreadID:          "thread-1",
		ActiveThreadWorkspaceID: "default",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	msg := &feishu.InboundMessage{MessageID: "m-1", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := commandFast(a.bindings.ServiceTier, msg, nil); err != nil {
		t.Fatalf("commandFast(toggle to fast) error = %v", err)
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil || sess.ActiveThreadServiceTier != "fast" {
		t.Fatalf("expected service tier fast, got %#v", sess)
	}
	if err := commandFast(a.bindings.ServiceTier, msg, []string{"config"}); err != nil {
		t.Fatalf("commandFast(config) error = %v", err)
	}
	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count = %d, want 1", len(ff.replyCards))
	}
	if err := commandFast(a.bindings.ServiceTier, msg, []string{"default"}); err != nil {
		t.Fatalf("commandFast(set default) error = %v", err)
	}
	sess = a.store.GetSession("feishu:chat:chat")
	if sess == nil || sess.ActiveThreadServiceTier != "" {
		t.Fatalf("expected service tier default, got %#v", sess)
	}
}

func TestCommandCompactCallsThreadCompactStart(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	fc := &fakeCodexClient{}
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{store: store, feishu: ff, cfg: testCodexConfig(), runtimeOwner: testOwnerWithCodex(fc)})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:            "feishu:chat:chat",
		WorkspaceID:    "default",
		ActiveThreadID: "thread-1",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	var gotMethod string
	var gotThreadID string
	fc.callHook = func(_ context.Context, method string, params any, _ any) error {
		gotMethod = method
		raw, _ := params.(map[string]any)
		gotThreadID, _ = raw["threadId"].(string)
		return nil
	}

	msg := &feishu.InboundMessage{MessageID: "m-1", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := commandCompact(a.bindings.BackendActions, a.bindings.Compaction, msg, nil); err != nil {
		t.Fatalf("commandCompact() error = %v", err)
	}
	if gotMethod != "thread/compact/start" || gotThreadID != "thread-1" {
		t.Fatalf("compact call = %q %q, want thread/compact/start thread-1", gotMethod, gotThreadID)
	}
	if len(ff.replyTexts) == 0 || !strings.Contains(ff.replyTexts[0], "压缩当前线程上下文") {
		t.Fatalf("compact reply = %#v, want success text", ff.replyTexts)
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil || sess.Status != sessionStatusCompacting {
		t.Fatalf("session after /compact = %+v, want compacting", sess)
	}
}

func TestCommandCompactRestoresSessionWhenRPCFails(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	fc := &fakeCodexClient{callErr: context.DeadlineExceeded}
	a := prepareTestApp(&Frontend{store: store, feishu: &fakeFeishuClient{}, cfg: testCodexConfig(), runtimeOwner: testOwnerWithCodex(fc)})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:            "feishu:chat:chat",
		WorkspaceID:    "default",
		ActiveThreadID: "thread-1",
		Status:         "idle",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	msg := &feishu.InboundMessage{MessageID: "m-1", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := commandCompact(a.bindings.BackendActions, a.bindings.Compaction, msg, nil); err == nil {
		t.Fatal("expected commandCompact() to fail")
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil || sess.Status != "idle" || sess.ActiveTurnID != "" {
		t.Fatalf("session after failed /compact = %+v, want idle without turn", sess)
	}
}

func TestHandleCommandCompactPassthroughsToClaude(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	cfg := testCodexConfig()
	cfg.Feishu.Backend = domainbackend.BackendClaude
	claude := &fakeClaudeCore{}
	a := prepareTestApp(&Frontend{store: store, feishu: &fakeFeishuClient{}, cfg: cfg, runtimeOwner: testOwnerWithClaude(claude)})

	msg := &feishu.InboundMessage{
		MessageID: "m-1",
		ChatID:    "chat",
		ChatType:  "p2p",
		UserID:    "user",
		Text:      "/compact",
	}
	if err := a.bindings.Commands.Handle(msg, "/compact"); err != nil {
		t.Fatalf("HandleInboundCommand(/compact) error = %v", err)
	}
	if len(claude.startTurnCalls) != 1 || !strings.Contains(claude.startTurnCalls[0].prompt, "/compact") {
		t.Fatalf("Claude startTurn calls = %#v", claude.startTurnCalls)
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil || strings.TrimSpace(sess.ActiveThreadID) == "" || strings.TrimSpace(sess.ActiveSubmissionID) == "" {
		t.Fatalf("session after Claude /compact = %+v", sess)
	}
	sub := a.store.GetSubmission(strings.TrimSpace(sess.ActiveSubmissionID))
	if sub == nil || sub.InputText != "/compact" {
		t.Fatalf("Claude compact submission = %+v", sub)
	}
}

func TestCommandForkCallsThreadForkAndSwitchesSession(t *testing.T) {
	store, err := state.Open(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	fc := &fakeCodexClient{}
	ff := &fakeFeishuClient{}
	cfg := testCodexConfig()
	a := prepareTestApp(&Frontend{store: store, feishu: ff, cfg: cfg, runtimeOwner: testOwnerWithCodex(fc)})
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                        "feishu:chat:chat",
		WorkspaceID:                "default",
		ActiveThreadID:             "thread-1",
		ActiveThreadWorkspaceID:    "default",
		ActiveThreadApprovalPolicy: "never",
		ActiveThreadSandboxMode:    "read-only",
		ActiveThreadServiceTier:    appservicetiercmd.ServiceTierFast,
		Status:                     "idle",
	}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	var gotMethod string
	var gotParams map[string]any
	fc.callHook = func(_ context.Context, method string, params any, out any) error {
		gotMethod = method
		gotParams, _ = params.(map[string]any)
		result := out.(*codexrpc.ThreadStartResult)
		result.Thread.ID = "thread-forked"
		result.Thread.Name = "Forked Thread"
		result.Thread.Preview = "fork preview"
		return nil
	}

	msg := &feishu.InboundMessage{MessageID: "m-fork", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := a.bindings.ThreadMenu.CommandFork(msg, nil); err != nil {
		t.Fatalf("commandFork() error = %v", err)
	}
	if gotMethod != "thread/fork" {
		t.Fatalf("fork call method = %q, want thread/fork", gotMethod)
	}
	if got, _ := gotParams["threadId"].(string); got != "thread-1" {
		t.Fatalf("fork threadId = %q, want thread-1", got)
	}
	if got, _ := gotParams["cwd"].(string); got != cfg.Workspaces[0].Cwd {
		t.Fatalf("fork cwd = %q, want %q", got, cfg.Workspaces[0].Cwd)
	}
	if got, _ := gotParams["approvalPolicy"].(string); got != "never" {
		t.Fatalf("fork approvalPolicy = %q, want never", got)
	}
	if got, _ := gotParams["sandbox"].(string); got != "read-only" {
		t.Fatalf("fork sandbox = %q, want read-only", got)
	}
	if got, _ := gotParams["serviceTier"].(string); got != appservicetiercmd.ServiceTierFast {
		t.Fatalf("fork serviceTier = %q, want %q", got, appservicetiercmd.ServiceTierFast)
	}
	sess := a.store.GetSession("feishu:chat:chat")
	if sess == nil || sess.ActiveThreadID != "thread-forked" || sess.ActiveThreadName != "Forked Thread" || sess.Status != "idle" {
		t.Fatalf("session after /fork = %+v", sess)
	}
	if len(ff.replyTexts) == 0 || !strings.Contains(ff.replyTexts[0], "forked current thread") {
		t.Fatalf("fork reply = %#v, want success text", ff.replyTexts)
	}
}

func TestCommandDebugTogglesRuntimeLogLevel(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{feishu: ff, cfg: testCodexConfig()})
	a.cfg.Feishu.DebugAllowFrom = []string{"user"}
	prev := appdebugviewcmd.RuntimeLogLevelText()
	t.Cleanup(func() {
		_ = logcontrol.SetName(prev)
		a.cfg.Log.Level = appdebugviewcmd.RuntimeLogLevelText()
	})

	msg := &feishu.InboundMessage{MessageID: "m-debug", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	a.bindings.Debug.SetRuntimeDebug(false)
	if err := a.bindings.Debug.CommandDebug(msg, nil); err != nil {
		t.Fatalf("CommandDebug(toggle on) error = %v", err)
	}
	if got := appdebugviewcmd.RuntimeLogLevelText(); got != "debug" {
		t.Fatalf("appdebugviewcmd.RuntimeLogLevelText() = %q, want debug", got)
	}
	if err := a.bindings.Debug.CommandDebug(msg, []string{"off"}); err != nil {
		t.Fatalf("commandDebug(off) error = %v", err)
	}
	if got := appdebugviewcmd.RuntimeLogLevelText(); got != "info" {
		t.Fatalf("appdebugviewcmd.RuntimeLogLevelText() = %q, want info", got)
	}
	if err := a.bindings.Debug.CommandDebug(msg, []string{"bad"}); err == nil {
		t.Fatal("expected invalid /debug arg to fail")
	}
	if len(ff.replyTexts) < 2 || !strings.Contains(ff.replyTexts[0], "`debug`") || !strings.Contains(ff.replyTexts[1], "`info`") {
		t.Fatalf("debug replies = %#v", ff.replyTexts)
	}
}

func TestClaudeNewCommandsBindSessionAfterFirstInput(t *testing.T) {
	for _, raw := range []string{"/new", "/session new"} {
		t.Run(raw, func(t *testing.T) {
			a, ff, _ := newTestApp(t)
			a.cfg.Feishu.Backend = domainbackend.BackendClaude
			runtimeViewOf(a.runtimeOwner).setCodex(nil)
			claude := &fakeClaudeCore{ensureSessionSet: true}
			runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)
			sessionKey := "feishu:chat:chat"
			if err := a.store.UpsertSession(&conversation.Session{
				Key: sessionKey, WorkspaceID: a.cfg.Workspaces[0].ID,
				ActiveThreadID: "claude-old", ActiveThreadWorkspaceID: a.cfg.Workspaces[0].ID,
				ActiveClaudePermissionMode: "acceptEdits", Status: "idle",
			}); err != nil {
				t.Fatal(err)
			}
			markSessionThreadLive(a, sessionKey, "claude-old")
			msg := &feishu.InboundMessage{MessageID: "msg-new", ChatID: "chat", ChatType: "p2p", UserID: "user"}
			if err := a.bindings.Commands.Handle(msg, raw); err != nil {
				t.Fatalf("HandleInboundCommand(%q): %v", raw, err)
			}
			if claude.resetCalls != 1 || len(claude.ensureCalls) != 1 || claude.ensureCalls[0].resumeID != "" {
				t.Fatalf("new session calls: reset=%d ensure=%+v", claude.resetCalls, claude.ensureCalls)
			}
			sess := a.store.GetSession(sessionKey)
			if sess == nil || sess.ActiveThreadID != "" || sess.ActiveThreadWorkspaceID != a.cfg.Workspaces[0].ID || sess.ActiveClaudePermissionMode != "" || sess.Status != "idle" {
				t.Fatalf("session after /new = %+v", sess)
			}
			if sessionHasLiveThread(a, sessionKey, "claude-old") {
				t.Fatal("old live thread remains after /new")
			}
			if len(ff.replyTexts) == 0 || !strings.Contains(ff.replyTexts[0], "已创建新会话") {
				t.Fatalf("new session reply = %#v", ff.replyTexts)
			}
			subID, err := a.store.CreateSubmission(&domainsubmission.Submission{
				SessionKey: sessionKey, WorkspaceID: a.cfg.Workspaces[0].ID,
				UserID: "user", ChatID: "chat", TriggerMessageID: "msg-input",
				InputText: "hello fresh session", Status: "queued",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.store.QueueSubmission(sessionKey, subID); err != nil {
				t.Fatal(err)
			}
			if err := startNextSubmission(a.bindings.Submissions, sessionKey); err != nil {
				t.Fatal(err)
			}
			if len(claude.ensureCalls) != 2 || claude.ensureCalls[1].resumeID != "" || len(claude.startTurnCalls) != 1 || claude.startTurnCalls[0].threadID != "" {
				t.Fatalf("first input reused old lineage: ensure=%+v start=%+v", claude.ensureCalls, claude.startTurnCalls)
			}
			sub := a.store.GetSubmission(subID)
			bindClaudeSessionThread(a.bindings.Conversations, sessionKey, sub.TurnID, "claude-new")
			if sess := a.store.GetSession(sessionKey); sess.ActiveThreadID != "claude-new" {
				t.Fatalf("session after ready = %+v", sess)
			}
			if sub := a.store.GetSubmission(subID); sub.ThreadID != "claude-new" {
				t.Fatalf("submission after ready = %+v", sub)
			}
		})
	}
}

func TestCodexNewRejectsEmptyThreadID(t *testing.T) {
	a, _, fc := newTestApp(t)
	fc.callHook = func(_ context.Context, _ string, _ any, _ any) error { return nil }
	msg := &feishu.InboundMessage{MessageID: "msg-new", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := a.bindings.Commands.Handle(msg, "/new"); err == nil || !strings.Contains(err.Error(), "empty thread id") {
		t.Fatalf("/new error = %v, want empty thread id", err)
	}
}

func TestClaudeForkCommandsStartNewSession(t *testing.T) {
	for _, raw := range []string{"/fork", "/session fork"} {
		t.Run(raw, func(t *testing.T) {
			a, ff, _ := newTestApp(t)
			a.cfg.Feishu.Backend = domainbackend.BackendClaude
			a.cfg.Claude.Model = "mimo-v2-pro"
			runtimeViewOf(a.runtimeOwner).setCodex(nil)
			claude := &fakeClaudeCore{
				forkSessionID:  "claude-forked",
				forkSessionSet: true,
			}
			runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)

			sessionKey := "feishu:chat:chat"
			if err := a.store.UpsertSession(&conversation.Session{
				Key:                     sessionKey,
				WorkspaceID:             a.cfg.Workspaces[0].ID,
				ActiveThreadID:          "claude-parent",
				ActiveThreadWorkspaceID: a.cfg.Workspaces[0].ID,
				ActiveThreadName:        "Claude Parent",
				ActiveThreadPreview:     "parent preview",
				Status:                  "idle",
			}); err != nil {
				t.Fatalf("UpsertSession() error = %v", err)
			}

			msg := &feishu.InboundMessage{MessageID: "m-claude-fork", ChatID: "chat", ChatType: "p2p", UserID: "user"}
			if err := a.bindings.Commands.Handle(msg, raw); err != nil {
				t.Fatalf("HandleInboundCommand(%q) error = %v", raw, err)
			}
			if len(claude.forkCalls) != 1 {
				t.Fatalf("ForkSession calls = %#v, want 1", claude.forkCalls)
			}
			if got := claude.forkCalls[0].sourceSessionID; got != "claude-parent" {
				t.Fatalf("ForkSession sourceSessionID = %q, want claude-parent", got)
			}
			if got := claude.forkCalls[0].model; got != "mimo-v2-pro" {
				t.Fatalf("ForkSession model = %q, want mimo-v2-pro", got)
			}
			sess := a.store.GetSession(sessionKey)
			if sess == nil || sess.ActiveThreadID != "claude-forked" || sess.ActiveThreadName != "Claude Parent" || sess.Status != "idle" {
				t.Fatalf("session after %s = %+v", raw, sess)
			}
			if len(ff.replyTexts) == 0 || !strings.Contains(ff.replyTexts[0], "forked current session") {
				t.Fatalf("fork reply = %#v, want success text", ff.replyTexts)
			}
		})
	}
}

func TestClaudeForkCommandsPreparePendingSessionWhenIDNotReady(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Backend = domainbackend.BackendClaude
	a.cfg.Claude.Model = "mimo-v2-pro"
	runtimeViewOf(a.runtimeOwner).setCodex(nil)
	claude := &fakeClaudeCore{
		forkSessionID:  "",
		forkSessionSet: true,
	}
	runtimeViewOf(a.runtimeOwner).setClaudeCore(claude)

	sessionKey := "feishu:chat:chat"
	if err := a.store.UpsertSession(&conversation.Session{
		Key:                     sessionKey,
		WorkspaceID:             a.cfg.Workspaces[0].ID,
		ActiveThreadID:          "claude-parent",
		ActiveThreadWorkspaceID: a.cfg.Workspaces[0].ID,
		ActiveThreadName:        "Claude Parent",
		ActiveThreadPreview:     "parent preview",
		Status:                  "idle",
	}); err != nil {
		t.Fatalf("UpsertSession() error = %v", err)
	}
	markSessionThreadLive(a, sessionKey, "claude-parent")

	msg := &feishu.InboundMessage{MessageID: "m-claude-fork-pending", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := a.bindings.Commands.Handle(msg, "/fork"); err != nil {
		t.Fatalf("HandleInboundCommand(/fork) error = %v", err)
	}
	if len(claude.forkCalls) != 1 {
		t.Fatalf("ForkSession calls = %#v, want 1", claude.forkCalls)
	}
	sess := a.store.GetSession(sessionKey)
	if sess == nil || sess.ActiveThreadID != "" || sess.ActiveThreadWorkspaceID != a.cfg.Workspaces[0].ID || sess.ActiveThreadName != "Claude Parent" || sess.Status != "idle" {
		t.Fatalf("session after pending /fork = %+v", sess)
	}
	if sessionHasLiveThread(a, sessionKey, "claude-parent") {
		t.Fatalf("expected old live thread binding to be cleared after pending /fork")
	}
	if len(ff.replyTexts) == 0 || !strings.Contains(ff.replyTexts[0], "next message") {
		t.Fatalf("fork reply = %#v, want pending fork text", ff.replyTexts)
	}
}

func TestCommandDebugLogsShowsRecentLogContent(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{feishu: ff, cfg: testCodexConfig()})
	a.cfg.Feishu.DebugAllowFrom = []string{"user"}
	prevLevel := appdebugviewcmd.RuntimeLogLevelText()
	oldLogger := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(oldLogger)
		_ = logcontrol.SetName(prevLevel)
		a.cfg.Log.Level = appdebugviewcmd.RuntimeLogLevelText()
	})
	_ = logcontrol.SetName("debug")
	logger := slog.New(logcontrol.NewHandler(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: logcontrol.LevelVar()})))
	slog.SetDefault(logger)
	slog.Debug("debug-log-test", "key", "value")

	msg := &feishu.InboundMessage{MessageID: "m-logs", ChatID: "chat", ChatType: "p2p", UserID: "user"}
	if err := a.bindings.Debug.CommandDebug(msg, []string{"logs"}); err != nil {
		t.Fatalf("commandDebug(logs) error = %v", err)
	}
	if len(ff.replyCards) == 0 {
		t.Fatal("expected debug logs card")
	}
	elements := cardElementsForTest(ff.replyCards[len(ff.replyCards)-1])
	// The page leads with the breadcrumb markdown, then the summary and log
	// div blocks, before the action rows.
	if len(elements) < 3 || elements[0]["tag"] != "markdown" || elements[1]["tag"] != "div" || elements[2]["tag"] != "div" {
		t.Fatalf("debug logs card elements = %#v, want breadcrumb markdown then summary/log div blocks", elements)
	}
	buttons := cardButtonsForTest(ff.replyCards[len(ff.replyCards)-1])
	if len(buttons) != 2 {
		t.Fatalf("debug logs card buttons = %#v, want refresh + back", buttons)
	}
	body := cardMarkdownContent(t, ff.replyCards[len(ff.replyCards)-1])
	if !strings.Contains(body, "debug-log-test") || !strings.Contains(body, "key=value") {
		t.Fatalf("debug logs card body = %q", body)
	}
	if strings.Contains(body, "```") {
		t.Fatalf("debug logs card should use plain_text blocks, got %q", body)
	}
}

func TestCommandDebugLogsRejectsUnauthorizedUser(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{feishu: ff, cfg: testCodexConfig(), cfgPath: "/etc/feidex/config.toml"})
	a.cfg.Feishu.DebugAllowFrom = []string{"allowed-user"}

	msg := &feishu.InboundMessage{MessageID: "m-logs", ChatID: "chat", ChatType: "p2p", UserID: "blocked-user"}
	if err := a.bindings.Debug.CommandDebug(msg, []string{"logs"}); err != nil {
		t.Fatalf("commandDebug(logs blocked) error = %v", err)
	}
	if len(ff.replyCards) != 1 {
		t.Fatalf("replyCards = %#v, want one denied card", ff.replyCards)
	}
	body := cardMarkdownContent(t, ff.replyCards[0])
	for _, want := range []string{"blocked-user", "debug_allow_from", "/etc/feidex/config.toml"} {
		if !strings.Contains(body, want) {
			t.Fatalf("denied debug logs card body = %q, want %q", body, want)
		}
	}
}

func TestCompleteMenuDebugLogsRejectsUnauthorizedUser(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{cfg: testCodexConfig(), feishu: appfeishuwrap.WrapFeishuClient(ff), cfgPath: "/etc/feidex/config.toml"})
	a.cfg.Feishu.DebugAllowFrom = []string{"allowed-user"}

	resp, err := a.bindings.Debug.CompleteMenuDebugLogs(&feishu.CardAction{UserID: "blocked-user"}, "sess-1")
	if err != nil {
		t.Fatalf("completeMenuDebugLogs(blocked) error = %v", err)
	}
	if resp == nil || resp.Toast == nil || resp.Card == nil {
		t.Fatalf("completeMenuDebugLogs(blocked) = %#v, want denied card response", resp)
	}
	if resp.Toast.Content != "已执行 /debug logs" {
		t.Fatalf("debug logs toast = %#v, want command execution toast", resp.Toast)
	}
	cardData, _ := resp.Card.Data.(map[string]any)
	cardBody := cardMarkdownContent(t, cardData)
	for _, want := range []string{"blocked-user", "debug_allow_from", "/etc/feidex/config.toml"} {
		if !strings.Contains(cardBody, want) {
			t.Fatalf("denied debug logs card body = %q, want %q", cardBody, want)
		}
	}
}

func TestCommandDebugRejectsUnauthorizedUserWithCard(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{feishu: ff, cfg: testCodexConfig(), cfgPath: "/etc/feidex/config.toml"})
	a.cfg.Feishu.DebugAllowFrom = []string{"allowed-user"}

	msg := &feishu.InboundMessage{MessageID: "m-debug", ChatID: "chat", ChatType: "p2p", UserID: "blocked-user"}
	if err := a.bindings.Debug.CommandDebug(msg, nil); err != nil {
		t.Fatalf("commandDebug(blocked) error = %v", err)
	}
	if len(ff.replyCards) != 1 {
		t.Fatalf("replyCards = %#v, want one denied card", ff.replyCards)
	}
	body := cardMarkdownContent(t, ff.replyCards[0])
	if !strings.Contains(body, "blocked-user") || !strings.Contains(body, "debug_allow_from") {
		t.Fatalf("denied debug card body = %q", body)
	}
}

func TestCompleteMenuDebugRejectsUnauthorizedUserWithCard(t *testing.T) {
	ff := &fakeFeishuClient{}
	a := prepareTestApp(&Frontend{cfg: testCodexConfig(), feishu: appfeishuwrap.WrapFeishuClient(ff), cfgPath: "/etc/feidex/config.toml"})
	a.cfg.Feishu.DebugAllowFrom = []string{"allowed-user"}

	resp, err := a.bindings.Debug.CompleteMenuDebug(&feishu.CardAction{UserID: "blocked-user"}, "sess-1")
	if err != nil {
		t.Fatalf("completeMenuDebug(blocked) error = %v", err)
	}
	if resp == nil || resp.Toast == nil || resp.Card == nil {
		t.Fatalf("completeMenuDebug(blocked) = %#v, want denied card response", resp)
	}
	if resp.Toast.Content != "已执行 /debug" {
		t.Fatalf("debug toast = %#v, want command execution toast", resp.Toast)
	}
	cardData, _ := resp.Card.Data.(map[string]any)
	cardBody := cardMarkdownContent(t, cardData)
	for _, want := range []string{"blocked-user", "debug_allow_from", "/etc/feidex/config.toml"} {
		if !strings.Contains(cardBody, want) {
			t.Fatalf("denied debug card body = %q, want %q", cardBody, want)
		}
	}
}
