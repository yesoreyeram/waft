package transform_test

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

var (
	i64  = frame.NonNull(frame.Int64)
	i64n = frame.NullableOf(frame.Int64)
	f64n = frame.NullableOf(frame.Float64)
	strn = frame.NullableOf(frame.String)
	str  = frame.NonNull(frame.String)
)

// sample is a small frame with every kind and some nulls.
func sample(t testing.TB) *frame.Frame {
	return build(t,
		c("id", i64, int64(1), int64(2), int64(3), int64(4), int64(5)),
		c("n", i64n, int64(10), nil, int64(-3), int64(10), frame.Missing),
		c("x", f64n, 1.5, math.NaN(), nil, math.Copysign(0, -1), 2.0),
		c("s", strn, "apple", "banana", nil, "cherry", "apricot"),
		c("b", frame.NullableOf(frame.Bool), true, false, nil, true, false),
		c("t", frame.NullableOf(frame.Time), ts(3), ts(1), ts(2), nil, ts(1)),
		c("d", frame.NullableOf(frame.Duration), time.Second, nil, time.Minute, time.Millisecond, time.Second),
		c("by", frame.NullableOf(frame.Bytes), []byte("a"), []byte("b"), nil, []byte("a"), []byte{}),
		c("j", frame.NullableOf(frame.JSON), json.RawMessage(`{"a":1}`), json.RawMessage(`[1, 2]`), nil, json.RawMessage(`{ "a" : 1 }`), json.RawMessage(`"x<y"`)),
	)
}

func ids(t testing.TB, f *frame.Frame) []any { t.Helper(); return values(t, f, "id") }

func TestFilter(t *testing.T) {
	f := sample(t)
	tests := []struct {
		name string
		p    transform.Predicate
		want []any
	}{
		{"eq int", transform.Eq("n", 10), []any{int64(1), int64(4)}},
		{"eq int64", transform.Eq("n", int64(-3)), []any{int64(3)}},
		{"eq int with float", transform.Eq("n", 10.0), []any{int64(1), int64(4)}},
		{"eq int with fraction", transform.Eq("n", 10.5), []any{}},
		{"lt int with fraction", transform.Lt("n", 10.5), []any{int64(1), int64(3), int64(4)}},
		{"gt int with fraction", transform.Gt("n", -3.5), []any{int64(1), int64(3), int64(4)}},
		{"ge int with NaN", transform.Ge("n", math.NaN()), []any{int64(1), int64(3), int64(4)}},
		{"lt int with huge float", transform.Lt("n", 1e300), []any{int64(1), int64(3), int64(4)}},
		{"gt int with tiny float", transform.Gt("n", -1e300), []any{int64(1), int64(3), int64(4)}},
		{"ne skips null", transform.Ne("n", 10), []any{int64(3)}},
		{"float eq int", transform.Eq("x", 2), []any{int64(5)}},
		{"float eq float32", transform.Eq("x", float32(1.5)), []any{int64(1)}},
		{"float NaN equals NaN", transform.Eq("x", math.NaN()), []any{int64(2)}},
		{"float zero", transform.Eq("x", 0.0), []any{int64(4)}},
		{"float lt", transform.Lt("x", 1.5), []any{int64(2), int64(4)}},
		{"float le int", transform.Le("x", 2), []any{int64(1), int64(2), int64(4), int64(5)}},
		{"string ge", transform.Ge("s", "banana"), []any{int64(2), int64(4)}},
		{"string prefix", transform.HasPrefix("s", "ap"), []any{int64(1), int64(5)}},
		{"string suffix", transform.HasSuffix("s", "y"), []any{int64(4)}},
		{"string contains", transform.Contains("s", "an"), []any{int64(2)}},
		{"bool", transform.Eq("b", true), []any{int64(1), int64(4)}},
		{"bool lt", transform.Lt("b", true), []any{int64(2), int64(5)}},
		{"time", transform.Gt("t", ts(1)), []any{int64(1), int64(3)}},
		{"time other zone", transform.Eq("t", ts(1).In(time.FixedZone("x", 3600))), []any{int64(2), int64(5)}},
		{"duration", transform.Ge("d", time.Second), []any{int64(1), int64(3), int64(5)}},
		{"bytes", transform.Eq("by", []byte("a")), []any{int64(1), int64(4)}},
		{"bytes empty", transform.Lt("by", []byte("a")), []any{int64(5)}},
		{"json canonical", transform.Eq("j", json.RawMessage(`{"a": 1}`)), []any{int64(1), int64(4)}},
		{"json html", transform.Eq("j", []byte(`"x<y"`)), []any{int64(5)}},
		{"json ne", transform.Ne("j", json.RawMessage(`{"a":1}`)), []any{int64(2), int64(5)}},
		{"in", transform.In("n", 10, -3), []any{int64(1), int64(3), int64(4)}},
		{"in empty", transform.In("n"), []any{}},
		{"is null", transform.IsNull("n"), []any{int64(2), int64(5)}},
		{"is not null", transform.IsNotNull("n"), []any{int64(1), int64(3), int64(4)}},
		{"not skips null", transform.Not(transform.Eq("n", 10)), []any{int64(3)}},
		{"not not", transform.Not(transform.Not(transform.Eq("n", 10))), []any{int64(1), int64(4)}},
		{"not is null", transform.Not(transform.IsNull("n")), []any{int64(1), int64(3), int64(4)}},
		{"and", transform.And(transform.Eq("n", 10), transform.Eq("b", true)), []any{int64(1), int64(4)}},
		{"and empty", transform.And(), []any{int64(1), int64(2), int64(3), int64(4), int64(5)}},
		{"or", transform.Or(transform.Eq("n", -3), transform.Eq("s", "apricot")), []any{int64(3), int64(5)}},
		{"or empty", transform.Or(), []any{}},
		// Or(true, unknown) is true; Not(Or(false, unknown)) is unknown.
		{"or true unknown", transform.Or(transform.Eq("id", 2), transform.Eq("n", 1)), []any{int64(2)}},
		{"not or unknown", transform.Not(transform.Or(transform.Eq("id", 2), transform.Eq("n", 1))), []any{int64(1), int64(3), int64(4)}},
		{"and false unknown", transform.Not(transform.And(transform.Eq("id", 2), transform.Eq("n", 1))), []any{int64(1), int64(3), int64(4), int64(5)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := transform.Filter(ctx, f, tt.p)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, ids(t, got), tt.want)
			eq(t, names(got), names(f))
		})
	}
}

func TestFilterKeepsMissingAndMeta(t *testing.T) {
	meta := frame.Meta{
		Status:  frame.StatusPartial,
		Reasons: []frame.Reason{{Code: "page_failed"}},
		Lineage: []frame.Source{{Connector: "github"}},
		Shape:   frame.ShapeTable,
	}
	f := buildMeta(t, meta, c("n", i64n, int64(1), frame.Missing, nil))
	got, err := transform.Filter(ctx, f, transform.IsNull("n"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), []any{"missing", nil})
	m := got.Meta()
	eq(t, m.Status, frame.StatusPartial)
	eq(t, m.Reasons, meta.Reasons)
	eq(t, m.Lineage, meta.Lineage)
	eq(t, m.Stats.Rows, 2)
	eq(t, got.Name(), "test")
}

func TestFilterErrors(t *testing.T) {
	f := sample(t)
	tests := []struct {
		name string
		f    *frame.Frame
		p    transform.Predicate
		code string
	}{
		{"nil frame", nil, transform.IsNull("n"), transform.CodeInvalidArgument},
		{"nil predicate", f, nil, transform.CodeInvalidArgument},
		{"nil in and", f, transform.And(nil), transform.CodeInvalidArgument},
		{"nil in not", f, transform.Not(nil), transform.CodeInvalidArgument},
		{"unknown field", f, transform.Eq("nope", 1), transform.CodeFieldNotFound},
		{"unknown in", f, transform.In("nope", 1), transform.CodeFieldNotFound},
		{"unknown null test", f, transform.IsNull("nope"), transform.CodeFieldNotFound},
		{"unknown string match", f, transform.Contains("nope", "x"), transform.CodeFieldNotFound},
		{"unknown in or", f, transform.Or(transform.IsNull("nope")), transform.CodeFieldNotFound},
		{"unknown in not", f, transform.Not(transform.IsNull("nope")), transform.CodeFieldNotFound},
		{"string for int", f, transform.Eq("n", "secret-value"), transform.CodeTypeMismatch},
		{"in string for int", f, transform.In("n", 1, "secret-value"), transform.CodeTypeMismatch},
		{"int for string", f, transform.Eq("s", 1), transform.CodeTypeMismatch},
		{"int for bool", f, transform.Eq("b", 1), transform.CodeTypeMismatch},
		{"int for time", f, transform.Eq("t", 1), transform.CodeTypeMismatch},
		{"int for duration", f, transform.Eq("d", 1), transform.CodeTypeMismatch},
		{"string for bytes", f, transform.Eq("by", "a"), transform.CodeTypeMismatch},
		{"string for json", f, transform.Eq("j", "secret-value"), transform.CodeTypeMismatch},
		{"invalid json", f, transform.Eq("j", json.RawMessage("{secret-value")), transform.CodeInvalidArgument},
		{"json order", f, transform.Lt("j", json.RawMessage("1")), transform.CodeTypeMismatch},
		{"contains on int", f, transform.Contains("n", "secret-value"), transform.CodeTypeMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := transform.Filter(ctx, tt.f, tt.p)
			wantCode(t, err, tt.code, "secret-value")
		})
	}
}

func TestSelectRename(t *testing.T) {
	f := sample(t)
	got, err := transform.Select(ctx, f, []string{"s", "id"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got), []string{"s", "id"})
	eq(t, values(t, got, "s"), values(t, f, "s"))
	eq(t, got.Len(), 5)

	got, err = transform.Select(ctx, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(got.Fields()), 0)
	eq(t, got.Len(), 5)

	got, err = transform.Rename(ctx, f, map[string]string{"id": "key", "s": "fruit"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, names(got)[:4], []string{"key", "n", "x", "fruit"})
	eq(t, values(t, got, "n"), values(t, f, "n"))

	// Swapping two names is allowed.
	got, err = transform.Rename(ctx, f, map[string]string{"id": "n", "n": "id"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), values(t, f, "id"))

	for _, tt := range []struct {
		name string
		run  func() error
		code string
	}{
		{"select nil frame", func() error { _, err := transform.Select(ctx, nil, nil); return err }, transform.CodeInvalidArgument},
		{"select unknown", func() error { _, err := transform.Select(ctx, f, []string{"nope"}); return err }, transform.CodeFieldNotFound},
		{"select twice", func() error { _, err := transform.Select(ctx, f, []string{"id", "id"}); return err }, transform.CodeInvalidArgument},
		{"select empty", func() error { _, err := transform.Select(ctx, f, []string{""}); return err }, transform.CodeInvalidArgument},
		{"rename nil frame", func() error { _, err := transform.Rename(ctx, nil, nil); return err }, transform.CodeInvalidArgument},
		{"rename unknown", func() error { _, err := transform.Rename(ctx, f, map[string]string{"nope": "x"}); return err }, transform.CodeFieldNotFound},
		{"rename to empty", func() error { _, err := transform.Rename(ctx, f, map[string]string{"id": ""}); return err }, transform.CodeInvalidArgument},
		{"rename collision", func() error { _, err := transform.Rename(ctx, f, map[string]string{"id": "n"}); return err }, transform.CodeInvalidArgument},
		{"rename invalid utf8", func() error { _, err := transform.Rename(ctx, f, map[string]string{"id": "\xff"}); return err }, transform.CodeInvalidArgument},
	} {
		t.Run(tt.name, func(t *testing.T) { wantCode(t, tt.run(), tt.code) })
	}
}

func TestLimit(t *testing.T) {
	f := sample(t)
	tests := []struct {
		offset, count int
		want          []any
	}{
		{0, 2, []any{int64(1), int64(2)}},
		{3, 10, []any{int64(4), int64(5)}},
		{5, 1, []any{}},
		{99, 1, []any{}},
		{1, 0, []any{}},
		{2, math.MaxInt, []any{int64(3), int64(4), int64(5)}},
		{math.MaxInt, math.MaxInt, []any{}},
	}
	for _, tt := range tests {
		got, err := transform.Limit(ctx, f, tt.offset, tt.count)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, ids(t, got), tt.want)
	}
	_, err := transform.Limit(ctx, f, -1, 1)
	wantCode(t, err, transform.CodeInvalidArgument)
	_, err = transform.Limit(ctx, f, 0, -1)
	wantCode(t, err, transform.CodeInvalidArgument)
	_, err = transform.Limit(ctx, nil, 0, 1)
	wantCode(t, err, transform.CodeInvalidArgument)
}

func TestSort(t *testing.T) {
	f := sample(t)
	tests := []struct {
		name string
		keys []transform.SortKey
		want []any
	}{
		{"none", nil, []any{int64(1), int64(2), int64(3), int64(4), int64(5)}},
		{"int asc stable, nulls last", []transform.SortKey{transform.Asc("n")}, []any{int64(3), int64(1), int64(4), int64(2), int64(5)}},
		{"int desc, nulls last", []transform.SortKey{transform.Desc("n")}, []any{int64(1), int64(4), int64(3), int64(2), int64(5)}},
		{"two keys", []transform.SortKey{transform.Desc("n"), transform.Desc("id")}, []any{int64(4), int64(1), int64(3), int64(5), int64(2)}},
		{"float NaN first", []transform.SortKey{transform.Asc("x")}, []any{int64(2), int64(4), int64(1), int64(5), int64(3)}},
		{"string", []transform.SortKey{transform.Asc("s")}, []any{int64(1), int64(5), int64(2), int64(4), int64(3)}},
		{"bool desc", []transform.SortKey{transform.Desc("b")}, []any{int64(1), int64(4), int64(2), int64(5), int64(3)}},
		{"time", []transform.SortKey{transform.Asc("t")}, []any{int64(2), int64(5), int64(3), int64(1), int64(4)}},
		{"duration", []transform.SortKey{transform.Asc("d")}, []any{int64(4), int64(1), int64(5), int64(3), int64(2)}},
		{"bytes", []transform.SortKey{transform.Asc("by")}, []any{int64(5), int64(1), int64(4), int64(2), int64(3)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := transform.Sort(ctx, f, tt.keys)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, ids(t, got), tt.want)
		})
	}
	// Missing values move with their row.
	got, err := transform.Sort(ctx, f, []transform.SortKey{transform.Desc("id")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), []any{"missing", int64(10), int64(-3), nil, int64(10)})

	_, err = transform.Sort(ctx, f, []transform.SortKey{transform.Asc("j")})
	wantCode(t, err, transform.CodeTypeMismatch)
	_, err = transform.Sort(ctx, f, []transform.SortKey{transform.Asc("nope")})
	wantCode(t, err, transform.CodeFieldNotFound)
	_, err = transform.Sort(ctx, f, []transform.SortKey{transform.Asc("n"), transform.Desc("n")})
	wantCode(t, err, transform.CodeInvalidArgument)
	_, err = transform.Sort(ctx, nil, nil)
	wantCode(t, err, transform.CodeInvalidArgument)
}

func TestDedupe(t *testing.T) {
	f := sample(t)
	tests := []struct {
		name   string
		fields []string
		want   []any
	}{
		{"all fields", nil, []any{int64(1), int64(2), int64(3), int64(4), int64(5)}},
		{"int with nulls", []string{"n"}, []any{int64(1), int64(2), int64(3)}},
		{"float zero and NaN", []string{"x"}, []any{int64(1), int64(2), int64(3), int64(4), int64(5)}},
		{"bool", []string{"b"}, []any{int64(1), int64(2), int64(3)}},
		{"time", []string{"t"}, []any{int64(1), int64(2), int64(3), int64(4)}},
		{"duration", []string{"d"}, []any{int64(1), int64(2), int64(3), int64(4)}},
		{"bytes", []string{"by"}, []any{int64(1), int64(2), int64(3), int64(5)}},
		{"json canonical", []string{"j"}, []any{int64(1), int64(2), int64(3), int64(5)}},
		{"two fields", []string{"b", "by"}, []any{int64(1), int64(2), int64(3), int64(5)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := transform.Dedupe(ctx, f, tt.fields)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, ids(t, got), tt.want)
		})
	}
	floats := build(t, c("x", f64n, 0.0, math.Copysign(0, -1), math.NaN(), math.Float64frombits(0x7ff8000000000001), nil, nil))
	got, err := transform.Dedupe(ctx, floats, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got.Len(), 3)
	// Two strings whose bytes would collide without a length prefix.
	strs := build(t, c("a", str, "ab", "a"), c("b", str, "c", "bc"))
	got, err = transform.Dedupe(ctx, strs, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got.Len(), 2)

	_, err = transform.Dedupe(ctx, f, []string{"nope"})
	wantCode(t, err, transform.CodeFieldNotFound)
	_, err = transform.Dedupe(ctx, nil, nil)
	wantCode(t, err, transform.CodeInvalidArgument)
}

func TestLimitsTruncate(t *testing.T) {
	vals := make([]any, 100)
	for i := range vals {
		vals[i] = int64(i)
	}
	f := buildMeta(t, frame.Meta{Lineage: []frame.Source{{Connector: "c"}}}, c("id", i64, vals...))
	lim := transform.WithLimits(transform.Limits{MaxRows: 10})
	for _, tt := range []struct {
		name string
		run  func() (*frame.Frame, error)
	}{
		{"filter", func() (*frame.Frame, error) { return transform.Filter(ctx, f, transform.Ge("id", 0), lim) }},
		{"select", func() (*frame.Frame, error) { return transform.Select(ctx, f, []string{"id"}, lim) }},
		{"rename", func() (*frame.Frame, error) { return transform.Rename(ctx, f, map[string]string{"id": "k"}, lim) }},
		{"sort", func() (*frame.Frame, error) {
			return transform.Sort(ctx, f, []transform.SortKey{transform.Desc("id")}, lim)
		}},
		{"limit", func() (*frame.Frame, error) { return transform.Limit(ctx, f, 0, 50, lim) }},
		{"dedupe", func() (*frame.Frame, error) { return transform.Dedupe(ctx, f, nil, lim) }},
		{"cast", func() (*frame.Frame, error) { return transform.Cast(ctx, f, "id", frame.NonNull(frame.String), lim) }},
		{"group", func() (*frame.Frame, error) {
			return transform.GroupBy(ctx, f, []string{"id"}, []transform.Agg{transform.Count("n")}, lim)
		}},
		{"long", func() (*frame.Frame, error) {
			w := build(t, c("t", frame.NonNull(frame.Time), sliceOf(100, func(i int) any { return ts(i) })...), c("v", i64, vals...))
			return transform.ToLong(ctx, w, transform.LongSpec{Time: "t"}, lim)
		}},
		{"wide", func() (*frame.Frame, error) {
			l := build(t, c("t", frame.NonNull(frame.Time), sliceOf(100, func(i int) any { return ts(i) })...), c("v", i64, vals...))
			return transform.ToWide(ctx, l, transform.WideSpec{Time: "t", Values: []string{"v"}}, lim)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.run()
			if err != nil {
				t.Fatal(err)
			}
			eq(t, got.Len(), 10)
			eq(t, got.Status(), frame.StatusTruncated)
			eq(t, got.Meta().Reasons[len(got.Meta().Reasons)-1].Code, frame.ReasonRowCap)
		})
	}
	got, err := transform.Filter(ctx, f, transform.Ge("id", 0), transform.WithLimits(transform.Limits{MaxBytes: 100}))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got.Status(), frame.StatusTruncated)
	eq(t, got.Meta().Reasons[0].Code, frame.ReasonByteCap)
	eq(t, got.Meta().Lineage, f.Meta().Lineage)

	// Unset and nil options keep the defaults.
	got, err = transform.Filter(ctx, f, transform.Ge("id", 0), nil, transform.WithLimits(transform.Limits{}))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got.Len(), 100)
	eq(t, got.Status(), frame.StatusComplete)
}

func sliceOf(n int, fn func(int) any) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fn(i)
	}
	return out
}

func TestContextCanceled(t *testing.T) {
	f := sample(t)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	runs := map[string]func() error{
		"filter": func() error { _, err := transform.Filter(canceled, f, transform.IsNull("n")); return err },
		"select": func() error { _, err := transform.Select(canceled, f, []string{"n"}); return err },
		"sort":   func() error { _, err := transform.Sort(canceled, f, nil); return err },
		"dedupe": func() error { _, err := transform.Dedupe(canceled, f, nil); return err },
		"cast":   func() error { _, err := transform.Cast(canceled, f, "n", f64n); return err },
		"group": func() error {
			_, err := transform.GroupBy(canceled, f, []string{"b"}, nil)
			return err
		},
		"wide": func() error {
			_, err := transform.ToWide(canceled, f, transform.WideSpec{Time: "t", Values: []string{"n"}})
			return err
		},
		"long": func() error {
			_, err := transform.ToLong(canceled, f, transform.LongSpec{Time: "t", Fields: []string{"n"}})
			return err
		},
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			err := run()
			if faults.CodeOf(err) != faults.CodeCanceled {
				t.Fatalf("got %v, want context.Canceled", err)
			}
		})
	}
}

func TestCodes(t *testing.T) {
	seen := map[string]bool{}
	for _, code := range transform.Codes() {
		if err := faults.ValidateCode(code); err != nil {
			t.Error(err)
		}
		if seen[code] {
			t.Errorf("duplicate code %s", code)
		}
		seen[code] = true
	}
}
