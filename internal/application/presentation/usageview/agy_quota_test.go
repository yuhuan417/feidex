package usageview

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func fixedLocation(t *testing.T) *time.Location {
	t.Helper()
	previous := DisplayLocation
	DisplayLocation = time.FixedZone("CST", 8*60*60)
	t.Cleanup(func() { DisplayLocation = previous })
	return DisplayLocation
}

func TestFormatAGYQuotaPercent(t *testing.T) {
	cases := []struct {
		fraction float64
		want     string
	}{
		{0, "0%"},
		{0.0199, "2%"},
		{0.004, "<1%"},
		{0.5, "50%"},
		{0.999, "100%"},
		{1, "100%"},
		{-0.2, "0%"},
	}
	for _, tc := range cases {
		if got := FormatAGYQuotaPercent(tc.fraction); got != tc.want {
			t.Errorf("FormatAGYQuotaPercent(%v) = %q, want %q", tc.fraction, got, tc.want)
		}
	}
}

func TestFormatAGYQuotaBar(t *testing.T) {
	if got := FormatAGYQuotaBar(0); got != strings.Repeat("░", AGYQuotaBarWidth) {
		t.Fatalf("empty bar = %q", got)
	}
	if got := FormatAGYQuotaBar(1); got != strings.Repeat("█", AGYQuotaBarWidth) {
		t.Fatalf("full bar = %q", got)
	}
	small := FormatAGYQuotaBar(0.02)
	if !strings.HasPrefix(small, "█") || len([]rune(small)) != AGYQuotaBarWidth {
		t.Fatalf("small bar = %q, want one filled cell", small)
	}
	half := FormatAGYQuotaBar(0.5)
	if strings.Count(half, "█") != 5 {
		t.Fatalf("half bar = %q, want 5 filled cells", half)
	}
}

func TestFormatAGYQuotaReset(t *testing.T) {
	loc := fixedLocation(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, loc)
	cases := []struct {
		name  string
		reset time.Time
		want  string
	}{
		{"zero", time.Time{}, ""},
		{"same day", time.Date(2026, 12, 4, 13, 28, 0, 0, loc), "今天 13:28"},
		{"tomorrow", time.Date(2026, 12, 5, 0, 10, 0, 0, loc), "明天 00:10"},
		{"same year", time.Date(2026, 12, 8, 16, 15, 0, 0, loc), "12-08 16:15"},
		{"other year", time.Date(2027, 1, 2, 8, 0, 0, 0, loc), "2027-01-02 08:00"},
		{"elapsed", time.Date(2026, 12, 4, 11, 0, 0, 0, loc), "即将重置"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatAGYQuotaReset(tc.reset, now); got != tc.want {
				t.Fatalf("FormatAGYQuotaReset = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatAGYQuotaCountdown(t *testing.T) {
	loc := fixedLocation(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, loc)
	cases := []struct {
		reset time.Time
		want  string
	}{
		{time.Date(2026, 12, 8, 19, 15, 0, 0, loc), "4 天 7 小时后"},
		{time.Date(2026, 12, 4, 13, 28, 0, 0, loc), "1 小时 28 分钟后"},
		{time.Date(2026, 12, 4, 12, 30, 0, 0, loc), "30 分钟后"},
		{time.Date(2026, 12, 4, 12, 0, 10, 0, loc), "不到 1 分钟后"},
		{time.Date(2026, 12, 4, 11, 0, 0, 0, loc), ""},
		{time.Time{}, ""},
	}
	for _, tc := range cases {
		if got := FormatAGYQuotaCountdown(tc.reset, now); got != tc.want {
			t.Errorf("FormatAGYQuotaCountdown(%s) = %q, want %q", tc.reset, got, tc.want)
		}
	}
}

func TestAGYQuotaWindowLabel(t *testing.T) {
	cases := map[string]string{"weekly": "每周", "5h": "5 小时", "": "配额", "custom": "配额"}
	for window, want := range cases {
		if got := AGYQuotaWindowLabel(window, ""); got != want {
			t.Errorf("AGYQuotaWindowLabel(%q) = %q, want %q", window, got, want)
		}
	}
	if got := AGYQuotaWindowLabel("", "Model Quota"); got != "Model Quota" {
		t.Errorf("fallback label = %q", got)
	}
}

func sampleQuota() AGYQuota {
	loc := DisplayLocation
	return AGYQuota{
		FetchedAt: time.Date(2026, 12, 4, 12, 34, 56, 0, loc),
		Groups: []AGYQuotaGroup{
			{Name: "Gemini Models", Buckets: []AGYQuotaBucket{
				{ID: "gemini-weekly", Window: "weekly", RemainingFraction: 0.02, ResetTime: time.Date(2026, 12, 8, 16, 15, 0, 0, loc)},
				{ID: "gemini-5h", Window: "5h", RemainingFraction: 1, ResetTime: time.Date(2026, 12, 4, 13, 28, 0, 0, loc)},
			}},
			{Name: "Claude and GPT models", Buckets: []AGYQuotaBucket{
				{ID: "3p-weekly", Window: "weekly", RemainingFraction: 1},
				{ID: "3p-5h", Window: "5h", RemainingFraction: 1},
			}},
		},
	}
}

func TestRenderAGYQuotaBody(t *testing.T) {
	loc := fixedLocation(t)
	now := time.Date(2026, 12, 4, 12, 34, 56, 0, loc)
	quota := sampleQuota()
	quota.FetchedAt = now
	body := RenderAGYQuotaBody(quota, now)
	for _, want := range []string{
		"**账户配额**",
		"刷新于 12:34:56",
		"**Gemini Models**",
		"每周: `█░░░░░░░░░` 剩余 `2%` · 重置 `12-08 16:15`（4 天 3 小时后）",
		"5 小时: `██████████` 剩余 `100%` · 重置 `今天 13:28`（53 分钟后）",
		"**Claude and GPT models**",
		"每周: `-` 无活动窗口",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "1970") {
		t.Fatalf("body should not print placeholder timestamps:\n%s", body)
	}
}

func TestRenderAGYQuotaBodyWithoutData(t *testing.T) {
	body := RenderAGYQuotaBody(AGYQuota{}, time.Now())
	if !strings.Contains(body, "暂无可查询的配额数据") {
		t.Fatalf("body = %q", body)
	}
}

func TestRenderAGYQuotaWarning(t *testing.T) {
	if got := RenderAGYQuotaWarning(nil); got != "" {
		t.Fatalf("nil error = %q", got)
	}
	got := RenderAGYQuotaWarning(errors.New("Authentication required"))
	if !strings.Contains(got, "配额刷新失败") || !strings.Contains(got, "Authentication required") {
		t.Fatalf("warning = %q", got)
	}
}

func TestAGYQuotaCardColor(t *testing.T) {
	loc := fixedLocation(t)
	now := time.Now()
	cases := []struct {
		name     string
		fraction float64
		reset    time.Time
		want     string
	}{
		{"empty", 0, time.Time{}, "grey"},
		{"healthy", 0.5, now.Add(time.Hour), "blue"},
		{"low", 0.05, now.Add(time.Hour), "orange"},
		{"exhausted", 0, now.Add(time.Hour), "red"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quota := AGYQuota{}
			if tc.name != "empty" {
				quota.Groups = []AGYQuotaGroup{{Name: "G", Buckets: []AGYQuotaBucket{{
					Window: "5h", RemainingFraction: tc.fraction, ResetTime: tc.reset,
				}}}}
			}
			if got := AGYQuotaCardColor(quota); got != tc.want {
				t.Fatalf("color = %q, want %q", got, tc.want)
			}
		})
	}
	_ = loc
}
