package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// FuzzBackoff checks that every policy NewRetryPolicy accepts computes
// ceilings that are never negative, never above MaxDelay, strictly
// increasing until MaxDelay when the multiplier is above 1,
// and jittered delays within [0, ceiling], for any attempt number.
func FuzzBackoff(f *testing.F) {
	f.Add(int64(100*time.Millisecond), int64(10*time.Second), 2.0, 5, uint64(1))
	f.Add(int64(1), int64(MaxDurationLimit), MaxMultiplierLimit, 100, uint64(2))
	f.Add(int64(time.Hour), int64(time.Hour), 1.0, 1, uint64(3))
	f.Add(int64(1), int64(time.Microsecond), 1.5, 50, uint64(7))
	f.Add(int64(100*time.Millisecond), int64(10*time.Second), 1.0000001, 100, uint64(8))
	f.Add(int64(-1), int64(math.MaxInt64), math.Inf(1), -5, uint64(4))
	f.Add(int64(0), int64(0), 0.0, 0, uint64(5))
	f.Add(int64(math.MaxInt64), int64(math.MinInt64), math.NaN(), math.MaxInt, uint64(6))
	f.Fuzz(func(t *testing.T, initial, maxDelay int64, mult float64, retries int, seed uint64) {
		p, err := NewRetryPolicy(RetryConfig{
			InitialDelay: time.Duration(initial),
			MaxDelay:     time.Duration(maxDelay),
			Multiplier:   mult,
			Rand:         rand.New(rand.NewPCG(seed, seed)),
		})
		if err != nil {
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("unexpected error %v", err)
			}
			return
		}
		n := min(max(retries, 1)%200, 200)
		prev := time.Duration(0)
		for r := 1; r <= n; r++ {
			c := backoffCeiling(p.initialDelay, p.maxDelay, p.multiplier, r)
			if c < 0 || c > p.maxDelay || c < prev {
				t.Fatalf("retry %d: ceiling %v (prev %v, max %v)", r, c, prev, p.maxDelay)
			}
			if p.multiplier > 1 && prev != 0 && prev < p.maxDelay && c <= prev {
				t.Fatalf("retry %d: ceiling %v did not grow from %v (multiplier %v)", r, c, prev, p.multiplier)
			}
			if j := p.jitter(c); j < 0 || j > c {
				t.Fatalf("retry %d: jitter %v outside [0, %v]", r, j, c)
			}
			prev = c
		}
	})
}

// FuzzBreaker drives a breaker through random sequences of admissions,
// completions and clock advances and checks its invariants: the number of
// probes in flight never exceeds HalfOpenProbes, the half-open counters
// agree with the calls in flight, and an open breaker admits nothing.
func FuzzBreaker(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 1, 1, 3, 0, 0, 0, 2, 2, 2}, uint8(2), uint8(3))
	f.Add([]byte{0, 1, 3, 0, 0, 4, 2, 0, 5, 3, 0, 2}, uint8(1), uint8(1))
	f.Add([]byte("random sequence of breaker events"), uint8(3), uint8(2))
	f.Fuzz(func(t *testing.T, ops []byte, probes, consecutive uint8) {
		fc := newFakeClock()
		b, err := NewCircuitBreaker(CircuitBreakerConfig{
			ConsecutiveFailures: int(consecutive % 5),
			FailureRatio:        0.5,
			MinRequests:         4,
			Window:              time.Second,
			WindowBuckets:       4,
			OpenDuration:        time.Second,
			HalfOpenProbes:      int(probes%4) + 1,
			Clock:               fc,
		})
		if err != nil {
			t.Fatal(err)
		}
		type call struct{ gen uint64 }
		var inflight []call
		for i, op := range ops {
			switch op % 6 {
			case 0, 1: // admit
				b.mu.Lock()
				wasOpen := b.state == StateOpen && fc.Now().Before(b.openUntil)
				b.mu.Unlock()
				p, _, _, err := b.admit(context.Background())
				if err == nil {
					if wasOpen {
						t.Fatalf("op %d: open breaker admitted a call", i)
					}
					inflight = append(inflight, call{p.gen})
				} else if !errors.Is(err, ErrCircuitOpen) {
					t.Fatalf("op %d: admit error %v", i, err)
				}
			case 2, 3, 4: // complete the oldest call
				if len(inflight) == 0 {
					continue
				}
				c := inflight[0]
				inflight = inflight[1:]
				b.record(context.Background(), c.gen, outcome(op%3), fc.Now)
			case 5:
				fc.Advance(time.Duration(op) * 10 * time.Millisecond)
			}
			b.mu.Lock()
			if b.state == StateHalfOpen {
				current := 0
				for _, c := range inflight {
					if c.gen == b.gen {
						current++
					}
				}
				if b.admitted > b.probes || b.admitted != b.successes+current {
					t.Fatalf("op %d: admitted %d, successes %d, in flight %d, probes %d",
						i, b.admitted, b.successes, current, b.probes)
				}
			} else if b.admitted != 0 || b.successes != 0 {
				t.Fatalf("op %d: %v with admitted %d successes %d", i, b.state, b.admitted, b.successes)
			}
			if b.state < StateClosed || b.state > StateHalfOpen {
				t.Fatalf("op %d: invalid state %v", i, b.state)
			}
			b.mu.Unlock()
		}
	})
}

// FuzzKeyedLimiter checks that the limiter never tracks more than MaxKeys
// keys, keeps its map and LRU list in step, and gives sane retry-after
// hints, for any sequence of keys and clock advances.
// FuzzWindow feeds the breaker's window interleaved fresh and stale
// samples and checks that its newest bucket never moves back and that no
// sample within the window is lost: the counts always match a model where
// each sample lands in max(its own bucket, the newest bucket so far).
func FuzzWindow(f *testing.F) {
	f.Add([]byte{20, 4, 21, 0, 30, 1, 2}, uint8(4))
	f.Add([]byte{255, 0, 255, 0}, uint8(1))
	f.Fuzz(func(t *testing.T, samples []byte, buckets uint8) {
		n := int64(buckets%8) + 1
		epoch := time.Unix(0, 0)
		w := newWindow(epoch, time.Duration(n)*time.Second, int(n)) // 1s buckets
		var model []int64                                           // bucket of each sample
		var failures []bool
		head := int64(-1)
		for i, s := range samples {
			raw := int64(s % 64) // seconds since epoch; often stale
			failure := s >= 128
			w.add(epoch.Add(time.Duration(raw)*time.Second+time.Duration(s%7)*100*time.Millisecond), failure)
			eff := max(raw, head)
			if w.head < head {
				t.Fatalf("sample %d: head moved back from %d to %d", i, head, w.head)
			}
			head = eff
			if w.head != head {
				t.Fatalf("sample %d: head %d, model %d", i, w.head, head)
			}
			model = append(model, eff)
			failures = append(failures, failure)
			wantTotal, wantFailed := 0, 0
			for j, b := range model {
				if b > head-n {
					wantTotal++
					if failures[j] {
						wantFailed++
					}
				}
			}
			// A stale query time is clamped to the newest bucket too.
			for _, q := range []time.Time{epoch, epoch.Add(time.Duration(head) * time.Second)} {
				total, failed := w.counts(q)
				if total != wantTotal || failed != wantFailed {
					t.Fatalf("sample %d: counts(%v) = %d, %d; want %d, %d", i, q.Sub(epoch), total, failed, wantTotal, wantFailed)
				}
			}
		}
	})
}

func FuzzKeyedLimiter(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 200, 1, 2}, uint8(3))
	f.Add([]byte("aaaaabbbbbcccccdddddeeeee"), uint8(1))
	f.Fuzz(func(t *testing.T, ops []byte, maxKeys uint8) {
		fc := newFakeClock()
		l, err := NewKeyedLimiter(KeyedLimiterConfig{
			Rate: 1, Burst: 2, MaxKeys: int(maxKeys%8) + 1, IdleTimeout: time.Second, Clock: fc,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			if op >= 200 {
				fc.Advance(time.Duration(op-200) * 100 * time.Millisecond)
				continue
			}
			err := l.Allow(fmt.Sprint(op % 16))
			if err != nil {
				if d, ok := RetryAfterOf(err); !ok || d <= 0 || d > 2*time.Second {
					t.Fatalf("bad hint %v, %v", d, ok)
				}
			}
			if n := l.Len(); n > l.maxKeys || n != l.lru.Len() {
				t.Fatalf("Len %d, list %d, max %d", n, l.lru.Len(), l.maxKeys)
			}
		}
		_ = l.Wait(context.Background(), "w")
	})
}

// FuzzRetryBudget checks that the budget never allows more retries than
// it earned plus the per-second allowance, for any sequence of requests
// and retries.
func FuzzRetryBudget(f *testing.F) {
	f.Add([]byte{0, 0, 1, 1, 1, 0, 1}, uint16(100), uint8(2))
	f.Add([]byte{1, 1, 1, 1}, uint16(1000), uint8(0))
	f.Fuzz(func(t *testing.T, ops []byte, ratioMilli uint16, minPerSec uint8) {
		ratio := float64(ratioMilli%1001) / 1000
		b, err := NewRetryBudget(RetryBudgetConfig{Ratio: ratio, MinPerSecond: float64(minPerSec % 5), Burst: 3, Clock: newFakeClock()})
		if err != nil {
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatal(err)
			}
			return
		}
		earned, allowed := int64(0), int64(0)
		for _, op := range ops {
			if op%2 == 0 {
				b.RecordRequest()
				earned += b.deposit
			} else if b.AllowRetry() {
				allowed++
			}
			if a := b.Available(); a < 0 || a > 3 {
				t.Fatalf("Available = %d", a)
			}
		}
		// The clock never moves, so the allowance gives at most its burst.
		allowance := int64(0)
		if b.reserve != nil {
			allowance = int64(b.reserve.burst)
		}
		if allowed > earned/budgetScale+allowance {
			t.Fatalf("allowed %d > earned %d + allowance %d", allowed, earned/budgetScale, allowance)
		}
	})
}
