# `resilience`

Reliability patterns as small pieces that compose: retry with exponential backoff and jitter, a retry budget, a circuit breaker, a bulkhead that limits concurrency, a keyed rate limiter and deadline helpers. Retry decisions follow the categories in `faults`.

## When to use

- A call to an upstream service fails transiently and should be retried a bounded number of times.
- An upstream that keeps failing should be cut off for a while instead of hammered.
- You want to cap concurrent calls to one dependency, or rate-limit per tenant.

## Example

```go
policy, err := resilience.NewRetryPolicy(resilience.RetryConfig{
	Name:         "github",
	MaxAttempts:  3,
	InitialDelay: 100 * time.Millisecond,
	MaxDelay:     2 * time.Second,
})
if err != nil {
	return err
}
breaker, _ := resilience.NewCircuitBreaker(resilience.CircuitBreakerConfig{Name: "github"})
bulkhead, _ := resilience.NewBulkhead(resilience.BulkheadConfig{Name: "github", MaxConcurrent: 10})

err = resilience.Retry(ctx, policy, func(ctx context.Context) error {
	return breaker.Execute(ctx, func(ctx context.Context) error {
		return bulkhead.Execute(ctx, callGitHub)
	})
})
```

Only errors in a retryable category are retried, and so is a rate-limit error (`faults.Limit`) that carries a retry-after hint no longer than `MaxRetryAfter`. A rejection by the breaker or bulkhead is itself a classified `faults.Error`, so callers can tell it apart from the upstream failure.

## Learn more

- `go doc github.com/yesoreyeram/waft/resilience` for each pattern's configuration.
