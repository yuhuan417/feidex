package feishuapp

import (
	"context"
	"strings"
	"testing"

	"feidex/internal/application/backendmaintenance"
	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/feishu"
	"feidex/internal/install"
)

func TestDSHUpgradeCommandsRenderPanelAndPendingConfirmation(t *testing.T) {
	a, ff, _ := newTestApp(t)
	manager := &fakeCodexInstallManager{
		probe: install.Probe{
			Command:        "dsh",
			CommandPath:    "/usr/local/bin/dsh",
			CurrentVersion: "0.3.0",
			UpdateCommand:  "npm install -g @deepseek-ai/dsh@latest",
			Supported:      true,
		},
		latest: "0.4.0",
	}
	original := newDSHInstallManager
	newDSHInstallManager = func(config.DSHConfig) dshInstallManager { return manager }
	t.Cleanup(func() { newDSHInstallManager = original })

	msg := &feishu.InboundMessage{MessageID: "msg-dsh", ChatID: "chat-1", ChatType: "p2p", UserID: "user-1"}
	if err := a.bindings.Commands.Handle(msg, "/dsh upgrade check"); err != nil {
		t.Fatalf("Handle(/dsh upgrade check) error = %v", err)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("replyCards = %d, want 1", len(cards))
	}
	body := cardMarkdownContent(t, cards[0])
	for _, want := range []string{"当前版本: `0.3.0`", "目标版本: `0.4.0`", "npm install -g @deepseek-ai/dsh@latest", "状态: `可执行自升级`"} {
		if !strings.Contains(body, want) {
			t.Fatalf("DSH upgrade status card body = %q, want %q", body, want)
		}
	}

	if err := a.bindings.Commands.Handle(msg, "/dsh upgrade"); err != nil {
		t.Fatalf("Handle(/dsh upgrade) error = %v", err)
	}
	cards = ff.replyCardsSnapshot()
	if len(cards) != 2 {
		t.Fatalf("replyCards = %d, want 2", len(cards))
	}
	confirmBody := cardMarkdownContent(t, cards[1])
	for _, want := range []string{"当前版本: `0.3.0`", "目标版本: `0.4.0`", "升级方式: `npm install -g @deepseek-ai/dsh@latest`", "影响范围:"} {
		if !strings.Contains(confirmBody, want) {
			t.Fatalf("DSH upgrade confirm card body = %q, want %q", confirmBody, want)
		}
	}
	pending := a.State().PendingRequests()
	if len(pending) != 1 || pending[0] == nil || pending[0].Kind != dshUpgradePendingKind {
		t.Fatalf("pending requests = %+v", pending)
	}
}

func TestAGYUpgradeCommandCreatesPendingConfirmation(t *testing.T) {
	a, ff, _ := newTestApp(t)
	manager := &fakeCodexInstallManager{
		probe: install.Probe{
			Command:        "agy",
			CommandPath:    "/usr/local/bin/agy",
			CurrentVersion: "1.5.32",
			UpdateCommand:  "update",
			Supported:      true,
		},
		latest: "1.5.33",
	}
	original := newAGYInstallManager
	newAGYInstallManager = func(string) agyInstallManager { return manager }
	t.Cleanup(func() { newAGYInstallManager = original })

	msg := &feishu.InboundMessage{MessageID: "msg-agy", ChatID: "chat-1", ChatType: "p2p", UserID: "user-1"}
	if err := a.bindings.Commands.Handle(msg, "/agy upgrade"); err != nil {
		t.Fatalf("Handle(/agy upgrade) error = %v", err)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 1 {
		t.Fatalf("replyCards = %d, want 1", len(cards))
	}
	body := cardMarkdownContent(t, cards[0])
	for _, want := range []string{"当前版本: `1.5.32`", "目标版本: `1.5.33`", "升级方式: `agy update`"} {
		if !strings.Contains(body, want) {
			t.Fatalf("AGY upgrade confirm card body = %q, want %q", body, want)
		}
	}
	pending := a.State().PendingRequests()
	if len(pending) != 1 || pending[0] == nil || pending[0].Kind != agyUpgradePendingKind {
		t.Fatalf("pending requests = %+v", pending)
	}
}

func TestDSHAndAGYStatusCardsOfferUpgradeEntry(t *testing.T) {
	a, ff, _ := newTestApp(t)
	msg := &feishu.InboundMessage{MessageID: "msg-status", ChatID: "chat-1", ChatType: "p2p", UserID: "user-1"}
	if err := a.bindings.Commands.Handle(msg, "/dsh"); err != nil {
		t.Fatalf("Handle(/dsh) error = %v", err)
	}
	if err := a.bindings.Commands.Handle(msg, "/agy"); err != nil {
		t.Fatalf("Handle(/agy) error = %v", err)
	}
	cards := ff.replyCardsSnapshot()
	if len(cards) != 2 {
		t.Fatalf("replyCards = %d, want 2", len(cards))
	}
	for i, want := range []string{"menu.dsh_upgrade", "menu.agy_upgrade"} {
		raw := mustJSON(cards[i])
		if !strings.Contains(raw, want) {
			t.Fatalf("status card %d = %s, want action %q", i, raw, want)
		}
	}
}

func TestDSHAndAGYUpgradeCompletionAndSyncCancelHaveBackControl(t *testing.T) {
	cases := []struct {
		name           string
		kind           backendUpgradeKind
		cmd            string
		updateCmd      string
		wantBreadcrumb string
		wantBackAction string
	}{
		{
			name:           "dsh",
			kind:           backendUpgradeDSH,
			cmd:            "dsh",
			updateCmd:      "npm install -g @deepseek-ai/dsh@latest",
			wantBreadcrumb: "DSH 连接 / DSH 管理",
			wantBackAction: "menu.dsh_status",
		},
		{
			name:           "agy",
			kind:           backendUpgradeAGY,
			cmd:            "agy",
			updateCmd:      "update",
			wantBreadcrumb: "AGY 连接 / AGY 管理",
			wantBackAction: "menu.agy_status",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, ff, _ := newTestApp(t)
			mgr := &fakeCodexInstallManager{
				probe: install.Probe{
					Command:        tc.cmd,
					CommandPath:    "/usr/local/bin/" + tc.cmd,
					CurrentVersion: "0.3.0",
					UpdateCommand:  tc.updateCmd,
					Supported:      true,
				},
				latest:             "0.4.0",
				postInstallVersion: "0.4.0",
			}
			origDSH, origAGY := newDSHInstallManager, newAGYInstallManager
			newDSHInstallManager = func(config.DSHConfig) dshInstallManager { return mgr }
			newAGYInstallManager = func(string) agyInstallManager { return mgr }
			t.Cleanup(func() {
				newDSHInstallManager = origDSH
				newAGYInstallManager = origAGY
			})

			svc := a.bindings.BackendMaintenance[string(tc.kind)]
			if !svc.State.BeginUpgrade(domainbackend.UpgradeSnapshot{CurrentVersion: "0.3.0", TargetVersion: "0.4.0"}) {
				t.Fatalf("BeginUpgrade(%s) returned false", tc.name)
			}
			svc.Run(context.Background(), backendmaintenance.Operation{
				MessageID:  "om_done_" + tc.name,
				SessionKey: "p2p:chat-1",
				Payload: domainbackend.UpgradePayload{
					CurrentVersion: "0.3.0",
					TargetVersion:  "0.4.0",
					Command:        tc.cmd,
					UpdateCommand:  tc.updateCmd,
				},
			})
			patched := ff.patchedCardsSnapshot()
			if len(patched) == 0 {
				t.Fatalf("expected patched completion card for %s", tc.name)
			}
			finalCard := patched[len(patched)-1]
			if body := cardMarkdownContent(t, finalCard); !strings.Contains(body, tc.wantBreadcrumb) {
				t.Fatalf("%s completion card body = %q, want breadcrumb %q", tc.name, body, tc.wantBreadcrumb)
			}
			assertBackControlIsFinal(t, tc.name+" completion", buttonLabelsForTest(finalCard))
			if got := cardBackActionForTest(finalCard); got != tc.wantBackAction {
				t.Fatalf("%s completion back action = %q, want %q", tc.name, got, tc.wantBackAction)
			}

			confirm, err := svc.Prepare("p2p:chat-1", "user-1", backendmaintenance.View{
				Probe:         mgr.probe,
				LatestVersion: "0.5.0",
			})
			if err != nil || confirm.RequestID == "" {
				t.Fatalf("Prepare(%s) = (%+v, %v), want request id", tc.name, confirm, err)
			}
			resp, err := a.bindings.BackendUpgrades.completeUpgradeAction(tc.kind, &feishu.CardAction{
				UserID:      "user-1",
				ActionValue: map[string]any{"request_id": confirm.RequestID, "session_key": "p2p:chat-1"},
			}, tc.name+"_upgrade.cancel")
			if err != nil || resp == nil || resp.Card == nil {
				t.Fatalf("sync cancel(%s) = (%+v, %v), want status card", tc.name, resp, err)
			}
			cancelCard, _ := resp.Card.Data.(map[string]any)
			if body := cardMarkdownContent(t, cancelCard); !strings.Contains(body, tc.wantBreadcrumb) {
				t.Fatalf("%s sync cancel card body = %q, want breadcrumb %q", tc.name, body, tc.wantBreadcrumb)
			}
			assertBackControlIsFinal(t, tc.name+" sync cancel", buttonLabelsForTest(cancelCard))
			if got := cardBackActionForTest(cancelCard); got != tc.wantBackAction {
				t.Fatalf("%s sync cancel back action = %q, want %q", tc.name, got, tc.wantBackAction)
			}
		})
	}
}

type countingInstallManager struct {
	*fakeCodexInstallManager
	latestCalls int
}

func (c *countingInstallManager) LatestVersion(ctx context.Context) (string, error) {
	c.latestCalls++
	return c.fakeCodexInstallManager.LatestVersion(ctx)
}

func TestDSHAndAGYUpgradeRefreshIsLocalOnly(t *testing.T) {
	a, _, _ := newTestApp(t)
	dshMgr := &countingInstallManager{
		fakeCodexInstallManager: &fakeCodexInstallManager{
			probe: install.Probe{
				Command:        "dsh",
				CommandPath:    "/usr/local/bin/dsh",
				CurrentVersion: "0.3.0",
				UpdateCommand:  "npm install -g @deepseek-ai/dsh@latest",
				Supported:      true,
			},
			latest: "0.4.0",
		},
	}
	agyMgr := &countingInstallManager{
		fakeCodexInstallManager: &fakeCodexInstallManager{
			probe: install.Probe{
				Command:        "agy",
				CommandPath:    "/usr/local/bin/agy",
				CurrentVersion: "1.5.32",
				UpdateCommand:  "update",
				Supported:      true,
			},
			latest: "1.5.33",
		},
	}
	origDSH := newDSHInstallManager
	origAGY := newAGYInstallManager
	newDSHInstallManager = func(config.DSHConfig) dshInstallManager { return dshMgr }
	newAGYInstallManager = func(string) agyInstallManager { return agyMgr }
	t.Cleanup(func() {
		newDSHInstallManager = origDSH
		newAGYInstallManager = origAGY
	})

	dispatcher := newCardActionService(a)
	for _, actionName := range []string{"dsh_upgrade.refresh", "agy_upgrade.refresh"} {
		resp, err := dispatcher.dispatch(&feishu.CardAction{
			UserID:      "user-1",
			ChatID:      "chat-1",
			ActionValue: map[string]any{"action": actionName, "session_key": "p2p:chat-1"},
		})
		if err != nil || resp == nil || resp.Card == nil {
			t.Fatalf("dispatch(%s) = (%+v, %v), want rendered card", actionName, resp, err)
		}
		card, ok := resp.Card.Data.(map[string]any)
		if !ok {
			t.Fatalf("dispatch(%s) card type = %T", actionName, resp.Card.Data)
		}
		body := cardMarkdownContent(t, card)
		if !strings.Contains(body, "目标版本: `未检查`") {
			t.Fatalf("dispatch(%s) body = %q, want local-only status without remote latest lookup", actionName, body)
		}
	}
	if dshMgr.latestCalls != 0 || agyMgr.latestCalls != 0 {
		t.Fatalf("latest calls = (dsh=%d, agy=%d), want (0, 0) on local refresh", dshMgr.latestCalls, agyMgr.latestCalls)
	}
}

func TestDSHUpgradeProgressFormatsMultiWordCommandWithoutDuplication(t *testing.T) {
	a, ff, _ := newTestApp(t)
	dshMgr := &fakeCodexInstallManager{
		probe: install.Probe{
			Command:        "dsh",
			CommandPath:    "/usr/local/bin/dsh",
			CurrentVersion: "0.3.0",
			UpdateCommand:  "npm install -g @deepseek-ai/dsh@latest",
			Supported:      true,
		},
		latest: "0.4.0",
	}
	origDSH := newDSHInstallManager
	newDSHInstallManager = func(config.DSHConfig) dshInstallManager { return dshMgr }
	t.Cleanup(func() { newDSHInstallManager = origDSH })

	svc := a.bindings.BackendMaintenance["dsh"]
	if !svc.State.BeginUpgrade(domainbackend.UpgradeSnapshot{CurrentVersion: "0.3.0", TargetVersion: "0.4.0"}) {
		t.Fatal("BeginUpgrade returned false")
	}
	svc.Run(context.Background(), backendmaintenance.Operation{
		MessageID:  "om_progress_1",
		SessionKey: "p2p:chat-1",
		Payload: domainbackend.UpgradePayload{
			CurrentVersion: "0.3.0",
			TargetVersion:  "0.4.0",
			Command:        "dsh",
			UpdateCommand:  "npm install -g @deepseek-ai/dsh@latest",
		},
	})

	patched := ff.patchedCardsSnapshot()
	foundInstalling := false
	for _, card := range patched {
		body := cardMarkdownContent(t, card)
		if strings.Contains(body, "dsh npm install -g") {
			t.Fatalf("found duplicated command prefix in progress card: %q", body)
		}
		if strings.Contains(body, "正在运行 DSH 自升级命令 `npm install -g @deepseek-ai/dsh@latest`") {
			foundInstalling = true
		}
	}
	if !foundInstalling {
		t.Fatalf("expected installing progress card with clean multi-word command, got %d patched cards", len(patched))
	}
}

func TestDSHAndAGYMaintenanceBlockOtherCommands(t *testing.T) {
	for _, tc := range []struct {
		backend     string
		allowedCmd  string
		blockedText string
		begin       func(*Frontend) bool
	}{
		{
			backend:     domainbackend.BackendDSH,
			allowedCmd:  "/dsh",
			blockedText: "DSH 正在维护中",
			begin: func(a *Frontend) bool {
				return a.bindings.Maintenance.BeginDSHRestart(domainbackend.RestartSnapshot{Phase: "restarting"})
			},
		},
		{
			backend:     domainbackend.BackendAGY,
			allowedCmd:  "/agy",
			blockedText: "AGY 正在维护中",
			begin: func(a *Frontend) bool {
				return a.bindings.Maintenance.BeginAGYRestart(domainbackend.RestartSnapshot{Phase: "restarting"})
			},
		},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			a, _, _ := newTestApp(t)
			selectBackendForTest(a, tc.backend)
			if !tc.begin(a) {
				t.Fatalf("Begin restart failed for %s", tc.backend)
			}
			msg := &feishu.InboundMessage{MessageID: "msg-maint", ChatID: "chat-1", ChatType: "p2p", UserID: "user-1"}
			err := a.bindings.Commands.Handle(msg, "/model")
			if err == nil || !strings.Contains(err.Error(), tc.blockedText) {
				t.Fatalf("Handle(/model) during %s maintenance = %v, want %q", tc.backend, err, tc.blockedText)
			}
			if err := a.bindings.Commands.Handle(msg, tc.allowedCmd); err != nil {
				t.Fatalf("Handle(%s) during %s maintenance error = %v", tc.allowedCmd, tc.backend, err)
			}
		})
	}
}
