# `testkit`

Shared test helpers, so every Waft module tests time, goroutines and clocks the same way. It depends only on the standard library.

## When to use

- A test depends on time: retries, timeouts or caches. Use a `FakeClock` so the test moves time itself and runs instantly.
- You want a test to fail when it leaves goroutines running.

## Example

```go
func TestRetryWaits(t *testing.T) {
	testkit.CheckGoroutines(t) // fails if goroutines are left running

	clock := testkit.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	done := make(chan error, 1)
	go func() { done <- clock.Sleep(context.Background(), time.Minute) }()

	clock.WaitForTimers(context.Background(), 1) // the sleep is now waiting
	clock.Advance(time.Minute)                   // time moves only when the test says so

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
```

Production code takes a `testkit.Clock` and receives `testkit.RealClock{}`; tests pass a `*testkit.FakeClock`.

## Sub-packages

- `testkit/cassette` records HTTP interactions once and replays them offline.
- `testkit/golden` compares output with files under `testdata`.

## Learn more

- `go doc github.com/yesoreyeram/waft/testkit` for the full reference.
