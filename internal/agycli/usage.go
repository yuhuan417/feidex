// Package agycli wraps the non-ACP command-line surface of the Antigravity
// CLI. The ACP transport in internal/agyrpc owns interactive sessions; this
// package only covers one-shot subcommands that print structured output, such
// as `agy usage`, which reports the account's weekly and five-hour quota.
package agycli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DefaultCommand is the CLI executable used when the configured command is
// empty, matching the ACP runtime default.
const DefaultCommand = "agy"

// Runner executes one CLI invocation. It returns stdout and stderr separately
// so callers can surface a CLI-reported reason instead of a bare exit status.
// Tests inject their own runner; production uses ExecRunner.
type Runner func(ctx context.Context, command string, args ...string) (stdout []byte, stderr []byte, err error)

// Report is one decoded `agy usage --json` result.
type Report struct {
	// Status is the CLI envelope status; "SUCCESS" on success.
	Status string
	// Groups are the account quota buckets grouped by model family, in CLI
	// order. Groups with no valid bucket are dropped.
	Groups []Group
	// FetchedAt is when the CLI output was produced. The CLI does not report
	// it, so it is stamped locally and preserved while the report is cached.
	FetchedAt time.Time
}

// Group is one model family sharing a weekly and a five-hour limit.
type Group struct {
	// Name is the family label, for example "Gemini Models".
	Name string
	// Buckets are the family's quota buckets, in CLI order.
	Buckets []Bucket
}

// Bucket is one quota window within a model family.
type Bucket struct {
	// ID is the CLI stable identifier, for example "gemini-weekly".
	ID string
	// Name is the CLI display label, for example "Weekly Limit Remaining".
	Name string
	// Window is the CLI window discriminator: "weekly" or "5h".
	Window string
	// RemainingFraction is the remaining share of the window, clamped to
	// [0, 1].
	RemainingFraction float64
	// ResetTime is when the window resets. The zero value means the window is
	// not active; the CLI reports a 1970 timestamp for those buckets.
	ResetTime time.Time
}

// ExecRunner runs the CLI with the process environment inherited.
func ExecRunner(ctx context.Context, command string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Usage runs `agy usage --json` and decodes the account quota report.
func Usage(ctx context.Context, command string, run Runner) (Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	command = strings.TrimSpace(command)
	if command == "" {
		command = DefaultCommand
	}
	if run == nil {
		run = ExecRunner
	}
	stdout, stderr, err := run(ctx, command, "usage", "--json")
	if err != nil {
		return Report{}, commandError(ctx, stdout, stderr, err)
	}
	return parseUsage(stdout)
}

type usageEnvelope struct {
	Status  string       `json:"status"`
	Command usageCommand `json:"command"`
}

type usageCommand struct {
	Name string    `json:"name"`
	Data usageData `json:"data"`
}

type usageData struct {
	Groups []usageGroup `json:"groups"`
}

type usageGroup struct {
	Name    string        `json:"name"`
	Buckets []usageBucket `json:"buckets"`
}

type usageBucket struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         *string  `json:"reset_time"`
}

func parseUsage(stdout []byte) (Report, error) {
	var envelope usageEnvelope
	if err := json.Unmarshal(stdout, &envelope); err != nil {
		return Report{}, fmt.Errorf("decode agy usage json: %w", err)
	}
	if status := strings.TrimSpace(envelope.Status); status != "" && !strings.EqualFold(status, "SUCCESS") {
		return Report{}, fmt.Errorf("agy usage reported status %q", status)
	}
	if name := strings.TrimSpace(envelope.Command.Name); name != "" && name != "usage" {
		return Report{}, fmt.Errorf("agy usage returned command %q", name)
	}
	report := Report{Status: strings.TrimSpace(envelope.Status), FetchedAt: time.Now()}
	for _, group := range envelope.Command.Data.Groups {
		decoded := Group{Name: strings.TrimSpace(group.Name)}
		for _, bucket := range group.Buckets {
			if bucket.RemainingFraction == nil {
				continue
			}
			fraction := *bucket.RemainingFraction
			if fraction < 0 {
				fraction = 0
			}
			if fraction > 1 {
				fraction = 1
			}
			decoded.Buckets = append(decoded.Buckets, Bucket{
				ID:                strings.TrimSpace(bucket.ID),
				Name:              strings.TrimSpace(bucket.Name),
				Window:            strings.TrimSpace(bucket.Window),
				RemainingFraction: fraction,
				ResetTime:         parseResetTime(bucket.ResetTime),
			})
		}
		if len(decoded.Buckets) > 0 {
			report.Groups = append(report.Groups, decoded)
		}
	}
	return report, nil
}

// parseResetTime parses the CLI reset timestamp. A missing value, a parse
// failure, or the CLI's 1970 placeholder all mean "no active window".
func parseResetTime(raw *string) time.Time {
	if raw == nil {
		return time.Time{}
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return time.Time{}
	}
	reset, err := time.Parse(time.RFC3339, value)
	if err != nil || reset.Unix() <= 0 {
		return time.Time{}
	}
	return reset
}

func commandError(ctx context.Context, stdout, stderr []byte, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("agy usage: %w", ctxErr)
	}
	detail := firstNonEmpty(strings.TrimSpace(string(stderr)), strings.TrimSpace(string(stdout)))
	if detail == "" {
		return fmt.Errorf("agy usage failed: %w", err)
	}
	return fmt.Errorf("agy usage failed: %w (%s)", err, truncate(detail, 400))
}

func truncate(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return "…" + value[len(value)-limit:]
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
