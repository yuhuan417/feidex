package team

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type ApprovalDecision string

const (
	DecisionAllowOnce    ApprovalDecision = "allow_once"
	DecisionAllowForTask ApprovalDecision = "allow_for_task"
	DecisionDeny         ApprovalDecision = "deny"
	DecisionEscalate     ApprovalDecision = "escalate"
)

func ParseApprovalDecision(raw string) (ApprovalDecision, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(DecisionAllowOnce):
		return DecisionAllowOnce, nil
	case string(DecisionAllowForTask):
		return DecisionAllowForTask, nil
	case string(DecisionDeny):
		return DecisionDeny, nil
	case string(DecisionEscalate):
		return DecisionEscalate, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidApprovalDecision, raw)
	}
}

type ApprovalQuestion struct {
	ID          string   `json:"id"`
	Header      string   `json:"header,omitempty"`
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
	IsOther     bool     `json:"is_other,omitempty"`
	IsSecret    bool     `json:"is_secret,omitempty"`
}

type ApprovalRequestInfo struct {
	RequestID         string             `json:"request_id"`
	ChatID            string             `json:"chat_id"`
	TaskID            string             `json:"task_id"`
	WorkerFrontendID  string             `json:"worker_frontend_id"`
	WorkerHandle      string             `json:"worker_handle"`
	WorkerBackend     string             `json:"worker_backend"`
	WorkspaceCwd      string             `json:"workspace_cwd"`
	Kind              string             `json:"kind"`
	ToolName          string             `json:"tool_name,omitempty"`
	Command           string             `json:"command,omitempty"`
	CommandCwd        string             `json:"command_cwd,omitempty"`
	NetworkTarget     string             `json:"network_target,omitempty"`
	FilePaths         []string           `json:"file_paths,omitempty"`
	HasDelete         bool               `json:"has_delete,omitempty"`
	GrantRoot         string             `json:"grant_root,omitempty"`
	HasSecretQuestion bool               `json:"has_secret_question,omitempty"`
	Questions         []ApprovalQuestion `json:"questions,omitempty"`
	Summary           string             `json:"summary,omitempty"`
	ThreadID          string             `json:"thread_id,omitempty"`
	TurnID            string             `json:"turn_id,omitempty"`
}

type Level0Outcome string

const (
	Level0Redline   Level0Outcome = "redline"
	Level0AutoAllow Level0Outcome = "auto_allow"
	Level0Escalate  Level0Outcome = "need_lead"
)

type Level0Result struct {
	Outcome     Level0Outcome
	Reason      string
	MatchedRule string
}

var (
	readOnlyCommandPrefixes = []string{
		"git status",
		"git diff",
		"git log",
		"ls",
		"cat",
		"head",
		"tail",
		"rg",
		"grep",
		"find",
		"wc",
		"pwd",
		"go list",
		"go doc",
		"stat",
		"tree",
	}

	readOnlyToolNames = map[string]bool{
		"read_file":   true,
		"view_file":   true,
		"list_dir":    true,
		"grep_search": true,
		"glob":        true,
	}

	runTestsCommandPrefixes = []string{
		"./scripts/with_tmp_go_cache.sh go test",
		"./scripts/with_tmp_go_cache.sh go vet",
		"./scripts/with_tmp_go_cache.sh go build",
		"go test",
		"go vet",
		"go build",
		"gofmt",
		"staticcheck",
		"pytest",
		"npm test",
		"npm run test",
		"npm run lint",
		"npm run build",
		"pnpm test",
		"yarn test",
		"cargo test",
		"cargo check",
		"make test",
	}

	forbiddenDynamicRulePrefixes = map[string]bool{
		"sh":      true,
		"bash":    true,
		"zsh":     true,
		"dash":    true,
		"fish":    true,
		"python":  true,
		"python3": true,
		"node":    true,
		"perl":    true,
		"ruby":    true,
		"rm":      true,
		"sudo":    true,
		"su":      true,
		"git":     true,
		"curl":    true,
		"wget":    true,
		"ssh":     true,
		"scp":     true,
		"chmod":   true,
		"chown":   true,
		"mv":      true,
		"dd":      true,
	}

	sensitivePathPrefixes = []string{
		"/etc",
		"/usr",
		"/bin",
		"/sbin",
		"/boot",
		"/sys",
		"/proc",
		"/root",
		"/var",
		"/System",
	}
)

// EvaluateLevel0 classifies a Worker approval/question request.
// Redlines are ALWAYS evaluated before any task-scoped allowlist or dynamic rule.
func EvaluateLevel0(task *Task, req ApprovalRequestInfo) Level0Result {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))

	if reason := detectRedline(kind, req); reason != "" {
		return Level0Result{Outcome: Level0Redline, Reason: reason}
	}

	// Only command and file approvals may ever be auto-allowed at Level 0.
	if task == nil || (kind != "command" && kind != "file") {
		return Level0Result{Outcome: Level0Escalate}
	}

	cmd := strings.TrimSpace(req.Command)
	cmdHasMeta := kind == "command" && hasShellMetaChars(cmd)

	for _, scope := range task.PreapprovedScopes {
		switch strings.ToLower(strings.TrimSpace(scope)) {
		case "workspace_read":
			if kind == "command" && cmd != "" && !cmdHasMeta && matchesAnyTokenPrefix(cmd, readOnlyCommandPrefixes) {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "scope:workspace_read"}
			}
			if readOnlyToolNames[strings.ToLower(strings.TrimSpace(req.ToolName))] {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "scope:workspace_read"}
			}
		case "workspace_edit":
			if kind == "file" && !req.HasDelete && len(req.FilePaths) > 0 && strings.TrimSpace(req.WorkspaceCwd) != "" && allPathsInsideWorkspace(req.FilePaths, req.WorkspaceCwd) {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "scope:workspace_edit"}
			}
		case "run_tests":
			if kind == "command" && cmd != "" && !cmdHasMeta && matchesAnyTokenPrefix(cmd, runTestsCommandPrefixes) {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "scope:run_tests"}
			}
		}
	}

	for _, rule := range task.DynamicRules {
		rk := strings.ToLower(strings.TrimSpace(rule.Kind))
		pat := strings.TrimSpace(rule.Pattern)
		if pat == "" {
			continue
		}
		if rk == "command" && kind == "command" && cmd != "" && !cmdHasMeta && !hasShellMetaChars(pat) {
			if matchesTokenPrefix(cmd, pat) {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "rule:command:" + pat}
			}
		}
		if rk == "file" && kind == "file" && !req.HasDelete && len(req.FilePaths) > 0 && strings.TrimSpace(req.WorkspaceCwd) != "" {
			if allFilePathsMatchRule(req.FilePaths, req.WorkspaceCwd, pat) {
				return Level0Result{Outcome: Level0AutoAllow, MatchedRule: "rule:file:" + pat}
			}
		}
	}

	return Level0Result{Outcome: Level0Escalate}
}

func detectRedline(kind string, req ApprovalRequestInfo) string {
	switch kind {
	case "mcp_elicitation_url", "mcp_elicitation_form":
		return "MCP elicitation 请求必须由人类审批"
	case "permissions":
		return "权限提升请求必须由人类审批"
	}
	if req.HasSecretQuestion {
		return "包含密钥/敏感输入的提问必须由人类回答"
	}
	for _, q := range req.Questions {
		if q.IsSecret {
			return "包含密钥/敏感输入的提问必须由人类回答"
		}
	}
	if strings.TrimSpace(req.NetworkTarget) != "" {
		return "涉及网络访问的请求必须由人类审批: " + strings.TrimSpace(req.NetworkTarget)
	}

	wsCwd := strings.TrimSpace(req.WorkspaceCwd)
	if grantRoot := strings.TrimSpace(req.GrantRoot); grantRoot != "" {
		if isSensitivePath(grantRoot, wsCwd) {
			return "涉及敏感系统或用户目录: " + grantRoot
		}
		if wsCwd != "" && !isPathInsideWorkspace(grantRoot, wsCwd) {
			return "授权根目录越出当前工作区: " + grantRoot
		}
	}
	if cmdCwd := strings.TrimSpace(req.CommandCwd); cmdCwd != "" {
		if isSensitivePath(cmdCwd, wsCwd) {
			return "工作目录位于敏感系统或用户目录: " + cmdCwd
		}
		if wsCwd != "" && !isPathInsideWorkspace(cmdCwd, wsCwd) {
			return "工作目录越出当前工作区: " + cmdCwd
		}
	}
	for _, rawPath := range req.FilePaths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		if isSensitivePath(p, wsCwd) {
			return "文件路径位于敏感系统或用户目录: " + p
		}
		if wsCwd != "" && !isPathInsideWorkspace(p, wsCwd) {
			return "文件路径越出当前工作区: " + p
		}
	}

	if cmd := strings.TrimSpace(req.Command); cmd != "" {
		if reason := detectDangerousCommand(cmd, wsCwd); reason != "" {
			return reason
		}
	}
	return ""
}

func detectDangerousCommand(cmd, wsCwd string) string {
	lower := strings.ToLower(cmd)

	for _, marker := range []string{"~/.ssh", "/.ssh/", "~/.aws", "~/.gnupg", "/etc/", "/usr/", "/root/"} {
		if strings.Contains(lower, marker) {
			return "命令涉及敏感目录: " + marker
		}
	}

	if strings.Contains(lower, "sudo ") || strings.HasPrefix(lower, "sudo\t") || strings.Contains(lower, " su ") || strings.HasPrefix(lower, "su ") {
		return "提权命令必须由人类审批"
	}
	for _, frag := range []string{
		"chmod 777",
		"chown ",
		"mkfs",
		"dd if=",
		"shutdown",
		"reboot",
		"systemctl ",
		"git reset --hard",
		"docker push",
		"npm publish",
		"gh pr merge",
		"gh release create",
		"feidex daemon",
		"feidex upgrade",
		"kubectl apply",
		"kubectl delete",
		"terraform apply",
		"terraform destroy",
		"helm install",
		"helm upgrade",
		"helm delete",
		"wget --post",
	} {
		if strings.Contains(lower, frag) {
			return "高危命令必须由人类审批: " + strings.TrimSpace(frag)
		}
	}
	for _, frag := range []string{"ssh ", "scp "} {
		if hasCommandWord(lower, strings.TrimSpace(frag)) {
			return "远程连接/传输命令必须由人类审批: " + strings.TrimSpace(frag)
		}
	}

	if strings.Contains(lower, "curl ") && containsAny(lower, "-x post", "-x put", "-x delete", "-x patch", "-xpost", "-xput", "-xdelete", "-xpatch", " -d ", " --data", " -f ", " --upload-file") {
		return "对外写入 HTTP 请求必须由人类审批"
	}

	segments := splitShellSegments(cmd)
	for _, seg := range segments {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		first := strings.ToLower(fields[0])
		if first == "git" && len(fields) >= 2 {
			sub := strings.ToLower(fields[1])
			if sub == "push" {
				for _, arg := range fields[2:] {
					la := strings.ToLower(arg)
					if la == "--force" || la == "-f" || la == "--force-with-lease" || la == "--delete" || la == "main" || la == "master" || strings.HasSuffix(la, ":main") || strings.HasSuffix(la, ":master") {
						return "高危 git push 必须由人类审批"
					}
				}
			}
			if sub == "clean" {
				hasForce, hasDirOrIgnored := false, false
				for _, arg := range fields[2:] {
					la := strings.ToLower(arg)
					if !strings.HasPrefix(la, "-") {
						continue
					}
					if strings.Contains(la, "f") || la == "--force" {
						hasForce = true
					}
					if strings.Contains(la, "d") || strings.Contains(la, "x") {
						hasDirOrIgnored = true
					}
				}
				if hasForce && hasDirOrIgnored {
					return "高危 git clean 必须由人类审批"
				}
			}
		}
		if first == "rm" {
			hasRecursive, hasForce := false, false
			var targets []string
			for _, arg := range fields[1:] {
				if arg == "--" {
					continue
				}
				if strings.HasPrefix(arg, "--") {
					if arg == "--recursive" {
						hasRecursive = true
					} else if arg == "--force" {
						hasForce = true
					}
					continue
				}
				if strings.HasPrefix(arg, "-") && len(arg) > 1 {
					if strings.ContainsAny(arg[1:], "rR") {
						hasRecursive = true
					}
					if strings.Contains(arg[1:], "f") {
						hasForce = true
					}
					continue
				}
				targets = append(targets, arg)
			}
			if hasRecursive && hasForce {
				for _, target := range targets {
					if target == "/" || target == "~" || strings.HasPrefix(target, "~/") || strings.Contains(target, "$HOME") || target == ".." || strings.Contains(target, "../") {
						return "越界或高危 rm -rf 必须由人类审批: " + target
					}
					if wsCwd != "" && !isPathInsideWorkspace(target, wsCwd) {
						return "越界 rm -rf 必须由人类审批: " + target
					}
				}
			}
		}
	}
	return ""
}

func hasCommandWord(lower, word string) bool {
	for _, seg := range splitShellSegments(lower) {
		fields := strings.Fields(seg)
		if len(fields) > 0 && fields[0] == word {
			return true
		}
	}
	return false
}

func splitShellSegments(cmd string) []string {
	replacer := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	parts := strings.Split(replacer.Replace(cmd), "\n")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func hasShellMetaChars(cmd string) bool {
	return containsAny(cmd, "&&", "||", ";", "|", "`", "$(", ">", "<", "\n", "\r")
}

func matchesAnyTokenPrefix(cmd string, prefixes []string) bool {
	for _, p := range prefixes {
		if matchesTokenPrefix(cmd, p) {
			return true
		}
	}
	return false
}

func matchesTokenPrefix(cmd, prefix string) bool {
	cmd = strings.TrimSpace(cmd)
	prefix = strings.TrimSpace(prefix)
	if cmd == "" || prefix == "" {
		return false
	}
	return cmd == prefix || strings.HasPrefix(cmd, prefix+" ")
}

func canonicalPath(raw, baseDir string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if !filepath.IsAbs(p) && strings.TrimSpace(baseDir) != "" {
		p = filepath.Join(baseDir, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	// Walk upward until an existing ancestor can be symlink-resolved.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func isPathInsideWorkspace(rawPath, workspaceCwd string) bool {
	ws := canonicalPath(workspaceCwd, "")
	target := canonicalPath(rawPath, workspaceCwd)
	if ws == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(ws, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func allPathsInsideWorkspace(paths []string, workspaceCwd string) bool {
	if len(paths) == 0 || strings.TrimSpace(workspaceCwd) == "" {
		return false
	}
	for _, p := range paths {
		if !isPathInsideWorkspace(p, workspaceCwd) {
			return false
		}
	}
	return true
}

func isSensitivePath(rawPath, workspaceCwd string) bool {
	target := canonicalPath(rawPath, workspaceCwd)
	if target == "" {
		return false
	}
	lower := strings.ToLower(target)
	if strings.Contains(lower, "/.ssh") || strings.Contains(lower, "/.aws") || strings.Contains(lower, "/.gnupg") {
		return true
	}
	for _, prefix := range sensitivePathPrefixes {
		if target == prefix || strings.HasPrefix(target, prefix+string(filepath.Separator)) {
			// Allow test temp dirs under /var/folders or /var/tmp when they match workspace.
			if prefix == "/var" && workspaceCwd != "" && isPathInsideWorkspace(rawPath, workspaceCwd) {
				continue
			}
			return true
		}
	}
	return false
}

func relativeWorkspacePath(rawPath, workspaceCwd string) (string, bool) {
	ws := canonicalPath(workspaceCwd, "")
	target := canonicalPath(rawPath, workspaceCwd)
	if ws == "" || target == "" {
		return "", false
	}
	rel, err := filepath.Rel(ws, target)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(filepath.Clean(rel)), true
}

func allFilePathsMatchRule(paths []string, workspaceCwd, pattern string) bool {
	pat := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(pattern))), "/")
	if pat == "" || pat == ".." || strings.HasPrefix(pat, "../") || filepath.IsAbs(strings.TrimSpace(pattern)) {
		return false
	}
	for _, raw := range paths {
		rel, ok := relativeWorkspacePath(raw, workspaceCwd)
		if !ok {
			return false
		}
		if pat == "." {
			continue
		}
		if rel != pat && !strings.HasPrefix(rel, pat+"/") {
			return false
		}
	}
	return true
}

// DeriveSafeDynamicRule derives a narrowly scoped task-level allowlist rule
// from a Lead's allow_for_task approval decision.
func DeriveSafeDynamicRule(req ApprovalRequestInfo, explicitPattern, actor string, now int64) (ApprovalRule, bool) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	explicit := strings.TrimSpace(explicitPattern)
	switch kind {
	case "command":
		pattern := explicit
		if pattern == "" {
			pattern = deriveCommandPrefix(req.Command)
		}
		pattern = strings.TrimSpace(pattern)
		if pattern == "" || hasShellMetaChars(pattern) {
			return ApprovalRule{}, false
		}
		fields := strings.Fields(pattern)
		if len(fields) == 0 {
			return ApprovalRule{}, false
		}
		if forbiddenDynamicRulePrefixes[strings.ToLower(fields[0])] {
			return ApprovalRule{}, false
		}
		return ApprovalRule{
			ID:           fmt.Sprintf("rule-%d", now),
			Kind:         "command",
			Scope:        "task",
			Pattern:      pattern,
			AddedByActor: strings.TrimSpace(actor),
			AddedAt:      now,
		}, true
	case "file":
		if strings.TrimSpace(req.WorkspaceCwd) == "" {
			return ApprovalRule{}, false
		}
		pattern := explicit
		if pattern == "" {
			if len(req.FilePaths) == 0 {
				return ApprovalRule{}, false
			}
			rel, ok := relativeWorkspacePath(req.FilePaths[0], req.WorkspaceCwd)
			if !ok {
				return ApprovalRule{}, false
			}
			dir := filepath.ToSlash(filepath.Dir(rel))
			if dir == "." || dir == "" {
				pattern = rel
			} else {
				pattern = dir
			}
		}
		pattern = strings.TrimSuffix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(pattern))), "/")
		if pattern == "" || pattern == ".." || strings.HasPrefix(pattern, "../") || filepath.IsAbs(pattern) {
			return ApprovalRule{}, false
		}
		return ApprovalRule{
			ID:           fmt.Sprintf("rule-%d", now),
			Kind:         "file",
			Scope:        "task",
			Pattern:      pattern,
			AddedByActor: strings.TrimSpace(actor),
			AddedAt:      now,
		}, true
	default:
		return ApprovalRule{}, false
	}
}

func deriveCommandPrefix(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || hasShellMetaChars(cmd) {
		return ""
	}
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return ""
	}
	if fields[0] == "./scripts/with_tmp_go_cache.sh" && len(fields) >= 3 {
		return strings.Join(fields[:3], " ")
	}
	if len(fields) >= 2 {
		return strings.Join(fields[:2], " ")
	}
	return fields[0]
}

func (t *Task) AddDynamicRule(rule ApprovalRule) {
	if t == nil || strings.TrimSpace(rule.Kind) == "" || strings.TrimSpace(rule.Pattern) == "" {
		return
	}
	rule.Kind = strings.ToLower(strings.TrimSpace(rule.Kind))
	rule.Scope = strings.TrimSpace(rule.Scope)
	rule.Pattern = strings.TrimSpace(rule.Pattern)
	exists := slices.ContainsFunc(t.DynamicRules, func(existing ApprovalRule) bool {
		return strings.EqualFold(existing.Kind, rule.Kind) &&
			strings.EqualFold(existing.Scope, rule.Scope) &&
			existing.Pattern == rule.Pattern
	})
	if exists {
		return
	}
	t.DynamicRules = append(t.DynamicRules, rule)
}

func (s *ChatSnapshot) AppendAudit(entry ApprovalAuditEntry) {
	if s == nil {
		return
	}
	s.Audit = append(s.Audit, entry)
	if len(s.Audit) > MaxAuditEntries {
		s.Audit = append([]ApprovalAuditEntry(nil), s.Audit[len(s.Audit)-MaxAuditEntries:]...)
	}
}
