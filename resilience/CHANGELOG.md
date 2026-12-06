# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Retry` with exponential backoff, full jitter, retry-after hints and per-attempt timeouts, driven by `faults` categories.
- `RetryBudget`: retries as a ratio of requests, with a per-second minimum.
- `CircuitBreaker` with consecutive-failure and failure-ratio thresholds, a fixed-bucket sliding window and limited half-open probes.
- `Bulkhead` with an optional bounded wait queue.
- `KeyedLimiter` on `golang.org/x/time/rate`, with bounded keys and idle eviction.
- Deadline helpers `WithMargin`, `WithAttemptTimeout` and `Remaining`.
- `Clock` and `SystemClock`; `Hooks` for retries, state changes and rejections.
- Error codes `resilience.circuit_open`, `resilience.bulkhead_full`, `resilience.rate_limited`, `resilience.retry_budget_exhausted`, `resilience.retries_exhausted` and `resilience.invalid_config`; `RetryAfterer`, `WithRetryAfter` and `RetryAfterOf`.
