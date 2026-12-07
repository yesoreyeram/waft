package resilience

import (
	"context"
	"fmt"
	"sync/atomic"
)

// MaxBulkheadLimit bounds [BulkheadConfig.MaxConcurrent] and
// [BulkheadConfig.MaxQueue].
const MaxBulkheadLimit = 1_000_000

// BulkheadConfig configures a [Bulkhead].
type BulkheadConfig struct {
	// Name identifies the bulkhead in hook events, usually the dependency
	// name.
	Name string
	// MaxConcurrent is the most calls that may run at once, from 1 to
	// [MaxBulkheadLimit]. Required.
	MaxConcurrent int
	// MaxQueue is the most callers that may wait for a free slot, from 0
	// to [MaxBulkheadLimit]. 0 rejects at once when all slots are busy.
	// Waiting callers are bounded by their context.
	MaxQueue int
	// Hooks receive [Hooks.OnReject].
	Hooks Hooks
}

// Bulkhead limits the number of concurrent calls to one dependency, so a
// slow dependency cannot use up every goroutine or connection of the
// process. Use one Bulkhead per dependency. It is safe for concurrent use.
type Bulkhead struct {
	name     string
	maxQueue int64
	slots    chan struct{}
	waiting  atomic.Int64
	hooks    Hooks
}

// NewBulkhead validates cfg and returns a bulkhead. The error has code
// [CodeInvalidConfig].
func NewBulkhead(cfg BulkheadConfig) (*Bulkhead, error) {
	switch {
	case cfg.MaxConcurrent < 1 || cfg.MaxConcurrent > MaxBulkheadLimit:
		return nil, invalidConfig("bulkhead: MaxConcurrent must be between 1 and %d, got %d", MaxBulkheadLimit, cfg.MaxConcurrent)
	case cfg.MaxQueue < 0 || cfg.MaxQueue > MaxBulkheadLimit:
		return nil, invalidConfig("bulkhead: MaxQueue must be between 0 and %d, got %d", MaxBulkheadLimit, cfg.MaxQueue)
	}
	return &Bulkhead{
		name:     cfg.Name,
		maxQueue: int64(cfg.MaxQueue),
		slots:    make(chan struct{}, cfg.MaxConcurrent),
		hooks:    cfg.Hooks,
	}, nil
}

// Execute runs fn when a slot is free and frees the slot when fn returns or
// panics. If every slot is busy, Execute waits in the queue for a slot, or
// returns an error with code [CodeBulkheadFull] at once if the queue is
// full. If ctx ends while waiting, it returns a [CodeBulkheadFull] error
// that wraps ctx.Err(). Both rejections call [Hooks.OnReject]. If ctx is
// already done, or is done once the slot is acquired, Execute returns
// ctx.Err() without calling fn; if fn is nil
// it returns an [ErrInvalidConfig] error. Otherwise it returns fn's error
// unchanged. A Bulkhead has no Clock, so it checks only ctx itself, not
// its deadline against a clock.
func (b *Bulkhead) Execute(ctx context.Context, fn func(ctx context.Context) error) error {
	if fn == nil {
		return invalidConfig("bulkhead: fn must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.acquire(ctx); err != nil {
		b.hooks.reject(Rejection{Name: b.name, Err: err})
		return err
	}
	defer func() { <-b.slots }()
	if err := ctx.Err(); err != nil {
		// Checked again after acquiring the slot, immediately before fn.
		return err
	}
	return fn(ctx)
}

func (b *Bulkhead) acquire(ctx context.Context) error {
	select {
	case b.slots <- struct{}{}:
		return nil
	default:
	}
	if b.waiting.Add(1) > b.maxQueue {
		b.waiting.Add(-1)
		return ErrBulkheadFull.WithDetail(fmt.Sprintf("bulkhead %q: all %d slots busy and queue of %d full", b.name, cap(b.slots), b.maxQueue))
	}
	defer b.waiting.Add(-1)
	select {
	case b.slots <- struct{}{}:
		if ctx.Err() == nil {
			return nil
		}
		// Both cases were ready; do not run fn with a done context.
		<-b.slots
	case <-ctx.Done():
	}
	return ErrBulkheadFull.WithDetail(fmt.Sprintf("bulkhead %q: context done while waiting", b.name)).WithCause(ctx.Err())
}

// InFlight returns the number of calls running now.
func (b *Bulkhead) InFlight() int { return len(b.slots) }

// Waiting returns the number of callers waiting for a slot now.
func (b *Bulkhead) Waiting() int { return int(b.waiting.Load()) }
