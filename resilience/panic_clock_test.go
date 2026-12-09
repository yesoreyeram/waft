package resilience

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// panicClock wraps a fakeClock and panics on the nth call to Now or Sleep
// (counting both from 1); n 0 never panics.
type panicClock struct {
	inner *fakeClock
	mu    sync.Mutex
	n     int
	calls int
}

const clockPanic = "clock panic"

func (c *panicClock) tick() {
	c.mu.Lock()
	c.calls++
	fire := c.n > 0 && c.calls == c.n
	c.mu.Unlock()
	if fire {
		panic(clockPanic)
	}
}

func (c *panicClock) Now() time.Time {
	c.tick()
	return c.inner.Now()
}

func (c *panicClock) Sleep(ctx context.Context, d time.Duration) error {
	c.tick()
	return c.inner.Sleep(ctx, d)
}

// arm makes the nth call from now on panic.
func (c *panicClock) arm(n int) {
	c.mu.Lock()
	c.n, c.calls = n, 0
	c.mu.Unlock()
}

func (c *panicClock) disarm() { c.arm(0) }

// within runs f and fails the test if it does not return in time: a
// mutex left locked by a panic would block it forever.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked: a lock was left held", what)
	}
}

// Every public operation, with the Clock panicking at each of its calls in
// turn: the panic propagates, no lock stays held, nothing reserved leaks
// and a follow-up call with a good clock behaves normally.
func TestPanickingClockAtEveryCall(t *testing.T) {
	type scenario struct {
		// op runs the operation under test with the armed clock.
		op func()
		// check runs with the clock disarmed and asserts the follow-up.
		check func(t *testing.T)
	}
	tests := []struct {
		name  string
		build func(t *testing.T, c *panicClock) scenario
	}{
		{
			name: "KeyedLimiter.Allow",
			build: func(t *testing.T, c *panicClock) scenario {
				l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				return scenario{
					op: func() { _ = l.Allow("k") },
					check: func(t *testing.T) {
						// The panic came before any token was taken.
						within(t, "Allow", func() {
							if err := l.Allow("k"); err != nil {
								t.Errorf("Allow = %v: a token leaked", err)
							}
						})
					},
				}
			},
		},
		{
			name: "KeyedLimiter.Wait for a token",
			build: func(t *testing.T, c *panicClock) scenario {
				l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				c.disarm()
				if err := l.Allow("k"); err != nil { // empty the bucket
					t.Fatal(err)
				}
				return scenario{
					op: func() { _ = l.Wait(context.Background(), "k") },
					check: func(t *testing.T) {
						// Whatever Wait reserved was given back: one
						// refill later, a token is available.
						c.inner.Advance(time.Second)
						within(t, "Allow", func() {
							if err := l.Allow("k"); err != nil {
								t.Errorf("Allow = %v: the reserved token leaked", err)
							}
						})
						within(t, "Len", func() { _ = l.Len() })
					},
				}
			},
		},
		{
			name: "CircuitBreaker.Execute, closed",
			build: func(t *testing.T, c *panicClock) scenario {
				b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 2, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				t.Cleanup(cancel)
				return scenario{
					op: func() {
						_ = b.Execute(ctx, func(context.Context) error { return errUnavailable })
					},
					check: func(t *testing.T) {
						within(t, "Execute", func() {
							if err := b.Execute(ctx, func(context.Context) error { return nil }); err != nil {
								t.Errorf("Execute = %v", err)
							}
						})
						if s := b.State(); s != StateClosed {
							t.Errorf("state %v", s)
						}
					},
				}
			},
		},
		{
			name: "CircuitBreaker.Execute, half-open probe",
			build: func(t *testing.T, c *panicClock) scenario {
				b, err := NewCircuitBreaker(CircuitBreakerConfig{ConsecutiveFailures: 1, OpenDuration: time.Second, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				c.disarm()
				_ = b.Execute(context.Background(), func(context.Context) error { return errUnavailable })
				c.inner.Advance(2 * time.Second) // probes are let through
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				t.Cleanup(cancel)
				return scenario{
					op: func() {
						_ = b.Execute(ctx, func(context.Context) error { return nil })
					},
					check: func(t *testing.T) {
						// The probe slot (HalfOpenProbes 1) is free, or the
						// probe was recorded: a live success closes it.
						within(t, "Execute", func() {
							if err := b.Execute(ctx, func(context.Context) error { return nil }); err != nil {
								t.Errorf("Execute = %v: the probe slot leaked", err)
							}
						})
						if s := b.State(); s != StateClosed {
							t.Errorf("state %v, want closed", s)
						}
					},
				}
			},
		},
		{
			name: "RetryBudget.AllowRetry (per-second allowance)",
			build: func(t *testing.T, c *panicClock) scenario {
				budget, err := NewRetryBudget(RetryBudgetConfig{MinPerSecond: 1, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				return scenario{
					op: func() { _ = budget.AllowRetry() },
					check: func(t *testing.T) {
						within(t, "AllowRetry", func() {
							if !budget.AllowRetry() {
								t.Error("allowance token leaked")
							}
						})
					},
				}
			},
		},
		{
			name: "Retry with a budget",
			build: func(t *testing.T, c *panicClock) scenario {
				// Policy and budget share the panicking clock. The
				// allowance holds one token; banked deposits are too small
				// to pay for a retry.
				budget, err := NewRetryBudget(RetryBudgetConfig{Ratio: 0.001, MinPerSecond: 1, Clock: c})
				if err != nil {
					t.Fatal(err)
				}
				p, _ := newTestPolicy(t, RetryConfig{Clock: c, MaxAttempts: 3, InitialDelay: time.Millisecond, Budget: budget})
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				t.Cleanup(cancel)
				return scenario{
					op: func() {
						calls := 0
						_ = Retry(ctx, p, func(context.Context) error {
							calls++
							if calls == 1 {
								return errUnavailable
							}
							return nil
						})
					},
					check: func(t *testing.T) {
						// Every clock call precedes the second attempt, so
						// the retry never happened: its token is back.
						within(t, "AllowRetry", func() {
							if !budget.AllowRetry() {
								t.Error("the retry's token leaked")
							}
						})
						if n := budget.Available(); n != 0 {
							t.Errorf("Available = %d", n)
						}
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for n := 1; ; n++ {
				if n > 50 {
					t.Fatal("operation never finished without a panic")
				}
				c := &panicClock{inner: newFakeClock()}
				s := tt.build(t, c)
				c.arm(n)
				var pv any
				within(t, fmt.Sprintf("operation (panic at call %d)", n), func() { pv = catch(s.op) })
				c.disarm()
				if pv == nil {
					if n == 1 {
						t.Fatal("operation reads no clock")
					}
					return // n is past the operation's last clock call
				}
				if pv != clockPanic {
					t.Fatalf("panic %v", pv)
				}
				t.Run(fmt.Sprintf("panic at clock call %d", n), s.check)
			}
		})
	}
}
