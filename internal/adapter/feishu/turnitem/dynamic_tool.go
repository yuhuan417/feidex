package turnitem

import (
	"fmt"
	"strings"
)

type DynamicToolCategory string

const (
	DynamicToolUnknownCategory DynamicToolCategory = ""
	DynamicToolCodeCategory    DynamicToolCategory = "code"
	DynamicToolShellCategory   DynamicToolCategory = "shell"
	DynamicToolWebCategory     DynamicToolCategory = "web"
	DynamicToolTodoCategory    DynamicToolCategory = "todo"
	DynamicToolPlanCategory    DynamicToolCategory = "plan"
	DynamicToolTaskCategory    DynamicToolCategory = "task"
	DynamicToolSkillCategory   DynamicToolCategory = "skill"
	DynamicToolMCPCategory     DynamicToolCategory = "mcp"
	// DynamicToolDeliverableCategory covers tools that publish finished files
	// to the user (for example DSH `present`) instead of editing them.
	DynamicToolDeliverableCategory DynamicToolCategory = "deliverable"
)

type DynamicToolCardTemplate struct {
	Title   string
	Color   string
	Summary string
	Detail  string
}

func normalizeDynamicToolName(toolName string) string {
	toolName = strings.TrimSpace(toolName)
	lower := strings.ToLower(toolName)
	if strings.HasPrefix(lower, "default_api:") {
		lower = strings.TrimSpace(lower[len("default_api:"):])
	}
	return lower
}

func ClassifyDynamicTool(toolName string) DynamicToolCategory {
	lower := normalizeDynamicToolName(toolName)
	if lower == "" {
		return DynamicToolUnknownCategory
	}
	if strings.HasPrefix(lower, "mcp__") {
		return DynamicToolMCPCategory
	}
	switch lower {
	// MCP tools (Claude / Codex / DSH / AGY)
	case "feishu_send_im_file", "feishu_send_im_image", "feishu_send_im_video",
		"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource",
		"listmcpresourcestool", "readmcpresourcetool":
		return DynamicToolMCPCategory

	// Code & filesystem tools (Claude / AGY / DSH / Codex)
	case "read", "edit", "multiedit", "write", "notebookedit", "notebookread", "glob", "grep", "ls", "lsp",
		"read_file", "write_file", "edit_file", "view_file", "view_file_outline", "view_code_item",
		"write_to_file", "replace_file_content", "multi_replace_file_content",
		"list_dir", "find_by_name", "grep_search", "codebase_search",
		"file_read", "file_edit", "file_write", "str_replace", "str_replace_editor",
		"create_file", "delete_file", "apply_patch", "patch", "ripgrep", "rg",
		"find", "find_files", "list_directory", "search_files", "code_search",
		"grep_files", "view_image", "read_image", "working_directory",
		"enter_worktree", "exit_worktree",
		"document_convert", "document_render", "document_recalculate":
		return DynamicToolCodeCategory

	// Shell & command tools (Claude / AGY / DSH / Codex)
	case "bash", "killshell", "monitor", "run_code",
		"run_command", "manage_task", "command_status", "send_command_input",
		"bash_persistent", "pwsh", "pwsh_persistent", "terminal", "shell", "exec", "run_shell",
		"shell_command", "exec_command", "write_stdin", "local_shell", "container.exec",
		"job_output", "job_list", "job_kill",
		"terminal_open", "terminal_send", "terminal_read", "terminal_signal", "terminal_close", "terminal_list",
		"user_terminal_list", "user_terminal_read",
		"change_host", "list_host":
		return DynamicToolShellCategory

	// Web & browser tools (Claude / AGY / DSH / Codex)
	case "websearch", "webfetch",
		"search_web", "read_url_content", "fetch_url", "open_url",
		"web_search", "web_fetch", "fetch", "http_fetch", "browser_open", "browser_navigate",
		"web.search_query", "web.open", "web.fetch",
		"stagehand_navigate", "stagehand_act", "stagehand_extract", "stagehand_observe", "stagehand_screenshot", "stagehand_tabs":
		return DynamicToolWebCategory

	// Todo / checklist tools (Claude / AGY / DSH / Codex)
	case "todowrite", "todoread",
		"update_steps",
		"todo_write", "todo_read", "update_todos", "write_todos", "task_list_update",
		"update_plan":
		return DynamicToolTodoCategory

	// Plan & interactive question tools (Claude / AGY / DSH / Codex)
	case "enterplanmode", "askuserquestion", "exitplanmode",
		"ask_question",
		"ask_user_question", "enter_plan_mode", "exit_plan_mode", "plan_mode",
		"request_user_input":
		return DynamicToolPlanCategory

	// Subagent, task, goal, workflow, schedule & swarm tools (Claude / AGY / DSH / Codex)
	case "agent", "task", "taskoutput", "taskcreate", "taskget", "taskupdate", "tasklist", "taskstop",
		"sendmessage", "teamcreate", "teamdelete", "croncreate", "crondelete", "cronlist", "schedulewakeup",
		"invoke_subagent", "define_subagent", "manage_subagents", "send_message", "run_workflow", "schedule", "swarm",
		"subagent", "subagent_oar", "spawn_subagent", "delegate", "ralph",
		"goal_create", "goal_edit", "goal_pause", "goal_resume", "goal_clear",
		"task_create", "task_update", "task_list", "task_get", "task_stop", "task_output",
		"team_task_create", "team_task_update", "team_task_list", "team_task_get",
		"spawn_agent", "send_input", "wait", "wait_agent", "close_agent", "resume_agent", "collab_agent",
		"list_agents", "interrupt_agent", "subagent_fork", "workflow", "list_subagent_models",
		"create_goal", "get_goal", "update_goal",
		"schedule_create", "schedule_list", "schedule_view", "schedule_edit",
		"list_session", "list_workspace", "session_send_message",
		"session_search", "session_trace", "session_event_read", "session_event_search", "session_event_trace",
		"im_history", "im_members", "im_read", "im_read_file", "im_read_image", "im_reply", "im_send", "im_send_file":
		return DynamicToolTaskCategory

	// Skill & tool discovery (Claude / AGY / DSH / Codex)
	case "skill", "toolsearch", "mcpsearch",
		"use_skill", "load_skill", "tool_search", "mcp_search",
		"plugin_manager", "plugin_market", "cordis_inspect", "load_workspace_dependencies":
		return DynamicToolSkillCategory

	// Deliverable publication (DSH `present`)
	case "present":
		return DynamicToolDeliverableCategory

	default:
		return DynamicToolUnknownCategory
	}
}

func classifyDynamicToolByKind(kind string) DynamicToolCategory {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "read", "edit", "delete", "move", "search":
		return DynamicToolCodeCategory
	case "execute":
		return DynamicToolShellCategory
	case "fetch":
		return DynamicToolWebCategory
	default:
		return DynamicToolUnknownCategory
	}
}

func BuildClaudeDynamicToolCardTemplate(item map[string]any, workspaceCwd string) DynamicToolCardTemplate {
	toolName := strings.TrimSpace(StringValue(item["tool"]))
	status := strings.TrimSpace(StringValue(item["status"]))
	input := item["input"]
	category := ClassifyDynamicTool(toolName)
	if category == DynamicToolUnknownCategory {
		category = classifyDynamicToolByKind(StringValue(item["kind"]))
	}
	if category == DynamicToolUnknownCategory {
		raw := strings.TrimSpace(PrettyJSON(item))
		if raw == "" {
			return DynamicToolCardTemplate{Title: "工具调用", Color: "grey"}
		}
		return DynamicToolCardTemplate{
			Title:  "工具调用",
			Color:  "grey",
			Detail: MarkdownCodeBlockWithLang("json", raw),
		}
	}

	title, color := dynamicToolCardMeta(category)
	bodyLines := buildDynamicToolSummaryLines(category, toolName, input, workspaceCwd)
	summaryLines := []string{title + ":"}
	summaryLines = append(summaryLines, bodyLines...)
	summaryLines = append(summaryLines, SummarizeToolCallStatusLine(status))

	return DynamicToolCardTemplate{
		Title:   title,
		Color:   color,
		Summary: strings.TrimSpace(strings.Join(TrimmedNonEmptyStrings(summaryLines), "\n")),
		Detail:  SummarizeToolCallDetail(DisplayToolName(toolName), input, item),
	}
}

func BuildClaudeQuietDynamicToolLines(toolName string, input any, workspaceCwd string) []string {
	switch ClassifyDynamicTool(toolName) {
	case DynamicToolCodeCategory:
		return buildCodeToolProgressLines(toolName, input, workspaceCwd)
	case DynamicToolShellCategory:
		return buildShellToolProgressLines(toolName, input, workspaceCwd)
	case DynamicToolWebCategory:
		return buildWebToolProgressLines(toolName, input)
	case DynamicToolPlanCategory:
		return buildPlanToolProgressLines(toolName, input)
	case DynamicToolTaskCategory:
		return buildTaskToolProgressLines(toolName, input)
	case DynamicToolSkillCategory:
		return buildSkillToolProgressLines(toolName, input)
	case DynamicToolMCPCategory:
		return buildMCPToolProgressLines(toolName, input, workspaceCwd)
	case DynamicToolDeliverableCategory:
		return buildDeliverableToolProgressLines(toolName, input, workspaceCwd)
	default:
		return nil
	}
}

func dynamicToolCardMeta(category DynamicToolCategory) (string, string) {
	switch category {
	case DynamicToolCodeCategory:
		return "代码工具", "orange"
	case DynamicToolShellCategory:
		return "Shell 工具", "blue"
	case DynamicToolWebCategory:
		return "网络工具", "blue"
	case DynamicToolTodoCategory:
		return "待办更新", "green"
	case DynamicToolPlanCategory:
		return "计划交互", "blue"
	case DynamicToolTaskCategory:
		return "任务协作", "blue"
	case DynamicToolSkillCategory:
		return "技能/工具发现", "grey"
	case DynamicToolMCPCategory:
		return "MCP 工具", "blue"
	case DynamicToolDeliverableCategory:
		return "交付文件", "green"
	default:
		return "工具调用", "grey"
	}
}

func buildDynamicToolSummaryLines(category DynamicToolCategory, toolName string, input any, workspaceCwd string) []string {
	switch category {
	case DynamicToolCodeCategory:
		return buildCodeToolSummaryLines(toolName, input, workspaceCwd)
	case DynamicToolShellCategory:
		return buildShellToolSummaryLines(toolName, input, workspaceCwd)
	case DynamicToolWebCategory:
		return buildWebToolSummaryLines(toolName, input)
	case DynamicToolTodoCategory:
		return buildTodoToolSummaryLines(toolName, input)
	case DynamicToolPlanCategory:
		return buildPlanToolSummaryLines(toolName, input)
	case DynamicToolTaskCategory:
		return buildTaskToolSummaryLines(toolName, input)
	case DynamicToolSkillCategory:
		return buildSkillToolSummaryLines(toolName, input)
	case DynamicToolMCPCategory:
		return buildMCPToolSummaryLines(toolName, input, workspaceCwd)
	case DynamicToolDeliverableCategory:
		return buildDeliverableToolSummaryLines(toolName, input, workspaceCwd)
	default:
		return nil
	}
}

func inputString(m map[string]any, keys ...string) string {
	if len(m) == 0 {
		return ""
	}
	for _, key := range keys {
		switch value := m[key].(type) {
		case string:
			if text := strings.TrimSpace(value); text != "" {
				return text
			}
		case int, int32, int64, float64, bool:
			text := strings.TrimSpace(fmt.Sprint(value))
			if text != "" && text != "<nil>" {
				return text
			}
		}
	}
	return ""
}

func inputStringRenderedPath(m map[string]any, workspaceCwd string, keys ...string) string {
	value := inputString(m, keys...)
	if value == "" {
		return ""
	}
	return RenderWorkspaceDisplayPath(value, workspaceCwd)
}

// inputStringList joins a list-valued argument (for example DSH
// web_search `queries`) into one display string.
func inputStringList(m map[string]any, keys ...string) string {
	if len(m) == 0 {
		return ""
	}
	for _, key := range keys {
		switch value := m[key].(type) {
		case []string:
			if joined := strings.Join(TrimmedNonEmptyStrings(value), " | "); joined != "" {
				return joined
			}
		case []any:
			values := make([]string, 0, len(value))
			for _, raw := range value {
				if text := strings.TrimSpace(StringValue(raw)); text != "" {
					values = append(values, text)
				}
			}
			if joined := strings.Join(values, " | "); joined != "" {
				return joined
			}
		}
	}
	return ""
}

// webQueryText builds the display text for a web search query, including
// backends that pass a list of queries (DSH `queries`).
func webQueryText(m map[string]any) string {
	return FirstNonEmpty(
		inputString(m, "query", "Query", "q"),
		inputStringList(m, "queries", "Queries"),
	)
}

// inputNestedString reads a string field from a nested object argument, such
// as the workflow tool's `meta.description`.
func inputNestedString(m map[string]any, objectKey string, keys ...string) string {
	object := ToolInputMap(m[objectKey])
	if len(object) == 0 {
		return ""
	}
	return inputString(object, keys...)
}

// deliverableFileEntries flattens a deliverable tool's `files` argument.
func deliverableFileEntries(m map[string]any) []map[string]any {
	raw := ToolInputSequence(m["files"])
	entries := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		file := ToolInputMap(item)
		if len(file) == 0 {
			continue
		}
		entries = append(entries, file)
	}
	return entries
}

func dynamicToolPath(m map[string]any, workspaceCwd string) string {
	return RenderWorkspaceDisplayPath(inputString(
		m,
		"file_path",
		"path",
		"Path",
		"TargetFile",
		"target_file",
		"AbsolutePath",
		"absolute_path",
		"DirectoryPath",
		"directory_path",
		"SearchDirectory",
		"SearchPath",
		"notebook_path",
		"target_path",
		"targetPath",
	), workspaceCwd)
}

// DynamicToolPath returns the display path for a dynamic tool call's file target.
func DynamicToolPath(input any, workspaceCwd string) string {
	return dynamicToolPath(ToolInputMap(input), workspaceCwd)
}

func summaryInlineLine(label, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return "- " + label + ": " + MarkdownInlineCode(Truncate(value, 120))
}

func DisplayToolName(toolName string) string {
	toolName = strings.TrimSpace(toolName)
	if strings.HasPrefix(strings.ToLower(toolName), "default_api:") {
		toolName = strings.TrimSpace(toolName[len("default_api:"):])
	}
	parts := strings.SplitN(toolName, "__", 3)
	if len(parts) == 3 && strings.EqualFold(parts[0], "mcp") {
		return strings.Trim(parts[1]+"/"+parts[2], "/")
	}
	return toolName
}

func BuildQuietMCPToolProgressLines(toolName string, input any, workspaceCwd string) []string {
	return buildMCPToolProgressLines(toolName, input, workspaceCwd)
}

func QuietDisplayFileName(path string) string {
	base := strings.TrimSpace(path)
	if base == "" {
		return base
	}
	// Split line reference like "file.go:42"
	for i, c := range base {
		if c == ':' && i > 0 {
			base = base[:i]
			break
		}
	}
	// Get just the filename
	for i := len(base) - 1; i >= 0; i-- {
		if base[i] == '/' {
			return base[i+1:]
		}
	}
	return base
}

func BuildQuietSearchLine(query, path string) string {
	query = strings.TrimSpace(query)
	path = strings.TrimSpace(path)
	switch {
	case query != "" && path != "":
		return "Search " + MarkdownInlineCode(query) + " in " + MarkdownInlineCode(path)
	case query != "":
		return "Search " + MarkdownInlineCode(query)
	case path != "":
		return "Search in " + MarkdownInlineCode(path)
	default:
		return ""
	}
}

func buildCodeToolSummaryLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	path := dynamicToolPath(m, workspaceCwd)
	switch normalizeDynamicToolName(toolName) {
	case "read", "read_file", "file_read", "view_file", "view_file_outline", "view_code_item", "notebookread", "view_image", "read_image":
		lines = append(lines, summaryInlineLine("读取", path))
	case "str_replace_editor":
		switch strings.ToLower(inputString(m, "command")) {
		case "view":
			lines = append(lines, summaryInlineLine("读取", path))
		case "create":
			lines = append(lines, summaryInlineLine("写入", path))
		default:
			lines = append(lines, summaryInlineLine("编辑", path))
		}
	case "apply_patch", "patch":
		if path != "" {
			lines = append(lines, summaryInlineLine("编辑", path))
		} else if changes := ParseApplyPatchChanges(inputString(m, "input", "patch")); len(changes) > 0 {
			for _, change := range changes {
				rendered := RenderWorkspaceDisplayPath(change.Path, workspaceCwd)
				switch change.Kind {
				case "add":
					lines = append(lines, summaryInlineLine("新增", rendered))
				case "delete":
					lines = append(lines, summaryInlineLine("删除", rendered))
				default:
					lines = append(lines, summaryInlineLine("编辑", rendered))
				}
			}
		}
	case "edit", "multiedit", "edit_file", "file_edit", "str_replace", "replace_file_content", "multi_replace_file_content":
		lines = append(lines, summaryInlineLine("编辑", path))
	case "write", "write_file", "file_write", "write_to_file", "create_file":
		lines = append(lines, summaryInlineLine("写入", path))
	case "delete_file":
		lines = append(lines, summaryInlineLine("删除", path))
	case "notebookedit":
		lines = append(lines, summaryInlineLine("笔记本", path))
	case "ls", "list_dir", "list_directory":
		lines = append(lines, summaryInlineLine("目录", path))
	case "lsp":
		lines = append(lines, summaryInlineLine("操作", inputString(m, "operation")))
		if lineNum, colNum := inputString(m, "line"), inputString(m, "character"); path != "" && lineNum != "" {
			loc := path + ":" + lineNum
			if colNum != "" {
				loc += ":" + colNum
			}
			lines = append(lines, summaryInlineLine("位置", loc))
		} else {
			lines = append(lines, summaryInlineLine("路径", path))
		}
	case "glob", "find", "find_files", "find_by_name":
		lines = append(lines, summaryInlineLine("模式", inputString(m, "glob", "pattern", "Pattern", "name")))
		lines = append(lines, summaryInlineLine("范围", path))
	case "grep", "grep_search", "grep_files", "ripgrep", "rg", "search_files", "code_search", "codebase_search":
		lines = append(lines, summaryInlineLine("检索", inputString(m, "pattern", "query", "Query", "regex")))
		lines = append(lines, summaryInlineLine("范围", path))
	case "working_directory":
		lines = append(lines, summaryInlineLine("目录", inputStringRenderedPath(m, workspaceCwd, "cd")))
	case "enter_worktree", "exit_worktree":
		lines = append(lines, summaryInlineLine("工作树", inputString(m, "name")))
		lines = append(lines, summaryInlineLine("基线", inputString(m, "from")))
	case "document_convert", "document_render", "document_recalculate":
		lines = append(lines, summaryInlineLine("文件", inputStringRenderedPath(m, workspaceCwd, "input")))
		lines = append(lines, summaryInlineLine("格式", inputString(m, "format")))
		lines = append(lines, summaryInlineLine("工作表", inputString(m, "sheet")))
		lines = append(lines, summaryInlineLine("页码", inputString(m, "pages")))
	default:
		if path != "" {
			lines = append(lines, summaryInlineLine("路径", path))
		}
	}
	if before, after := inputString(m, "old_string", "TargetContent", "Target"), inputString(m, "new_string", "ReplacementContent", "Replacement"); before != "" || after != "" {
		lines = append(lines, "- 替换: "+MarkdownInlineCode(Truncate(before, 48))+" -> "+MarkdownInlineCode(Truncate(after, 48)))
	}
	lines = append(lines, summaryInlineLine("目录", inputStringRenderedPath(m, workspaceCwd, "cwd", "workdir", "Cwd")))
	return TrimmedNonEmptyStrings(lines)
}

func buildShellToolSummaryLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	if command := inputString(m, "command", "cmd", "CommandLine", "script"); command != "" {
		lines = append(lines, "命令:\n"+MarkdownCodeBlockWithLang("bash", Truncate(command, 280)))
	} else if code := inputString(m, "code"); code != "" {
		lines = append(lines, "代码:\n"+MarkdownCodeBlock(Truncate(code, 280)))
	}
	lines = append(lines, summaryInlineLine("操作", inputString(m, "Action", "action", "TaskId", "task_id", "host")))
	lines = append(lines, summaryInlineLine("作业", inputString(m, "job_id", "jobId")))
	lines = append(lines, summaryInlineLine("说明", inputString(m, "reason", "description")))
	lines = append(lines, summaryInlineLine("目录", inputStringRenderedPath(m, workspaceCwd, "cwd", "workdir", "Cwd")))
	return TrimmedNonEmptyStrings(lines)
}

func buildWebToolSummaryLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	if query := webQueryText(m); query != "" {
		lines = append(lines, "搜索:\n"+MarkdownCodeBlock(Truncate(query, 280)))
	}
	lines = append(lines, summaryInlineLine("URL", inputString(m, "url", "Url", "URI")))
	lines = append(lines, summaryInlineLine("说明", inputString(m, "instruction", "action", "prompt", "description", "domain")))
	return TrimmedNonEmptyStrings(lines)
}

func buildTodoToolSummaryLines(toolName string, input any) []string {
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	if todoLines := SummarizeTodoInputLines(ToolInputMap(input)); len(todoLines) > 0 {
		lines = append(lines, todoLines...)
	}
	return TrimmedNonEmptyStrings(lines)
}

func buildPlanToolSummaryLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	lines = append(lines, summaryInlineLine("说明", inputString(m, "prompt", "description", "question", "header")))
	return TrimmedNonEmptyStrings(lines)
}

func buildTaskToolSummaryLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	lines = append(lines, summaryInlineLine("角色", inputString(m, "Role", "role", "TypeName", "subagent_type", "runtime")))
	lines = append(lines, summaryInlineLine("任务", inputString(m, "taskId", "task_id", "TaskId", "session_id", "subject", "title", "Name", "id")))
	lines = append(lines, summaryInlineLine("团队", inputString(m, "team_name", "team", "chat")))
	lines = append(lines, summaryInlineLine("负责人", inputString(m, "owner", "recipient", "Recipient", "name", "agent")))
	lines = append(lines, summaryInlineLine("状态", inputString(m, "status", "type", "action", "Action")))
	lines = append(lines, summaryInlineLine("目标", inputString(m, "objective", "query")))
	lines = append(lines, summaryInlineLine("说明", FirstNonEmpty(
		inputString(m, "activeForm", "description", "Description", "content", "Message", "message", "text", "prompt", "Prompt", "brief"),
		inputNestedString(m, "meta", "description", "Description"),
	)))
	return TrimmedNonEmptyStrings(lines)
}

func buildSkillToolSummaryLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	lines = append(lines, summaryInlineLine("操作", inputString(m, "action", "Action")))
	lines = append(lines, summaryInlineLine("目标", inputString(m, "target", "Target")))
	lines = append(lines, summaryInlineLine("查询", inputString(m, "query", "Query", "prompt", "description")))
	lines = append(lines, summaryInlineLine("名称", inputString(m, "name", "Name", "skill")))
	return TrimmedNonEmptyStrings(lines)
}

func buildMCPToolSummaryLines(toolName string, input any, workspaceCwd string) []string {
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	lines = append(lines, SummarizeToolInputLines(input, workspaceCwd)...)
	return TrimmedNonEmptyStrings(lines)
}

func buildCodeToolProgressLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	path := dynamicToolPath(m, workspaceCwd)
	switch normalizeDynamicToolName(toolName) {
	case "working_directory":
		if dir := inputStringRenderedPath(m, workspaceCwd, "cd"); dir != "" {
			return []string{"Change directory " + MarkdownInlineCode(dir)}
		}
		return []string{"Read working directory"}
	case "read", "read_file", "file_read", "view_file", "view_file_outline", "view_code_item", "notebookread", "view_image", "read_image":
		if path == "" {
			return nil
		}
		return TrimmedNonEmptyStrings([]string{"Read " + MarkdownInlineCode(QuietDisplayFileName(path))})
	case "str_replace_editor":
		if path == "" {
			return nil
		}
		file := MarkdownInlineCode(QuietDisplayFileName(path))
		switch strings.ToLower(inputString(m, "command")) {
		case "view":
			return TrimmedNonEmptyStrings([]string{"Read " + file})
		case "create":
			return TrimmedNonEmptyStrings([]string{"Add " + file})
		default:
			return TrimmedNonEmptyStrings([]string{"Update " + file})
		}
	case "apply_patch", "patch":
		if path != "" {
			return TrimmedNonEmptyStrings([]string{"Update " + MarkdownInlineCode(QuietDisplayFileName(path))})
		}
		return buildApplyPatchProgressLines(inputString(m, "input", "patch"))
	case "edit", "multiedit", "write", "notebookedit", "edit_file", "file_edit", "write_file", "file_write", "write_to_file", "create_file", "str_replace", "replace_file_content", "multi_replace_file_content":
		if path == "" {
			return nil
		}
		return TrimmedNonEmptyStrings([]string{"Update " + MarkdownInlineCode(QuietDisplayFileName(path))})
	case "delete_file":
		if path == "" {
			return nil
		}
		return TrimmedNonEmptyStrings([]string{"Delete " + MarkdownInlineCode(QuietDisplayFileName(path))})
	case "ls", "list_dir", "list_directory":
		if path == "" {
			return nil
		}
		return TrimmedNonEmptyStrings([]string{"List " + MarkdownInlineCode(QuietDisplayFileName(path))})
	case "lsp":
		op := inputString(m, "operation")
		file := QuietDisplayFileName(path)
		switch {
		case op != "" && file != "":
			return []string{"LSP " + MarkdownInlineCode(op) + " " + MarkdownInlineCode(file)}
		case op != "":
			return []string{"LSP " + MarkdownInlineCode(op)}
		case file != "":
			return []string{"LSP " + MarkdownInlineCode(file)}
		default:
			return []string{"LSP query"}
		}
	case "glob", "find", "find_files", "find_by_name":
		return TrimmedNonEmptyStrings([]string{BuildQuietSearchLine(inputString(m, "glob", "pattern", "Pattern", "name"), path)})
	case "grep", "grep_search", "grep_files", "ripgrep", "rg", "search_files", "code_search", "codebase_search":
		return TrimmedNonEmptyStrings([]string{BuildQuietSearchLine(inputString(m, "pattern", "query", "Query", "regex"), path)})
	case "enter_worktree":
		if name := inputString(m, "name"); name != "" {
			return []string{"Enter worktree " + MarkdownInlineCode(name)}
		}
		return []string{"Enter worktree"}
	case "exit_worktree":
		return []string{"Exit worktree"}
	case "document_convert":
		file := QuietDisplayFileName(inputStringRenderedPath(m, workspaceCwd, "input"))
		format := inputString(m, "format")
		switch {
		case file != "" && format != "":
			return []string{"Convert " + MarkdownInlineCode(file) + " -> " + MarkdownInlineCode(format)}
		case file != "":
			return []string{"Convert " + MarkdownInlineCode(file)}
		default:
			return []string{"Convert document"}
		}
	case "document_render":
		if file := QuietDisplayFileName(inputStringRenderedPath(m, workspaceCwd, "input")); file != "" {
			return []string{"Render " + MarkdownInlineCode(file)}
		}
		return []string{"Render document"}
	case "document_recalculate":
		if file := QuietDisplayFileName(inputStringRenderedPath(m, workspaceCwd, "input")); file != "" {
			return []string{"Recalculate " + MarkdownInlineCode(file)}
		}
		return []string{"Recalculate document"}
	default:
		return nil
	}
}

func buildApplyPatchProgressLines(patchText string) []string {
	changes := ParseApplyPatchChanges(patchText)
	if len(changes) == 0 {
		return nil
	}
	var added, deleted, updated []string
	appendUnique := func(dst *[]string, seen map[string]bool, name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		*dst = append(*dst, MarkdownInlineCode(name))
	}
	seenAdd, seenDel, seenUpd := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, change := range changes {
		name := QuietDisplayFileName(change.Path)
		switch change.Kind {
		case "add":
			appendUnique(&added, seenAdd, name)
		case "delete":
			appendUnique(&deleted, seenDel, name)
		default:
			appendUnique(&updated, seenUpd, name)
			if change.MovePath != "" {
				appendUnique(&updated, seenUpd, QuietDisplayFileName(change.MovePath))
			}
		}
	}
	parts := make([]string, 0, 3)
	if len(added) > 0 {
		parts = append(parts, "Add "+strings.Join(added, " "))
	}
	if len(deleted) > 0 {
		parts = append(parts, "Delete "+strings.Join(deleted, " "))
	}
	if len(updated) > 0 {
		parts = append(parts, "Update "+strings.Join(updated, " "))
	}
	return parts
}

func buildShellToolProgressLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "run_code":
		if desc := SingleLineText(inputString(m, "description", "Description")); desc != "" {
			return []string{Truncate(desc, 100)}
		}
		return []string{"Run code"}
	case "killshell":
		return []string{"Stop shell session"}
	case "manage_task":
		if action := inputString(m, "Action", "action"); action != "" {
			return []string{"Manage task: " + MarkdownInlineCode(action)}
		}
		return nil
	case "job_output":
		if id := inputString(m, "job_id", "jobId", "id"); id != "" {
			return []string{"Read job output " + MarkdownInlineCode(id)}
		}
		return []string{"Read background job output"}
	case "job_list":
		return []string{"List background jobs"}
	case "job_kill":
		if id := inputString(m, "job_id", "jobId", "id"); id != "" {
			return []string{"Stop job " + MarkdownInlineCode(id)}
		}
		return []string{"Stop background job"}
	case "terminal_open":
		return []string{"Open terminal"}
	case "terminal_send":
		return []string{"Send terminal input"}
	case "terminal_read":
		return []string{"Read terminal output"}
	case "terminal_signal":
		return []string{"Signal terminal"}
	case "terminal_close":
		return []string{"Close terminal"}
	case "terminal_list":
		return []string{"List terminals"}
	case "user_terminal_list":
		return []string{"List user terminals"}
	case "user_terminal_read":
		return []string{"Read user terminal"}
	case "change_host":
		if host := inputString(m, "host", "name", "id"); host != "" {
			return []string{"Change host " + MarkdownInlineCode(host)}
		}
		return []string{"Change host"}
	case "list_host":
		return []string{"List hosts"}
	default:
		return nil
	}
}

func buildWebToolProgressLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "websearch", "search_web", "web_search", "web.search_query":
		query := webQueryText(m)
		if query == "" {
			return nil
		}
		return []string{"Searching the web: " + MarkdownInlineCode(Truncate(query, 120))}
	case "webfetch", "read_url_content", "fetch_url", "open_url", "web_fetch", "fetch", "http_fetch", "browser_open", "browser_navigate", "web.open", "web.fetch", "stagehand_navigate":
		url := inputString(m, "url", "Url", "URI")
		if url == "" {
			return nil
		}
		return []string{"Fetch " + MarkdownInlineCode(Truncate(url, 120))}
	case "stagehand_act", "stagehand_extract", "stagehand_observe":
		if instr := SingleLineText(inputString(m, "instruction")); instr != "" {
			return []string{"Browser: " + Truncate(instr, 100)}
		}
		return []string{"Browser action"}
	case "stagehand_screenshot":
		return []string{"Take browser screenshot"}
	case "stagehand_tabs":
		if action := inputString(m, "action"); action != "" {
			return []string{"Browser tabs: " + MarkdownInlineCode(action)}
		}
		return []string{"Browser tabs"}
	default:
		return nil
	}
}

func buildPlanToolProgressLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "enterplanmode", "enter_plan_mode", "plan_mode":
		if description := inputString(m, "prompt", "description"); description != "" {
			return []string{"Enter plan mode: " + MarkdownInlineCode(Truncate(description, 100))}
		}
		return []string{"Enter plan mode"}
	case "askuserquestion", "ask_question", "ask_user_question", "request_user_input":
		return []string{"Ask for user input"}
	case "exitplanmode":
		return []string{"Exit plan mode"}
	case "exit_plan_mode":
		// AGY Orchestrator calls exit_plan_mode internally on every action turn
		// to hand off from the planning model to the execution worker. Omit it
		// from quiet working cards so it does not replace "思考中..." or leave a
		// standalone "Exit plan mode" progress card; verbose mode still renders
		// the full tool card via ClassifyDynamicTool.
		return nil
	default:
		return nil
	}
}

func buildTaskToolProgressLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "agent", "task", "invoke_subagent", "subagent", "subagent_oar", "spawn_subagent", "spawn_agent", "delegate", "collab_agent", "subagent_fork":
		description := inputString(m, "Role", "role", "description", "Description", "runtime", "prompt", "Prompt", "task")
		if description == "" {
			return []string{"Spawn subtask"}
		}
		return []string{"Spawn subtask: " + MarkdownInlineCode(Truncate(description, 100))}
	case "list_subagent_models":
		return []string{"List subagent models"}
	case "list_agents":
		return []string{"List agents"}
	case "interrupt_agent":
		if agent := inputString(m, "agent", "Agent", "name"); agent != "" {
			return []string{"Interrupt agent " + MarkdownInlineCode(agent)}
		}
		return []string{"Interrupt agent"}
	case "run_workflow", "workflow", "ralph":
		desc := FirstNonEmpty(
			inputString(m, "Description", "description", "objective", "Objective"),
			inputNestedString(m, "meta", "description", "Description", "name", "Name"),
		)
		desc = SingleLineText(desc)
		if desc != "" {
			return []string{"Run workflow: " + MarkdownInlineCode(Truncate(desc, 100))}
		}
		return []string{"Run workflow"}
	case "swarm":
		if action := inputString(m, "action", "Action"); action != "" {
			return []string{"Swarm " + MarkdownInlineCode(action)}
		}
		return []string{"Swarm action"}
	case "schedule", "croncreate", "schedulewakeup":
		if desc := inputString(m, "Prompt", "prompt", "CronExpression"); desc != "" {
			return []string{"Schedule: " + MarkdownInlineCode(Truncate(desc, 100))}
		}
		return []string{"Schedule task"}
	case "taskcreate", "task_create", "team_task_create":
		subject := inputString(m, "subject", "title", "description")
		if subject == "" {
			return []string{"Create task"}
		}
		return []string{"Create task: " + MarkdownInlineCode(Truncate(subject, 100))}
	case "taskget", "task_get", "team_task_get":
		taskID := inputString(m, "taskId", "task_id")
		if taskID == "" {
			return []string{"Read task"}
		}
		return []string{"Read task " + MarkdownInlineCode(taskID)}
	case "taskupdate", "task_update", "team_task_update":
		taskID := inputString(m, "taskId", "task_id")
		status := FirstNonEmpty(inputString(m, "status"), inputString(m, "action"))
		activeForm := inputString(m, "activeForm")
		switch {
		case taskID != "" && status != "" && strings.TrimSpace(activeForm) != "":
			return []string{"Update task " + MarkdownInlineCode(taskID) + " -> " + MarkdownInlineCode(status), "Progress " + MarkdownInlineCode(Truncate(activeForm, 100))}
		case taskID != "" && status != "":
			return []string{"Update task " + MarkdownInlineCode(taskID) + " -> " + MarkdownInlineCode(status)}
		case taskID != "" && strings.TrimSpace(activeForm) != "":
			return []string{"Update task " + MarkdownInlineCode(taskID), "Progress " + MarkdownInlineCode(Truncate(activeForm, 100))}
		case taskID != "":
			return []string{"Update task " + MarkdownInlineCode(taskID)}
		default:
			return []string{"Update task"}
		}
	case "tasklist", "task_list", "team_task_list":
		return []string{"List tasks"}
	case "taskstop", "task_stop", "close_agent":
		taskID := inputString(m, "taskId", "task_id", "id")
		if taskID == "" {
			return []string{"Stop task"}
		}
		return []string{"Stop task " + MarkdownInlineCode(taskID)}
	case "taskoutput", "task_output", "wait":
		taskID := inputString(m, "taskId", "task_id", "id")
		if taskID == "" {
			return []string{"Read task output"}
		}
		return []string{"Read task output " + MarkdownInlineCode(taskID)}
	case "wait_agent":
		return []string{"Wait for agent input"}
	case "sendmessage", "send_message", "send_input", "session_send_message":
		recipient := inputString(m, "recipient", "Recipient", "owner", "agent", "session_id", "id")
		if recipient == "" {
			return []string{"Send agent message"}
		}
		return []string{"Send message to " + MarkdownInlineCode(recipient)}
	case "list_session":
		return []string{"List sessions"}
	case "list_workspace":
		return []string{"List workspaces"}
	case "session_search", "session_event_search":
		if query := SingleLineText(inputString(m, "query")); query != "" {
			return []string{"Search sessions: " + MarkdownInlineCode(Truncate(query, 100))}
		}
		return []string{"Search sessions"}
	case "session_trace", "session_event_trace":
		if id := inputString(m, "session_id"); id != "" {
			return []string{"Trace session " + MarkdownInlineCode(id)}
		}
		return []string{"Trace session"}
	case "session_event_read":
		if id := inputString(m, "session_id"); id != "" {
			return []string{"Read session events " + MarkdownInlineCode(id)}
		}
		return []string{"Read session events"}
	case "im_history":
		return []string{"Read IM history"}
	case "im_members":
		return []string{"List IM members"}
	case "im_read":
		return []string{"Read IM message"}
	case "im_read_file":
		return []string{"Read IM file"}
	case "im_read_image":
		return []string{"Read IM image"}
	case "im_reply":
		return []string{"Reply IM message"}
	case "im_send":
		return []string{"Send IM message"}
	case "im_send_file":
		if file := QuietDisplayFileName(inputString(m, "path")); file != "" {
			return []string{"Send IM file " + MarkdownInlineCode(file)}
		}
		return []string{"Send IM file"}
	case "teamcreate":
		team := inputString(m, "team_name", "team")
		if team == "" {
			return []string{"Create team"}
		}
		return []string{"Create team " + MarkdownInlineCode(team)}
	case "teamdelete":
		team := inputString(m, "team_name", "team")
		if team == "" {
			return []string{"Delete team"}
		}
		return []string{"Delete team " + MarkdownInlineCode(team)}
	case "create_goal", "goal_create":
		objective := inputString(m, "objective", "Objective")
		objective = SingleLineText(objective)
		if objective == "" {
			return []string{"Create goal"}
		}
		return []string{"Create goal: " + MarkdownInlineCode(Truncate(objective, 100))}
	case "update_goal", "goal_edit", "goal_pause", "goal_resume", "goal_clear":
		action := inputString(m, "action", "Action")
		if action == "" {
			if name := normalizeDynamicToolName(toolName); strings.HasPrefix(name, "goal_") {
				action = strings.TrimPrefix(name, "goal_")
			}
		}
		if action == "" {
			return []string{"Update goal"}
		}
		return []string{"Update goal: " + MarkdownInlineCode(action)}
	case "get_goal":
		return []string{"Read goal"}
	case "schedule_create":
		title := SingleLineText(inputString(m, "title", "Title"))
		if title == "" {
			return []string{"Create scheduled task"}
		}
		return []string{"Create scheduled task: " + MarkdownInlineCode(Truncate(title, 100))}
	case "schedule_list":
		return []string{"List scheduled tasks"}
	case "schedule_view":
		if id := inputString(m, "id", "ID"); id != "" {
			return []string{"View scheduled task " + MarkdownInlineCode(id)}
		}
		return []string{"View scheduled task"}
	case "schedule_edit":
		id := inputString(m, "id", "ID")
		action := inputString(m, "action", "Action")
		switch {
		case id != "" && action != "":
			return []string{"Edit scheduled task " + MarkdownInlineCode(id) + " -> " + MarkdownInlineCode(action)}
		case id != "":
			return []string{"Edit scheduled task " + MarkdownInlineCode(id)}
		default:
			return []string{"Edit scheduled task"}
		}
	default:
		return nil
	}
}

func buildDeliverableToolSummaryLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	lines := []string{summaryInlineLine("工具", DisplayToolName(toolName))}
	files := deliverableFileEntries(m)
	if len(files) > 0 {
		lines = append(lines, fmt.Sprintf("- 文件: %d", len(files)))
	}
	for _, file := range files {
		path := RenderWorkspaceDisplayPath(inputString(file, "path", "Path"), workspaceCwd)
		if path == "" {
			continue
		}
		line := "- " + MarkdownInlineCode(path)
		if description := SingleLineText(inputString(file, "description", "Description")); description != "" {
			line += " " + Truncate(description, 80)
		}
		lines = append(lines, line)
	}
	return TrimmedNonEmptyStrings(lines)
}

func buildDeliverableToolProgressLines(toolName string, input any, workspaceCwd string) []string {
	files := deliverableFileEntries(ToolInputMap(input))
	names := make([]string, 0, len(files))
	for _, file := range files {
		path := RenderWorkspaceDisplayPath(inputString(file, "path", "Path"), workspaceCwd)
		if path == "" {
			continue
		}
		names = append(names, MarkdownInlineCode(QuietDisplayFileName(path)))
	}
	if len(names) == 0 {
		return []string{"Present files"}
	}
	return []string{"Present " + strings.Join(names, " ")}
}

func buildSkillToolProgressLines(toolName string, input any) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "skill", "use_skill", "load_skill":
		name := inputString(m, "name", "Name", "skill", "query")
		if name == "" {
			return []string{"Use skill"}
		}
		return []string{"Use skill " + MarkdownInlineCode(Truncate(name, 80))}
	case "toolsearch", "tool_search":
		query := inputString(m, "query", "Query", "prompt")
		if query == "" {
			return []string{"Search tools"}
		}
		return []string{"Search tools: " + MarkdownInlineCode(Truncate(query, 100))}
	case "mcpsearch", "mcp_search":
		query := inputString(m, "query", "Query", "prompt")
		if query == "" {
			return []string{"Search MCP tools"}
		}
		return []string{"Search MCP tools: " + MarkdownInlineCode(Truncate(query, 100))}
	case "plugin_manager":
		action := inputString(m, "action")
		target := inputString(m, "target")
		switch {
		case action != "" && target != "":
			return []string{"Plugin manager: " + MarkdownInlineCode(action) + " " + MarkdownInlineCode(Truncate(target, 80))}
		case action != "":
			return []string{"Plugin manager: " + MarkdownInlineCode(action)}
		default:
			return []string{"Plugin manager"}
		}
	case "plugin_market":
		action := inputString(m, "action")
		detail := FirstNonEmpty(inputString(m, "query"), inputString(m, "name"))
		switch {
		case action != "" && detail != "":
			return []string{"Plugin market: " + MarkdownInlineCode(action) + " " + MarkdownInlineCode(Truncate(detail, 80))}
		case action != "":
			return []string{"Plugin market: " + MarkdownInlineCode(action)}
		default:
			return []string{"Plugin market"}
		}
	case "cordis_inspect":
		if query := inputString(m, "query"); query != "" {
			return []string{"Inspect Cordis " + MarkdownInlineCode(Truncate(query, 80))}
		}
		return []string{"Inspect Cordis"}
	case "load_workspace_dependencies":
		return []string{"Load workspace dependencies"}
	default:
		return nil
	}
}

func buildMCPToolProgressLines(toolName string, input any, workspaceCwd string) []string {
	m := ToolInputMap(input)
	switch normalizeDynamicToolName(toolName) {
	case "list_mcp_resources", "listmcpresourcestool":
		if server := inputString(m, "server"); server != "" {
			return []string{"List MCP resources " + MarkdownInlineCode(server)}
		}
		return []string{"List MCP resources"}
	case "list_mcp_resource_templates":
		if server := inputString(m, "server"); server != "" {
			return []string{"List MCP resource templates " + MarkdownInlineCode(server)}
		}
		return []string{"List MCP resource templates"}
	case "read_mcp_resource", "readmcpresourcetool":
		if uri := inputString(m, "uri"); uri != "" {
			return []string{"Read MCP resource " + MarkdownInlineCode(Truncate(uri, 100))}
		}
		return []string{"Read MCP resource"}
	}
	lines := []string{"Call MCP tool " + MarkdownInlineCode(DisplayToolName(toolName))}
	if path := dynamicToolPath(m, workspaceCwd); path != "" {
		lines = append(lines, "Use "+MarkdownInlineCode(path))
	}
	if query := inputString(m, "query", "pattern", "prompt"); query != "" {
		lines = append(lines, "Search "+MarkdownInlineCode(Truncate(query, 100)))
	}
	return TrimmedNonEmptyStrings(lines)
}
