package turnitem

import "testing"

func TestBuildLLMRetryDisplayText(t *testing.T) {
	tests := []struct {
		name string
		item map[string]any
		want string
	}{
		{
			name: "normal bounded retry",
			item: map[string]any{
				"type":        "llm_retry",
				"retry":       2,
				"max_retries": 5,
				"mode":        "normal",
				"reason":      "upstream timeout",
			},
			want: "网络/上游重试中（第 2/5 次）：upstream timeout",
		},
		{
			name: "always unbounded retry",
			item: map[string]any{
				"type":   "llm_retry",
				"retry":  3,
				"mode":   "always",
				"reason": "transport error",
			},
			want: "网络/上游重试中（第 3/∞ 次）：transport error",
		},
		{
			name: "reason fallback to failure code",
			item: map[string]any{
				"type":         "llm_retry",
				"retry":        1,
				"max_retries":  5,
				"mode":         "normal",
				"failure_code": "RATE_LIMIT",
			},
			want: "网络/上游重试中（第 1/5 次）：RATE_LIMIT",
		},
		{
			name: "missing reason is explicit",
			item: map[string]any{
				"type":        "llm_retry",
				"retry":       1,
				"max_retries": 5,
				"mode":        "normal",
			},
			want: "网络/上游重试中（第 1/5 次）：后端未提供具体错误信息",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BuildLLMRetryDisplayText(tc.item); got != tc.want {
				t.Fatalf("BuildLLMRetryDisplayText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildTurnItemCardPayloadLLMRetry(t *testing.T) {
	payload, ok := BuildTurnItemCardPayload("retry-1", map[string]any{
		"id":          "retry-1",
		"type":        "llm_retry",
		"retry":       1,
		"max_retries": 5,
		"mode":        "normal",
		"reason":      "upstream timeout",
	}, "")
	if !ok {
		t.Fatal("BuildTurnItemCardPayload(llm_retry) = false")
	}
	if payload.Title != "网络重试" || payload.Color != "orange" {
		t.Fatalf("payload meta = %q/%q, want 网络重试/orange", payload.Title, payload.Color)
	}
	if payload.SummaryText != "网络/上游重试中（第 1/5 次）：upstream timeout" {
		t.Fatalf("payload summary = %q", payload.SummaryText)
	}
	if got := NormalizeTurnItemType("LLMRetry"); got != "llm_retry" {
		t.Fatalf("NormalizeTurnItemType(LLMRetry) = %q", got)
	}
}
