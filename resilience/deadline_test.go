package resilience

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestWithMargin(t *testing.T) {
	t.Run("no deadline", func(t *testing.T) {
		ctx, cancel := WithMargin(context.Background(), time.Second)
		defer cancel()
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("deadline added")
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	pdl, _ := parent.Deadline()
	tests := []struct {
		name   string
		margin time.Duration
		want   time.Time
		done   bool
	}{
		{"shrinks", time.Minute, pdl.Add(-time.Minute), false},
		{"zero", 0, pdl, false},
		{"negative never extends", -time.Hour, pdl, false},
		{"min int", time.Duration(math.MinInt64), pdl, false},
		{"past", 2 * time.Hour, pdl.Add(-2 * time.Hour), true},
		{"max int", time.Duration(math.MaxInt64), pdl.Add(-time.Duration(math.MaxInt64)), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := WithMargin(parent, tt.margin)
			defer cancel()
			dl, ok := ctx.Deadline()
			if !ok || !dl.Equal(tt.want) {
				t.Fatalf("deadline = %v, want %v", dl, tt.want)
			}
			if tt.done != (ctx.Err() != nil) {
				t.Fatalf("Err = %v", ctx.Err())
			}
			if tt.done && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("Err = %v", ctx.Err())
			}
		})
	}
}

func TestWithAttemptTimeout(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pdl, _ := parent.Deadline()
	tests := []struct {
		name    string
		d       time.Duration
		shorter bool
	}{
		{"shorter", time.Second, true},
		{"longer never extends", time.Hour, false},
		{"zero", 0, false},
		{"negative", -time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := WithAttemptTimeout(parent, tt.d)
			defer cancel()
			dl, ok := ctx.Deadline()
			if !ok || dl.After(pdl) {
				t.Fatalf("deadline %v after parent %v", dl, pdl)
			}
			if tt.shorter != dl.Before(pdl) {
				t.Fatalf("deadline = %v, parent %v", dl, pdl)
			}
		})
	}
	ctx, cancel2 := WithAttemptTimeout(context.Background(), 0)
	defer cancel2()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("deadline added for d = 0")
	}
}

func TestRemaining(t *testing.T) {
	if _, ok := Remaining(context.Background(), nil); ok {
		t.Fatal("deadline reported for Background")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	fc := newFakeClock()
	if d, ok := Remaining(ctx, fc); !ok || d <= 0 || d > time.Hour {
		t.Fatalf("Remaining = %v, %v", d, ok)
	}
	fc.Advance(2 * time.Hour)
	if d, ok := Remaining(ctx, fc); !ok || d != 0 {
		t.Fatalf("Remaining after deadline = %v, %v", d, ok)
	}
	if d, ok := Remaining(ctx, nil); !ok || d <= 0 {
		t.Fatalf("Remaining(system) = %v, %v", d, ok)
	}
}
