package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

func newTestLimiter(t *testing.T, cfg KeyedLimiterConfig) (*KeyedLimiter, *fakeClock) {
	t.Helper()
	fc := newFakeClock()
	cfg.Clock = fc
	l, err := NewKeyedLimiter(cfg)
	if err != nil {
		t.Fatalf("NewKeyedLimiter: %v", err)
	}
	return l, fc
}

func TestKeyedLimiterAllow(t *testing.T) {
	var rejections []Rejection
	l, fc := newTestLimiter(t, KeyedLimiterConfig{Name: "api", Rate: 2, Burst: 2,
		Hooks: Hooks{OnReject: func(r Rejection) { rejections = append(rejections, r) }}})
	for i := range 2 {
		if err := l.Allow("tenant-a"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	err := l.Allow("tenant-a")
	if !errors.Is(err, ErrRateLimited) || faults.CategoryOf(err) != faults.Limit {
		t.Fatalf("Allow = %v", err)
	}
	if d, ok := RetryAfterOf(err); !ok || d != 500*time.Millisecond {
		t.Errorf("RetryAfterOf = %v, %v", d, ok)
	}
	if len(rejections) != 1 || rejections[0].Key != "tenant-a" || rejections[0].Name != "api" {
		t.Errorf("rejections = %+v", rejections)
	}
	if got := err.Error(); strings.Contains(got, "tenant-a") {
		t.Errorf("error leaks the key: %q", got)
	}
	// Keys are independent.
	if err := l.Allow("tenant-b"); err != nil {
		t.Fatalf("other key: %v", err)
	}
	// A rejected call does not consume a token.
	fc.Advance(500 * time.Millisecond)
	if err := l.Allow("tenant-a"); err != nil {
		t.Fatalf("after refill: %v", err)
	}
	if err := l.Allow("tenant-a"); err == nil {
		t.Fatal("second call after refill allowed")
	}
}

func TestKeyedLimiterEviction(t *testing.T) {
	t.Run("max keys evicts least recently used", func(t *testing.T) {
		l, _ := newTestLimiter(t, KeyedLimiterConfig{Rate: 1, MaxKeys: 2})
		_ = l.Allow("a")
		_ = l.Allow("b")
		_ = l.Allow("a") // a is now most recently used (and limited)
		_ = l.Allow("c") // evicts b
		if l.Len() != 2 {
			t.Fatalf("Len = %d", l.Len())
		}
		if err := l.Allow("a"); err == nil {
			t.Fatal("a was evicted; want it kept")
		}
		if err := l.Allow("b"); err != nil {
			t.Fatalf("b should have a fresh bucket: %v", err)
		}
	})
	t.Run("idle key kept until its bucket refills", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 0.001, IdleTimeout: time.Minute})
		_ = l.Allow("slow")
		fc.Advance(2 * time.Minute)
		if err := l.Allow("other"); err != nil || l.Len() != 2 {
			t.Fatalf("Len = %d, err %v", l.Len(), err)
		}
		if err := l.Allow("slow"); err == nil {
			t.Fatal("forgetting the key reset its limit")
		}
		fc.Advance(1000 * time.Second)
		_ = l.Allow("other")
		if l.Len() != 1 {
			t.Fatalf("Len = %d, want 1 after refill", l.Len())
		}
	})
	t.Run("idle keys are forgotten", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 1, IdleTimeout: time.Minute})
		for i := range 100 {
			_ = l.Allow(fmt.Sprint(i))
		}
		fc.Advance(30 * time.Second)
		_ = l.Allow("fresh")
		if l.Len() != 101 {
			t.Fatalf("Len = %d, want 101", l.Len())
		}
		fc.Advance(30 * time.Second)
		_ = l.Allow("fresh")
		if l.Len() != 1 {
			t.Fatalf("Len = %d, want 1", l.Len())
		}
	})
}

func TestKeyedLimiterWait(t *testing.T) {
	ctx := context.Background()
	t.Run("waits for a token", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 10})
		if err := l.Wait(ctx, "k"); err != nil {
			t.Fatal(err)
		}
		if err := l.Wait(ctx, "k"); err != nil {
			t.Fatal(err)
		}
		if s := fc.Sleeps(); len(s) != 1 || s[0] != 100*time.Millisecond {
			t.Fatalf("sleeps = %v", s)
		}
	})
	t.Run("longer than MaxWait", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 0.1, MaxWait: time.Second})
		_ = l.Wait(ctx, "k")
		err := l.Wait(ctx, "k")
		if !errors.Is(err, ErrRateLimited) || len(fc.Sleeps()) != 0 {
			t.Fatalf("Wait = %v, sleeps %v", err, fc.Sleeps())
		}
		if d, _ := RetryAfterOf(err); d != 10*time.Second {
			t.Errorf("hint = %v", d)
		}
	})
	t.Run("past the deadline", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 0.5})
		dctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_ = l.Wait(dctx, "k")
		if err := l.Wait(dctx, "k"); !errors.Is(err, ErrRateLimited) || len(fc.Sleeps()) != 0 {
			t.Fatalf("Wait = %v", err)
		}
	})
	t.Run("canceled while waiting returns the token", func(t *testing.T) {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 1})
		cctx, cancel := context.WithCancel(ctx)
		_ = l.Wait(cctx, "k")
		fc.onSleep = func(time.Duration) { cancel() }
		err := l.Wait(cctx, "k")
		if !errors.Is(err, ErrRateLimited) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait = %v", err)
		}
		fc.onSleep = nil
		fc.Advance(time.Second)
		if err := l.Allow("k"); err != nil {
			t.Fatalf("token not returned: %v", err)
		}
	})
	t.Run("done before", func(t *testing.T) {
		l, _ := newTestLimiter(t, KeyedLimiterConfig{Rate: 1})
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := l.Wait(cctx, "k"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) {
			t.Fatalf("Wait = %v", err)
		}
	})
}

// Refused calls must leave no token debt, however they interleave.
func TestKeyedLimiterConcurrentRefusalsLeaveNoDebt(t *testing.T) {
	for round := range 200 {
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 1, Burst: 1, MaxWait: time.Millisecond})
		if err := l.Allow("k"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Go(func() {
				for range 20 {
					if g%2 == 0 {
						_ = l.Allow("k")
					} else {
						_ = l.Wait(context.Background(), "k") // refused: wait > MaxWait
					}
				}
			})
		}
		wg.Wait()
		fc.Advance(time.Second)
		if err := l.Allow("k"); err != nil {
			t.Fatalf("round %d: token debt after refusals: %v", round, err)
		}
	}
}

// A key must not get a fresh bucket because eviction raced with a caller
// taking a token. A key's bucket is replaced only when it is full, so,
// however calls and evictions interleave, at most one call is allowed per
// refill interval with Burst 1.
func TestKeyedLimiterEvictionRace(t *testing.T) {
	for round := range 5000 {
		// One token per 1000s; k is idle and full when the round starts.
		l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 0.001, Burst: 1, IdleTimeout: time.Minute})
		_ = l.Allow("k")
		fc.Advance(1000 * time.Second)
		var got atomic.Int64
		var wg sync.WaitGroup
		wg.Go(func() {
			if l.Allow("k") == nil {
				got.Add(1)
			}
		})
		wg.Go(func() {
			// 10 x 61s: k is idle again each time, but cannot refill.
			for range 10 {
				fc.Advance(61 * time.Second)
				_ = l.Allow("other")
			}
		})
		wg.Wait()
		if l.Allow("k") == nil {
			got.Add(1)
		}
		if got.Load() > 1 {
			t.Fatalf("round %d: %d calls allowed within one refill interval", round, got.Load())
		}
	}
}

func TestKeyedLimiterConcurrent(t *testing.T) {
	l, _ := newTestLimiter(t, KeyedLimiterConfig{Rate: 1, Burst: 10, MaxKeys: 5})
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := map[string]int{}
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				key := fmt.Sprint((g + i) % 3)
				if l.Allow(key) == nil {
					mu.Lock()
					allowed[key]++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	for k, n := range allowed {
		if n != 10 {
			t.Errorf("key %s allowed %d, want burst 10", k, n)
		}
	}
	if l.Len() > 5 {
		t.Fatalf("Len = %d", l.Len())
	}
}

func TestNewKeyedLimiterValidation(t *testing.T) {
	for _, cfg := range []KeyedLimiterConfig{
		{},
		{Rate: -1},
		{Rate: math.NaN()},
		{Rate: math.Inf(1)},
		{Rate: 1, Burst: -1},
		{Rate: 1, Burst: MaxLimiterBurst + 1},
		{Rate: 1, MaxKeys: -1},
		{Rate: 1, MaxKeys: MaxLimiterKeys + 1},
		{Rate: 1, IdleTimeout: -1},
		{Rate: 1, IdleTimeout: MaxDurationLimit + 1},
		{Rate: 1, MaxWait: -1},
		{Rate: 1, MaxWait: MaxDurationLimit + 1},
	} {
		if l, err := NewKeyedLimiter(cfg); l != nil || !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("NewKeyedLimiter(%+v) = %v, %v", cfg, l, err)
		}
	}
}
