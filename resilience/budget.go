package resilience

import (
	"context"
	"math"
	"sync"

	"golang.org/x/time/rate"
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
	reserve  *rate.Limiter // nil when MinPerSecond is 0
	clock    Clock
}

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
		burst := max(1, int(math.Ceil(cfg.MinPerSecond)))
		b.reserve = rate.NewLimiter(rate.Limit(cfg.MinPerSecond), burst)
	}
	return b, nil
}

// RecordRequest deposits Ratio tokens for one request. [Retry] calls it
// once per call; call it yourself only in a hand-written retry loop.
func (b *RetryBudget) RecordRequest() {
	b.mu.Lock()
	b.balance = min(b.balance+b.deposit, b.capacity)
	b.mu.Unlock()
}

// recordRequest is RecordRequest for [Retry]: it deposits only if ctx is
// still live once the lock is held, so a call abandoned while waiting for
// the lock earns nothing.
func (b *RetryBudget) recordRequest(ctx context.Context) {
	b.mu.Lock()
	if ctx.Err() == nil {
		b.balance = min(b.balance+b.deposit, b.capacity)
	}
	b.mu.Unlock()
}

// AllowRetry takes one token and reports whether a retry is allowed.
// [Retry] calls it before each retry.
func (b *RetryBudget) AllowRetry() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.balance >= budgetScale {
		b.balance -= budgetScale
		return true
	}
	if b.reserve == nil {
		return false
	}
	// Read the clock and decide in one critical section: rate.Limiter
	// rewinds its refill time when called with an older timestamp, so
	// out-of-order calls would credit elapsed time twice.
	return b.reserve.AllowN(b.clock.Now(), 1)
}

// Available returns the number of whole retries banked from earlier
// requests, not counting the MinPerSecond allowance.
func (b *RetryBudget) Available() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return int(b.balance / budgetScale)
}
