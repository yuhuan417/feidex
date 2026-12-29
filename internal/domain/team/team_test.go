package team

import (
	"errors"
	"testing"
)

func TestNewTeamAndHandleDeduplication(t *testing.T) {
	lead := Member{FrontendID: "fe-agy", DisplayName: "Bot", WorkspaceID: "ws-1", WorkspaceCwd: "/repo"}
	workers := []Member{
		{FrontendID: "fe-dsh-1", DisplayName: "Bot", WorkspaceID: "ws-1", WorkspaceCwd: "/repo"},
		{FrontendID: "fe-dsh-2", DisplayName: "DSH Worker", WorkspaceID: "ws-1", WorkspaceCwd: "/repo"},
	}
	tm, err := NewTeam("oc_1", lead, workers, 100)
	if err != nil {
		t.Fatalf("NewTeam() error = %v", err)
	}
	if tm.ApprovalPolicy != ApprovalPolicyLead || tm.MaxRounds != DefaultMaxRounds || tm.ConfigVersion != 1 {
		t.Fatalf("unexpected team defaults: %+v", tm)
	}
	if tm.Members[0].Handle == tm.Members[1].Handle {
		t.Fatalf("handles must be unique: %+v", tm.Members)
	}
	if tm.Members[0].Role != RoleLead || tm.Members[1].Role != RoleWorker {
		t.Fatalf("unexpected roles: %+v", tm.Members)
	}

	if _, err := NewTeam("oc_1", Member{FrontendID: "a"}, workers[:1], 100); !errors.Is(err, ErrWorkspaceRequired) {
		t.Fatalf("expected ErrWorkspaceRequired, got %v", err)
	}
	if _, err := NewTeam("oc_1", lead, nil, 100); !errors.Is(err, ErrInvalidTeam) {
		t.Fatalf("expected ErrInvalidTeam for empty workers, got %v", err)
	}
}

func TestTeamRoleSwitchIdleOnlyAndRemoveLeadRejected(t *testing.T) {
	tm, err := NewTeam("oc_1",
		Member{FrontendID: "agy", DisplayName: "AGY", WorkspaceID: "ws-1"},
		[]Member{{FrontendID: "dsh", DisplayName: "DSH", WorkspaceID: "ws-1"}},
		100,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.RemoveMember("agy", 101); !errors.Is(err, ErrLeadCannotLeave) {
		t.Fatalf("RemoveMember(lead) = %v, want ErrLeadCannotLeave", err)
	}
	if err := tm.SetRole("dsh", RoleLead, "new lead", true, 101); !errors.Is(err, ErrLeadSwitchBusy) {
		t.Fatalf("SetRole(lead, busy) = %v, want ErrLeadSwitchBusy", err)
	}
	if err := tm.SetRole("dsh", RoleLead, "new lead", false, 102); err != nil {
		t.Fatalf("SetRole(lead, idle) error = %v", err)
	}
	if tm.LeadFrontendID != "dsh" {
		t.Fatalf("LeadFrontendID = %q, want dsh", tm.LeadFrontendID)
	}
	oldLead, _, ok := tm.MemberByFrontend("agy")
	if !ok || oldLead.Role != RoleWorker {
		t.Fatalf("old lead not demoted: %+v", oldLead)
	}
}

func TestTaskCASRoundLimitAndExtend(t *testing.T) {
	tm, err := NewTeam("oc_1",
		Member{FrontendID: "agy", DisplayName: "AGY", WorkspaceID: "ws-1"},
		[]Member{{FrontendID: "dsh", DisplayName: "DSH", WorkspaceID: "ws-1"}},
		100,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetMaxRounds(2, 101); err != nil {
		t.Fatal(err)
	}
	task, err := NewTask(tm, "agy", "dsh", "fix retry", "step 1", "tests pass", false, []string{"run_tests"}, nil, "om_1", 102)
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != "T-1" || task.Round != 1 || task.Revision != 1 {
		t.Fatalf("unexpected task: %+v", task)
	}
	if err := task.Redispatch("step 2", "", 0, false, nil, "", 103); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("Redispatch(running) = %v, want ErrTaskBusy", err)
	}
	task.ApplyWorkerResult(TaskResult{Status: TaskCompleted, Summary: "round 1 done"}, 104)
	if err := task.Redispatch("step 2", "", 999, false, nil, "", 105); !errors.Is(err, ErrConflictRevision) {
		t.Fatalf("Redispatch(stale rev) = %v, want ErrConflictRevision", err)
	}
	if err := task.Redispatch("step 2", "", task.Revision, false, nil, "", 105); err != nil {
		t.Fatalf("Redispatch(round 2) error = %v", err)
	}
	task.ApplyWorkerResult(TaskResult{Status: TaskCompleted, Summary: "round 2 done"}, 106)
	if err := task.Redispatch("step 3 blocker", "", task.Revision, false, nil, "", 107); !errors.Is(err, ErrRoundLimitExceeded) {
		t.Fatalf("Redispatch(round 3) = %v, want ErrRoundLimitExceeded", err)
	}
	if task.Status != TaskPausedRoundLimit || task.PauseReason != "step 3 blocker" {
		t.Fatalf("status=%s pause_reason=%q, want paused_round_limit/step 3 blocker", task.Status, task.PauseReason)
	}
	if err := task.ExtendMaxRounds(2, 108); err != nil {
		t.Fatal(err)
	}
	if task.MaxRounds != 4 || task.Status != TaskAwaitingReview || task.PauseReason != "" {
		t.Fatalf("after extend: %+v", task)
	}
	task.PauseForRoundLimit("worker stuck", 108)
	if task.Status != TaskPausedRoundLimit || task.PauseReason != "worker stuck" {
		t.Fatalf("after PauseForRoundLimit: %+v", task)
	}
	task.ExtendMaxRounds(1, 108)
	if err := task.Redispatch("step 3", "", task.Revision, false, nil, "", 109); err != nil {
		t.Fatalf("Redispatch after extend error = %v", err)
	}
	task.ApplyWorkerResult(TaskResult{Status: TaskCompleted, Summary: "round 3 done"}, 110)
	if err := task.Complete(task.Revision, "accepted", 111); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if task.Status != TaskCompleted {
		t.Fatalf("status = %s, want completed", task.Status)
	}
}

func TestValidateTaskDAG(t *testing.T) {
	t1 := &Task{ID: "T-1"}
	t2 := &Task{ID: "T-2", BlockedBy: []string{"T-1"}}
	tasks := []*Task{t1, t2}
	if err := ValidateTaskDAG(tasks, "T-1", []string{"T-2"}); !errors.Is(err, ErrCycleDetected) {
		t.Fatalf("expected cycle error, got %v", err)
	}
	if err := ValidateTaskDAG(tasks, "T-3", []string{"T-1", "T-2"}); err != nil {
		t.Fatalf("valid DAG rejected: %v", err)
	}
	if err := ValidateTaskDAG(tasks, "T-3", []string{"T-99"}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("missing dep error = %v, want ErrTaskNotFound", err)
	}
}

func TestRecoverRunningTasksOnRestart(t *testing.T) {
	snap := &ChatSnapshot{
		Tasks: []*Task{
			{ID: "T-1", Status: TaskRunning, Round: 1, Revision: 1, History: []TaskRoundRecord{{Round: 1, Status: TaskRunning}}},
			{ID: "T-2", Status: TaskAwaitingReview, Round: 1, Revision: 2},
		},
	}
	if !RecoverRunningTasksOnRestart(snap, 200) {
		t.Fatal("expected RecoverRunningTasksOnRestart to report change")
	}
	if snap.Tasks[0].Status != TaskFailed || snap.Tasks[0].LastResult == nil || snap.Tasks[0].LastResult.LastError == "" {
		t.Fatalf("running task not recovered conservatively: %+v", snap.Tasks[0])
	}
	if snap.Tasks[1].Status != TaskAwaitingReview {
		t.Fatalf("non-running task modified: %+v", snap.Tasks[1])
	}
}
