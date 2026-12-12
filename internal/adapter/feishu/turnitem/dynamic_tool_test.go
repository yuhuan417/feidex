package turnitem

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyDynamicToolCoversDSHTools(t *testing.T) {
	cases := map[string]DynamicToolCategory{
		"read_image":        DynamicToolCodeCategory,
		"working_directory": DynamicToolCodeCategory,
		"job_output":        DynamicToolShellCategory,
		"job_list":          DynamicToolShellCategory,
		"job_kill":          DynamicToolShellCategory,
		"terminal_open":     DynamicToolShellCategory,
		"list_agents":       DynamicToolTaskCategory,
		"interrupt_agent":   DynamicToolTaskCategory,
		"subagent_fork":     DynamicToolTaskCategory,
		"workflow":          DynamicToolTaskCategory,
		"create_goal":       DynamicToolTaskCategory,
		"get_goal":          DynamicToolTaskCategory,
		"update_goal":       DynamicToolTaskCategory,
		"schedule_create":   DynamicToolTaskCategory,
		"schedule_list":     DynamicToolTaskCategory,
		"schedule_view":     DynamicToolTaskCategory,
		"schedule_edit":     DynamicToolTaskCategory,
		"present":           DynamicToolDeliverableCategory,
	}
	for toolName, want := range cases {
		if got := ClassifyDynamicTool(toolName); got != want {
			t.Fatalf("ClassifyDynamicTool(%q) = %q, want %q", toolName, got, want)
		}
	}
}

func TestBuildQuietDynamicToolLinesCoverDSHTools(t *testing.T) {
	workspace := t.TempDir()
	cases := []struct {
		name   string
		tool   string
		input  map[string]any
		expect string
	}{
		{
			name:   "read_image",
			tool:   "read_image",
			input:  map[string]any{"file_path": "/tmp/tv1.png"},
			expect: "Read `tv1.png`",
		},
		{
			name:   "working_directory_change",
			tool:   "working_directory",
			input:  map[string]any{"cd": filepath.Join(workspace, "internal", "app")},
			expect: "Change directory `internal/app`",
		},
		{
			name:   "working_directory_read",
			tool:   "working_directory",
			expect: "Read working directory",
		},
		{
			name:   "job_output",
			tool:   "job_output",
			input:  map[string]any{"job_id": "bash-bef924ad7a2b4659"},
			expect: "Read job output `bash-bef924ad7a2b4659`",
		},
		{
			name:   "job_list",
			tool:   "job_list",
			expect: "List background jobs",
		},
		{
			name:   "job_kill",
			tool:   "job_kill",
			input:  map[string]any{"job_id": "bash-8ceaf4dcb83444cf"},
			expect: "Stop job `bash-8ceaf4dcb83444cf`",
		},
		{
			name:   "terminal_open",
			tool:   "terminal_open",
			expect: "Open terminal",
		},
		{
			name:   "web_search_queries",
			tool:   "web_search",
			input:  map[string]any{"queries": []any{"alpha", "beta"}},
			expect: "Searching the web: `alpha | beta`",
		},
		{
			name: "present",
			tool: "present",
			input: map[string]any{"files": []any{
				map[string]any{"path": filepath.Join(workspace, "work", "RESULT.md"), "description": "结果记录"},
			}},
			expect: "Present `RESULT.md`",
		},
		{
			name:   "list_agents",
			tool:   "list_agents",
			expect: "List agents",
		},
		{
			name:   "interrupt_agent",
			tool:   "interrupt_agent",
			input:  map[string]any{"agent": "reviewer"},
			expect: "Interrupt agent `reviewer`",
		},
		{
			name:   "subagent_fork",
			tool:   "subagent_fork",
			input:  map[string]any{"description": "review the diff"},
			expect: "Spawn subtask: `review the diff`",
		},
		{
			name:   "workflow_meta_description",
			tool:   "workflow",
			input:  map[string]any{"meta": map[string]any{"name": "audit", "description": "audit every package"}},
			expect: "Run workflow: `audit every package`",
		},
		{
			name:   "send_message",
			tool:   "send_message",
			input:  map[string]any{"agent": "reviewer", "message": "please review"},
			expect: "Send message to `reviewer`",
		},
		{
			name:   "wait_agent",
			tool:   "wait_agent",
			input:  map[string]any{"timeout_ms": 30000},
			expect: "Wait for agent input",
		},
		{
			name:   "create_goal",
			tool:   "create_goal",
			input:  map[string]any{"objective": "ship the bridge"},
			expect: "Create goal: `ship the bridge`",
		},
		{
			name:   "update_goal",
			tool:   "update_goal",
			input:  map[string]any{"goal_id": "goal-1", "revision": 1, "action": "complete"},
			expect: "Update goal: `complete`",
		},
		{
			name:   "get_goal",
			tool:   "get_goal",
			expect: "Read goal",
		},
		{
			name:   "schedule_create",
			tool:   "schedule_create",
			input:  map[string]any{"title": "daily report", "prompt": "write it"},
			expect: "Create scheduled task: `daily report`",
		},
		{
			name:   "schedule_list",
			tool:   "schedule_list",
			expect: "List scheduled tasks",
		},
		{
			name:   "schedule_view",
			tool:   "schedule_view",
			input:  map[string]any{"id": "task-1"},
			expect: "View scheduled task `task-1`",
		},
		{
			name:   "schedule_edit",
			tool:   "schedule_edit",
			input:  map[string]any{"id": "task-1", "action": "pause"},
			expect: "Edit scheduled task `task-1` -> `pause`",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := BuildClaudeQuietDynamicToolLines(tc.tool, tc.input, workspace)
			if strings.Join(lines, "\n") != tc.expect {
				t.Fatalf("lines = %#v, want %q", lines, tc.expect)
			}
		})
	}
}

func TestDeliverableToolCardTemplate(t *testing.T) {
	workspace := t.TempDir()
	template := BuildClaudeDynamicToolCardTemplate(map[string]any{
		"type":   "dynamic_tool_call",
		"tool":   "present",
		"status": "completed",
		"input": map[string]any{
			"files": []any{
				map[string]any{"path": filepath.Join(workspace, "report", "summary.md"), "description": "结论"},
			},
		},
	}, workspace)
	if template.Title != "交付文件" || template.Color != "green" {
		t.Fatalf("deliverable meta = (%q, %q)", template.Title, template.Color)
	}
	for _, want := range []string{"- 文件: 1", "`report/summary.md` 结论", "status=completed"} {
		if !strings.Contains(template.Summary, want) {
			t.Fatalf("deliverable summary %q missing %q", template.Summary, want)
		}
	}
}
