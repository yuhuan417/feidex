package agyruntime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"feidex/internal/agycli"
	"feidex/internal/config"
)

const quotaFixture = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.02,"reset_time":"2026-12-08T08:15:21Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func newQuotaTestService(run agycli.Runner) *Service {
	return NewService(Deps{Cfg: config.AGYConfig{Command: "agy"}, QuotaRunner: run})
}

func TestQuotaCachesSnapshot(t *testing.T) {
	var calls atomic.Int32
	service := newQuotaTestService(func(context.Context, string, ...string) ([]byte, []byte, error) {
		calls.Add(1)
		return []byte(quotaFixture), nil, nil
	})

	first, err := service.Quota(context.Background())
	if err != nil {
		t.Fatalf("Quota: %v", err)
	}
	if len(first.Groups) != 2 || first.FetchedAt.IsZero() {
		t.Fatalf("report = %+v", first)
	}
	second, err := service.Quota(context.Background())
	if err != nil {
		t.Fatalf("Quota cached: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("runner calls = %d, want 1", calls.Load())
	}
	if !second.FetchedAt.Equal(first.FetchedAt) {
		t.Fatalf("cached FetchedAt = %s, want %s", second.FetchedAt, first.FetchedAt)
	}
}

func TestQuotaRefreshesAfterTTL(t *testing.T) {
	var calls atomic.Int32
	service := newQuotaTestService(func(context.Context, string, ...string) ([]byte, []byte, error) {
		calls.Add(1)
		return []byte(quotaFixture), nil, nil
	})
	service.quota.ttl = 0
	for i := 0; i < 2; i++ {
		if _, err := service.Quota(context.Background()); err != nil {
			t.Fatalf("Quota %d: %v", i, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("runner calls = %d, want 2", calls.Load())
	}
}

func TestQuotaSharesInFlightLookup(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	service := newQuotaTestService(func(context.Context, string, ...string) ([]byte, []byte, error) {
		calls.Add(1)
		<-release
		return []byte(quotaFixture), nil, nil
	})

	const goroutines = 8
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := service.Quota(context.Background()); err != nil {
				errs <- err
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Quota: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("runner calls = %d, want 1 shared lookup", calls.Load())
	}
}

func TestQuotaCachesErrorAndKeepsLastSnapshot(t *testing.T) {
	var calls atomic.Int32
	failing := false
	service := newQuotaTestService(func(context.Context, string, ...string) ([]byte, []byte, error) {
		calls.Add(1)
		if failing {
			return nil, []byte("Authentication required"), errors.New("exit status 2")
		}
		return []byte(quotaFixture), nil, nil
	})
	service.quota.ttl = 0

	if _, err := service.Quota(context.Background()); err != nil {
		t.Fatalf("Quota: %v", err)
	}
	failing = true
	report, err := service.Quota(context.Background())
	if err == nil {
		t.Fatal("expected refresh error")
	}
	if len(report.Groups) != 2 {
		t.Fatalf("stale report should be preserved, got %+v", report)
	}
	// The failure is cached, so the next call does not spawn another process.
	if _, err := service.Quota(context.Background()); err == nil {
		t.Fatal("expected cached error")
	}
	if calls.Load() != 2 {
		t.Fatalf("runner calls = %d, want 2", calls.Load())
	}
}

func TestQuotaRespectsCallerDeadline(t *testing.T) {
	service := newQuotaTestService(func(ctx context.Context, _ string, _ ...string) ([]byte, []byte, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	service.quotaTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := service.Quota(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestQuotaRefreshesAheadInBackground(t *testing.T) {
	var calls atomic.Int32
	service := newQuotaTestService(func(context.Context, string, ...string) ([]byte, []byte, error) {
		calls.Add(1)
		return []byte(quotaFixture), nil, nil
	})
	if _, err := service.Quota(context.Background()); err != nil {
		t.Fatalf("Quota: %v", err)
	}
	// Age the snapshot past half its TTL: it is still served, but the next
	// render would pay the CLI round trip unless a refresh runs now.
	service.quota.mu.Lock()
	service.quota.goodAt = time.Now().Add(-service.quota.ttl/2 - time.Second)
	service.quota.mu.Unlock()
	if _, err := service.Quota(context.Background()); err != nil {
		t.Fatalf("Quota cached: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("runner calls = %d, want a background refresh", calls.Load())
	}
}
