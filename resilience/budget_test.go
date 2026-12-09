package resilience

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryBudget(t *testing.T) {
	tests := []struct {
		name     string
		cfg      RetryBudgetConfig
		requests int
		advance  time.Duration
		want     int // retries allowed out of 100 attempts
	}{
		{name: "ratio only", cfg: RetryBudgetConfig{Ratio: 0.1}, requests: 100, want: 10},
		{name: "ratio exact in thousandths", cfg: RetryBudgetConfig{Ratio: 0.001}, requests: 1000, want: 1},
		{name: "burst caps banked retries", cfg: RetryBudgetConfig{Ratio: 1, Burst: 5}, requests: 100, want: 5},
		{name: "min per second only", cfg: RetryBudgetConfig{MinPerSecond: 3}, want: 3},
		{name: "min per second refills", cfg: RetryBudgetConfig{MinPerSecond: 3}, advance: time.Second, want: 3},
		{name: "both", cfg: RetryBudgetConfig{Ratio: 0.5, MinPerSecond: 2}, requests: 10, want: 7},
		{name: "defaults", cfg: RetryBudgetConfig{}, requests: 100, want: 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := newFakeClock()
			tt.cfg.Clock = fc
			b, err := NewRetryBudget(tt.cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tt.advance > 0 {
				// Drain the allowance, then let it refill.
				for b.AllowRetry() {
				}
				fc.Advance(tt.advance)
			}
			for range tt.requests {
				b.RecordRequest()
			}
			got := 0
			for range 100 {
				if b.AllowRetry() {
					got++
				}
			}
			if got != tt.want {
				t.Fatalf("allowed %d retries, want %d", got, tt.want)
			}
			if b.Available() != 0 {
				t.Errorf("Available = %d after draining", b.Available())
			}
		})
	}
}

func TestRetryBudgetConcurrent(t *testing.T) {
	b, err := NewRetryBudget(RetryBudgetConfig{Ratio: 0.5, Burst: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 100 {
				b.RecordRequest()
			}
		})
	}
	wg.Wait()
	if b.Available() != 500 {
		t.Fatalf("Available = %d, want 500", b.Available())
	}
	var allowed atomic.Int64
	for range 10 {
		wg.Go(func() {
			for range 100 {
				if b.AllowRetry() {
					allowed.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 500 {
		t.Fatalf("allowed %d, want 500", allowed.Load())
	}
}

func TestRetryBudgetAcceptsEveryStep(t *testing.T) {
	for i := 0; i <= budgetScale; i++ {
		ratio := float64(i) / budgetScale
		b, err := NewRetryBudget(RetryBudgetConfig{Ratio: ratio, MinPerSecond: 1})
		if err != nil {
			t.Fatalf("Ratio %v rejected: %v", ratio, err)
		}
		if b.deposit != int64(i) {
			t.Fatalf("Ratio %v: deposit %d, want %d", ratio, b.deposit, i)
		}
	}
}

// tickClock advances by step on every Now call, so concurrent callers read
// distinct, increasing times.
type tickClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

func (c *tickClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(c.step)
	return c.now
}

func (c *tickClock) Sleep(ctx context.Context, d time.Duration) error { return ctx.Err() }

// The per-second allowance must hold under concurrency: callers that read
// the clock in one order and reach the limiter in another must not get
// elapsed time credited twice.
func TestRetryBudgetMinPerSecondConcurrent(t *testing.T) {
	for round := range 20 {
		start := time.Unix(0, 0)
		// Half a token per clock read: callers compete for tokens.
		clock := &tickClock{now: start, step: 100 * time.Millisecond}
		b, err := NewRetryBudget(RetryBudgetConfig{MinPerSecond: 5, Clock: clock})
		if err != nil {
			t.Fatal(err)
		}
		var allowed atomic.Int64
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 2000 {
					if b.AllowRetry() {
						allowed.Add(1)
					}
				}
			})
		}
		wg.Wait()
		elapsed := clock.Now().Sub(start)
		if limit := 5 + int64(elapsed.Seconds()*5); allowed.Load() > limit {
			t.Fatalf("round %d: allowed %d retries in %v, at most %d", round, allowed.Load(), elapsed, limit)
		}
	}
}

func TestNewRetryBudgetValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  RetryBudgetConfig
	}{
		{"negative ratio", RetryBudgetConfig{Ratio: -0.1}},
		{"ratio above 1", RetryBudgetConfig{Ratio: 1.5}},
		{"ratio NaN", RetryBudgetConfig{Ratio: math.NaN()}},
		{"ratio too small", RetryBudgetConfig{Ratio: 0.0001}},
		{"ratio between steps", RetryBudgetConfig{Ratio: 0.0015}},
		{"ratio between steps high", RetryBudgetConfig{Ratio: 0.1234}},
		{"negative min", RetryBudgetConfig{MinPerSecond: -1}},
		{"min NaN", RetryBudgetConfig{Ratio: 0.1, MinPerSecond: math.NaN()}},
		{"min too large", RetryBudgetConfig{MinPerSecond: MaxBudgetMinPerSecond * 2}},
		{"burst negative", RetryBudgetConfig{Burst: -1}},
		{"burst too large", RetryBudgetConfig{Burst: MaxBudgetBurst + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := NewRetryBudget(tt.cfg)
			if b != nil || !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("NewRetryBudget = %v, %v", b, err)
			}
		})
	}
}
