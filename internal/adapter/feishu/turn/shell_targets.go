package turn

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"feidex/internal/adapter/feishu/turnitem"
	"feidex/internal/pathdisplay"
)

const maxQuietShellTargets = 3

// extractQuietShellFileTargets inspects a shell command string for file- or
// directory-oriented inspection commands (cat, sed, head, tail, nl, wc, ls,
// tree, find, grep, rg, etc.) and returns concise backtick-quoted target labels
// to append after a command description. Non-inspection commands (go test,
// git status, npm install, etc.) return nil so descriptions stay clean.
func extractQuietShellFileTargets(command, description, workspaceCwd string) []string {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil
	}
	segments := splitShellCommandSegments(command)
	if len(segments) == 0 {
		return nil
	}
	descLower := strings.ToLower(strings.TrimSpace(description))
	seen := make(map[string]struct{})
	targets := make([]string, 0, maxQuietShellTargets+1)

	for _, tokens := range segments {
		rawPaths := extractSegmentFileTargets(tokens)
		for _, raw := range rawPaths {
			label := formatShellTargetLabel(raw, workspaceCwd)
			if label == "" {
				continue
			}
			key := strings.ToLower(label)
			if _, ok := seen[key]; ok {
				continue
			}
			// Skip targets already named in the human description to avoid repetition.
			if descLower != "" && strings.Contains(descLower, key) {
				continue
			}
			seen[key] = struct{}{}
			targets = append(targets, label)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	overflow := 0
	if len(targets) > maxQuietShellTargets {
		overflow = len(targets) - maxQuietShellTargets
		targets = targets[:maxQuietShellTargets]
	}
	formatted := make([]string, 0, len(targets))
	for _, target := range targets {
		if code := turnitem.MarkdownInlineCode(target); code != "" {
			formatted = append(formatted, code)
		}
	}
	if len(formatted) == 0 {
		return nil
	}
	if overflow > 0 {
		formatted[len(formatted)-1] = fmt.Sprintf("%s +%d", formatted[len(formatted)-1], overflow)
	}
	return formatted
}

// splitShellCommandSegments tokenizes a shell command line into individual
// command token slices separated by unquoted ';', '&&', '||', '|', or newlines.
func splitShellCommandSegments(command string) [][]string {
	var segments [][]string
	var current []string
	var buf strings.Builder
	hasToken := false

	flushToken := func() {
		if hasToken {
			current = append(current, buf.String())
			buf.Reset()
			hasToken = false
		}
	}
	flushSegment := func() {
		flushToken()
		if len(current) > 0 {
			segments = append(segments, current)
			current = nil
		}
	}

	inSingle := false
	inDouble := false
	escaped := false

	for i := 0; i < len(command); i++ {
		ch := command[i]
		if escaped {
			buf.WriteByte(ch)
			hasToken = true
			escaped = false
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				buf.WriteByte(ch)
				hasToken = true
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(command) {
				escaped = true
				continue
			}
			if ch == '"' {
				inDouble = false
			} else {
				buf.WriteByte(ch)
				hasToken = true
			}
			continue
		}
		switch ch {
		case '\\':
			escaped = true
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case ';', '\n':
			flushSegment()
		case '|':
			if i+1 < len(command) && command[i+1] == '|' {
				i++
			}
			flushSegment()
		case '&':
			if i+1 < len(command) && command[i+1] == '&' {
				i++
				flushSegment()
			} else {
				flushToken()
			}
		case ' ', '\t', '\r':
			flushToken()
		default:
			buf.WriteByte(ch)
			hasToken = true
		}
	}
	flushSegment()
	return segments
}

func extractSegmentFileTargets(tokens []string) []string {
	tokens = stripShellRedirectionsAndEnv(tokens)
	if len(tokens) == 0 {
		return nil
	}
	cmd := strings.ToLower(filepath.Base(strings.TrimSpace(tokens[0])))
	args := tokens[1:]

	switch cmd {
	case "cat", "bat", "less", "more", "file", "stat":
		return positionalArgs(args, map[string]bool{})
	case "nl":
		return positionalArgs(args, map[string]bool{"-b": true, "-d": true, "-f": true, "-h": true, "-i": true, "-l": true, "-n": true, "-s": true, "-v": true, "-w": true})
	case "wc":
		return positionalArgs(args, map[string]bool{"--files0-from": true})
	case "head", "tail":
		return positionalArgs(args, map[string]bool{"-n": true, "-c": true, "--lines": true, "--bytes": true})
	case "sed":
		return extractSedFiles(args)
	case "awk", "gawk", "mawk":
		return extractAwkFiles(args)
	case "ls", "exa", "eza":
		return positionalArgs(args, map[string]bool{"-I": true, "-T": true, "-w": true, "--ignore": true, "--sort": true, "--time": true, "--color": true})
	case "tree":
		return positionalArgs(args, map[string]bool{"-L": true, "-P": true, "-I": true, "-o": true})
	case "find":
		return extractFindRoots(args)
	case "grep", "egrep", "fgrep", "rg":
		return extractGrepPaths(args)
	default:
		return nil
	}
}

func stripShellRedirectionsAndEnv(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	skipNext := false
	for _, tok := range tokens {
		if skipNext {
			skipNext = false
			continue
		}
		trimmed := strings.TrimSpace(tok)
		if trimmed == "" {
			continue
		}
		if isRedirectionOperator(trimmed) {
			skipNext = true
			continue
		}
		if isInlineRedirection(trimmed) {
			continue
		}
		// Skip leading VAR=val env assignments before the command name.
		if len(out) == 0 && isEnvAssignment(trimmed) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func isRedirectionOperator(tok string) bool {
	switch tok {
	case ">", ">>", "<", "1>", "1>>", "2>", "2>>", "&>", "&>>":
		return true
	default:
		return false
	}
}

func isInlineRedirection(tok string) bool {
	if strings.HasPrefix(tok, "2>&") || strings.HasPrefix(tok, "1>&") || strings.HasPrefix(tok, "&>") {
		return true
	}
	if strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, "<") ||
		strings.HasPrefix(tok, "1>") || strings.HasPrefix(tok, "2>") {
		return true
	}
	return false
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range tok[:eq] {
		if i == 0 && !unicode.IsLetter(r) && r != '_' {
			return false
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func positionalArgs(args []string, valueFlags map[string]bool) []string {
	var out []string
	endOfFlags := false
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOfFlags {
			if arg == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				if valueFlags[arg] {
					skipNext = true
				}
				continue
			}
		}
		out = append(out, arg)
	}
	return out
}

func extractSedFiles(args []string) []string {
	var files []string
	hasScript := false
	endOfFlags := false
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOfFlags {
			if arg == "--" {
				endOfFlags = true
				continue
			}
			if arg == "-e" || arg == "-f" || arg == "--expression" || arg == "--file" {
				hasScript = true
				skipNext = true
				continue
			}
			if strings.HasPrefix(arg, "-e") || strings.HasPrefix(arg, "-f") ||
				strings.HasPrefix(arg, "--expression=") || strings.HasPrefix(arg, "--file=") {
				hasScript = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				continue
			}
		}
		if !hasScript {
			hasScript = true
			continue
		}
		files = append(files, arg)
	}
	return files
}

func extractAwkFiles(args []string) []string {
	var files []string
	hasProgram := false
	endOfFlags := false
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOfFlags {
			if arg == "--" {
				endOfFlags = true
				continue
			}
			if arg == "-f" || arg == "--file" {
				hasProgram = true
				skipNext = true
				continue
			}
			if arg == "-F" || arg == "-v" {
				skipNext = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				continue
			}
		}
		if !hasProgram {
			hasProgram = true
			continue
		}
		files = append(files, arg)
	}
	return files
}

func extractFindRoots(args []string) []string {
	var roots []string
	for _, arg := range args {
		if arg == "" {
			continue
		}
		if strings.HasPrefix(arg, "-") || arg == "(" || arg == "!" {
			break
		}
		roots = append(roots, arg)
	}
	return roots
}

func extractGrepPaths(args []string) []string {
	valueFlags := map[string]bool{
		"-A": true, "-B": true, "-C": true, "-m": true, "-g": true, "-t": true, "-T": true,
		"--after-context": true, "--before-context": true, "--context": true, "--max-count": true,
		"--glob": true, "--iglob": true, "--type": true, "--type-not": true,
		"--include": true, "--exclude": true, "--exclude-dir": true, "--color": true,
	}
	var paths []string
	hasPattern := false
	endOfFlags := false
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOfFlags {
			if arg == "--" {
				endOfFlags = true
				continue
			}
			if arg == "-e" || arg == "-f" || arg == "--regexp" || arg == "--file" {
				hasPattern = true
				skipNext = true
				continue
			}
			if strings.HasPrefix(arg, "--regexp=") || strings.HasPrefix(arg, "--file=") {
				hasPattern = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				if valueFlags[arg] {
					skipNext = true
				}
				continue
			}
		}
		if !hasPattern {
			hasPattern = true
			continue
		}
		paths = append(paths, arg)
	}
	return paths
}

func formatShellTargetLabel(raw, workspaceCwd string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "-" || raw == "." || raw == "./" || raw == "/dev/null" {
		return ""
	}
	if strings.Contains(raw, "$") {
		return ""
	}
	// Preserve trailing slash hint before cleaning.
	hadTrailingSlash := strings.HasSuffix(raw, "/") || strings.HasSuffix(raw, `\`)
	rendered := strings.TrimRight(pathdisplay.RenderWorkspaceDisplayPath(raw, workspaceCwd), "/\\")
	if rendered == "" || rendered == "." {
		return ""
	}
	if hadTrailingSlash {
		return rendered
	}
	base := turnitem.QuietDisplayFileName(rendered)
	if looksLikeFilename(base) {
		return base
	}
	return rendered
}

func looksLikeFilename(base string) bool {
	if base == "" || strings.ContainsAny(base, "*?[") {
		return false
	}
	switch base {
	case "Makefile", "Dockerfile", "Jenkinsfile", "Vagrantfile", "LICENSE", "README", "CHANGELOG":
		return true
	}
	ext := filepath.Ext(base)
	return len(ext) >= 2 && len(ext) <= 8 && !strings.ContainsAny(ext, " /\\")
}
