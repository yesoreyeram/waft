# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Retry` with exponential backoff, full jitter, retry-after hints and per-attempt timeouts, driven by `faults` categories.
- `RetryBudget`: retries as a ratio of requests (steps of 0.001; other ratios are rejected, not rounded), with a per-second minimum that holds under concurrent use.
- `CircuitBreaker` with consecutive-failure and failure-ratio thresholds (the ratio is checked after every counted result), a fixed-bucket sliding window and limited half-open probes; fn is never called with a context that a hook ended.
- `Bulkhead` with an optional bounded wait queue.
- `KeyedLimiter` on `golang.org/x/time/rate`, with bounded keys and idle eviction; clock reads, lookup, eviction and token decisions are atomic, refused calls leave no token debt, and a cancelled wait reports the key's current wait as its retry-after hint.
- Every component checks the context immediately before calling fn, after any step that can block or take a lock (budget, breaker admission, hooks, bulkhead slot, waits); `KeyedLimiter.Wait` re-checks the context immediately before taking a token (after its lock, clock read and key lookup) and never succeeds with a done context. A `Retry` call abandoned before its request is recorded does not earn budget.
- Deadline helpers `WithMargin`, `WithAttemptTimeout` and `Remaining`.
- `Clock` and `SystemClock`; `Hooks` for retries, state changes and rejections.
- Error codes `resilience.circuit_open`, `resilience.bulkhead_full`, `resilience.rate_limited`, `resilience.retry_budget_exhausted`, `resilience.retries_exhausted` and `resilience.invalid_config`; `RetryAfterer`, `WithRetryAfter` and `RetryAfterOf`.
