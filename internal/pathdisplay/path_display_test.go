package pathdisplay

import (
	"path/filepath"
	"testing"
)

func TestRenderWorkspaceDisplayPath(t *testing.T) {
	workspace := t.TempDir()
	linked := filepath.Join(workspace, "docs", "guide.md")

	if got := RenderWorkspaceDisplayPath(linked+":12", workspace); got != filepath.Join("docs", "guide.md")+":12" {
		t.Fatalf("RenderWorkspaceDisplayPath(internal) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath(linked+"#L12", workspace); got != filepath.Join("docs", "guide.md")+":12" {
		t.Fatalf("RenderWorkspaceDisplayPath(line anchor) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath(linked+"#L12C3", workspace); got != filepath.Join("docs", "guide.md")+":12:3" {
		t.Fatalf("RenderWorkspaceDisplayPath(line+column anchor) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath(linked+"#L20-L152", workspace); got != filepath.Join("docs", "guide.md")+":20-152" {
		t.Fatalf("RenderWorkspaceDisplayPath(line range anchor) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath("file://"+filepath.ToSlash(linked)+"#L20-L152", workspace); got != filepath.Join("docs", "guide.md")+":20-152" {
		t.Fatalf("RenderWorkspaceDisplayPath(file URI + line range) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath("file://localhost"+filepath.ToSlash(linked)+"#L20", workspace); got != filepath.Join("docs", "guide.md")+":20" {
		t.Fatalf("RenderWorkspaceDisplayPath(file://localhost URI) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath(linked+":20-152", workspace); got != filepath.Join("docs", "guide.md")+":20-152" {
		t.Fatalf("RenderWorkspaceDisplayPath(colon line range) = %q", got)
	}
	if got := RenderWorkspaceDisplayPath(filepath.Join(workspace, "..", "elsewhere", "x.go"), workspace); !filepath.IsAbs(got) {
		t.Fatalf("RenderWorkspaceDisplayPath(external) = %q, want absolute path", got)
	}
}

func TestStripFileURI(t *testing.T) {
	p, frag, ok := StripFileURI("file:///home/yuhuan/feidex/internal/app.go#L20-L152")
	if !ok || p != "/home/yuhuan/feidex/internal/app.go" || frag != "L20-L152" {
		t.Fatalf("StripFileURI(unix) = (%q, %q, %v)", p, frag, ok)
	}
	p, frag, ok = StripFileURI("file:///C:/Users/demo/app.go#L10")
	if !ok || p != "C:/Users/demo/app.go" || frag != "L10" {
		t.Fatalf("StripFileURI(windows) = (%q, %q, %v)", p, frag, ok)
	}
	if _, _, ok := StripFileURI("file://remotehost/share/app.go"); ok {
		t.Fatal("expected remote host file URI to be rejected")
	}
	if _, _, ok := StripFileURI("https://example.com/app.go"); ok {
		t.Fatal("expected https URI to be rejected")
	}
}
