package resilience

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Locking rule of this package: no caller code runs under any of its
// locks. Caller code is everything this package does not control: Context
// methods (Done, Deadline, Err, Value), the Clock, hooks, IsFailure, and
// the methods (Error, Is, As, String, ...) of caller-provided errors. A
// critical section only reads and writes the component's own state, and
// learns about the caller's context from a ctxView taken before the lock.
// So a caller that calls back into the component (a Context whose Err
// reads RetryBudget.Available, a Clock that reads KeyedLimiter.Len) can
// never deadlock it, and a callback that cancels the context can never act
// between the locked check and the decision.

// guard is the mutex of a component. It counts the critical sections that
// have ended, so that a caller can read the Clock before locking and tell
// whether the reading went stale while it waited for the lock.
type guard struct {
	mu sync.Mutex
	// seq counts the critical sections that have ended: unlock increments
	// it before releasing mu.
	seq atomic.Uint64
}

// unlock ends a critical section: it counts it in seq, then releases mu.
func (g *guard) unlock() {
	g.seq.Add(1)
	g.mu.Unlock()
}

// maxFreshRounds bounds the optimistic rounds of lockFresh.
const maxFreshRounds = 64

// lockFresh reads the time with read, outside the lock, then takes the
// lock, and returns the reading with the lock held if no other critical
// section ran between the reading and the lock: seq is read before the
// clock and must be unchanged once the lock is held. Then the reading is
// as fresh as if it had been taken under the lock (the gap between the
// reading and the decision is inherent to any check), without running the
// Clock under the lock. A round that was overtaken ends its section and
// starts again. If all maxFreshRounds rounds are overtaken, lockFresh
// returns the last reading with ok false and without the lock: the caller
// must then fail closed, as it cannot show that a deadline has not
// passed, but may use the reading for anything a stale (older) time is
// safe for. If read panics, nothing is locked.
func (g *guard) lockFresh(read func() time.Time) (now time.Time, ok bool) {
	for range maxFreshRounds {
		seq := g.seq.Load()
		now = read()
		g.mu.Lock()
		if g.seq.Load() == seq {
			return now, true
		}
		g.unlock()
	}
	return now, false
}

// ctxView is what a critical section needs to know about a context, taken
// before the lock: its Done channel and its deadline. Under the lock only
// these values are used (a receive from a channel runs no caller code), so
// no Context method runs under a lock.
type ctxView struct {
	done  <-chan struct{} // nil: never done
	dl    time.Time
	hasDL bool
}

// viewOf calls ctx.Done and ctx.Deadline. Call it before the lock and
// before reading the clock, so that a context that ends while the clock is
// read is still seen by the locked check.
func viewOf(ctx context.Context) ctxView {
	v := ctxView{done: ctx.Done()}
	v.dl, v.hasDL = ctx.Deadline()
	return v
}

// stopReason is the outcome of a locked context check.
type stopReason uint8

const (
	notStopped      stopReason = iota
	stoppedDone                // the context's Done channel is closed
	stoppedDeadline            // the deadline is reached by the clock, or cannot be shown not to be
)

// closed reports whether the context's Done channel is closed. It never
// blocks.
func (v ctxView) closed() bool {
	select {
	case <-v.done:
		return true
	default:
		return false
	}
}

// stop is the locked form of contextStop: the work must stop if the
// context is done, or if its deadline is no later than now + wait. It runs
// no caller code.
func (v ctxView) stop(now time.Time, wait time.Duration) stopReason {
	if v.closed() {
		return stoppedDone
	}
	if v.hasDL && v.dl.Sub(now) <= wait {
		return stoppedDeadline
	}
	return notStopped
}

// err returns the error for r, as contextStop would: ctx.Err() if the
// context has ended, otherwise [context.DeadlineExceeded] for a deadline
// reached by the clock. It calls ctx.Err(), so call it after unlocking.
// (A Done channel that is closed while Err returns nil breaks the Context
// contract; it is reported as [context.Canceled].)
func (r stopReason) err(ctx context.Context) error {
	if r == notStopped {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == stoppedDone {
		return context.Canceled
	}
	return context.DeadlineExceeded
}
