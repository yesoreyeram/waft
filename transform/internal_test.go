package transform

import (
	"math"
	"math/big"
	"testing"
)

func TestCmpIntFloat(t *testing.T) {
	tests := []struct {
		i    int64
		f    float64
		want int
	}{
		{0, 0, 0},
		{0, math.Copysign(0, -1), 0},
		{1, 0.5, 1},
		{0, 0.5, -1},
		{-1, -0.5, -1},
		{0, -0.5, 1},
		{math.MaxInt64, 0x1p63, -1},
		{math.MinInt64, -0x1p63, 0},
		{math.MinInt64, -0x1p64, 1},
		{math.MaxInt64 - 1, float64(math.MaxInt64 - 1), -1}, // the float rounds up to 2^63
		{1<<53 + 1, 1 << 53, 1},                             // the integer has no exact float
		{0, math.Inf(1), -1},
		{0, math.Inf(-1), 1},
		{0, math.NaN(), 1},
	}
	for _, tt := range tests {
		if got := cmpIntFloat(tt.i, tt.f); got != tt.want {
			t.Errorf("cmpIntFloat(%d, %v) = %d, want %d", tt.i, tt.f, got, tt.want)
		}
	}
}

// FuzzCmpIntFloat checks cmpIntFloat against exact big.Float arithmetic.
func FuzzCmpIntFloat(f *testing.F) {
	f.Add(int64(1), 1.0)
	f.Add(int64(math.MaxInt64), 0x1p63)
	f.Add(int64(-5), -4.5)
	f.Fuzz(func(t *testing.T, i int64, x float64) {
		if math.IsNaN(x) {
			if cmpIntFloat(i, x) != 1 {
				t.Fatal("NaN must be smaller than every integer")
			}
			return
		}
		want := new(big.Float).SetInt64(i).Cmp(big.NewFloat(x))
		if got := cmpIntFloat(i, x); got != want {
			t.Fatalf("cmpIntFloat(%d, %v) = %d, want %d", i, x, got, want)
		}
	})
}

func TestPairedSurrogates(t *testing.T) {
	for s, want := range map[string]bool{
		`"a"`:              true,
		`"\ud83d\ude00"`:   true,
		`"\ud83d"`:         false,
		`"\ude00"`:         false,
		`"\ud83d\u0041"`:   false,
		`"\ud83dx"`:        false,
		`"\\ud83d"`:        true,
		`["\u0041", "\n"]`: true,
	} {
		if got := pairedSurrogates([]byte(s)); got != want {
			t.Errorf("pairedSurrogates(%s) = %v, want %v", s, got, want)
		}
	}
}
