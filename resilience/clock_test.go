package resilience

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeClock is a deterministic Clock: Sleep advances the time at once
// instead of blocking. onSleep, if set, runs first and may cancel a
// context to simulate a cancellation during the wait.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	sleeps  []time.Duration
	onSleep func(d time.Duration)
}

// newFakeClock starts at the real current time, so that context deadlines,
// which are always real, can be compared with it.
func newFakeClock() *fakeClock { return &fakeClock{now: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.onSleep != nil {
		c.onSleep(d)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(max(d, 0))
	return nil
}

func (c *fakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

func TestSystemClock(t *testing.T) {
	var c SystemClock
	if c.Now().IsZero() {
		t.Fatal("Now returned the zero time")
	}
	tests := []struct {
		name    string
		cancel  bool
		d       time.Duration
		wantErr error
	}{
		{name: "short sleep", d: time.Millisecond},
		{name: "zero", d: 0},
		{name: "negative", d: -time.Second},
		{name: "canceled before", cancel: true, d: time.Hour, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			if err := c.Sleep(ctx, tt.d); !errors.Is(err, tt.wantErr) {
				t.Fatalf("Sleep = %v, want %v", err, tt.wantErr)
			}
		})
	}
	t.Run("canceled during", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		start := time.Now()
		if err := c.Sleep(ctx, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Sleep = %v, want deadline exceeded", err)
		}
		if time.Since(start) > time.Minute {
			t.Fatal("Sleep did not return when the context ended")
		}
	})
}

func TestClockOrSystem(t *testing.T) {
	if _, ok := clockOrSystem(nil).(SystemClock); !ok {
		t.Fatal("nil clock is not SystemClock")
	}
	fc := newFakeClock()
	if clockOrSystem(fc) != Clock(fc) {
		t.Fatal("clock not kept")
	}
}
