package resilience

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// panicErrCtx is a Context whose Err panics on its nth call.
type panicErrCtx struct {
	context.Context
	n     int32
	calls atomic.Int32
}

var errCtxPanic = "Err panicked"

func (c *panicErrCtx) Err() error {
	if c.calls.Add(1) == c.n {
		panic(errCtxPanic)
	}
	return c.Context.Err()
}

// A queued caller whose Context's Err panics, at any of its calls, and who
// recovers, must not keep its slot: with MaxConcurrent 1, the next call
// still runs.
func TestBulkheadSlotReleasedWhenCtxErrPanics(t *testing.T) {
	for n := int32(1); n <= 3; n++ {
		t.Run(fmt.Sprintf("panic at Err call %d", n), func(t *testing.T) {
			b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: 1, MaxQueue: 1})
			if err != nil {
				t.Fatal(err)
			}
			// Hold the only slot, so the caller under test queues.
			running, unblock, held := make(chan struct{}), make(chan struct{}), make(chan error)
			go func() {
				held <- b.Execute(context.Background(), func(context.Context) error {
					close(running)
					<-unblock
					return nil
				})
			}()
			<-running

			ctx := &panicErrCtx{Context: context.Background(), n: n}
			result := make(chan any)
			go func() {
				defer func() { result <- recover() }()
				_ = b.Execute(ctx, func(context.Context) error { return nil })
			}()
			if n > 1 { // n == 1 panics before queueing
				waitFor(t, func() bool { return b.Waiting() == 1 })
			}
			close(unblock)
			if err := <-held; err != nil {
				t.Fatal(err)
			}
			if pv := <-result; pv != errCtxPanic {
				t.Fatalf("recovered %v, want the Err panic", pv)
			}

			ran := make(chan error, 1)
			go func() { ran <- b.Execute(context.Background(), func(context.Context) error { return nil }) }()
			select {
			case err := <-ran:
				if err != nil {
					t.Fatalf("next Execute = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("next Execute never ran: the slot leaked (InFlight %d)", b.InFlight())
			}
			if b.InFlight() != 0 || b.Waiting() != 0 {
				t.Errorf("InFlight %d, Waiting %d", b.InFlight(), b.Waiting())
			}
		})
	}
}
