package resilience

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// trackingParent is a parent Context that counts the child contexts
// attached to it. It implements AfterFunc and hides its own cancelCtx
// (Value returns nil), so context.WithTimeout attaches each child through
// AfterFunc and detaches it (calls stop) when the child is canceled.
type trackingParent struct {
	context.Context
	mu       sync.Mutex
	attached int
}

func (c *trackingParent) Value(any) any { return nil }

func (c *trackingParent) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	c.attached++
	c.mu.Unlock()
	inner := context.AfterFunc(c.Context, f)
	var once sync.Once
	return func() bool {
		once.Do(func() {
			c.mu.Lock()
			c.attached--
			c.mu.Unlock()
		})
		return inner()
	}
}

func (c *trackingParent) live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attached
}

// With an attempt timeout and a parent deadline, the Clock panicking at
// any of Retry's clock calls must not leave an attempt context (and its
// timer) attached to the parent until the parent's deadline.
func TestRetryAttemptContextReleasedOnClockPanic(t *testing.T) {
	for n := 1; ; n++ {
		if n > 50 {
			t.Fatal("Retry never finished without a panic")
		}
		base, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		parent := &trackingParent{Context: base}
		c := &panicClock{inner: newFakeClock()}
		p, _ := newTestPolicy(t, RetryConfig{Clock: c, AttemptTimeout: time.Minute, MaxAttempts: 3})
		c.arm(n)
		calls := 0
		pv := catch(func() {
			_ = Retry(parent, p, func(context.Context) error {
				calls++
				if calls < 3 {
					return errUnavailable
				}
				return nil
			})
		})
		c.disarm()
		live := parent.live()
		cancel()
		if pv == nil {
			if live != 0 {
				t.Fatalf("%d attempt contexts still attached after Retry returned", live)
			}
			if n == 1 {
				t.Fatal("Retry read no clock")
			}
			return
		}
		if pv != clockPanic {
			t.Fatalf("panic %v", pv)
		}
		t.Run(fmt.Sprintf("panic at clock call %d", n), func(t *testing.T) {
			if live != 0 {
				t.Errorf("%d attempt contexts still attached to the parent after the panic", live)
			}
		})
	}
}

// A panic in fn releases its attempt context too.
func TestRetryAttemptContextReleasedOnFnPanic(t *testing.T) {
	base, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	parent := &trackingParent{Context: base}
	p, _ := newTestPolicy(t, RetryConfig{AttemptTimeout: time.Minute})
	var actx context.Context
	pv := catch(func() {
		_ = Retry(parent, p, func(ctx context.Context) error { actx = ctx; panic(hookPanic) })
	})
	if pv != hookPanic {
		t.Fatalf("panic %v", pv)
	}
	if parent.live() != 0 || actx.Err() == nil {
		t.Fatalf("attached %d, attempt ctx err %v: not released", parent.live(), actx.Err())
	}
}
