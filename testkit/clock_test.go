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
		{name: "stop fired drains", run: func(c *FakeClock, tm Timer) bool { c.Advance(time.Second); return tm.Stop() }, wantResult: false},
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
		{name: "reset fired drains stale value", run: func(c *FakeClock, tm Timer) bool {
			c.Advance(time.Second)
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
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("%T: Sleep = %v, want context.Canceled", c, err)
		}
		if err := c.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
			t.Errorf("%T: Sleep on done context = %v, want context.Canceled", c, err)
		}
	}
	f := NewFakeClock(epoch)
	if f.Timers() != 0 {
		t.Errorf("cancelled sleep left %d timers", f.Timers())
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
