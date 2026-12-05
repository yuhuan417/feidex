package dsh

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"feidex/internal/domain/submission"
	"feidex/internal/dshrpc"
	"feidex/internal/filetype"
)

// BuildPromptContent encodes Feidex submission text, skills, and local
// attachment paths into DSH prompt content blocks. Only real raster images
// become image blocks; any other file is referenced by path so the agent can
// read it from the workspace instead of the attachment pipeline rejecting it.
func BuildPromptContent(text string, skills []submission.SubmissionSkill, imagePaths []string) ([]dshrpc.PromptContentPart, error) {
	parts := make([]dshrpc.PromptContentPart, 0, len(imagePaths)+1)
	body := buildPromptText(text, skills)
	var references []string
	for _, imgPath := range imagePaths {
		imgPath = strings.TrimSpace(imgPath)
		if imgPath == "" {
			continue
		}
		raw, err := os.ReadFile(imgPath)
		if err != nil {
			return nil, fmt.Errorf("read attachment %q: %w", imgPath, err)
		}
		if len(raw) == 0 {
			continue
		}
		mediaType, ok := filetype.ImageMediaType(raw)
		if !ok {
			// DSH decodes image bytes on admission; forwarding a non-image
			// file fails the whole turn with session/attachment-invalid.
			references = append(references, fmt.Sprintf("[附件 %s: %s]", filepath.Base(imgPath), imgPath))
			continue
		}
		parts = append(parts, dshrpc.PromptContentPart{
			Type:      "image",
			MediaType: mediaType,
			Data:      base64.StdEncoding.EncodeToString(raw),
			Name:      filepath.Base(imgPath),
		})
	}
	if len(references) > 0 {
		if body != "" {
			references = append(references, body)
		}
		body = strings.Join(references, "\n")
	}
	if body != "" {
		parts = append(parts, dshrpc.PromptContentPart{
			Type: "text",
			Text: body,
		})
	}
	return parts, nil
}

func buildPromptText(text string, skills []submission.SubmissionSkill) string {
	text = strings.TrimSpace(text)
	if len(skills) == 0 {
		return text
	}
	var names []string
	seen := map[string]struct{}{}
	for _, s := range skills {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	if len(names) == 0 {
		return text
	}
	var prefix strings.Builder
	prefix.WriteString("Use the following DSH skill(s) for this task: ")
	for i, name := range names {
		if i > 0 {
			prefix.WriteString(", ")
		}
		prefix.WriteString("/")
		prefix.WriteString(name)
	}
	if text == "" {
		return prefix.String()
	}
	return prefix.String() + "\n\n" + text
}
