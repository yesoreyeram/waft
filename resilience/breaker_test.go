package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

func newTestBreaker(t *testing.T, cfg CircuitBreakerConfig) (*CircuitBreaker, *fakeClock, *[]StateChange) {
	t.Helper()
	fc := newFakeClock()
	cfg.Clock = fc
	var changes []StateChange
	var mu sync.Mutex
	user := cfg.Hooks.OnStateChange
	cfg.Hooks.OnStateChange = func(c StateChange) {
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
		if user != nil {
			user(c)
		}
	}
	b, err := NewCircuitBreaker(cfg)
	if err != nil {
		t.Fatalf("NewCircuitBreaker: %v", err)
	}
	return b, fc, &changes
}

func returning(err error) func(context.Context) error {
	return func(context.Context) error { return err }
}

func TestBreakerConsecutiveFailures(t *testing.T) {
	var rejections []Rejection
	b, fc, changes := newTestBreaker(t, CircuitBreakerConfig{
		Name: "dep", ConsecutiveFailures: 3, OpenDuration: time.Minute,
		Hooks: Hooks{OnReject: func(r Rejection) { rejections = append(rejections, r) }},
	})
	ctx := context.Background()
	// A success resets the count.
	for _, err := range []error{errUnavailable, errUnavailable, nil, errUnavailable, errUnavailable} {
		_ = b.Execute(ctx, returning(err))
	}
	if b.State() != StateClosed {
		t.Fatalf("state = %v, want closed", b.State())
	}
	if got := b.Execute(ctx, returning(errUnavailable)); !errors.Is(got, errUnavailable) {
		t.Fatalf("Execute = %v, want fn error unchanged", got)
	}
	if b.State() != StateOpen {
		t.Fatalf("state = %v, want open", b.State())
	}
	called := false
	err := b.Execute(ctx, func(context.Context) error { called = true; return nil })
	if called || !errors.Is(err, ErrCircuitOpen) || !faults.IsRetryable(err) {
		t.Fatalf("Execute while open = %v, called %v", err, called)
	}
	if d, ok := RetryAfterOf(err); !ok || d != time.Minute {
		t.Errorf("RetryAfterOf = %v, %v", d, ok)
	}
	if len(rejections) != 1 || rejections[0].Name != "dep" || !errors.Is(rejections[0].Err, ErrCircuitOpen) {
		t.Errorf("rejections = %+v", rejections)
	}
	fc.Advance(30 * time.Second)
	err = b.Execute(ctx, returning(nil))
	if d, _ := RetryAfterOf(err); d != 30*time.Second {
		t.Errorf("RetryAfterOf = %v, want 30s", d)
	}
	fc.Advance(30 * time.Second)
	if err := b.Execute(ctx, returning(nil)); err != nil {
		t.Fatalf("probe = %v", err)
	}
	if b.State() != StateClosed {
		t.Fatalf("state = %v, want closed", b.State())
	}
	want := []State{StateClosed, StateOpen, StateOpen, StateHalfOpen, StateHalfOpen, StateClosed}
	if len(*changes) != 3 {
		t.Fatalf("changes = %+v", *changes)
	}
	for i, c := range *changes {
		if c.From != want[2*i] || c.To != want[2*i+1] || c.Name != "dep" || c.At.IsZero() {
			t.Errorf("change %d = %+v", i, c)
		}
	}
}

func TestBreakerFailureRatio(t *testing.T) {
	tests := []struct {
		name     string
		outcomes string // f = failure, s = success, + = advance 11s
		want     State
	}{
		{name: "below min requests", outcomes: "fffffffff", want: StateClosed},
		{name: "success completes min requests", outcomes: "fffffffffs", want: StateOpen},
		{name: "ratio reached", outcomes: "sssssfffff", want: StateOpen},
		{name: "ratio not reached", outcomes: "ssssssffff", want: StateClosed},
		{name: "old buckets expire", outcomes: "fffffffff+f", want: StateClosed},
		{name: "window refills", outcomes: "fffffffff+ffffffffff", want: StateOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 10, Window: 10 * time.Second})
			for _, c := range tt.outcomes {
				switch c {
				case '+':
					fc.Advance(11 * time.Second)
				case 'f':
					_ = b.Execute(context.Background(), returning(errUnavailable))
				case 's':
					_ = b.Execute(context.Background(), returning(nil))
				}
				fc.Advance(10 * time.Millisecond)
			}
			if b.State() != tt.want {
				t.Fatalf("state = %v, want %v", b.State(), tt.want)
			}
		})
	}
}

// Threshold boundaries: every comparison is >=, evaluated after each
// counted result.
func TestBreakerThresholdBoundaries(t *testing.T) {
	tests := []struct {
		name     string
		cfg      CircuitBreakerConfig
		outcomes string // f = failure, s = success
		want     State
	}{
		{"consecutive 1 trips on first failure", CircuitBreakerConfig{ConsecutiveFailures: 1}, "f", StateOpen},
		{"consecutive 2 below", CircuitBreakerConfig{ConsecutiveFailures: 2}, "fsf", StateClosed},
		{"consecutive 2 at", CircuitBreakerConfig{ConsecutiveFailures: 2}, "sff", StateOpen},
		{"ratio exactly at 0.3 trips", CircuitBreakerConfig{FailureRatio: 0.3, MinRequests: 10}, "sssssssfff", StateOpen},
		// 0.28*25 rounds to 7.000000000000001 in float64, so a product
		// comparison misses 7 failures in 25 calls; the quotient does not.
		{"ratio exactly at 0.28 trips", CircuitBreakerConfig{FailureRatio: 0.28, MinRequests: 25}, strings.Repeat("s", 18) + "fffffff", StateOpen},
		{"ratio exactly at 0.14 trips", CircuitBreakerConfig{FailureRatio: 0.14, MinRequests: 50}, strings.Repeat("s", 43) + "fffffff", StateOpen},
		{"ratio just below 0.28", CircuitBreakerConfig{FailureRatio: 0.28, MinRequests: 25}, strings.Repeat("s", 19) + "ffffff", StateClosed},
		{"ratio just below 0.3", CircuitBreakerConfig{FailureRatio: 0.3, MinRequests: 10}, "ssssssssff", StateClosed},
		{"ratio exactly at 0.1 trips", CircuitBreakerConfig{FailureRatio: 0.1, MinRequests: 10}, "sssssssssf", StateOpen},
		{"ratio exactly at 0.7 trips", CircuitBreakerConfig{FailureRatio: 0.7, MinRequests: 10}, "sssfffffff", StateOpen},
		{"ratio 1 needs every call failed", CircuitBreakerConfig{FailureRatio: 1, MinRequests: 10}, "sfffffffff", StateClosed},
		{"ratio 1 all failed", CircuitBreakerConfig{FailureRatio: 1, MinRequests: 10}, "ffffffffff", StateOpen},
		{"min requests 1, one failure", CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 1}, "f", StateOpen},
		{"min requests 1, one success", CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 1}, "s", StateClosed},
		{"min requests boundary", CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 4}, "ff", StateClosed},
		{"min requests reached", CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 4}, "ssff", StateOpen},
		{"tiny ratio, one failure", CircuitBreakerConfig{FailureRatio: 1e-9, MinRequests: 2}, "sf", StateOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _, _ := newTestBreaker(t, tt.cfg)
			for _, c := range tt.outcomes {
				var err error
				if c == 'f' {
					err = errUnavailable
				}
				_ = b.Execute(context.Background(), returning(err))
			}
			if b.State() != tt.want {
				t.Fatalf("state = %v, want %v", b.State(), tt.want)
			}
		})
	}
}

func TestBreakerCountersSaturate(t *testing.T) {
	b, _, _ := newTestBreaker(t, CircuitBreakerConfig{FailureRatio: 0.5, MinRequests: 10})
	b.mu.Lock()
	b.failures = math.MaxInt
	b.mu.Unlock()
	_ = b.Execute(context.Background(), returning(errUnavailable))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures != math.MaxInt {
		t.Fatalf("failures = %d, want saturated", b.failures)
	}
}

func TestBreakerHalfOpen(t *testing.T) {
	open := func(t *testing.T, probes int) (*CircuitBreaker, *fakeClock) {
		b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: time.Second, HalfOpenProbes: probes})
		_ = b.Execute(context.Background(), returning(errUnavailable))
		fc.Advance(time.Second)
		return b, fc
	}
	ctx := context.Background()

	t.Run("probes limited", func(t *testing.T) {
		b, _ := open(t, 2)
		// Nested calls run while the outer probe is in flight.
		var inner1, inner2 error
		err := b.Execute(ctx, func(context.Context) error {
			inner1 = b.Execute(ctx, func(context.Context) error {
				inner2 = b.Execute(ctx, returning(nil))
				return nil
			})
			return nil
		})
		if err != nil || inner1 != nil {
			t.Fatalf("probes = %v, %v", err, inner1)
		}
		if !errors.Is(inner2, ErrCircuitOpen) {
			t.Fatalf("third probe = %v, want circuit open", inner2)
		}
		if _, ok := RetryAfterOf(inner2); ok {
			t.Error("half-open rejection has a retry-after hint")
		}
		if b.State() != StateClosed {
			t.Fatalf("state = %v, want closed after 2 successes", b.State())
		}
	})
	t.Run("failure reopens", func(t *testing.T) {
		b, _ := open(t, 3)
		_ = b.Execute(ctx, returning(nil))
		_ = b.Execute(ctx, returning(errUnavailable))
		if b.State() != StateOpen {
			t.Fatalf("state = %v, want open", b.State())
		}
	})
	t.Run("cancellation frees the probe", func(t *testing.T) {
		b, _ := open(t, 1)
		_ = b.Execute(ctx, returning(context.Canceled))
		if b.State() != StateHalfOpen {
			t.Fatalf("state = %v", b.State())
		}
		cctx, cancel := context.WithCancel(ctx)
		_ = b.Execute(cctx, func(context.Context) error { cancel(); return errors.New("aborted") })
		if b.State() != StateHalfOpen {
			t.Fatalf("state = %v", b.State())
		}
		if err := b.Execute(ctx, returning(nil)); err != nil {
			t.Fatalf("probe rejected after canceled probes: %v", err)
		}
		if b.State() != StateClosed {
			t.Fatalf("state = %v, want closed", b.State())
		}
	})
	t.Run("non-failure error is a success", func(t *testing.T) {
		b, _ := open(t, 1)
		_ = b.Execute(ctx, returning(errInvalid))
		if b.State() != StateClosed {
			t.Fatalf("state = %v, want closed", b.State())
		}
	})
}

func TestBreakerHookCancelsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{
		ConsecutiveFailures: 1, OpenDuration: time.Second,
		Hooks: Hooks{OnStateChange: func(c StateChange) {
			if c.To == StateHalfOpen {
				cancel()
			}
		}},
	})
	_ = b.Execute(context.Background(), returning(errUnavailable))
	fc.Advance(time.Second)
	called := false
	err := b.Execute(ctx, func(context.Context) error { called = true; return nil })
	if called || !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %v, fn called %v", err, called)
	}
	if b.State() != StateHalfOpen {
		t.Fatalf("state = %v, want half-open: an unrun probe closed the breaker", b.State())
	}
	if err := b.Execute(context.Background(), returning(nil)); err != nil {
		t.Fatalf("probe slot not released: %v", err)
	}
	if b.State() != StateClosed {
		t.Fatalf("state = %v", b.State())
	}
}

func TestBreakerContextCheckedAfterLock(t *testing.T) {
	b, _, _ := newTestBreaker(t, CircuitBreakerConfig{})
	called := false
	err := blockedThenCanceled(&b.mu, func(ctx context.Context) error {
		return b.Execute(ctx, func(context.Context) error { called = true; return nil })
	})
	if called || !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %v, fn called %v", err, called)
	}
}

// A context that ends during admission (here, while the breaker reads its
// clock) must not let fn run, and the half-open probe must be released.
func TestBreakerContextCheckedAfterAdmission(t *testing.T) {
	clock := &cancelOnNow{stillClock: stillClock{now: time.Unix(1000, 0)}}
	b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: time.Second, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	_ = b.Execute(context.Background(), returning(errUnavailable))
	clock.now = clock.now.Add(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.arm(cancel)
	called := false
	err = b.Execute(ctx, func(context.Context) error { called = true; return nil })
	if called || !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %v, fn called %v", err, called)
	}
	if err := b.Execute(context.Background(), returning(nil)); err != nil || b.State() != StateClosed {
		t.Fatalf("probe not released: %v, state %v", err, b.State())
	}
}

func TestBreakerIgnoresRejections(t *testing.T) {
	b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: time.Second})
	ctx := context.Background()
	_ = b.Execute(ctx, returning(errUnavailable))
	fc.Advance(time.Second)
	for _, rej := range []error{
		ErrBulkheadFull.WithDetail("inner"),
		WithRetryAfter(ErrRateLimited, time.Second),
		fmt.Errorf("inner breaker: %w", ErrCircuitOpen),
	} {
		_ = b.Execute(ctx, returning(rej))
		if b.State() != StateHalfOpen {
			t.Fatalf("rejection %v changed state to %v", rej, b.State())
		}
	}
	if err := b.Execute(ctx, returning(nil)); err != nil || b.State() != StateClosed {
		t.Fatalf("probe = %v, state %v", err, b.State())
	}
}

func TestBreakerStaleResultsIgnored(t *testing.T) {
	b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: time.Second})
	ctx := context.Background()
	_ = b.Execute(ctx, func(context.Context) error {
		// While this call runs, another trips the breaker and it moves to
		// half-open.
		_ = b.Execute(ctx, returning(errUnavailable))
		fc.Advance(time.Second)
		if err := b.Execute(ctx, func(context.Context) error {
			if b.State() != StateHalfOpen {
				t.Errorf("state = %v, want half-open", b.State())
			}
			return errUnavailable
		}); !errors.Is(err, errUnavailable) {
			t.Errorf("probe = %v", err)
		}
		return nil // admitted while closed: must not close the breaker
	})
	if b.State() != StateOpen {
		t.Fatalf("state = %v, want open", b.State())
	}
}

func TestBreakerPanics(t *testing.T) {
	ctx := context.Background()
	t.Run("panic in fn is a failure", func(t *testing.T) {
		b, _, _ := newTestBreaker(t, CircuitBreakerConfig{ConsecutiveFailures: 1})
		func() {
			defer func() { _ = recover() }()
			_ = b.Execute(ctx, func(context.Context) error { panic("boom") })
		}()
		if b.State() != StateOpen {
			t.Fatalf("state = %v, want open", b.State())
		}
	})
	t.Run("panic in hook frees the probe", func(t *testing.T) {
		panicking := true
		b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{
			ConsecutiveFailures: 1, OpenDuration: time.Second,
			Hooks: Hooks{OnStateChange: func(c StateChange) {
				if panicking && c.To == StateHalfOpen {
					panic("hook")
				}
			}},
		})
		_ = b.Execute(ctx, returning(errUnavailable))
		fc.Advance(time.Second)
		called := false
		func() {
			defer func() {
				if r := recover(); r != "hook" {
					t.Errorf("recover = %v", r)
				}
			}()
			_ = b.Execute(ctx, func(context.Context) error { called = true; return nil })
		}()
		if called {
			t.Error("fn ran after the hook panicked")
		}
		panicking = false
		if err := b.Execute(ctx, returning(nil)); err != nil {
			t.Fatalf("probe slot leaked: %v", err)
		}
		if b.State() != StateClosed {
			t.Fatalf("state = %v", b.State())
		}
	})
	t.Run("panic in hook after fn records once", func(t *testing.T) {
		b, _, _ := newTestBreaker(t, CircuitBreakerConfig{
			ConsecutiveFailures: 1,
			Hooks:               Hooks{OnStateChange: func(StateChange) { panic("hook") }},
		})
		func() {
			defer func() { _ = recover() }()
			_ = b.Execute(ctx, returning(errUnavailable))
		}()
		if b.State() != StateOpen {
			t.Fatalf("state = %v", b.State())
		}
	})
}

func TestBreakerIsFailure(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{errUnavailable, true},
		{errors.New("unclassified"), true},
		{context.DeadlineExceeded, true},
		{faults.New(faults.Internal, "test.bug", ""), true},
		{errInvalid, false},
		{errLimit, false},
		{faults.New(faults.NotFound, "test.nf", ""), false},
		{faults.New(faults.Auth, "test.auth", ""), false},
		{faults.New(faults.Policy, "test.policy", ""), false},
		{faults.New(faults.Conflict, "test.conflict", ""), false},
		{faults.New(faults.Permanent, "test.perm", ""), false},
	}
	for _, tt := range tests {
		if got := DefaultIsFailure(tt.err); got != tt.want {
			t.Errorf("DefaultIsFailure(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
	b, _, _ := newTestBreaker(t, CircuitBreakerConfig{
		ConsecutiveFailures: 1,
		IsFailure:           func(err error) bool { return errors.Is(err, errInvalid) },
	})
	_ = b.Execute(context.Background(), returning(errUnavailable))
	if b.State() != StateClosed {
		t.Fatal("custom IsFailure ignored")
	}
	_ = b.Execute(context.Background(), returning(errInvalid))
	if b.State() != StateOpen {
		t.Fatal("custom IsFailure ignored")
	}
}

func TestBreakerContextAndNil(t *testing.T) {
	b, _, _ := newTestBreaker(t, CircuitBreakerConfig{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if err := b.Execute(ctx, func(context.Context) error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("Execute = %v, called %v", err, called)
	}
	if err := b.Execute(context.Background(), nil); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Execute(nil) = %v", err)
	}
}

func TestBreakerConcurrent(t *testing.T) {
	b, fc, _ := newTestBreaker(t, CircuitBreakerConfig{ConsecutiveFailures: 3, FailureRatio: 0.5, OpenDuration: time.Millisecond, HalfOpenProbes: 2})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(g), 0))
			for range 500 {
				var err error
				if r.IntN(2) == 0 {
					err = errUnavailable
				}
				_ = b.Execute(context.Background(), returning(err))
				fc.Advance(time.Duration(r.IntN(2)) * time.Millisecond)
			}
		})
	}
	wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.admitted > b.probes || b.admitted < 0 {
		t.Fatalf("admitted = %d", b.admitted)
	}
}

func TestStateString(t *testing.T) {
	for s, want := range map[State]string{StateClosed: "closed", StateOpen: "open", StateHalfOpen: "half_open", State(9): "State(9)"} {
		if got := s.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(s), got, want)
		}
	}
}

func TestNewCircuitBreakerValidation(t *testing.T) {
	tests := []CircuitBreakerConfig{
		{ConsecutiveFailures: -1},
		{ConsecutiveFailures: MaxBreakerCount + 1},
		{FailureRatio: -0.1},
		{FailureRatio: 1.1},
		{FailureRatio: math.NaN()},
		{Window: -1},
		{Window: MaxDurationLimit + 1},
		{WindowBuckets: -1},
		{WindowBuckets: MaxWindowBuckets + 1},
		{Window: 5 * time.Millisecond, WindowBuckets: 10},
		{MinRequests: -1},
		{OpenDuration: -1},
		{OpenDuration: MaxDurationLimit + 1},
		{HalfOpenProbes: -1},
		{HalfOpenProbes: MaxBreakerCount + 1},
	}
	for i, cfg := range tests {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			b, err := NewCircuitBreaker(cfg)
			if b != nil || !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("NewCircuitBreaker(%+v) = %v, %v", cfg, b, err)
			}
		})
	}
}

func TestWindow(t *testing.T) {
	epoch := time.Unix(1000, 0)
	w := newWindow(epoch, 10*time.Second, 10)
	w.add(epoch.Add(-time.Second), true) // before the epoch: bucket 0
	w.add(epoch.Add(500*time.Millisecond), false)
	if total, failed := w.counts(epoch.Add(time.Second)); total != 2 || failed != 1 {
		t.Fatalf("counts = %d, %d", total, failed)
	}
	w.add(epoch.Add(10*time.Second+time.Millisecond), true) // reuses slot 0
	if total, failed := w.counts(epoch.Add(10 * time.Second)); total != 1 || failed != 1 {
		t.Fatalf("counts after wrap = %d, %d", total, failed)
	}
	if total, _ := w.counts(epoch.Add(time.Hour)); total != 0 {
		t.Fatalf("counts after an hour = %d", total)
	}
	w.reset()
	if total, _ := w.counts(epoch.Add(10 * time.Second)); total != 0 {
		t.Fatalf("counts after reset = %d", total)
	}
}

// A bucket starting at s counts while now < s+Window and drops out whole at
// exactly s+Window.
func TestWindowRolloverBoundary(t *testing.T) {
	epoch := time.Unix(1000, 0)
	w := newWindow(epoch, 10*time.Second, 10)
	w.add(epoch.Add(time.Second), true) // bucket 1, starts at +1s
	tests := []struct {
		at   time.Duration
		want int
	}{
		{time.Second, 1},
		{11*time.Second - time.Nanosecond, 1},
		{11 * time.Second, 0},
	}
	for _, tt := range tests {
		if total, _ := w.counts(epoch.Add(tt.at)); total != tt.want {
			t.Errorf("counts at +%v = %d, want %d", tt.at, total, tt.want)
		}
	}
}

func TestWindowSaturates(t *testing.T) {
	epoch := time.Unix(1000, 0)
	w := newWindow(epoch, 10*time.Second, 10)
	w.add(epoch, true)
	w.add(epoch.Add(time.Second), true)
	w.buckets[0].total, w.buckets[0].failure = math.MaxInt, math.MaxInt
	w.add(epoch, true)
	w.buckets[1].total, w.buckets[1].failure = math.MaxInt, math.MaxInt
	total, failed := w.counts(epoch.Add(time.Second))
	if total != math.MaxInt || failed != math.MaxInt || w.buckets[0].total != math.MaxInt {
		t.Fatalf("counts = %d, %d; bucket 0 = %d: overflowed", total, failed, w.buckets[0].total)
	}
}
