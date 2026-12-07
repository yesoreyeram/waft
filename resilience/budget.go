package resilience

import (
	"math"
	"sync"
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
	mu       sync.Mutex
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
	defer b.mu.Unlock()
	b.balance = min(b.balance+b.deposit, b.capacity)
}

// depositReservation is a request deposited by [Retry] before its first
// attempt. Unless committed (the attempt starts), release takes the
// deposit back, so a call that stops first earns nothing. Tokens spent
// meanwhile are not taken back, so the budget can only become stricter.
type depositReservation struct {
	b     *RetryBudget
	units int64
}

// reserveRequest is RecordRequest for [Retry]: it deposits only if live
// reports true once the lock is held, so a call abandoned while waiting
// for the lock earns nothing. live reads the policy's Clock; it runs
// before any change and the unlock is deferred, so a panicking Clock
// leaves the budget unchanged and unlocked.
func (b *RetryBudget) reserveRequest(live func() bool) depositReservation {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !live() {
		return depositReservation{}
	}
	added := min(b.deposit, b.capacity-b.balance)
	b.balance += added
	return depositReservation{b: b, units: added}
}

func (r *depositReservation) commit() { r.units = 0 }

func (r *depositReservation) release() {
	if r.b == nil || r.units == 0 {
		return
	}
	r.b.takeBack(r.units)
	r.units = 0
}

func (b *RetryBudget) takeBack(units int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.balance -= min(units, b.balance)
}

// AllowRetry takes one token and reports whether a retry is allowed.
// [Retry] calls it before each retry.
func (b *RetryBudget) AllowRetry() bool {
	return b.allowRetry() != tokenNone
}

// allowRetry is AllowRetry, reporting where the token came from.
func (b *RetryBudget) allowRetry() retryToken {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.balance >= budgetScale {
		b.balance -= budgetScale
		return tokenBanked
	}
	// Read the clock and decide in one critical section, so the
	// allowance sees time in order. The clock is read before the
	// allowance changes and the unlock is deferred, so a panicking Clock
	// leaves the budget unchanged and unlocked.
	if b.reserve != nil && b.reserve.take(b.clock.Now()) {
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
	defer b.mu.Unlock()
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
	defer b.mu.Unlock()
	return int(b.balance / budgetScale)
}
