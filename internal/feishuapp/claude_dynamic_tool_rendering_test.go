package feishuapp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"feidex/internal/adapter/feishu/turn"
	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/config"
)

func TestBuildTurnItemCardPayloadWithWorkspaceUsesClaudeDynamicToolTemplates(t *testing.T) {
	workspace := t.TempDir()

	readPayload, ok := turnitem.BuildTurnItemCardPayload("item-read", map[string]any{
		"type":   "dynamic_tool_call",
		"tool":   "Read",
		"status": "completed",
		"input": map[string]any{
			"file_path": filepath.Join(workspace, "internal", "app", "quiet_mode.go"),
			"cwd":       filepath.Join(workspace, "internal", "app"),
		},
	}, workspace)
	if !ok {
		t.Fatal("expected categorized dynamic tool payload")
	}
	if readPayload.Title != "代码工具" || readPayload.Color != "orange" {
		t.Fatalf("unexpected read payload meta: %+v", readPayload)
	}
	if !strings.Contains(readPayload.SummaryText, "- 工具: `Read`") {
		t.Fatalf("expected Read tool line, got: %q", readPayload.SummaryText)
	}
	if !strings.Contains(readPayload.SummaryText, "- 读取: `internal/app/quiet_mode.go`") {
		t.Fatalf("expected workspace-relative file line, got: %q", readPayload.SummaryText)
	}
	if !strings.Contains(readPayload.SummaryText, "status=completed") {
		t.Fatalf("expected status line, got: %q", readPayload.SummaryText)
	}

	mcpPayload, ok := turnitem.BuildTurnItemCardPayload("item-mcp", map[string]any{
		"type":   "dynamic_tool_call",
		"tool":   "mcp__demo_tools__greet",
		"status": "completed",
		"input": map[string]any{
			"query": "hello world",
		},
	}, workspace)
	if !ok {
		t.Fatal("expected MCP dynamic tool payload")
	}
	if mcpPayload.Title != "MCP 工具" || mcpPayload.Color != "blue" {
		t.Fatalf("unexpected MCP payload meta: %+v", mcpPayload)
	}
	if !strings.Contains(mcpPayload.SummaryText, "- 工具: `demo_tools/greet`") {
		t.Fatalf("expected display MCP tool name, got: %q", mcpPayload.SummaryText)
	}
	if !strings.Contains(mcpPayload.SummaryText, "- query: `hello world`") {
		t.Fatalf("expected summarized MCP input, got: %q", mcpPayload.SummaryText)
	}

	unknownPayload, ok := turnitem.BuildTurnItemCardPayload("item-raw", map[string]any{
		"type":   "dynamic_tool_call",
		"tool":   "StrangeTool",
		"status": "completed",
		"input": map[string]any{
			"foo": "bar",
		},
	}, workspace)
	if !ok {
		t.Fatal("expected raw fallback dynamic tool payload")
	}
	if unknownPayload.Title != "工具调用" || unknownPayload.Color != "grey" {
		t.Fatalf("unexpected raw fallback meta: %+v", unknownPayload)
	}
	if strings.TrimSpace(unknownPayload.SummaryText) != "" {
		t.Fatalf("expected empty summary for raw fallback, got: %q", unknownPayload.SummaryText)
	}
	if !strings.Contains(unknownPayload.DetailText, `"tool": "StrangeTool"`) || !strings.Contains(unknownPayload.DetailText, `"foo": "bar"`) {
		t.Fatalf("expected raw JSON detail fallback, got: %q", unknownPayload.DetailText)
	}
	meta, body := turnitem.CompactTurnItemCardContent(unknownPayload)
	if meta != "" || !strings.Contains(body, `"tool": "StrangeTool"`) {
		t.Fatalf("turnitem.CompactTurnItemCardContent(raw fallback) = %q / %q", meta, body)
	}
}

func TestBuildQuietWorkingCardLinesSupportsClaudeDynamicTools(t *testing.T) {
	workspace := t.TempDir()

	_, readLines := turn.BuildWorkingCardLines("item-read", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "Read",
		"input": map[string]any{
			"file_path": filepath.Join(workspace, "internal", "app", "quiet_mode.go"),
		},
	}, workspace)
	if len(readLines) != 1 || readLines[0] != "Read `quiet_mode.go`" {
		t.Fatalf("read progress lines = %#v", readLines)
	}

	_, bashLines := turn.BuildWorkingCardLines("item-bash", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "Bash",
		"input": map[string]any{
			"command": "go test ./internal/app",
			"cwd":     filepath.Join(workspace, "internal", "app"),
		},
	}, workspace)
	if bashLines != nil {
		t.Fatalf("bash progress lines = %#v, want nil", bashLines)
	}

	_, todoLines := turn.BuildWorkingCardLines("item-todo", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "TodoWrite",
		"input": map[string]any{
			"todos": []any{
				map[string]any{"content": "核对日志", "status": "in_progress"},
				map[string]any{"content": "补卡片", "status": "pending"},
			},
		},
	}, workspace)
	if todoLines != nil {
		t.Fatalf("todo progress lines should be disabled once TodoWrite is rendered as a normal card, got %#v", todoLines)
	}

	_, taskLines := turn.BuildWorkingCardLines("item-task", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "Agent",
		"input": map[string]any{
			"description": "排查飞书卡片渲染",
		},
	}, workspace)
	joinedTask := strings.Join(taskLines, "\n")
	if !strings.Contains(joinedTask, "Spawn subtask: `排查飞书卡片渲染`") {
		t.Fatalf("task progress lines = %q", joinedTask)
	}

	_, taskUpdateLines := turn.BuildWorkingCardLines("item-task-update", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "TaskUpdate",
		"input": map[string]any{
			"taskId":     "7",
			"status":     "in_progress",
			"activeForm": "排查飞书卡片渲染",
		},
	}, workspace)
	joinedTaskUpdate := strings.Join(taskUpdateLines, "\n")
	if !strings.Contains(joinedTaskUpdate, "Update task `7` -> `in_progress`") || !strings.Contains(joinedTaskUpdate, "Progress `排查飞书卡片渲染`") {
		t.Fatalf("task update progress lines = %q", joinedTaskUpdate)
	}

	_, unknownLines := turn.BuildWorkingCardLines("item-unknown", map[string]any{
		"type": "dynamic_tool_call",
		"tool": "StrangeTool",
		"input": map[string]any{
			"foo": "bar",
		},
	}, workspace)
	if unknownLines != nil {
		t.Fatalf("unknown dynamic tool should stay verbose-only, got: %#v", unknownLines)
	}
}

func TestCompleteTurnItemProgressModeAggregatesSelectedClaudeDynamicToolsOnly(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Quiet = config.QuietModeProgress
	workspace := a.cfg.Workspaces[0].Cwd
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-read", turnitem.NewProtocolItemWithID("item-read", map[string]any{
		"id":   "item-read",
		"type": "dynamic_tool_call",
		"tool": "Read",
		"input": map[string]any{
			"file_path": filepath.Join(workspace, "internal", "app", "quiet_mode.go"),
		},
	}))
	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count after dynamic read = %d, want 1", len(ff.replyCards))
	}
	if body := cardMarkdownContent(t, ff.replyCards[0]); !strings.Contains(body, "Read `quiet_mode.go`") {
		t.Fatalf("working card body after dynamic read = %q", body)
	}

	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-task", turnitem.NewProtocolItemWithID("item-task", map[string]any{
		"id":   "item-task",
		"type": "dynamic_tool_call",
		"tool": "TaskUpdate",
		"input": map[string]any{
			"taskId": "7",
			"status": "in_progress",
		},
	}))
	if len(ff.patchedCards) != 1 {
		t.Fatalf("patched card count after task update = %d, want 1", len(ff.patchedCards))
	}
	if body := cardMarkdownContent(t, ff.patchedCards[0]); !strings.Contains(body, "Update task `7` -> `in_progress`") {
		t.Fatalf("working card body after task update = %q", body)
	}

	replyCount := len(ff.replyCards)
	patchCount := len(ff.patchedCards)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-unknown", turnitem.NewProtocolItemWithID("item-unknown", map[string]any{
		"id":   "item-unknown",
		"type": "dynamic_tool_call",
		"tool": "StrangeTool",
		"input": map[string]any{
			"foo": "bar",
		},
	}))
	if len(ff.replyCards) != replyCount || len(ff.patchedCards) != patchCount {
		t.Fatalf("unknown dynamic tool should not change progress cards, reply=%d patch=%d", len(ff.replyCards), len(ff.patchedCards))
	}
}

func TestCompleteTurnItemProgressModePromotesClaudeTodoWriteToNormalCard(t *testing.T) {
	a, ff, _ := newTestApp(t)
	a.cfg.Feishu.Quiet = config.QuietModeProgress
	workspace := a.cfg.Workspaces[0].Cwd
	sub := seedActiveSubmission(t, a, "sess-1", "thread-1", "turn-1")

	a.bindings.TurnPresentation.NoteTurnStarted("sess-1", sub)
	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-read", turnitem.NewProtocolItemWithID("item-read", map[string]any{
		"id":   "item-read",
		"type": "dynamic_tool_call",
		"tool": "Read",
		"input": map[string]any{
			"file_path": filepath.Join(workspace, "internal", "app", "quiet_mode.go"),
		},
	}))
	if len(ff.replyCards) != 1 {
		t.Fatalf("reply card count after initial read = %d, want 1", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[0]); !strings.Contains(got, turn.QuietWorkingCardTitle) {
		t.Fatalf("initial card title = %q, want to contain %q", got, turn.QuietWorkingCardTitle)
	}

	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-todo", turnitem.NewProtocolItemWithID("item-todo", map[string]any{
		"id":   "item-todo",
		"type": "dynamic_tool_call",
		"tool": "TodoWrite",
		"input": map[string]any{
			"todos": []any{
				map[string]any{"content": "核对日志", "status": "in_progress"},
				map[string]any{"content": "补消息卡片", "status": "pending"},
			},
		},
	}))
	if len(ff.replyCards) != 2 {
		t.Fatalf("reply card count after TodoWrite = %d, want 2", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[1]); got != "["+a.cfg.Workspaces[0].ID+"] 待办更新" {
		t.Fatalf("TodoWrite card title = %q", got)
	}
	if body := cardMarkdownContent(t, ff.replyCards[1]); !strings.Contains(body, "[in_progress] 核对日志") || !strings.Contains(body, "[pending] 补消息卡片") {
		t.Fatalf("TodoWrite card body = %q", body)
	}

	a.bindings.TurnPresentation.CompleteTurnItem(context.Background(), "thread-1", "turn-1", "item-task", turnitem.NewProtocolItemWithID("item-task", map[string]any{
		"id":   "item-task",
		"type": "dynamic_tool_call",
		"tool": "TaskUpdate",
		"input": map[string]any{
			"taskId": "7",
			"status": "in_progress",
		},
	}))
	if len(ff.replyCards) != 3 {
		t.Fatalf("reply card count after TodoWrite-following task update = %d, want 3", len(ff.replyCards))
	}
	if got := cardHeaderTitle(t, ff.replyCards[2]); !strings.Contains(got, turn.QuietWorkingCardTitle) {
		t.Fatalf("expected a fresh working card after TodoWrite, got title %q, want to contain %q", got, turn.QuietWorkingCardTitle)
	}
	if body := cardMarkdownContent(t, ff.replyCards[2]); !strings.Contains(body, "Update task `7` -> `in_progress`") {
		t.Fatalf("fresh working card body = %q", body)
	}
}

func TestDynamicToolRenderingCoversAllFourBackendsAndGenericFallback(t *testing.T) {
	workspace := t.TempDir()

	cases := []struct {
		name         string
		item         map[string]any
		wantTitle    string
		wantColor    string
		wantSummary  string
		wantProgress string
	}{
		{
			name: "dsh_web_search_queries",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "web_search",
				"status": "completed",
				"input": map[string]any{
					"queries": []any{"dsh bridge", "feishu card"},
				},
			},
			wantTitle:    "网络工具",
			wantColor:    "blue",
			wantSummary:  "dsh bridge | feishu card",
			wantProgress: "Searching the web: `dsh bridge | feishu card`",
		},
		{
			name: "dsh_read_image",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "read_image",
				"status": "completed",
				"input": map[string]any{
					"file_path": filepath.Join(workspace, "tmp", "chart.png"),
				},
			},
			wantTitle:    "代码工具",
			wantColor:    "orange",
			wantSummary:  "- 读取: `tmp/chart.png`",
			wantProgress: "Read `chart.png`",
		},
		{
			name: "dsh_present",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "present",
				"status": "completed",
				"input": map[string]any{
					"files": []any{
						map[string]any{"path": filepath.Join(workspace, "work", "RESULT.md"), "description": "结果记录"},
					},
				},
			},
			wantTitle:    "交付文件",
			wantColor:    "green",
			wantSummary:  "`work/RESULT.md`",
			wantProgress: "Present `RESULT.md`",
		},
		{
			name: "dsh_job_output",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "job_output",
				"status": "completed",
				"input": map[string]any{
					"job_id": "bash-bef924ad7a2b4659",
				},
			},
			wantTitle:    "Shell 工具",
			wantColor:    "blue",
			wantSummary:  "- 作业: `bash-bef924ad7a2b4659`",
			wantProgress: "Read job output `bash-bef924ad7a2b4659`",
		},
		{
			name: "agy_read_file",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "read_file",
				"status": "completed",
				"input": map[string]any{
					"Path": filepath.Join(workspace, "internal", "app", "app.go"),
				},
			},
			wantTitle:    "代码工具",
			wantColor:    "orange",
			wantSummary:  "- 读取: `internal/app/app.go`",
			wantProgress: "Read `app.go`",
		},
		{
			name: "agy_search_web",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "search_web",
				"status": "completed",
				"input": map[string]any{
					"query": "feishu card json 2.0",
				},
			},
			wantTitle:    "网络工具",
			wantColor:    "blue",
			wantSummary:  "feishu card json 2.0",
			wantProgress: "Searching the web: `feishu card json 2.0`",
		},
		{
			name: "agy_update_steps",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "update_steps",
				"status": "completed",
				"input": map[string]any{
					"steps": []any{
						map[string]any{"title": "补齐工具分类", "status": "in_progress"},
					},
				},
			},
			wantTitle:   "待办更新",
			wantColor:   "green",
			wantSummary: "- [in_progress] 补齐工具分类",
		},
		{
			name: "agy_invoke_subagent",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "invoke_subagent",
				"status": "completed",
				"input": map[string]any{
					"Role":   "Codebase Researcher",
					"Prompt": "inspect backend tools",
				},
			},
			wantTitle:    "任务协作",
			wantColor:    "blue",
			wantSummary:  "- 角色: `Codebase Researcher`",
			wantProgress: "Spawn subtask: `Codebase Researcher`",
		},
		{
			name: "dsh_str_replace_editor",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "str_replace_editor",
				"status": "completed",
				"input": map[string]any{
					"path": filepath.Join(workspace, "README.md"),
				},
			},
			wantTitle:    "代码工具",
			wantColor:    "orange",
			wantSummary:  "- 编辑: `README.md`",
			wantProgress: "Update `README.md`",
		},
		{
			name: "dsh_web_fetch",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "web_fetch",
				"status": "completed",
				"input": map[string]any{
					"url": "https://example.com/docs",
				},
			},
			wantTitle:    "网络工具",
			wantColor:    "blue",
			wantSummary:  "- URL: `https://example.com/docs`",
			wantProgress: "Fetch `https://example.com/docs`",
		},
		{
			name: "codex_update_plan",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "update_plan",
				"status": "completed",
				"input": map[string]any{
					"plan": []any{
						map[string]any{"step": "verify tests", "status": "completed"},
					},
				},
			},
			wantTitle:   "待办更新",
			wantColor:   "green",
			wantSummary: "- [completed] verify tests",
		},
		{
			name: "codex_spawn_agent",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "spawn_agent",
				"status": "completed",
				"input": map[string]any{
					"description": "audit state machine",
				},
			},
			wantTitle:    "任务协作",
			wantColor:    "blue",
			wantSummary:  "- 说明: `audit state machine`",
			wantProgress: "Spawn subtask: `audit state machine`",
		},
		{
			name: "claude_multiedit",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "MultiEdit",
				"status": "completed",
				"input": map[string]any{
					"file_path": filepath.Join(workspace, "cmd", "feidex", "main.go"),
				},
			},
			wantTitle:    "代码工具",
			wantColor:    "orange",
			wantSummary:  "- 编辑: `cmd/feidex/main.go`",
			wantProgress: "Update `main.go`",
		},
		{
			name: "acp_kind_fallback_read",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "custom_reader",
				"kind":   "read",
				"status": "completed",
				"input": map[string]any{
					"Path": filepath.Join(workspace, "go.mod"),
				},
			},
			wantTitle:   "代码工具",
			wantColor:   "orange",
			wantSummary: "- 路径: `go.mod`",
		},
		{
			name: "unknown_tool_uses_generic_title",
			item: map[string]any{
				"type":   "dynamic_tool_call",
				"tool":   "some_brand_new_tool",
				"status": "completed",
				"input":  map[string]any{"k": "v"},
			},
			wantTitle: "工具调用",
			wantColor: "grey",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, ok := turnitem.BuildTurnItemCardPayload("item-"+tc.name, tc.item, workspace)
			if !ok {
				t.Fatalf("expected payload for %s", tc.name)
			}
			if payload.Title != tc.wantTitle || payload.Color != tc.wantColor {
				t.Fatalf("meta = (%q, %q), want (%q, %q)", payload.Title, payload.Color, tc.wantTitle, tc.wantColor)
			}
			if tc.wantSummary != "" && !strings.Contains(payload.SummaryText, tc.wantSummary) {
				t.Fatalf("summary = %q, want substring %q", payload.SummaryText, tc.wantSummary)
			}
			if tc.wantProgress != "" {
				_, lines := turn.BuildWorkingCardLines("item-"+tc.name, tc.item, workspace)
				joined := strings.Join(lines, "\n")
				if !strings.Contains(joined, tc.wantProgress) {
					t.Fatalf("progress lines = %q, want substring %q", joined, tc.wantProgress)
				}
			}
		})
	}
}
