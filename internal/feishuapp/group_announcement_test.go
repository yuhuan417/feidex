package feishuapp

import (
	appfeishuwrap "feidex/internal/adapter/feishu/feishuwrap"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	frontendruntime "feidex/internal/runtime"

	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"feidex/internal/config"
	"feidex/internal/feishu"
	"feidex/internal/state"
)

func newGroupAnnouncementTestApp(t *testing.T, store *state.Store, ff *fakeFeishuClient, frontendID string) *Frontend {
	t.Helper()
	cfg := config.Default()
	cfg.Feishu.Backend = domainbackend.BackendCodex
	cfg.Workspaces[0].Cwd = t.TempDir()
	return prepareTestApp(&Frontend{
		cfg:          cfg,
		store:        store,
		frontendID:   strings.TrimSpace(frontendID),
		feishu:       appfeishuwrap.WrapFeishuClient(ff),
		started:      time.Now(),
		runtimeOwner: testOwnerWithLiveThreads(frontendruntime.NewLiveThreads()),
	})
}

func groupAnnouncementStatusForTest(a *Frontend, chatID string, updatedAt time.Time) groupAnnouncementStatus {
	return buildGroupAnnouncementStatus(
		a.FrontendID(), a.feishu, a.configView().configuredBackend(),
		a.bindings.AnnouncementQuery, a.bindings.ConversationQuery, chatID, updatedAt,
	)
}

func groupAnnouncementRefreshDependenciesForTest(a *Frontend) GroupAnnouncementRefreshDependencies {
	return GroupAnnouncementRefreshDependencies{
		FrontendID: a.FrontendID(), Feishu: a.Feishu(), Config: a.Config(), ConfigMu: a.ConfigMu(),
		FrontendConfigIndex: a.frontendConfigIndex, RuntimeOwner: a.runtimeOwner,
		Announcements: a.bindings.Announcements, AnnouncementQuery: a.bindings.AnnouncementQuery, ConversationQuery: a.bindings.ConversationQuery, Team: a.bindings.Team,
	}
}

func refreshGroupAnnouncementForTest(ctx context.Context, a *Frontend, chatID string) error {
	return refreshGroupAnnouncementStatusNow(ctx, groupAnnouncementRefreshDependenciesForTest(a), chatID)
}

func groupAnnouncementCommonStatusForTest(a *Frontend, updatedAt time.Time) groupAnnouncementStatus {
	return buildGroupAnnouncementCommonStatus(a.feishu, a.bindings.Team, "", updatedAt)
}

func newGroupAnnouncementStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("state.Open() error = %v", err)
	}
	return store
}

func seedGroupAnnouncementBinding(t *testing.T, a *Frontend, chatID string) {
	t.Helper()
	if err := a.State().SaveAgentBinding(&state.AgentBinding{
		ID:          defaultBindingID(a.FrontendID(), "group", chatID),
		FrontendID:  a.FrontendID(),
		ChatType:    "group",
		ChatID:      chatID,
		WorkspaceID: a.cfg.Workspaces[0].ID,
		Status:      state.AgentBindingStatusActive.String(),
	}); err != nil {
		t.Fatalf("SaveAgentBinding() error = %v", err)
	}
}

func seedGroupAnnouncementSession(t *testing.T, a *Frontend, chatID, threadID string) {
	t.Helper()
	key := a.configView().makeSessionKey(&feishu.InboundMessage{ChatType: "group", ChatID: chatID})
	if err := a.State().SaveSession(&conversation.Session{
		Key:            key,
		WorkspaceID:    a.cfg.Workspaces[0].ID,
		ActiveThreadID: threadID,
		ChatType:       "group",
		ChatID:         chatID,
		Status:         conversation.SessionStatusIdle.String(),
		UpdatedAt:      time.Now().Unix(),
	}); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
}

func TestGroupAnnouncementRefreshCreatesBlockAndSkipsStableContent(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	seedGroupAnnouncementSession(t, a, "chat-1", "thread-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("announcement calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	content := ff.announcementCreateCalls[0].content
	for _, want := range []string{
		groupAnnouncementDivider,
		"feidex-status-region:luban-feidex:bot-open",
		groupAnnouncementField("Bot", "luban-feidex"),
		groupAnnouncementField("Machine IP", ""),
		groupAnnouncementField("Workspace", a.cfg.Workspaces[0].Cwd),
		groupAnnouncementField("Backend", "codex"),
		groupAnnouncementField("Thread", "thread-1"),
		groupAnnouncementField("Updated", ""),
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("created content missing %q:\n%s", want, content)
		}
	}
	record := a.State().GroupAnnouncementBlock("group", "chat-1")
	if record == nil || record.BlockID != "announcement-block-created" || record.BotOpenID != "bot-open" || record.LastContentHash == "" {
		t.Fatalf("persisted announcement record = %+v", record)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("second refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 2 || len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("stable refresh should skip writes after verifying block, calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
}

func TestGroupAnnouncementRefreshReadsCurrentRuntimeBackend(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	refresh := GroupAnnouncementRefresh(groupAnnouncementRefreshDependenciesForTest(a))
	selectBackendForTest(a, "claude")

	if err := refresh(context.Background(), "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementCreateCalls) != 1 {
		t.Fatalf("announcement create calls = %d, want 1", len(ff.announcementCreateCalls))
	}
	if got := ff.announcementCreateCalls[0].content; !strings.Contains(got, groupAnnouncementField("Backend", "claude")) {
		t.Fatalf("announcement backend should use the current runtime selection, content:\n%s", got)
	}
}

func TestGroupAnnouncementRefreshRecreatesDeletedPersistedBlock(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	status := groupAnnouncementStatusForTest(a, "chat-1", time.Unix(1700000000, 0))
	if err := a.State().SaveGroupAnnouncementBlock(&state.GroupAnnouncementBlock{
		FrontendID:      a.FrontendID(),
		ChatID:          "chat-1",
		ChatType:        "group",
		BotOpenID:       "bot-open",
		BlockID:         "deleted-block",
		Marker:          status.marker,
		LastContentHash: status.stableHash,
	}); err != nil {
		t.Fatalf("SaveGroupAnnouncementBlock() error = %v", err)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("deleted persisted block calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BlockID != "announcement-block-created" || record.LastContentHash != status.stableHash {
		t.Fatalf("recreated announcement record = %+v", record)
	}
}

func TestGroupAnnouncementRefreshCreatesCommonRegionAtTopForPrimary(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	seedGroupAnnouncementSession(t, a, "chat-1", "thread-1")
	if _, err := setGroupPrimary(a, "group", "chat-1", true); err != nil {
		t.Fatalf("setGroupPrimary() error = %v", err)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 2 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("announcement calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	commonCreate := ff.announcementCreateCalls[0]
	if commonCreate.index == nil || *commonCreate.index != 0 {
		t.Fatalf("common create index = %v, want 0", commonCreate.index)
	}
	for _, want := range []string{
		groupAnnouncementCommonTitle,
		groupAnnouncementField("Primary Bot", "luban-feidex"),
		groupAnnouncementField("Marker", groupAnnouncementCommonMarker),
		groupAnnouncementField("Updated", ""),
	} {
		if !strings.Contains(commonCreate.content, want) {
			t.Fatalf("common content missing %q:\n%s", want, commonCreate.content)
		}
	}
	botCreate := ff.announcementCreateCalls[1]
	if botCreate.index != nil {
		t.Fatalf("bot create index = %v, want append", *botCreate.index)
	}
	if len(ff.announcementBlocks) < 2 || !strings.Contains(ff.announcementBlocks[0].Text, groupAnnouncementCommonMarker) {
		t.Fatalf("announcement block order = %+v, want common block first", ff.announcementBlocks)
	}
	if record := a.State().GroupAnnouncementBlock(groupAnnouncementCommonChatType, "chat-1"); record == nil || record.BlockID != "announcement-block-created" || record.BotOpenID != "bot-open" || record.LastContentHash == "" {
		t.Fatalf("persisted common announcement record = %+v", record)
	}
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BlockID != "announcement-block-created-next" || record.BotOpenID != "bot-open" || record.LastContentHash == "" {
		t.Fatalf("persisted bot announcement record = %+v", record)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("second refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 2 || len(ff.announcementCreateCalls) != 2 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("stable common refresh should not rewrite, calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
}

func TestGroupAnnouncementRefreshSkipsCommonRegionForNonPrimary(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-a-open", botName: "bot-a"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	if _, err := setGroupPrimary(a, "group", "chat-1", false); err != nil {
		t.Fatalf("setGroupPrimary(false) error = %v", err)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementCreateCalls) != 1 {
		t.Fatalf("create calls = %d, want only this bot's status block", len(ff.announcementCreateCalls))
	}
	created := ff.announcementCreateCalls[0]
	if created.index != nil || strings.Contains(created.content, groupAnnouncementCommonMarker) {
		t.Fatalf("non-primary common create = index %v content:\n%s", created.index, created.content)
	}
	if record := a.State().GroupAnnouncementBlock(groupAnnouncementCommonChatType, "chat-1"); record != nil {
		t.Fatalf("non-primary persisted common record = %+v", record)
	}
}

func TestGroupAnnouncementRefreshUpdatesExistingCommonRegionByPrimary(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{
		botOpenID: "bot-open",
		botName:   "luban-feidex",
		announcementBlocks: []feishu.AnnouncementBlock{{
			BlockID: "common-block",
			Text: strings.Join([]string{
				groupAnnouncementCommonTitle,
				groupAnnouncementField("Primary Bot", "old-primary"),
				groupAnnouncementField("Marker", groupAnnouncementCommonMarker),
			}, "\n"),
		}},
	}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	if _, err := setGroupPrimary(a, "group", "chat-1", true); err != nil {
		t.Fatalf("setGroupPrimary() error = %v", err)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementUpdateCalls) != 1 || ff.announcementUpdateCalls[0].blockID != "common-block" {
		t.Fatalf("common update calls = %+v, want common-block", ff.announcementUpdateCalls)
	}
	if !strings.Contains(ff.announcementUpdateCalls[0].content, groupAnnouncementField("Primary Bot", "luban-feidex")) {
		t.Fatalf("common update content missing primary bot name:\n%s", ff.announcementUpdateCalls[0].content)
	}
	if record := a.State().GroupAnnouncementBlock(groupAnnouncementCommonChatType, "chat-1"); record == nil || record.BlockID != "common-block" || record.BotOpenID != "bot-open" {
		t.Fatalf("persisted common record = %+v", record)
	}
}

func TestGroupAnnouncementRefreshRecreatesDeletedPersistedCommonRegion(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	if _, err := setGroupPrimary(a, "group", "chat-1", true); err != nil {
		t.Fatalf("setGroupPrimary() error = %v", err)
	}
	status := groupAnnouncementCommonStatusForTest(a, time.Unix(1700000000, 0))
	if err := a.State().SaveGroupAnnouncementBlock(&state.GroupAnnouncementBlock{
		FrontendID:      a.FrontendID(),
		ChatID:          "chat-1",
		ChatType:        groupAnnouncementCommonChatType,
		BotOpenID:       "bot-open",
		BlockID:         "deleted-common-block",
		Marker:          status.marker,
		LastContentHash: status.stableHash,
	}); err != nil {
		t.Fatalf("SaveGroupAnnouncementBlock(common) error = %v", err)
	}

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 2 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("deleted common block calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	commonCreate := ff.announcementCreateCalls[0]
	if commonCreate.index == nil || *commonCreate.index != 0 || !strings.Contains(commonCreate.content, groupAnnouncementCommonMarker) {
		t.Fatalf("common recreate call = %+v", commonCreate)
	}
	if record := a.State().GroupAnnouncementBlock(groupAnnouncementCommonChatType, "chat-1"); record == nil || record.BlockID != "announcement-block-created" || record.LastContentHash != status.stableHash {
		t.Fatalf("recreated common record = %+v", record)
	}
}

func TestGroupAnnouncementBotNameFallbacks(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")

	status := groupAnnouncementStatusForTest(a, "chat-1", time.Unix(1700000000, 0))
	if !strings.Contains(status.content, groupAnnouncementField("Bot", "bot-open")) {
		t.Fatalf("status content = %q, want bot open id fallback", status.content)
	}

	ff.botOpenID = ""
	status = groupAnnouncementStatusForTest(a, "chat-1", time.Unix(1700000000, 0))
	if strings.Contains(status.content, groupAnnouncementField("Bot", "bot-a")) || !strings.Contains(status.content, groupAnnouncementField("Bot", "unknown")) {
		t.Fatalf("status content = %q, want unknown fallback without frontend id", status.content)
	}
}

func TestGroupAnnouncementRefreshRecoversExistingBlockByMarker(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{
		botOpenID: "bot-open",
		botName:   "bot-a",
		announcementBlocks: []feishu.AnnouncementBlock{{
			BlockID: "existing-block",
			Text:    "old\n" + groupAnnouncementMarker("bot-a", "bot-open"),
		}},
	}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 0 || len(ff.announcementUpdateCalls) != 1 {
		t.Fatalf("announcement calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	if got := ff.announcementUpdateCalls[0].blockID; got != "existing-block" {
		t.Fatalf("updated block id = %q, want existing-block", got)
	}
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BlockID != "existing-block" {
		t.Fatalf("persisted recovered record = %+v", record)
	}
}

func TestGroupAnnouncementRefreshDoesNotClaimLegacyUnknownMarker(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{
		botOpenID: "bot-open",
		botName:   "luban-feidex",
		announcementBlocks: []feishu.AnnouncementBlock{{
			BlockID: "legacy-block",
			Text:    "old\nfeidex-status-region:default:unknown",
		}},
	}
	a := newGroupAnnouncementTestApp(t, store, ff, "default")
	seedGroupAnnouncementBinding(t, a, "chat-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("create/update calls = %d/%d", len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	created := ff.announcementCreateCalls[0]
	if !strings.Contains(created.content, "feidex-status-region:luban-feidex:bot-open") {
		t.Fatalf("created content missing current marker:\n%s", created.content)
	}
}

func TestGroupAnnouncementRefreshSwallowsRateLimitWithoutRetry(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{
		botOpenID:             "bot-open",
		announcementCreateErr: &feishu.AnnouncementAPIError{HTTPStatus: http.StatusTooManyRequests},
	}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refreshGroupAnnouncementStatusNow() error = %v", err)
	}
	if len(ff.announcementListCalls) != 1 || len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 0 {
		t.Fatalf("rate-limited refresh should not retry, calls list/create/update = %d/%d/%d", len(ff.announcementListCalls), len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record != nil {
		t.Fatalf("rate-limited create persisted record = %+v, want nil", record)
	}
}

func TestGroupAnnouncementRefreshReusesBlockForSameBotIdentity(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open", botName: "luban-feidex"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	b := newGroupAnnouncementTestApp(t, store, ff, "bot-b")
	seedGroupAnnouncementBinding(t, a, "chat-1")
	seedGroupAnnouncementBinding(t, b, "chat-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refresh bot-a error = %v", err)
	}
	if err := refreshGroupAnnouncementForTest(context.Background(), b, "chat-1"); err != nil {
		t.Fatalf("refresh bot-b error = %v", err)
	}
	if len(ff.announcementCreateCalls) != 1 || len(ff.announcementUpdateCalls) != 1 {
		t.Fatalf("create/update calls = %d/%d", len(ff.announcementCreateCalls), len(ff.announcementUpdateCalls))
	}
	if !strings.Contains(ff.announcementCreateCalls[0].content, "feidex-status-region:luban-feidex:bot-open") {
		t.Fatalf("created content missing bot identity marker:\n%s", ff.announcementCreateCalls[0].content)
	}
	if ff.announcementUpdateCalls[0].blockID != "announcement-block-created" {
		t.Fatalf("updated block id = %q, want existing same-bot block", ff.announcementUpdateCalls[0].blockID)
	}
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BlockID == "" {
		t.Fatalf("bot-a record = %+v", record)
	}
	if record := b.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BlockID == "" {
		t.Fatalf("bot-b record = %+v", record)
	}
}

func TestKnownGroupAnnouncementChatIDsDoNotTreatUnknownCanonicalSessionAsGroup(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	if err := a.State().SaveSession(&conversation.Session{
		Key:            "feishu:frontend:bot-a:chat:chat-p2p",
		ChatID:         "chat-p2p",
		ChatType:       "p2p",
		ActiveThreadID: "thread-p2p",
		Status:         conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatalf("SaveSession(p2p) error = %v", err)
	}
	if err := a.State().SaveSession(&conversation.Session{
		Key:            "feishu:frontend:bot-a:chat:chat-unknown",
		ChatID:         "chat-unknown",
		ActiveThreadID: "thread-unknown",
		Status:         conversation.SessionStatusIdle.String(),
	}); err != nil {
		t.Fatalf("SaveSession(unknown) error = %v", err)
	}
	if got := knownGroupAnnouncementChatIDs(a.bindings.AnnouncementQuery); len(got) != 0 {
		t.Fatalf("knownGroupAnnouncementChatIDs() = %#v, want none", got)
	}

	seedGroupAnnouncementBinding(t, a, "chat-unknown")
	if got := knownGroupAnnouncementChatIDs(a.bindings.AnnouncementQuery); len(got) != 1 || got[0] != "chat-unknown" {
		t.Fatalf("knownGroupAnnouncementChatIDs(with binding) = %#v, want chat-unknown", got)
	}
}

func TestKnownGroupAnnouncementChatIDsIncludesPersistedAnnouncementBlocks(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{botOpenID: "bot-open"}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	if err := store.UpsertGroupAnnouncementBlock(&state.GroupAnnouncementBlock{
		ID:         "announcement-existing",
		FrontendID: "bot-a",
		ChatID:     "chat-from-announcement",
		ChatType:   "group",
		BlockID:    "old-block",
		Marker:     groupAnnouncementMarker("bot-open", "bot-open"),
	}); err != nil {
		t.Fatalf("UpsertGroupAnnouncementBlock() error = %v", err)
	}
	if err := store.UpsertGroupAnnouncementBlock(&state.GroupAnnouncementBlock{
		ID:         "announcement-other-frontend",
		FrontendID: "bot-b",
		ChatID:     "chat-other",
		ChatType:   "group",
		BlockID:    "other-block",
	}); err != nil {
		t.Fatalf("UpsertGroupAnnouncementBlock(other frontend) error = %v", err)
	}

	got := knownGroupAnnouncementChatIDs(a.bindings.AnnouncementQuery)
	if len(got) != 1 || got[0] != "chat-from-announcement" {
		t.Fatalf("knownGroupAnnouncementChatIDs() = %#v, want persisted announcement chat", got)
	}
}

// A chat the bot has been removed from stays in state forever (there is no
// handler for being removed), so its announcement refresh used to fail on every
// start: a warning plus a call against a rate-limited endpoint. The first
// failure must mark the chat and later refreshes must skip it without touching
// the API.
func TestGroupAnnouncementRefreshSkipsChatAfterBotAbsent(t *testing.T) {
	store := newGroupAnnouncementStore(t)
	ff := &fakeFeishuClient{
		botOpenID: "bot-open",
		botName:   "luban-feidex",
		announcementListErr: &feishu.AnnouncementAPIError{
			Op:         "docx.chat_announcement_block.list",
			HTTPStatus: http.StatusBadRequest,
			Code:       1772003,
			Msg:        "Operator can NOT be out of the chat.",
		},
	}
	a := newGroupAnnouncementTestApp(t, store, ff, "bot-a")
	seedGroupAnnouncementBinding(t, a, "chat-1")

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("bot-absent refresh should be absorbed, got error = %v", err)
	}
	record := a.State().GroupAnnouncementBlock("group", "chat-1")
	if record == nil || !record.BotAbsent {
		t.Fatalf("expected the chat to be marked bot-absent, record = %+v", record)
	}
	callsAfterFirst := len(ff.announcementListCalls)

	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("second refresh error = %v", err)
	}
	if got := len(ff.announcementListCalls); got != callsAfterFirst {
		t.Fatalf("marked chat must not be refreshed again: calls went %d -> %d", callsAfterFirst, got)
	}

	// Re-adding the bot clears the mark, so the chat converges back to normal.
	ff.announcementListErr = nil
	ff.announcementBlocks = nil
	clearGroupAnnouncementBotAbsent(a.bindings.Announcements, "chat-1")
	if record := a.State().GroupAnnouncementBlock("group", "chat-1"); record == nil || record.BotAbsent {
		t.Fatalf("mark should be cleared after the bot rejoins, record = %+v", record)
	}
	if err := refreshGroupAnnouncementForTest(context.Background(), a, "chat-1"); err != nil {
		t.Fatalf("refresh after clearing mark error = %v", err)
	}
	if got := len(ff.announcementListCalls); got <= callsAfterFirst {
		t.Fatalf("cleared chat should be refreshed again, calls stayed at %d", got)
	}
}
