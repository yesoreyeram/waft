package resilience

import (
	"context"
	"time"
)

// Clock is the source of time for every type in this package. Inject a fake
// in tests to make retries, cool-downs and rate limits deterministic.
//
// Context deadlines are always measured by the real clock (that is how the
// context package works), and this package compares them with Clock.Now, so
// a production Clock must follow real time. [SystemClock] does.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// Sleep waits for d or until ctx is done, whichever comes first. It
	// returns nil after waiting the full duration and ctx.Err() otherwise.
	// It returns at once, with nil, when d <= 0 and ctx is not done.
	Sleep(ctx context.Context, d time.Duration) error
}

// SystemClock is the real [Clock]. Its zero value is ready to use.
type SystemClock struct{}

// Now returns [time.Now].
func (SystemClock) Now() time.Time { return time.Now() }

// Sleep waits for d or until ctx is done. The timer is stopped before Sleep
// returns, so an early return leaks nothing.
func (SystemClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func clockOrSystem(c Clock) Clock {
	if c == nil {
		return SystemClock{}
	}
	return c
}

// contextStop is the one context check shared by every type in this
// package. It reports whether work for ctx must stop, and returns the error
// to report: ctx.Err() if ctx is done, otherwise
// [context.DeadlineExceeded] if ctx's deadline is no later than now + wait
// (wait 0: the deadline has passed). now is read from the component's Clock
// by the caller, before contextStop, and ctx.Err() is read last, so a
// context that ends during the clock read is seen. The deadline test
// matters because a Clock can be ahead of the context's own timer (a fake
// clock, or a wait that overran): no work is granted after the deadline by
// either measure. It returns nil if the work may go on.
func contextStop(ctx context.Context, now time.Time, wait time.Duration) error {
	reached := false
	if dl, ok := ctx.Deadline(); ok {
		reached = dl.Sub(now) <= wait
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if reached {
		return context.DeadlineExceeded
	}
	return nil
}

// contextStopNow is contextStop with now read from clock, only when ctx has
// a deadline.
func contextStopNow(ctx context.Context, clock Clock, wait time.Duration) error {
	var now time.Time
	if _, ok := ctx.Deadline(); ok {
		now = clock.Now()
	}
	return contextStop(ctx, now, wait)
}
