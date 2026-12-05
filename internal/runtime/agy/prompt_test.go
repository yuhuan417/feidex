package agyruntime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildPromptBlocksReferencesNonImageAttachment(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "pon-debug.tar.gz")
	if err := os.WriteFile(archivePath, []byte{0x1f, 0x8b, 0x08, 0x00, 0x01}, 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, err := buildPromptBlocks("分析这个日志", []string{archivePath})
	if err != nil {
		t.Fatalf("buildPromptBlocks: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Type != "text" {
		t.Fatalf("blocks = %+v, want one text block", blocks)
	}
	if !strings.Contains(blocks[0].Text, "[附件 pon-debug.tar.gz: "+archivePath+"]") {
		t.Fatalf("text block = %q, want a file reference", blocks[0].Text)
	}
	if !strings.Contains(blocks[0].Text, "分析这个日志") {
		t.Fatalf("text block lost the prompt: %q", blocks[0].Text)
	}
}

func TestBuildPromptBlocksKeepsImages(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, err := buildPromptBlocks("hi", []string{imgPath})
	if err != nil {
		t.Fatalf("buildPromptBlocks: %v", err)
	}
	if len(blocks) != 2 || blocks[0].Type != "text" || blocks[1].Type != "image" {
		t.Fatalf("blocks = %+v, want text then image", blocks)
	}
	if blocks[1].MimeType != "image/png" || blocks[1].Data == "" {
		t.Fatalf("image block = %+v", blocks[1])
	}
}

func TestBuildPromptBlocksNonImageOnly(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "trace.jsonl.gz")
	if err := os.WriteFile(archivePath, []byte{0x1f, 0x8b, 0x08, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, err := buildPromptBlocks("", []string{archivePath})
	if err != nil {
		t.Fatalf("buildPromptBlocks: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Type != "text" || !strings.Contains(blocks[0].Text, "[附件 trace.jsonl.gz") {
		t.Fatalf("blocks = %+v", blocks)
	}
}
