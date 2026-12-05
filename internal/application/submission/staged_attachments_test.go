package submission

import (
	"testing"

	"feidex/internal/domain/conversation"
)

func TestStagedImageAttachmentsPreserveKind(t *testing.T) {
	attachments := StagedImageAttachments([]conversation.SessionStagedImage{
		{Kind: "file", Name: "debug.tar.gz", LocalPath: "/tmp/debug.tar.gz"},
		{Name: "legacy.png", LocalPath: "/tmp/legacy.png"},
		{Kind: "image", Name: "shot.png"},
	})
	if len(attachments) != 2 {
		t.Fatalf("attachments = %d, want 2 (entry without a local path is skipped)", len(attachments))
	}
	if attachments[0].Kind != "file" || attachments[0].Name != "debug.tar.gz" {
		t.Fatalf("first attachment = %+v, want the staged file", attachments[0])
	}
	if attachments[1].Kind != "image" {
		t.Fatalf("legacy entry kind = %q, want image default", attachments[1].Kind)
	}
}
