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
