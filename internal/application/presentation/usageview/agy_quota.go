package usageview

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// DisplayLocation is the timezone used for quota timestamps. Defaults to
// time.Local; callers may override for tests.
var DisplayLocation = time.Local

// AGYQuotaBarWidth is the number of cells in a rendered quota bar.
const AGYQuotaBarWidth = 10

// AGYQuota is the presentation view of one Antigravity account quota snapshot.
type AGYQuota struct {
	// FetchedAt is when the snapshot was produced; zero means unknown.
	FetchedAt time.Time
	// Groups are the quota buckets grouped by model family, in CLI order.
	Groups []AGYQuotaGroup
}

// AGYQuotaGroup is one model family sharing a weekly and a five-hour limit.
type AGYQuotaGroup struct {
	Name    string
	Buckets []AGYQuotaBucket
}

// AGYQuotaBucket is one quota window within a model family.
type AGYQuotaBucket struct {
	ID                string
	Name              string
	Window            string
	RemainingFraction float64
	ResetTime         time.Time
}

// FormatAGYQuotaPercent formats a remaining fraction as a percentage, rounded
// to the nearest whole percent like the CLI does.
func FormatAGYQuotaPercent(fraction float64) string {
	if math.IsNaN(fraction) {
		return "-"
	}
	if fraction <= 0 {
		return "0%"
	}
	if fraction >= 1 {
		return "100%"
	}
	percent := int(math.Round(fraction * 100))
	switch {
	case percent <= 0:
		return "<1%"
	case percent >= 100:
		return "100%"
	default:
		return fmt.Sprintf("%d%%", percent)
	}
}

// FormatAGYQuotaBar renders a fixed-width remaining bar. Any non-zero
// remaining fraction keeps at least one filled cell so a small remainder is
// visible next to its percentage.
func FormatAGYQuotaBar(fraction float64) string {
	if math.IsNaN(fraction) || fraction < 0 {
		fraction = 0
	}
	if fraction > 1 {
		fraction = 1
	}
	filled := int(math.Ceil(fraction * AGYQuotaBarWidth))
	if fraction > 0 && filled < 1 {
		filled = 1
	}
	if fraction <= 0 {
		filled = 0
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", AGYQuotaBarWidth-filled)
}

// FormatAGYQuotaReset formats a bucket reset instant in display-local time.
// Returns "" for the zero value (no active window).
func FormatAGYQuotaReset(reset, now time.Time) string {
	if reset.IsZero() {
		return ""
	}
	reset = reset.In(DisplayLocation)
	now = now.In(DisplayLocation)
	switch {
	case !reset.After(now):
		return "即将重置"
	case sameLocalDay(reset, now):
		return "今天 " + reset.Format("15:04")
	case sameLocalDay(reset, now.AddDate(0, 0, 1)):
		return "明天 " + reset.Format("15:04")
	case reset.Year() == now.Year():
		return reset.Format("01-02 15:04")
	default:
		return reset.Format("2006-01-02 15:04")
	}
}

// FormatAGYQuotaCountdown renders the coarse time left before a reset.
// Returns "" for the zero value or an already-elapsed reset.
func FormatAGYQuotaCountdown(reset, now time.Time) string {
	if reset.IsZero() {
		return ""
	}
	left := reset.Sub(now)
	if left <= 0 {
		return ""
	}
	days := int(left / (24 * time.Hour))
	hours := int((left % (24 * time.Hour)) / time.Hour)
	minutes := int((left % time.Hour) / time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%d 天 %d 小时后", days, hours)
	case hours > 0:
		return fmt.Sprintf("%d 小时 %d 分钟后", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%d 分钟后", minutes)
	default:
		return "不到 1 分钟后"
	}
}

// AGYQuotaWindowLabel maps the CLI window discriminator to a display label.
func AGYQuotaWindowLabel(window, fallback string) string {
	switch strings.TrimSpace(window) {
	case "weekly":
		return "每周"
	case "5h":
		return "5 小时"
	}
	if label := strings.TrimSpace(fallback); label != "" {
		return label
	}
	return "配额"
}

// RenderAGYQuotaBody renders the account quota section for the usage card.
// It always returns a complete section, including the "no data" case.
func RenderAGYQuotaBody(quota AGYQuota, now time.Time) string {
	header := "**账户配额**"
	if quota.FetchedAt.IsZero() {
		header += "（`agy usage`）"
	} else {
		header += "（`agy usage` · 刷新于 " + quota.FetchedAt.In(DisplayLocation).Format("15:04:05") + "）"
	}
	lines := []string{header}
	if len(quota.Groups) == 0 {
		return strings.Join(append(lines, "", "- 暂无可查询的配额数据。"), "\n")
	}
	for _, group := range quota.Groups {
		lines = append(lines, "", "**"+group.Name+"**")
		for _, bucket := range group.Buckets {
			lines = append(lines, "- "+agyQuotaBucketLine(bucket, now))
		}
	}
	return strings.Join(lines, "\n")
}

// RenderAGYQuotaWarning renders a single warning line for a failed refresh.
// The quota section itself is rendered from the last known snapshot, so this
// keeps stale data honest instead of silently presenting it as current.
func RenderAGYQuotaWarning(err error) string {
	if err == nil {
		return ""
	}
	return "（配额刷新失败：" + truncateRunes(strings.TrimSpace(err.Error()), 160) + "）"
}

// AGYQuotaCardColor maps the worst active quota bucket to a card color.
// Buckets without a reset time are inactive and ignored.
func AGYQuotaCardColor(quota AGYQuota) string {
	worst := math.Inf(1)
	for _, group := range quota.Groups {
		for _, bucket := range group.Buckets {
			if bucket.ResetTime.IsZero() {
				continue
			}
			if bucket.RemainingFraction < worst {
				worst = bucket.RemainingFraction
			}
		}
	}
	switch {
	case math.IsInf(worst, 1):
		return "grey"
	case worst <= 0:
		return "red"
	case worst <= 0.10:
		return "orange"
	default:
		return "blue"
	}
}

func agyQuotaBucketLine(bucket AGYQuotaBucket, now time.Time) string {
	label := AGYQuotaWindowLabel(bucket.Window, bucket.Name)
	if bucket.ResetTime.IsZero() {
		return label + ": `-` 无活动窗口"
	}
	line := label + ": `" + FormatAGYQuotaBar(bucket.RemainingFraction) + "` 剩余 `" +
		FormatAGYQuotaPercent(bucket.RemainingFraction) + "`"
	if reset := FormatAGYQuotaReset(bucket.ResetTime, now); reset != "" {
		line += " · 重置 `" + reset + "`"
	}
	if countdown := FormatAGYQuotaCountdown(bucket.ResetTime, now); countdown != "" {
		line += "（" + countdown + "）"
	}
	return line
}

func sameLocalDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if limit <= 0 || len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}
