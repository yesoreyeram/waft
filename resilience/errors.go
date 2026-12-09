package resilience

import (
	"errors"
	"fmt"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

// Codes of the errors returned by this package. They are part of the public
// contract and never change meaning.
const (
	// CodeInvalidConfig is the code of the error returned by a constructor
	// when its configuration is invalid. Category [faults.Invalid].
	CodeInvalidConfig = "resilience.invalid_config"
	// CodeCircuitOpen is the code of the error returned when a
	// [CircuitBreaker] rejects a call. Category [faults.Retryable]; while
	// the breaker is open the error carries a retry-after hint (see
	// [RetryAfterOf]) equal to the time left before it lets a probe through.
	CodeCircuitOpen = "resilience.circuit_open"
	// CodeBulkheadFull is the code of the error returned when a [Bulkhead]
	// has no free slot and no room in its wait queue, or when the caller's
	// context ends while it waits. Category [faults.Limit], without a
	// retry-after hint.
	CodeBulkheadFull = "resilience.bulkhead_full"
	// CodeRateLimited is the code of the error returned when a
	// [KeyedLimiter] rejects a call. Category [faults.Limit], with a
	// retry-after hint equal to the time until a token is available.
	CodeRateLimited = "resilience.rate_limited"
	// CodeRetryBudgetExhausted is the code of the error returned by [Retry]
	// when its [RetryBudget] denies a retry. The error wraps the last
	// attempt's error and copies its category and public message.
	CodeRetryBudgetExhausted = "resilience.retry_budget_exhausted"
	// CodeRetriesExhausted is the code of the error returned by [Retry]
	// when it gives up on a retryable error: the attempts are used up, the
	// context ended, or the context deadline is too close for another
	// attempt. The error wraps the last attempt's error and copies its
	// category and public message.
	CodeRetriesExhausted = "resilience.retries_exhausted"
)

// Template errors for matching with [errors.Is]: errors.Is(err,
// ErrCircuitOpen) is true for any [*faults.Error] with the same code in
// err's chain. Treat them as read-only.
var (
	// ErrInvalidConfig matches errors with code [CodeInvalidConfig].
	ErrInvalidConfig = faults.New(faults.Invalid, CodeInvalidConfig, "The resilience configuration is invalid.")
	// ErrCircuitOpen matches errors with code [CodeCircuitOpen].
	ErrCircuitOpen = faults.New(faults.Retryable, CodeCircuitOpen, "The service is temporarily unavailable. Try again later.")
	// ErrBulkheadFull matches errors with code [CodeBulkheadFull].
	ErrBulkheadFull = faults.New(faults.Limit, CodeBulkheadFull, "Too many concurrent requests. Try again later.")
	// ErrRateLimited matches errors with code [CodeRateLimited].
	ErrRateLimited = faults.New(faults.Limit, CodeRateLimited, "The rate limit was reached. Try again later.")
	// ErrRetryBudgetExhausted matches errors with code
	// [CodeRetryBudgetExhausted]. The returned errors take their category
	// from the last attempt's error, not from this template.
	ErrRetryBudgetExhausted = faults.New(faults.Retryable, CodeRetryBudgetExhausted, "The operation failed and the retry budget is exhausted.")
	// ErrRetriesExhausted matches errors with code [CodeRetriesExhausted].
	// The returned errors take their category from the last attempt's
	// error, not from this template.
	ErrRetriesExhausted = faults.New(faults.Retryable, CodeRetriesExhausted, "The operation failed after retries.")
)

// RetryAfterer is implemented by errors that know when the failed operation
// may be tried again, for example from an HTTP Retry-After header. [Retry]
// honours the hint: it waits at least that long before the next attempt, and
// it retries a [faults.Limit] error only when the error carries a hint.
type RetryAfterer interface {
	// RetryAfter returns how long to wait before trying again. A negative
	// value means "no hint".
	RetryAfter() time.Duration
}

// WithRetryAfter returns err with a retry-after hint of d attached. The
// result unwraps to err, so [errors.Is], [errors.As] and the faults
// functions see through it. A negative d is stored as zero. WithRetryAfter
// returns nil if err is nil.
func WithRetryAfter(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return &retryAfterError{err: err, after: max(d, 0)}
}

// RetryAfterOf returns the retry-after hint of the first error in err's
// chain that implements [RetryAfterer] (searched like [errors.As]). ok is
// false if there is none or if its hint is negative.
func RetryAfterOf(err error) (d time.Duration, ok bool) {
	var ra RetryAfterer
	if !errors.As(err, &ra) {
		return 0, false
	}
	d = ra.RetryAfter()
	if d < 0 {
		return 0, false
	}
	return d, true
}

type retryAfterError struct {
	err   error
	after time.Duration
}

func (e *retryAfterError) Error() string             { return e.err.Error() }
func (e *retryAfterError) Unwrap() error             { return e.err }
func (e *retryAfterError) RetryAfter() time.Duration { return e.after }

// invalidConfig returns an [ErrInvalidConfig] error with an internal detail.
func invalidConfig(format string, args ...any) error {
	return ErrInvalidConfig.WithDetail(fmt.Sprintf(format, args...))
}

// giveUp returns an error with tmpl's code that wraps last, copying last's
// category and public message so callers still classify the underlying
// failure. extra, if not nil, is joined to the cause, so that
// errors.Is(err, context.Canceled) holds when the context stopped the loop.
func giveUp(tmpl *faults.Error, last error, detail string, extra error) error {
	cause := last
	if extra != nil {
		cause = errors.Join(last, extra)
	}
	return &faults.Error{
		Code:     tmpl.Code,
		Category: faults.CategoryOf(last),
		Message:  faults.PublicMessage(last),
		Detail:   detail,
		Cause:    cause,
	}
}
