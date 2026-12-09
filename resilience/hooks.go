package resilience

import "time"

// Hooks are optional callbacks for metrics and logs. Every field may be nil.
// Each type in this package takes a Hooks value in its configuration and
// calls the hooks that apply to it.
//
// Hooks are called synchronously, on the goroutine of the call that caused
// the event, and never while an internal lock is held, so a hook may call
// back into the component (for example [CircuitBreaker.State]). Keep hooks
// fast: they run on the request path.
//
// A panic in a hook is not recovered: it propagates to the caller of the
// method that triggered it, like a panic in the wrapped function. The
// component's state stays consistent: a slot or half-open probe taken for
// the call is released first.
//
// Events carry the component's Name, meant as a low-cardinality metric
// attribute. [Rejection.Key] is a caller-supplied rate-limit key and may be
// high-cardinality or sensitive; do not use it as a metric attribute.
type Hooks struct {
	// OnRetry is called by [Retry] after a failed attempt, before waiting
	// for the next one.
	OnRetry func(RetryEvent)
	// OnStateChange is called after a [CircuitBreaker] changes state.
	OnStateChange func(StateChange)
	// OnReject is called when a component refuses a call without running
	// it: an open circuit, a full bulkhead, a rate limit or an exhausted
	// retry budget.
	OnReject func(Rejection)
}

// RetryEvent describes a retry about to happen.
type RetryEvent struct {
	// Name is the retry policy's name.
	Name string
	// Attempt is the number of the attempt that failed, starting at 1.
	Attempt int
	// Delay is how long Retry waits before the next attempt.
	Delay time.Duration
	// Err is the error of the failed attempt.
	Err error
}

// StateChange describes a circuit breaker state transition.
type StateChange struct {
	// Name is the circuit breaker's name.
	Name string
	// From and To are the old and new states.
	From, To State
	// At is the time of the transition, from the breaker's [Clock].
	At time.Time
}

// Rejection describes a call refused by a component.
type Rejection struct {
	// Name is the component's name.
	Name string
	// Key is the rate-limit key, for a [KeyedLimiter]; empty otherwise.
	Key string
	// Err is the error returned to the caller. Its code
	// (faults.CodeOf) says which component rejected the call.
	Err error
}

func (h *Hooks) retry(e RetryEvent) {
	if h.OnRetry != nil {
		h.OnRetry(e)
	}
}

func (h *Hooks) stateChange(e StateChange) {
	if h.OnStateChange != nil {
		h.OnStateChange(e)
	}
}

func (h *Hooks) reject(e Rejection) {
	if h.OnReject != nil {
		h.OnReject(e)
	}
}
