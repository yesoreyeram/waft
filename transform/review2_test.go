package transform_test

import (
	"math"
	"testing"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

// Regression tests for the second review of the module (PR #65).

// A median between two negative infinities is -Inf, as it is for positive ones.
func TestMedianNegativeInfinity(t *testing.T) {
	negInf := math.Inf(-1)
	f := build(t, c("v", frame.NonNull(frame.Float64), negInf, -1.0))
	got, err := transform.GroupBy(ctx, f, nil, []transform.Agg{transform.Percentile("v", 50, "p50")})
	if err != nil {
		t.Fatal(err)
	}
	if p := values(t, got, "p50")[0].(float64); !math.IsInf(p, -1) {
		t.Fatalf("p50 = %v, want -Inf", p)
	}
}

// A failed conversion is counted only when its row is kept, so a row cut by
// MaxRows is not reported.
func TestCastNullCountsKeptRowsOnly(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), "1", "bad"))
	got, err := transform.Cast(ctx, f, "v", frame.NullableOf(frame.Int64),
		transform.WithLimits(transform.Limits{MaxRows: 1}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got.Meta().Reasons {
		if r.Count != 0 {
			t.Fatalf("reason %q counts %d, want the kept rows only (none failed)", r.Message, r.Count)
		}
	}
	if got.Len() != 1 {
		t.Fatalf("rows = %d, want 1", got.Len())
	}
}

// Null is detected from the text: leading and trailing JSON whitespace around
// the literal is still null, and no value is decoded.
func TestCastJSONNullWithWhitespace(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), " \n null \t"))
	if _, err := transform.Cast(ctx, f, "v", frame.NullableOf(frame.JSON)); err != nil {
		t.Fatalf("null with surrounding whitespace rejected: %v", err)
	}
}
