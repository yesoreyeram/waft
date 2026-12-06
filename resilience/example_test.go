package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/resilience"
)

var errUnavailable = faults.New(faults.Retryable, "example.unavailable", "The upstream service is unavailable.")

func ExampleRetry() {
	policy, err := resilience.NewRetryPolicy(resilience.RetryConfig{
		Name:         "github",
		MaxAttempts:  3,
		InitialDelay: time.Millisecond,
		MaxDelay:     5 * time.Millisecond,
		Rand:         rand.New(rand.NewPCG(1, 2)), // reproducible jitter
		Hooks: resilience.Hooks{
			OnRetry: func(e resilience.RetryEvent) {
				fmt.Printf("attempt %d failed: %s\n", e.Attempt, faults.CodeOf(e.Err))
			},
		},
	})
	if err != nil {
		panic(err)
	}
	calls := 0
	err = resilience.Retry(context.Background(), policy, func(ctx context.Context) error {
		calls++
		if calls < 3 {
			return errUnavailable
		}
		return nil
	})
	fmt.Println(err, calls)
	// Output:
	// attempt 1 failed: example.unavailable
	// attempt 2 failed: example.unavailable
	// <nil> 3
}

func ExampleRetry_exhausted() {
	policy, _ := resilience.NewRetryPolicy(resilience.RetryConfig{MaxAttempts: 2, InitialDelay: time.Millisecond})
	err := resilience.Retry(context.Background(), policy, func(ctx context.Context) error {
		return errUnavailable
	})
	// The code says why Retry stopped; the category and public message are
	// those of the last error, which is still in the chain.
	fmt.Println(faults.CodeOf(err), faults.CategoryOf(err))
	fmt.Println(errors.Is(err, errUnavailable), errors.Is(err, resilience.ErrRetriesExhausted))
	fmt.Println(faults.PublicMessage(err))
	// Output:
	// resilience.retries_exhausted retryable
	// true true
	// The upstream service is unavailable.
}

func ExampleWithRetryAfter() {
	// An HTTP client reports a 429 with "Retry-After: 2" like this; Retry
	// then waits at least two seconds, if MaxRetryAfter allows it.
	limited := faults.New(faults.Limit, "example.rate_limited", "Rate limited.")
	err := fmt.Errorf("list issues: %w", resilience.WithRetryAfter(limited, 2*time.Second))
	d, ok := resilience.RetryAfterOf(err)
	fmt.Println(d, ok, faults.CategoryOf(err))
	// Output: 2s true limit
}

func ExampleRetryBudget() {
	budget, _ := resilience.NewRetryBudget(resilience.RetryBudgetConfig{Ratio: 0.5, MinPerSecond: 0})
	for range 4 {
		budget.RecordRequest()
	}
	fmt.Println(budget.AllowRetry(), budget.AllowRetry(), budget.AllowRetry())
	// Output: true true false
}

func ExampleCircuitBreaker() {
	breaker, _ := resilience.NewCircuitBreaker(resilience.CircuitBreakerConfig{
		Name:                "github",
		ConsecutiveFailures: 2,
		OpenDuration:        time.Minute,
		Hooks: resilience.Hooks{
			OnStateChange: func(c resilience.StateChange) {
				fmt.Printf("%s: %s -> %s\n", c.Name, c.From, c.To)
			},
		},
	})
	ctx := context.Background()
	for range 2 {
		_ = breaker.Execute(ctx, func(ctx context.Context) error { return errUnavailable })
	}
	err := breaker.Execute(ctx, func(ctx context.Context) error { return nil })
	d, _ := resilience.RetryAfterOf(err)
	fmt.Println(faults.CodeOf(err), d > 59*time.Second)
	// Output:
	// github: closed -> open
	// resilience.circuit_open true
}

func ExampleBulkhead() {
	bulkhead, _ := resilience.NewBulkhead(resilience.BulkheadConfig{Name: "db", MaxConcurrent: 1})
	ctx := context.Background()
	err := bulkhead.Execute(ctx, func(ctx context.Context) error {
		// The only slot is taken, so a nested call is rejected.
		return bulkhead.Execute(ctx, func(ctx context.Context) error { return nil })
	})
	fmt.Println(faults.CodeOf(err), faults.CategoryOf(err))
	// Output: resilience.bulkhead_full limit
}

func ExampleKeyedLimiter() {
	limiter, _ := resilience.NewKeyedLimiter(resilience.KeyedLimiterConfig{
		Name: "per-tenant", Rate: 1, Burst: 2, MaxKeys: 1000,
	})
	for i := range 3 {
		err := limiter.Allow("tenant-a")
		_, hinted := resilience.RetryAfterOf(err)
		fmt.Println(i, faults.CodeOf(err), hinted)
	}
	fmt.Println(limiter.Allow("tenant-b"))
	// Output:
	// 0  false
	// 1  false
	// 2 resilience.rate_limited true
	// <nil>
}

func ExampleWithMargin() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Keep five seconds to report a partial result before the caller's
	// deadline.
	inner, cancelInner := resilience.WithMargin(ctx, 5*time.Second)
	defer cancelInner()
	outer, _ := ctx.Deadline()
	shrunk, _ := inner.Deadline()
	fmt.Println(outer.Sub(shrunk))
	// Output: 5s
}

func Example_composition() {
	policy, _ := resilience.NewRetryPolicy(resilience.RetryConfig{MaxAttempts: 3, InitialDelay: time.Millisecond})
	breaker, _ := resilience.NewCircuitBreaker(resilience.CircuitBreakerConfig{Name: "github"})
	bulkhead, _ := resilience.NewBulkhead(resilience.BulkheadConfig{Name: "github", MaxConcurrent: 10})

	call := func(ctx context.Context) error { return nil } // the real call
	err := resilience.Retry(context.Background(), policy, func(ctx context.Context) error {
		return breaker.Execute(ctx, func(ctx context.Context) error {
			return bulkhead.Execute(ctx, call)
		})
	})
	fmt.Println(err)
	// Output: <nil>
}
