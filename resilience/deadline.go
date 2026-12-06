package resilience

import (
	"context"
	"time"
)

// WithMargin returns a copy of ctx whose deadline is margin earlier than
// ctx's, leaving the caller time to clean up or report a partial result
// before its own deadline. If ctx has no deadline, the copy has none
// either. A negative margin is treated as zero: WithMargin never extends a
// deadline. If the shortened deadline has already passed, the returned
// context is already done with [context.DeadlineExceeded]. Call cancel to
// release resources, as with [context.WithDeadline].
func WithMargin(ctx context.Context, margin time.Duration) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, dl.Add(-max(margin, 0)))
}

// WithAttemptTimeout returns a copy of ctx with a deadline of now + d for
// one attempt of an operation. The parent's deadline still applies, so the
// result is the earlier of the two: a per-attempt timeout never extends the
// overall deadline. A non-positive d returns a copy with only the parent's
// deadline. Call cancel to release resources.
func WithAttemptTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// Remaining returns the time left before ctx's deadline, measured with
// clock (nil means [SystemClock]), and whether ctx has a deadline. The
// result is never negative.
func Remaining(ctx context.Context, clock Clock) (time.Duration, bool) {
	dl, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return max(dl.Sub(clockOrSystem(clock).Now()), 0), true
}
