package resilience

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

// waitFor polls cond until it is true or a generous limit passes.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		runtime.Gosched()
	}
}

// hold starts a call that occupies a slot until release is closed.
func hold(t *testing.T, b *Bulkhead, release <-chan struct{}) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		done <- b.Execute(context.Background(), func(context.Context) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	return done
}

func TestBulkheadRejectsWhenFull(t *testing.T) {
	var rejections []Rejection
	b, err := NewBulkhead(BulkheadConfig{Name: "dep", MaxConcurrent: 1,
		Hooks: Hooks{OnReject: func(r Rejection) { rejections = append(rejections, r) }}})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	done := hold(t, b, release)
	if b.InFlight() != 1 {
		t.Fatalf("InFlight = %d", b.InFlight())
	}
	called := false
	err = b.Execute(context.Background(), func(context.Context) error { called = true; return nil })
	if called || !errors.Is(err, ErrBulkheadFull) || faults.CategoryOf(err) != faults.Limit {
		t.Fatalf("Execute = %v, called %v", err, called)
	}
	if _, ok := RetryAfterOf(err); ok {
		t.Error("bulkhead rejection has a retry-after hint")
	}
	if len(rejections) != 1 || rejections[0].Name != "dep" {
		t.Errorf("rejections = %+v", rejections)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b.InFlight() != 0 {
		t.Fatalf("InFlight = %d after release", b.InFlight())
	}
	if err := b.Execute(context.Background(), returning(errInvalid)); !errors.Is(err, errInvalid) {
		t.Fatalf("fn error not returned unchanged: %v", err)
	}
}

func TestBulkheadQueue(t *testing.T) {
	b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: 1, MaxQueue: 1})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	done := hold(t, b, release)

	queued := make(chan error, 1)
	go func() { queued <- b.Execute(context.Background(), returning(nil)) }()
	waitFor(t, func() bool { return b.Waiting() == 1 })

	// The queue is full: the third caller is rejected at once.
	if err := b.Execute(context.Background(), returning(nil)); !errors.Is(err, ErrBulkheadFull) {
		t.Fatalf("third caller = %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-queued; err != nil {
		t.Fatalf("queued caller = %v", err)
	}
	if b.Waiting() != 0 || b.InFlight() != 0 {
		t.Fatalf("Waiting %d, InFlight %d", b.Waiting(), b.InFlight())
	}
}

func TestBulkheadContextWhileWaiting(t *testing.T) {
	var rejected atomic.Int32
	b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: 1, MaxQueue: 5,
		Hooks: Hooks{OnReject: func(Rejection) { rejected.Add(1) }}})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	hold(t, b, release)

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	called := atomic.Bool{}
	go func() {
		errc <- b.Execute(ctx, func(context.Context) error { called.Store(true); return nil })
	}()
	waitFor(t, func() bool { return b.Waiting() == 1 })
	cancel()
	err = <-errc
	if !errors.Is(err, ErrBulkheadFull) || !errors.Is(err, context.Canceled) || called.Load() {
		t.Fatalf("Execute = %v, called %v", err, called.Load())
	}
	if rejected.Load() != 1 || b.Waiting() != 0 {
		t.Fatalf("rejected %d, waiting %d", rejected.Load(), b.Waiting())
	}
}

func TestBulkheadPanicFreesSlot(t *testing.T) {
	b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recover = %v", r)
			}
		}()
		_ = b.Execute(context.Background(), func(context.Context) error { panic("boom") })
	}()
	if b.InFlight() != 0 {
		t.Fatal("slot leaked after panic")
	}
}

func TestBulkheadContextAndNil(t *testing.T) {
	b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Execute(ctx, returning(nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %v", err)
	}
	if err := b.Execute(context.Background(), nil); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Execute(nil) = %v", err)
	}
}

func TestBulkheadConcurrencyLimit(t *testing.T) {
	const limit = 3
	b, err := NewBulkhead(BulkheadConfig{MaxConcurrent: limit, MaxQueue: 100})
	if err != nil {
		t.Fatal(err)
	}
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			err := b.Execute(context.Background(), func(context.Context) error {
				n := running.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				runtime.Gosched()
				running.Add(-1)
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if peak.Load() > limit {
		t.Fatalf("peak concurrency %d > %d", peak.Load(), limit)
	}
}

func TestNewBulkheadValidation(t *testing.T) {
	for _, cfg := range []BulkheadConfig{
		{},
		{MaxConcurrent: -1},
		{MaxConcurrent: MaxBulkheadLimit + 1},
		{MaxConcurrent: 1, MaxQueue: -1},
		{MaxConcurrent: 1, MaxQueue: MaxBulkheadLimit + 1},
	} {
		if b, err := NewBulkhead(cfg); b != nil || !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("NewBulkhead(%+v) = %v, %v", cfg, b, err)
		}
	}
}
