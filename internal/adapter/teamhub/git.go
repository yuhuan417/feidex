package teamhub

import (
	"context"
	"os/exec"
	"strings"
	"time"

	teamapp "feidex/internal/application/team"
)

const gitCommandTimeout = 5 * time.Second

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

	statusCtx, statusCancel := context.WithTimeout(ctx, gitCommandTimeout)
	statusOut, _ := exec.CommandContext(statusCtx, "git", "-C", cwd, "status", "--short").Output()
	statusCancel()

	diffArgs := []string{"-C", cwd, "diff", "--stat"}
	if baseHead = strings.TrimSpace(baseHead); baseHead != "" {
		diffArgs = []string{"-C", cwd, "diff", "--stat", baseHead}
	}
	diffCtx, diffCancel := context.WithTimeout(ctx, gitCommandTimeout)
	diffOut, diffErr := exec.CommandContext(diffCtx, "git", diffArgs...).Output()
	diffCancel()
	if diffErr != nil && baseHead != "" {
		fallbackCtx, fallbackCancel := context.WithTimeout(ctx, gitCommandTimeout)
		diffOut, _ = exec.CommandContext(fallbackCtx, "git", "-C", cwd, "diff", "--stat").Output()
		fallbackCancel()
	}

	return teamapp.GitDiffSummary{
		IsGit:       true,
		StatusShort: strings.TrimSpace(string(statusOut)),
		DiffStat:    strings.TrimSpace(string(diffOut)),
	}
}
