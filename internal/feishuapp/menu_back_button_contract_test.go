package feishuapp

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	compactview "feidex/internal/adapter/feishu/compaction"
	appdebugviewcmd "feidex/internal/adapter/feishu/debugviewcmd"
	appmaintenance "feidex/internal/adapter/feishu/maintenance"
	appupgradecmd "feidex/internal/adapter/feishu/upgradecmd"
	"feidex/internal/adapter/feishu/upgraderender"
	appworkspacecmd "feidex/internal/adapter/feishu/workspacecmd"
	"feidex/internal/application/upgrade"
	"feidex/internal/codexrpc"
	"feidex/internal/daemon"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func moduleRootForTest(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("Abs(.) error = %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

// TestMenuBackButtonLabelsUseTheSharedLabel keeps the back control label from
// being written out again, either as a destination name (返回模型配置,
// 返回工作区管理, ...) or as a second copy of the shared text. The label is a
// functional contract, not just copy: both orderings that keep the back control
// last match on it, so a renamed back button also silently stops being the final
// card action. The scan covers the packages that actually render cards.
func TestMenuBackButtonLabelsUseTheSharedLabel(t *testing.T) {
	moduleRoot := moduleRootForTest(t)
	scanRoots := []string{
		filepath.Join(moduleRoot, "internal", "feishuapp"),
		filepath.Join(moduleRoot, "internal", "adapter", "feishu"),
	}
	fset := token.NewFileSet()
	scanned := 0
	var offenders []string
	for _, root := range scanRoots {
		scanErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				return parseErr
			}
			scanned++
			ast.Inspect(file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				value, unquoteErr := strconv.Unquote(literal.Value)
				if unquoteErr != nil || !strings.HasPrefix(value, "返回") {
					return true
				}
				rel, _ := filepath.Rel(moduleRoot, path)
				offenders = append(offenders, rel+":"+strconv.Itoa(fset.Position(literal.Pos()).Line)+" "+strconv.Quote(value))
				return true
			})
			return nil
		})
		if scanErr != nil {
			t.Fatalf("scanning %s: %v", root, scanErr)
		}
	}
	if scanned == 0 {
		t.Fatalf("no Go files scanned under %v", scanRoots)
	}
	if len(offenders) > 0 {
		t.Fatalf("menu back controls must reference feishu.MenuBackButtonText (%q) instead of a literal:\n  %s",
			feishu.MenuBackButtonText, strings.Join(offenders, "\n  "))
	}
}

func assertBackControlIsFinal(t *testing.T, name string, labels []string) {
	t.Helper()
	if len(labels) == 0 {
		t.Fatalf("%s: card has no buttons", name)
	}
	backCount := 0
	for i, label := range labels {
		if !feishu.IsMenuBackButtonText(label) {
			continue
		}
		backCount++
		if i != len(labels)-1 {
			t.Fatalf("%s: back control %q is at index %d of %d, want final", name, label, i, len(labels)-1)
		}
	}
	if backCount != 1 {
		t.Fatalf("%s: back control count = %d, want 1 (labels %q)", name, backCount, labels)
	}
}

func buttonLabelsForTest(card map[string]any) []string {
	labels := make([]string, 0, 4)
	for _, button := range cardButtonsForTest(card) {
		text, _ := button["text"].(map[string]any)
		label, _ := text["content"].(string)
		labels = append(labels, label)
	}
	return labels
}

// TestMenuBackControlIsTheFinalAction covers card families whose back control
// used to be labelled after its destination, so nothing was keeping it last.
func TestMenuBackControlIsTheFinalAction(t *testing.T) {
	a, _, _ := newTestApp(t)
	sessionKey := "sess-back-label"
	binding := &state.AgentBinding{
		ID:          defaultBindingID(a.frontendID, "group", "chat-1"),
		FrontendID:  a.frontendID,
		ChatID:      "chat-1",
		ChatType:    "group",
		WorkspaceID: "default",
		Status:      state.AgentBindingStatusActive.String(),
	}

	workspaceCard := a.bindings.WorkspacePresentation.RenderWorkspaceCloneSuccessCard(sessionKey, "ws-1", "/tmp/ws-1")
	assertBackControlIsFinal(t, "workspace clone success", buttonLabelsForTest(workspaceCard))

	quietCard := renderQuietModeMenuCardForTest(a, sessionKey)
	assertBackControlIsFinal(t, "quiet mode", buttonLabelsForTest(quietCard))

	auxCard, err := a.bindings.BindingCommands.renderBindingAuxiliaryModelConfigCard(sessionKey, binding)
	if err != nil {
		t.Fatalf("renderBindingAuxiliaryModelConfigCard() error = %v", err)
	}
	assertBackControlIsFinal(t, "auxiliary model config", buttonLabelsForTest(auxCard))

	compactButtons := compactview.CompactMenuButtons(sessionKey, true)
	compactLabels := make([]string, 0, len(compactButtons))
	for _, button := range compactButtons {
		compactLabels = append(compactLabels, button.Text)
	}
	assertBackControlIsFinal(t, "compact", compactLabels)
}

func cardBackActionForTest(card map[string]any) string {
	for _, button := range cardButtonsForTest(card) {
		text, _ := button["text"].(map[string]any)
		label, _ := text["content"].(string)
		if !feishu.IsMenuBackButtonText(label) {
			continue
		}
		if value, ok := button["value"].(map[string]any); ok {
			if action, ok := value["action"].(string); ok {
				return strings.TrimSpace(action)
			}
		}
		if behaviors, ok := button["behaviors"].([]map[string]any); ok && len(behaviors) > 0 {
			if value, ok := behaviors[0]["value"].(map[string]any); ok {
				if action, ok := value["action"].(string); ok {
					return strings.TrimSpace(action)
				}
			}
		}
		if behaviors, ok := button["behaviors"].([]any); ok && len(behaviors) > 0 {
			if behavior, ok := behaviors[0].(map[string]any); ok {
				if value, ok := behavior["value"].(map[string]any); ok {
					if action, ok := value["action"].(string); ok {
						return strings.TrimSpace(action)
					}
				}
			}
		}
	}
	return ""
}

type fakeUpgradeUnitsForContractTest struct {
	status *upgrade.UnitStatus
}

func (f fakeUpgradeUnitsForContractTest) Query(context.Context, string) (*upgrade.UnitStatus, error) {
	return f.status, nil
}

func (f fakeUpgradeUnitsForContractTest) Cleanup(context.Context, string) error { return nil }

type fakePatchOutboundForContractTest struct {
	cards []map[string]any
}

func (f *fakePatchOutboundForContractTest) PatchCard(_ context.Context, _ string, card map[string]any) error {
	f.cards = append(f.cards, card)
	return nil
}

// TestMenuWorkflowResultCardsCarryFinalBackControl guards every resting
// menu-workflow result and selector card: each must claim a declared
// breadcrumb, carry exactly one final 返回上一级 control, and point to a
// registered handler matching the expected navigation target.
func TestMenuWorkflowResultCardsCarryFinalBackControl(t *testing.T) {
	a, _, fc := newTestApp(t)
	sessionKey := "sess-result-back"
	registered := allRegisteredCardActionKeysForTest()

	assertCard := func(name string, card map[string]any, wantBack string) {
		t.Helper()
		if card == nil {
			t.Fatalf("%s: card is nil", name)
		}
		if line := cardBreadcrumbLine(card); line == "" {
			t.Fatalf("%s: card body missing declared breadcrumb (当前位置：)", name)
		}
		assertBackControlIsFinal(t, name, buttonLabelsForTest(card))
		gotBack := cardBackActionForTest(card)
		if gotBack != wantBack {
			t.Fatalf("%s: back action = %q, want %q", name, gotBack, wantBack)
		}
		if _, ok := registered[gotBack]; !ok {
			t.Fatalf("%s: back action %q has no registered handler", name, gotBack)
		}
	}

	// Backend upgrade & restart cards across all four backends.
	for _, tc := range []struct {
		name     string
		spec     upgraderender.Spec
		wantBack string
	}{
		{"codex", upgraderender.CodexSpec, "menu.group.backend"},
		{"claude", upgraderender.ClaudeSpec, "menu.group.backend"},
		{"dsh", upgraderender.DSHSpec, "menu.dsh_status"},
		{"agy", upgraderender.AGYSpec, "menu.agy_status"},
	} {
		assertCard(tc.name+" upgrade running", upgraderender.RenderUpgradeOperationCard(tc.spec, sessionKey, upgraderender.BackendUpgradeSnapshot{Running: true}), tc.wantBack)
		assertCard(tc.name+" upgrade done", upgraderender.RenderUpgradeOperationCard(tc.spec, sessionKey, upgraderender.BackendUpgradeSnapshot{Result: "success"}), tc.wantBack)
		assertCard(tc.name+" restart running", upgraderender.RenderRestartOperationCard(tc.spec, sessionKey, upgraderender.BackendRestartSnapshot{Running: true}), tc.wantBack)
		assertCard(tc.name+" restart done", upgraderender.RenderRestartOperationCard(tc.spec, sessionKey, upgraderender.BackendRestartSnapshot{Result: "success"}), tc.wantBack)
	}

	// Daemon upgrade running & completion cards.
	origManager, origStartUpgrade := newDaemonManager, startDaemonUpgrade
	t.Cleanup(func() {
		newDaemonManager, startDaemonUpgrade = origManager, origStartUpgrade
	})
	newDaemonManager = func(string) (daemon.Manager, error) {
		return &fakeDaemonManagerForApp{status: &daemon.Status{Installed: true, Running: true, PID: os.Getpid()}}, nil
	}
	startDaemonUpgrade = func(spec daemon.UpgradeSpec) (string, error) { return spec.UnitName, nil }
	if err := a.store.UpsertPending(&state.PendingRequest{
		ID:          "upgrade-back-test",
		Kind:        upgrade.PendingKind,
		SessionKey:  sessionKey,
		OwnerUserID: "user-1",
		Status:      "pending",
		PayloadJSON: mustJSON(appupgradecmd.UpgradePendingPayload{
			TargetVersion:  "v9.9.9",
			BinaryPath:     "/tmp/feidex",
			DownloadURL:    "https://download.test/feidex",
			ExpectedSHA256: "abc123",
		}),
	}); err != nil {
		t.Fatalf("UpsertPending(upgrade-back-test) error = %v", err)
	}
	upgradeResp, err := a.bindings.Upgrades.CompleteUpgradeAction(&feishu.CardAction{
		UserID:      "user-1",
		ActionValue: map[string]any{"request_id": "upgrade-back-test", "session_key": sessionKey},
	}, "upgrade.confirm")
	if err != nil || upgradeResp == nil || upgradeResp.Card == nil {
		t.Fatalf("CompleteUpgradeAction() = (%+v, %v)", upgradeResp, err)
	}
	assertCard("daemon upgrade running", upgradeResp.Card.Data.(map[string]any), "menu.group.system")

	for _, tc := range []struct {
		name   string
		result string
	}{
		{"daemon upgrade success", "success"},
		{"daemon upgrade failed", "failed"},
	} {
		pending := &state.PendingRequest{
			ID:          "poll-" + tc.result,
			Kind:        upgrade.PendingKind,
			SessionKey:  sessionKey,
			FeishuMsgID: "msg-" + tc.result,
			Status:      "upgrading",
			PayloadJSON: mustJSON(appupgradecmd.UpgradePendingPayload{UnitName: "unit-" + tc.result}),
		}
		if err := a.store.UpsertPending(pending); err != nil {
			t.Fatalf("UpsertPending(%s) error = %v", pending.ID, err)
		}
		out := &fakePatchOutboundForContractTest{}
		svc := appmaintenance.NewRuntimeMaintenanceService(appmaintenance.Dependencies{
			Context:    context.Background,
			Repository: a.State(),
			Poller: upgrade.Poller{
				Repository: a.State(),
				Units:      fakeUpgradeUnitsForContractTest{status: &upgrade.UnitStatus{ActiveState: "inactive", Result: tc.result, JournalTail: "boom"}},
			},
			Outbound: out,
		})
		svc.CheckOneUpgrade("test", pending)
		if len(out.cards) != 1 {
			t.Fatalf("%s: patched cards = %d, want 1", tc.name, len(out.cards))
		}
		assertCard(tc.name, out.cards[0], "menu.group.system")
	}

	// Workspace result & selector cards.
	wp := a.bindings.WorkspacePresentation
	assertCard("workspace new success", wp.RenderWorkspaceNewSuccessCard(sessionKey, "ws-1", "/tmp/ws-1"), "menu.workspace")
	assertCard("workspace clone success", wp.RenderWorkspaceCloneSuccessCard(sessionKey, "ws-1", "/tmp/ws-1"), "menu.workspace")
	assertCard("workspace clone manual hint", wp.RenderWorkspaceCloneManualHintCard(sessionKey, "ws-1", "/tmp/ws-1", "err"), "menu.workspace")
	assertCard("workspace clone canceled", wp.RenderWorkspaceCloneCanceledCard(sessionKey, appworkspacecmd.ClonePayload{}, "/tmp", appworkspacecmd.CloneProgressSnapshot{}), "menu.workspace")
	assertCard("workspace worktree success", wp.RenderWorkspaceWorktreeSuccessCard(sessionKey, "ws-1", "/tmp/ws-1"), "menu.workspace")
	assertCard("workspace worktree manual hint", wp.RenderWorkspaceWorktreeManualHintCard(sessionKey, "ws-1", "/tmp/ws-1", "err"), "menu.workspace")
	assertCard("workspace worktree canceled", wp.RenderWorkspaceWorktreeCanceledCard(sessionKey, appworkspacecmd.WorktreePayload{}, nil, appworkspacecmd.CloneProgressSnapshot{}), "menu.workspace")
	assertCard("workspace switch existing", wp.RenderWorkspaceSwitchExistingCard(sessionKey, "ws-1", "/tmp/ws-1", ""), "menu.workspace")
	assertCard("workspace choose", wp.RenderWorkspaceChooseCard(sessionKey), "menu.workspace")

	// Goal saved & cleared cards.
	goalMsg := &feishu.InboundMessage{MessageID: "msg-goal-back", ChatID: "chat-goal-back", ChatType: "p2p", UserID: "user-1"}
	goalSessionKey := seedGoalTestSession(t, a, goalMsg, "thread-goal-1")
	fc.callHook = func(_ context.Context, method string, _ any, out any) error {
		switch method {
		case "thread/goal/set":
			*out.(*codexrpc.ThreadGoalSetResponse) = codexrpc.ThreadGoalSetResponse{
				Goal: testThreadGoal("thread-goal-1", "ship back controls", codexrpc.ThreadGoalStatusActive),
			}
		case "thread/goal/clear":
			*out.(*codexrpc.ThreadGoalClearResponse) = codexrpc.ThreadGoalClearResponse{Cleared: true}
		case "review/start":
			result := out.(*codexrpc.ReviewStartResult)
			result.ReviewThreadID = "thread-review-1"
			result.Turn.ID = "review-turn-1"
		}
		return nil
	}
	goalSavedResp, err := a.bindings.GoalCommands.CompleteGoalEditSubmit(&feishu.CardAction{
		ActionValue: map[string]any{"session_key": goalSessionKey, "thread_id": "thread-goal-1", "status": string(codexrpc.ThreadGoalStatusActive)},
		FormValue:   map[string]any{"objective": "ship back controls"},
		ChatID:      goalMsg.ChatID,
		UserID:      goalMsg.UserID,
	})
	if err != nil || goalSavedResp == nil || goalSavedResp.Card == nil {
		t.Fatalf("CompleteGoalEditSubmit() = (%+v, %v)", goalSavedResp, err)
	}
	assertCard("goal saved", goalSavedResp.Card.Data.(map[string]any), "menu.tools")

	goalClearedResp, err := a.bindings.GoalCommands.CompleteGoalClearAction(&feishu.CardAction{
		ActionValue: map[string]any{"session_key": goalSessionKey, "thread_id": "thread-goal-1"},
		ChatID:      goalMsg.ChatID,
		UserID:      goalMsg.UserID,
	})
	if err != nil || goalClearedResp == nil || goalClearedResp.Card == nil {
		t.Fatalf("CompleteGoalClearAction() = (%+v, %v)", goalClearedResp, err)
	}
	assertCard("goal cleared", goalClearedResp.Card.Data.(map[string]any), "menu.tools")

	// Review form started & canceled cards.
	reviewMsg := &feishu.InboundMessage{MessageID: "msg-review-back", ChatID: "chat-review-back", ChatType: "p2p", UserID: "user-1"}
	reviewSessionKey := a.configView().makeSessionKey(reviewMsg)
	mustUpsertReviewSession(t, a, reviewSessionKey, reviewMsg.ChatID, reviewMsg.ChatType, reviewMsg.UserID, "thread-review-1")
	markSessionThreadLive(a, reviewSessionKey, "thread-review-1")
	if err := a.bindings.ReviewCommands.BeginReviewForm(reviewMsg, reviewFormModeCustom); err != nil {
		t.Fatalf("BeginReviewForm(custom) error = %v", err)
	}
	reviewPending := singleReviewPendingRequest(t, a)
	reviewSubmitResp, err := a.bindings.ReviewCommands.CompleteReviewFormSubmit(&feishu.CardAction{
		ActionValue: map[string]any{"request_id": reviewPending.ID},
		FormValue:   map[string]any{"instructions": "check back buttons"},
		UserID:      reviewMsg.UserID,
		ChatID:      reviewMsg.ChatID,
		MessageID:   reviewPending.FeishuMsgID,
	})
	if err != nil || reviewSubmitResp == nil || reviewSubmitResp.Card == nil {
		t.Fatalf("CompleteReviewFormSubmit() = (toast=%+v card=%v, %v)", reviewSubmitResp.Toast, reviewSubmitResp.Card, err)
	}
	assertCard("review started", reviewSubmitResp.Card.Data.(map[string]any), "menu.review")

	if err := a.store.UpsertPending(&state.PendingRequest{
		ID:          "review-cancel-back",
		Kind:        pendingKindReview,
		SessionKey:  reviewSessionKey,
		OwnerUserID: "user-1",
		Status:      "pending",
		PayloadJSON: mustJSON(map[string]any{"mode": reviewFormModeCustom, "instructions": "focus"}),
	}); err != nil {
		t.Fatalf("UpsertPending(review-cancel-back) error = %v", err)
	}
	reviewCancelResp, err := completePendingFormCancelDispatch(a, &feishu.CardAction{
		UserID:      "user-1",
		ActionValue: map[string]any{"request_id": "review-cancel-back"},
	})
	if err != nil || reviewCancelResp == nil || reviewCancelResp.Card == nil {
		t.Fatalf("completePendingFormCancel(review_form) = (%+v, %v)", reviewCancelResp, err)
	}
	assertCard("review canceled", reviewCancelResp.Card.Data.(map[string]any), "menu.review")

	// Download ready & failed cards.
	assertCard("download ready", appdebugviewcmd.RenderDownloadReadyCard(a.bindings.DebugView, sessionKey, "/workspace/repo/a.txt", "/workspace/repo", feishu.SharedFileResult{FileName: "a.txt", URL: "https://example.test/a", SizeBytes: 128}), "menu.tools")
	assertCard("download failed", appdebugviewcmd.RenderDownloadFailedCard(a.bindings.DebugView, sessionKey, "/workspace/repo/a.txt", "/workspace/repo", "boom"), "menu.tools")

	// Path picker cancel cards for download and local binary upgrade.
	for _, tc := range []struct {
		name     string
		kind     string
		wantBack string
	}{
		{"path picker cancel download", appdebugviewcmd.DownloadFilePendingKind, "menu.tools"},
		{"path picker cancel upgrade local", appupgradecmd.UpgradeLocalBinaryPendingKind, "menu.upgrade"},
	} {
		reqID := "picker-cancel-" + tc.kind
		if err := a.store.UpsertPending(&state.PendingRequest{
			ID:          reqID,
			Kind:        tc.kind,
			SessionKey:  sessionKey,
			OwnerUserID: "user-1",
			Status:      "pending",
			PayloadJSON: mustJSON(appworkspacecmd.PathPickerPayload{RootPath: "/tmp", CurrentPath: "/tmp"}),
		}); err != nil {
			t.Fatalf("UpsertPending(%s) error = %v", reqID, err)
		}
		resp, err := completePathPickerAction(a, &feishu.CardAction{
			UserID:      "user-1",
			ActionValue: map[string]any{"request_id": reqID},
		}, "path_picker.cancel")
		if err != nil || resp == nil || resp.Card == nil {
			t.Fatalf("%s = (%+v, %v)", tc.name, resp, err)
		}
		assertCard(tc.name, resp.Card.Data.(map[string]any), tc.wantBack)
	}
}
