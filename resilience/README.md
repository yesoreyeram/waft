# resilience

Reliability patterns as small, composable functions: retries with backoff and jitter, a retry budget, a circuit breaker, a bulkhead, a keyed rate limiter and deadline helpers. Decisions follow the error categories of [`faults`](../faults).

```sh
go get github.com/yesoreyeram/waft/resilience
```

Layer 1. Depends on `faults` and `golang.org/x/time/rate`.

## What it gives you

- **`Retry(ctx, policy, fn)`**: exponential backoff with full jitter (a random delay in `[0, ceiling]`). Retries only errors in category `retryable`, and `limit` errors only when they carry a retry-after hint. Honours hints up to `MaxRetryAfter`. Checks the context immediately before every attempt, after anything that can block (the shared budget, hooks, the wait), never calls `fn` once it is done. Each attempt's context (with `AttemptTimeout`) is cancelled on every exit, as soon as `fn` returns and also if the Clock or `fn` panics, so it never stays attached to the caller's context. `Retry` stops early when the next delay would reach the deadline, and never starts an attempt once the deadline has passed. The backoff ceiling strictly increases until `MaxDelay` whenever the multiplier is above 1. Optional per-attempt timeout. Never retries an error that already reports an exhausted retry loop, so nested retries do not multiply.
- **`RetryBudget`**: a token bucket that limits retries to a ratio of requests (for example 10%; `Retry` records a request before its first attempt), plus a minimum number of retries per second for quiet periods. A `Retry` call stopped by the context neither earns nor spends budget: the request is deposited atomically with the final context check before the first attempt, under the budget's lock, so no other caller can spend a deposit whose call then stops, and a retry's token given back if the context stops the retry after the token was taken (during the budget decision, the `OnRetry` hook or the wait), or if a hook or the clock panics before the retry's attempt starts. After `OnRetry`, `Retry` checks again that the wait still ends before the deadline. The ratio is set in steps of 0.001; other values are rejected, never rounded. The per-second allowance never moves its refill time backwards, so concurrent callers never get elapsed time credited twice; no user code (clock or hook) runs under the budget's lock. Share one per dependency.
- **`CircuitBreaker`**: closed, open and half-open states. Trips when consecutive failures >= `ConsecutiveFailures`, or when failures/calls >= `FailureRatio` with calls >= `MinRequests`, over a sliding window of fixed ring buckets (constant memory; the oldest bucket drops out whole); the ratio is checked after every counted result, successes included. Lets a limited number of probes through after the cool-down. Which errors count as failures is configurable; by default `retryable` and `internal` do, request errors (`invalid`, `not_found`, `auth`, `policy`, `conflict`, `limit`) and `permanent` do not, and cancellations and rejections by this package are ignored. Results of calls admitted before a state change are ignored. Admission checks the context (deadline by the breaker's clock, then its `Done` channel) under the breaker's lock, before any state change or probe reservation, so a stopped call takes no probe slot, moves no state and fires no hook. An admitted call's probe slot is released on every exit, including a panic in a hook. If a hook run before the call (the move to half-open) ends the context, fn is not called and the probe slot is released. A canceled call is never counted, even if fn returned nil; cancellation is checked again when the outcome is committed, under the breaker's lock, after `IsFailure` and the clock have run, so it can neither trip the breaker nor close a half-open one, and its probe slot is released. A deadline that passes during fn is not a cancellation: a dependency too slow for its callers counts as failing.
- **`Bulkhead`**: a concurrency limit per dependency with an optional bounded wait queue; waiting respects the context.
- **`KeyedLimiter`**: one `x/time/rate` token bucket per key (tenant, connector, ...), with at most `MaxKeys` keys and idle eviction, so memory never grows without bound. `Allow` never blocks; `Wait` waits at most `MaxWait` and never past the context deadline, and never grants a token once the limiter's clock has reached the deadline (before an immediate grant or after the wait, in which case the token is given back). Eviction fails closed: at `MaxKeys`, a new key only replaces a key whose bucket is full (among the 32 least recently used), so no key's limit is ever reset early; if there is none, the new key is refused with `resilience.rate_limited` and a hint of when a key can be forgotten. A `Wait` whose context ends before the key lookup creates and evicts nothing. Every key lookup, eviction and token decision happen in one critical section, and every clock reading is clamped to the newest time already used, so the token buckets always see time in order, so eviction never resets a key that a caller is using, and refused calls change no state (no token debt). A wait cancelled by its context gives its token back, minus what later reservations depend on; its retry-after hint is the wait a new caller sees for the key at that moment.
- **Deadline helpers**: `WithMargin` (shrink a deadline by a safety margin), `WithAttemptTimeout` (per-attempt timeout under the overall deadline) and `Remaining`. None ever extends a parent deadline.
- **`Clock`**: every type takes an injectable clock (`SystemClock` by default), so tests are deterministic.
- **`Hooks`**: optional callbacks on every retry, circuit state change and rejection, for metrics and logs.

## Errors

Every rejection is a `*faults.Error` with a stable code. Templates (`ErrCircuitOpen`, ...) match with `errors.Is`.

| Code | Category | Retry-after hint | When |
| --- | --- | --- | --- |
| `resilience.circuit_open` | `retryable` | time left while open; none while half-open | the circuit breaker rejects a call |
| `resilience.bulkhead_full` | `limit` | none | no free slot and no room in the queue, or the context ended while waiting |
| `resilience.rate_limited` | `limit` | time until a token is available (or until a key can be forgotten) | the keyed limiter rejects a call, or a new key while `MaxKeys` keys with non-full buckets are tracked |
| `resilience.retry_budget_exhausted` | that of the last error | that of the last error | `Retry` gives up because the budget denies a retry |
| `resilience.retries_exhausted` | that of the last error | that of the last error | `Retry` gives up on a retryable error: attempts used up, context done, or deadline too close |
| `resilience.invalid_config` | `invalid` | none | a constructor rejects its configuration |

The two give-up errors wrap the last attempt's error and copy its category and public message, so `faults.CategoryOf`, `faults.HTTPStatus`, `errors.Is` and `errors.As` still see the underlying failure, while `faults.CodeOf` says why the loop stopped. Whenever the context stops the loop, whether its deadline passes before, during or between attempts, the next wait would reach it, or it is cancelled, the context error is in the chain together with the last attempt's error, so `errors.Is(err, context.DeadlineExceeded)` or `errors.Is(err, context.Canceled)` holds. Errors that `Retry` does not retry are returned unchanged, except that if the context ended during that attempt its error is joined.

Errors carry a retry-after hint through the `RetryAfterer` interface (`RetryAfter() time.Duration`). Use `WithRetryAfter(err, d)` to attach one, for example from an HTTP `Retry-After` header, and `RetryAfterOf(err)` to read it.

## Hooks

Hooks are called synchronously, never while an internal lock is held. More generally, no caller code runs under any lock of this package: not hooks, `IsFailure`, the `Clock`, any `Context` method, nor methods of caller errors. A context's `Done` channel and deadline, and the clock, are read before the lock, the locked check only receives from the channel and compares times, and `ctx.Err()` is called after unlocking to choose the error. A `Context` or `Clock` that calls back into a component (`RetryBudget.Available`, `KeyedLimiter.Len`, `CircuitBreaker.State`) therefore cannot deadlock it, and a call whose context the locked check found done gets the context error, never a rejection. A clock reading compared with a deadline is used only if no other critical section ran between the reading and the lock, so it is never stale from waiting for the lock; under contention that never lets one through, the call fails closed with the deadline. The one exception is a caller-provided `RetryConfig.Rand`: `*rand.Rand` is not safe for concurrent use, so its `Source` runs under a lock that guards nothing else, and must not call `Retry` with the same policy. A panic in a hook propagates to the caller, like a panic in the wrapped function, after any bulkhead slot or half-open probe taken for the call has been released. `Rejection.Key` is a caller-supplied rate-limit key: it may be high-cardinality or sensitive, so never use it as a metric attribute. Keys never appear in errors.

To follow the `obs` conventions, record hook events with the `obs` attribute names, for example `waft.dependency.name` for `Name` and `waft.error.code` for `faults.CodeOf(err)`.

## Limits

Constructors validate their configuration and return a `resilience.invalid_config` error for values out of range. Zero fields take documented defaults. At most 100 attempts per `Retry`; every duration at most 24 hours; backoff multiplier from 1 to 100; backoff arithmetic saturates at `MaxDelay` and cannot overflow. All types are safe for concurrent use, keep bounded state and start no goroutines; timers are stopped on every path.

## Example

```go
budget, _ := resilience.NewRetryBudget(resilience.RetryBudgetConfig{Ratio: 0.1, MinPerSecond: 5})
policy, err := resilience.NewRetryPolicy(resilience.RetryConfig{
	Name:           "github",
	MaxAttempts:    4,
	InitialDelay:   100 * time.Millisecond,
	MaxDelay:       5 * time.Second,
	AttemptTimeout: 10 * time.Second,
	Budget:         budget,
	Hooks: resilience.Hooks{
		OnRetry: func(e resilience.RetryEvent) {
			logger.Warn("retrying", obs.AttrDependency, e.Name, obs.AttrErrorCode, faults.CodeOf(e.Err), "delay", e.Delay)
		},
	},
})
if err != nil {
	return err
}
breaker, err := resilience.NewCircuitBreaker(resilience.CircuitBreakerConfig{
	Name:         "github",
	FailureRatio: 0.5,
	MinRequests:  20,
	OpenDuration: 30 * time.Second,
})
if err != nil {
	return err
}
bulkhead, err := resilience.NewBulkhead(resilience.BulkheadConfig{Name: "github", MaxConcurrent: 16, MaxQueue: 64})
if err != nil {
	return err
}

ctx, cancel := resilience.WithMargin(ctx, 2*time.Second) // time to report a partial result
defer cancel()
err = resilience.Retry(ctx, policy, func(ctx context.Context) error {
	return breaker.Execute(ctx, func(ctx context.Context) error {
		return bulkhead.Execute(ctx, fetchIssues)
	})
})
```

See `example_test.go` for runnable examples.

## Non-goals

- Hedged requests, adaptive concurrency limits or load shedding by priority.
- Distributed state: budgets, breakers and limiters are per process.
- Logging or metrics of its own: hooks hand events to the caller, who records them with `obs`.
- A global registry of breakers or limiters; create them in constructors and pass them down.
- HTTP specifics such as parsing `Retry-After` headers; that belongs to `httpx`.

## Dependencies

| Module | Why |
| --- | --- |
| `github.com/yesoreyeram/waft/faults` | Error categories that drive retry and failure decisions, and the error type of every rejection |
| `golang.org/x/time/rate` | Token buckets for the keyed limiter; maintained by the Go team, no further dependencies |

## License

Apache-2.0. See [LICENSE](LICENSE).
