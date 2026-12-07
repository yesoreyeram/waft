package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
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

	mu        sync.Mutex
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
	defer b.mu.Unlock()
	return b.state
}

// Execute calls fn if the breaker lets the call through and records the
// result. If the breaker rejects the call, Execute returns an error with
// code [CodeCircuitOpen] without calling fn, and calls [Hooks.OnReject].
// While the breaker is open the error carries a retry-after hint (see
// [RetryAfterOf]) equal to the time left before probes are let through.
// Execute checks the context first (its deadline by the breaker's Clock,
// then ctx.Err()) and only then asks for admission, so a stopped call takes
// no probe slot, changes no state and fires no hook. If ctx is already
// done or past its deadline, or a hook called before fn (OnStateChange for
// the move to half-open) ends it, Execute returns ctx.Err() (or
// [context.DeadlineExceeded]) without calling fn and without counting the
// call. If the breaker rejects the call but ctx ended during admission,
// Execute returns the rejection joined with the context error and fires
// no OnReject. If fn is nil it returns an [ErrInvalidConfig] error.
// Otherwise it returns fn's error unchanged.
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
	// Clock deadline, then ctx.Err(), then admission: a stopped call takes
	// no probe slot and moves no state (an open breaker whose OpenDuration
	// has passed stays open, with no OnStateChange).
	if err := contextStopNow(ctx, b.clock, 0); err != nil {
		return err
	}
	gen, events, err := b.admit()
	if err != nil {
		// State changes made by admit happened: report them. But if ctx
		// ended during admission, the caller stopped: return its error,
		// with the rejection, and fire no OnReject.
		b.emit(events)
		if cause := contextStopNow(ctx, b.clock, 0); cause != nil {
			return withContextErr(err, cause)
		}
		b.hooks.reject(Rejection{Name: b.name, Err: err})
		return err
	}
	ran, done := false, false
	defer func() {
		if done {
			return
		}
		// fn, IsFailure or a hook panicked. Release the call: a panic
		// in fn is a failure; one before fn ran frees the probe slot.
		o := outcomeIgnore
		if ran {
			o = outcomeFailure
		}
		b.emit(b.record(gen, o))
	}()
	b.emit(events)
	if cerr := contextStopNow(ctx, b.clock, 0); cerr != nil {
		// A hook cancelled ctx, or ctx's deadline passed (by ctx or by the
		// breaker's Clock) during admission or a hook. Do not call fn; the
		// deferred release frees the probe.
		return cerr
	}
	ran = true
	err = fn(ctx)
	o := b.classify(ctx, err)
	events = b.record(gen, o)
	done = true
	b.emit(events)
	return err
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

// admit decides whether a call may go through. It returns the generation
// the call belongs to and the state changes to report.
func (b *CircuitBreaker) admit() (uint64, []StateChange, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock.Now()
	var events []StateChange
	if b.state == StateOpen {
		if left := b.openUntil.Sub(now); left > 0 {
			return 0, nil, WithRetryAfter(ErrCircuitOpen.WithDetail(
				fmt.Sprintf("circuit %q open for another %v", b.name, left)), left)
		}
		events = append(events, b.setState(StateHalfOpen, now))
	}
	if b.state == StateHalfOpen {
		if b.admitted >= b.probes {
			return 0, events, ErrCircuitOpen.WithDetail(
				fmt.Sprintf("circuit %q half-open, all %d probes in flight", b.name, b.probes))
		}
		b.admitted++
	}
	return b.gen, events, nil
}

// record applies the outcome of a call admitted in generation gen and
// returns the state changes to report.
func (b *CircuitBreaker) record(gen uint64, o outcome) []StateChange {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.gen || o == outcomeIgnore && b.state != StateHalfOpen {
		return nil
	}
	now := b.clock.Now()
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
		case outcomeIgnore:
			b.admitted--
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
}

type bucket struct {
	index          int64 // bucket number since epoch; -1 when empty
	total, failure int
}

func newWindow(epoch time.Time, length time.Duration, n int) *window {
	w := &window{epoch: epoch, width: length / time.Duration(n), buckets: make([]bucket, n)}
	w.reset()
	return w
}

func (w *window) reset() {
	for i := range w.buckets {
		w.buckets[i] = bucket{index: -1}
	}
}

// indexAt returns the bucket number of t. Times before the epoch (a clock
// that went backwards) fall into bucket 0.
func (w *window) indexAt(t time.Time) int64 {
	return int64(max(t.Sub(w.epoch), 0) / w.width)
}

func (w *window) add(t time.Time, failure bool) {
	idx := w.indexAt(t)
	b := &w.buckets[idx%int64(len(w.buckets))]
	if b.index != idx {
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
