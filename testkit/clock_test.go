package testkit

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

var epoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func TestFakeClockFiresTimersInOrder(t *testing.T) {
	tests := []struct {
		name    string
		timers  []time.Duration
		advance []time.Duration
		want    []int // indexes of timers in firing order
	}{
		{name: "nothing due", timers: []time.Duration{time.Second}, advance: []time.Duration{999 * time.Millisecond}, want: nil},
		{name: "exactly due", timers: []time.Duration{time.Second}, advance: []time.Duration{time.Second}, want: []int{0}},
		{name: "deadline order", timers: []time.Duration{3 * time.Second, time.Second, 2 * time.Second}, advance: []time.Duration{time.Minute}, want: []int{1, 2, 0}},
		{name: "ties in creation order", timers: []time.Duration{time.Second, time.Second, time.Second}, advance: []time.Duration{time.Second}, want: []int{0, 1, 2}},
		{name: "several advances", timers: []time.Duration{time.Second, 3 * time.Second}, advance: []time.Duration{2 * time.Second, 2 * time.Second}, want: []int{0, 1}},
		{name: "negative advance", timers: []time.Duration{time.Second}, advance: []time.Duration{-time.Hour}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewFakeClock(epoch)
			var timers []Timer
			index := map[*fakeTimer]int{}
			for i, d := range tt.timers {
				tm := c.NewTimer(d)
				timers = append(timers, tm)
				index[tm.(*fakeTimer)] = i
			}
			// Timers fire from the front of the pending queue, so its
			// order is the firing order.
			var queue []int
			for _, ft := range c.timers {
				queue = append(queue, index[ft])
			}
			for _, d := range tt.advance {
				c.Advance(d)
			}
			var order []int
			for _, i := range queue {
				select {
				case <-timers[i].C():
					order = append(order, i)
				default:
				}
			}
			if !slices.Equal(order, tt.want) {
				t.Fatalf("fired %v, want %v", order, tt.want)
			}
			if pending := c.Timers(); pending != len(tt.timers)-len(tt.want) {
				t.Errorf("Timers() = %d, want %d", pending, len(tt.timers)-len(tt.want))
			}
		})
	}
}

func TestFakeClockTimerReceivesDeadline(t *testing.T) {
	c := NewFakeClock(epoch)
	ch := c.After(5 * time.Second)
	c.Advance(time.Minute)
	if got := <-ch; !got.Equal(epoch.Add(5 * time.Second)) {
		t.Errorf("timer delivered %v, want %v", got, epoch.Add(5*time.Second))
	}
	if got := c.Now(); !got.Equal(epoch.Add(time.Minute)) {
		t.Errorf("Now() = %v, want %v", got, epoch.Add(time.Minute))
	}
}

func TestFakeClockSet(t *testing.T) {
	c := NewFakeClock(epoch)
	tm := c.NewTimer(time.Hour)
	c.Set(epoch.Add(-time.Hour)) // ignored: time never goes backwards
	if !c.Now().Equal(epoch) {
		t.Fatalf("Now() = %v after setting the past", c.Now())
	}
	c.Set(epoch.Add(2 * time.Hour))
	select {
	case <-tm.C():
	default:
		t.Fatal("timer did not fire")
	}
}

func TestFakeTimerZeroDurationFiresAtOnce(t *testing.T) {
	c := NewFakeClock(epoch)
	for _, d := range []time.Duration{0, -time.Second} {
		select {
		case got := <-c.After(d):
			if !got.Equal(epoch) {
				t.Errorf("After(%v) = %v, want %v", d, got, epoch)
			}
		default:
			t.Errorf("After(%v) did not fire at once", d)
		}
	}
}

func TestFakeTimerStopAndReset(t *testing.T) {
	tests := []struct {
		name       string
		run        func(c *FakeClock, tm Timer) bool
		wantResult bool
		wantFire   bool
	}{
		{name: "stop active", run: func(c *FakeClock, tm Timer) bool { return tm.Stop() }, wantResult: true},
		{name: "stop twice", run: func(c *FakeClock, tm Timer) bool { tm.Stop(); return tm.Stop() }, wantResult: false},
		// A fired timer whose time was not received is still active, as
		// with time.Timer since Go 1.23; Stop discards the time.
		{name: "stop fired unreceived drains", run: func(c *FakeClock, tm Timer) bool { c.Advance(time.Second); return tm.Stop() }, wantResult: true},
		{name: "stop fired received", run: func(c *FakeClock, tm Timer) bool { c.Advance(time.Second); <-tm.C(); return tm.Stop() }, wantResult: false},
		{name: "reset active", run: func(c *FakeClock, tm Timer) bool {
			r := tm.Reset(2 * time.Second)
			c.Advance(time.Second) // old deadline: must not fire
			return r
		}, wantResult: true},
		{name: "reset then due", run: func(c *FakeClock, tm Timer) bool {
			r := tm.Reset(2 * time.Second)
			c.Advance(2 * time.Second)
			return r
		}, wantResult: true, wantFire: true},
		{name: "reset fired unreceived drains stale value", run: func(c *FakeClock, tm Timer) bool {
			c.Advance(time.Second)
			return tm.Reset(time.Hour)
		}, wantResult: true},
		{name: "reset fired received", run: func(c *FakeClock, tm Timer) bool {
			c.Advance(time.Second)
			<-tm.C()
			return tm.Reset(time.Hour)
		}, wantResult: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewFakeClock(epoch)
			tm := c.NewTimer(time.Second)
			if got := tt.run(c, tm); got != tt.wantResult {
				t.Errorf("result = %v, want %v", got, tt.wantResult)
			}
			fired := false
			select {
			case <-tm.C():
				fired = true
			default:
			}
			if fired != tt.wantFire {
				t.Errorf("fired = %v, want %v", fired, tt.wantFire)
			}
		})
	}
}

// TestTimerMatchesRealClock checks that FakeClock timers report the same
// Stop and Reset results as real time.Timer values, and that neither
// delivers a stale time afterwards.
func TestTimerMatchesRealClock(t *testing.T) {
	const d = time.Millisecond
	tests := []struct {
		name string
		run  func(tm Timer, fire func()) bool
	}{
		{name: "stop active", run: func(tm Timer, fire func()) bool { return tm.Stop() }},
		{name: "stop twice", run: func(tm Timer, fire func()) bool { tm.Stop(); return tm.Stop() }},
		{name: "stop fired unreceived", run: func(tm Timer, fire func()) bool { fire(); return tm.Stop() }},
		{name: "stop fired received", run: func(tm Timer, fire func()) bool { fire(); <-tm.C(); return tm.Stop() }},
		{name: "reset fired unreceived", run: func(tm Timer, fire func()) bool { fire(); return tm.Reset(time.Hour) }},
		{name: "reset fired received", run: func(tm Timer, fire func()) bool { fire(); <-tm.C(); return tm.Reset(time.Hour) }},
		{name: "reset stopped", run: func(tm Timer, fire func()) bool { tm.Stop(); return tm.Reset(time.Hour) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			real := RealClock{}.NewTimer(d)
			// Sleeping well past d lets the real timer fire.
			want := tt.run(real, func() { time.Sleep(50 * d) })
			real.Stop()

			c := NewFakeClock(epoch)
			fake := c.NewTimer(d)
			if got := tt.run(fake, func() { c.Advance(d) }); got != want {
				t.Errorf("FakeClock result = %v, RealClock result = %v", got, want)
			}
			select {
			case <-fake.C():
				t.Error("FakeClock timer delivered a stale time")
			default:
			}
		})
	}
}

func TestFakeClockConcurrentAdvance(t *testing.T) {
	const n = 100
	c := NewFakeClock(epoch)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { c.Advance(time.Second) })
	}
	wg.Wait()
	if got, want := c.Now(), epoch.Add(n*time.Second); !got.Equal(want) {
		t.Errorf("Now() = %v after %d concurrent advances, want %v", got, n, want)
	}
}

func TestFakeClockSleep(t *testing.T) {
	c := NewFakeClock(epoch)
	ctx := context.Background()
	done := make(chan error, 1)
	go func() { done <- c.Sleep(ctx, time.Minute) }()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.WaitForTimers(waitCtx, 1); err != nil {
		t.Fatalf("WaitForTimers: %v", err)
	}
	c.Advance(time.Minute)
	if err := <-done; err != nil {
		t.Fatalf("Sleep = %v", err)
	}
}

func TestSleepCancelled(t *testing.T) {
	for _, c := range []Clock{NewFakeClock(epoch), RealClock{}} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- c.Sleep(ctx, time.Hour) }()
		if f, ok := c.(*FakeClock); ok {
			// Cancel only once the sleep's timer is scheduled, so the check
			// below proves cancellation removes it.
			if err := f.WaitForTimers(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("%T: Sleep = %v, want context.Canceled", c, err)
		}
		if err := c.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
			t.Errorf("%T: Sleep on done context = %v, want context.Canceled", c, err)
		}
		if f, ok := c.(*FakeClock); ok && f.Timers() != 0 {
			t.Errorf("cancelled sleep left %d timers", f.Timers())
		}
	}
}

func TestSleepZero(t *testing.T) {
	for _, c := range []Clock{NewFakeClock(epoch), RealClock{}} {
		if err := c.Sleep(context.Background(), 0); err != nil {
			t.Errorf("%T: Sleep(0) = %v", c, err)
		}
	}
}

func TestWaitForTimersContextDone(t *testing.T) {
	c := NewFakeClock(epoch)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := c.WaitForTimers(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitForTimers = %v, want deadline exceeded", err)
	}
}

func TestFakeClockConcurrentUse(t *testing.T) {
	c := NewFakeClock(epoch)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			tm := c.NewTimer(time.Second)
			_ = c.Now()
			tm.Reset(time.Millisecond)
			tm.Stop()
		})
		wg.Go(func() { c.Advance(time.Millisecond) })
	}
	wg.Wait()
}

func TestRealClock(t *testing.T) {
	var c Clock = RealClock{}
	before := time.Now()
	if now := c.Now(); now.Before(before) {
		t.Errorf("Now() = %v, before %v", now, before)
	}
	<-c.After(time.Millisecond)
	tm := c.NewTimer(time.Hour)
	if !tm.Reset(time.Millisecond) {
		t.Error("Reset of active timer returned false")
	}
	<-tm.C()
	if tm.Stop() {
		t.Error("Stop of fired timer returned true")
	}
	if err := c.Sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("Sleep = %v", err)
	}
}

func TestFakeClockDropsFiredAndStoppedTimers(t *testing.T) {
	c := NewFakeClock(time.Unix(0, 0))
	fired := c.NewTimer(time.Second)
	stopped := c.NewTimer(time.Hour)
	kept := c.NewTimer(2 * time.Hour)
	stopped.Stop()
	c.Advance(time.Minute)
	<-fired.C()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.timers) != 1 || c.timers[0] != kept {
		t.Fatalf("pending timers = %d, want only the unfired one", len(c.timers))
	}
	// The backing array must not keep fired or stopped timers alive.
	for i, o := range c.timers[len(c.timers):cap(c.timers)] {
		if o != nil {
			t.Errorf("freed slot %d still holds a timer", len(c.timers)+i)
		}
	}
}

func TestFakeClockFiresManyTimersInOrder(t *testing.T) {
	c := NewFakeClock(time.Unix(0, 0))
	const n = 1000
	timers := make([]Timer, n)
	for i := range timers {
		timers[i] = c.NewTimer(time.Duration(n-i) * time.Millisecond) // scheduled in reverse
	}
	c.Advance(time.Hour)
	for i := range timers {
		got := <-timers[i].C()
		if want := time.Unix(0, 0).Add(time.Duration(n-i) * time.Millisecond); !got.Equal(want) {
			t.Fatalf("timer %d fired at %v, want %v", i, got, want)
		}
	}
	if c.Timers() != 0 {
		t.Errorf("Timers() = %d after all fired", c.Timers())
	}
}

func TestFakeClockResetKeepsCreationOrder(t *testing.T) {
	// Timers with equal deadlines fire in creation order, even when the
	// first was reset after the second was created. Both channels are
	// buffered, so the order is read from the clock's queue.
	c := NewFakeClock(time.Unix(0, 0))
	first := c.NewTimer(time.Hour)
	second := c.NewTimer(time.Second)
	first.Reset(time.Second)
	c.mu.Lock()
	queued := []Timer{c.timers[0], c.timers[1]}
	c.mu.Unlock()
	if queued[0] != first || queued[1] != second {
		t.Error("after Reset, a timer created earlier is queued after one created later with the same deadline")
	}
	c.Advance(time.Second)
	<-first.C()
	<-second.C()
}
