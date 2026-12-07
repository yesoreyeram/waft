package resilience

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/testkit"
)

// A Wait that is cancelled while it reads the clock must not evict another
// key: with MaxKeys 1, evicting the exhausted key a would give it a fresh
// bucket.
func TestKeyedLimiterCancelledWaitEvictsNothing(t *testing.T) {
	clock := &cancelOnNow{stillClock: stillClock{now: time.Unix(1000, 0)}}
	l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, MaxKeys: 1, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Allow("a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.arm(cancel) // ctx ends while Wait reads the clock
	if err := l.Wait(ctx, "b"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v, want context.Canceled", err)
	}
	if err := l.Allow("a"); err == nil {
		t.Fatal("cancelled Wait for b evicted a: a got a fresh bucket")
	}
}

// A legitimate new key must not evict a key whose bucket is not full:
// eviction fails closed until a bucket refills.
func TestKeyedLimiterEvictionFailsClosed(t *testing.T) {
	var rejections []Rejection
	l, fc := newTestLimiter(t, KeyedLimiterConfig{Name: "api", Rate: 1, MaxKeys: 1,
		Hooks: Hooks{OnReject: func(r Rejection) { rejections = append(rejections, r) }}})
	if err := l.Allow("a"); err != nil {
		t.Fatal(err)
	}
	err := l.Allow("b")
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Allow(b) = %v, want refused while a is not full", err)
	}
	if d, ok := RetryAfterOf(err); !ok || d != time.Second {
		t.Errorf("hint = %v, %v; want 1s", d, ok)
	}
	if strings.Contains(err.Error(), `"b"`) || len(rejections) != 1 || rejections[0].Key != "b" {
		t.Errorf("err %q, rejections %+v", err, rejections)
	}
	err = l.Wait(context.Background(), "b")
	if !errors.Is(err, ErrRateLimited) || len(fc.Sleeps()) != 0 {
		t.Fatalf("Wait(b) = %v, sleeps %v; want refused at once", err, fc.Sleeps())
	}
	if err := l.Allow("a"); err == nil {
		t.Fatal("a got a fresh bucket")
	}
	fc.Advance(time.Second) // a is full again: forgetting it loses nothing
	if err := l.Allow("b"); err != nil {
		t.Fatalf("Allow(b) after a refilled: %v", err)
	}
	if l.Len() != 1 {
		t.Fatalf("Len = %d", l.Len())
	}
}

// Wait must not grant a token at once when the limiter's Clock is past
// ctx's deadline, even though ctx itself is not done yet.
func TestKeyedLimiterWaitImmediateGrantPastDeadline(t *testing.T) {
	fc := testkit.NewFakeClock(time.Now())
	l, err := NewKeyedLimiter(KeyedLimiterConfig{Rate: 1, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	fc.Advance(2 * time.Hour)
	if err := l.Wait(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want context.DeadlineExceeded", err)
	}
	if l.Len() != 0 {
		t.Errorf("Len = %d: Wait touched a key past the deadline", l.Len())
	}
	if err := l.Allow("k"); err != nil {
		t.Fatalf("Wait took the token: %v", err)
	}
}

// When the Clock passes ctx's deadline during the wait, Wait must not
// grant the token, and must give it back.
func TestKeyedLimiterWaitGrantAfterSleepPastDeadline(t *testing.T) {
	l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 0.0001, MaxWait: 3 * time.Hour})
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	// The token is due in 10000s; the deadline is 60s after that, and the
	// wait overruns it by 60s.
	ctx, cancel := context.WithDeadline(context.Background(), fc.Now().Add(10060*time.Second))
	defer cancel()
	fc.onSleep = func(time.Duration) { fc.Advance(120 * time.Second) }
	err := l.Wait(ctx, "k")
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Wait = %v, want rate_limited wrapping DeadlineExceeded", err)
	}
	if ctx.Err() != nil {
		t.Fatal("test bug: ctx ended in real time")
	}
	if err := l.Allow("k"); err != nil {
		t.Fatalf("token not given back: %v", err)
	}
}

// A Clock that panics while Wait holds a reservation must not leak the
// token: the panic propagates and the reservation is cancelled.
func TestKeyedLimiterWaitClockPanicReleasesToken(t *testing.T) {
	l, fc := newTestLimiter(t, KeyedLimiterConfig{Rate: 1})
	if err := l.Allow("k"); err != nil {
		t.Fatal(err)
	}
	fc.onSleep = func(time.Duration) { panic(hookPanic) }
	if pv := catch(func() { _ = l.Wait(context.Background(), "k") }); pv != hookPanic {
		t.Fatalf("panic %v, want %v", pv, hookPanic)
	}
	fc.onSleep = nil
	fc.Advance(time.Second)
	if err := l.Allow("k"); err != nil {
		t.Fatalf("the panicking Wait kept its token: %v", err)
	}
}

// The breaker must not call fn once its Clock is past ctx's deadline.
func TestBreakerExecutePastClockDeadline(t *testing.T) {
	fc := testkit.NewFakeClock(time.Now())
	b, err := NewCircuitBreaker(CircuitBreakerConfig{Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	fc.Advance(2 * time.Hour)
	called := false
	err = b.Execute(ctx, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("Execute = %v, called %v", err, called)
	}
}
