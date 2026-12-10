package transform_test

import (
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

var tsType = frame.NullableOf(frame.Time)

func long(t testing.TB) *frame.Frame {
	return buildMeta(t, frame.Meta{Lineage: []frame.Source{{Connector: "prom"}}, Status: frame.StatusPartial},
		c("time", tsType, ts(2), ts(1), ts(1), ts(2), nil, ts(3)),
		c("host", strn, "a", "a", "b", "b", "a", nil),
		c("cpu", f64n, 0.5, 0.25, 0.75, nil, 9.0, 0.1),
		c("mem", i64n, int64(10), int64(20), int64(30), int64(40), int64(50), int64(60)),
	)
}

func TestToWide(t *testing.T) {
	got, err := transform.ToWide(ctx, long(t), transform.WideSpec{Time: "time", Labels: []string{"host"}, Values: []string{"cpu", "mem"}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"time", `cpu{host="a"}`, `mem{host="a"}`, `cpu{host="b"}`, `mem{host="b"}`, "cpu", "mem"})
	eq(t, values(t, got, "time"), []any{ts(1), ts(2), ts(3)})
	eq(t, values(t, got, `cpu{host="a"}`), []any{0.25, 0.5, "missing"})
	eq(t, values(t, got, `mem{host="a"}`), []any{int64(20), int64(10), "missing"})
	eq(t, values(t, got, `cpu{host="b"}`), []any{0.75, nil, "missing"})
	eq(t, values(t, got, "mem"), []any{"missing", "missing", int64(60)})
	tf, _ := got.Field("time")
	eq(t, tf.Type(), frame.NonNull(frame.Time))
	m := got.Meta()
	eq(t, m.Shape, frame.ShapeTimeSeriesWide)
	eq(t, m.Status, frame.StatusPartial)
	eq(t, m.Lineage, []frame.Source{{Connector: "prom"}})
	eq(t, m.Reasons[0].Code, transform.ReasonNullTimeSkipped)
	eq(t, m.Reasons[0].Count, 1)
}

func TestToWideNoLabels(t *testing.T) {
	f := build(t, c("time", frame.NonNull(frame.Time), ts(5), ts(4)), c("v", i64, int64(1), int64(2)),
		c("q", str, "say \"hi\"", "x"))
	got, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "time", Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"time", "v"})
	eq(t, values(t, got, "v"), []any{int64(2), int64(1)})
	eq(t, len(got.Meta().Reasons), 0)

	got, err = transform.ToWide(ctx, f, transform.WideSpec{Time: "time", Labels: []string{"q"}, Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"time", `v{q="say \"hi\""}`, `v{q="x"}`})
}

func TestToWideErrors(t *testing.T) {
	f := long(t)
	dup := build(t, c("time", tsType, ts(1), ts(1).In(time.FixedZone("x", 60))), c("v", i64, int64(1), int64(2)))
	tests := []struct {
		name string
		f    *frame.Frame
		spec transform.WideSpec
		lim  transform.Limits
		code string
	}{
		{"nil frame", nil, transform.WideSpec{}, transform.Limits{}, transform.CodeInvalidArgument},
		{"no values", f, transform.WideSpec{Time: "time"}, transform.Limits{}, transform.CodeInvalidArgument},
		{"no time", f, transform.WideSpec{Values: []string{"cpu"}}, transform.Limits{}, transform.CodeInvalidArgument},
		{"unknown", f, transform.WideSpec{Time: "time", Values: []string{"nope"}}, transform.Limits{}, transform.CodeFieldNotFound},
		{"time twice", f, transform.WideSpec{Time: "time", Values: []string{"time"}}, transform.Limits{}, transform.CodeInvalidArgument},
		{"time not time", f, transform.WideSpec{Time: "cpu", Values: []string{"mem"}}, transform.Limits{}, transform.CodeTypeMismatch},
		{"label not string", f, transform.WideSpec{Time: "time", Labels: []string{"mem"}, Values: []string{"cpu"}}, transform.Limits{}, transform.CodeTypeMismatch},
		{"name collision", build(t, c("time", tsType, ts(1), ts(1)), c("cpu", i64, int64(1), int64(2)), c(`cpu{a="secret-value"}`, i64, int64(1), int64(2)), c("a", strn, "secret-value", nil)),
			transform.WideSpec{Time: "time", Labels: []string{"a"}, Values: []string{"cpu", `cpu{a="secret-value"}`}}, transform.Limits{}, transform.CodeInvalidArgument},
		{"duplicate point", dup, transform.WideSpec{Time: "time", Values: []string{"v"}}, transform.Limits{}, transform.CodeDuplicatePoint},
		{"series limit", f, transform.WideSpec{Time: "time", Labels: []string{"host"}, Values: []string{"cpu"}}, transform.Limits{MaxGroups: 2}, transform.CodeGroupLimit},
		{"field limit", f, transform.WideSpec{Time: "time", Labels: []string{"host"}, Values: []string{"cpu", "mem"}}, transform.Limits{MaxFields: 4}, transform.CodeFieldLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := transform.ToWide(ctx, tt.f, tt.spec, transform.WithLimits(tt.lim))
			wantCode(t, err, tt.code, "secret-value")
		})
	}
}

func TestToLong(t *testing.T) {
	wide := build(t,
		c("time", frame.NonNull(frame.Time), ts(1), ts(2)),
		c("a", f64n, 0.5, nil),
		c("b", i64n, int64(3), frame.Missing),
		c("label", strn, "x", "y"),
	)
	got, err := transform.ToLong(ctx, wide, transform.LongSpec{Time: "time", Fields: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"time", "series", "value"})
	eq(t, values(t, got, "time"), []any{ts(1), ts(1)})
	eq(t, values(t, got, "series"), []any{"a", "b"})
	eq(t, values(t, got, "value"), []any{0.5, 3.0})
	eq(t, got.Meta().Shape, frame.ShapeTimeSeriesLong)

	// Default fields: every field but time, which must then share a kind.
	strs := build(t, c("time", frame.NonNull(frame.Time), ts(1)), c("x", str, "p"), c("y", str, "q"))
	got, err = transform.ToLong(ctx, strs, transform.LongSpec{Time: "time", Series: "name", Value: "v"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"time", "name", "v"})
	eq(t, values(t, got, "v"), []any{"p", "q"})

	// Round trip through ToWide.
	l := long(t)
	w, err := transform.ToWide(ctx, l, transform.WideSpec{Time: "time", Labels: []string{"host"}, Values: []string{"cpu"}})
	if err != nil {
		t.Fatal(err)
	}
	back, err := transform.ToLong(ctx, w, transform.LongSpec{Time: "time"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, back.Len(), 4) // the null cpu and the null time are gone
	eq(t, values(t, back, "series"), []any{`cpu{host="a"}`, `cpu{host="b"}`, `cpu{host="a"}`, "cpu"})

	tests := []struct {
		name string
		f    *frame.Frame
		spec transform.LongSpec
		code string
	}{
		{"nil frame", nil, transform.LongSpec{}, transform.CodeInvalidArgument},
		{"unknown time", wide, transform.LongSpec{Time: "nope"}, transform.CodeFieldNotFound},
		{"unknown field", wide, transform.LongSpec{Time: "time", Fields: []string{"nope"}}, transform.CodeFieldNotFound},
		{"no fields", build(t, c("time", tsType, ts(1))), transform.LongSpec{Time: "time"}, transform.CodeInvalidArgument},
		{"time as field", wide, transform.LongSpec{Time: "time", Fields: []string{"time"}}, transform.CodeInvalidArgument},
		{"mixed kinds", wide, transform.LongSpec{Time: "time"}, transform.CodeTypeMismatch},
		{"name collision", wide, transform.LongSpec{Time: "time", Fields: []string{"a"}, Series: "time"}, transform.CodeInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := transform.ToLong(ctx, tt.f, tt.spec)
			wantCode(t, err, tt.code)
		})
	}
}

func TestToLongClassification(t *testing.T) {
	b, err := frame.NewBuilder([]frame.FieldDef{
		{Name: "time", Type: frame.NonNull(frame.Time)},
		{Name: "a", Type: i64, Meta: frame.FieldMeta{Unit: "ms", Classification: frame.ClassInternal}},
		{Name: "b", Type: i64, Meta: frame.FieldMeta{Classification: frame.ClassPII}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = b.AppendRow(ts(1), int64(1), int64(2))
	f, _ := b.Build()
	got, err := transform.ToLong(ctx, f, transform.LongSpec{Time: "time"})
	if err != nil {
		t.Fatal(err)
	}
	v, _ := got.Field("value")
	eq(t, v.Meta(), frame.FieldMeta{Unit: "ms", Classification: frame.ClassPII})
}
