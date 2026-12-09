package resilience

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Copilot's scenario: fn panics a minute after admission. The cool-down
// must start when fn panicked, not when it was admitted, so a probe 10s
// later is rejected.
func TestBreakerFnPanicOpensAtCompletionTime(t *testing.T) {
	fc := newFakeClock()
	b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: 30 * time.Second, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	pv := catch(func() {
		_ = b.Execute(context.Background(), func(context.Context) error {
			fc.Advance(time.Minute)
			panic(hookPanic)
		})
	})
	if pv != hookPanic || b.State() != StateOpen {
		t.Fatalf("panic %v, state %v", pv, b.State())
	}
	fc.Advance(10 * time.Second)
	err = b.Execute(context.Background(), func(context.Context) error { return nil })
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("probe 10s after the panic: %v, want rejected", err)
	}
	if d, _ := RetryAfterOf(err); d != 20*time.Second {
		t.Errorf("hint %v, want 20s", d)
	}
}

// When fn panics and the Clock panics too at completion, fn's panic
// propagates, the breaker opens at the newest time it knows, and it stays
// usable.
func TestBreakerFnPanicAndClockPanic(t *testing.T) {
	c := &panicClock{inner: newFakeClock()}
	b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: 30 * time.Second, Clock: c})
	if err != nil {
		t.Fatal(err)
	}
	pv := catch(func() {
		_ = b.Execute(context.Background(), func(context.Context) error {
			c.inner.Advance(time.Minute)
			c.arm(1) // the next clock read, at completion, panics
			panic(hookPanic)
		})
	})
	c.disarm()
	if pv != hookPanic {
		t.Fatalf("panic %v, want fn's", pv)
	}
	within(t, "State", func() {
		if s := b.State(); s != StateOpen {
			t.Errorf("state %v", s)
		}
	})
	// The newest known time was the admission, a minute ago: the
	// cool-down has passed and a probe closes the breaker.
	within(t, "Execute", func() {
		if err := b.Execute(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Errorf("probe: %v", err)
		}
	})
	if s := b.State(); s != StateClosed {
		t.Errorf("state %v, want closed", s)
	}
}

// A stale sample must be counted, not overwrite a newer bucket that shares
// its ring slot.
func TestWindowStaleSampleKeepsNewerBucket(t *testing.T) {
	epoch := time.Unix(0, 0)
	w := newWindow(epoch, 4*time.Second, 4) // 1s buckets
	for range 3 {
		w.add(epoch.Add(5*time.Second), true) // bucket 5, slot 1
	}
	w.add(epoch.Add(1*time.Second), false) // stale: bucket 1, also slot 1
	total, failed := w.counts(epoch.Add(5 * time.Second))
	if total != 4 || failed != 3 {
		t.Fatalf("counts = %d, %d; want 4, 3 (no sample lost)", total, failed)
	}
}

// A breaker whose Clock goes backwards must not reopen an expired
// cool-down window: the open time is clamped to the newest time used.
func TestBreakerClockBackwards(t *testing.T) {
	fc := newFakeClock()
	b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: 30 * time.Second, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	fc.Advance(time.Hour)
	_ = b.Execute(context.Background(), func(context.Context) error { return nil }) // the breaker sees +1h
	fc.Advance(-time.Hour)                                                          // the clock jumps back
	_ = b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
	if b.State() != StateOpen {
		t.Fatal("not open")
	}
	// Opened at +1h (the newest time), not at +0: still open at +1h+10s.
	fc.Advance(time.Hour + 10*time.Second)
	if err := b.Execute(context.Background(), func(context.Context) error { return nil }); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("Execute = %v, want rejected", err)
	}
}

// A limiter whose Clock goes backwards must not credit elapsed time twice.
func TestKeyedLimiterClockBackwards(t *testing.T) {
	l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 1, Burst: 2})
	fc.Advance(10 * time.Second)
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	fc.Advance(-10 * time.Second) // the clock jumps back
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	fc.Advance(10 * time.Second) // back where it was: no time has passed
	if err := l.Allow("k"); err == nil {
		t.Fatal("third token in no time: elapsed time credited twice")
	}
}
