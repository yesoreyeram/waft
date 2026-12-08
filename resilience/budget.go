package resilience

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Default retry budget settings, used when both Ratio and MinPerSecond of a
// [RetryBudgetConfig] are zero.
const (
	DefaultBudgetRatio        = 0.1
	DefaultBudgetMinPerSecond = 10.0
	DefaultBudgetBurst        = 100
)

// Bounds of [RetryBudgetConfig] values.
const (
	// MaxBudgetMinPerSecond is the largest allowed
	// [RetryBudgetConfig.MinPerSecond].
	MaxBudgetMinPerSecond = 1e6
	// MaxBudgetBurst is the largest allowed [RetryBudgetConfig.Burst].
	MaxBudgetBurst = 1_000_000
)

// budgetScale is the number of internal units per retry token. Ratios are
// stored in integer units so that ten deposits of 0.1 make exactly one
// token.
const budgetScale = 1000

// RetryBudgetConfig configures a [RetryBudget].
type RetryBudgetConfig struct {
	// Ratio is the number of retries earned by each request, from 0 to 1,
	// in steps of 0.001: 0.1 allows one retry per ten requests. Other
	// values, such as 0.0015, are rejected rather than rounded, so the
	// budget never differs from the ratio asked for.
	Ratio float64
	// MinPerSecond is a number of retries per second that is always
	// allowed, even with little traffic, from 0 to [MaxBudgetMinPerSecond].
	// The allowance starts full and holds at most ceil(MinPerSecond)
	// retries, so a cold start can retry at once.
	// If Ratio and MinPerSecond are both zero, they default to
	// [DefaultBudgetRatio] and [DefaultBudgetMinPerSecond].
	MinPerSecond float64
	// Burst is the most retries that can be banked from earlier requests,
	// from 1 to [MaxBudgetBurst]. Default [DefaultBudgetBurst].
	Burst int
	// Clock is the time source for MinPerSecond. Default [SystemClock].
	Clock Clock
}

// RetryBudget limits retries to a fraction of requests, so that retries
// cannot multiply the load on a dependency that is already failing. It is a
// token bucket: every request (each call to [Retry] that uses it) deposits
// Ratio tokens, up to Burst; every retry takes one token. When the bucket
// is empty, a separate allowance of MinPerSecond retries per second still
// lets a trickle of retries through.
//
// Share one budget among all retry policies that call the same dependency.
// It is safe for concurrent use.
type RetryBudget struct {
	mu sync.Mutex
	// seq counts the critical sections that have ended: unlock increments
	// it before releasing mu. A caller that reads it, then the clock, then
	// takes mu and finds it unchanged knows that no other critical section
	// ran in between, so its clock reading is not stale from waiting for
	// the lock (see admitRequest).
	seq      atomic.Uint64
	balance  int64 // in budgetScale units, 0 <= balance <= capacity
	deposit  int64
	capacity int64
	reserve  *allowance // nil when MinPerSecond is 0
	clock    Clock
}

// allowance is the MinPerSecond token bucket. Unlike the token bucket of
// golang.org/x/time/rate it can take a token back at any time, and it never moves its refill time
// backwards, so a clock read out of order cannot credit time twice.
type allowance struct {
	rate   float64 // tokens per second
	burst  float64
	tokens float64
	last   time.Time
}

func (a *allowance) advance(now time.Time) {
	if a.last.IsZero() {
		a.last = now
	}
	if now.After(a.last) {
		a.tokens = min(a.burst, a.tokens+now.Sub(a.last).Seconds()*a.rate)
		a.last = now
	}
}

func (a *allowance) take(now time.Time) bool {
	a.advance(now)
	if a.tokens < 1 {
		return false
	}
	a.tokens--
	return true
}

func (a *allowance) giveBack() { a.tokens = min(a.burst, a.tokens+1) }

// retryToken records where [RetryBudget.allowRetry] took a retry from, so
// that it can be given back.
type retryToken int8

const (
	tokenNone    retryToken = iota // denied: nothing taken
	tokenBanked                    // from the banked balance
	tokenReserve                   // from the MinPerSecond allowance
)

// NewRetryBudget validates cfg and returns a budget. The error has code
// [CodeInvalidConfig].
func NewRetryBudget(cfg RetryBudgetConfig) (*RetryBudget, error) {
	if cfg.Ratio == 0 && cfg.MinPerSecond == 0 {
		cfg.Ratio, cfg.MinPerSecond = DefaultBudgetRatio, DefaultBudgetMinPerSecond
	}
	if cfg.Burst == 0 {
		cfg.Burst = DefaultBudgetBurst
	}
	switch {
	case math.IsNaN(cfg.Ratio) || cfg.Ratio < 0 || cfg.Ratio > 1:
		return nil, invalidConfig("retry budget: Ratio must be between 0 and 1, got %v", cfg.Ratio)
	case math.Abs(cfg.Ratio*budgetScale-math.Round(cfg.Ratio*budgetScale)) > 1e-9:
		// Rounding would silently change the ratio asked for.
		return nil, invalidConfig("retry budget: Ratio must be a multiple of %v, got %v", 1.0/budgetScale, cfg.Ratio)
	case math.IsNaN(cfg.MinPerSecond) || cfg.MinPerSecond < 0 || cfg.MinPerSecond > MaxBudgetMinPerSecond:
		return nil, invalidConfig("retry budget: MinPerSecond must be between 0 and %v, got %v", MaxBudgetMinPerSecond, cfg.MinPerSecond)
	case cfg.Burst < 1 || cfg.Burst > MaxBudgetBurst:
		return nil, invalidConfig("retry budget: Burst must be between 1 and %d, got %d", MaxBudgetBurst, cfg.Burst)
	}
	b := &RetryBudget{
		deposit:  int64(math.Round(cfg.Ratio * budgetScale)),
		capacity: int64(cfg.Burst) * budgetScale,
		clock:    clockOrSystem(cfg.Clock),
	}
	if cfg.MinPerSecond > 0 {
		burst := max(1, math.Ceil(cfg.MinPerSecond))
		b.reserve = &allowance{rate: cfg.MinPerSecond, burst: burst, tokens: burst}
	}
	return b, nil
}

// RecordRequest deposits Ratio tokens for one request. [Retry] calls it
// once per call; call it yourself only in a hand-written retry loop.
func (b *RetryBudget) RecordRequest() {
	b.mu.Lock()
	defer b.unlock()
	b.balance = min(b.balance+b.deposit, b.capacity)
}

// unlock ends a critical section: it counts it in seq, then releases mu.
func (b *RetryBudget) unlock() {
	b.seq.Add(1)
	b.mu.Unlock()
}

// maxAdmitRounds bounds the optimistic rounds of admitRequest.
const maxAdmitRounds = 64

// admitRequest is RecordRequest for [Retry], made atomically with the
// final context check before the first attempt: it deposits the request
// only if, under the budget's lock, ctx is not done and its deadline has
// not passed by clock. It returns the context error that stops the call,
// or nil once the request is deposited.
//
// The clock is user code, so it is read before the lock. A reading taken
// before waiting for the lock may be stale by the time the lock is held;
// to rule that out, each round reads seq, then the clock, then takes the
// lock, and uses the reading only if seq is unchanged, that is, if no
// other critical section ran in between. The guarantee: no deposit is
// made, and no attempt started, on a clock reading taken before another
// caller's critical section. (The gap between the check and fn starting,
// with no contention, is inherent to any check.) Without a deadline no
// clock reading is needed, and one round suffices.
//
// If every one of maxAdmitRounds rounds is overtaken, it fails closed with
// ctx.Err() or [context.DeadlineExceeded], depositing nothing: under such
// contention the deadline cannot be shown not to have passed, and Retry
// already reports DeadlineExceeded when it stops early because the
// deadline is too close.
func (b *RetryBudget) admitRequest(ctx context.Context, clock Clock) error {
	_, hasDeadline := ctx.Deadline()
	for range maxAdmitRounds {
		seq := b.seq.Load()
		var now time.Time
		if hasDeadline {
			now = clock.Now()
		}
		if done, err := b.tryAdmit(ctx, now, hasDeadline, seq); done {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.DeadlineExceeded
}

// tryAdmit is one round of admitRequest. done is false if the clock
// reading may be stale (another critical section ran since seq was read).
func (b *RetryBudget) tryAdmit(ctx context.Context, now time.Time, useNow bool, seq uint64) (done bool, err error) {
	b.mu.Lock()
	defer b.unlock()
	if useNow && b.seq.Load() != seq {
		return false, nil
	}
	if err := contextStop(ctx, now, 0); err != nil {
		return true, err
	}
	b.balance = min(b.balance+b.deposit, b.capacity)
	return true, nil
}

// AllowRetry takes one token and reports whether a retry is allowed.
// [Retry] calls it before each retry.
func (b *RetryBudget) AllowRetry() bool {
	return b.allowRetry() != tokenNone
}

// allowRetry is AllowRetry, reporting where the token came from.
func (b *RetryBudget) allowRetry() retryToken {
	// Read the clock before the lock, so no user code runs under it. A
	// reading made stale by waiting for the lock is older than the true
	// time, so it can only refill the allowance less (stricter, never
	// looser), and the allowance ignores a reading older than one it has
	// used, so readings that reach it out of order cannot credit time
	// twice. No seq check is needed here.
	var now time.Time
	if b.reserve != nil {
		now = b.clock.Now()
	}
	b.mu.Lock()
	defer b.unlock()
	if b.balance >= budgetScale {
		b.balance -= budgetScale
		return tokenBanked
	}
	if b.reserve != nil && b.reserve.take(now) {
		return tokenReserve
	}
	return tokenNone
}

// budgetReservation is a retry token taken for a retry by [Retry]. Unless
// committed (the retry's attempt starts), release gives it back, so a
// retry that does not happen spends nothing.
type budgetReservation struct {
	b *RetryBudget
	t retryToken
}

// reserveRetry is AllowRetry, holding the token in a reservation; held
// reports false if the retry is denied.
func (b *RetryBudget) reserveRetry() budgetReservation {
	return budgetReservation{b: b, t: b.allowRetry()}
}

func (r *budgetReservation) held() bool { return r.t != tokenNone }

func (r *budgetReservation) commit() { r.t = tokenNone }

func (r *budgetReservation) release() {
	if r.b == nil || r.t == tokenNone {
		return
	}
	r.b.giveBack(r.t)
	r.t = tokenNone
}

// giveBack returns a token taken by allowRetry. It needs no clock.
func (b *RetryBudget) giveBack(t retryToken) {
	b.mu.Lock()
	defer b.unlock()
	switch t {
	case tokenBanked:
		b.balance = min(b.balance+budgetScale, b.capacity)
	case tokenReserve:
		b.reserve.giveBack()
	}
}

// Available returns the number of whole retries banked from earlier
// requests, not counting the MinPerSecond allowance.
func (b *RetryBudget) Available() int {
	b.mu.Lock()
	defer b.unlock()
	return int(b.balance / budgetScale)
}
