package team

import (
	"context"
	"sync"
	"testing"
	"time"

	domainteam "feidex/internal/domain/team"
)

func setupApprovalTestService(t *testing.T) (*Service, *fakeRegistry, *memRepo, string) {
	t.Helper()
	ws := t.TempDir()
	repo := newMemRepo()
	reg := &fakeRegistry{
		frontends: map[string]FrontendInfo{
			"agy": {FrontendID: "agy", BotOpenID: "ou_agy", DisplayName: "AGY", Backend: "agy", WorkspaceID: "ws", WorkspaceCwd: ws},
			"dsh": {FrontendID: "dsh", BotOpenID: "ou_dsh", DisplayName: "DSH", Backend: "dsh", WorkspaceID: "ws", WorkspaceCwd: ws},
		},
	}
	svc := NewService(repo, reg, &fakeGit{}, nil)
	ctx := context.Background()
	if _, err := svc.StartTeamByOpenIDs(ctx, "oc_app", "ou_agy", []string{"ou_dsh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Dispatch(ctx, DispatchRequest{
		ChatID: "oc_app", CallerFrontendID: "agy", To: "dsh",
		Title: "impl", Instruction: "run checks", PreapproveScopes: []string{"run_tests"},
	}); err != nil {
		t.Fatal(err)
	}
	return svc, reg, repo, ws
}

func TestHandleWorkerApprovalTiersAndAllowForTask(t *testing.T) {
	svc, reg, _, ws := setupApprovalTestService(t)
	ctx := context.Background()

	// Redline goes directly to human card.
	redlineRes, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-red", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "permissions",
	})
	if err != nil || redlineRes.Route != RouteHumanCard {
		t.Fatalf("expected redline -> human_card, got %+v err=%v", redlineRes, err)
	}

	// Preapproved run_tests auto-allows with 0 Lead submissions.
	autoRes, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-auto", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "go test ./...",
	})
	if err != nil || autoRes.Route != RouteAutoAllow || autoRes.MatchedRule != "scope:run_tests" {
		t.Fatalf("expected auto_allow, got %+v err=%v", autoRes, err)
	}
	if len(reg.leadApprovals) != 0 {
		t.Fatal("auto-allow must not wake lead")
	}

	// Gray-area command goes to Level 1 Lead waiting.
	grayRes, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-gray", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "golangci-lint run ./...",
	})
	if err != nil || grayRes.Route != RouteLeadWaiting {
		t.Fatalf("expected lead_waiting, got %+v err=%v", grayRes, err)
	}
	if len(reg.leadApprovals) != 1 || len(reg.progressLines) != 1 {
		t.Fatalf("expected 1 lead approval and 1 progress line, got approvals=%d progress=%d", len(reg.leadApprovals), len(reg.progressLines))
	}

	// Lead decides allow_for_task -> adds DynamicRule -> next matching command auto-allows at Level 0.
	dec, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ChatID: "oc_app", CallerFrontendID: "agy", RequestID: "req-gray",
		Decision: "allow_for_task", Reason: "safe linter",
	})
	if err != nil || !dec.Applied || dec.AddedRule != "golangci-lint run" {
		t.Fatalf("unexpected decide response: %+v err=%v", dec, err)
	}
	autoRes2, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-gray-2", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "golangci-lint run ./internal/...",
	})
	if err != nil || autoRes2.Route != RouteAutoAllow {
		t.Fatalf("expected dynamic rule auto_allow, got %+v err=%v", autoRes2, err)
	}

	// Duplicate decide returns applied: false.
	dup, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ChatID: "oc_app", CallerFrontendID: "agy", RequestID: "req-gray", Decision: "deny",
	})
	if err != nil || dup.Applied {
		t.Fatalf("expected duplicate decide applied=false, got %+v err=%v", dup, err)
	}
	svc.StopAllApprovalTimers()
}

func TestHandleApprovalTimeoutAndPauseEscalation(t *testing.T) {
	svc, reg, _, ws := setupApprovalTestService(t)
	ctx := context.Background()
	svc.overrideTimeout = 30 * time.Millisecond

	if _, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-to", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "custom-check run",
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if esc := reg.escalatedSnapshot(); len(esc) != 1 || esc[0] != "req-to" {
		t.Fatalf("expected req-to escalated on timeout, got %v", esc)
	}
	late, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ChatID: "oc_app", CallerFrontendID: "agy", RequestID: "req-to", Decision: "allow_once",
	})
	if err != nil || late.Applied {
		t.Fatalf("late decide after timeout must fail cleanly, got %+v err=%v", late, err)
	}

	svc.overrideTimeout = 10 * time.Second
	if _, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-pause", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "custom-check two",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pause("oc_app"); err != nil {
		t.Fatal(err)
	}
	if esc := reg.escalatedSnapshot(); len(esc) != 2 || esc[1] != "req-pause" {
		t.Fatalf("expected req-pause escalated on Pause, got %v", esc)
	}
	svc.StopAllApprovalTimers()
}

func TestApprovalDecideVsTimeoutRaceSingleWinner(t *testing.T) {
	svc, reg, _, ws := setupApprovalTestService(t)
	ctx := context.Background()
	svc.overrideTimeout = 10 * time.Second

	if _, err := svc.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "req-race", ChatID: "oc_app", TaskID: "T-1",
		WorkerFrontendID: "dsh", WorkspaceCwd: ws, Kind: "command", Command: "custom-race",
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var decApplied bool
	go func() {
		defer wg.Done()
		res, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
			ChatID: "oc_app", CallerFrontendID: "agy", RequestID: "req-race", Decision: "allow_once",
		})
		if err == nil && res.Applied {
			decApplied = true
		}
	}()
	go func() {
		defer wg.Done()
		svc.HandleApprovalTimeout("req-race")
	}()
	wg.Wait()
	escCount := len(reg.escalatedSnapshot())
	if (decApplied && escCount != 0) || (!decApplied && escCount != 1) {
		t.Fatalf("expected exactly one winner: decApplied=%v escCount=%d", decApplied, escCount)
	}
	svc.StopAllApprovalTimers()
}
