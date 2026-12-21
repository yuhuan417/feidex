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

func TestDSHStandardizedToolsProgressAndClassification(t *testing.T) {
	workspace := t.TempDir()
	cases := []struct {
		name     string
		tool     string
		input    map[string]any
		category DynamicToolCategory
		expect   string
	}{
		{
			name:     "apply_patch via input",
			tool:     "apply_patch",
			input:    map[string]any{"input": "*** Begin Patch\n*** Add File: /repo/new.go\n*** Update File: /repo/old.go\n*** Delete File: /repo/gone.go\n*** End Patch"},
			category: DynamicToolCodeCategory,
			expect:   "Add `new.go`\nDelete `gone.go`\nUpdate `old.go`",
		},
		{
			name:     "str_replace_editor view",
			tool:     "str_replace_editor",
			input:    map[string]any{"command": "view", "path": filepath.Join(workspace, "main.go")},
			category: DynamicToolCodeCategory,
			expect:   "Read `main.go`",
		},
		{
			name:     "str_replace_editor create",
			tool:     "str_replace_editor",
			input:    map[string]any{"command": "create", "path": filepath.Join(workspace, "new.go")},
			category: DynamicToolCodeCategory,
			expect:   "Add `new.go`",
		},
		{
			name:     "lsp goToDefinition",
			tool:     "lsp",
			input:    map[string]any{"operation": "goToDefinition", "file_path": filepath.Join(workspace, "service.go"), "line": 42, "character": 8},
			category: DynamicToolCodeCategory,
			expect:   "LSP `goToDefinition` `service.go`",
		},
		{
			name:     "run_code with description",
			tool:     "run_code",
			input:    map[string]any{"description": "Aggregate metrics across files", "code": "return 1"},
			category: DynamicToolShellCategory,
			expect:   "Aggregate metrics across files",
		},
		{
			name:     "subagent_oar",
			tool:     "subagent_oar",
			input:    map[string]any{"runtime": "codex", "description": "Audit protocol states"},
			category: DynamicToolTaskCategory,
			expect:   "Spawn subtask: `Audit protocol states`",
		},
		{
			name:     "ralph workflow",
			tool:     "ralph",
			input:    map[string]any{"objective": "Fix all race conditions"},
			category: DynamicToolTaskCategory,
			expect:   "Run workflow: `Fix all race conditions`",
		},
		{
			name:     "team_task_update",
			tool:     "team_task_update",
			input:    map[string]any{"task_id": "t-7", "action": "complete"},
			category: DynamicToolTaskCategory,
			expect:   "Update task `t-7` -> `complete`",
		},
		{
			name:     "enter_worktree",
			tool:     "enter_worktree",
			input:    map[string]any{"name": "feat-dsh"},
			category: DynamicToolCodeCategory,
			expect:   "Enter worktree `feat-dsh`",
		},
		{
			name:     "stagehand_navigate",
			tool:     "stagehand_navigate",
			input:    map[string]any{"url": "https://example.com"},
			category: DynamicToolWebCategory,
			expect:   "Fetch `https://example.com`",
		},
		{
			name:     "stagehand_act",
			tool:     "stagehand_act",
			input:    map[string]any{"instruction": "Click submit button"},
			category: DynamicToolWebCategory,
			expect:   "Browser: Click submit button",
		},
		{
			name:     "document_convert",
			tool:     "document_convert",
			input:    map[string]any{"input": filepath.Join(workspace, "report.docx"), "format": "pdf"},
			category: DynamicToolCodeCategory,
			expect:   "Convert `report.docx` -> `pdf`",
		},
		{
			name:     "plugin_manager",
			tool:     "plugin_manager",
			input:    map[string]any{"action": "install_bundle", "target": "@deepseek-ai/dsh-im"},
			category: DynamicToolSkillCategory,
			expect:   "Plugin manager: `install_bundle` `@deepseek-ai/dsh-im`",
		},
		{
			name:     "list_mcp_resource_templates",
			tool:     "list_mcp_resource_templates",
			input:    map[string]any{"server": "docs"},
			category: DynamicToolMCPCategory,
			expect:   "List MCP resource templates `docs`",
		},
		{
			name:     "session_search",
			tool:     "session_search",
			input:    map[string]any{"query": "upgrade"},
			category: DynamicToolTaskCategory,
			expect:   "Search sessions: `upgrade`",
		},
		{
			name:     "im_send_file",
			tool:     "im_send_file",
			input:    map[string]any{"path": filepath.Join(workspace, "chart.png")},
			category: DynamicToolTaskCategory,
			expect:   "Send IM file `chart.png`",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyDynamicTool(tc.tool); got != tc.category {
				t.Fatalf("ClassifyDynamicTool(%q) = %q, want %q", tc.tool, got, tc.category)
			}
			lines := BuildClaudeQuietDynamicToolLines(tc.tool, tc.input, workspace)
			if strings.Join(lines, "\n") != tc.expect {
				t.Fatalf("lines = %#v, want %q", lines, tc.expect)
			}
		})
	}
}

func TestExitPlanModeProgressSuppressedWhileVerboseCardPreserved(t *testing.T) {
	for _, toolName := range []string{"exit_plan_mode", "default_api:exit_plan_mode"} {
		if lines := BuildClaudeQuietDynamicToolLines(toolName, map[string]any{"plan": "1. run"}, ""); len(lines) != 0 {
			t.Fatalf("BuildClaudeQuietDynamicToolLines(%q) = %#v, want empty", toolName, lines)
		}
	}
	template := BuildClaudeDynamicToolCardTemplate(map[string]any{
		"type":   "dynamic_tool_call",
		"tool":   "exit_plan_mode",
		"status": "completed",
		"input":  map[string]any{"plan": "1. start server"},
	}, "")
	if template.Title != "计划交互" || template.Color != "blue" {
		t.Fatalf("template meta = (%q, %q), want (%q, %q)", template.Title, template.Color, "计划交互", "blue")
	}
	if !strings.Contains(template.Summary, "exit_plan_mode") {
		t.Fatalf("template summary = %q, want to contain %q", template.Summary, "exit_plan_mode")
	}
}
