package transform_test

import (
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

// Regression tests for the third review of the module (PR #65).

// A fieldless frame of math.MaxInt rows is filtered without scanning it.
func TestFilterFieldlessHugeFrame(t *testing.T) {
	got, err := transform.Filter(ctx, hugeFrame(t), transform.Or(),
		transform.WithLimits(transform.Limits{MaxRows: 10}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Len() != 0 {
		t.Fatalf("rows = %d, want 0 for a predicate that is never true", got.Len())
	}
}

// A cast cut by MaxRows keeps the rows before the cut, even when a later row
// would not convert.
func TestCastCapProbeNotConverted(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), "1", "bad"))
	got, err := transform.Cast(ctx, f, "v", frame.NonNull(frame.Int64),
		transform.WithLimits(transform.Limits{MaxRows: 1}))
	if err != nil {
		t.Fatalf("cast failed on the probe row: %v", err)
	}
	if got.Len() != 1 {
		t.Fatalf("rows = %d, want 1", got.Len())
	}
}

// A timestamp in year 0 at a whole-minute offset is valid as written.
func TestCastYearZeroWithOffset(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), "0000-01-01T00:00:00+01:00"))
	got, err := transform.Cast(ctx, f, "v", frame.NonNull(frame.Time))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))
	if v := values(t, got, "v")[0].(time.Time); !v.Equal(want) {
		t.Fatalf("got %v, want %v", v, want)
	}
}

// Without labels, ToWide keeps its value fields even when no row has a time.
func TestToWideNoLabelsEmptyKeepsFields(t *testing.T) {
	f := build(t, c("t", frame.NullableOf(frame.Time), nil), c("v", frame.NullableOf(frame.Float64), 1.0))
	got, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Field("v"); !ok {
		t.Fatalf("value field lost; fields = %v", got.Schema())
	}
}

// The series of a ToWide without labels counts against MaxFields.
func TestToWideNoLabelsFieldLimit(t *testing.T) {
	f := build(t, c("t", frame.NullableOf(frame.Time), nil), c("v", frame.NullableOf(frame.Float64), 1.0))
	_, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Values: []string{"v"}},
		transform.WithLimits(transform.Limits{MaxFields: 1}))
	if err == nil {
		t.Fatal("two output fields accepted under MaxFields 1")
	}
}
