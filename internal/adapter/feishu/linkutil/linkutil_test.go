package linkutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeLocalFilePreviewTargetsLinkifiesInlineCodeRefs(t *testing.T) {
	workspace := t.TempDir()
	target := filepath.Join(workspace, "docs", "guide.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("MkdirAll(target dir) error = %v", err)
	}
	if err := os.WriteFile(target, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile(target) error = %v", err)
	}

	got := NormalizeLocalFilePreviewTargets(strings.Join([]string{
		"See `docs/guide.md:12` for details.",
		"[keep](https://example.com/guide)",
		"```md",
		"`docs/guide.md:99` should stay untouched inside fences.",
		"```",
	}, "\n"), workspace)

	if !strings.Contains(got, "See [docs/guide.md:12](docs/guide.md:12) for details.") {
		t.Fatalf("NormalizeLocalFilePreviewTargets() = %q, want inline code file ref to become markdown link", got)
	}
	if !strings.Contains(got, "[keep](https://example.com/guide)") {
		t.Fatalf("NormalizeLocalFilePreviewTargets() = %q, want remote markdown link preserved", got)
	}
	if !strings.Contains(got, "`docs/guide.md:99` should stay untouched inside fences.") {
		t.Fatalf("NormalizeLocalFilePreviewTargets() = %q, want fenced code content preserved", got)
	}
}

func TestLinkifyInlineCodeURLsLinkifiesRemoteURLsOutsideFences(t *testing.T) {
	got := LinkifyInlineCodeURLs(strings.Join([]string{
		"Visit `https://example.com/docs?q=1` now.",
		"[keep](https://example.com/guide)",
		"`/tmp/not-a-url` should stay as code.",
		"```md",
		"`https://example.com/in-fence` should stay untouched inside fences.",
		"```",
	}, "\n"))

	if !strings.Contains(got, "Visit [https://example.com/docs?q=1](https://example.com/docs?q=1) now.") {
		t.Fatalf("LinkifyInlineCodeURLs() = %q, want inline-code URL converted to markdown link", got)
	}
	if !strings.Contains(got, "[keep](https://example.com/guide)") {
		t.Fatalf("LinkifyInlineCodeURLs() = %q, want existing markdown link preserved", got)
	}
	if !strings.Contains(got, "`/tmp/not-a-url` should stay as code.") {
		t.Fatalf("LinkifyInlineCodeURLs() = %q, want non-URL inline code preserved", got)
	}
	if !strings.Contains(got, "`https://example.com/in-fence` should stay untouched inside fences.") {
		t.Fatalf("LinkifyInlineCodeURLs() = %q, want fenced code content preserved", got)
	}
}

func TestNormalizeCardMarkdownDeindentsFencedBlocksInLists(t *testing.T) {
	input := strings.Join([]string{
		"1. 第一步说明。",
		"2. 先在 U-Boot 顺手抓一份原厂信息保存：",
		"   ```text",
		"   printenv",
		"     nested_indent",
		"   mtd list",
		"   ```",
		"3. 在 U-Boot 设置临时 IP：",
		"   ```text",
		"   setenv ipaddr 192.168.1.249",
		"   tftpboot 0x88000000 image.itb",
		"   ```",
		"4. 启动：",
		"   ```text",
		"   bootm 0x88000000#config-1",
		"   ```",
	}, "\n")

	got := NormalizeCardMarkdown(input)
	want := strings.Join([]string{
		"1. 第一步说明。",
		"2. 先在 U-Boot 顺手抓一份原厂信息保存：",
		"",
		"```text",
		"printenv",
		"  nested_indent",
		"mtd list",
		"```",
		"",
		"3. 在 U-Boot 设置临时 IP：",
		"",
		"```text",
		"setenv ipaddr 192.168.1.249",
		"tftpboot 0x88000000 image.itb",
		"```",
		"",
		"4. 启动：",
		"",
		"```text",
		"bootm 0x88000000#config-1",
		"```",
	}, "\n")
	if got != want {
		t.Fatalf("NormalizeCardMarkdown() mismatch:\ngot:\n%s\n\nwant:\n%s", got, want)
	}
}

func TestNormalizeCardMarkdownPreservesTopLevelAndNestedOuterFences(t *testing.T) {
	input := strings.Join([]string{
		"````markdown",
		"2. example:",
		"   ```sh",
		"   echo keep-me-inside-outer-fence",
		"   ```",
		"````",
		"",
		"- item with inline triple backticks: ```inline```",
		"- item with tilde fence:",
		"  ~~~yaml",
		"  key:",
		"    sub: 1",
		"  ~~~",
	}, "\n")

	got := NormalizeCardMarkdown(input)
	want := strings.Join([]string{
		"````markdown",
		"2. example:",
		"   ```sh",
		"   echo keep-me-inside-outer-fence",
		"   ```",
		"````",
		"",
		"- item with inline triple backticks: ```inline```",
		"- item with tilde fence:",
		"",
		"~~~yaml",
		"key:",
		"  sub: 1",
		"~~~",
	}, "\n")
	if got != want {
		t.Fatalf("NormalizeCardMarkdown() mismatch:\ngot:\n%s\n\nwant:\n%s", got, want)
	}
}
