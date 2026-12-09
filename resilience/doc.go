// Package resilience provides reliability patterns as small, composable
// pieces: [Retry] with exponential backoff and full jitter, a [RetryBudget],
// a [CircuitBreaker], a [Bulkhead], a [KeyedLimiter] and deadline helpers.
//
// # Errors
//
// Decisions are driven by the categories of the faults module
// (github.com/yesoreyeram/waft/faults). [Retry] retries only errors in
// category retryable, and errors in category limit only when they carry a
// retry-after hint ([RetryAfterer], [WithRetryAfter]). Every rejection is a
// classified *faults.Error with a stable code:
//
//   - [CodeCircuitOpen] (retryable, with a retry-after hint while open)
//   - [CodeBulkheadFull] (limit)
//   - [CodeRateLimited] (limit, with a retry-after hint)
//   - [CodeRetryBudgetExhausted] and [CodeRetriesExhausted] (category and
//     public message of the last attempt's error, which they wrap)
//   - [CodeInvalidConfig] (invalid), from the constructors
//
// # Composition
//
// The pieces wrap a func(context.Context) error and nest freely. A typical
// order for one call to a dependency, from the outside in:
//
//	err := resilience.Retry(ctx, policy, func(ctx context.Context) error {
//		return breaker.Execute(ctx, func(ctx context.Context) error {
//			return bulkhead.Execute(ctx, call)
//		})
//	})
//
// The retry loop sees the breaker's rejections as retryable with a
// retry-after hint, so it waits for the cool-down instead of hammering the
// dependency; the breaker ignores rejections by the bulkhead, which never
// reached the dependency.
//
// # Time, concurrency and hooks
//
// Every type takes a [Clock] (default [SystemClock]) so tests can control
// time, and a [Hooks] value for metrics and logs. All types are safe for
// concurrent use, keep bounded state, and start no goroutines. Hooks are
// never called while a lock is held. Configurations are validated by the
// constructors; there is no package-level state.
package resilience
