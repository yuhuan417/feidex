package turnitem

import (
	"fmt"
	"strconv"
	"strings"
)

// BuildLLMRetryDisplayText renders the user-facing retry progress line shared
// by the progress working card and verbose item cards.
func BuildLLMRetryDisplayText(item map[string]any) string {
	retry, _ := IntValue(item["retry"])
	maxRetries, hasMax := IntValue(item["max_retries"])
	mode := strings.ToLower(strings.TrimSpace(StringValue(item["mode"])))
	maximum := "∞"
	if mode != "always" && hasMax && maxRetries > 0 {
		maximum = strconv.Itoa(maxRetries)
	}
	text := fmt.Sprintf("网络/上游重试中（第 %d/%s 次）", retry, maximum)
	reason := SingleLineText(StringValue(item["reason"]))
	if reason == "" {
		reason = SingleLineText(FirstNonEmpty(
			StringValue(item["failure_code"]),
			formatRetryHTTPStatus(item["http_status"]),
		))
	}
	if reason == "" {
		reason = "后端未提供具体错误信息"
	}
	return text + "：" + Truncate(reason, 200)
}

func formatRetryHTTPStatus(value any) string {
	status, ok := IntValue(value)
	if !ok || status <= 0 {
		return ""
	}
	return "HTTP " + strconv.Itoa(status)
}
