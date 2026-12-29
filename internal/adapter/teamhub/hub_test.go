package teamhub

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

func TestFileStoreRestartRecoveryAndFullOutput(t *testing.T) {
	dir := t.TempDir()
	store := NewFileStore(dir)
	tm, err := domainteam.NewTeam("oc_test/1",
		domainteam.Member{FrontendID: "agy", DisplayName: "AGY", WorkspaceID: "ws"},
		[]domainteam.Member{{FrontendID: "dsh", DisplayName: "DSH", WorkspaceID: "ws"}},
		100,
	)
	if err != nil {
		t.Fatal(err)
	}
	task, err := domainteam.NewTask(tm, "agy", "dsh", "title", "instr", "", false, nil, nil, "om_1", 101)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save("oc_test/1", &domainteam.ChatSnapshot{Team: tm, Tasks: []*domainteam.Task{task}}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	outPath, err := store.SaveFullOutput("oc_test/1", "T-1", 1, "full output text")
	if err != nil {
		t.Fatalf("SaveFullOutput() error = %v", err)
	}
	if raw, err := os.ReadFile(outPath); err != nil || string(raw) != "full output text" {
		t.Fatalf("read output = (%q, %v)", string(raw), err)
	}

	hub := NewHub(dir)
	if err := hub.Service.RecoverOnStartup(context.Background()); err != nil {
		t.Fatalf("RecoverOnStartup() error = %v", err)
	}
	snap, err := hub.Service.GetSnapshot("oc_test/1")
	if err != nil {
		t.Fatalf("GetSnapshot() error = %v", err)
	}
	if len(snap.Tasks) != 1 || snap.Tasks[0].Status != domainteam.TaskFailed {
		t.Fatalf("expected running task recovered as failed, got %+v", snap.Tasks)
	}
}

func TestGitCollectorGitAndNonGit(t *testing.T) {
	gc := GitCollector{}
	ctx := context.Background()

	nonGit := t.TempDir()
	if got := gc.DiffSummary(ctx, nonGit, ""); got.IsGit {
		t.Fatalf("expected IsGit=false for non-git dir, got %+v", got)
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-m", "init")
	head := gc.HeadSHA(ctx, repo)
	if head == "" {
		t.Fatal("expected non-empty HEAD SHA")
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diff := gc.DiffSummary(ctx, repo, head)
	if !diff.IsGit || !strings.Contains(diff.StatusShort, "a.txt") || !strings.Contains(diff.DiffStat, "a.txt") {
		t.Fatalf("unexpected git diff summary: %+v", diff)
	}
}

func TestSocketServerAuthAndEndpoints(t *testing.T) {
	dir := t.TempDir()
	wsDir := t.TempDir()
	hub := NewHub(dir)
	hub.Registry.Register(FrontendHandle{
		FrontendID: "agy",
		InfoForChat: func(string) teamapp.FrontendInfo {
			return teamapp.FrontendInfo{FrontendID: "agy", BotOpenID: "ou_agy", DisplayName: "AGY", Backend: "agy", WorkspaceID: "ws", WorkspaceCwd: wsDir}
		},
		EnqueueLeadApproval: func(context.Context, teamapp.LeadApprovalRequest) error { return nil },
	})
	hub.Registry.Register(FrontendHandle{
		FrontendID: "dsh",
		InfoForChat: func(string) teamapp.FrontendInfo {
			return teamapp.FrontendInfo{FrontendID: "dsh", BotOpenID: "ou_dsh", DisplayName: "DSH", Backend: "dsh", WorkspaceID: "ws", WorkspaceCwd: wsDir}
		},
		EnqueueWorkerTask: func(_ context.Context, req teamapp.WorkerTaskEnqueueRequest) (teamapp.WorkerTaskEnqueueResult, error) {
			return teamapp.WorkerTaskEnqueueResult{SessionKey: "sess-dsh", SubmissionID: "sub-1", AnchorMessageID: "anchor-1"}, nil
		},
		InterruptWorkerTask: func(context.Context, string, string, string) error { return nil },
		EnqueueLeadApproval: func(context.Context, teamapp.LeadApprovalRequest) error { return nil },
		ApplyWorkerApprovalDecision: func(context.Context, teamapp.WorkerApprovalDecisionRequest) (teamapp.WorkerApprovalDecisionResult, error) {
			return teamapp.WorkerApprovalDecisionResult{Applied: true}, nil
		},
		EscalatePendingApproval:      func(context.Context, string, string) error { return nil },
		CancelWorkerPendingApprovals: func(context.Context, string, string) error { return nil },
		UpdateWorkerApprovalProgress: func(context.Context, string, string, string, string) {},
	})
	ctx := context.Background()
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start() error = %v", err)
	}
	defer func() { _ = hub.Stop(ctx) }()

	info, err := os.Stat(hub.Server.SocketPath())
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket perm = %o, want 0600", perm)
	}

	if _, err := hub.Service.StartTeamByFrontendIDs(ctx, "oc_1", "agy", []string{"dsh"}); err != nil {
		t.Fatal(err)
	}
	badClient := NewClient(hub.Server.SocketPath(), "wrong-token")
	if _, err := badClient.Roster(ctx); err == nil {
		t.Fatal("expected unauthorized error for bad token")
	}

	tok := hub.Service.IssueScopeToken("oc_1", "agy", "sess-agy")
	client := NewClient(hub.Server.SocketPath(), tok)

	roster, err := client.Roster(ctx)
	if err != nil || len(roster.Members) != 2 {
		t.Fatalf("Roster() = (%+v, %v)", roster, err)
	}
	disp, err := client.Dispatch(ctx, teamapp.DispatchRequest{
		To: "dsh", Title: "fix bug", Instruction: "do it",
	})
	if err != nil || disp.TaskID != "T-1" {
		t.Fatalf("Dispatch() = (%+v, %v)", disp, err)
	}
	status, err := client.Status(ctx, "T-1")
	if err != nil || status.Task == nil || status.Task.ID != "T-1" {
		t.Fatalf("Status() = (%+v, %v)", status, err)
	}
	canceled, err := client.Cancel(ctx, "T-1", "abort")
	if err != nil || canceled.Status != domainteam.TaskCancelledByLead {
		t.Fatalf("Cancel() = (%+v, %v)", canceled, err)
	}
	// Dispatch a second task and finish it so Complete can be tested.
	disp2, err := client.Dispatch(ctx, teamapp.DispatchRequest{To: "dsh", Title: "t2", Instruction: "do"})
	if err != nil {
		t.Fatal(err)
	}
	hub.Service.ObserveTurnCompleted(ctx, teamapp.TurnCompletedInput{
		ChatID: "oc_1", FrontendID: "dsh", TaskID: disp2.TaskID, Round: 1, Status: "completed", FinalText: "done",
	})
	done, err := client.Complete(ctx, disp2.TaskID, 0, "ok")
	if err != nil || done.Status != domainteam.TaskCompleted {
		t.Fatalf("Complete() = (%+v, %v)", done, err)
	}

	// Verify /v1/approval/decide round-trip over Unix socket.
	disp3, err := client.Dispatch(ctx, teamapp.DispatchRequest{To: "dsh", Title: "t3", Instruction: "check"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := hub.Service.HandleWorkerApproval(ctx, domainteam.ApprovalRequestInfo{
		RequestID: "sock-req-1", ChatID: "oc_1", TaskID: disp3.TaskID,
		WorkerFrontendID: "dsh", WorkspaceCwd: wsDir, Kind: "command", Command: "custom-lint ./...",
	})
	if err != nil || res.Route != teamapp.RouteLeadWaiting {
		t.Fatalf("HandleWorkerApproval() = (%+v, %v)", res, err)
	}
	dec, err := client.DecideApproval(ctx, teamapp.ApprovalDecideRequest{
		RequestID: "sock-req-1", Decision: "allow_once", Reason: "ok via socket",
	})
	if err != nil || !dec.Applied || dec.Outcome != "allow_once" {
		t.Fatalf("DecideApproval() = (%+v, %v)", dec, err)
	}
}
