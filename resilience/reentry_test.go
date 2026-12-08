package resilience

import (
	"context"
	"errors"
	"testing"
	"time"
)

// reentrantCtx is a Context whose methods call back into a component
// (onCall), as a Context that logs or reports the component's state might.
// If any of its methods ran under one of the component's locks, the call
// back would deadlock.
type reentrantCtx struct {
	context.Context
	method string // the method that calls back: Done, Deadline, Err or Value
	onCall func()
}

func (c *reentrantCtx) call(m string) {
	if c.method == m {
		c.onCall()
	}
}

func (c *reentrantCtx) Done() <-chan struct{} {
	c.call("Done")
	return c.Context.Done()
}

func (c *reentrantCtx) Deadline() (time.Time, bool) {
	c.call("Deadline")
	return c.Context.Deadline()
}

func (c *reentrantCtx) Err() error {
	c.call("Err")
	return c.Context.Err()
}

func (c *reentrantCtx) Value(key any) any {
	c.call("Value")
	return c.Context.Value(key)
}

// reentrantClock is a Clock whose Now calls back into a component.
type reentrantClock struct {
	*fakeClock
	onCall func()
}

func (c *reentrantClock) Now() time.Time {
	if c.onCall != nil {
		c.onCall()
	}
	return c.fakeClock.Now()
}

var ctxMethods = []string{"Done", "Deadline", "Err", "Value"}

// noDeadlock runs op and fails the test if it does not return within a
// few seconds: it deadlocked.
func noDeadlock(t *testing.T, op func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		op()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: caller code ran under the component's lock")
	}
}

// withDeadline returns a context with a deadline far ahead, so that every
// deadline check runs.
func withDeadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	t.Cleanup(cancel)
	return ctx
}

func TestBudgetNoCallerCodeUnderLock(t *testing.T) {
	for _, m := range ctxMethods {
		t.Run("ctx."+m, func(t *testing.T) {
			budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
			if err != nil {
				t.Fatal(err)
			}
			p, _ := newTestPolicy(t, RetryConfig{Budget: budget, MaxAttempts: 3})
			ctx := &reentrantCtx{Context: withDeadline(t), method: m, onCall: func() { budget.Available() }}
			noDeadlock(t, func() {
				calls := 0
				_ = Retry(ctx, p, func(context.Context) error {
					if calls++; calls < 3 {
						return errUnavailable
					}
					return nil
				})
			})
		})
	}
	t.Run("Clock", func(t *testing.T) {
		budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1, MinPerSecond: 1, Clock: newFakeClock()})
		if err != nil {
			t.Fatal(err)
		}
		c := &reentrantClock{fakeClock: newFakeClock(), onCall: func() { budget.Available() }}
		budget.clock = c
		p, _ := newTestPolicy(t, RetryConfig{Budget: budget, Clock: c, MaxAttempts: 3})
		noDeadlock(t, func() { _ = Retry(withDeadline(t), p, func(context.Context) error { return errUnavailable }) })
	})
}

func TestLimiterNoCallerCodeUnderLock(t *testing.T) {
	newLimiter := func(t *testing.T, c Clock) *KeyedLimiter {
		l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Burst: 1, MaxWait: time.Minute, Clock: c})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, m := range ctxMethods {
		t.Run("ctx."+m, func(t *testing.T) {
			l := newLimiter(t, newFakeClock())
			ctx := &reentrantCtx{Context: withDeadline(t), method: m, onCall: func() { l.Len() }}
			noDeadlock(t, func() {
				_ = l.Wait(ctx, "k") // granted at once
				_ = l.Wait(ctx, "k") // waits for the next token
			})
		})
	}
	t.Run("Clock", func(t *testing.T) {
		c := &reentrantClock{fakeClock: newFakeClock()}
		l := newLimiter(t, c)
		c.onCall = func() { l.Len() }
		noDeadlock(t, func() {
			_ = l.Allow("k")
			_ = l.Wait(withDeadline(t), "k")
			_ = l.Wait(context.Background(), "k")
		})
	})
}

func TestBreakerNoCallerCodeUnderLock(t *testing.T) {
	newBreaker := func(t *testing.T, c Clock) *CircuitBreaker {
		b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 2, FailureRatio: 0.5, Clock: c})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, m := range ctxMethods {
		t.Run("ctx."+m, func(t *testing.T) {
			b := newBreaker(t, newFakeClock())
			ctx := &reentrantCtx{Context: withDeadline(t), method: m, onCall: func() { b.State() }}
			noDeadlock(t, func() {
				_ = b.Execute(ctx, func(context.Context) error { return nil })
				_ = b.Execute(ctx, func(context.Context) error { return errUnavailable })
			})
		})
	}
	t.Run("Clock", func(t *testing.T) {
		c := &reentrantClock{fakeClock: newFakeClock()}
		b := newBreaker(t, c)
		c.onCall = func() { b.State() }
		noDeadlock(t, func() {
			_ = b.Execute(withDeadline(t), func(context.Context) error { return nil })
			_ = b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
		})
	})
}

// cancelOnDeadline is a Context that cancels itself on the nth call of
// its Deadline method.
type cancelOnDeadline struct {
	context.Context
	cancel context.CancelFunc
	n      int
	calls  int
}

func (c *cancelOnDeadline) Deadline() (time.Time, bool) {
	if c.calls++; c.calls == c.n {
		c.cancel()
	}
	return c.Context.Deadline()
}

// A Deadline call that cancels ctx, at whatever point Wait makes it, must
// give the context error, never a rate-limit rejection for a call whose
// ctx was already done when the limiter decided.
func TestLimiterDeadlineCallCancelsGivesContextError(t *testing.T) {
	for n := 1; n <= 4; n++ {
		c := newFakeClock()
		// MaxWait 1ns: once the token is taken, a Wait is refused at once.
		l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Burst: 1, MaxWait: time.Nanosecond, Clock: c})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Allow("k"); err != nil {
			t.Fatal(err)
		}
		base, cancel := context.WithTimeout(context.Background(), time.Hour)
		ctx := &cancelOnDeadline{Context: base, cancel: cancel, n: n}
		err = l.Wait(ctx, "k")
		ended := ctx.Err() != nil
		cancel()
		switch {
		case ended && !errors.Is(err, context.Canceled):
			t.Errorf("cancel at Deadline call %d: Wait = %v, want context.Canceled", n, err)
		case ended && errors.Is(err, ErrRateLimited):
			t.Errorf("cancel at Deadline call %d: Wait = %v, a rejection for a canceled call", n, err)
		case !ended && !errors.Is(err, ErrRateLimited):
			t.Errorf("no cancel (Deadline called %d times): Wait = %v, want a rejection", ctx.calls, err)
		}
	}
}

// When every freshness round of a wait's settlement is overtaken, Wait
// fails closed, and the token is given back like any other cancelled
// wait: the retry-after hint is the bucket's delay after that, not zero.
// Rate 1, Burst 1: the burst token is taken at t0, then reservations are
// due at +1s (A) and +2s (B). Settling A at +1s refunds nothing (B's
// reservation depends on it), so a new caller waits 2s.
func TestLimiterFailClosedSettleHintIsBucketDelay(t *testing.T) {
	fc := newFakeClock()
	c := &reentrantClock{fakeClock: fc}
	l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Burst: 1, MaxWait: time.Minute, Clock: c})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	ctx := withDeadline(t)
	v := viewOf(ctx)
	decA, dA, resA, _ := l.startWait(v, "k")
	decB, dB, _, _ := l.startWait(v, "k")
	if decA != waitReserved || dA != time.Second || decB != waitReserved || dB != 2*time.Second {
		t.Fatalf("reservations: A %v %v, B %v %v; want due at +1s and +2s", decA, dA, decB, dB)
	}
	fc.Advance(time.Second)
	// Every clock reading is followed by another critical section, so no
	// reading is fresh.
	reads := 0
	c.onCall = func() { reads++; l.Len() }
	granted, hint, err := resA.finish(ctx, v, nil)
	c.onCall = nil
	if reads != maxFreshRounds {
		t.Fatalf("%d clock reads, want %d overtaken rounds", reads, maxFreshRounds)
	}
	if granted || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("finish = %v, %v; want fail closed with DeadlineExceeded", granted, err)
	}
	l.mu.Lock()
	want := l.delay(l.keys["k"].Value.(*limiterEntry).limiter, fc.Now())
	l.unlock()
	if want != 2*time.Second {
		t.Fatalf("test bug: bucket delay %v, want 2s", want)
	}
	if hint != want {
		t.Errorf("retry-after = %v, want the bucket delay %v", hint, want)
	}
	if err := l.Allow("k"); func() time.Duration { d, _ := RetryAfterOf(err); return d }() != want {
		t.Errorf("Allow = %v, want a rejection with hint %v", err, want)
	}
}
