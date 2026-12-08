package resilience

import (
	"container/list"
	"context"
	"fmt"
	"math"
	"time"

	"golang.org/x/time/rate"
)

// Default keyed limiter settings, used for zero fields of
// [KeyedLimiterConfig].
const (
	DefaultLimiterBurst       = 1
	DefaultLimiterMaxKeys     = 10_000
	DefaultLimiterIdleTimeout = 10 * time.Minute
	DefaultLimiterMaxWait     = 10 * time.Second
)

// Bounds of [KeyedLimiterConfig] values.
const (
	// MaxLimiterRate is the largest allowed [KeyedLimiterConfig.Rate].
	MaxLimiterRate = 1e9
	// MaxLimiterBurst is the largest allowed [KeyedLimiterConfig.Burst].
	MaxLimiterBurst = 1_000_000
	// MaxLimiterKeys is the largest allowed [KeyedLimiterConfig.MaxKeys].
	MaxLimiterKeys = 10_000_000
)

// KeyedLimiterConfig configures a [KeyedLimiter].
type KeyedLimiterConfig struct {
	// Name identifies the limiter in hook events.
	Name string
	// Rate is the number of calls per second allowed for each key, above
	// 0 and at most [MaxLimiterRate]. Required.
	Rate float64
	// Burst is the most calls a key may make at once, from 1 to
	// [MaxLimiterBurst]. Default [DefaultLimiterBurst].
	Burst int
	// MaxKeys is the most keys tracked at once, from 1 to
	// [MaxLimiterKeys]. When it is reached, a new key takes the place of
	// the least recently used key whose bucket is full (among the 32 least
	// recently used), which loses nothing, since a forgotten key comes back
	// with a full bucket. If no such key exists, eviction fails closed: the
	// new key is refused with a [CodeRateLimited] error until one does, and
	// no tracked key's limit is ever reset early. Size MaxKeys above the
	// number of keys active within IdleTimeout. Default
	// [DefaultLimiterMaxKeys].
	MaxKeys int
	// IdleTimeout is how long a key must go unused before it is forgotten.
	// A key is forgotten only once its bucket has also refilled, so
	// forgetting it never resets its limit. Default
	// [DefaultLimiterIdleTimeout]; at most [MaxDurationLimit].
	IdleTimeout time.Duration
	// MaxWait is the longest [KeyedLimiter.Wait] waits for a token.
	// Default [DefaultLimiterMaxWait]; at most [MaxDurationLimit].
	MaxWait time.Duration
	// Clock is the time source. Default [SystemClock].
	Clock Clock
	// Hooks receive [Hooks.OnReject].
	Hooks Hooks
}

// KeyedLimiter is a set of token-bucket rate limiters
// ([golang.org/x/time/rate]), one per key, for example per tenant or per
// connector. Memory is bounded: at most MaxKeys keys are tracked, and keys
// unused for IdleTimeout, with a full bucket, are forgotten.
//
// It is safe for concurrent use. Every key lookup, eviction and token
// decision happens under one mutex, and every Clock reading is clamped to
// the newest time already used before it reaches a bucket, so the token
// buckets always see time in order. The mutex is held only for a few map
// and token bucket operations; no caller code (Clock, Context methods,
// hooks) runs under it, so a Clock or Context that calls back into the
// limiter cannot deadlock it.
type KeyedLimiter struct {
	name    string
	limit   rate.Limit
	burst   int
	maxKeys int
	idle    time.Duration
	maxWait time.Duration
	clock   Clock
	hooks   Hooks

	guard
	// latest is the newest time the limiter has used. Every Clock reading
	// is clamped to it (see observe) before it reaches a token bucket, so
	// the buckets never see time go backwards (rate.Limiter would rewind
	// its refill time and credit elapsed time twice).
	latest time.Time
	keys   map[string]*list.Element // of *limiterEntry
	lru    *list.List               // front: most recently used
}

type limiterEntry struct {
	key      string
	limiter  *rate.Limiter
	lastUsed time.Time
}

// NewKeyedLimiter validates cfg, applies defaults and returns a limiter.
// The error has code [CodeInvalidConfig].
func NewKeyedLimiter(cfg KeyedLimiterConfig) (*KeyedLimiter, error) {
	if cfg.Burst == 0 {
		cfg.Burst = DefaultLimiterBurst
	}
	if cfg.MaxKeys == 0 {
		cfg.MaxKeys = DefaultLimiterMaxKeys
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = DefaultLimiterIdleTimeout
	}
	if cfg.MaxWait == 0 {
		cfg.MaxWait = DefaultLimiterMaxWait
	}
	switch {
	case math.IsNaN(cfg.Rate) || cfg.Rate <= 0 || cfg.Rate > MaxLimiterRate:
		return nil, invalidConfig("keyed limiter: Rate must be above 0 and at most %v, got %v", MaxLimiterRate, cfg.Rate)
	case cfg.Burst < 1 || cfg.Burst > MaxLimiterBurst:
		return nil, invalidConfig("keyed limiter: Burst must be between 1 and %d, got %d", MaxLimiterBurst, cfg.Burst)
	case cfg.MaxKeys < 1 || cfg.MaxKeys > MaxLimiterKeys:
		return nil, invalidConfig("keyed limiter: MaxKeys must be between 1 and %d, got %d", MaxLimiterKeys, cfg.MaxKeys)
	case cfg.IdleTimeout < 0 || cfg.IdleTimeout > MaxDurationLimit:
		return nil, invalidConfig("keyed limiter: IdleTimeout must be between 0 and %v, got %v", MaxDurationLimit, cfg.IdleTimeout)
	case cfg.MaxWait < 0 || cfg.MaxWait > MaxDurationLimit:
		return nil, invalidConfig("keyed limiter: MaxWait must be between 0 and %v, got %v", MaxDurationLimit, cfg.MaxWait)
	}
	return &KeyedLimiter{
		name:    cfg.Name,
		limit:   rate.Limit(cfg.Rate),
		burst:   cfg.Burst,
		maxKeys: cfg.MaxKeys,
		idle:    cfg.IdleTimeout,
		maxWait: cfg.MaxWait,
		clock:   clockOrSystem(cfg.Clock),
		hooks:   cfg.Hooks,
		keys:    make(map[string]*list.Element),
		lru:     list.New(),
	}, nil
}

// Allow takes a token for key if one is available now. Otherwise it
// returns an error with code [CodeRateLimited] whose retry-after hint (see
// [RetryAfterOf]) is the time until a token is available, and calls
// [Hooks.OnReject]. A refused call changes no token state. If key is new
// and MaxKeys keys are tracked, a key is forgotten only if its bucket is
// full, so forgetting it loses nothing; if there is none, Allow refuses key
// with a [CodeRateLimited] error instead (see [KeyedLimiterConfig.MaxKeys]).
// The key never appears in the error.
func (l *KeyedLimiter) Allow(key string) error {
	d, full, ok := l.allow(key)
	switch {
	case ok:
		return nil
	case full:
		return l.rejectFull(key, d)
	}
	return l.reject(key, d, nil)
}

// allow is the decision of Allow, made under l.mu: whether a token was
// taken, or why not and the hint. The Clock is read before the lock, so a
// panicking Clock leaves the limiter unchanged and unlocked. A reading
// made stale by waiting for the lock is older than the true time, so it
// can only refill a bucket less (stricter, never looser), and observe
// clamps it to the newest time used. Hooks run in the caller, outside the
// lock.
func (l *KeyedLimiter) allow(key string) (d time.Duration, full, ok bool) {
	t := l.clock.Now()
	l.mu.Lock()
	defer l.unlock()
	now := l.observe(t)
	e, wait := l.lookup(key, now)
	if e == nil {
		return wait, true, false
	}
	if e.limiter.AllowN(now, 1) {
		return 0, false, true
	}
	return l.delay(e.limiter, now), false, false
}

// Wait takes a token for key, waiting for one if needed. It returns an
// error with code [CodeRateLimited], and calls [Hooks.OnReject], without
// waiting and without changing any token state if the wait would be longer
// than MaxWait or would reach ctx's deadline, or if key is new and cannot
// be tracked (see [KeyedLimiter.Allow]).
//
// If ctx ends while Wait waits, or the limiter's Clock has reached ctx's
// deadline when the wait ends, Wait returns a [CodeRateLimited] error that
// wraps ctx.Err() (or [context.DeadlineExceeded]) and gives the token
// back; when other callers used the key after the token was due, or
// reserved tokens after it, only the part they did not depend on is given
// back, so a cancelled wait can make the limit stricter for a moment but
// never looser. The hint of that error is the wait a new caller sees for
// the key at that moment (zero if the key was forgotten).
//
// If ctx is already done, or ends or reaches its deadline (by ctx or by the
// Clock) before a token is taken, Wait returns ctx.Err() or
// [context.DeadlineExceeded] without taking a token; if that happens
// before the key lookup, no key is created or forgotten. Wait never
// returns nil with a done context, or once the Clock has reached ctx's
// deadline.
//
// If ctx is found done by the check made together with the decision, Wait
// returns the context error, never a [CodeRateLimited] rejection. No
// Context method and no Clock call runs under the limiter's lock: ctx's
// Done channel and deadline are read before it, ctx.Err() after it.
//
// If the Clock panics, the panic propagates; the limiter is left unlocked
// and a token reserved for the wait is given back.
func (l *KeyedLimiter) Wait(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	v := viewOf(ctx)
	dec, d, res, stop := l.startWait(v, key)
	switch dec {
	case waitGranted:
		return nil
	case waitStopped:
		return stop.err(ctx)
	case waitFull:
		return l.rejectFull(key, d)
	case waitTooLong:
		return l.reject(key, d, nil)
	}
	// res holds the token reserved for the wait. The deferred release
	// gives it back on every exit that neither granted nor cancelled it:
	// a panic in the Clock.
	defer res.release()
	err := l.clock.Sleep(ctx, d)
	granted, hint, err := res.finish(ctx, v, err)
	if granted {
		return nil
	}
	return l.reject(key, hint, err)
}

// waitDecision is what the first critical section of Wait decided.
type waitDecision int

const (
	waitGranted  waitDecision = iota // a token was taken at once
	waitStopped                      // ctx stopped the call; nothing taken
	waitFull                         // key is new and cannot be tracked
	waitTooLong                      // the wait would not fit
	waitReserved                     // a token is reserved; wait d for it
)

// startWait is the first critical section of Wait. ctx is known only
// through v, taken before the lock; the Clock is read before the lock too,
// by lockFresh when ctx has a deadline, so the reading compared with it is
// never stale from waiting for the lock (if no fresh reading can be had,
// Wait stops with the deadline: it fails closed). A panicking Clock leaves
// the limiter unchanged and unlocked. The stop reason is turned into an
// error by the caller, after unlocking.
func (l *KeyedLimiter) startWait(v ctxView, key string) (waitDecision, time.Duration, *waitReservation, stopReason) {
	var t time.Time
	if v.hasDL {
		var ok bool
		if t, ok = l.lockFresh(l.clock.Now); !ok {
			return waitStopped, 0, nil, stoppedDeadline
		}
	} else {
		t = l.clock.Now()
		l.mu.Lock()
	}
	defer l.unlock()
	now := l.observe(t)
	// ctx may have ended, or the Clock may have passed its deadline, while
	// Wait waited for the lock or read the clock. Check before the lookup,
	// which changes state (it may create or forget keys).
	if r := v.stop(now, 0); r != notStopped {
		return waitStopped, 0, nil, r
	}
	e, wait := l.lookup(key, now)
	if e == nil {
		return waitFull, wait, nil, notStopped
	}
	// Check again immediately before any token is taken (AllowN or
	// ReserveN below); nothing between here and there blocks or runs
	// caller code, so ctx cannot be canceled by this call in between.
	if v.closed() {
		return waitStopped, 0, nil, stoppedDone
	}
	lim := e.limiter
	if lim.AllowN(now, 1) {
		return waitGranted, 0, nil, notStopped
	}
	d := l.delay(lim, now)
	if d > l.maxWait || v.hasDL && v.dl.Sub(now) <= d {
		return waitTooLong, d, nil, notStopped
	}
	// The wait fits: reserve, in the same critical section as the check,
	// so no other caller can change the bucket in between.
	res := &waitReservation{l: l, key: key, e: e, r: lim.ReserveN(now, 1)}
	d = res.r.DelayFrom(now)
	res.due = now.Add(d)
	return waitReserved, d, res, notStopped
}

// waitReservation is a token reserved by [KeyedLimiter.Wait] while it
// waits. It is granted (finish) or given back (finish or release) exactly
// once.
type waitReservation struct {
	l    *KeyedLimiter
	key  string
	e    *limiterEntry
	r    *rate.Reservation
	due  time.Time
	done bool // granted or given back
}

// finish ends the wait, whose Sleep returned err: it grants the token, or
// gives it back and returns the hint and the error to report. ctx is known
// only through v under the lock; the Clock is read before the lock (by
// lockFresh when ctx has a deadline: if no fresh reading can be had, the
// token is not granted), and ctx.Err() is called after it. If the Clock
// panics, done stays false and the caller's deferred release gives the
// token back.
func (w *waitReservation) finish(ctx context.Context, v ctxView, err error) (bool, time.Duration, error) {
	granted, hint, stop := w.settle(v, err == nil)
	if granted {
		return true, 0, nil
	}
	if err == nil {
		err = stop.err(ctx)
	}
	return false, hint, err
}

// settle is the critical section of finish. slept reports whether the
// wait ran its full length; if so, the token is granted unless ctx is
// done or the Clock has reached its deadline.
func (w *waitReservation) settle(v ctxView, slept bool) (bool, time.Duration, stopReason) {
	l := w.l
	var t time.Time
	stop := stoppedDeadline
	fresh := true
	if slept && v.hasDL {
		if t, fresh = l.lockFresh(l.clock.Now); !fresh {
			// No fresh reading: fail closed, never granting the token. It
			// is given back below as of the last reading, like any other
			// cancelled wait, and the hint is the bucket's delay after
			// that, which may be non-zero: later reservations can keep the
			// token from being refunded. A reading made stale by the
			// contention is older than the true time, so the hint can only
			// be longer than the true one, never shorter.
			l.mu.Lock()
		}
	} else {
		t = l.clock.Now()
		l.mu.Lock()
	}
	defer l.unlock()
	now := l.observe(t)
	if slept && fresh {
		// The wait finished, but ctx may have ended at the same moment, or
		// the Clock may be past ctx's deadline: never grant the token then.
		if stop = v.stop(now, 0); stop == notStopped {
			w.done = true
			return true, 0, notStopped
		}
	}
	return false, w.cancel(now), stop
}

// cancel gives the token back at now and returns the wait a new caller
// sees for the key. The caller holds l.mu. It runs no user code.
func (w *waitReservation) cancel(now time.Time) time.Duration {
	l := w.l
	// CancelAt gives nothing back once its time is past the token's due
	// time, so cancel as of the due time when that is safe: the key is
	// still tracked by this entry and no one used it after the due time,
	// so its bucket has not seen a later time.
	at := now
	cur, tracked := l.keys[w.key]
	if tracked && cur.Value.(*limiterEntry) == w.e && !w.due.After(now) && !w.e.lastUsed.After(w.due) {
		at = w.due
	}
	w.r.CancelAt(at)
	if at.After(w.e.lastUsed) {
		w.e.lastUsed = at
	}
	w.done = true
	// The hint is the wait a new caller would see now: that of the key's
	// current bucket (the reservation's own slot is stale once cancelled),
	// or none if the key was forgotten meanwhile.
	if !tracked {
		return 0
	}
	return l.delay(cur.Value.(*limiterEntry).limiter, now)
}

// release gives the token back if it was neither granted nor given back:
// Wait is unwinding from a panic in the Clock. It does not read the Clock
// again: it cancels as of the last time the key's bucket saw (lastUsed,
// which is never earlier than the bucket's own time, so the bucket's time
// never moves backwards), which gives the whole token back unless the
// token was already due by then.
func (w *waitReservation) release() {
	if w.done {
		return
	}
	w.l.mu.Lock()
	defer w.l.unlock()
	w.cancel(w.e.lastUsed)
}

// observe returns t, or the newest time the limiter has already used if
// that is later, and records the result as the newest. The caller holds
// l.mu.
func (l *KeyedLimiter) observe(t time.Time) time.Time {
	if t.After(l.latest) {
		l.latest = t
	}
	return l.latest
}

// delay returns how long until lim has a whole token at now, without
// changing lim. The caller holds l.mu.
func (l *KeyedLimiter) delay(lim *rate.Limiter, now time.Time) time.Duration {
	return l.until(lim, now, 1)
}

// until returns how long until lim has want tokens at now, without
// changing lim. It saturates instead of overflowing. The caller holds l.mu.
func (l *KeyedLimiter) until(lim *rate.Limiter, now time.Time, want float64) time.Duration {
	missing := want - lim.TokensAt(now)
	if missing <= 0 {
		return 0
	}
	ns := math.Ceil(missing / float64(l.limit) * float64(time.Second))
	if ns >= math.MaxInt64 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ns)
}

func (l *KeyedLimiter) reject(key string, d time.Duration, cause error) error {
	return l.rejectWith(key, d, fmt.Sprintf("limiter %q: next token in %v", l.name, d), cause)
}

// rejectFull refuses a new key because MaxKeys keys are tracked and none
// can be forgotten yet; d is the time until one can.
func (l *KeyedLimiter) rejectFull(key string, d time.Duration) error {
	detail := fmt.Sprintf("limiter %q: key capacity %d reached, a key can be forgotten in %v", l.name, l.maxKeys, d)
	return l.rejectWith(key, d, detail, nil)
}

func (l *KeyedLimiter) rejectWith(key string, d time.Duration, detail string, cause error) error {
	e := ErrRateLimited.WithDetail(detail)
	if cause != nil {
		e = e.WithCause(cause)
	}
	err := WithRetryAfter(e, d)
	l.hooks.reject(Rejection{Name: l.name, Key: key, Err: err})
	return err
}

// maxEvictScan bounds how many keys, least recently used first, lookup
// examines for one it can forget when MaxKeys is reached.
const maxEvictScan = 32

// lookup returns the entry of key, creating it if needed, and forgets idle
// keys. When key is new and MaxKeys keys are tracked, it forgets the least
// recently used key, among the maxEvictScan least recently used, whose
// bucket is full: such a key behaves exactly like a new one, so forgetting
// it never resets a limit. If there is none, eviction fails closed: lookup
// returns nil and the time until one of those buckets is full, and creates
// nothing. The caller holds l.mu and uses the entry before releasing it, so
// eviction can never orphan a limiter that a caller is about to take a
// token from.
func (l *KeyedLimiter) lookup(key string, now time.Time) (*limiterEntry, time.Duration) {
	if el, ok := l.keys[key]; ok {
		e := el.Value.(*limiterEntry)
		if now.After(e.lastUsed) {
			e.lastUsed = now
		}
		l.lru.MoveToFront(el)
		l.evictIdle(now)
		return e, 0
	}
	l.evictIdle(now)
	if len(l.keys) >= l.maxKeys {
		victim, wait := l.evictable(now)
		if victim == nil {
			return nil, wait
		}
		l.remove(victim)
	}
	e := &limiterEntry{key: key, limiter: rate.NewLimiter(l.limit, l.burst), lastUsed: now}
	l.keys[key] = l.lru.PushFront(e)
	return e, 0
}

// evictable returns the least recently used key, among the maxEvictScan
// least recently used, whose bucket is full at now, or nil and the
// shortest time until one of them is full. The caller holds l.mu.
func (l *KeyedLimiter) evictable(now time.Time) (*list.Element, time.Duration) {
	wait := time.Duration(math.MaxInt64)
	el := l.lru.Back()
	for n := 0; el != nil && n < maxEvictScan; n++ {
		d := l.until(el.Value.(*limiterEntry).limiter, now, float64(l.burst))
		if d == 0 {
			return el, 0
		}
		wait = min(wait, d)
		el = el.Prev()
	}
	return nil, wait
}

// evictIdle removes, least recently used first, keys unused for
// IdleTimeout whose bucket has refilled: such a key behaves exactly like a
// new one, so forgetting it never resets a limit early. It stops at the
// first key it must keep. Each key is removed once, so the cost is
// amortised O(1) per call.
func (l *KeyedLimiter) evictIdle(now time.Time) {
	for el := l.lru.Back(); el != nil; el = l.lru.Back() {
		e := el.Value.(*limiterEntry)
		if now.Sub(e.lastUsed) < l.idle || e.limiter.TokensAt(now) < float64(l.burst) {
			return
		}
		l.remove(el)
	}
}

func (l *KeyedLimiter) remove(el *list.Element) {
	delete(l.keys, el.Value.(*limiterEntry).key)
	l.lru.Remove(el)
}

// Len returns the number of keys tracked now.
func (l *KeyedLimiter) Len() int {
	l.mu.Lock()
	defer l.unlock()
	return len(l.keys)
}
