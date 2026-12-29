package feishuapp

import (
	"context"
	agyadapter "feidex/internal/adapter/backend/agy"
	codexadapter "feidex/internal/adapter/backend/codex"
	dshadapter "feidex/internal/adapter/backend/dsh"
	configadapter "feidex/internal/adapter/config"
	"feidex/internal/adapter/feishu/approval"
	appbackend "feidex/internal/adapter/feishu/backend"
	appdebugviewcmd "feidex/internal/adapter/feishu/debugviewcmd"
	"feidex/internal/adapter/feishu/finalcardpatch"
	"feidex/internal/adapter/feishu/goalcmd"
	feishuoutbound "feidex/internal/adapter/feishu/outbound"
	"feidex/internal/adapter/feishu/planmode"
	appreviewcmd "feidex/internal/adapter/feishu/reviewcmd"
	"feidex/internal/adapter/feishu/threadmenu"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/adapter/feishu/turnmeta"
	"feidex/internal/adapter/feishu/turnstream"
	"feidex/internal/adapter/feishu/upgraderender"
	workspacecards "feidex/internal/adapter/feishu/workspace"
	appworkspacecmd "feidex/internal/adapter/feishu/workspacecmd"
	filesystempicker "feidex/internal/adapter/filesystem/pathpicker"
	statejson "feidex/internal/adapter/storage/json"
	scoped "feidex/internal/adapter/storage/json/scoped"
	"feidex/internal/application"
	"feidex/internal/application/announcement"
	"feidex/internal/application/asyncinput"
	retry "feidex/internal/application/autoretry"
	"feidex/internal/application/backendevents"
	"feidex/internal/application/backendfailure"
	"feidex/internal/application/backendmaintenance"
	"feidex/internal/application/backendselection"
	"feidex/internal/application/cardaction"
	"feidex/internal/application/compaction"
	"feidex/internal/application/continuation"
	"feidex/internal/application/conversation"
	"feidex/internal/application/fileshare"
	frontendapp "feidex/internal/application/frontend"
	"feidex/internal/application/goal"
	"feidex/internal/application/inbound"
	"feidex/internal/application/interaction"
	"feidex/internal/application/modelconfig"
	"feidex/internal/application/pathpicker"
	planapp "feidex/internal/application/plan"
	reviewapp "feidex/internal/application/review"
	"feidex/internal/application/routing"
	"feidex/internal/application/runtimeconfig"
	"feidex/internal/application/submission"
	"feidex/internal/application/threadsettings"
	"feidex/internal/application/turn"
	"feidex/internal/application/upgrade"
	workspaceapp "feidex/internal/application/workspace"
	"feidex/internal/compositionkit"
	"feidex/internal/config"
	"feidex/internal/domain/identity"
	domainsubmission "feidex/internal/domain/submission"
	"feidex/internal/feishu"
	"feidex/internal/runtime"
	agyruntime "feidex/internal/runtime/agy"
	clauderuntime "feidex/internal/runtime/claude"
	codexruntime "feidex/internal/runtime/codex"
	dshruntime "feidex/internal/runtime/dsh"
	"feidex/internal/runtime/maintenance"
	"feidex/internal/runtime/turnbinding"
	upgradeunits "feidex/internal/runtime/upgrade"
	runtimeworkspace "feidex/internal/runtime/workspace"
	"feidex/internal/state"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

func testWorkspacePresentation(a *Frontend) *workspacecards.Presentation {
	if a == nil {
		return compositionkit.NewWorkspacePresentation(compositionkit.WorkspacePresentationDependencies{})
	}
	return compositionkit.NewWorkspacePresentation(compositionkit.WorkspacePresentationDependencies{
		Frontend: identity.FrontendID(a.FrontendID()), Config: a.Config(), ConfigPath: a.cfgPath,
		Mutex: a.ConfigMu(), Scopes: a.State(),
		Backend: ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex),
	})
}

func testStateView(a *Frontend) *scoped.Store {
	if a == nil {
		return nil
	}
	view := scoped.NewScoped(a.store, a.FrontendID(), a.configView().configuredBackend())
	view.RevisionMutex = a.ConfigMu()
	return view
}

// Focused fixtures explicitly construct their complete dependency graph.
func prepareTestApp(a *Frontend) *Frontend {
	if a.frontendConfigIndex == 0 && (a.cfg == nil || len(a.cfg.Frontends) == 0) {
		a.frontendConfigIndex = -1
	}
	if a.runtimeOwner == nil {
		a.runtimeOwner = runtime.NewFrontendOwner()
	}
	if a.transport == nil {
		a.transport = a.feishu
	}
	if a.stateView == nil {
		a.stateView = testStateView(a)
	}
	configSource := configadapter.FrontendSource{WorkspaceSource: configadapter.WorkspaceSource{Value: a.Config(), Mu: a.ConfigMu(), Path: a.cfgPath}, ConfigIndex: a.frontendConfigIndex}
	if a.runtimeOwner.TurnBindings == nil {
		a.runtimeOwner.TurnBindings = turnbinding.NewTracker(a.State().Submission)
	}
	a.bindings = &Bindings{
		TurnStreams: turnstream.NewTracker(), TurnItems: turnitem.NewTracker(), FinalCardPatches: finalcardpatch.NewTracker(), Goals: goal.NewTracker(),
		Submissions: &submission.SubmissionQueueService{}, PendingQueue: &submission.PendingQueueService{},
		Continuation: &continuation.Service{}, Turns: &turn.Service{}, TurnPresentation: &turnstream.Service{},
		Compaction: &compaction.Service{}, GoalContinuation: &goal.Service{}, GoalCommands: &goalcmd.Service{},
		Interactions: &interaction.Service{}, BackendEvents: &backendevents.Service{}, Plan: &planapp.Service{},
	}
	if a.runtimeOwner.EffectRunner == nil {
		runner := NewEffectRunner(testEffectRunnerInputs(a))
		a.runtimeOwner.EffectRunner = &runner
	}
	a.bindings.RuntimeSettings = runtimeconfig.Service{Repository: configadapter.NewRuntimeRepository(configSource)}
	a.bindings.PathPicker = pathpicker.Service{Filesystem: filesystempicker.Filesystem{}}
	a.bindings.AsyncInputs = asyncinput.Service{Deps: asyncinput.Dependencies{Repository: a.State(), Backend: func() string { return a.configView().configuredBackend() }, Context: a.Context, Run: SessionTaskRunner(a.runtimeOwner.SessionActors, func(fn func()) bool {
		return a.runtimeOwner.Lifecycle.Run(fn, a.asyncRunner)
	}), Effects: newEffectRunner(a.runtimeOwner)}}
	a.bindings.WorkspaceSelection = workspaceapp.SelectionService{Frontend: identity.FrontendID(a.FrontendID()), Repository: scoped.WorkspaceSelections{Store: a.State()}, DefaultWorkspaceID: DefaultWorkspaceID(a.Config(), a.ConfigMu())}
	a.bindings.GoalManagement = &goal.Management{Tracker: a.bindings.Goals, Context: a.Context, Gateway: func() (goal.Gateway, error) {
		return RequireGoalGateway(a.configView().configuredBackend(), runtimeViewOf(a.runtimeOwner).getCodex(), runtimeViewOf(a.runtimeOwner).currentDSHCore(), runtimeViewOf(a.runtimeOwner).currentAGYCore())
	}}
	a.bindings.Team = NewTeamService(nil, a.FrontendID(), func() string { return a.configView().configuredBackend() }, a.Feishu(), a.Config(), a.ConfigMu(), *a.runtimeOwner.EffectRunner, a.Context, NewTeamStateAdapter(a.State()))
	a.bindings.SubmissionLookup = submission.SubmissionLookupService{State: a.State(), Runtime: a.runtimeOwner.TurnBindings}
	a.bindings.SubmissionStatus = submission.StatusService{Lookup: a.bindings.SubmissionLookup, Repository: a.State()}
	a.bindings.InteractionLifecycle = interaction.LifecycleService{Repository: a.State(), Frontend: a.FrontendID(), Presentation: InteractionExpiryPresentation(a.Feishu(), a.State(), identity.FrontendID(a.FrontendID()), *a.runtimeOwner.EffectRunner, func(id, reason string) {
		a.bindings.Team.NotifyApprovalClosed(id, reason)
	})}
	a.bindings.ModelAcknowledgements = modelconfig.AcknowledgementService{Repository: a.State()}
	a.bindings.ClaudeFactory = func(cfg config.ClaudeConfig) ClaudeCore {
		return clauderuntime.NewService(testClaudeRuntimePorts(a, cfg))
	}
	dshRuntimeInputs := &DSHRuntimePortInputs{}
	a.bindings.DSHFactory = func(cfg config.DSHConfig) DSHCore {
		inputs := *dshRuntimeInputs
		inputs.Config = cfg
		return dshruntime.NewService(DSHRuntimePorts(inputs))
	}
	a.bindings.DSHStatus = BuildDSHStatus(DSHStatusInputs{
		Config: a.Config(), RuntimeOwner: a.runtimeOwner, Context: a.Context,
		FrontendID: a.FrontendID(), EffectRunner: *a.runtimeOwner.EffectRunner,
		AsyncRunner: a.asyncRunner, MakeSessionKey: SessionKeyBuilder(a.FrontendID()),
		ReplyInThread: false,
	})
	agyRuntimeInputs := &AGYRuntimePortInputs{}
	a.bindings.AGYFactory = func(cfg config.AGYConfig) AGYCore {
		inputs := *agyRuntimeInputs
		inputs.Config = cfg
		return agyruntime.NewService(AGYRuntimePorts(inputs))
	}
	a.bindings.AGYStatus = BuildAGYStatus(AGYStatusInputs{
		Config: a.Config(), RuntimeOwner: a.runtimeOwner, Context: a.Context,
		FrontendID: a.FrontendID(), EffectRunner: *a.runtimeOwner.EffectRunner,
		AsyncRunner: a.asyncRunner, MakeSessionKey: SessionKeyBuilder(a.FrontendID()),
		ReplyInThread: false,
	})
	routingConfiguration := routing.ConfigurationService{Repository: a.State(), Frontend: identity.FrontendID(a.FrontendID())}
	a.bindings.RoutingConfiguration = compositionkit.RoutingConfiguration{ConfigurationService: routingConfiguration, Runner: newEffectRunner(a.runtimeOwner), Context: a.Context()}
	a.bindings.ScopedRoutingConfiguration = compositionkit.ScopedRoutingConfiguration{Service: routing.ScopedConfigurationService{ConfigurationService: routingConfiguration, BackendSource: func() string { return a.configView().configuredBackend() }}, Runner: newEffectRunner(a.runtimeOwner), Context: a.Context()}
	primaryRepository := statejson.NewGroupPrimaryRepository(a.store, a.FrontendID())
	a.bindings.Primary = routing.Service{Repository: primaryRepository}
	feishuClient := a.feishu
	a.bindings.GroupMessages = routing.GroupMessages{Frontend: a.FrontendID(), Primary: a.bindings.Primary, Links: a.State(), SelfOpenID: LiveBotOpenID(feishuClient)}
	a.bindings.Announcements = announcement.Service{Repository: a.State(), Gateway: AnnouncementGateway(a.feishu), Frontend: a.FrontendID(), Primary: func(chatID string) bool {
		enabled, _ := a.bindings.Primary.IsPrimary(a.FrontendID(), "group", chatID)
		return enabled
	}}
	a.bindings.AnnouncementQuery = announcement.Query{Repository: a.State(), Workspaces: configadapter.NewWorkspaceRepositoryForConfig(a.Config(), a.ConfigMu(), a.cfgPath), HasPrimary: func(chatID string) bool {
		record, _ := a.bindings.Primary.Lookup(a.FrontendID(), "group", chatID)
		return record != nil
	}}
	a.bindings.ConversationQuery = conversation.Query{Repository: a.State()}
	if a.runtimeOwner.Announcements == nil {
		a.runtimeOwner.Announcements = runtime.NewCoalescedRefresh(&a.runtimeOwner.Lifecycle, 2*time.Second, 15*time.Second, GroupAnnouncementRefresh(GroupAnnouncementRefreshDependencies{
			FrontendID: a.FrontendID(), Feishu: a.Feishu(), Config: a.Config(), ConfigMu: a.ConfigMu(),
			FrontendConfigIndex: a.frontendConfigIndex, RuntimeOwner: a.runtimeOwner,
			Announcements: a.bindings.Announcements, AnnouncementQuery: a.bindings.AnnouncementQuery, ConversationQuery: a.bindings.ConversationQuery,
		}))
	}
	liveThreads := SubmissionLiveThreads(a.runtimeOwner.LiveThreads, a.State().Session, a.bindings.AnnouncementQuery, a.runtimeOwner.Announcements.Schedule)
	a.bindings.PrimaryInitialization = routing.InitializationService{Repository: primaryRepository, BotCount: func(ctx context.Context, chatID string) (int, error) {
		return feishuClient.GetGroupBotCount(ctx, chatID)
	}, LiveBotOpenID: LiveBotOpenID(feishuClient)}
	a.bindings.TurnMetadata = turnmeta.Service{Tracker: a.runtimeOwner.TurnBindings}
	a.bindings.ItemContext = approval.ItemContext{Items: a.bindings.TurnItems, Started: func(threadID, turnID string) { a.bindings.Turns.BindPendingSubmissionTurn(threadID, turnID, true) }}
	a.bindings.PendingReplies = PendingReplyAdapter{Service: a.bindings.Interactions, Repository: a.State(), OnClosed: func(id, reason string) {
		a.bindings.Team.NotifyApprovalClosed(id, reason)
	}}
	filesystem, git := WorkspaceCreationPorts(a.cfgPath)
	workspaceLifecycle := &workspaceapp.Lifecycle{Frontend: identity.FrontendID(a.FrontendID()), Selection: a.bindings.WorkspaceSelection, Configuration: workspaceapp.ConfigurationService{Repository: configadapter.NewWorkspaceRepository(configSource)}, Repository: configadapter.WorkspaceLifecycleRepository{Source: configSource, Scope: a.State()}}
	a.bindings.WorkspaceCreation = &workspaceapp.CreationService{Filesystem: filesystem, Git: git, Lifecycle: workspaceLifecycle}
	a.bindings.WorkspaceSettings = workspaceapp.SettingsService{Frontend: a.FrontendID(), Repository: configadapter.WorkspaceSettingsRepository{Source: configSource, Scope: a.State(), Backend: func() string { return a.configView().configuredBackend() }}}
	a.bindings.WorkspacePlanning = &workspaceapp.PlanningService{Repository: configadapter.NewWorkspaceRepository(configSource), PendingRequests: a.State().PendingRequests, ConfigPath: func() string { return a.cfgPath }, BotName: func() string { return currentBotDisplayName(feishuClient) }, FrontendID: a.FrontendID, Paths: runtimeworkspace.PlanningFilesystem{}, Git: runtimeworkspace.PlanningGit{}}
	a.bindings.Forms = &interaction.FormService{Repository: a.State()}
	a.bindings.WorkspaceWorkflow = &workspaceapp.Workflow{Forms: a.bindings.Forms, Planning: a.bindings.WorkspacePlanning, Creation: a.bindings.WorkspaceCreation}
	a.bindings.WorkspacePresentation = testWorkspacePresentation(a)
	platform, releases, artifacts, launcher := UpgradeWorkflowPorts(a.Config(), a.ConfigMu(), a.runtimeOwner)
	a.bindings.UpgradeWorkflow = &upgrade.Service{Forms: a.bindings.Forms, Platform: platform, Releases: releases, Artifacts: artifacts, Launcher: launcher}

	a.bindings.Maintenance = backendmaintenance.NewMaintenanceStateService(
		a.runtimeOwner.MaintenanceTrackers,
		MaintenanceRepository(a.State(), a.FrontendID()),
	)
	a.bindings.StartupState = conversation.StartupState{Repository: a.State(), DefaultWorkspaceID: func() string { return a.bindings.WorkspaceSelection.ResolveSession(nil) }}
	a.bindings.UpgradePoller = upgrade.Poller{Repository: a.State(), Units: upgradeunits.Units{}}
	a.bindings.Notifications = frontendapp.Notifications{Repository: a.State(), Sender: NotificationSender(a.feishu, a.FrontendID(), *a.runtimeOwner.EffectRunner), Context: a.Context}
	a.bindings.MaintenanceCommands = BuildMaintenanceCommands(MaintenanceCommandInputs{
		Context: a.Context, Repository: a.State(), Poller: a.bindings.UpgradePoller,
		Feishu: a.Feishu(), FrontendID: a.FrontendID(), EffectRunner: *a.runtimeOwner.EffectRunner,
		Config: a.Config(), QueueNotification: a.bindings.Notifications.Queue, ReadyChatIDs: maintenance.StartupReadyChatIDs,
		RunAsync: func(fn func()) { a.runtimeOwner.Lifecycle.Run(fn, a.asyncRunner) },
	})
	a.bindings.SubmissionCleanup = maintenance.SubmissionCleanup{Repository: a.State(), Runtime: a.runtimeOwner.TurnBindings, Items: a.bindings.TurnItems}
	configuredBackend := ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex)
	a.bindings.AutoRetry = AutoRetryView(AutoRetryViewInputs{
		Context: a.Context, Config: a.Config(), ConfigMu: a.ConfigMu(), ConfiguredBackend: configuredBackend,
		FrontendID: a.FrontendID(), FrontendConfigIndex: a.frontendConfigIndex, BackendDriver: appbackend.SelectedDriver{Selected: configuredBackend},
		EffectRunner: *a.runtimeOwner.EffectRunner, Feishu: a.Feishu(),
	})
	autoRetryRuntimeDeps := &BackendRuntimeDeps{}
	a.bindings.AutoRetry.Engine = retry.NewEngine(AutoRetryPorts(AutoRetryPortInputs{
		Context: a.Context, Tracker: a.runtimeOwner.AutoRetries, Repository: a.State(), Live: liveThreads,
		Enabled: func() bool { return a.bindings.AutoRetry.Settings().Enabled }, SaveEnabled: a.bindings.RuntimeSettings.SetAutoRetry,
		RuntimeDeps: autoRetryRuntimeDeps, RuntimeOwner: a.runtimeOwner,
		RunAsync:   func(fn func()) { a.runtimeOwner.Lifecycle.Run(fn, a.asyncRunner) },
		FrontendID: a.FrontendID(), Config: a.Config(), ConfigMu: a.ConfigMu(),
		Starter: a.bindings.Submissions, Presenter: a.bindings.AutoRetry,
	}))
	a.bindings.FrontendQuery = frontendapp.Query{Repository: a.State(), Facts: FrontendFacts(a.runtimeOwner, a.bindings.Maintenance), Retrying: a.bindings.AutoRetry.HasBlockingAutoRetry}
	var codexUpgrade codexruntime.UpgradeService
	var backendFailureOwner *backendfailure.BackendFailureService
	var recoverFrontendRuntimeState func() error
	recoverFrontend := func() {
		if recoverFrontendRuntimeState != nil {
			_ = recoverFrontendRuntimeState()
		}
	}
	a.bindings.CodexRecovery = codexruntime.NewRecoveryService(CodexRecoveryPorts(CodexRecoveryPortInputs{
		Runtime: a.BackendRuntimeDeps(), Submissions: a.bindings.Submissions, AsyncRunner: a.asyncRunner,
		BackendFailure: func() *backendfailure.BackendFailureService { return backendFailureOwner },
		StartVerifiedCodexClient: func(ctx context.Context) (codexruntime.CodexClient, error) {
			return codexUpgrade.StartVerifiedCodexClient(ctx)
		},
		RecoverFrontendRuntime: recoverFrontend,
	}))
	codexUpgrade = codexruntime.NewUpgradeService(CodexUpgradePorts(
		a.Config(), a.ConfigMu(), a.FrontendID(), a.frontendConfigIndex,
		a.runtimeOwner, a.BackendRuntimeDeps(), a.bindings.CodexRecovery,
		recoverFrontend,
		func(ctx context.Context) error { return codexUpgrade.CodexSmokeTest(ctx) },
	))
	a.bindings.CodexUpgrade = codexUpgrade
	smoke, active, current, create := ClaudeMaintenancePorts(a.Config(), a.ConfigMu(), a.Context, a.runtimeOwner, a.frontendConfigIndex, a.bindings.ClaudeFactory)
	a.bindings.ClaudeMaintenance = &clauderuntime.Maintenance{Smoke: smoke, Active: active, Current: current, Create: create}
	dshSmoke, dshActive, dshCore := DSHMaintenancePorts(a.Config(), a.ConfigMu(), a.runtimeOwner, a.frontendConfigIndex)
	agySmoke, agyActive, agyCore := AGYMaintenancePorts(a.Config(), a.ConfigMu(), a.runtimeOwner, a.frontendConfigIndex, a.bindings.AGYFactory)
	a.bindings.BackendMaintenance = make(map[string]*backendmaintenance.Service)
	a.bindings.MaintenanceRunners = make(map[string]maintenance.OperationRunner)
	maintenanceFrontend := identity.FrontendID(a.FrontendID())
	maintenanceEffects := newEffectRunner(a.runtimeOwner)
	for kind, name := range map[string]string{"codex": "Codex", "claude": "Claude", "dsh": "DSH", "agy": "AGY"} {
		spec := upgraderender.CodexSpec
		switch kind {
		case "claude":
			spec = upgraderender.ClaudeSpec
		case "dsh":
			spec = upgraderender.DSHSpec
		case "agy":
			spec = upgraderender.AGYSpec
		}
		renderUpgrade := func(sessionKey string, snapshot appbackend.BackendUpgradeSnapshot) map[string]any {
			return upgraderender.RenderUpgradeOperationCard(spec, sessionKey, snapshot)
		}
		renderRestart := func(sessionKey string, snapshot appbackend.BackendRestartSnapshot) map[string]any {
			return upgraderender.RenderRestartOperationCard(spec, sessionKey, snapshot)
		}
		patchCard := func(ctx context.Context, messageID string, card map[string]any) error {
			return maintenanceEffects.Run(ctx, []application.Effect{application.PatchCard{
				Frontend: maintenanceFrontend, MessageID: messageID,
				View: feishuoutbound.Card(card),
			}})
		}
		installer, busy, backendRuntime, publisher := BackendMaintenancePorts(BackendMaintenancePortValues{
			Config: a.Config(), ConfigMu: a.ConfigMu(), Kind: kind,
			Frontend: identity.FrontendID(a.FrontendID()), State: a.bindings.Maintenance,
			CodexUpgrade: a.bindings.CodexUpgrade, ClaudeMaintenance: a.bindings.ClaudeMaintenance,
			DSHActive: dshActive, DSHCore: dshCore, DSHSmoke: dshSmoke,
			AGYActive: agyActive, AGYCore: agyCore, AGYSmoke: agySmoke,
			RenderUpgrade: renderUpgrade, RenderRestart: renderRestart, PatchCard: patchCard,
		})
		service := &backendmaintenance.Service{Name: name, Kind: kind, Forms: a.bindings.Forms, Installer: installer, State: a.runtimeOwner.MaintenanceTrackers.Get(runtime.BackendKey(kind)), BusyReason: busy, Runtime: backendRuntime, Publisher: publisher}
		a.bindings.BackendMaintenance[kind] = service
		a.bindings.MaintenanceRunners[kind] = maintenance.OperationRunner{Lifecycle: &a.runtimeOwner.Lifecycle, Service: service, Executor: a.asyncRunner}
	}
	a.bindings.UpgradePresentation = BuildUpgradePresentation(a.bindings.BackendMaintenance)
	a.bindings.BackendUpgrades = BuildBackendUpgrades(BackendUpgradeInputs{
		SessionKey: SessionKeyBuilder(a.FrontendID()), ReplyInThread: func() bool { return false },
		FrontendID: identity.FrontendID(a.FrontendID()), Runner: *a.runtimeOwner.EffectRunner,
		Lifecycle: &a.runtimeOwner.Lifecycle, AsyncRunner: a.asyncRunner,
		BackendMaintenance: a.bindings.BackendMaintenance, MaintenanceRunners: a.bindings.MaintenanceRunners,
		Maintenance: a.bindings.Maintenance, Presentation: a.bindings.UpgradePresentation,
		Forms: a.bindings.Forms, CodexUpgrade: a.bindings.CodexUpgrade,
	})
	a.bindings.History = BuildHistory(
		identity.FrontendID(a.FrontendID()), a.State(), ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex),
		func() codexadapter.RPCClient { return runtimeViewOf(a.runtimeOwner).currentCodexClient() },
		a.runtimeOwner.Lifecycle.Context, *a.runtimeOwner.EffectRunner,
		SessionKeyBuilder(a.FrontendID()), func(string) bool { return false },
		func() dshadapter.SessionReadClient { return runtimeViewOf(a.runtimeOwner).currentDSHCore() },
		func() agyadapter.SessionReadClient { return runtimeViewOf(a.runtimeOwner).currentAGYCore() },
	)
	bindingScope := NewBindingScope(a.State(), a.configView().normalizeSessionKey, a.bindings.Primary, a.FrontendID())
	commandRegistry := &CommandRegistry{}
	a.bindings.Commands = commandRegistry
	menuCommands := NewMenuCommandService(MenuCommandInputs{
		BindingScope: bindingScope, Capture: a.Feishu(),
		HandleCommand: func(msg *feishu.InboundMessage, raw string) error {
			return a.bindings.Commands.Handle(msg, raw)
		},
		RenderFallback: func(actionName, sessionKey string) (map[string]any, bool) {
			return commandRegistry.RenderFallback(actionName, sessionKey)
		},
	})
	a.bindings.MenuCommands = menuCommands
	asyncCardActions := NewAsyncCardActionService(AsyncCardActionInputs{
		Commands: menuCommands, Lifecycle: &a.runtimeOwner.Lifecycle, AsyncRunner: a.asyncRunner,
		Actors: a.runtimeOwner.SessionActors, Context: a.Context, FrontendID: a.FrontendID(),
		Effects: newEffectRunner(a.runtimeOwner),
	})
	buildDebugViewDependencies := func() appdebugviewcmd.Dependencies {
		return BuildDebugViewDependencies(DebugViewInputs{
			Runtime: a.BackendRuntimeDeps(), Store: a.store, WorkspaceSelection: a.bindings.WorkspaceSelection,
			Feishu: a.Feishu(), FileSharing: a.bindings.FileSharing, State: a.State(),
			TurnBindings: a.runtimeOwner.TurnBindings, WorkspaceConfiguration: a.bindings.WorkspaceConfiguration,
			WorkspacePresentation: a.bindings.WorkspacePresentation, Effects: newEffectRunner(a.runtimeOwner),
			CompleteMenuCommand: menuCommands.Complete,
		})
	}
	debugViewDependencies := buildDebugViewDependencies()
	sharedArtifacts, downloadPresentation, downloadRunner := FileSharePorts(a.feishu, debugViewDependencies, &a.runtimeOwner.Lifecycle, a.runtimeOwner.SessionActors, a.asyncRunner)
	a.bindings.FileSharing = &fileshare.Service{Forms: a.bindings.Forms, Repository: a.State(), Artifacts: sharedArtifacts, Presentation: downloadPresentation, Context: a.Context, Run: downloadRunner}
	debugViewDependencies.FileSharing = a.bindings.FileSharing
	a.bindings.Debug = BuildDebug(debugViewDependencies)
	a.bindings.Usage = BuildUsage(debugViewDependencies)
	a.bindings.FinalCardPatch = BuildFinalCardPatch(FinalCardPatchInputs{
		Context: a.Context, Tracker: a.bindings.FinalCardPatches, Finder: a.State(),
		Patcher: a.Feishu(), RunAsync: a.asyncRunner, Config: a.Config(), State: a.State(),
	})
	a.bindings.ThreadSettings = threadsettings.Service{Repository: a.State()}
	permissionBackend := ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex)
	permissionMenuRenderer := ClaudePermissionMenuRenderer(a.Config(), permissionBackend, a.State().Session)
	a.bindings.PermissionSettings = threadsettings.PermissionService{
		Settings: a.bindings.ThreadSettings,
		Source:   configadapter.ThreadPermissionRepository{Source: configSource, Scope: a.State(), Backend: permissionBackend},
		Runtime:  PermissionRuntime(permissionBackend, a.runtimeOwner.ClaudeCore, a.runtimeOwner.DSHCore, a.runtimeOwner.AGYCore),
		Tasks:    PermissionTasks(&a.runtimeOwner.Lifecycle, a.runtimeOwner.SessionActors, a.asyncRunner),
		Failure:  PermissionFailure(permissionMenuRenderer, a.FrontendID(), *a.runtimeOwner.EffectRunner),
		Context:  a.Context,
	}
	a.bindings.ServiceTier = BuildServiceTier(
		a.bindings.ThreadSettings, a.Context, identity.FrontendID(a.FrontendID()),
		*a.runtimeOwner.EffectRunner, SessionKeyBuilder(a.FrontendID()),
	)
	a.bindings.ModelSnapshots = modelconfig.SnapshotService{Repository: ModelSnapshotRepository(a.Config(), a.ConfigMu(), a.State())}
	a.bindings.ModelSettings = modelconfig.SettingsService{Repository: a.State(), Admission: ModelWriteAdmission(a.bindings.FrontendQuery), Frontend: identity.FrontendID(a.FrontendID())}
	a.bindings.ModelDefaults = modelconfig.DefaultsService{
		Repository: configadapter.ModelDefaultsRepository{Source: configSource, Scope: a.State()},
		Admission:  ModelWriteAdmission(a.bindings.FrontendQuery), Frontend: a.FrontendID(),
		Publisher: ModelDefaultsPublisher(a.runtimeOwner, a.Config(), a.ConfigMu()),
	}
	a.bindings.ModelOptions = modelconfig.OptionsService{Repository: configadapter.ModelOptionsRepository{Source: configSource, Backend: func() string { return a.configView().configuredBackend() }}}
	a.bindings.ModelCommands = BuildModelCommands(ModelCommandInputs{
		Defaults: &a.bindings.ModelDefaults, Options: &a.bindings.ModelOptions, Snapshots: a.bindings.ModelSnapshots,
		Config: a.Config(), ConfigMu: a.ConfigMu(), State: a.State(), RuntimeOwner: a.runtimeOwner,
		FrontendID: a.FrontendID(), FrontendConfigIndex: a.frontendConfigIndex,
		ConfiguredBackend: func() string { return a.configView().configuredBackend() },
	})
	a.bindings.ConversationConfiguration = conversation.Configuration{Models: a.bindings.ModelSnapshots, ServiceName: CodexServiceName(a.Config(), a.ConfigMu())}
	a.bindings.TurnStarter = submission.TurnStarter{Frontend: identity.FrontendID(a.FrontendID()), Effects: newEffectRunner(a.runtimeOwner), Collaboration: a.bindings.Plan}
	a.bindings.BindingPending = routing.PendingService{Configuration: a.bindings.RoutingConfiguration.ConfigurationService, Repository: a.State()}
	a.bindings.BackendConfiguration = BuildBackendConfiguration(BackendConfigurationInputs{
		Config: a.Config(), ConfigMu: a.ConfigMu(), Backend: a.runtimeOwner.Backend,
		FrontendConfigIndex: a.frontendConfigIndex, Store: a.store,
		WorkspaceSelection: a.bindings.WorkspaceSelection, Driver: appbackend.SelectedDriver{Selected: configuredBackend}, ModelCommands: a.bindings.ModelCommands,
	})
	a.bindings.BackendActions = BuildBackendActions(BackendActionInputs{
		State: a.State(), Feishu: a.Feishu(), Submissions: a.bindings.Submissions,
		BindingScope: bindingScope,
		Backend:      configuredBackend, SessionKey: SessionKeyBuilder(a.FrontendID()),
		MenuCommands: menuCommands, AsyncActions: asyncCardActions,
		FrontendID: identity.FrontendID(a.FrontendID()), Effects: *a.runtimeOwner.EffectRunner,
		ReplyInThread: func() bool { return a.configView().replyInThreadEnabled() },
	})
	a.bindings.Skills = compositionkit.NewSkillService(SkillUseCasePorts(a.Config(), a.ConfigMu(), a.Context, a.State(), a.runtimeOwner.PendingSkills, a.FrontendID(), a.runtimeOwner))
	a.bindings.SkillCommands = BuildSkillCommands(SkillCommandInputs{
		Service: a.bindings.Skills, FrontendID: a.FrontendID(), EffectRunner: *a.runtimeOwner.EffectRunner,
		Actors:   a.runtimeOwner.SessionActors,
		RunAsync: func(fn func()) bool { return a.runtimeOwner.Lifecycle.Run(fn, a.asyncRunner) },
	})
	*a.bindings.PendingQueue = submission.NewPendingQueueService(PendingQueuePorts(a.Context, a.State(), a.bindings.SubmissionCleanup, a.Config(), a.ConfigMu(), a.Feishu()))
	a.bindings.Continuation.Deps = ContinuationPorts(a.Config(), a.ConfigMu(), a.Context, a.State(), a.runtimeOwner, a.bindings.Submissions, a.FrontendID(), a.frontendConfigIndex, a.Feishu(), a.bindings.TurnPresentation)
	a.bindings.Compaction.Deps = CompactionPorts(a.Context, a.State(), a.runtimeOwner, a.FrontendID(), a.feishu != nil, func(key string) {
		a.bindings.Team.MarkSessionCompacted(key)
	})
	a.bindings.GoalContinuation.Deps = goal.Dependencies{
		Context: a.Context, Repository: a.State(), Tracker: a.bindings.Goals,
		Presenter: GoalContinuationPresenter(GoalCommandOutbound(identity.FrontendID(a.FrontendID()), newEffectRunner(a.runtimeOwner))),
		Bindings:  a.runtimeOwner.TurnBindings, Replies: a.bindings.Continuation, Streams: a.bindings.TurnPresentation,
		Live:               GoalContinuationLiveThreads(a.runtimeOwner.LiveThreads, a.State(), a.bindings.AnnouncementQuery, a.runtimeOwner.Announcements),
		DefaultWorkspaceID: DefaultWorkspaceID(a.Config(), a.ConfigMu()),
		BelongsToFrontend:  func(key string) bool { return FrontendSessionBelongsToFrontend(a.FrontendID(), key) },
	}
	*a.bindings.GoalCommands = goalcmd.NewService(goalcmd.Dependencies{
		StateProvider:  a.State(),
		Outbound:       GoalCommandOutbound(identity.FrontendID(a.FrontendID()), newEffectRunner(a.runtimeOwner)),
		CardRenderer:   a.feishu,
		GoalManagement: a.bindings.GoalManagement,
		GoalTracker:    a.bindings.Goals,
		MakeSessionKeyFn: func(msg *feishu.InboundMessage) string {
			return GoalCommandSessionKey(a.FrontendID(), msg)
		},
		ReplyInThreadEnabledFn: func(string) bool { return false },
		ActionStringValueFn:    GoalCommandActionStringValue,
		ActionSessionKeyFn:     GoalCommandActionSessionKey,
		CompleteMenuCommandFn: func(action *feishu.CardAction, sessionKey, rawCommand, parentAction string) (*callback.CardActionTriggerResponse, error) {
			return menuCommands.Complete(action, sessionKey, rawCommand, parentAction)
		},
		ContextFn: a.runtimeOwner.Lifecycle.Context,
	})
	a.bindings.Interactions.Deps = InteractionPorts(a.State(), a.bindings.SubmissionLookup)
	a.bindings.InteractionDelivery = &interaction.DeliveryService{Repository: a.State()}
	reviewCards := NewOutboundCardService(OutboundCardInputs{
		RuntimeDeps: a.BackendRuntimeDeps(), Feishu: a.Feishu(), AsyncRunner: a.asyncRunner,
		InteractionDelivery: a.bindings.InteractionDelivery, TurnPresentation: a.bindings.TurnPresentation,
		Continuation: a.bindings.Continuation, FinalCardPatch: a.bindings.FinalCardPatch,
		TurnFinalFooter: a.bindings.TurnMetadata.TurnFinalFooterLines,
	})
	a.bindings.OutboundCards = reviewCards
	review := reviewapp.NewService(ReviewPorts(ReviewPortInputs{
		Runtime: a.BackendRuntimeDeps(), Forms: a.bindings.Forms, Delivery: a.bindings.InteractionDelivery,
		Context: a.Context, Repository: a.State(), Submissions: a.bindings.Submissions,
		PendingQueue: a.bindings.PendingQueue, Cards: reviewCards,
	}))
	a.bindings.Review = &review
	queuedNotice, expirePlan := SubmissionNoticePorts(SubmissionNoticeInputs{
		Config: a.Config(), ConfigMu: a.ConfigMu(), FrontendID: a.FrontendID(),
		FrontendConfigIndex: a.frontendConfigIndex, State: a.State(), RuntimeOwner: a.runtimeOwner,
		Continuation: a.bindings.Continuation, Feishu: a.feishu, Runner: *a.runtimeOwner.EffectRunner,
	})
	*a.bindings.Submissions = submission.NewSubmissionQueueService(SubmissionPorts(SubmissionPortInputs{
		Plan: a.bindings.Plan, TurnPresentation: a.bindings.TurnPresentation, LiveThreads: liveThreads,
		Config: a.Config(), ConfigMu: a.ConfigMu(), FrontendID: a.FrontendID(),
		FrontendConfigIndex: a.frontendConfigIndex, State: a.State(), Context: a.Context,
		Feishu: a.feishu, RuntimeOwner: a.runtimeOwner, RuntimeDeps: a.BackendRuntimeDeps(),
		AsyncRunner: a.asyncRunner, PendingQueue: a.bindings.Continuation, SkillResolver: a.bindings.Skills,
		Continuation: a.bindings.Continuation, TurnItems: a.bindings.TurnItems, RuntimeMaintenance: a.bindings.SubmissionCleanup,
		AutoRetry: a.bindings.AutoRetry, WorkspaceSelection: a.bindings.WorkspaceSelection,
		ModelSettings: a.bindings.ModelSnapshots, ConversationConfiguration: a.bindings.ConversationConfiguration,
		Starts: a.runtimeOwner.SubmissionStarts, QueuedNotice: queuedNotice, ExpirePlan: expirePlan,
		ReplyText:       SubmissionReplyTextPort(a.FrontendID(), *a.runtimeOwner.EffectRunner),
		MarkQueued:      a.bindings.PendingQueue.MarkSubmissionQueuedReactions,
		MarkRunning:     a.bindings.PendingQueue.MarkSubmissionRunningReactions,
		ClearProcessing: a.bindings.PendingQueue.ClearSubmissionProcessingReactions,
		StartTurn:       a.bindings.TurnStarter.Start, StartReview: a.bindings.Review.StartSubmission,
		PrepareTeamPrompt: func(sessionKey, threadID string, sub *domainsubmission.Submission) string {
			return a.bindings.Team.PrepareTeamPrompt(sessionKey, threadID, sub)
		},
	}))
	turnPlanMode := &planmode.Dependencies{}
	runtimeDeps := a.BackendRuntimeDeps()
	*a.bindings.Turns = turn.NewService(TurnPorts(TurnPortInputs{
		Runtime: runtimeDeps, TurnPresentation: a.bindings.TurnPresentation, Cards: a.bindings.OutboundCards,
		TurnMetadata: a.bindings.TurnMetadata, Continuation: a.bindings.Continuation,
		PendingQueue: a.bindings.PendingQueue, Submissions: a.bindings.Submissions, AutoRetry: a.bindings.AutoRetry,
		SubmissionCleanup: a.bindings.SubmissionCleanup, Compaction: a.bindings.Compaction,
		GoalContinuation: a.bindings.GoalContinuation, PlanMode: turnPlanMode,
		AnnouncementQuery: a.bindings.AnnouncementQuery, Team: a.bindings.Team, AsyncRunner: a.asyncRunner,
	}))
	*a.bindings.TurnPresentation = turnstream.NewService(TurnPresentationPorts(TurnPresentationPortInputs{
		Runtime: runtimeDeps, Turns: a.bindings.Turns, TurnPresentation: a.bindings.TurnPresentation,
		Tracker: a.bindings.TurnStreams, Finder: a.bindings.SubmissionLookup, Items: a.bindings.TurnItems,
		Compaction: a.bindings.Compaction, SubmissionStatus: a.bindings.SubmissionStatus, Cards: a.bindings.OutboundCards,
	}))
	pendingCards := NewPendingCardDeliveryService(PendingCardDeliveryInputs{
		Interactions: a.bindings.InteractionDelivery, Lifecycle: &a.runtimeOwner.Lifecycle,
		Frontend: identity.FrontendID(a.FrontendID()), Deduper: a.runtimeOwner.EffectDeduper,
		Turns: a.bindings.TurnPresentation, Runner: *a.runtimeOwner.EffectRunner, Ready: a.Feishu() != nil,
		ResolveMediator: func() PendingInteractionMediator { return a.bindings.Team },
	})
	a.bindings.ServerRequests = BuildServerRequests(ServerRequestInputs{
		State: a.State(), Feishu: a.Feishu(), PendingReplies: a.bindings.PendingReplies,
		SubmissionLookup: a.bindings.SubmissionLookup, PendingCards: pendingCards, EffectRunner: *a.runtimeOwner.EffectRunner,
		FrontendID: identity.FrontendID(a.FrontendID()), ConfiguredBackend: func() string { return a.configView().configuredBackend() },
		RuntimeOwner: a.runtimeOwner, WorkspaceConfigured: true,
	})
	a.bindings.ClaudeSupport = BuildClaudeSupport(ClaudeSupportInputs{
		State: a.State(), Feishu: a.Feishu(), PendingReplies: a.bindings.PendingReplies,
		PendingCards: pendingCards, EffectRunner: *a.runtimeOwner.EffectRunner,
		FrontendID: identity.FrontendID(a.FrontendID()), ClaudeCore: a.runtimeOwner.ClaudeCore,
		WorkspaceConfigured: true,
		CancelPending: func(pending *state.PendingRequest) error {
			return a.bindings.ServerRequests.AdapterForPending(pending).CancelPending(pending)
		},
	})
	a.bindings.TurnReconciliation = turn.Reconciliation{Gateway: TurnReconciliationGateway(a.BackendRuntimeDeps()), Session: a.State().Session, SawFinal: a.bindings.TurnPresentation.StreamSawFinal, Finish: a.bindings.Turns.FinishTurn, Context: a.Context}
	a.bindings.ClaudeReconciliation = turn.StoppedReconciliation{Stopped: ClaudeSessionStopped(ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex), a.runtimeOwner.ClaudeCore), Session: a.State().Session, Finish: a.bindings.Turns.FinishTurn}
	workspaceRepository := configadapter.NewWorkspaceRepository(configSource)
	a.bindings.BackendEvents.Deps = backendevents.Dependencies{
		Lifecycle: a.bindings.Turns, Items: a.bindings.TurnItems, Presentation: a.bindings.TurnPresentation,
		Compaction: a.bindings.Compaction, Submissions: a.bindings.SubmissionStatus,
		Usage: a.runtimeOwner.TurnBindings, Goals: a.bindings.Goals, Interactions: a.bindings.Interactions,
		InteractionPresenter: BackendInteractionPresenter(BackendInteractionPresenterPorts{
			FindSubmissionByTurn:      a.bindings.SubmissionLookup.FindSubmissionByTurn,
			MergeApprovalPresentation: a.bindings.ItemContext.MergePresentation,
			WorkspaceCwd: func(workspaceID string) string {
				workspace, err := workspaceRepository.Get(workspaceID)
				if err != nil || workspace == nil {
					return ""
				}
				return workspace.Cwd
			},
			SendApprovalCardPresentation: a.bindings.ServerRequests.SendApprovalCardPresentation,
			SendUserInputCard:            a.bindings.ServerRequests.SendUserInputCard,
			SendUserInputFormCard:        a.bindings.ServerRequests.SendUserInputFormCard,
			SendElicitationURLCard:       a.bindings.ServerRequests.SendElicitationURLCard,
			SendElicitationFormCard:      a.bindings.ServerRequests.SendElicitationFormCard,
			ReplyCodexError:              CodexErrorReplyPort(a.runtimeOwner),
		}),
	}
	failureCards := NewOutboundCardService(OutboundCardInputs{
		RuntimeDeps: runtimeDeps, Feishu: a.Feishu(), AsyncRunner: a.asyncRunner,
		InteractionDelivery: a.bindings.InteractionDelivery, TurnPresentation: a.bindings.TurnPresentation,
		Continuation: a.bindings.Continuation, FinalCardPatch: a.bindings.FinalCardPatch,
		TurnFinalFooter: a.bindings.TurnMetadata.TurnFinalFooterLines,
	})
	failure := backendfailure.NewBackendFailureService(BackendFailurePorts(BackendFailurePortInputs{
		Runtime: runtimeDeps, TurnPresentation: a.bindings.TurnPresentation, Compaction: a.bindings.Compaction,
		InteractionLifecycle: a.bindings.InteractionLifecycle, AutoRetry: a.bindings.AutoRetry,
		SubmissionCleanup: a.bindings.SubmissionCleanup, PendingQueue: a.bindings.PendingQueue,
		Submissions: a.bindings.Submissions, Cards: failureCards, AsyncRunner: a.asyncRunner,
	}))
	a.bindings.BackendFailure = &failure
	backendFailureOwner = a.bindings.BackendFailure
	inboundService := &inbound.Service{}
	forwardService := inbound.ForwardService{Gateway: ForwardGateway(a.feishu), Tasks: ForwardTasks(&a.runtimeOwner.Lifecycle, a.asyncRunner), Context: a.Context, Process: ForwardProcessor(a.runtimeOwner.SessionActors, SessionKeyBuilder(a.FrontendID()), func(msg *application.InboundMessage) error { return inboundService.ProcessMessage(msg) }), Queued: a.bindings.PendingQueue.MarkMessagesQueuedReactions, Clear: a.bindings.PendingQueue.ClearMessageProcessingReactions, Failed: ForwardFailure(a.runtimeOwner.Lifecycle.Context, a.FrontendID(), *a.runtimeOwner.EffectRunner)}
	a.bindings.ForwardInputs = forwardService
	a.bindings.Conversations = &conversation.Service{Deps: ConversationPorts(ConversationPortInputs{
		Config: a.Config(), ConfigMu: a.ConfigMu(), FrontendID: a.FrontendID(),
		FrontendConfigIndex: a.frontendConfigIndex, Context: a.Context,
		Repository: a.State(), RuntimeOwner: a.runtimeOwner, LiveThreads: liveThreads,
		ModelSettings: a.bindings.ModelSnapshots,
		ThreadBinding: conversation.ThreadBindingDependencies{
			Lookup: a.bindings.SubmissionLookup, Bindings: a.runtimeOwner.TurnBindings, Replies: a.bindings.Continuation,
		},
		ConversationConfiguration: a.bindings.ConversationConfiguration,
		ContinueClaude:            a.bindings.Continuation.ContinueClaudeSessionWithText,
		ContinueDSH:               a.bindings.Continuation.ContinueDSHSessionWithText,
		ContinueAGY:               a.bindings.Continuation.ContinueAGYSessionWithText,
		TurnPresentation:          a.bindings.TurnPresentation,
	})}
	workspaceCommandDependencies := BuildWorkspaceCommandDependencies(WorkspaceCommandInputs{
		Runtime: a.BackendRuntimeDeps(), Store: a.store, WorkspaceSelection: a.bindings.WorkspaceSelection,
		Settings: a.bindings.WorkspaceSettings, Planning: a.bindings.WorkspacePlanning, Workflow: a.bindings.WorkspaceWorkflow,
		Forms: a.bindings.Forms, FrontendID: a.FrontendID(), Effects: newEffectRunner(a.runtimeOwner),
		Feishu: a.Feishu(), Presentation: a.bindings.WorkspacePresentation,
	})
	a.bindings.WorkspaceCommand = workspaceCommandDependencies
	a.bindings.WorkspaceConfiguration = BuildWorkspaceConfigurationService(WorkspaceConfigurationInputs{
		Dependencies: workspaceCommandDependencies, State: a.State(), LiveThreads: a.runtimeOwner.LiveThreads,
		Conversations: a.bindings.Conversations, Presentation: a.bindings.WorkspacePresentation,
		CompleteMenuCommand: menuCommands.Complete, FrontendID: a.FrontendID(),
		Effects: newEffectRunner(a.runtimeOwner), ReplyInThread: a.configView().replyInThreadEnabled(),
	})
	a.bindings.WorkspaceManagement = BuildWorkspaceManagementService(WorkspaceManagementInputs{
		Dependencies: workspaceCommandDependencies, State: a.State(), RuntimeOwner: a.runtimeOwner,
		AsyncRunner: a.asyncRunner, Conversations: a.bindings.Conversations, BindingScope: bindingScope,
		AnnouncementQuery: a.bindings.AnnouncementQuery, CompleteMenuCommand: menuCommands.Complete,
		FrontendID: a.FrontendID(), Effects: newEffectRunner(a.runtimeOwner),
		ReplyInThread: a.configView().replyInThreadEnabled(), Presentation: a.bindings.WorkspacePresentation,
	})
	downloadDependencies := buildDebugViewDependencies()
	downloadDependencies.FileSharing = a.bindings.FileSharing
	a.bindings.DebugView = downloadDependencies
	a.bindings.Download = BuildDebug(downloadDependencies).CommandDownload
	a.bindings.Upgrades = BuildUpgrades(UpgradeInputs{
		Context: a.Context, Config: a.Config(), ConfigMu: a.ConfigMu(), ConfiguredBackend: configuredBackend,
		FrontendID: a.FrontendID(), FrontendConfigIndex: a.frontendConfigIndex, State: a.State(),
		Feishu: a.Feishu(), EffectRunner: *a.runtimeOwner.EffectRunner,
		WorkspacePresentation: a.bindings.WorkspacePresentation, WorkspaceConfiguration: a.bindings.WorkspaceConfiguration,
		Workflow: a.bindings.UpgradeWorkflow,
	})
	actors, replayRunner := BindingReplayPorts(a.runtimeOwner.SessionActors, a.runtimeOwner)
	a.bindings.BindingReplay = runtime.BindingReplay{Service: a.bindings.BindingPending, Runner: replayRunner, Actors: actors}
	a.bindings.WorkspaceEffects = workspaceapp.EffectService{Lifecycle: a.bindings.WorkspaceCreation.Lifecycle, Runtime: WorkspaceEffectRuntime(&a.runtimeOwner.Lifecycle, a.asyncRunner, actors, a.runtimeOwner.LiveThreads, a.bindings.BindingReplay), Conversations: a.bindings.Conversations, Context: a.Context, RefreshGroup: a.runtimeOwner.Announcements.Schedule}
	a.bindings.WorkspaceWorkflow.Effects = a.bindings.WorkspaceEffects
	a.bindings.GroupWorkspaces = workspaceapp.GroupService{Frontend: identity.FrontendID(a.FrontendID()), Repository: a.State(), Bindings: a.State(), Creation: a.bindings.WorkspaceCreation, Planning: a.bindings.WorkspacePlanning, Effects: a.bindings.WorkspaceEffects}
	a.bindings.BindingCommands = BuildBindingCommands(bindingCommandInputsForTest(a, bindingScope))
	a.bindings.ConversationRecovery = conversation.NewRecovery(ConversationRecoveryPorts(
		a.Config(), a.ConfigMu(), a.frontendConfigIndex, a.State(),
		a.bindings.Conversations, a.runtimeOwner, a.bindings.CodexRecovery, a.bindings.ConversationConfiguration,
	))
	a.bindings.StartupRecovery = maintenance.NewStartupRecovery(StartupRecoveryPorts(StartupRecoveryPortInputs{
		Runtime: a.BackendRuntimeDeps(), StartupState: a.bindings.StartupState,
		CleanupExpiredAttachments: func() { a.bindings.MaintenanceCommands.CleanupExpiredAttachments() },
		RestoreConversationState:  a.bindings.ConversationRecovery.Restore,
		SendText:                  newEffectOutbound(a.FrontendID(), *a.runtimeOwner.EffectRunner).SendText,
	}))
	recoverFrontendRuntimeState = a.bindings.StartupRecovery.RecoverFrontendRuntimeState
	backendSwitch := backendselection.NewService(BackendSwitchPorts(BackendSwitchPortInputs{
		RuntimeDeps: a.BackendRuntimeDeps(), Transition: &a.runtimeOwner.BackendTransition,
		FrontendQuery: a.bindings.FrontendQuery, StartupRecovery: a.bindings.StartupRecovery,
		Announcements: a.runtimeOwner.Announcements, AnnouncementQuery: a.bindings.AnnouncementQuery,
	}))
	a.bindings.BackendSwitch = &backendSwitch
	a.bindings.BackendSelection = BuildBackendSelection(BackendSelectionInputs{
		RuntimeDeps: a.BackendRuntimeDeps(), RuntimeOwner: a.runtimeOwner, AsyncRunner: a.asyncRunner,
		State: a.State(), Feishu: a.Feishu(), WorkspaceSelection: a.bindings.WorkspaceSelection,
		UseCase: a.bindings.BackendSwitch, AnnouncementQuery: a.bindings.AnnouncementQuery,
		StartupRecovery: a.bindings.StartupRecovery, AutoRetry: a.bindings.AutoRetry, FrontendQuery: a.bindings.FrontendQuery,
	})
	inboundBackend := ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex)
	inboundSessionKey := SessionKeyBuilder(a.FrontendID())
	inboundService.Deps = InboundPorts(InboundPortInputs{
		FrontendID: a.FrontendID(), Context: a.Context, SessionKey: inboundSessionKey,
		Feishu: a.Feishu(), Primary: a.bindings.Primary, PrimaryInitialization: a.bindings.PrimaryInitialization,
		GroupMessages: a.bindings.GroupMessages, Requests: a.bindings.ServerRequests,
		InteractionLifecycle:  a.bindings.InteractionLifecycle,
		CompleteWorkspaceText: a.bindings.WorkspaceManagement.CompleteWorkspaceNewText,
		ClaudeSupport:         a.bindings.ClaudeSupport, Continuation: a.bindings.Continuation,
		PendingQueue: a.bindings.PendingQueue, Config: a.Config(), BindingPending: a.bindings.BindingPending,
		StoreReady: a.store != nil, StateReady: a.State() != nil,
		GateContext: a.runtimeOwner.Lifecycle.Context, Effects: *a.runtimeOwner.EffectRunner,
		WorkspaceMenu: a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard,
		LocalBackend:  inboundBackend,
		HandleCommand: func(msg *application.InboundMessage, text string) error {
			return a.bindings.Commands.Handle(msg, text)
		},
		SelectBackend: a.bindings.BackendSelection.ReplyBackendSelectionCard,
		BlockedReason: a.runtimeOwner.BackendTransition.BackendSwitchBlockedReasonForTraffic,
		RuntimeDeps:   a.BackendRuntimeDeps(), Queue: a.bindings.Submissions,
		RefreshGroup: func(chatID, _ string) { scheduleGroupAnnouncementStatusRefresh(a.runtimeOwner.Announcements, chatID) },
		FlushNotifications: func(msg *application.InboundMessage) {
			if msg != nil && a.Feishu() != nil && a.store != nil {
				a.bindings.Notifications.Flush(msg.ChatID, msg.UserID)
			}
		},
		PrefetchForward: forwardService.Start,
	})
	a.bindings.Inbound = inboundService
	controls := conversation.NewControls(ConversationControlPorts(ConversationControlInputs{
		Repository: a.State(), Config: a.Config(), ConfigMu: a.ConfigMu(),
		FrontendID: a.FrontendID(), FrontendConfigIndex: a.frontendConfigIndex,
		Conversations: a.bindings.Conversations, Pending: a.bindings.PendingQueue,
		RetryTracker: a.runtimeOwner.AutoRetries, AutoRetry: a.bindings.AutoRetry,
		Runtime: a.BackendRuntimeDeps(), Context: a.Context,
	}))
	a.bindings.ConversationControls = &controls
	a.bindings.ThreadMenu = threadmenu.NewService(BuildThreadMenuDependencies(ThreadMenuInputs{
		Runtime: a.BackendRuntimeDeps(), Store: a.store, State: a.State(), Conversations: a.bindings.Conversations,
		BindingScope: bindingScope, ConversationQuery: a.bindings.ConversationQuery, PendingQueue: a.bindings.PendingQueue,
		WorkspaceConfiguration: a.bindings.WorkspaceConfiguration, WorkspaceSelection: a.bindings.WorkspaceSelection,
		ConversationControls: a.bindings.ConversationControls, ThreadSettings: a.bindings.ThreadSettings,
		PermissionSettings: a.bindings.PermissionSettings, BackendActions: a.bindings.BackendActions,
		AutoRetry: a.bindings.AutoRetry, CompleteMenuCommand: menuCommands.Complete,
	}))
	planSource, planCatalog, planWorkspaces := PlanPorts(a.Config(), a.ConfigMu(), a.bindings.ModelSnapshots, a.runtimeOwner)
	*a.bindings.Plan = planapp.Service{Forms: a.bindings.Forms, Delivery: a.bindings.InteractionDelivery, Repository: a.State(), Settings: planapp.SettingsService{Source: planSource, Catalog: planCatalog, Context: a.Context}, Conversations: a.bindings.Conversations, Workspaces: planWorkspaces, Queue: a.bindings.Submissions}
	*turnPlanMode = PlanModePorts(PlanModePortInputs{
		Runtime: a.BackendRuntimeDeps(), UseCase: a.bindings.Plan, Continuation: a.bindings.Continuation,
		State: a.State(), ModelSnapshots: a.bindings.ModelSnapshots,
		WorkspaceSelection: a.bindings.WorkspaceSelection, Submissions: a.bindings.Submissions,
		Conversations: a.bindings.Conversations, Feishu: a.Feishu(), AsyncRunner: a.asyncRunner,
	})
	a.bindings.PlanMode = *turnPlanMode
	reviewCommandDependencies := BuildReviewCommandDependencies(ReviewCommandInputs{
		Runtime: a.BackendRuntimeDeps(), Store: a.store, WorkspaceSelection: a.bindings.WorkspaceSelection,
		UseCase: a.bindings.Review, Submissions: a.bindings.Submissions, BindingScope: bindingScope,
		PendingQueue: a.bindings.PendingQueue, QueuedNotice: a.bindings.OutboundCards, Feishu: a.Feishu(),
		State: a.State(), Effects: newEffectRunner(a.runtimeOwner), AsyncActions: asyncCardActions,
	})
	a.bindings.ReviewCommand = reviewCommandDependencies
	a.bindings.ReviewCommands = appreviewcmd.NewReviewFormService(reviewCommandDependencies)
	*commandRegistry = BuildCommandRegistry(CommandRegistryInputs{
		Features: BuildFeatureRegistryInputs(BuildCommandFeatureInputs(CommandFeatureDependencies{
			BindingScope: bindingScope, BindingCommands: a.bindings.BindingCommands,
			BackendSelection: a.bindings.BackendSelection, BackendConfiguration: a.bindings.BackendConfiguration,
			ReviewCommands: a.bindings.ReviewCommands, RuntimeSettings: a.bindings.RuntimeSettings,
			QuietMode: ConfiguredQuietModeBuilder(a.Config(), a.ConfigMu(), a.frontendConfigIndex),
			PlanMode:  a.bindings.PlanMode, GoalCommands: a.bindings.GoalCommands,
			BackendActions: a.bindings.BackendActions, Compaction: a.bindings.Compaction, Download: a.bindings.Download,
			History: a.bindings.History, SkillCommands: a.bindings.SkillCommands, Usage: a.bindings.Usage,
			ThreadMenu: a.bindings.ThreadMenu, WorkspaceConfiguration: a.bindings.WorkspaceConfiguration,
			WorkspaceManagement: a.bindings.WorkspaceManagement, WorkspacePresentation: a.bindings.WorkspacePresentation,
			ModelCommands: a.bindings.ModelCommands, ModelSettings: a.bindings.ModelSettings,
			ScopedRoutingConfiguration: a.bindings.ScopedRoutingConfiguration, ServiceTier: a.bindings.ServiceTier,
			Debug: a.bindings.Debug, BackendUpgrades: a.bindings.BackendUpgrades,
			DSHStatus:           a.bindings.DSHStatus,
			AGYStatus:           a.bindings.AGYStatus,
			UpgradePresentation: a.bindings.UpgradePresentation, Upgrades: a.bindings.Upgrades, Team: a.bindings.Team,
			State: a.State(), Config: a.Config(), ConfiguredBackend: configuredBackend,
			MakeSessionKey: SessionKeyBuilder(a.FrontendID()), NormalizeSessionKey: a.configView().normalizeSessionKey,
			ConversationQuery: a.bindings.ConversationQuery, Conversations: a.bindings.Conversations,
			Renderer: a.Feishu(), Effects: newEffectRunner(a.runtimeOwner), FrontendID: a.FrontendID(),
		})),
		ConfiguredBackend: configuredBackend, MakeSessionKey: SessionKeyBuilder(a.FrontendID()),
		WorkspaceConfigured:        func() bool { return a.Config() != nil && len(a.Config().Workspaces) > 0 },
		ReplyBackendSelection:      a.bindings.BackendSelection.ReplyBackendSelectionCard,
		BackendSwitchBlockedReason: a.runtimeOwner.BackendTransition.BackendSwitchBlockedReasonForTraffic,
		MaintenanceBlocksCommand:   CommandMaintenanceBlocker(a.BackendRuntimeDeps()),
		QueuePassthrough:           CommandPassthroughQueue(a.bindings.Submissions),
	})
	cardActionFrontendID := a.FrontendID()
	normalizeCardActionSessionKey := func(key string) string {
		return identity.CanonicalSessionKey(cardActionFrontendID, key)
	}
	a.bindings.CardActions = cardaction.NewService(CardActionPorts(
		normalizeCardActionSessionKey,
		a.runtimeOwner.BackendTransition.BackendSwitchBlocksCardAction,
		WorkspaceCardActionInputs{
			BindingCommands: a.bindings.BindingCommands, WorkspaceManagement: a.bindings.WorkspaceManagement,
			WorkspaceConfiguration: a.bindings.WorkspaceConfiguration, ThreadMenu: a.bindings.ThreadMenu,
			CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		},
		a.bindings.WorkspaceConfiguration.WorkspaceDeleteActions(),
		a.bindings.History,
		a.bindings.ServerRequests, a.bindings.ClaudeSupport, a.bindings.ReviewCommands,
		MaintenanceCardActionInputs{
			Upgrades: a.bindings.Upgrades, BackendUpgrades: a.bindings.BackendUpgrades,
			BackendActions: a.bindings.BackendActions,
		}, SystemCardActionInputs{
			Debug: a.bindings.Debug, BackendUpgrades: a.bindings.BackendUpgrades, DSHStatus: a.bindings.DSHStatus, AGYStatus: a.bindings.AGYStatus,
			BackendActions: a.bindings.BackendActions, CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		}, MenuCoreCardActionInputs{
			Backend: configuredBackend, State: a.State(), Renderer: a.Feishu(),
			BackendSelection: a.bindings.BackendSelection, AutoRetry: a.bindings.AutoRetry,
			CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		}, BindingCardActionInputs{
			Backend: configuredBackend, State: a.State(), Renderer: a.Feishu(),
			BindingCommands: a.bindings.BindingCommands, CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		}, ToolsCardActionInputs{
			CompleteMenuCommand: a.bindings.MenuCommands.Complete, Skills: a.bindings.SkillCommands,
			Backend: configuredBackend, State: a.State(), Renderer: a.Feishu(),
			RuntimeSettings: a.bindings.RuntimeSettings,
			QuietMode:       ConfiguredQuietModeBuilder(a.Config(), a.ConfigMu(), a.frontendConfigIndex),
		}, ThreadForkCardActionInputs{
			BindingCommands: a.bindings.BindingCommands, ConversationQuery: a.bindings.ConversationQuery,
			NormalizeSessionKey: normalizeCardActionSessionKey,
			Backend:             configuredBackend, CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		}, ReviewCardActionInputs{
			Dependencies: reviewCommandDependencies, ReviewCommands: a.bindings.ReviewCommands,
			Backend: configuredBackend, CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		}, PlanCardActionInputs{
			CompleteMenuCommand: a.bindings.MenuCommands.Complete,
			Lifecycle:           &a.runtimeOwner.Lifecycle,
			AsyncRunner:         a.asyncRunner,
			Context:             a.Context,
			FrontendID:          a.FrontendID(),
			EffectRunner:        newEffectRunner(a.runtimeOwner),
			State:               a.State(),
			ReplyInThread:       a.configView().replyInThreadEnabled(),
			TransportAvailable:  a.feishu != nil,
		}, GoalCardActionInputs{
			Commands:           *a.bindings.GoalCommands,
			Lifecycle:          &a.runtimeOwner.Lifecycle,
			AsyncRunner:        a.asyncRunner,
			Context:            a.Context,
			FrontendID:         a.FrontendID(),
			EffectRunner:       newEffectRunner(a.runtimeOwner),
			State:              a.State(),
			ReplyInThread:      a.configView().replyInThreadEnabled(),
			TransportAvailable: a.feishu != nil,
		}, CompactCardActionInputs{
			CompleteMenuCommand: a.bindings.MenuCommands.Complete,
			Actions:             a.bindings.BackendActions,
			Compaction:          a.bindings.Compaction,
			State:               a.State(),
			Lifecycle:           &a.runtimeOwner.Lifecycle,
			AsyncRunner:         a.asyncRunner,
			Context:             a.Context(),
			FrontendID:          a.FrontendID(),
			EffectRunner:        newEffectRunner(a.runtimeOwner),
		}, ModelCardActionInputs{
			Backend:                    a.configView().configuredBackend,
			BindingCommands:            a.bindings.BindingCommands,
			BackendConfiguration:       a.bindings.BackendConfiguration,
			ModelCommands:              a.bindings.ModelCommands,
			ModelSettings:              a.bindings.ModelSettings,
			ScopedRoutingConfiguration: a.bindings.ScopedRoutingConfiguration,
			ThreadSettings:             a.bindings.ThreadSettings,
			State:                      a.State(),
			CompleteMenuCommand:        a.bindings.MenuCommands.Complete,
		}, PathPickerActionInputs{
			State: a.State(), Forms: a.bindings.Forms, Picker: a.bindings.PathPicker,
			Planning: a.bindings.WorkspacePlanning, WorkspaceCards: a.bindings.WorkspacePresentation,
			Upgrades: a.bindings.Upgrades, Debug: a.bindings.Debug,
			SimpleStatusCard: func(title, color, body string, buttons []feishu.Button) map[string]any {
				if client := a.Feishu(); client != nil {
					return client.SimpleStatusCard(title, color, body, buttons)
				}
				return nil
			},
		}, a.bindings.ThreadMenu, *turnPlanMode, AsyncUserInputActionInputs{
			State: a.State(), Inputs: a.bindings.AsyncInputs, Context: a.Context,
			FrontendID: a.FrontendID(), EffectRunner: newEffectRunner(a.runtimeOwner),
			SimpleStatusCard: func(title, color, body string, buttons []feishu.Button) map[string]any {
				if client := a.Feishu(); client != nil {
					return client.SimpleStatusCard(title, color, body, buttons)
				}
				return nil
			},
		}, PendingFormCancelActionInputs{
			State: a.State(), ServerRequests: a.bindings.ServerRequests,
			FinalizePending:   a.bindings.PendingReplies.Finalize,
			WorkspaceMenuCard: a.bindings.WorkspacePresentation.RenderWorkspaceMenuCard,
			SimpleStatusCard: func(title, color, body string, buttons []feishu.Button) map[string]any {
				if client := a.Feishu(); client != nil {
					return client.SimpleStatusCard(title, color, body, buttons)
				}
				return nil
			},
			WorkspaceConfigured: a.Config() != nil,
		}, TeamCardActionInputs{
			Team: a.bindings.Team, Lifecycle: &a.runtimeOwner.Lifecycle,
			AsyncRunner: a.asyncRunner, Context: a.Context,
		},
	))
	dispatcher := NewDispatcher(testDispatcherInputs(a))
	a.runtimeOwner.Dispatcher = &dispatcher
	if a.runtimeOwner.MCP == nil {
		mcp, err := buildMCPForTest(a)
		if err != nil {
			panic(err)
		}
		a.bindings.MCP = mcp
		a.runtimeOwner.MCP = runtime.NewResource(mcp)
	}
	*autoRetryRuntimeDeps = a.BackendRuntimeDeps()
	*dshRuntimeInputs = DSHRuntimePortInputs{
		Runtime:               a.BackendRuntimeDeps(),
		Feishu:                a.Feishu(),
		PendingCards:          pendingCards,
		PendingReplies:        a.bindings.PendingReplies,
		SubmissionLookup:      a.bindings.SubmissionLookup,
		ModelSnapshots:        a.bindings.ModelSnapshots,
		ModelAcknowledgements: a.bindings.ModelAcknowledgements,
		ItemContext:           a.bindings.ItemContext,
		TurnPresentation:      a.bindings.TurnPresentation,
		Turns:                 a.bindings.Turns,
		BackendFailure:        a.bindings.BackendFailure,
		Usage:                 a.bindings.Usage,
		ConversationQuery:     a.bindings.ConversationQuery,
		Conversations:         a.bindings.Conversations,
		AsyncRunner:           a.asyncRunner,
	}
	*agyRuntimeInputs = AGYRuntimePortInputs{
		Runtime:               a.BackendRuntimeDeps(),
		Feishu:                a.Feishu(),
		PendingCards:          pendingCards,
		PendingReplies:        a.bindings.PendingReplies,
		SubmissionLookup:      a.bindings.SubmissionLookup,
		ModelSnapshots:        a.bindings.ModelSnapshots,
		ModelAcknowledgements: a.bindings.ModelAcknowledgements,
		ItemContext:           a.bindings.ItemContext,
		TurnPresentation:      a.bindings.TurnPresentation,
		Turns:                 a.bindings.Turns,
		BackendFailure:        a.bindings.BackendFailure,
		Usage:                 a.bindings.Usage,
		ConversationQuery:     a.bindings.ConversationQuery,
		Conversations:         a.bindings.Conversations,
		MCP:                   a.bindings.MCP,
		AsyncRunner:           a.asyncRunner,
	}
	return a
}

func selectBackendForTest(a *Frontend, backend string) {
	a.runtimeOwner.SetBackend(backend)
	if a.stateView != nil {
		a.stateView.SetBackend(a.runtimeOwner.Backend())
	}
}

func buildWorkspaceConfigurationForTest(a *Frontend) *appworkspacecmd.ConfigService {
	return BuildWorkspaceConfigurationService(WorkspaceConfigurationInputs{
		Dependencies: a.bindings.WorkspaceCommand, State: a.State(), LiveThreads: a.runtimeOwner.LiveThreads,
		Conversations: a.bindings.Conversations, Presentation: a.bindings.WorkspacePresentation,
		CompleteMenuCommand: a.bindings.MenuCommands.Complete, FrontendID: a.FrontendID(),
		Effects: newEffectRunner(a.runtimeOwner), ReplyInThread: a.configView().replyInThreadEnabled(),
	})
}

func buildWorkspaceManagementForTest(a *Frontend, scope BindingScope) *appworkspacecmd.ManagementService {
	return BuildWorkspaceManagementService(WorkspaceManagementInputs{
		Dependencies: a.bindings.WorkspaceCommand, State: a.State(), RuntimeOwner: a.runtimeOwner,
		AsyncRunner: a.asyncRunner, Conversations: a.bindings.Conversations, BindingScope: scope,
		AnnouncementQuery: a.bindings.AnnouncementQuery, CompleteMenuCommand: a.bindings.MenuCommands.Complete,
		FrontendID: a.FrontendID(), Effects: newEffectRunner(a.runtimeOwner),
		ReplyInThread: a.configView().replyInThreadEnabled(), Presentation: a.bindings.WorkspacePresentation,
	})
}

func renderThreadsCardForTest(a *Frontend, key string, all bool) (map[string]any, error) {
	backend := ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex)
	return renderThreadsCard(threadCardInputs{
		Repository: a.State(), Config: a.Config(), Backend: backend, Conversations: a.bindings.Conversations,
		WorkspaceSelection: a.bindings.WorkspaceSelection,
	}, key, all)
}

func recomposeTestApp(a *Frontend) {
	a.stateView = testStateView(a)
	a.transport = a.feishu
	a.runtimeOwner.EffectRunner = nil
	a.runtimeOwner.Dispatcher = nil
	prepareTestApp(a)
}

func testSelectedBackendOwner(owner *runtime.FrontendOwner, backend string) *runtime.FrontendOwner {
	if owner == nil {
		owner = runtime.NewFrontendOwner()
	}
	owner.SetBackend(backend)
	return owner
}

func bindingCommandInputsForTest(a *Frontend, scope BindingScope) BindingCommandInputs {
	client := a.feishu
	return BindingCommandInputs{
		Scope: scope, Config: a.Config(), ConfigMu: a.ConfigMu(), State: a.State(), FrontendID: a.FrontendID(),
		ConfiguredBackend: ConfiguredBackendBuilder(a.Config(), a.ConfigMu(), a.runtimeOwner.Backend, a.FrontendID(), a.frontendConfigIndex),
		MakeSessionKey:    SessionKeyBuilder(a.FrontendID()), Context: a.Context, Effects: newEffectRunner(a.runtimeOwner),
		RunAsync: func(fn func()) { a.runtimeOwner.Lifecycle.Run(fn, a.asyncRunner) },
		RefreshGroupStatus: func(chatID string) {
			if a.runtimeOwner.Announcements != nil {
				a.runtimeOwner.Announcements.Schedule(chatID)
			}
		},
		CurrentBotDisplayName: BotDisplayName(client), CurrentLiveBotOpenID: LiveBotOpenID(client),
		InitializeGroupPrimary: func(ctx context.Context, chatType, chatID string) error {
			return EnsureGroupPrimary(ctx, a.bindings.PrimaryInitialization, a.FrontendID(), client, chatType, chatID)
		},
		SimpleStatusCard: func(title, color, body string, buttons []feishu.Button) map[string]any {
			if client == nil {
				return nil
			}
			return client.SimpleStatusCard(title, color, body, buttons)
		},
		BackendConfiguration: a.bindings.BackendConfiguration, Forms: a.bindings.Forms, FrontendQuery: a.bindings.FrontendQuery,
		GroupWorkspaces: a.bindings.GroupWorkspaces, ModelCommands: a.bindings.ModelCommands, ModelSnapshots: a.bindings.ModelSnapshots,
		Primary: a.bindings.Primary, RoutingConfiguration: a.bindings.RoutingConfiguration, ScopedRoutingConfiguration: a.bindings.ScopedRoutingConfiguration,
		ServiceTier: a.bindings.ServiceTier, WorkspaceConfiguration: a.bindings.WorkspaceConfiguration,
		WorkspaceManagement: a.bindings.WorkspaceManagement, WorkspacePresentation: a.bindings.WorkspacePresentation, WorkspaceWorkflow: a.bindings.WorkspaceWorkflow,
	}
}
