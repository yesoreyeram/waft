package resilience

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/testkit"
)

// Every way Retry stops because of the context must report the context's
// error, and keep the last attempt's error, in the chain.
func TestRetryContextStopsReportContextError(t *testing.T) {
	hinted := WithRetryAfter(errUnavailable, 90*time.Minute)
	tests := []struct {
		name     string
		timeout  time.Duration // of the caller's context; 0: cancellable only
		during   func(fc *testkit.FakeClock, cancel context.CancelFunc)
		fnErr    error
		wantCtx  error
		wantLast error
	}{
		{
			// The next wait (at least the 90m hint) would reach the 1h
			// deadline: Retry gives up early, before ctx is done.
			name: "next delay reaches the deadline", timeout: time.Hour,
			fnErr: hinted, wantCtx: context.DeadlineExceeded, wantLast: errUnavailable,
		},
		{
			// The clock passes the deadline during the attempt; the
			// context's own timer has not fired yet.
			name: "deadline passed during the attempt", timeout: time.Hour,
			during: func(fc *testkit.FakeClock, _ context.CancelFunc) { fc.Advance(2 * time.Hour) },
			fnErr:  errUnavailable, wantCtx: context.DeadlineExceeded, wantLast: errUnavailable,
		},
		{
			name:   "canceled during the attempt, retryable error",
			during: func(_ *testkit.FakeClock, cancel context.CancelFunc) { cancel() },
			fnErr:  errUnavailable, wantCtx: context.Canceled, wantLast: errUnavailable,
		},
		{
			name:   "canceled during the attempt, non-retryable error",
			during: func(_ *testkit.FakeClock, cancel context.CancelFunc) { cancel() },
			fnErr:  errInvalid, wantCtx: context.Canceled, wantLast: errInvalid,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := testkit.NewFakeClock(time.Now())
			p, _ := newTestPolicy(t, RetryConfig{Clock: fc, MaxAttempts: 5, MaxRetryAfter: 2 * time.Hour})
			ctx, cancel := context.WithCancel(context.Background())
			if tt.timeout > 0 {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), tt.timeout)
			}
			defer cancel()
			calls := 0
			err := Retry(ctx, p, func(context.Context) error {
				calls++
				if tt.during != nil {
					tt.during(fc, cancel)
				}
				return tt.fnErr
			})
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
			if !errors.Is(err, tt.wantCtx) || !errors.Is(err, tt.wantLast) {
				t.Fatalf("Retry = %v; want both %v and %v in the chain", err, tt.wantCtx, tt.wantLast)
			}
		})
	}
}

// The deadline passes while Retry waits between attempts: the testkit
// FakeClock blocks the wait until the context's real deadline fires.
func TestRetryDeadlineDuringWaitReportsDeadline(t *testing.T) {
	fc := testkit.NewFakeClock(time.Now())
	p, _ := newTestPolicy(t, RetryConfig{Clock: fc, MaxAttempts: 5, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	calls := 0
	err := Retry(ctx, p, func(context.Context) error {
		calls++
		return errUnavailable
	})
	if calls != 1 || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) || !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("Retry = %v, calls %d", err, calls)
	}
}
