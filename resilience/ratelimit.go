package resilience

import (
	"container/list"
	"context"
	"fmt"
	"math"
	"sync"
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
	// [MaxLimiterKeys]. When it is reached, the least recently used key is
	// forgotten to make room, which gives that key a fresh, full bucket the
	// next time it is seen; size MaxKeys above the number of keys active
	// within IdleTimeout. Default [DefaultLimiterMaxKeys].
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
// It is safe for concurrent use. Every clock read, key lookup, eviction and
// token decision happen under one mutex, so the token buckets always see
// time in order. The mutex is held only for a few map and token
// bucket operations; waits and hooks run outside it.
type KeyedLimiter struct {
	name    string
	limit   rate.Limit
	burst   int
	maxKeys int
	idle    time.Duration
	maxWait time.Duration
	clock   Clock
	hooks   Hooks

	mu   sync.Mutex
	keys map[string]*list.Element // of *limiterEntry
	lru  *list.List               // front: most recently used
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
// [Hooks.OnReject]. A refused call changes no state. The key never appears
// in the error.
func (l *KeyedLimiter) Allow(key string) error {
	l.mu.Lock()
	now := l.clock.Now()
	lim := l.limiter(key, now)
	if lim.AllowN(now, 1) {
		l.mu.Unlock()
		return nil
	}
	d := l.delay(lim, now)
	l.mu.Unlock()
	return l.reject(key, d, nil)
}

// Wait takes a token for key, waiting for one if needed. It returns an
// error with code [CodeRateLimited], and calls [Hooks.OnReject], without
// waiting and without changing any state if the wait would be longer than
// MaxWait or would reach ctx's deadline. If ctx ends while it waits, it
// returns a [CodeRateLimited] error that wraps ctx.Err() and gives the
// token back; when other callers reserved tokens after it, only the part
// they did not depend on is given back, so a cancelled wait can make the
// limit stricter for a moment but never looser. The hint of that error is
// the wait a new caller sees for the key at that moment (zero if the key
// was forgotten). If ctx is already done, or ends before a token is taken
// (while Wait waits for the limiter's lock, reads the clock or looks up the
// key), Wait returns ctx.Err() without taking a token. Wait never
// returns nil with a done context.
func (l *KeyedLimiter) Wait(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := l.clock.Now()
	lim := l.limiter(key, now)
	// ctx may have ended while waiting for the lock, reading the clock or
	// looking up the key. Check immediately before any token is taken
	// (AllowN or ReserveN below); nothing between here and there blocks.
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return err
	}
	if lim.AllowN(now, 1) {
		l.mu.Unlock()
		return nil
	}
	d := l.delay(lim, now)
	if dl, ok := ctx.Deadline(); d > l.maxWait || ok && dl.Sub(now) <= d {
		l.mu.Unlock()
		return l.reject(key, d, nil)
	}
	// The wait fits: reserve, in the same critical section as the check,
	// so no other caller can change the bucket in between.
	r := lim.ReserveN(now, 1)
	d = r.DelayFrom(now)
	l.mu.Unlock()
	err := l.clock.Sleep(ctx, d)
	if err == nil {
		// The wait finished, but ctx may have ended at the same moment:
		// never report success with a done context.
		err = ctx.Err()
	}
	if err != nil {
		l.mu.Lock()
		now = l.clock.Now()
		r.CancelAt(now)
		// The hint is the wait a new caller would see now: that of the
		// key's current bucket (the reservation's own slot is stale once
		// cancelled), or none if the key was forgotten meanwhile.
		d = 0
		if el, ok := l.keys[key]; ok {
			d = l.delay(el.Value.(*limiterEntry).limiter, now)
		}
		l.mu.Unlock()
		return l.reject(key, d, err)
	}
	return nil
}

// delay returns how long until lim has a whole token at now, without
// changing lim. It saturates instead of overflowing. The caller holds l.mu.
func (l *KeyedLimiter) delay(lim *rate.Limiter, now time.Time) time.Duration {
	missing := 1 - lim.TokensAt(now)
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
	e := ErrRateLimited.WithDetail(fmt.Sprintf("limiter %q: next token in %v", l.name, d))
	if cause != nil {
		e = e.WithCause(cause)
	}
	err := WithRetryAfter(e, d)
	l.hooks.reject(Rejection{Name: l.name, Key: key, Err: err})
	return err
}

// limiter returns the limiter of key, creating it if needed, and forgets
// idle keys and, when MaxKeys is reached, the least recently used one. The
// caller holds l.mu and uses the limiter before releasing it, so eviction
// can never orphan a limiter that a caller is about to take a token from.
func (l *KeyedLimiter) limiter(key string, now time.Time) *rate.Limiter {
	if el, ok := l.keys[key]; ok {
		e := el.Value.(*limiterEntry)
		e.lastUsed = now
		l.lru.MoveToFront(el)
		l.evictIdle(now)
		return e.limiter
	}
	l.evictIdle(now)
	for len(l.keys) >= l.maxKeys {
		l.remove(l.lru.Back())
	}
	e := &limiterEntry{key: key, limiter: rate.NewLimiter(l.limit, l.burst), lastUsed: now}
	l.keys[key] = l.lru.PushFront(e)
	return e.limiter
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
	defer l.mu.Unlock()
	return len(l.keys)
}
