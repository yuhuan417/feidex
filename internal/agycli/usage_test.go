package agycli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const usageFixture = `{"conversation_id":"","status":"SUCCESS","response":"","duration_seconds":0,"num_turns":0,` +
	`"usage":{"input_tokens":0,"output_tokens":0},"command":{"name":"usage","data":{"description":"Within each group",` +
	`"groups":[{"name":"Gemini Models","description":"Gemini","buckets":[` +
	`{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.019993983209133148,"reset_time":"2026-12-08T08:15:21Z"},` +
	`{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1,"reset_time":"2026-12-04T05:28:26Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
	`{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func TestUsageParsesQuotaGroups(t *testing.T) {
	report, err := Usage(context.Background(), "agy", func(_ context.Context, command string, args ...string) ([]byte, []byte, error) {
		if command != "agy" {
			t.Fatalf("command = %q, want agy", command)
		}
		if len(args) != 2 || args[0] != "usage" || args[1] != "--json" {
			t.Fatalf("args = %v, want [usage --json]", args)
		}
		return []byte(usageFixture), nil, nil
	})
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if report.FetchedAt.IsZero() {
		t.Fatal("FetchedAt should be stamped")
	}
	if len(report.Groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(report.Groups))
	}
	gemini := report.Groups[0]
	if gemini.Name != "Gemini Models" {
		t.Fatalf("group name = %q", gemini.Name)
	}
	if len(gemini.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(gemini.Buckets))
	}
	weekly := gemini.Buckets[0]
	if weekly.Window != "weekly" || weekly.RemainingFraction <= 0.019 || weekly.RemainingFraction >= 0.021 {
		t.Fatalf("weekly bucket = %+v", weekly)
	}
	wantReset := time.Date(2026, 12, 8, 8, 15, 21, 0, time.UTC)
	if !weekly.ResetTime.Equal(wantReset) {
		t.Fatalf("weekly reset = %s, want %s", weekly.ResetTime, wantReset)
	}
	if !gemini.Buckets[1].ResetTime.Equal(time.Date(2026, 12, 4, 5, 28, 26, 0, time.UTC)) {
		t.Fatalf("5h reset = %s", gemini.Buckets[1].ResetTime)
	}
	for _, bucket := range report.Groups[1].Buckets {
		if !bucket.ResetTime.IsZero() {
			t.Fatalf("1970 reset should be dropped, got %s", bucket.ResetTime)
		}
	}
}

func TestUsageClampsAndSkipsInvalidFractions(t *testing.T) {
	fixture := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","buckets":[` +
		`{"id":"a","window":"5h","remaining_fraction":1.7},` +
		`{"id":"b","window":"5h","remaining_fraction":-0.2},` +
		`{"id":"c","window":"5h"}]}]}}}`
	report, err := Usage(context.Background(), "", func(context.Context, string, ...string) ([]byte, []byte, error) {
		return []byte(fixture), nil, nil
	})
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if len(report.Groups) != 1 || len(report.Groups[0].Buckets) != 2 {
		t.Fatalf("groups = %+v, want one group with two valid buckets", report.Groups)
	}
	if got := report.Groups[0].Buckets[0].RemainingFraction; got != 1 {
		t.Fatalf("clamped fraction = %v, want 1", got)
	}
	if got := report.Groups[0].Buckets[1].RemainingFraction; got != 0 {
		t.Fatalf("clamped fraction = %v, want 0", got)
	}
}

func TestUsageReportsCLIFailure(t *testing.T) {
	_, err := Usage(context.Background(), "agy", func(context.Context, string, ...string) ([]byte, []byte, error) {
		return []byte("no account quota for this login"), nil, errors.New("exit status 2")
	})
	if err == nil || !strings.Contains(err.Error(), "no account quota") {
		t.Fatalf("err = %v, want CLI stdout detail", err)
	}
}

func TestUsageReportsStderrDetail(t *testing.T) {
	_, err := Usage(context.Background(), "agy", func(context.Context, string, ...string) ([]byte, []byte, error) {
		return nil, []byte("boom"), errors.New("exit status 1")
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want stderr detail", err)
	}
}

func TestUsageRejectsUnexpectedEnvelope(t *testing.T) {
	cases := map[string]string{
		"bad status":  `{"status":"FAILED","command":{"name":"usage"}}`,
		"bad command": `{"status":"SUCCESS","command":{"name":"models"}}`,
		"bad json":    `not json`,
	}
	for name, stdout := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Usage(context.Background(), "agy", func(context.Context, string, ...string) ([]byte, []byte, error) {
				return []byte(stdout), nil, nil
			})
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestUsageHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Usage(ctx, "agy", func(ctx context.Context, _ string, _ ...string) ([]byte, []byte, error) {
		return nil, nil, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestLiveUsageParsesCLI runs the real `agy usage --json` once. It needs a
// logged-in Antigravity CLI, so it is opt-in:
//
//	FEIDEX_AGY_LIVE_USAGE=1 go test ./internal/agycli/ -run TestLiveUsageParsesCLI -v
func TestLiveUsageParsesCLI(t *testing.T) {
	if os.Getenv("FEIDEX_AGY_LIVE_USAGE") != "1" {
		t.Skip("set FEIDEX_AGY_LIVE_USAGE=1 to run the live agy usage probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := Usage(ctx, "agy", nil)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if len(report.Groups) == 0 {
		t.Fatalf("report has no groups: %+v", report)
	}
	for _, group := range report.Groups {
		if len(group.Buckets) == 0 {
			t.Fatalf("group %q has no buckets", group.Name)
		}
		if group.Buckets[0].Window == "" {
			t.Fatalf("group %q bucket has no window", group.Name)
		}
	}
	t.Logf("groups=%d first=%+v", len(report.Groups), report.Groups[0].Buckets[0])
}
