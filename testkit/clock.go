package testkit

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"
)

// Clock tells the time and waits. Code that retries, times out or caches
// takes a Clock so tests can replace the real clock with a [FakeClock].
//
// Consumers are encouraged to declare the smaller interface they need (for
// example only Now) and accept any value that implements it.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a timer that sends the current time on its channel
	// once d has elapsed.
	NewTimer(d time.Duration) Timer
	// After is shorthand for NewTimer(d).C().
	After(d time.Duration) <-chan time.Time
	// Sleep waits for d to elapse or for ctx to be done, whichever comes
	// first. It returns ctx.Err() if ctx ended the wait, and nil otherwise.
	Sleep(ctx context.Context, d time.Duration) error
}

// Timer is a single event created by [Clock.NewTimer]. Its semantics match
// [time.Timer] since Go 1.23: a timer is active until its time is received
// from C or it is stopped, and after Stop or Reset no stale time is received.
type Timer interface {
	// C returns the channel on which the time is delivered.
	C() <-chan time.Time
	// Stop prevents the timer from firing and discards a time that was not
	// received yet. It returns false if the time had already been received
	// or the timer had been stopped.
	Stop() bool
	// Reset changes the timer to fire after d, discarding a time that was
	// not received yet. It returns true if the timer was active.
	Reset(d time.Duration) bool
}

// RealClock is a [Clock] backed by the time package. The zero value is ready
// to use.
type RealClock struct{}

// Now returns [time.Now].
func (RealClock) Now() time.Time { return time.Now() }

// NewTimer returns a [Timer] backed by [time.NewTimer].
func (RealClock) NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }

// After returns [time.After].
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Sleep waits for d or until ctx is done.
func (c RealClock) Sleep(ctx context.Context, d time.Duration) error {
	return sleep(ctx, c, d)
}

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time        { return r.t.C }
func (r realTimer) Stop() bool                 { return r.t.Stop() }
func (r realTimer) Reset(d time.Duration) bool { return r.t.Reset(d) }

// sleep implements Clock.Sleep on top of NewTimer for both clocks.
func sleep(ctx context.Context, c Clock, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := c.NewTimer(d)
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	}
}

// FakeClock is a [Clock] whose time moves only when the test calls
// [FakeClock.Advance] or [FakeClock.Set]. Timers fire in deadline order (ties
// in creation order, even after [Timer.Reset]) during those calls, so tests are deterministic.
//
// A FakeClock is safe for concurrent use. Create one with [NewFakeClock].
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	seq     uint64
	timers  []*fakeTimer
	changed chan struct{} // closed and replaced whenever timers change
}

// NewFakeClock returns a FakeClock set to start.
func NewFakeClock(start time.Time) *FakeClock {
	return &FakeClock{now: start, changed: make(chan struct{})}
}

// Now returns the fake current time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer returns a timer that fires once the fake time reaches Now()+d.
// A timer with d <= 0 fires immediately.
func (c *FakeClock) NewTimer(d time.Duration) Timer {
	t := &fakeTimer{clock: c, ch: make(chan time.Time, 1)}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t.seq = c.seq // fixed at creation, so ties stay in creation order after Reset
	c.schedule(t, d)
	return t
}

// After is shorthand for NewTimer(d).C().
func (c *FakeClock) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

// Sleep blocks until the fake time has advanced by d or ctx is done.
func (c *FakeClock) Sleep(ctx context.Context, d time.Duration) error {
	return sleep(ctx, c, d)
}

// Advance moves the fake time forward by d and fires, in order, every timer
// whose deadline is reached. A negative d is treated as zero.
func (c *FakeClock) Advance(d time.Duration) {
	if d < 0 {
		d = 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moveTo(c.now.Add(d))
}

// Set moves the fake time to t and fires, in order, every timer whose
// deadline is reached. Setting a time before Now() is ignored, because time
// never goes backwards.
func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moveTo(t)
}

// moveTo moves the fake time to t, firing due timers in order. A t before
// the current time is ignored. The caller holds c.mu.
func (c *FakeClock) moveTo(t time.Time) {
	if t.Before(c.now) {
		return
	}
	// Fire the due prefix in order, then remove it in one step. fire only
	// sends on a buffered channel, so it cannot change c.timers. slices.Delete
	// clears the freed slots, so fired timers are not kept alive.
	due := 0
	for due < len(c.timers) && !c.timers[due].when.After(t) {
		c.now = c.timers[due].when
		c.timers[due].fire(c.now)
		due++
	}
	c.timers = slices.Delete(c.timers, 0, due)
	c.now = t
	c.notify()
}

// Timers returns the number of timers that are waiting to fire. Tests use it
// to know that the code under test has started to wait.
func (c *FakeClock) Timers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// WaitForTimers blocks until at least n timers are waiting to fire, or until
// ctx is done. It lets a test advance the clock only after the goroutine
// under test has called Sleep, After or NewTimer.
func (c *FakeClock) WaitForTimers(ctx context.Context, n int) error {
	for {
		c.mu.Lock()
		count, changed := len(c.timers), c.changed
		c.mu.Unlock()
		if count >= n {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// schedule adds t to the pending timers, or fires it at once if d <= 0.
// The caller holds c.mu.
func (c *FakeClock) schedule(t *fakeTimer, d time.Duration) {
	if d <= 0 {
		t.fire(c.now)
		return
	}
	t.when = c.now.Add(d)
	i := sort.Search(len(c.timers), func(i int) bool {
		o := c.timers[i]
		return o.when.After(t.when) || (o.when.Equal(t.when) && o.seq > t.seq)
	})
	c.timers = append(c.timers, nil)
	copy(c.timers[i+1:], c.timers[i:])
	c.timers[i] = t
	c.notify()
}

// remove deletes t from the pending timers and reports whether it was
// there. The caller holds c.mu.
func (c *FakeClock) remove(t *fakeTimer) bool {
	for i, o := range c.timers {
		if o == t {
			c.timers = slices.Delete(c.timers, i, i+1) // clears the freed slot
			c.notify()
			return true
		}
	}
	return false
}

// notify wakes WaitForTimers callers. The caller holds c.mu.
func (c *FakeClock) notify() {
	close(c.changed)
	c.changed = make(chan struct{})
}

type fakeTimer struct {
	clock *FakeClock
	ch    chan time.Time
	when  time.Time
	seq   uint64
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	removed := t.clock.remove(t)
	drained := t.drain()
	return removed || drained
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	removed := t.clock.remove(t)
	drained := t.drain()
	t.clock.schedule(t, d)
	return removed || drained
}

// drain discards a time that has fired but was not received, and reports
// whether there was one. Like [time.Timer] since Go 1.23, such a timer still
// counts as active, and no stale time is received after Stop or Reset.
func (t *fakeTimer) drain() bool {
	select {
	case <-t.ch:
		return true
	default:
		return false
	}
}

// fire delivers now without blocking; the channel has a buffer of one.
func (t *fakeTimer) fire(now time.Time) {
	select {
	case t.ch <- now:
	default:
	}
}
