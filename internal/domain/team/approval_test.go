package team

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEvaluateLevel0RedlinesAndPrecedence(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	task := &Task{
		ID:                "T-1",
		PreapprovedScopes: []string{"workspace_read", "workspace_edit", "run_tests"},
		DynamicRules: []ApprovalRule{
			{Kind: "command", Scope: "task", Pattern: "go test"},
			{Kind: "file", Scope: "task", Pattern: "internal"},
		},
	}

	cases := []struct {
		name string
		req  ApprovalRequestInfo
		want Level0Outcome
	}{
		{
			name: "permissions redline",
			req:  ApprovalRequestInfo{Kind: "permissions", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "mcp elicitation url redline",
			req:  ApprovalRequestInfo{Kind: "mcp_elicitation_url", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "mcp elicitation form redline",
			req:  ApprovalRequestInfo{Kind: "mcp_elicitation_form", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "secret question redline",
			req:  ApprovalRequestInfo{Kind: "tool_request_user_input", WorkspaceCwd: ws, Questions: []ApprovalQuestion{{ID: "q1", IsSecret: true}}},
			want: Level0Redline,
		},
		{
			name: "network target redline",
			req:  ApprovalRequestInfo{Kind: "command", Command: "go test ./...", NetworkTarget: "https://example.com", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "outside workspace file redline beats workspace_edit",
			req:  ApprovalRequestInfo{Kind: "file", FilePaths: []string{filepath.Join(outside, "evil.go")}, WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "sensitive ssh path redline",
			req:  ApprovalRequestInfo{Kind: "command", Command: "cat ~/.ssh/id_rsa", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "git reset hard beats allowlist",
			req:  ApprovalRequestInfo{Kind: "command", Command: "go test && git reset --hard HEAD", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "git push force redline",
			req:  ApprovalRequestInfo{Kind: "command", Command: "git push --force origin feat", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "rm rf outside workspace redline",
			req:  ApprovalRequestInfo{Kind: "command", Command: "rm -rf ../other", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "curl post redline",
			req:  ApprovalRequestInfo{Kind: "command", Command: "curl -X POST https://api.example.com", WorkspaceCwd: ws},
			want: Level0Redline,
		},
		{
			name: "chained safe command does not auto-allow",
			req:  ApprovalRequestInfo{Kind: "command", Command: "go test ./... && git status", WorkspaceCwd: ws},
			want: Level0Escalate,
		},
		{
			name: "run_tests auto-allows plain go test",
			req:  ApprovalRequestInfo{Kind: "command", Command: "go test ./internal/domain/team", WorkspaceCwd: ws},
			want: Level0AutoAllow,
		},
		{
			name: "workspace_read auto-allows git status",
			req:  ApprovalRequestInfo{Kind: "command", Command: "git status", WorkspaceCwd: ws},
			want: Level0AutoAllow,
		},
		{
			name: "workspace_edit auto-allows in-workspace edit",
			req:  ApprovalRequestInfo{Kind: "file", FilePaths: []string{filepath.Join(ws, "internal/a.go")}, WorkspaceCwd: ws},
			want: Level0AutoAllow,
		},
		{
			name: "workspace_edit does not auto-allow delete",
			req:  ApprovalRequestInfo{Kind: "file", FilePaths: []string{filepath.Join(ws, "internal/a.go")}, HasDelete: true, WorkspaceCwd: ws},
			want: Level0Escalate,
		},
		{
			name: "non-secret question escalates to lead",
			req:  ApprovalRequestInfo{Kind: "tool_request_user_input", WorkspaceCwd: ws, Questions: []ApprovalQuestion{{ID: "q1", Question: "Use JSON?"}}},
			want: Level0Escalate,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateLevel0(task, tc.req)
			if res.Outcome != tc.want {
				t.Fatalf("EvaluateLevel0() = %+v, want %s", res, tc.want)
			}
		})
	}
}

func TestEvaluateLevel0SymlinkEscapeRedline(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	task := &Task{ID: "T-1", PreapprovedScopes: []string{"workspace_edit"}}
	res := EvaluateLevel0(task, ApprovalRequestInfo{
		Kind:         "file",
		WorkspaceCwd: ws,
		FilePaths:    []string{filepath.Join(link, "new_file.go")},
	})
	if res.Outcome != Level0Redline {
		t.Fatalf("expected symlink escape to trigger redline, got %+v", res)
	}
}

func TestDeriveSafeDynamicRuleAndAuditCap(t *testing.T) {
	ws := t.TempDir()
	for _, bad := range []string{"bash -c echo", "sh script.sh", "git status", "rm foo", "curl http://x", "go test && ls"} {
		if _, ok := DeriveSafeDynamicRule(ApprovalRequestInfo{Kind: "command", Command: bad, WorkspaceCwd: ws}, "", "lead:@agy", 1); ok {
			t.Fatalf("expected %q to be rejected for dynamic rule", bad)
		}
	}
	rule, ok := DeriveSafeDynamicRule(ApprovalRequestInfo{Kind: "command", Command: "go test ./internal/foo", WorkspaceCwd: ws}, "", "lead:@agy", 10)
	if !ok || rule.Pattern != "go test" {
		t.Fatalf("unexpected derived command rule: %+v ok=%v", rule, ok)
	}
	fileRule, ok := DeriveSafeDynamicRule(ApprovalRequestInfo{Kind: "file", FilePaths: []string{filepath.Join(ws, "internal/foo/bar.go")}, WorkspaceCwd: ws}, "", "lead:@agy", 11)
	if !ok || fileRule.Pattern != "internal/foo" {
		t.Fatalf("unexpected derived file rule: %+v ok=%v", fileRule, ok)
	}
	if _, ok := DeriveSafeDynamicRule(ApprovalRequestInfo{Kind: "file", WorkspaceCwd: ws}, "../escape", "lead:@agy", 12); ok {
		t.Fatal("expected parent traversal file rule to be rejected")
	}

	task := &Task{ID: "T-1"}
	task.AddDynamicRule(rule)
	task.AddDynamicRule(rule)
	if len(task.DynamicRules) != 1 {
		t.Fatalf("expected deduped DynamicRules len=1, got %d", len(task.DynamicRules))
	}

	snap := &ChatSnapshot{}
	for i := 0; i < MaxAuditEntries+10; i++ {
		snap.AppendAudit(ApprovalAuditEntry{RequestID: "r"})
	}
	if len(snap.Audit) != MaxAuditEntries {
		t.Fatalf("expected audit cap %d, got %d", MaxAuditEntries, len(snap.Audit))
	}
}
