# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Retry` with exponential backoff, full jitter, retry-after hints and per-attempt timeouts, driven by `faults` categories.
- The backoff ceiling is computed in floating point and saturates at `MaxDelay`; with a multiplier above 1 it strictly increases after every retry until the cap, even for 1ns delays or multipliers just above 1.
- `AttemptTimeout` semantics are documented and pinned by tests: attempts are judged by fn's result, attempt timeouts are retryable, only the caller's context stops retries, and the attempt context is always cancelled.
- Whenever `Retry` stops because of the context, `errors.Is` matches `context.DeadlineExceeded` or `context.Canceled` and the last attempt's error: when the deadline passes before, during or between attempts, when the next wait would reach it (giving up early), and when the context ends during an attempt whose error is not retryable. Every exit after a failed attempt (final attempt, non-retryable error, denied or allowed retry, wait) passes one context check that reads the clock deadline and then `ctx.Err()`, including right after the budget decision; a stop caused by the context fires no `OnReject` or `OnRetry` hook.
- `Retry` never starts an attempt once the context deadline, read with the policy's clock, has passed, even if the context is not done yet, and skips a wait that would reach the deadline.
- `RetryBudget`: retries as a ratio of requests (steps of 0.001; other ratios are rejected, not rounded), with a per-second minimum that holds under concurrent use.
- `CircuitBreaker` with consecutive-failure and failure-ratio thresholds (both compare with >=; the ratio is compared as failures/calls, so a ratio exactly at the threshold, such as 7 of 25 against 0.28, trips despite float rounding; counters saturate instead of overflowing; checked after every counted result), a fixed-bucket sliding window and limited half-open probes; fn is never called with a context that a hook ended.
- `Bulkhead` with an optional bounded wait queue.
- `KeyedLimiter` on `golang.org/x/time/rate`, with bounded keys and idle eviction; clock reads, lookup, eviction and token decisions are atomic, refused calls leave no token debt, and a cancelled wait reports the key's current wait as its retry-after hint.
- In every component the last step before calling fn or granting a token is a context check, with no clock read, lock or hook after it; `Retry`'s deadline check reads the clock first and then re-checks the context. Every component checks the context immediately before calling fn, after any step that can block or take a lock (budget, breaker admission, hooks, bulkhead slot, waits); `KeyedLimiter.Wait` re-checks the context immediately before taking a token (after its lock, clock read and key lookup) and never succeeds with a done context. A `Retry` call abandoned before its request is recorded does not earn budget.
- `KeyedLimiter` eviction fails closed: when `MaxKeys` is reached, a new key replaces only the least recently used key whose bucket is full (among the 32 least recently used), which loses nothing; otherwise the new key is refused with a `resilience.rate_limited` error whose hint is the time until a key can be forgotten. Neither a cancelled `Wait` nor a new key can reset another key's limit. `Wait` checks the context (clock deadline, then `ctx.Err()`) after its clock read and before the key lookup, so a `Wait` that ends there creates and evicts nothing.
- One context check, shared by `Retry`, `CircuitBreaker.Execute` and `KeyedLimiter.Wait`, reads the component's clock against the context deadline and then `ctx.Err()`: the breaker never calls fn, and `Wait` never grants a token, once the clock has reached the deadline, even if the context is not done yet. If that happens after `Wait` waited, the token is given back (cancelled as of its due time when no one used the key since). `Bulkhead` has no clock and checks the context only.
- Deadline helpers `WithMargin`, `WithAttemptTimeout` and `Remaining`.
- `Clock` and `SystemClock`; `Hooks` for retries, state changes and rejections.
- Error codes `resilience.circuit_open`, `resilience.bulkhead_full`, `resilience.rate_limited`, `resilience.retry_budget_exhausted`, `resilience.retries_exhausted` and `resilience.invalid_config`; `RetryAfterer`, `WithRetryAfter` and `RetryAfterOf`.
