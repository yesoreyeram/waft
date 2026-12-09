package resilience

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// halfOpenBreaker returns a breaker (HalfOpenProbes 1) that the next
// admitted call moves to half-open, with its clock.
func halfOpenBreaker(t *testing.T, isFailure func(error) bool) (*CircuitBreaker, *cancelOnNow) {
	t.Helper()
	clock := &cancelOnNow{stillClock: stillClock{now: time.Unix(1000, 0)}}
	b, err := NewCircuitBreaker(CircuitBreakerConfig{
		ConsecutiveFailures: 1, OpenDuration: time.Second, IsFailure: isFailure, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
	clock.now = clock.now.Add(2 * time.Second)
	return b, clock
}

// assertProbeFreedNotClosed checks that the breaker is still half-open and
// that its single probe slot is free: a live success is admitted and
// closes it.
func assertProbeFreedNotClosed(t *testing.T, b *CircuitBreaker) {
	t.Helper()
	if s := b.State(); s != StateHalfOpen {
		t.Fatalf("state %v, want half_open: a canceled call was counted", s)
	}
	if err := b.Execute(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("live probe: %v: the probe slot leaked", err)
	}
	if s := b.State(); s != StateClosed {
		t.Fatalf("state %v after a live success, want closed", s)
	}
}

// Copilot's first scenario: the context is canceled inside IsFailure,
// which then calls the error a success. The canceled call must not close
// the half-open breaker.
func TestBreakerCanceledInsideIsFailure(t *testing.T) {
	var cancel context.CancelFunc
	b, _ := halfOpenBreaker(t, func(err error) bool {
		if cancel == nil {
			return true // while tripping the breaker
		}
		cancel()
		return false // not a failure: a success, unless canceled
	})
	ctx, c := context.WithCancel(context.Background())
	defer c()
	cancel = c
	errNotFound := errors.New("not found")
	if err := b.Execute(ctx, func(context.Context) error { return errNotFound }); err != errNotFound {
		t.Fatalf("Execute = %v", err)
	}
	cancel = nil
	assertProbeFreedNotClosed(t, b)
}

// The same with the cancellation inside the clock read that records the
// outcome.
func TestBreakerCanceledInsideCompletionClock(t *testing.T) {
	b, clock := halfOpenBreaker(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := b.Execute(ctx, func(context.Context) error {
		clock.arm(cancel) // the next clock read, at completion, cancels
		return nil
	})
	if err != nil {
		t.Fatalf("Execute = %v", err)
	}
	assertProbeFreedNotClosed(t, b)
}

// A deadline that passes inside IsFailure is not a cancellation: the
// failure still counts.
func TestBreakerDeadlineInsideIsFailureStillCounts(t *testing.T) {
	b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, Clock: newFakeClock(),
		IsFailure: func(error) bool { time.Sleep(20 * time.Millisecond); return true }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_ = b.Execute(ctx, func(context.Context) error { return errUnavailable })
	if s := b.State(); s != StateOpen {
		t.Fatalf("state %v, want open", s)
	}
}

// budgetPause is a policy clock that blocks once, on its first read made
// while the budget's lock is free, until released: a call paused in its
// final context check before the first attempt.
type budgetPause struct {
	budget  *RetryBudget
	now     time.Time
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (c *budgetPause) Now() time.Time {
	if c.budget.mu.TryLock() { // not inside the budget's critical section
		c.budget.mu.Unlock()
		c.once.Do(func() {
			close(c.reached)
			<-c.release
		})
	}
	return c.now
}

func (c *budgetPause) Sleep(ctx context.Context, d time.Duration) error { return ctx.Err() }

// Copilot's second scenario: with Ratio 1 and no per-second allowance, A
// pauses in its final check before its first attempt. B must not be able
// to spend a deposit for A, and once A is canceled the budget holds
// exactly what started requests earned.
func TestBudgetDepositInvisibleUntilAttemptStarts(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	pause := &budgetPause{budget: budget, now: time.Now(), reached: make(chan struct{}), release: make(chan struct{})}
	pa, _ := newTestPolicy(t, RetryConfig{Clock: pause, Budget: budget, MaxAttempts: 3})
	pb, _ := newTestPolicy(t, RetryConfig{Budget: budget, MaxAttempts: 3})

	ctxA, cancelA := context.WithTimeout(context.Background(), time.Hour) // a deadline, so the clock is read
	defer cancelA()
	callsA := 0
	doneA := make(chan error, 1)
	go func() {
		doneA <- Retry(ctxA, pa, func(context.Context) error { callsA++; return errUnavailable })
	}()
	select {
	case <-pause.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("A never reached its final check")
	}

	callsB := 0
	errB := Retry(context.Background(), pb, func(context.Context) error { callsB++; return errUnavailable })
	if callsB != 2 || !errors.Is(errB, ErrRetryBudgetExhausted) {
		t.Errorf("B made %d calls (%v); want 2: one retry, paid by its own request only", callsB, errB)
	}

	cancelA()
	close(pause.release)
	if err := <-doneA; !errors.Is(err, context.Canceled) || callsA != 0 {
		t.Fatalf("A = %v after %d calls", err, callsA)
	}
	if n := budget.Available(); n != 0 {
		t.Errorf("Available = %d, want 0", n)
	}
}

// readSignalClock is a fakeClock that reports its first Now call.
type readSignalClock struct {
	*fakeClock
	once sync.Once
	read chan struct{}
}

func (c *readSignalClock) Now() time.Time {
	t := c.fakeClock.Now()
	c.once.Do(func() { close(c.read) })
	return t
}

// Copilot's scenario: A reads the clock for its final check, then waits
// for the budget's lock while another caller holds it, and meanwhile the
// clock passes A's deadline (ctx itself is not done). A must not use the
// stale reading: no deposit, and fn is not called.
func TestBudgetAdmissionStaleClockAfterContention(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	clock := &readSignalClock{fakeClock: newFakeClock(), read: make(chan struct{})}
	p, _ := newTestPolicy(t, RetryConfig{Clock: clock, Budget: budget})
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	release := holdBudgetLock(budget) // B is in a critical section
	calls := 0
	done := make(chan error, 1)
	go func() { done <- Retry(ctx, p, func(context.Context) error { calls++; return nil }) }()
	select {
	case <-clock.read: // A has its reading; it now waits for the lock
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("A never read the clock")
	}
	clock.Advance(2 * time.Hour) // past A's deadline, while B holds the lock
	release()

	err = <-done
	if calls != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Retry = %v after %d calls; want DeadlineExceeded and no call", err, calls)
	}
	if ctx.Err() != nil {
		t.Fatal("test bug: ctx ended in real time")
	}
	if n := budget.Available(); n != 0 {
		t.Errorf("Available = %d: A deposited on a stale reading", n)
	}
}

// Under contention that never lets a reading through, admission fails
// closed: nothing is deposited.
func TestBudgetAdmissionFailsClosedUnderContention(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Every clock read is followed by another caller's critical section.
	clock := &contendingClock{budget: budget, now: time.Now()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	if err := budget.admitRequest(ctx, clock); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("admitRequest = %v", err)
	}
	if clock.reads != maxFreshRounds {
		t.Errorf("%d rounds, want %d", clock.reads, maxFreshRounds)
	}
	if n := budget.Available(); n != 0 {
		t.Errorf("Available = %d", n)
	}
	// Without contention, the next call is admitted at once.
	if err := budget.admitRequest(ctx, newFakeClock()); err != nil || budget.Available() != 1 {
		t.Fatalf("admitRequest = %v, Available %d", err, budget.Available())
	}
}

// contendingClock runs another caller's critical section on the budget
// after every reading.
type contendingClock struct {
	budget *RetryBudget
	now    time.Time
	reads  int
}

func (c *contendingClock) Now() time.Time {
	c.reads++
	_ = c.budget.Available()
	return c.now
}

func (c *contendingClock) Sleep(ctx context.Context, d time.Duration) error { return ctx.Err() }

// A call canceled inside the policy clock read of its final check deposits
// nothing.
func TestRetryCanceledInsideFinalCheckDepositsNothing(t *testing.T) {
	budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 1})
	if err != nil {
		t.Fatal(err)
	}
	clock := &cancelOnNow{stillClock: stillClock{now: time.Now()}}
	p, _ := newTestPolicy(t, RetryConfig{Clock: clock, Budget: budget})
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	clock.arm(cancel)
	calls := 0
	if err := Retry(ctx, p, func(context.Context) error { calls++; return nil }); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("Retry = %v, calls %d", err, calls)
	}
	if n := budget.Available(); n != 0 {
		t.Errorf("Available = %d, want 0", n)
	}
}

// A Wait canceled inside the clock read that ends its wait gives the token
// back.
func TestKeyedLimiterCanceledInsideFinishClock(t *testing.T) {
	clock := &cancelOnNow{stillClock: stillClock{now: time.Unix(1000, 0)}}
	l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.onSleep = func() {
		clock.now = clock.now.Add(time.Second) // the token is due
		clock.arm(cancel)                      // the clock read after the wait cancels
	}
	if err := l.Wait(ctx, "k"); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Wait = %v", err)
	}
	if err := l.Allow("k"); err != nil {
		t.Fatalf("token not given back: %v", err)
	}
}
