package agy

import (
	"strings"

	"feidex/internal/domain/submission"
)

// BuildPromptText combines Feidex submission text and explicit AGY skill mentions.
func BuildPromptText(text string, skills []submission.SubmissionSkill) string {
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
	for i, name := range names {
		if i > 0 {
			prefix.WriteString(" ")
		}
		if !strings.HasPrefix(name, "/") {
			prefix.WriteString("/")
		}
		prefix.WriteString(name)
	}
	if text == "" {
		return prefix.String()
	}
	return prefix.String() + "\n\n" + text
}
