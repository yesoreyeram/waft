package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

// State is the state of a [CircuitBreaker].
type State int

// The circuit breaker states.
const (
	// StateClosed lets every call through and counts failures.
	StateClosed State = iota
	// StateOpen rejects every call until OpenDuration has passed.
	StateOpen
	// StateHalfOpen lets a limited number of probe calls through. If they
	// all succeed the breaker closes; if one fails it opens again.
	StateHalfOpen
)

// String returns "closed", "open" or "half_open".
func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half_open"
	default:
		return fmt.Sprintf("State(%d)", int(s))
	}
}

// Default circuit breaker settings, used for zero fields of
// [CircuitBreakerConfig].
const (
	DefaultConsecutiveFailures = 5
	DefaultWindow              = 10 * time.Second
	DefaultWindowBuckets       = 10
	DefaultMinRequests         = 10
	DefaultOpenDuration        = 30 * time.Second
	DefaultHalfOpenProbes      = 1
)

// Bounds of [CircuitBreakerConfig] values.
const (
	// MaxBreakerCount bounds ConsecutiveFailures, MinRequests and
	// HalfOpenProbes.
	MaxBreakerCount = 1_000_000
	// MaxWindowBuckets is the largest allowed WindowBuckets.
	MaxWindowBuckets = 1000
)

// CircuitBreakerConfig configures a [CircuitBreaker]. Zero fields take the
// documented defaults; out-of-range values are rejected by
// [NewCircuitBreaker].
//
// The breaker trips (opens) when either enabled condition holds:
// ConsecutiveFailures failures in a row, or, over the sliding Window, at
// least MinRequests calls with a failure ratio of at least FailureRatio. If
// both ConsecutiveFailures and FailureRatio are zero, ConsecutiveFailures
// defaults to [DefaultConsecutiveFailures].
type CircuitBreakerConfig struct {
	// Name identifies the breaker in hook events, usually the dependency
	// name.
	Name string
	// ConsecutiveFailures trips the breaker when the number of failures in
	// a row is >= ConsecutiveFailures (1 trips on the first failure). 0
	// disables the condition (unless FailureRatio is also 0). At most
	// [MaxBreakerCount]. Counters saturate instead of overflowing.
	ConsecutiveFailures int
	// FailureRatio trips the breaker when, after a counted result, the
	// window holds at least MinRequests calls and failures/calls >=
	// FailureRatio (the boundary trips: 3 failures in 10 calls trip 0.3).
	// From 0 (disabled) to 1; 1 trips only when every call in the window
	// failed.
	FailureRatio float64
	// Window is the length of the sliding window for FailureRatio. Default
	// [DefaultWindow]; at most [MaxDurationLimit].
	Window time.Duration
	// WindowBuckets is the number of fixed buckets the window is split
	// into, from 1 to [MaxWindowBuckets]; memory is constant. Default
	// [DefaultWindowBuckets]. Window/WindowBuckets must be at least 1ms.
	// Buckets are aligned to multiples of Window/WindowBuckets since the
	// breaker was created. The window holds the current bucket and the
	// WindowBuckets-1 before it: a bucket that starts at s counts while
	// now < s+Window and drops out whole at exactly s+Window.
	WindowBuckets int
	// MinRequests is the smallest number of calls in the window for
	// FailureRatio to apply (calls >= MinRequests; 1 lets one failed call
	// trip a ratio). Default [DefaultMinRequests]; at most
	// [MaxBreakerCount].
	MinRequests int
	// OpenDuration is how long the breaker stays open before it lets
	// probes through. Default [DefaultOpenDuration]; at most
	// [MaxDurationLimit].
	OpenDuration time.Duration
	// HalfOpenProbes is the number of probe calls let through in each
	// half-open period; the breaker closes once successes >=
	// HalfOpenProbes and reopens on the first failure. 1 means a single
	// probe at a time and one success to close. Default
	// [DefaultHalfOpenProbes]; at most [MaxBreakerCount].
	HalfOpenProbes int
	// IsFailure reports whether an error counts as a failure. Default
	// [DefaultIsFailure]. Errors that are not failures count as successes:
	// the dependency answered. It is never called with a nil error, a
	// cancellation or a rejection by this package; see
	// [CircuitBreaker.Execute].
	IsFailure func(error) bool
	// Clock is the time source. Default [SystemClock].
	Clock Clock
	// Hooks receive [Hooks.OnStateChange] and [Hooks.OnReject].
	Hooks Hooks
}

// DefaultIsFailure counts errors in categories [faults.Retryable] and
// [faults.Internal] (which includes errors without a classification) as
// failures. Errors that say the request was wrong or refused (invalid,
// not_found, auth, policy, conflict, limit) or that retrying cannot fix
// (permanent) do not count: they say nothing about the health of the
// dependency.
func DefaultIsFailure(err error) bool {
	switch faults.CategoryOf(err) {
	case faults.Retryable, faults.Internal:
		return true
	}
	return false
}

// outcome is the result of a call as seen by the breaker.
type outcome int

const (
	outcomeIgnore outcome = iota
	outcomeSuccess
	outcomeFailure
)

// CircuitBreaker stops calling a dependency that keeps failing, and lets a
// few probes through after a cool-down to find out whether it recovered. It
// is safe for concurrent use.
type CircuitBreaker struct {
	name         string
	consecutive  int
	ratio        float64
	minRequests  int
	openDuration time.Duration
	probes       int
	isFailure    func(error) bool
	clock        Clock
	hooks        Hooks

	// guard is the breaker's lock. No caller code (Context methods, the
	// Clock, hooks, IsFailure, methods of caller errors) runs under it.
	guard
	// latest is the newest time the breaker has used. Every time read from
	// the Clock is clamped to it (see observe), so state changes and window
	// updates never go back in time, whatever order the readings arrive in
	// and even if the Clock goes backwards.
	latest    time.Time
	state     State
	gen       uint64 // incremented on every state change
	failures  int    // consecutive failures, closed state
	openUntil time.Time
	admitted  int // probes let through in this half-open period
	successes int // probes that succeeded in this half-open period
	window    *window
}

// NewCircuitBreaker validates cfg, applies defaults and returns a closed
// breaker. The error has code [CodeInvalidConfig].
func NewCircuitBreaker(cfg CircuitBreakerConfig) (*CircuitBreaker, error) {
	if cfg.ConsecutiveFailures == 0 && cfg.FailureRatio == 0 {
		cfg.ConsecutiveFailures = DefaultConsecutiveFailures
	}
	if cfg.Window == 0 {
		cfg.Window = DefaultWindow
	}
	if cfg.WindowBuckets == 0 {
		cfg.WindowBuckets = DefaultWindowBuckets
	}
	if cfg.MinRequests == 0 {
		cfg.MinRequests = DefaultMinRequests
	}
	if cfg.OpenDuration == 0 {
		cfg.OpenDuration = DefaultOpenDuration
	}
	if cfg.HalfOpenProbes == 0 {
		cfg.HalfOpenProbes = DefaultHalfOpenProbes
	}
	if cfg.IsFailure == nil {
		cfg.IsFailure = DefaultIsFailure
	}
	switch {
	case cfg.ConsecutiveFailures < 0 || cfg.ConsecutiveFailures > MaxBreakerCount:
		return nil, invalidConfig("circuit breaker: ConsecutiveFailures must be between 0 and %d, got %d", MaxBreakerCount, cfg.ConsecutiveFailures)
	case math.IsNaN(cfg.FailureRatio) || cfg.FailureRatio < 0 || cfg.FailureRatio > 1:
		return nil, invalidConfig("circuit breaker: FailureRatio must be between 0 and 1, got %v", cfg.FailureRatio)
	case cfg.Window < 0 || cfg.Window > MaxDurationLimit:
		return nil, invalidConfig("circuit breaker: Window must be between 0 and %v, got %v", MaxDurationLimit, cfg.Window)
	case cfg.WindowBuckets < 1 || cfg.WindowBuckets > MaxWindowBuckets:
		return nil, invalidConfig("circuit breaker: WindowBuckets must be between 1 and %d, got %d", MaxWindowBuckets, cfg.WindowBuckets)
	case cfg.Window/time.Duration(cfg.WindowBuckets) < time.Millisecond:
		return nil, invalidConfig("circuit breaker: Window/WindowBuckets must be at least 1ms, got %v", cfg.Window/time.Duration(cfg.WindowBuckets))
	case cfg.MinRequests < 1 || cfg.MinRequests > MaxBreakerCount:
		return nil, invalidConfig("circuit breaker: MinRequests must be between 1 and %d, got %d", MaxBreakerCount, cfg.MinRequests)
	case cfg.OpenDuration < 0 || cfg.OpenDuration > MaxDurationLimit:
		return nil, invalidConfig("circuit breaker: OpenDuration must be between 0 and %v, got %v", MaxDurationLimit, cfg.OpenDuration)
	case cfg.HalfOpenProbes < 1 || cfg.HalfOpenProbes > MaxBreakerCount:
		return nil, invalidConfig("circuit breaker: HalfOpenProbes must be between 1 and %d, got %d", MaxBreakerCount, cfg.HalfOpenProbes)
	}
	clock := clockOrSystem(cfg.Clock)
	now := clock.Now()
	b := &CircuitBreaker{
		name:         cfg.Name,
		consecutive:  cfg.ConsecutiveFailures,
		ratio:        cfg.FailureRatio,
		minRequests:  cfg.MinRequests,
		openDuration: cfg.OpenDuration,
		probes:       cfg.HalfOpenProbes,
		isFailure:    cfg.IsFailure,
		clock:        clock,
		hooks:        cfg.Hooks,
		latest:       now,
	}
	if cfg.FailureRatio > 0 {
		b.window = newWindow(now, cfg.Window, cfg.WindowBuckets)
	}
	return b, nil
}

// State returns the current state. An open breaker whose OpenDuration has
// passed still reports [StateOpen] until the next call moves it to
// [StateHalfOpen].
func (b *CircuitBreaker) State() State {
	b.mu.Lock()
	defer b.unlock()
	return b.state
}

// Execute calls fn if the breaker lets the call through and records the
// result. If the breaker rejects the call, Execute returns an error with
// code [CodeCircuitOpen] without calling fn, and calls [Hooks.OnReject].
// While the breaker is open the error carries a retry-after hint (see
// [RetryAfterOf]) equal to the time left before probes are let through.
// Admission checks the context (its deadline by the breaker's Clock, then
// its Done channel) under the breaker's lock, before any state change or
// probe reservation, so a stopped call takes no probe slot, changes no
// state and fires no hook, even if ctx ended while it waited for the lock.
// No caller code runs under the lock: ctx's Done channel and deadline and
// the Clock are read before it, ctx.Err() after it, so a Context or Clock
// that calls back into the breaker (State) cannot deadlock it. If ctx is done or past its deadline at admission,
// or after a hook called before fn (OnStateChange for the move to
// half-open, which may also take time), Execute returns ctx.Err() (or
// [context.DeadlineExceeded]) without calling fn and without counting the
// call. An admitted call holds its probe slot until its outcome is
// recorded; every other exit, including a panic in a hook, frees it. If fn
// is nil it returns an [ErrInvalidConfig] error. Otherwise it returns fn's
// error unchanged.
//
// The result of fn is classified as follows. Once ctx was canceled, or if
// the error matches [context.Canceled], the result is ignored, even nil:
// the caller gave up, which says nothing about the dependency, so a
// canceled call can neither trip the breaker nor close a half-open one,
// and its probe slot is freed. Otherwise nil is a success. A deadline
// that passes during fn is not a cancellation: the error fn returns for it
// is classified like any other, so a dependency too slow for its callers'
// deadlines counts as failing ([DefaultIsFailure] counts
// [context.DeadlineExceeded], which [faults] classifies as retryable). A
// rejection by a component of this package ([ErrCircuitOpen],
// [ErrBulkheadFull], [ErrRateLimited] in the chain) is ignored too: the
// call never reached the dependency. Other errors are failures if
// IsFailure says so and successes otherwise. Ignored results free their
// half-open probe slot.
// A panic in fn counts as a failure and is re-raised. Results of calls
// admitted before the latest state change are ignored, so a slow call
// cannot close or open the breaker after the fact.
func (b *CircuitBreaker) Execute(ctx context.Context, fn func(ctx context.Context) error) error {
	if fn == nil {
		return invalidConfig("circuit breaker: fn must not be nil")
	}
	p, events, stop, err := b.admit(ctx)
	if stop != notStopped {
		return stop.err(ctx)
	}
	if err != nil {
		// A rejection. Report the state changes admission made first.
		b.emit(events)
		b.hooks.reject(Rejection{Name: b.name, Err: err})
		return err
	}
	// The call holds an admission (and, half-open, a probe slot) until its
	// outcome is recorded. The deferred release frees it on every other
	// exit, including a panic in a hook, IsFailure or the Clock; a panic
	// in fn counts as a failure.
	defer p.release()
	b.emit(events)
	// Hooks are user code: they may have taken time or ended ctx. Check
	// again (clock deadline, then ctx.Err()) before calling fn.
	if cerr := contextStopNow(ctx, b.clock, 0); cerr != nil {
		return cerr
	}
	p.ran = true
	err = fn(ctx)
	p.returned = true
	b.emit(p.finish(b.classify(ctx, err)))
	return err
}

// admission is a call let through by the breaker, holding its half-open
// probe slot if any, until its outcome is recorded.
type admission struct {
	b        *CircuitBreaker
	ctx      context.Context // the call's context
	gen      uint64
	ran      bool // fn was called
	returned bool // fn returned (did not panic)
	settled  bool // the outcome was recorded
}

// finish records outcome o, reading the breaker's clock, and returns the
// state changes to report. settled is set only once record has returned:
// if the Clock panics in record (which reads it before taking the lock),
// the call is still unsettled and release frees it.
func (p *admission) finish(o outcome) []StateChange {
	events := p.b.record(p.ctx, p.gen, o, p.b.clock.Now)
	p.settled = true
	return events
}

// release settles the call if it was not settled, which happens only when
// something panicked: fn (a failure), or a hook, IsFailure or the Clock
// (ignored, which frees the probe slot; that needs no time). A failure is
// recorded at the time fn panicked: release reads the Clock, and if the
// Clock panics too, uses the newest time the breaker knows. Either way
// record clamps it to that newest time, so the cool-down is never measured
// from a time older than one already used.
func (p *admission) release() {
	if p.settled {
		return
	}
	o := outcomeIgnore
	if p.ran && !p.returned {
		o = outcomeFailure
	}
	events := p.b.record(p.ctx, p.gen, o, p.b.nowOrZero)
	p.settled = true
	p.b.emit(events)
}

// nowOrZero reads the Clock, returning the zero time (which observe turns
// into the newest known time) if the Clock panics.
func (b *CircuitBreaker) nowOrZero() (t time.Time) {
	defer func() {
		if recover() != nil {
			t = time.Time{}
		}
	}()
	return b.clock.Now()
}

// isRejection reports whether err is a rejection by a component of this
// package: the call never reached the dependency.
func isRejection(err error) bool {
	return errors.Is(err, ErrCircuitOpen) || errors.Is(err, ErrBulkheadFull) || errors.Is(err, ErrRateLimited)
}

func (b *CircuitBreaker) classify(ctx context.Context, err error) outcome {
	switch {
	case errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled):
		// Checked first: a call whose caller gave up proves nothing, even
		// if fn returned nil, so it can neither trip the breaker nor
		// close a half-open one.
		return outcomeIgnore
	case err == nil:
		return outcomeSuccess
	case isRejection(err):
		return outcomeIgnore
	case b.isFailure(err):
		return outcomeFailure
	default:
		return outcomeSuccess
	}
}

// admit decides whether a call may go through. It checks ctx (deadline by
// the breaker's clock, then the Done channel) under the same lock as the
// decision, before any state change or probe reservation, so a call whose
// context ended while it waited for the lock or read the clock changes
// nothing and gets a stop reason, which Execute turns into the context
// error after unlocking. ctx's Done channel and deadline are read before
// the lock, and so is the Clock: by lockFresh when ctx has a deadline, so
// the reading compared with it is not stale from waiting for the lock (if
// no fresh reading can be had, the call stops with the deadline: it fails
// closed). Otherwise it returns the admission, or a rejection, and the
// state changes to report.
func (b *CircuitBreaker) admit(ctx context.Context) (*admission, []StateChange, stopReason, error) {
	v := viewOf(ctx)
	var t time.Time
	if v.hasDL {
		var ok bool
		if t, ok = b.lockFresh(b.clock.Now); !ok {
			return nil, nil, stoppedDeadline, nil
		}
	} else {
		t = b.clock.Now()
		b.mu.Lock()
	}
	defer b.unlock()
	now := b.observe(t)
	if r := v.stop(now, 0); r != notStopped {
		return nil, nil, r, nil
	}
	var events []StateChange
	if b.state == StateOpen {
		if left := b.openUntil.Sub(now); left > 0 {
			return nil, nil, notStopped, WithRetryAfter(ErrCircuitOpen.WithDetail(
				fmt.Sprintf("circuit %q open for another %v", b.name, left)), left)
		}
		events = append(events, b.setState(StateHalfOpen, now))
	}
	if b.state == StateHalfOpen {
		if b.admitted >= b.probes {
			return nil, events, notStopped, ErrCircuitOpen.WithDetail(
				fmt.Sprintf("circuit %q half-open, all %d probes in flight", b.name, b.probes))
		}
		b.admitted++
	}
	return &admission{b: b, ctx: ctx, gen: b.gen}, events, notStopped, nil
}

// record applies the outcome of a call admitted in generation gen and
// returns the state changes to report. For a counted outcome it reads the
// time with clock, and the context, before taking the lock; a panicking
// clock leaves the breaker unchanged and unlocked. An ignored outcome
// needs no time.
//
// record is the commit point of the outcome: a call whose context was
// canceled at any point before its outcome is committed is ignored, which
// only frees its probe slot. A passed deadline is not a cancellation and
// does not change the outcome. Telling the two apart takes ctx.Err(),
// which is caller code and so is never called under the lock. It is read
// before the lock, after the clock and every other callback (IsFailure,
// hooks) that ran since fn returned; under the lock, the Done channel
// (read before, as for admission) is checked again, which catches a
// context that ended in the short window after ctx.Err() was read, in
// which no caller code runs. Such a late end is classified without
// ctx.Err(): it is the deadline if the deadline has passed by the clock
// reading, and a cancellation otherwise, so it is ignored. The only
// ambiguity left is in that window: a deadline whose timer fires after the
// clock was read (or by a clock behind real time) is taken for a
// cancellation, which ignores one outcome that would have counted; it
// never counts a cancellation.
func (b *CircuitBreaker) record(ctx context.Context, gen uint64, o outcome, clock func() time.Time) []StateChange {
	var (
		t     time.Time
		v     ctxView
		ended bool // ctx.Err() was non-nil before the lock
	)
	if o != outcomeIgnore {
		v = viewOf(ctx)
		t = clock()
		cerr := ctx.Err()
		ended = cerr != nil
		if errors.Is(cerr, context.Canceled) {
			o = outcomeIgnore
		}
	}
	b.mu.Lock()
	defer b.unlock()
	if gen != b.gen {
		return nil
	}
	var now time.Time
	if o != outcomeIgnore {
		now = b.observe(t)
		if !ended && v.closed() && !(v.hasDL && !v.dl.After(now)) {
			o = outcomeIgnore // ended after ctx.Err() was read, before its deadline
		}
	}
	if o == outcomeIgnore {
		if b.state == StateHalfOpen {
			b.admitted--
		}
		return nil
	}
	switch b.state {
	case StateClosed:
		if b.window != nil {
			b.window.add(now, o == outcomeFailure)
		}
		if o == outcomeSuccess {
			b.failures = 0
		} else {
			b.failures = satInc(b.failures)
		}
		// A success can complete MinRequests with a failure ratio at or
		// above the threshold, so check after every counted result.
		if b.tripped(now) {
			return []StateChange{b.setState(StateOpen, now)}
		}
	case StateHalfOpen:
		switch o {
		case outcomeSuccess:
			b.successes++
			if b.successes >= b.probes {
				return []StateChange{b.setState(StateClosed, now)}
			}
		case outcomeFailure:
			return []StateChange{b.setState(StateOpen, now)}
		}
	}
	return nil
}

// observe returns t, or the newest time the breaker has already used if
// that is later, and records the result as the newest. The caller holds
// b.mu. Every clock reading goes through it before it touches state.
func (b *CircuitBreaker) observe(t time.Time) time.Time {
	if t.After(b.latest) {
		b.latest = t
	}
	return b.latest
}

func (b *CircuitBreaker) tripped(now time.Time) bool {
	if b.consecutive > 0 && b.failures >= b.consecutive {
		return true
	}
	if b.window != nil {
		total, failed := b.window.counts(now)
		// Divide rather than multiply: failed/total is correctly rounded,
		// so a ratio exactly at the threshold (3/10 against 0.3) compares
		// equal, while 0.3*10 rounds to 3.0000000000000004 and would not.
		return total > 0 && total >= b.minRequests && float64(failed)/float64(total) >= b.ratio
	}
	return false
}

// setState moves to state s and resets the counters of the new state. The
// caller holds b.mu.
func (b *CircuitBreaker) setState(s State, now time.Time) StateChange {
	ev := StateChange{Name: b.name, From: b.state, To: s, At: now}
	b.state = s
	b.gen++
	b.failures, b.admitted, b.successes = 0, 0, 0
	switch s {
	case StateOpen:
		b.openUntil = now.Add(b.openDuration)
	case StateClosed:
		if b.window != nil {
			b.window.reset()
		}
	}
	return ev
}

func (b *CircuitBreaker) emit(events []StateChange) {
	for _, e := range events {
		b.hooks.stateChange(e)
	}
}

// window counts calls and failures over a sliding time window split into
// a fixed ring of buckets.
type window struct {
	epoch   time.Time
	width   time.Duration
	buckets []bucket
	head    int64 // newest bucket number used; -1 before the first
}

type bucket struct {
	index          int64 // bucket number since epoch; -1 when empty
	total, failure int
}

func newWindow(epoch time.Time, length time.Duration, n int) *window {
	w := &window{epoch: epoch, width: length / time.Duration(n), buckets: make([]bucket, n), head: -1}
	w.reset()
	return w
}

func (w *window) reset() {
	for i := range w.buckets {
		w.buckets[i] = bucket{index: -1}
	}
}

// indexAt returns the bucket number of t, never older than the newest
// bucket already used: a stale time is counted in the newest bucket, so it
// can never move the window back or overwrite a newer bucket (which would
// lose recent counts). Times before the epoch fall into bucket 0.
func (w *window) indexAt(t time.Time) int64 {
	return max(int64(max(t.Sub(w.epoch), 0)/w.width), w.head)
}

func (w *window) add(t time.Time, failure bool) {
	idx := w.indexAt(t)
	w.head = idx
	b := &w.buckets[idx%int64(len(w.buckets))]
	if b.index < idx { // never >: idx is the newest bucket
		*b = bucket{index: idx}
	}
	b.total = satInc(b.total)
	if failure {
		b.failure = satInc(b.failure)
	}
}

// satInc returns n+1, or n if that would overflow.
func satInc(n int) int {
	if n == math.MaxInt {
		return n
	}
	return n + 1
}

// satAdd returns a+b for non-negative a and b, saturating at math.MaxInt.
func satAdd(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func (w *window) counts(t time.Time) (total, failure int) {
	idx := w.indexAt(t)
	n := int64(len(w.buckets))
	for _, b := range w.buckets {
		if b.index >= 0 && b.index > idx-n && b.index <= idx {
			total = satAdd(total, b.total)
			failure = satAdd(failure, b.failure)
		}
	}
	return total, failure
}
