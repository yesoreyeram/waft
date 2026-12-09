package transform_test

import (
	"context"
	"math"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

// Regression tests for the first review of the module (PR #65).

// countdownCtx is a context whose Err is nil for the first n calls and
// context.Canceled afterwards, so a test can cancel between two checks.
type countdownCtx struct {
	context.Context
	left atomic.Int64
}

func countdown(n int64) *countdownCtx {
	c := &countdownCtx{Context: context.Background()}
	c.left.Store(n)
	return c
}

func (c *countdownCtx) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// hugeFrame decodes a frame without fields that claims math.MaxInt rows.
func hugeFrame(t *testing.T) *frame.Frame {
	t.Helper()
	var f frame.Frame
	err := f.UnmarshalJSON([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":9223372036854775807,"bytes":0}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != math.MaxInt {
		t.Fatalf("rows = %d", f.Len())
	}
	return &f
}

// Thread 4849335666: defaults are not mutable package state.
func TestDefaultLimitsIsACopy(t *testing.T) {
	l := transform.DefaultLimits()
	l.MaxRows = 1
	if got := transform.DefaultLimits().MaxRows; got != 1_000_000 {
		t.Fatalf("DefaultLimits().MaxRows = %d after changing a copy", got)
	}
}

// Threads 4849335719 and 4849335760: allocation is bounded by the output
// cap, not by the input's row count.
func TestHugeZeroColumnFrame(t *testing.T) {
	f := hugeFrame(t)
	lim := transform.WithLimits(transform.Limits{MaxRows: 10})
	for name, run := range map[string]func() (*frame.Frame, error){
		"limit":       func() (*frame.Frame, error) { return transform.Limit(ctx, f, 0, math.MaxInt, lim) },
		"limit tail":  func() (*frame.Frame, error) { return transform.Limit(ctx, f, math.MaxInt-3, math.MaxInt, lim) },
		"sort no key": func() (*frame.Frame, error) { return transform.Sort(ctx, f, nil, lim) },
		"select":      func() (*frame.Frame, error) { return transform.Select(ctx, f, nil, lim) },
		"rename":      func() (*frame.Frame, error) { return transform.Rename(ctx, f, nil, lim) },
		"dedupe":      func() (*frame.Frame, error) { return transform.Dedupe(ctx, f, nil, lim) },
	} {
		t.Run(name, func(t *testing.T) {
			got, err := run()
			if err != nil {
				t.Fatal(err)
			}
			want, status := 10, frame.StatusTruncated
			switch name {
			case "limit tail":
				want, status = 3, frame.StatusComplete
			case "dedupe":
				want, status = 1, frame.StatusComplete
			}
			if got.Len() != want || got.Status() != status {
				t.Fatalf("got %d rows, %s; want %d, %s", got.Len(), got.Status(), want, status)
			}
		})
	}
}

// Threads 4849335815 and 4849335867: a wide field name holds label values,
// so it is classified as the most sensitive of its labels and value, and
// ToLong's series field keeps that classification.
func TestWideNamesCarryLabelClassification(t *testing.T) {
	b, err := frame.NewBuilder([]frame.FieldDef{
		{Name: "time", Type: frame.NonNull(frame.Time)},
		{Name: "email", Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Classification: frame.ClassPII}},
		{Name: "logins", Type: frame.NonNull(frame.Int64), Meta: frame.FieldMeta{Classification: frame.ClassPublic, Unit: "count"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = b.AppendRow(ts(1), "a@example.com", int64(3))
	f, _ := b.Build()
	w, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "time", Labels: []string{"email"}, Values: []string{"logins"}})
	if err != nil {
		t.Fatal(err)
	}
	fd := w.Fields()[1]
	eq(t, fd.Meta(), frame.FieldMeta{Classification: frame.ClassPII, Unit: "count"})

	l, err := transform.ToLong(ctx, w, transform.LongSpec{Time: "time"})
	if err != nil {
		t.Fatal(err)
	}
	series, _ := l.Field("series")
	eq(t, series.Meta().Classification, frame.ClassPII)
}

// Thread 4849335920: MaxRows math.MaxInt does not overflow.
func TestCastMaxIntRows(t *testing.T) {
	f := build(t, c("v", str, "1"))
	got, err := transform.Cast(ctx, f, "v", i64, transform.WithLimits(transform.Limits{MaxRows: math.MaxInt}))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "v"), []any{int64(1)})
}

// Thread 4849335981: a time whose offset has seconds keeps its instant
// through a cast to string and back.
func TestCastTimeOffsetSeconds(t *testing.T) {
	for _, off := range []int{61, -3599, 24*3600 + 60, 3600} {
		when := time.Date(2026, 12, 1, 10, 0, 0, 7, time.FixedZone("x", off))
		f := build(t, c("v", frame.NonNull(frame.Time), when))
		s, err := transform.Cast(ctx, f, "v", str)
		if err != nil {
			t.Fatal(err)
		}
		back, err := transform.Cast(ctx, s, "v", frame.NonNull(frame.Time))
		if err != nil {
			t.Fatalf("offset %d: %v", off, err)
		}
		if got := values(t, back, "v")[0].(time.Time); !got.Equal(when) {
			t.Fatalf("offset %d: %v came back as %v", off, when, got)
		}
	}
}

// Thread 4849336016: a cancellation after the last row check, while a
// percentile sorts, is not reported as success.
func TestGroupByChecksContextAfterAggregating(t *testing.T) {
	f := build(t, c("v", i64, int64(1)))
	// One check for the row, one for the output row: the third fails.
	_, err := transform.GroupBy(countdown(2), f, nil, []transform.Agg{transform.Percentile("v", 50, "p")})
	if faults.CodeOf(err) != faults.CodeCanceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

// Threads 4849336050 and 4849336086: means and percentiles of finite
// values stay finite; Inf and NaN behave as in plain arithmetic.
func TestAvgPercentileOverflow(t *testing.T) {
	inf := math.Inf(1)
	tests := []struct {
		name     string
		vals     []any
		avg, p50 float64
	}{
		{"huge", []any{1e308, 1e308}, 1e308, 1e308},
		{"huge opposite", []any{-1e308, 1e308}, 0, 0},
		{"max", []any{math.MaxFloat64, math.MaxFloat64, math.MaxFloat64}, math.MaxFloat64, math.MaxFloat64},
		{"plain", []any{1.0, 2.0}, 1.5, 1.5},
		{"inf", []any{inf, 1.0}, inf, inf},
		{"inf both", []any{inf, inf}, inf, inf},
		{"inf opposite", []any{-inf, inf}, math.NaN(), math.NaN()},
		{"nan", []any{math.NaN(), 1.0}, math.NaN(), math.NaN()},
	}
	same := func(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := build(t, c("v", frame.NonNull(frame.Float64), tt.vals...))
			got, err := transform.GroupBy(ctx, f, nil, []transform.Agg{transform.Avg("v", "avg"), transform.Percentile("v", 50, "p50")})
			if err != nil {
				t.Fatal(err)
			}
			avg, p50 := values(t, got, "avg")[0].(float64), values(t, got, "p50")[0].(float64)
			if !same(avg, tt.avg) || !same(p50, tt.p50) {
				t.Fatalf("avg %v p50 %v, want %v %v", avg, p50, tt.avg, tt.p50)
			}
		})
	}
}

// Thread 4849336129: ToLong requires a Time field, like ToWide.
func TestToLongTimeKind(t *testing.T) {
	f := build(t, c("t", i64, int64(1)), c("v", i64, int64(2)))
	_, err := transform.ToLong(ctx, f, transform.LongSpec{Time: "t"})
	wantCode(t, err, transform.CodeTypeMismatch)
}

// Thread 4849336157: ToLong checks the context while one input row
// produces many output rows.
func TestToLongChecksContextPerOutputRow(t *testing.T) {
	cols := []col{c("t", frame.NonNull(frame.Time), ts(1))}
	for i := range 3000 {
		cols = append(cols, c("v"+strconv.Itoa(i), i64, int64(i)))
	}
	f := build(t, cols...)
	_, err := transform.ToLong(countdown(1), f, transform.LongSpec{Time: "t"})
	if faults.CodeOf(err) != faults.CodeCanceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}
