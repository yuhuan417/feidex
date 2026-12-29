package teamhub

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestGitCollectorDiffSummaryIncludesTrackedUntrackedAndFiltersNoise(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.name", "tester")
	runGit(t, dir, "config", "user.email", "tester@local")

	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc add() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte("old-sum\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")

	collector := GitCollector{}
	base := collector.HeadSHA(context.Background(), dir)
	if base == "" {
		t.Fatal("expected non-empty HEAD SHA")
	}

	// Modify tracked code + lockfile, add untracked text + binary + lockfile.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc add() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte("new-sum\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "helper.go"), []byte("package main\nfunc sub() int { return 0 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte(`{"lock":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	summary := collector.DiffSummary(context.Background(), dir, base)
	if !summary.IsGit {
		t.Fatal("expected IsGit=true")
	}
	if summary.DiffTruncated {
		t.Fatalf("expected small diff not truncated, total=%d", summary.DiffTotalLines)
	}
	if !strings.Contains(summary.InlineDiff, "func add() int { return 2 }") {
		t.Fatalf("expected tracked modification in InlineDiff:\n%s", summary.InlineDiff)
	}
	if !strings.Contains(summary.InlineDiff, "--- /dev/null\n+++ b/helper.go\n+package main\n+func sub() int { return 0 }") {
		t.Fatalf("expected untracked text preview in InlineDiff:\n%s", summary.InlineDiff)
	}
	if !strings.Contains(summary.InlineDiff, "+++ b/blob.bin\n(binary new file skipped:") {
		t.Fatalf("expected binary file notice in InlineDiff:\n%s", summary.InlineDiff)
	}
	if strings.Contains(summary.InlineDiff, "new-sum") || strings.Contains(summary.InlineDiff, "package-lock.json") {
		t.Fatalf("expected lockfiles excluded from InlineDiff:\n%s", summary.InlineDiff)
	}
}

func TestGitCollectorDiffSummaryTruncatesLargeDiff(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.name", "tester")
	runGit(t, dir, "config", "user.email", "tester@local")

	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")

	collector := GitCollector{}
	base := collector.HeadSHA(context.Background(), dir)

	var b strings.Builder
	for i := 0; i < 220; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	summary := collector.DiffSummary(context.Background(), dir, base)
	if !summary.DiffTruncated {
		t.Fatalf("expected large diff truncated, total=%d", summary.DiffTotalLines)
	}
	if summary.DiffTotalLines <= maxInlineDiffLines {
		t.Fatalf("DiffTotalLines = %d, want > %d", summary.DiffTotalLines, maxInlineDiffLines)
	}
	if gotLines := len(strings.Split(summary.InlineDiff, "\n")); gotLines > maxInlineDiffLines {
		t.Fatalf("InlineDiff lines = %d, want <= %d", gotLines, maxInlineDiffLines)
	}
	if len(summary.InlineDiff) > maxInlineDiffBytes {
		t.Fatalf("InlineDiff bytes = %d, want <= %d", len(summary.InlineDiff), maxInlineDiffBytes)
	}
}
