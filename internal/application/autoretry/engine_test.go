package autoretry

import (
	"errors"
	domainbackend "feidex/internal/domain/backend"
	"feidex/internal/domain/conversation"
	"strings"
	"testing"
	"time"
)

type delayedTask struct{ stopped bool }

func (t *delayedTask) Stop() bool { t.stopped = true; return true }

func TestDisablePersistsBeforeCancelingRetries(t *testing.T) {
	for _, failSave := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved", true: "save_failed"}[failSave], func(t *testing.T) {
			task := &delayedTask{}
			tracker := NewTracker(func(time.Duration, func()) DelayedTask { return task })
			tracker.States["session"] = &RetryState{SessionKey: "session", Timer: task}
			cause := errors.New("cannot save settings")
			engine := NewEngine(Dependencies{Tracker: tracker, SaveEnabled: func(enabled bool) error {
				if enabled {
					t.Fatal("expected disabled setting")
				}
				if task.stopped || tracker.States["session"] == nil {
					t.Fatal("retry canceled before persistence")
				}
				if failSave {
					return cause
				}
				return nil
			}})
			err := engine.UpdateAutoRetryEnabled(false)
			if failSave {
				if !errors.Is(err, cause) || task.stopped || !engine.HasPendingAutoRetry("session") {
					t.Fatalf("failed save changed retry: err=%v stopped=%v", err, task.stopped)
				}
			} else if err != nil || !task.stopped || engine.HasBlockingAutoRetry("") {
				t.Fatalf("saved disable did not clear retry: err=%v stopped=%v", err, task.stopped)
			}
		})
	}
}

func TestEnablePreservesExistingRetry(t *testing.T) {
	task := &delayedTask{}
	tracker := NewTracker(func(time.Duration, func()) DelayedTask { return task })
	tracker.States["session"] = &RetryState{SessionKey: "session", Timer: task}
	engine := NewEngine(Dependencies{Tracker: tracker, SaveEnabled: func(enabled bool) error {
		if !enabled {
			t.Fatal("expected enabled setting")
		}
		return nil
	}})
	if err := engine.UpdateAutoRetryEnabled(true); err != nil {
		t.Fatal(err)
	}
	if task.stopped || !engine.HasPendingAutoRetry("session") {
		t.Fatal("enabling reset existing retry")
	}
}

func TestRetrySchedulingUsesInjectedRuntime(t *testing.T) {
	task := &delayedTask{}
	called := false
	tracker := NewTracker(func(delay time.Duration, fn func()) DelayedTask {
		if delay != 2*time.Second {
			t.Fatalf("delay = %v", delay)
		}
		fn()
		return task
	})
	engine := NewEngine(Dependencies{Tracker: tracker})
	if got := engine.ScheduleDelayedTask(2*time.Second, func() { called = true }); got != task || !called {
		t.Fatal("runtime scheduler was not used")
	}
}

type recordingPresenter struct {
	phase  string
	notice string
	state  RetryState
}

func (p *recordingPresenter) RetryStatus(state RetryState, phase, notice string) string {
	p.state = state
	p.phase = phase
	p.notice = notice
	return "msg-status-1"
}

func TestAGYAuthAndQuotaErrorsSkipAutoRetryAndStopExistingLoop(t *testing.T) {
	sess := &conversation.Session{
		Key:            "s1",
		ActiveThreadID: "agy-sess-1",
		Status:         conversation.SessionStatusIdle.String(),
	}

	nonRetryableErrors := []struct {
		name      string
		errText   string
		wantMatch string
	}{
		{"acp auth error code", "agy acp rpc error (-32000): Authentication required", "未登录"},
		{"unauthenticated", "rpc error: code = Unauthenticated desc = token expired", "未登录"},
		{"gemini api key unset", "GEMINI_API_KEY is not set", "未登录"},
		{"resource exhausted", "agy acp rpc error (-32603): RESOURCE_EXHAUSTED", "配额已用完"},
		{"capacity exhausted", "You have exhausted your capacity on this model. Your quota will reset after 4h", "配额已用完"},
		{"quota exceeded", "Upstream error: quota exceeded for model", "配额已用完"},
		{"insufficient quota in rpc data", `agy acp rpc error (-32603): internal ({"reason":"QUOTA_EXHAUSTED"})`, "配额已用完"},
	}

	for _, tc := range nonRetryableErrors {
		t.Run(tc.name, func(t *testing.T) {
			scheduled := false
			tracker := NewTracker(func(time.Duration, func()) DelayedTask {
				scheduled = true
				return &delayedTask{}
			})
			presenter := &recordingPresenter{}
			engine := NewEngine(Dependencies{
				Backend:   func() string { return domainbackend.BackendAGY },
				Tracker:   tracker,
				Enabled:   func() bool { return true },
				Presenter: presenter,
			})

			// 1. Fresh failure must NOT schedule auto-retry.
			if got := engine.ObserveAutoRetryTerminal("s1", "agy-sess-1", "failed", sess, nil, "", tc.errText); got {
				t.Fatalf("ObserveAutoRetryTerminal(%q) = true, want false", tc.errText)
			}
			if scheduled || engine.HasPendingAutoRetry("s1") || engine.HasBlockingAutoRetry("s1") {
				t.Fatalf("expected no retry scheduled for %q", tc.errText)
			}

			// 2. An already-running retry loop hitting auth/quota must stop cleanly.
			existingTask := &delayedTask{}
			tracker.States["s1"] = &RetryState{SessionKey: "s1", ThreadID: "agy-sess-1", RetryCount: 1, Timer: existingTask}
			if got := engine.ObserveAutoRetryTerminal("s1", "agy-sess-1", "failed", sess, nil, "", tc.errText); got {
				t.Fatalf("ObserveAutoRetryTerminal(existing, %q) = true, want false", tc.errText)
			}
			if !existingTask.stopped || engine.HasBlockingAutoRetry("s1") {
				t.Fatalf("expected existing retry loop cleared for %q", tc.errText)
			}
			if presenter.phase != "stopped" || !strings.Contains(presenter.notice, tc.wantMatch) {
				t.Fatalf("presenter got phase=%q notice=%q, want stopped containing %q", presenter.phase, presenter.notice, tc.wantMatch)
			}
		})
	}

	// Transient AGY errors must still schedule auto-retry.
	t.Run("transient agy error retries", func(t *testing.T) {
		tracker := NewTracker(func(time.Duration, func()) DelayedTask { return &delayedTask{} })
		engine := NewEngine(Dependencies{
			Backend: func() string { return domainbackend.BackendAGY },
			Tracker: tracker,
			Enabled: func() bool { return true },
		})
		if got := engine.ObserveAutoRetryTerminal("s1", "agy-sess-1", "failed", sess, nil, "", "agy acp rpc error (-32603): upstream connection reset"); !got {
			t.Fatal("expected transient AGY error to schedule auto-retry")
		}
		if !engine.HasPendingAutoRetry("s1") {
			t.Fatal("expected pending auto-retry for transient AGY error")
		}
	})
}
