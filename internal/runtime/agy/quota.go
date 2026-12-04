package agyruntime

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"feidex/internal/agycli"
	appruntime "feidex/internal/runtime"
)

// Quota lookups shell out to `agy usage --json`, which costs one network round
// trip per invocation (several seconds in practice). The runtime therefore
// caches the snapshot per frontend runtime and serves it to every caller in the
// window, so card renders and repeated command calls do not each pay for a
// subprocess.
const (
	// defaultAGYQuotaTTL is how long a successful snapshot is served from cache.
	defaultAGYQuotaTTL = time.Minute
	// defaultAGYQuotaErrorTTL is the retry delay after a failed query.
	defaultAGYQuotaErrorTTL = 30 * time.Second
	// defaultAGYQuotaTimeout bounds one `agy usage --json` invocation.
	defaultAGYQuotaTimeout = 20 * time.Second
)

// quotaCall is one in-flight lookup shared by every concurrent caller.
type quotaCall struct {
	done   chan struct{}
	report appruntime.AGYQuota
	err    error
}

// quotaState holds the cached quota snapshot plus the in-flight lookup. The
// durations are service fields, not package globals, so tests can shorten them
// without racing background refreshes.
type quotaState struct {
	mu      sync.Mutex
	report  *agycli.Report
	goodAt  time.Time
	lastErr error
	errAt   time.Time
	call    *quotaCall
	ttl     time.Duration
	errTTL  time.Duration
}

// snapshotLocked returns the value to serve and whether it is still valid.
// A fresh success wins; otherwise a recent failure is reported together with
// the last known snapshot so callers can render stale data honestly.
func (q *quotaState) snapshotLocked(now time.Time) (appruntime.AGYQuota, error, bool) {
	if q.report != nil && now.Sub(q.goodAt) < q.ttl {
		return *q.report, nil, true
	}
	if q.lastErr != nil && now.Sub(q.errAt) < q.errTTL {
		if q.report != nil {
			return *q.report, q.lastErr, true
		}
		return appruntime.AGYQuota{}, q.lastErr, true
	}
	return appruntime.AGYQuota{}, nil, false
}

func (q *quotaState) storeLocked(report appruntime.AGYQuota, err error, now time.Time) {
	if err == nil {
		q.report = &report
		q.goodAt = now
		q.lastErr = nil
		q.errAt = time.Time{}
		return
	}
	q.lastErr = err
	q.errAt = now
}

// Quota returns the account quota snapshot, refreshing it when the cache is
// stale. Concurrent callers share one lookup instead of spawning one CLI
// process each, and a snapshot past half its TTL triggers one background
// refresh so the next render is warm.
func (s *Service) Quota(ctx context.Context) (appruntime.AGYQuota, error) {
	if ctx == nil {
		ctx = s.baseCtx()
	}
	q := &s.quota

	q.mu.Lock()
	now := time.Now()
	if report, err, ok := q.snapshotLocked(now); ok {
		refreshAhead := err == nil && q.call == nil && now.Sub(q.goodAt) >= q.ttl/2
		q.mu.Unlock()
		if refreshAhead {
			s.refreshQuotaAsync()
		}
		return report, err
	}
	q.mu.Unlock()
	return s.refreshQuota(ctx)
}

// refreshQuota runs (or joins) the actual CLI lookup. Callers that share an
// in-flight lookup receive its result instead of spawning another process.
func (s *Service) refreshQuota(ctx context.Context) (appruntime.AGYQuota, error) {
	q := &s.quota

	q.mu.Lock()
	if call := q.call; call != nil {
		q.mu.Unlock()
		select {
		case <-call.done:
			return call.report, call.err
		case <-ctx.Done():
			return appruntime.AGYQuota{}, ctx.Err()
		}
	}
	call := &quotaCall{done: make(chan struct{})}
	q.call = call
	q.mu.Unlock()

	report, err := s.fetchQuota(ctx, s.command())

	q.mu.Lock()
	q.storeLocked(report, err, time.Now())
	if err != nil && q.report != nil {
		// Prefer the last known snapshot over an empty report so the caller
		// can keep showing quota together with the refresh warning.
		report = *q.report
	}
	q.call = nil
	q.mu.Unlock()

	if err != nil {
		slog.Warn("agy quota query failed", "error", err)
	}
	call.report = report
	call.err = err
	close(call.done)
	return report, err
}

func (s *Service) refreshQuotaAsync() {
	s.runAsync(func() {
		ctx, cancel := context.WithTimeout(s.baseCtx(), s.quotaTimeout)
		defer cancel()
		if _, err := s.refreshQuota(ctx); err != nil {
			slog.Debug("agy quota refresh failed", "error", err)
		}
	})
}

func (s *Service) command() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Command
}

func (s *Service) fetchQuota(ctx context.Context, command string) (appruntime.AGYQuota, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, s.quotaTimeout)
	defer cancel()
	return agycli.Usage(fetchCtx, command, s.deps.QuotaRunner)
}
