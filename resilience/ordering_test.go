package resilience

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/testkit"
)

// Retry: a context that stops the call at any step boundary must leave the
// budget as if the stopped retry (or call) never happened, fire no hook for
// it, and report both the context error and the last error.
func TestRetryCancellationAtEachStep(t *testing.T) {
	banked := func(Clock) RetryBudgetConfig { return RetryBudgetConfig{Ratio: 1, Burst: 10} }
	type env struct {
		fc     *fakeClock   // the policy's clock; Sleep advances it at once
		bc     *cancelOnNow // the budget's clock
		cancel context.CancelFunc
	}
	tests := []struct {
		name    string
		timeout time.Duration // of ctx; 0: cancel only
		budget  func(Clock) RetryBudgetConfig
		setup   func(e env)
		fn      func(e env, call int) error
		onRetry func(e env)

		wantCalls   int
		wantRetries int // OnRetry events
		wantBudget  int // retries the budget still allows afterwards
		wantCtx     error
		wantLast    error
	}{
		{
			name: "deadline passed by the clock before the call", timeout: time.Hour, budget: banked,
			setup:     func(e env) { e.fc.Advance(2 * time.Hour) },
			wantCalls: 0, wantBudget: 0, wantCtx: context.DeadlineExceeded,
		},
		{
			name: "canceled during the first attempt", budget: banked,
			fn:        func(e env, _ int) error { e.cancel(); return errUnavailable },
			wantCalls: 1, wantBudget: 1, wantCtx: context.Canceled, wantLast: errUnavailable,
		},
		{
			name: "canceled during the budget decision", budget: func(c Clock) RetryBudgetConfig {
				return RetryBudgetConfig{Ratio: 0.001, MinPerSecond: 1, Burst: 10, Clock: c}
			},
			setup:     func(e env) { e.bc.arm(e.cancel) }, // the allowance's clock read cancels
			wantCalls: 1, wantBudget: 1, wantCtx: context.Canceled, wantLast: errUnavailable,
		},
		{
			name: "canceled in OnRetry", budget: banked,
			onRetry:   func(e env) { e.cancel() },
			wantCalls: 1, wantRetries: 1, wantBudget: 1, wantCtx: context.Canceled, wantLast: errUnavailable,
		},
		{
			name: "canceled during the wait", budget: banked,
			setup:     func(e env) { e.fc.onSleep = func(time.Duration) { e.cancel() } },
			wantCalls: 1, wantRetries: 1, wantBudget: 1, wantCtx: context.Canceled, wantLast: errUnavailable,
		},
		{
			name: "deadline passed by the clock during the wait", timeout: time.Hour, budget: banked,
			setup:     func(e env) { e.fc.onSleep = func(time.Duration) { e.fc.Advance(2 * time.Hour) } },
			wantCalls: 1, wantRetries: 1, wantBudget: 1, wantCtx: context.DeadlineExceeded, wantLast: errUnavailable,
		},
		{
			// Control: a retry that happens spends its token.
			name: "retry happens", budget: banked,
			fn: func(e env, call int) error {
				if call == 1 {
					return errUnavailable
				}
				return nil
			},
			wantCalls: 2, wantRetries: 1, wantBudget: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bc := &cancelOnNow{stillClock: stillClock{now: time.Unix(1000, 0)}}
			budget, err := NewRetryBudget(tt.budget(bc))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			if tt.timeout > 0 {
				ctx, cancel = context.WithTimeout(context.Background(), tt.timeout)
			}
			defer cancel()
			var e env
			var retries, rejects int
			p, fc := newTestPolicy(t, RetryConfig{MaxAttempts: 3, Budget: budget, Hooks: Hooks{
				OnRetry: func(RetryEvent) {
					retries++
					if tt.onRetry != nil {
						tt.onRetry(e)
					}
				},
				OnReject: func(Rejection) { rejects++ },
			}})
			e = env{fc: fc, bc: bc, cancel: cancel}
			if tt.setup != nil {
				tt.setup(e)
			}
			calls := 0
			err = Retry(ctx, p, func(context.Context) error {
				calls++
				if tt.fn != nil {
					return tt.fn(e, calls)
				}
				return errUnavailable
			})
			if calls != tt.wantCalls || retries != tt.wantRetries || rejects != 0 {
				t.Errorf("calls %d, OnRetry %d, OnReject %d; want %d, %d, 0", calls, retries, rejects, tt.wantCalls, tt.wantRetries)
			}
			if tt.wantCtx == nil {
				if err != nil {
					t.Fatalf("Retry = %v", err)
				}
			} else if !errors.Is(err, tt.wantCtx) {
				t.Errorf("Retry = %v; want %v in the chain", err, tt.wantCtx)
			}
			if tt.wantLast != nil {
				if !errors.Is(err, tt.wantLast) || faults.CategoryOf(err) != faults.Retryable {
					t.Errorf("Retry = %v (category %v); want %v, category retryable", err, faults.CategoryOf(err), tt.wantLast)
				}
			}
			left := 0
			for budget.AllowRetry() {
				left++
			}
			if left != tt.wantBudget {
				t.Errorf("budget allows %d retries afterwards, want %d", left, tt.wantBudget)
			}
		})
	}
}

// A wait cut short by the context stops its timer and gives the retry's
// token back.
func TestRetryCanceledWaitStopsTimer(t *testing.T) {
	fc := testkit.NewFakeClock(time.Now())
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1, Burst: 10})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := newTestPolicy(t, RetryConfig{Clock: fc, MaxAttempts: 3, InitialDelay: time.Second, Budget: budget})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Retry(ctx, p, func(context.Context) error { return errUnavailable }) }()
	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	if err := fc.WaitForTimers(wctx, 1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, errUnavailable) {
		t.Fatalf("Retry = %v", err)
	}
	if n := fc.Timers(); n != 0 {
		t.Errorf("%d timers left", n)
	}
	if n := budget.Available(); n != 1 {
		t.Errorf("Available = %d, want 1 (token given back)", n)
	}
}

// CircuitBreaker: a context that stops the call at any step boundary must
// not change state, take or keep a probe slot, fire OnStateChange or
// OnReject for the stopped call, or be counted as a success or a failure.
func TestBreakerCancellationAtEachStep(t *testing.T) {
	type env struct {
		clock  *cancelOnNow
		b      *CircuitBreaker
		cancel context.CancelFunc
	}
	// trip opens the breaker (ConsecutiveFailures 1) and lets OpenDuration
	// pass, so the next admitted call moves it to half-open.
	trip := func(e env) {
		_ = e.b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
		e.clock.now = e.clock.now.Add(2 * time.Second)
	}
	tests := []struct {
		name        string
		consecutive int
		timeout     time.Duration
		setup       func(e env)
		fn          func(e env) error
		onHalfOpen  func(e env)

		wantCalled  bool
		wantCtx     error
		wantAlso    error // also in the chain
		wantState   State
		wantChanges int // OnStateChange events during the call
		wantRejects int
		// then: a call with a live context that returns thenErr, and the
		// state after it.
		thenErr   error
		thenState State
	}{
		{
			name: "deadline passed by the clock before admission", consecutive: 1, timeout: time.Hour,
			setup:     func(e env) { trip(e); e.clock.now = e.clock.now.Add(2 * time.Hour) },
			wantCtx:   context.DeadlineExceeded,
			wantState: StateOpen, thenErr: nil, thenState: StateClosed,
		},
		{
			name: "canceled during admission of a rejected call", consecutive: 1,
			setup: func(e env) {
				_ = e.b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
				e.clock.arm(e.cancel) // admission's clock read cancels
			},
			wantCtx: context.Canceled, wantAlso: ErrCircuitOpen, wantState: StateOpen,
			thenErr: nil, thenState: StateOpen, // still open: OpenDuration has not passed
		},
		{
			name: "canceled by OnStateChange (to half-open)", consecutive: 1,
			setup:      trip,
			onHalfOpen: func(e env) { e.cancel() },
			wantCtx:    context.Canceled, wantState: StateHalfOpen, wantChanges: 1,
			thenErr: nil, thenState: StateClosed, // the probe slot was freed
		},
		{
			name: "half-open probe canceled, fn returns nil", consecutive: 1,
			setup:      trip,
			fn:         func(e env) error { e.cancel(); return nil },
			wantCalled: true,
			wantState:  StateHalfOpen, wantChanges: 1,
			thenErr: nil, thenState: StateClosed,
		},
		{
			name: "half-open probe canceled, fn returns the context error", consecutive: 1,
			setup:      trip,
			fn:         func(e env) error { e.cancel(); return context.Canceled },
			wantCalled: true, wantCtx: context.Canceled,
			wantState: StateHalfOpen, wantChanges: 1,
			thenErr: nil, thenState: StateClosed,
		},
		{
			name: "closed, canceled call fails", consecutive: 1,
			fn:         func(e env) error { e.cancel(); return errUnavailable },
			wantCalled: true, wantAlso: errUnavailable,
			wantState: StateClosed,
			thenErr:   errUnavailable, thenState: StateOpen,
		},
		{
			// A canceled success must not reset the consecutive failures.
			name: "closed, canceled call returns nil", consecutive: 2,
			setup: func(e env) {
				_ = e.b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
			},
			fn:         func(e env) error { e.cancel(); return nil },
			wantCalled: true,
			wantState:  StateClosed,
			thenErr:    errUnavailable, thenState: StateOpen,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &cancelOnNow{stillClock: stillClock{now: time.Now()}}
			var e env
			var changes, rejects int
			counting := false
			b, err := NewCircuitBreaker(CircuitBreakerConfig{
				ConsecutiveFailures: tt.consecutive, OpenDuration: time.Second, Clock: clock,
				Hooks: Hooks{
					OnStateChange: func(c StateChange) {
						if !counting {
							return
						}
						changes++
						if c.To == StateHalfOpen && tt.onHalfOpen != nil {
							tt.onHalfOpen(e)
						}
					},
					OnReject: func(Rejection) {
						if counting {
							rejects++
						}
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			if tt.timeout > 0 {
				ctx, cancel = context.WithTimeout(context.Background(), tt.timeout)
			}
			defer cancel()
			e = env{clock: clock, b: b, cancel: cancel}
			if tt.setup != nil {
				tt.setup(e)
			}
			counting = true
			called := false
			err = b.Execute(ctx, func(context.Context) error {
				called = true
				if tt.fn != nil {
					return tt.fn(e)
				}
				return nil
			})
			counting = false
			if called != tt.wantCalled {
				t.Errorf("fn called %v, want %v", called, tt.wantCalled)
			}
			if tt.wantCtx != nil && !errors.Is(err, tt.wantCtx) {
				t.Errorf("Execute = %v; want %v in the chain", err, tt.wantCtx)
			}
			if tt.wantAlso != nil && !errors.Is(err, tt.wantAlso) {
				t.Errorf("Execute = %v; want %v in the chain", err, tt.wantAlso)
			}
			if s := b.State(); s != tt.wantState {
				t.Errorf("state %v, want %v", s, tt.wantState)
			}
			if changes != tt.wantChanges || rejects != tt.wantRejects {
				t.Errorf("OnStateChange %d, OnReject %d; want %d, %d", changes, rejects, tt.wantChanges, tt.wantRejects)
			}
			_ = b.Execute(context.Background(), func(context.Context) error { return tt.thenErr })
			if s := b.State(); s != tt.thenState {
				t.Errorf("after a live call returning %v: state %v, want %v", tt.thenErr, s, tt.thenState)
			}
		})
	}
}
