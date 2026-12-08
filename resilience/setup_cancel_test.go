package resilience

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// methodCancelCtx is a caller's custom Context whose Value method, once
// armed, cancels it: user code that Retry runs when it derives the
// attempt context (context.WithTimeout looks up the parent's cancelCtx
// through Value).
type methodCancelCtx struct {
	context.Context
	cancel context.CancelFunc
	armed  atomic.Bool
}

func (c *methodCancelCtx) Value(key any) any {
	if c.armed.CompareAndSwap(true, false) {
		c.cancel()
	}
	return c.Context.Value(key)
}

// newMethodCancelCtx returns a methodCancelCtx, with a deadline timeout
// from now if timeout is positive.
func newMethodCancelCtx(timeout time.Duration) *methodCancelCtx {
	ctx, cancel := context.WithCancel(context.Background())
	if timeout <= 0 {
		return &methodCancelCtx{Context: ctx, cancel: cancel}
	}
	inner, cancelTimeout := context.WithTimeout(ctx, timeout)
	return &methodCancelCtx{Context: inner, cancel: func() { cancel(); cancelTimeout() }}
}

// A cancellation inside the Context methods run while the first attempt's
// context is derived: no attempt, no deposit.
func TestRetryCanceledWhileDerivingFirstAttemptContext(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := newTestPolicy(t, RetryConfig{AttemptTimeout: time.Second, Budget: budget})
	ctx := newMethodCancelCtx(0)
	defer ctx.cancel()
	ctx.armed.Store(true)
	calls := 0
	err = Retry(ctx, p, func(context.Context) error { calls++; return nil })
	if calls != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Retry = %v after %d calls; want context.Canceled and no call", err, calls)
	}
	if n := budget.Available(); n != 0 {
		t.Errorf("Available = %d: a canceled call earned budget", n)
	}
}

// The same before a retry: the retry does not happen, and its token goes
// back.
func TestRetryCanceledWhileDerivingRetryAttemptContext(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1, Burst: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := newMethodCancelCtx(0)
	defer ctx.cancel()
	// Armed in OnRetry, after the first attempt's context was released
	// (which also calls Value): the next call is the retry's derivation.
	p, _ := newTestPolicy(t, RetryConfig{AttemptTimeout: time.Second, Budget: budget, MaxAttempts: 3,
		Hooks: Hooks{OnRetry: func(RetryEvent) { ctx.armed.Store(true) }}})
	calls := 0
	err = Retry(ctx, p, func(actx context.Context) error {
		calls++
		if actx.Err() != nil {
			t.Error("fn called with a canceled context")
		}
		return errUnavailable
	})
	if calls != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, errUnavailable) {
		t.Fatalf("Retry = %v after %d calls; want 1 call, Canceled and the last error", err, calls)
	}
	if n := budget.Available(); n != 1 {
		t.Errorf("Available = %d, want 1: the retry's token was not given back", n)
	}
}

// Every callback Retry runs before an attempt, cancelling inside it: the
// attempt never runs, no deposit is made for a call that never started,
// and a retry token taken for the stopped retry is given back. Each row
// names the callback; the shared assertions pin the invariant that the
// last thing before fn is the liveness check made with the commit.
func TestRetryCancelInsideEachSetupCallback(t *testing.T) {
	type env struct {
		ctx    *methodCancelCtx
		pclock *cancelOnNow // the policy's clock
		bclock *cancelOnNow // the budget's clock
	}
	tests := []struct {
		name string
		// arm, if set, arms the cancellation before Retry starts (first
		// attempt) or inside the first attempt (before the retry).
		arm         func(e env)
		armInFn     bool
		armOnRetry  bool // arm inside OnRetry (after attempt 1's context was released)
		onRetry     bool // cancel inside OnRetry
		onSleep     bool // cancel inside Clock.Sleep
		wantCalls   int
		wantBalance int // banked retries afterwards
	}{
		{name: "policy clock, final check before attempt 1", arm: func(e env) { e.pclock.arm(e.ctx.cancel) }, wantCalls: 0, wantBalance: 0},
		{name: "Context methods, attempt 1 derivation", arm: func(e env) { e.ctx.armed.Store(true) }, wantCalls: 0, wantBalance: 0},
		{name: "policy clock, check after attempt 1", arm: func(e env) { e.pclock.arm(e.ctx.cancel) }, armInFn: true, wantCalls: 1, wantBalance: 1},
		{name: "budget clock, retry decision", arm: func(e env) { e.bclock.arm(e.ctx.cancel) }, armInFn: true, wantCalls: 1, wantBalance: 1},
		{name: "OnRetry", onRetry: true, wantCalls: 1, wantBalance: 1},
		{name: "Clock.Sleep", onSleep: true, wantCalls: 1, wantBalance: 1},
		{name: "Context methods, retry derivation", arm: func(e env) { e.ctx.armed.Store(true) }, armOnRetry: true, wantCalls: 1, wantBalance: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := env{
				ctx:    newMethodCancelCtx(time.Hour), // a deadline makes every check read the policy clock
				pclock: &cancelOnNow{stillClock: stillClock{now: time.Now()}},
				bclock: &cancelOnNow{stillClock: stillClock{now: time.Now()}},
			}
			defer e.ctx.cancel()
			budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1, MinPerSecond: 1, Burst: 10, Clock: e.bclock})
			if err != nil {
				t.Fatal(err)
			}
			if !budget.AllowRetry() { // drain the per-second allowance
				t.Fatal("allowance empty")
			}
			if tt.onSleep {
				e.pclock.onSleep = e.ctx.cancel
			}
			var hooks Hooks
			switch {
			case tt.onRetry:
				hooks.OnRetry = func(RetryEvent) { e.ctx.cancel() }
			case tt.armOnRetry:
				hooks.OnRetry = func(RetryEvent) { tt.arm(e) }
			}
			p, _ := newTestPolicy(t, RetryConfig{Clock: e.pclock, AttemptTimeout: time.Minute,
				Budget: budget, MaxAttempts: 3, Hooks: hooks})
			if tt.arm != nil && !tt.armInFn && !tt.armOnRetry {
				tt.arm(e)
			}
			calls := 0
			err = Retry(e.ctx, p, func(actx context.Context) error {
				calls++
				if actx.Err() != nil {
					t.Error("fn called with a canceled context")
				}
				if tt.arm != nil && tt.armInFn {
					tt.arm(e)
				}
				return errUnavailable
			})
			if calls != tt.wantCalls || !errors.Is(err, context.Canceled) {
				t.Fatalf("Retry = %v after %d calls; want %d calls and context.Canceled", err, calls, tt.wantCalls)
			}
			if n := budget.Available(); n != tt.wantBalance {
				t.Errorf("banked %d, want %d", n, tt.wantBalance)
			}
		})
	}
}
