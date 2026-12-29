package teamhub

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	teamapp "feidex/internal/application/team"
)

const (
	gitCommandTimeout        = 5 * time.Second
	maxInlineDiffLines       = 150
	maxInlineDiffBytes       = 8192
	maxUntrackedPreviewBytes = 64 * 1024
)

var excludedDiffPathspecs = []string{
	":(exclude)*.lock",
	":(exclude)package-lock.json",
	":(exclude)pnpm-lock.yaml",
	":(exclude)yarn.lock",
	":(exclude)go.sum",
	":(exclude)*.min.js",
	":(exclude)*.min.css",
}

// GitCollector gathers zero-token objective git evidence for a workspace.
type GitCollector struct{}

func (GitCollector) HeadSHA(ctx context.Context, cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	runCtx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "git", "-C", cwd, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (GitCollector) DiffSummary(ctx context.Context, cwd, baseHead string) teamapp.GitDiffSummary {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return teamapp.GitDiffSummary{}
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, gitCommandTimeout)
	_, err := exec.CommandContext(checkCtx, "git", "-C", cwd, "rev-parse", "--is-inside-work-tree").Output()
	checkCancel()
	if err != nil {
		return teamapp.GitDiffSummary{IsGit: false}
	}

	baseHead = strings.TrimSpace(baseHead)

	statusCtx, statusCancel := context.WithTimeout(ctx, gitCommandTimeout)
	statusOut, _ := exec.CommandContext(statusCtx, "git", "-C", cwd, "status", "--short").Output()
	statusCancel()

	statArgs := []string{"-C", cwd, "diff", "--stat"}
	if baseHead != "" {
		statArgs = []string{"-C", cwd, "diff", "--stat", baseHead}
	}
	statCtx, statCancel := context.WithTimeout(ctx, gitCommandTimeout)
	statOut, statErr := exec.CommandContext(statCtx, "git", statArgs...).Output()
	statCancel()
	if statErr != nil && baseHead != "" {
		fallbackCtx, fallbackCancel := context.WithTimeout(ctx, gitCommandTimeout)
		statOut, _ = exec.CommandContext(fallbackCtx, "git", "-C", cwd, "diff", "--stat").Output()
		fallbackCancel()
	}

	diffArgs := buildUnifiedDiffArgs(cwd, baseHead)
	diffCtx, diffCancel := context.WithTimeout(ctx, gitCommandTimeout)
	diffOut, diffErr := exec.CommandContext(diffCtx, "git", diffArgs...).Output()
	diffCancel()
	if diffErr != nil && baseHead != "" {
		fallbackCtx, fallbackCancel := context.WithTimeout(ctx, gitCommandTimeout)
		diffOut, _ = exec.CommandContext(fallbackCtx, "git", buildUnifiedDiffArgs(cwd, "")...).Output()
		fallbackCancel()
	}

	var sections []string
	if tracked := strings.TrimRight(string(diffOut), "\n"); tracked != "" {
		sections = append(sections, tracked)
	}
	if untracked := collectUntrackedDiffs(ctx, cwd); untracked != "" {
		sections = append(sections, untracked)
	}
	inlineDiff, truncated, totalLines := truncateInlineDiff(strings.Join(sections, "\n"), maxInlineDiffLines, maxInlineDiffBytes)

	return teamapp.GitDiffSummary{
		IsGit:          true,
		StatusShort:    strings.TrimSpace(string(statusOut)),
		DiffStat:       strings.TrimSpace(string(statOut)),
		InlineDiff:     inlineDiff,
		DiffTruncated:  truncated,
		DiffTotalLines: totalLines,
	}
}

func buildUnifiedDiffArgs(cwd, baseHead string) []string {
	args := []string{"-C", cwd, "diff", "--no-color", "--unified=3"}
	if baseHead != "" {
		args = append(args, baseHead)
	}
	args = append(args, "--", ".")
	args = append(args, excludedDiffPathspecs...)
	return args
}

func collectUntrackedDiffs(ctx context.Context, cwd string) string {
	listCtx, listCancel := context.WithTimeout(ctx, gitCommandTimeout)
	out, err := exec.CommandContext(listCtx, "git", "-C", cwd, "ls-files", "--others", "--exclude-standard").Output()
	listCancel()
	if err != nil {
		return ""
	}
	rawLines := strings.Split(string(out), "\n")
	files := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		rel := strings.TrimSpace(line)
		if rel == "" || isNoisyDiffFile(rel) || filepath.IsAbs(rel) || strings.HasPrefix(rel, "../") {
			continue
		}
		files = append(files, rel)
	}
	sort.Strings(files)

	var blocks []string
	for _, rel := range files {
		fullPath := filepath.Join(cwd, filepath.FromSlash(rel))
		info, err := os.Lstat(fullPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxUntrackedPreviewBytes {
			blocks = append(blocks, fmt.Sprintf("--- /dev/null\n+++ b/%s\n(new file skipped: %d bytes)", rel, info.Size()))
			continue
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		prefix := data
		if len(prefix) > 512 {
			prefix = prefix[:512]
		}
		if bytes.IndexByte(prefix, 0) >= 0 {
			blocks = append(blocks, fmt.Sprintf("--- /dev/null\n+++ b/%s\n(binary new file skipped: %d bytes)", rel, info.Size()))
			continue
		}
		if len(data) == 0 {
			blocks = append(blocks, fmt.Sprintf("--- /dev/null\n+++ b/%s\n(empty new file)", rel))
			continue
		}
		body := strings.TrimSuffix(string(data), "\n")
		var b strings.Builder
		fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s", rel)
		for _, line := range strings.Split(body, "\n") {
			b.WriteByte('\n')
			b.WriteByte('+')
			b.WriteString(line)
		}
		blocks = append(blocks, b.String())
	}
	return strings.Join(blocks, "\n")
}

func isNoisyDiffFile(rel string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(rel)))
	switch base {
	case "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "go.sum":
		return true
	}
	return strings.HasSuffix(base, ".lock") ||
		strings.HasSuffix(base, ".min.js") ||
		strings.HasSuffix(base, ".min.css")
}

func truncateInlineDiff(combined string, maxLines, maxBytes int) (text string, truncated bool, totalLines int) {
	trimmed := strings.TrimRight(combined, "\n")
	if trimmed == "" {
		return "", false, 0
	}
	lines := strings.Split(trimmed, "\n")
	totalLines = len(lines)

	var b strings.Builder
	kept := 0
	for _, line := range lines {
		if maxLines > 0 && kept >= maxLines {
			truncated = true
			break
		}
		addBytes := len(line)
		if kept > 0 {
			addBytes++
		}
		if maxBytes > 0 && b.Len()+addBytes > maxBytes {
			if kept == 0 {
				b.WriteString(truncateUTF8Bytes(line, maxBytes))
				kept = 1
			}
			truncated = true
			break
		}
		if kept > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		kept++
	}
	if kept < totalLines {
		truncated = true
	}
	return b.String(), truncated, totalLines
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
