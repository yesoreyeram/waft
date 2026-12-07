package testkit_test

import (
	"context"
	"fmt"
	"time"

	"github.com/yesoreyeram/waft/testkit"
)

// retry calls f up to attempts times, waiting backoff between attempts. It
// takes a Clock so tests can control time.
func retry(ctx context.Context, clock testkit.Clock, attempts int, backoff time.Duration, f func() error) error {
	var err error
	for i := range attempts {
		if err = f(); err == nil {
			return nil
		}
		if i < attempts-1 {
			if serr := clock.Sleep(ctx, backoff); serr != nil {
				return serr
			}
		}
	}
	return err
}

func ExampleFakeClock() {
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	start := clock.Now()

	calls := 0
	done := make(chan error, 1)
	go func() {
		done <- retry(ctx, clock, 3, time.Minute, func() error {
			calls++
			if calls < 3 {
				return fmt.Errorf("attempt %d failed", calls)
			}
			return nil
		})
	}()

	// Advance the clock each time the retry loop starts to wait.
	for range 2 {
		if err := clock.WaitForTimers(ctx, 1); err != nil {
			panic(err)
		}
		clock.Advance(time.Minute)
	}

	fmt.Println("err:", <-done)
	fmt.Println("calls:", calls)
	fmt.Println("elapsed:", clock.Now().Sub(start))
	// Output:
	// err: <nil>
	// calls: 3
	// elapsed: 2m0s
}

func ExampleFakeClock_Advance() {
	clock := testkit.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	timeout := clock.After(30 * time.Second)

	clock.Advance(29 * time.Second)
	select {
	case <-timeout:
		fmt.Println("fired early")
	default:
		fmt.Println("not yet")
	}

	clock.Advance(time.Second)
	fmt.Println("fired at", (<-timeout).Format(time.TimeOnly))
	// Output:
	// not yet
	// fired at 00:00:30
}

func ExampleCheckGoroutines() {
	// In a test:
	//
	//	func TestWorker(t *testing.T) {
	//		testkit.CheckGoroutines(t)
	//		w := StartWorker()
	//		defer w.Stop() // the test fails if Stop leaves goroutines running
	//		...
	//	}
}
