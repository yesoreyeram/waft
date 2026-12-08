package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

// Limits on configuration values, so that every loop, wait and buffer in
// this package is bounded.
const (
	// MaxAttemptsLimit is the largest allowed [RetryConfig.MaxAttempts].
	MaxAttemptsLimit = 100
	// MaxDurationLimit is the largest allowed value of every duration in a
	// configuration of this package.
	MaxDurationLimit = 24 * time.Hour
	// MaxMultiplierLimit is the largest allowed [RetryConfig.Multiplier].
	MaxMultiplierLimit = 100.0
)

// Default retry settings, used for zero fields of [RetryConfig].
const (
	DefaultMaxAttempts  = 3
	DefaultInitialDelay = 100 * time.Millisecond
	DefaultMaxDelay     = 10 * time.Second
	DefaultMultiplier   = 2.0
)

// RetryConfig configures a [RetryPolicy]. Zero fields take the documented
// defaults; negative or out-of-range values are rejected by
// [NewRetryPolicy].
type RetryConfig struct {
	// Name identifies the policy in hook events, for example the name of
	// the dependency. Optional.
	Name string
	// MaxAttempts is the total number of calls to fn, including the first,
	// from 1 to [MaxAttemptsLimit]. Default [DefaultMaxAttempts]. 1
	// disables retries.
	MaxAttempts int
	// InitialDelay is the backoff ceiling before the first retry. Default
	// [DefaultInitialDelay]; at most MaxDelay.
	InitialDelay time.Duration
	// MaxDelay caps the backoff ceiling. Default [DefaultMaxDelay]; at most
	// [MaxDurationLimit].
	MaxDelay time.Duration
	// Multiplier grows the backoff ceiling after each retry, from 1 to
	// [MaxMultiplierLimit]. Default [DefaultMultiplier]. Above 1, the
	// ceiling strictly increases after every retry until it reaches
	// MaxDelay, even when the product rounds to the same nanosecond (it
	// then grows by 1ns); 1 keeps it constant. The actual delay is drawn
	// uniformly from [0, ceiling].
	Multiplier float64
	// MaxRetryAfter is the longest retry-after hint (see [RetryAfterer])
	// Retry is willing to wait. An error whose hint is longer is returned
	// at once. Default MaxDelay; at most [MaxDurationLimit].
	MaxRetryAfter time.Duration
	// AttemptTimeout, if positive, bounds each call to fn: fn gets a
	// context whose deadline is the earlier of the parent's deadline and
	// now + AttemptTimeout (see [WithAttemptTimeout]). At most
	// [MaxDurationLimit]. Measured by the real clock, like every context
	// deadline. 0 passes the caller's context to fn unchanged. The attempt
	// context is cancelled as soon as fn returns. An attempt is judged by
	// fn's result only: nil is a success even if the attempt deadline
	// passed at the same moment, and a timeout reported as
	// [context.DeadlineExceeded] is retryable like any other retryable
	// error. Only the caller's context being done (cancelled, or its
	// deadline reached) stops the retries; an attempt timeout never does.
	// The attempt context is derived just before the final liveness check
	// of the attempt (so a cancellation inside the caller's Context
	// methods is seen), so its timeout also counts that check, including
	// any wait for a shared Budget's lock.
	AttemptTimeout time.Duration
	// Budget, if not nil, limits retries across all calls that share it.
	Budget *RetryBudget
	// Clock is the time source. Default [SystemClock].
	Clock Clock
	// Rand is the jitter source. Default: the math/rand/v2 top-level
	// functions. Pass rand.New(rand.NewPCG(seed1, seed2)) for reproducible
	// delays. The policy serialises access to it, so it may be shared by
	// concurrent calls; do not use it elsewhere at the same time. As
	// *rand.Rand is not safe for concurrent use, its Source runs under the
	// policy's jitter lock (the only caller code this package runs under
	// a lock, and that lock guards nothing else), so the Source must not
	// call Retry with the same policy.
	Rand *rand.Rand
	// Hooks receive [Hooks.OnRetry] before each wait and [Hooks.OnReject]
	// when the budget denies a retry.
	Hooks Hooks
}

// RetryPolicy is a validated retry configuration. It is safe for concurrent
// use by multiple goroutines.
type RetryPolicy struct {
	name           string
	maxAttempts    int
	initialDelay   time.Duration
	maxDelay       time.Duration
	multiplier     float64
	maxRetryAfter  time.Duration
	attemptTimeout time.Duration
	budget         *RetryBudget
	clock          Clock
	hooks          Hooks

	randMu sync.Mutex
	rand   *rand.Rand // nil: top-level functions
}

// NewRetryPolicy validates cfg, applies defaults and returns a policy. The
// error has code [CodeInvalidConfig].
func NewRetryPolicy(cfg RetryConfig) (*RetryPolicy, error) {
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	if cfg.InitialDelay == 0 {
		cfg.InitialDelay = DefaultInitialDelay
	}
	if cfg.MaxDelay == 0 {
		cfg.MaxDelay = max(DefaultMaxDelay, cfg.InitialDelay)
	}
	if cfg.Multiplier == 0 {
		cfg.Multiplier = DefaultMultiplier
	}
	if cfg.MaxRetryAfter == 0 {
		cfg.MaxRetryAfter = cfg.MaxDelay
	}
	switch {
	case cfg.MaxAttempts < 1 || cfg.MaxAttempts > MaxAttemptsLimit:
		return nil, invalidConfig("retry: MaxAttempts must be between 1 and %d, got %d", MaxAttemptsLimit, cfg.MaxAttempts)
	case cfg.InitialDelay < 0:
		return nil, invalidConfig("retry: InitialDelay must not be negative, got %v", cfg.InitialDelay)
	case cfg.MaxDelay < cfg.InitialDelay || cfg.MaxDelay > MaxDurationLimit:
		return nil, invalidConfig("retry: MaxDelay must be between InitialDelay (%v) and %v, got %v", cfg.InitialDelay, MaxDurationLimit, cfg.MaxDelay)
	case math.IsNaN(cfg.Multiplier) || cfg.Multiplier < 1 || cfg.Multiplier > MaxMultiplierLimit:
		return nil, invalidConfig("retry: Multiplier must be between 1 and %v, got %v", MaxMultiplierLimit, cfg.Multiplier)
	case cfg.MaxRetryAfter < 0 || cfg.MaxRetryAfter > MaxDurationLimit:
		return nil, invalidConfig("retry: MaxRetryAfter must be between 0 and %v, got %v", MaxDurationLimit, cfg.MaxRetryAfter)
	case cfg.AttemptTimeout < 0 || cfg.AttemptTimeout > MaxDurationLimit:
		return nil, invalidConfig("retry: AttemptTimeout must be between 0 and %v, got %v", MaxDurationLimit, cfg.AttemptTimeout)
	}
	return &RetryPolicy{
		name:           cfg.Name,
		maxAttempts:    cfg.MaxAttempts,
		initialDelay:   cfg.InitialDelay,
		maxDelay:       cfg.MaxDelay,
		multiplier:     cfg.Multiplier,
		maxRetryAfter:  cfg.MaxRetryAfter,
		attemptTimeout: cfg.AttemptTimeout,
		budget:         cfg.Budget,
		clock:          clockOrSystem(cfg.Clock),
		hooks:          cfg.Hooks,
		rand:           cfg.Rand,
	}, nil
}

// Retry calls fn until it succeeds, returns an error that should not be
// retried, or the policy gives up. Between attempts it waits a random delay
// in [0, ceiling] ("full jitter"), where the ceiling starts at InitialDelay
// and is multiplied by Multiplier after each retry, capped at MaxDelay.
//
// Which errors are retried:
//
//   - errors for which [faults.IsRetryable] is true (category
//     [faults.Retryable]), such as a timeout or an open circuit;
//   - errors in category [faults.Limit] only if they carry a retry-after
//     hint ([RetryAfterOf]);
//   - never an error that already reports an exhausted retry loop
//     ([ErrRetriesExhausted] or [ErrRetryBudgetExhausted] in its chain), so
//     nested Retry calls do not multiply attempts.
//
// A retry-after hint makes Retry wait at least that long; an error whose
// hint exceeds MaxRetryAfter is returned at once.
//
// Retry checks ctx before every attempt and never calls fn once ctx is
// done or once its deadline, read with the policy's Clock, has passed
// (which can happen before ctx is done, for example after a wait that
// overran). It does not wait past the deadline either: if the next delay
// would reach it, it skips the wait and stops early. The per-attempt
// deadline (AttemptTimeout) starts with each attempt and is never later
// than the overall one. Every other error is
// returned unchanged. When Retry gives up on a retryable error it returns
// an error with code [CodeRetriesExhausted] (or [CodeRetryBudgetExhausted]
// when the budget denies the retry) that wraps the last error and copies
// its category and public message, so [faults.CategoryOf], [errors.Is]
// and [errors.As] still see the underlying failure. If ctx is done before
// the first attempt, Retry returns ctx.Err(). The context is checked
// immediately before every call of fn, after every step that can block or
// take a lock (the budget, hooks and the wait between attempts).
//
// Whenever Retry stops because of the context, the result matches the
// context's error with [errors.Is]: [context.DeadlineExceeded] when the
// deadline passed before an attempt, during an attempt, during the wait,
// or when the next wait would reach it (Retry gives up early), and
// [context.Canceled] on cancellation, including a cancellation while the
// budget decides on a retry. The last attempt's error stays in the chain
// too. This holds on every exit, including the final attempt and an error
// Retry would not retry: if the context ended, or its deadline passed by
// the policy's Clock, during that attempt, the context error is joined to
// it unless it already matches. Such a stop fires no hook: OnReject and
// OnRetry run only after the context was checked.
//
// With a Budget, Retry records one request per call, before the first
// attempt, and takes one token per retry. A call stopped by the context
// (done, or its deadline passed by the policy's Clock) neither earns nor
// spends budget: the request is deposited atomically with the final
// context check before the first attempt, under the budget's lock, so the
// deposit is never visible (or spendable) before the call has passed that
// check; a retry token is given back if the context
// stops the retry after the token was taken (during the budget decision,
// the [Hooks.OnRetry] hook, the wait, or the check before the attempt), and
// if a hook or the Clock panics before the retry's attempt starts.
// OnRetry announces a wait; if the context ends during it, no attempt
// follows. Hooks are user code that can take time: after OnRetry the
// context is checked again, including whether the wait still ends before
// the deadline, before the wait starts. The wait's timer is stopped when
// the context ends.
//
// A panic in fn is not recovered; it propagates to the caller. Retry
// returns an [ErrInvalidConfig] error if p or fn is nil.
func Retry(ctx context.Context, p *RetryPolicy, fn func(ctx context.Context) error) error {
	if p == nil || fn == nil {
		return invalidConfig("retry: policy and fn must not be nil")
	}
	// The budget token of the coming retry is held in a reservation from
	// the budget decision until its attempt starts. Every other exit,
	// including a panic in a hook or the Clock, gives it back.
	var hold budgetReservation
	defer hold.release()
	var last error
	for attempt := 1; ; attempt++ {
		started, err := p.runAttempt(ctx, attempt, last, &hold, fn)
		if !started {
			return err
		}
		if err == nil {
			return nil
		}
		last = err
		delay, ok := p.nextDelay(err, attempt)
		// Every exit below first passes contextStop, so a stop caused by
		// the context (cancelled, deadline reached, or the next wait
		// reaching it) always carries the context error, and no hook fires
		// for a retry that cannot happen.
		//
		// 1. The context may have ended, or the clock passed the deadline,
		// during the attempt: this decides every exit, whatever fn
		// returned (retryable or not, final attempt or not).
		if cause := contextStopNow(ctx, p.clock, 0); cause != nil {
			if !ok {
				return withContextErr(err, cause)
			}
			return giveUp(ErrRetriesExhausted, err,
				fmt.Sprintf("stopped by the context after %d attempts", attempt), cause)
		}
		if !ok {
			return err
		}
		if attempt >= p.maxAttempts {
			return giveUp(ErrRetriesExhausted, err,
				fmt.Sprintf("%d attempts", attempt), nil)
		}
		stopped := func(cause error) error {
			return giveUp(ErrRetriesExhausted, err,
				fmt.Sprintf("stopped by the context after %d attempts; next delay %v", attempt, delay), cause)
		}
		// 2. The next wait must end before the deadline. Checked before
		// the budget, so no retry is spent on a wait that cannot finish.
		if cause := contextStopNow(ctx, p.clock, delay); cause != nil {
			return stopped(cause)
		}
		allowed := true
		if p.budget != nil {
			hold = p.budget.reserveRetry()
			allowed = hold.held()
		}
		// 3. The allowance may block on the shared budget and reads its
		// clock: check again before acting on it or firing a hook. A
		// retry stopped here does not happen; the deferred release gives
		// its token back.
		if cause := contextStopNow(ctx, p.clock, delay); cause != nil {
			return stopped(cause)
		}
		if !allowed {
			rejected := giveUp(ErrRetryBudgetExhausted, err,
				fmt.Sprintf("%d attempts", attempt), nil)
			p.hooks.reject(Rejection{Name: p.name, Err: rejected})
			return rejected
		}
		p.hooks.retry(RetryEvent{Name: p.name, Attempt: attempt, Delay: delay, Err: err})
		// 4. OnRetry is user code: it may have taken time or ended ctx.
		// Check again that the wait still fits before starting it.
		if cause := contextStopNow(ctx, p.clock, delay); cause != nil {
			return stopped(cause)
		}
		if serr := p.clock.Sleep(ctx, delay); serr != nil {
			// The wait was cut short (its timer is stopped by the Clock):
			// the retry does not happen; its token goes back.
			return giveUp(ErrRetriesExhausted, err,
				fmt.Sprintf("context done after %d attempts", attempt), serr)
		}
	}
}

// beforeAttempt runs every step that must precede an attempt, ending with
// the context check, so that check is the last thing before fn. Steps that
// can block or call out (the shared budget's lock, the Clock) come first;
// a context that ends during them is always seen. last is the previous
// attempt's error, nil before the first attempt.
//
// Before the first attempt, the call's request is deposited in the budget.
// The deposit is never provisional: it is published, under the budget's
// lock, together with that final context check, so no other caller can
// ever spend a deposit whose call then stops, and a stopped call earns
// nothing. The clock is read before the lock (no user code runs under
// it), and a reading taken before another caller's critical section is
// never used (see [RetryBudget.admitRequest]).
func (p *RetryPolicy) beforeAttempt(ctx context.Context, attempt int, last error) error {
	stop := func(reason string, cause error) error {
		if last == nil {
			return cause
		}
		return giveUp(ErrRetriesExhausted, last,
			fmt.Sprintf("%s after %d attempts", reason, attempt-1), cause)
	}
	// Never start an attempt after the deadline, read with the policy's
	// clock, even if ctx is not done yet; contextStop checks ctx last.
	var cause error
	if attempt == 1 && p.budget != nil {
		// May block on the shared budget's lock; the check runs once it
		// is held, on a clock reading no other critical section preceded,
		// and the deposit is made only if it passes.
		cause = p.budget.admitRequest(ctx, p.clock)
	} else {
		cause = contextStopNow(ctx, p.clock, 0)
	}
	if cause != nil {
		return stop("stopped by the context", cause)
	}
	return nil
}

// withContextErr returns err with the context error cerr in its chain: err
// itself if it already matches cerr, otherwise both joined. err stays first,
// so the faults functions still classify it by its own [*faults.Error].
func withContextErr(err, cerr error) error {
	if errors.Is(err, cerr) {
		return err
	}
	return errors.Join(err, cerr)
}

// attemptContext returns the context of one attempt: ctx with the
// per-attempt timeout, if any, and the function that releases it.
func (p *RetryPolicy) attemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if p.attemptTimeout <= 0 {
		return ctx, func() {}
	}
	return WithAttemptTimeout(ctx, p.attemptTimeout)
}

// runAttempt derives the attempt context, runs the final check and, if
// it passes, commits hold and calls fn. started reports whether fn was
// called; if not, err is the stop error. The attempt context is released
// by a defer taken where it is created, so it is released promptly when
// fn returns and on every other exit, including a panic in the Clock
// during the final check or in fn: it never stays attached to the parent
// context.
//
// The context is derived first: deriving it runs ctx's own methods
// (Deadline, Done, Value), which are user code for a custom Context and
// may end it, and the final liveness check, made together with the
// budget commit, must come after them. Nothing runs between that check
// and fn.
func (p *RetryPolicy) runAttempt(ctx context.Context, attempt int, last error, hold *budgetReservation, fn func(context.Context) error) (started bool, err error) {
	actx, cancel := p.attemptContext(ctx)
	defer cancel()
	if err := p.beforeAttempt(ctx, attempt, last); err != nil {
		return false, err
	}
	hold.commit() // the attempt starts: the retry spent its token
	return true, fn(actx)
}

// nextDelay decides whether err may be retried after the given attempt and
// returns the delay before the next attempt.
func (p *RetryPolicy) nextDelay(err error, attempt int) (time.Duration, bool) {
	if errors.Is(err, ErrRetriesExhausted) || errors.Is(err, ErrRetryBudgetExhausted) {
		return 0, false
	}
	hint, hasHint := RetryAfterOf(err)
	switch faults.CategoryOf(err) {
	case faults.Retryable:
	case faults.Limit:
		if !hasHint {
			return 0, false
		}
	default:
		return 0, false
	}
	if hasHint && hint > p.maxRetryAfter {
		return 0, false
	}
	delay := p.jitter(backoffCeiling(p.initialDelay, p.maxDelay, p.multiplier, attempt))
	if hasHint {
		delay = max(delay, hint)
	}
	return delay, true
}

// jitter returns a uniformly random duration in [0, ceiling].
func (p *RetryPolicy) jitter(ceiling time.Duration) time.Duration {
	if ceiling <= 0 {
		return 0
	}
	// ceiling <= MaxDurationLimit, so ceiling+1 cannot overflow.
	if p.rand == nil {
		return time.Duration(rand.Int64N(int64(ceiling) + 1))
	}
	p.randMu.Lock()
	defer p.randMu.Unlock()
	return time.Duration(p.rand.Int64N(int64(ceiling) + 1))
}

// backoffCeiling returns min(maxDelay, initial * multiplier^(retry-1)) for
// retry >= 1. The product is kept in floating point, so truncation to whole
// nanoseconds never compounds, and it saturates at maxDelay, so it cannot
// overflow. With a multiplier above 1 the result strictly increases with
// retry until it reaches maxDelay: when the exact product rounds down to
// the previous value (for example 1ns * 1.5), it grows by 1ns instead. A
// multiplier of 1 keeps it at initial. It returns 0 for invalid arguments.
func backoffCeiling(initial, maxDelay time.Duration, multiplier float64, retry int) time.Duration {
	if initial <= 0 || maxDelay <= 0 || retry < 1 || !(multiplier >= 1) {
		return 0
	}
	d := min(initial, maxDelay)
	if multiplier == 1 || d == maxDelay {
		return d
	}
	exact := float64(d)
	for i := 1; i < retry; i++ {
		exact *= multiplier
		if !(exact < float64(maxDelay)) { // also catches +Inf
			return maxDelay
		}
		// exact < float64(maxDelay) <= 2^63, so the conversion is safe.
		next := max(time.Duration(exact), d+1)
		if next >= maxDelay {
			return maxDelay
		}
		d = next
		exact = max(exact, float64(d))
	}
	return d
}
