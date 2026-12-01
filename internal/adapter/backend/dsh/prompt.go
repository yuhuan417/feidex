package dsh

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"feidex/internal/domain/submission"
	"feidex/internal/dshrpc"
)

// BuildPromptContent encodes Feidex submission text, skills, and local image paths
// into DSH prompt content blocks.
func BuildPromptContent(text string, skills []submission.SubmissionSkill, imagePaths []string) ([]dshrpc.PromptContentPart, error) {
	parts := make([]dshrpc.PromptContentPart, 0, len(imagePaths)+1)
	for _, imgPath := range imagePaths {
		imgPath = strings.TrimSpace(imgPath)
		if imgPath == "" {
			continue
		}
		raw, err := os.ReadFile(imgPath)
		if err != nil {
			return nil, fmt.Errorf("read image %q: %w", imgPath, err)
		}
		if len(raw) == 0 {
			continue
		}
		mediaType := detectImageMediaType(imgPath, raw)
		parts = append(parts, dshrpc.PromptContentPart{
			Type:      "image",
			MediaType: mediaType,
			Data:      base64.StdEncoding.EncodeToString(raw),
			Name:      filepath.Base(imgPath),
		})
	}

	body := buildPromptText(text, skills)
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

func detectImageMediaType(path string, raw []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	detected := http.DetectContentType(raw)
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	return "image/png"
}
