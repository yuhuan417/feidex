package routing

import "strings"

// ParseTeamStartCommand detects a multi-mention `/team start|add|remove|role ...`
// command and returns the first non-empty mentioned open_id (the lead / target
// handler). Only that frontend should handle and reply to the message.
func ParseTeamStartCommand(text string, mentionedOpenIDs []string) (leadOpenID string, ok bool) {
	tokens := nonMentionTokens(text)
	if len(tokens) < 2 {
		return "", false
	}
	if tokens[0] != "/team" {
		return "", false
	}
	switch strings.ToLower(tokens[1]) {
	case "start", "add", "remove", "role":
	default:
		return "", false
	}
	first := ""
	count := 0
	for _, id := range mentionedOpenIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if first == "" {
			first = id
		}
		count++
	}
	if count < 2 || first == "" {
		return "", false
	}
	return first, true
}

func nonMentionTokens(text string) []string {
	fields := strings.Fields(strings.TrimSpace(text))
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" || strings.HasPrefix(field, "@") {
			continue
		}
		out = append(out, field)
	}
	return out
}
