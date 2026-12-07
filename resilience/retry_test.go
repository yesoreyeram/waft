package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

var (
	errUnavailable = faults.New(faults.Retryable, "test.unavailable", "Unavailable.")
	errInvalid     = faults.New(faults.Invalid, "test.invalid", "Invalid.")
	errLimit       = faults.New(faults.Limit, "test.limited", "Limited.")
)

func newTestPolicy(t *testing.T, cfg RetryConfig) (*RetryPolicy, *fakeClock) {
	t.Helper()
	fc := newFakeClock()
	if cfg.Clock == nil {
		cfg.Clock = fc
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.New(rand.NewPCG(1, 2))
	}
	p, err := NewRetryPolicy(cfg)
	if err != nil {
		t.Fatalf("NewRetryPolicy: %v", err)
	}
	return p, fc
}

// sequence returns a fn that returns errs in order, then nil, and counts
// calls.
func sequence(calls *int, errs ...error) func(context.Context) error {
	return func(context.Context) error {
		*calls++
		if *calls <= len(errs) {
			return errs[*calls-1]
		}
		return nil
	}
}

func repeat(err error, n int) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

func TestRetryDecisions(t *testing.T) {
	tests := []struct {
		name      string
		cfg       RetryConfig
		errs      []error
		wantCalls int
		wantCode  string // "" for nil error
		wantIs    error
		wantCat   faults.Category
		minSleep  time.Duration
	}{
		{name: "success first", errs: nil, wantCalls: 1},
		{name: "retryable then success", errs: []error{errUnavailable}, wantCalls: 2},
		{name: "invalid returned unchanged", errs: []error{errInvalid}, wantCalls: 1,
			wantCode: "test.invalid", wantIs: errInvalid, wantCat: faults.Invalid},
		{name: "unknown error not retried", errs: []error{errors.New("boom")}, wantCalls: 1,
			wantCode: faults.CodeUnknown, wantCat: faults.Internal},
		{name: "canceled not retried", errs: []error{context.Canceled}, wantCalls: 1,
			wantCode: faults.CodeCanceled, wantIs: context.Canceled, wantCat: faults.Permanent},
		{name: "deadline exceeded of attempt retried", errs: []error{context.DeadlineExceeded}, wantCalls: 2},
		{name: "exhausted", cfg: RetryConfig{MaxAttempts: 4}, errs: repeat(errUnavailable, 10), wantCalls: 4,
			wantCode: CodeRetriesExhausted, wantIs: errUnavailable, wantCat: faults.Retryable},
		{name: "single attempt", cfg: RetryConfig{MaxAttempts: 1}, errs: repeat(errUnavailable, 10), wantCalls: 1,
			wantCode: CodeRetriesExhausted, wantIs: errUnavailable, wantCat: faults.Retryable},
		{name: "limit without hint", errs: []error{errLimit}, wantCalls: 1,
			wantCode: "test.limited", wantIs: errLimit, wantCat: faults.Limit},
		{name: "limit with hint", errs: []error{WithRetryAfter(errLimit, 3*time.Second)}, wantCalls: 2,
			minSleep: 3 * time.Second},
		{name: "retryable with hint waits at least hint", errs: []error{WithRetryAfter(errUnavailable, 5*time.Second)},
			wantCalls: 2, minSleep: 5 * time.Second},
		{name: "hint above MaxRetryAfter", cfg: RetryConfig{MaxRetryAfter: time.Second},
			errs: []error{WithRetryAfter(errUnavailable, 2*time.Second)}, wantCalls: 1,
			wantCode: "test.unavailable", wantIs: errUnavailable, wantCat: faults.Retryable},
		{name: "nested exhausted not retried",
			errs: []error{giveUp(ErrRetriesExhausted, errUnavailable, "inner", nil)}, wantCalls: 1,
			wantCode: CodeRetriesExhausted, wantIs: errUnavailable, wantCat: faults.Retryable},
		{name: "nested budget exhausted not retried",
			errs: []error{fmt.Errorf("inner: %w", giveUp(ErrRetryBudgetExhausted, errUnavailable, "inner", nil))}, wantCalls: 1,
			wantCode: CodeRetryBudgetExhausted, wantIs: errUnavailable, wantCat: faults.Retryable},
		{name: "wrapped retryable", errs: []error{fmt.Errorf("get: %w", errUnavailable)}, wantCalls: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fc := newTestPolicy(t, tt.cfg)
			calls := 0
			err := Retry(context.Background(), p, sequence(&calls, tt.errs...))
			if calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Retry = %v, want nil", err)
				}
			} else {
				if got := faults.CodeOf(err); got != tt.wantCode {
					t.Errorf("CodeOf = %q, want %q (err %v)", got, tt.wantCode, err)
				}
				if got := faults.CategoryOf(err); got != tt.wantCat {
					t.Errorf("CategoryOf = %q, want %q", got, tt.wantCat)
				}
				if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
					t.Errorf("errors.Is(%v, %v) = false", err, tt.wantIs)
				}
			}
			sleeps := fc.Sleeps()
			if len(sleeps) != calls-1 {
				t.Errorf("sleeps = %d, want %d", len(sleeps), calls-1)
			}
			for _, s := range sleeps {
				if s < tt.minSleep {
					t.Errorf("sleep %v < %v", s, tt.minSleep)
				}
			}
		})
	}
}

func TestRetryExhaustedKeepsPublicMessage(t *testing.T) {
	p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 2})
	err := Retry(context.Background(), p, func(context.Context) error { return errUnavailable })
	if !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("not ErrRetriesExhausted: %v", err)
	}
	if got := faults.PublicMessage(err); got != "Unavailable." {
		t.Errorf("PublicMessage = %q", got)
	}
	if got := faults.HTTPStatus(err); got != 503 {
		t.Errorf("HTTPStatus = %d", got)
	}
}

func TestRetryBackoffWithinCeilings(t *testing.T) {
	cfg := RetryConfig{MaxAttempts: 8, InitialDelay: 100 * time.Millisecond, MaxDelay: time.Second, Multiplier: 2}
	p, fc := newTestPolicy(t, cfg)
	_ = Retry(context.Background(), p, func(context.Context) error { return errUnavailable })
	sleeps := fc.Sleeps()
	if len(sleeps) != 7 {
		t.Fatalf("sleeps = %v", sleeps)
	}
	for i, s := range sleeps {
		ceiling := backoffCeiling(cfg.InitialDelay, cfg.MaxDelay, cfg.Multiplier, i+1)
		if s < 0 || s > ceiling {
			t.Errorf("sleep %d = %v, want in [0, %v]", i, s, ceiling)
		}
	}
	// The same seed gives the same delays.
	p2, fc2 := newTestPolicy(t, cfg)
	_ = Retry(context.Background(), p2, func(context.Context) error { return errUnavailable })
	if fmt.Sprint(fc2.Sleeps()) != fmt.Sprint(sleeps) {
		t.Errorf("same seed, different delays: %v vs %v", fc2.Sleeps(), sleeps)
	}
}

func TestRetryDefaultRand(t *testing.T) {
	fc := newFakeClock()
	p, err := NewRetryPolicy(RetryConfig{Clock: fc, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	_ = Retry(context.Background(), p, func(context.Context) error { return errUnavailable })
	for _, s := range fc.Sleeps() {
		if s < 0 || s > DefaultMaxDelay {
			t.Errorf("sleep %v out of range", s)
		}
	}
}

func TestBackoffCeiling(t *testing.T) {
	tests := []struct {
		initial, maxDelay time.Duration
		mult              float64
		retry             int
		want              time.Duration
	}{
		{100 * time.Millisecond, time.Second, 2, 1, 100 * time.Millisecond},
		{100 * time.Millisecond, time.Second, 2, 2, 200 * time.Millisecond},
		{100 * time.Millisecond, time.Second, 2, 4, 800 * time.Millisecond},
		{100 * time.Millisecond, time.Second, 2, 5, time.Second},
		{100 * time.Millisecond, time.Second, 2, 1000, time.Second},
		{100 * time.Millisecond, time.Second, 1, 1000, 100 * time.Millisecond},
		{time.Second, 500 * time.Millisecond, 2, 1, 500 * time.Millisecond},
		{time.Hour, MaxDurationLimit, MaxMultiplierLimit, 100, MaxDurationLimit},
		{time.Nanosecond, time.Duration(math.MaxInt64), 1e300, 3, time.Duration(math.MaxInt64)},
		{0, time.Second, 2, 1, 0},
		{time.Second, time.Second, 2, 0, 0},
		{time.Second, time.Second, math.NaN(), 1, 0},
		{time.Second, time.Second, 0.5, 1, 0},
	}
	for _, tt := range tests {
		got := backoffCeiling(tt.initial, tt.maxDelay, tt.mult, tt.retry)
		if got != tt.want {
			t.Errorf("backoffCeiling(%v, %v, %v, %d) = %v, want %v", tt.initial, tt.maxDelay, tt.mult, tt.retry, got, tt.want)
		}
	}
}

// For every valid configuration with a multiplier above 1, the ceiling
// strictly increases until it reaches MaxDelay, then stays there.
func TestBackoffCeilingGrows(t *testing.T) {
	tests := []struct {
		name              string
		initial, maxDelay time.Duration
		mult              float64
	}{
		{"1ns initial, 1.5x truncates to 1ns", time.Nanosecond, time.Microsecond, 1.5},
		{"multiplier just above 1", 100 * time.Millisecond, 10 * time.Second, 1.0000001},
		{"multiplier just above 1, 1ns", time.Nanosecond, time.Millisecond, 1 + 1e-12},
		{"default", DefaultInitialDelay, DefaultMaxDelay, DefaultMultiplier},
		{"near the max", MaxDurationLimit - 1, MaxDurationLimit, MaxMultiplierLimit},
		{"large multiplier", time.Nanosecond, MaxDurationLimit, MaxMultiplierLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prev := time.Duration(0)
			for r := 1; r <= MaxAttemptsLimit; r++ {
				c := backoffCeiling(tt.initial, tt.maxDelay, tt.mult, r)
				if c > tt.maxDelay || c <= 0 {
					t.Fatalf("retry %d: ceiling %v outside (0, %v]", r, c, tt.maxDelay)
				}
				if prev != 0 && prev < tt.maxDelay && c <= prev {
					t.Fatalf("retry %d: ceiling %v did not grow from %v", r, c, prev)
				}
				if prev == tt.maxDelay && c != tt.maxDelay {
					t.Fatalf("retry %d: ceiling %v left the cap", r, c)
				}
				prev = c
			}
		})
	}
	// Equal initial and max delay, and a multiplier of 1, stay constant.
	for r := 1; r <= 5; r++ {
		if c := backoffCeiling(time.Second, time.Second, 2, r); c != time.Second {
			t.Fatalf("initial == max: retry %d = %v", r, c)
		}
		if c := backoffCeiling(time.Second, time.Minute, 1, r); c != time.Second {
			t.Fatalf("multiplier 1: retry %d = %v", r, c)
		}
	}
	// The exact product does not drift with truncation: 3ns * 1.5^4 =
	// 15.1875ns, not 3 -> 4 -> 6 -> 9 -> 13.
	if c := backoffCeiling(3, time.Second, 1.5, 5); c != 15 {
		t.Fatalf("3ns * 1.5^4 = %v, want 15ns", c)
	}
}

func TestRetryContext(t *testing.T) {
	t.Run("done before first attempt", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		err := Retry(ctx, p, sequence(&calls))
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
		if faults.CodeOf(err) != faults.CodeCanceled {
			t.Errorf("code = %q", faults.CodeOf(err))
		}
	})
	t.Run("canceled during wait", func(t *testing.T) {
		p, fc := newTestPolicy(t, RetryConfig{MaxAttempts: 5})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fc.onSleep = func(time.Duration) { cancel() }
		calls := 0
		err := Retry(ctx, p, sequence(&calls, repeat(errUnavailable, 5)...))
		if calls != 1 {
			t.Errorf("calls = %d, want 1", calls)
		}
		if !errors.Is(err, ErrRetriesExhausted) || !errors.Is(err, context.Canceled) || !errors.Is(err, errUnavailable) {
			t.Errorf("Retry = %v", err)
		}
		if faults.CategoryOf(err) != faults.Retryable {
			t.Errorf("category = %v", faults.CategoryOf(err))
		}
	})
	t.Run("canceled by fn", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 5})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		budget, _ := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
		p.budget = budget
		retried := false
		p.hooks.OnRetry = func(RetryEvent) { retried = true }
		err := Retry(ctx, p, func(context.Context) error {
			calls++
			cancel()
			return errUnavailable
		})
		if calls != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRetriesExhausted) {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
		if retried || budget.Available() != 1 {
			t.Fatalf("retry reported %v, budget %d: spent on a canceled context", retried, budget.Available())
		}
	})
	t.Run("deadline passed during an overrunning wait", func(t *testing.T) {
		p, fc := newTestPolicy(t, RetryConfig{MaxAttempts: 5, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond})
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		// The wait fits the deadline, but the clock overruns past it
		// before the context's own timer fires.
		fc.onSleep = func(time.Duration) { fc.Advance(2 * time.Hour) }
		calls := 0
		err := Retry(ctx, p, sequence(&calls, repeat(errUnavailable, 5)...))
		if calls != 1 {
			t.Fatalf("calls = %d: an attempt started after the deadline", calls)
		}
		if !errors.Is(err, ErrRetriesExhausted) || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Retry = %v", err)
		}
	})
	t.Run("deadline passed before the first attempt", func(t *testing.T) {
		p, fc := newTestPolicy(t, RetryConfig{})
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		fc.Advance(2 * time.Hour)
		calls := 0
		if err := Retry(ctx, p, sequence(&calls)); !errors.Is(err, context.DeadlineExceeded) || calls != 0 {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
	})
	t.Run("canceled while reading the clock before an attempt", func(t *testing.T) {
		for _, failFirst := range []bool{false, true} {
			clock := &cancelOnNow{stillClock: stillClock{now: time.Now()}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			cfg := RetryConfig{Clock: clock, MaxAttempts: 3}
			if failFirst {
				// Arm after the pre-wait deadline check, so the next Now
				// call is the one before the second attempt.
				cfg.Hooks.OnRetry = func(RetryEvent) { clock.arm(cancel) }
			} else {
				clock.arm(cancel)
			}
			p, _ := newTestPolicy(t, cfg)
			calls := 0
			errs := []error{}
			if failFirst {
				errs = append(errs, errUnavailable)
			}
			err := Retry(ctx, p, sequence(&calls, errs...))
			if want := len(errs); calls != want {
				t.Fatalf("failFirst %v: calls = %d, want %d: fn ran with a canceled context", failFirst, calls, want)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("failFirst %v: Retry = %v", failFirst, err)
			}
			if failFirst && (!errors.Is(err, ErrRetriesExhausted) || !errors.Is(err, errUnavailable)) {
				t.Fatalf("give-up wrapper lost: %v", err)
			}
		}
	})
	t.Run("deadline too close", func(t *testing.T) {
		p, fc := newTestPolicy(t, RetryConfig{MaxAttempts: 5, InitialDelay: time.Minute, MaxDelay: time.Minute})
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		calls := 0
		// A hint longer than the time left makes the next attempt pointless.
		hinted := WithRetryAfter(errUnavailable, 59*time.Minute)
		p.maxRetryAfter = 2 * time.Hour
		fc.Advance(2 * time.Minute)
		err := Retry(ctx, p, sequence(&calls, repeat(hinted, 5)...))
		if calls != 1 || len(fc.Sleeps()) != 0 {
			t.Fatalf("calls %d, sleeps %v", calls, fc.Sleeps())
		}
		if !errors.Is(err, ErrRetriesExhausted) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Retry = %v", err)
		}
	})
}

// blockedThenCanceled holds mu, runs call in a goroutine until it blocks
// on mu, cancels its context, then releases mu and returns call's error.
func blockedThenCanceled(mu *sync.Mutex, call func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mu.Lock()
	errc := make(chan error, 1)
	go func() { errc <- call(ctx) }()
	time.Sleep(5 * time.Millisecond) // let call reach mu
	cancel()
	mu.Unlock()
	return <-errc
}

func TestRetryContextCheckedAfterBudgetLock(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := newTestPolicy(t, RetryConfig{Budget: budget})
	var called atomic.Bool
	err = blockedThenCanceled(&budget.mu, func(ctx context.Context) error {
		return Retry(ctx, p, func(context.Context) error { called.Store(true); return nil })
	})
	if called.Load() || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("Retry = %v, fn called %v", err, called.Load())
	}
	if budget.Available() != 0 {
		t.Fatalf("abandoned call recorded: Available = %d", budget.Available())
	}
}

func TestRetryAttemptTimeoutSemantics(t *testing.T) {
	ctx := context.Background()
	t.Run("attempt timeout is retried", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 3, AttemptTimeout: time.Millisecond})
		calls := 0
		err := Retry(ctx, p, func(actx context.Context) error {
			calls++
			if calls == 1 {
				<-actx.Done()
				return actx.Err()
			}
			return nil
		})
		if err != nil || calls != 2 {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
	})
	t.Run("nil after the attempt deadline is a success", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 3, AttemptTimeout: time.Millisecond})
		calls := 0
		err := Retry(ctx, p, func(actx context.Context) error {
			calls++
			<-actx.Done()
			return nil
		})
		if err != nil || calls != 1 {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
	})
	t.Run("parent canceled during an attempt stops", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 3, AttemptTimeout: time.Hour})
		pctx, cancel := context.WithCancel(ctx)
		calls := 0
		err := Retry(pctx, p, func(actx context.Context) error {
			calls++
			cancel()
			<-actx.Done()
			return fmt.Errorf("attempt: %w", errUnavailable)
		})
		if calls != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRetriesExhausted) {
			t.Fatalf("Retry = %v, calls %d", err, calls)
		}
	})
	t.Run("attempt context canceled when fn returns", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 2, AttemptTimeout: time.Hour})
		var seen []context.Context
		_ = Retry(ctx, p, func(actx context.Context) error {
			seen = append(seen, actx)
			return errUnavailable
		})
		for i, a := range seen {
			if !errors.Is(a.Err(), context.Canceled) {
				t.Fatalf("attempt %d context not cancelled: %v", i, a.Err())
			}
		}
	})
	t.Run("longer than the remaining deadline", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 1, AttemptTimeout: 2 * time.Hour})
		pctx, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		parent, _ := pctx.Deadline()
		err := Retry(pctx, p, func(actx context.Context) error {
			if dl, _ := actx.Deadline(); !dl.Equal(parent) {
				return fmt.Errorf("attempt deadline %v, want parent %v", dl, parent)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("zero means no attempt deadline", func(t *testing.T) {
		p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 1})
		err := Retry(ctx, p, func(actx context.Context) error {
			if actx != ctx {
				return errors.New("fn did not get the caller's context")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestRetryAttemptTimeout(t *testing.T) {
	p, _ := newTestPolicy(t, RetryConfig{MaxAttempts: 1, AttemptTimeout: time.Minute})
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	parent, _ := ctx.Deadline()
	err := Retry(ctx, p, func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if !ok || !dl.Before(parent) {
			return fmt.Errorf("attempt deadline %v not before %v", dl, parent)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetryBudgetAndHooks(t *testing.T) {
	fc := newFakeClock()
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 0.5, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	var retries []RetryEvent
	var rejections []Rejection
	p, _ := newTestPolicy(t, RetryConfig{
		Name: "dep", MaxAttempts: 10, Budget: budget, Clock: fc,
		Hooks: Hooks{
			OnRetry:  func(e RetryEvent) { retries = append(retries, e) },
			OnReject: func(r Rejection) { rejections = append(rejections, r) },
		},
	})
	// Two requests earn one retry.
	budget.RecordRequest()
	calls := 0
	err = Retry(context.Background(), p, sequence(&calls, repeat(errUnavailable, 10)...))
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
	if !errors.Is(err, ErrRetryBudgetExhausted) || !errors.Is(err, errUnavailable) {
		t.Errorf("Retry = %v", err)
	}
	if faults.CategoryOf(err) != faults.Retryable {
		t.Errorf("category = %v", faults.CategoryOf(err))
	}
	if len(retries) != 1 || retries[0].Attempt != 1 || retries[0].Name != "dep" || !errors.Is(retries[0].Err, errUnavailable) {
		t.Errorf("retries = %+v", retries)
	}
	if len(rejections) != 1 || faults.CodeOf(rejections[0].Err) != CodeRetryBudgetExhausted {
		t.Errorf("rejections = %+v", rejections)
	}
}

func TestRetryPanics(t *testing.T) {
	p, _ := newTestPolicy(t, RetryConfig{})
	defer func() {
		if r := recover(); r != "boom" {
			t.Fatalf("recover = %v, want boom", r)
		}
	}()
	_ = Retry(context.Background(), p, func(context.Context) error { panic("boom") })
	t.Fatal("panic was swallowed")
}

func TestRetryNil(t *testing.T) {
	p, _ := newTestPolicy(t, RetryConfig{})
	for _, err := range []error{
		Retry(context.Background(), nil, func(context.Context) error { return nil }),
		Retry(context.Background(), p, nil),
	} {
		if !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("got %v, want invalid config", err)
		}
	}
}

func TestNewRetryPolicyValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  RetryConfig
		ok   bool
	}{
		{"defaults", RetryConfig{}, true},
		{"max attempts limit", RetryConfig{MaxAttempts: MaxAttemptsLimit}, true},
		{"max attempts too many", RetryConfig{MaxAttempts: MaxAttemptsLimit + 1}, false},
		{"max attempts negative", RetryConfig{MaxAttempts: -1}, false},
		{"initial negative", RetryConfig{InitialDelay: -1}, false},
		{"initial above max", RetryConfig{InitialDelay: time.Minute, MaxDelay: time.Second}, false},
		{"initial above default max", RetryConfig{InitialDelay: time.Minute}, true},
		{"max delay too long", RetryConfig{MaxDelay: MaxDurationLimit + 1}, false},
		{"multiplier below 1", RetryConfig{Multiplier: 0.5}, false},
		{"multiplier NaN", RetryConfig{Multiplier: math.NaN()}, false},
		{"multiplier Inf", RetryConfig{Multiplier: math.Inf(1)}, false},
		{"multiplier limit", RetryConfig{Multiplier: MaxMultiplierLimit}, true},
		{"max retry after negative", RetryConfig{MaxRetryAfter: -1}, false},
		{"max retry after too long", RetryConfig{MaxRetryAfter: MaxDurationLimit + 1}, false},
		{"attempt timeout negative", RetryConfig{AttemptTimeout: -1}, false},
		{"attempt timeout too long", RetryConfig{AttemptTimeout: MaxDurationLimit + 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewRetryPolicy(tt.cfg)
			if tt.ok != (err == nil) {
				t.Fatalf("NewRetryPolicy err = %v, want ok %v", err, tt.ok)
			}
			if err != nil {
				if p != nil || !errors.Is(err, ErrInvalidConfig) || faults.CategoryOf(err) != faults.Invalid {
					t.Fatalf("bad error %v", err)
				}
			}
		})
	}
}
