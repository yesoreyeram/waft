package frametest_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/frame/frametest"
)

func mk(t *testing.T, name string, status frame.Status, defs []frame.FieldDef, rows ...[]any) *frame.Frame {
	t.Helper()
	b, err := frame.NewBuilder(defs, frame.WithName(name))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if err := b.AppendRow(r...); err != nil {
			t.Fatal(err)
		}
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	m := f.Meta()
	m.Status = status
	return f.WithMeta(m)
}

func TestDiff(t *testing.T) {
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	defs := []frame.FieldDef{
		{Name: "t", Type: frame.NonNull(frame.Time)},
		{Name: "f", Type: frame.NullableOf(frame.Float64)},
		{Name: "j", Type: frame.NonNull(frame.JSON)},
	}
	base := mk(t, "a", frame.StatusComplete, defs, []any{ts, math.NaN(), json.RawMessage(`{"a": 1}`)})
	same := mk(t, "a", frame.StatusComplete, defs, []any{ts.In(time.FixedZone("x", 3600)), math.NaN(), json.RawMessage(`{"a":1}`)})
	frametest.Equal(t, same, base)

	null := mk(t, "a", frame.StatusComplete, defs, []any{ts, nil, json.RawMessage(`{}`)})
	missing := mk(t, "a", frame.StatusComplete, defs, []any{ts, frame.Missing, json.RawMessage(`{}`)})
	if err := frametest.Diff(missing, null); err == nil || !strings.Contains(err.Error(), `field "f" row 0: missing`) {
		t.Errorf("Diff of missing and null = %v", err)
	}

	tests := map[string]struct {
		got  *frame.Frame
		want string
	}{
		"name":   {mk(t, "b", frame.StatusComplete, defs, []any{ts, math.NaN(), json.RawMessage(`{}`)}), "name"},
		"status": {mk(t, "a", frame.StatusPartial, defs, []any{ts, math.NaN(), json.RawMessage(`{}`)}), "status"},
		"schema": {mk(t, "a", frame.StatusComplete, defs[:1], []any{ts}), "schema"},
		"rows":   {mk(t, "a", frame.StatusComplete, defs), "rows"},
		"value":  {mk(t, "a", frame.StatusComplete, defs, []any{ts, 1.0, json.RawMessage(`{"a":1}`)}), `field "f"`},
		"json":   {mk(t, "a", frame.StatusComplete, defs, []any{ts, math.NaN(), json.RawMessage(`{"a":2}`)}), `field "j"`},
		"reason": {base.WithMeta(frame.Meta{Reasons: []frame.Reason{{Code: "x"}}}), "reason codes"},
		"nil":    {nil, "frame"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := frametest.Diff(tt.got, base)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Diff error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
	bdefs := []frame.FieldDef{{Name: "y", Type: frame.NullableOf(frame.Bytes)}}
	if err := frametest.Diff(mk(t, "a", frame.StatusComplete, bdefs, []any{[]byte(nil)}), mk(t, "a", frame.StatusComplete, bdefs, []any{[]byte{}})); err != nil {
		t.Errorf("Diff of nil and empty bytes = %v", err)
	}
	if err := frametest.Diff(mk(t, "a", frame.StatusComplete, bdefs, []any{nil}), mk(t, "a", frame.StatusComplete, bdefs, []any{[]byte{}})); err == nil {
		t.Error("Diff of null and empty bytes = nil")
	}
	if err := frametest.Diff(nil, nil); err != nil {
		t.Errorf("Diff(nil, nil) = %v", err)
	}
}

func TestDiffJSONAfterWireRoundTrip(t *testing.T) {
	defs := []frame.FieldDef{{Name: "j", Type: frame.NonNull(frame.JSON)}}
	want := mk(t, "a", frame.StatusComplete, defs, []any{json.RawMessage(`{"s":"<>&"}`)})
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got frame.Frame
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	frametest.Equal(t, &got, want)

	// Frames store json cells in canonical form, so encodings that differ
	// only in whitespace or escaping build equal frames.
	esc := mk(t, "a", frame.StatusComplete, defs, []any{json.RawMessage(` { "s" : "\u003c>\u0026" } `)})
	frametest.Equal(t, esc, want)

	for _, pair := range [][2]string{{`{"s":"<>"}`, `{"s":"<>&"}`}, {`1`, `1.0`}, {`[1,2]`, `[2,1]`}} {
		a := mk(t, "a", frame.StatusComplete, defs, []any{json.RawMessage(pair[0])})
		b := mk(t, "a", frame.StatusComplete, defs, []any{json.RawMessage(pair[1])})
		if frametest.Diff(a, b) == nil {
			t.Errorf("Diff(%s, %s) = nil", pair[0], pair[1])
		}
	}
}

// TestDiffCopiesFieldsOnce checks that Diff does not copy the field slice
// once per field, which made wide frames quadratic.
func TestDiffCopiesFieldsOnce(t *testing.T) {
	const n = 2000
	defs := make([]frame.FieldDef, n)
	row := make([]any, n)
	for i := range defs {
		defs[i] = frame.FieldDef{Name: fmt.Sprintf("f%d", i), Type: frame.Type{Kind: frame.Bool}}
		row[i] = true
	}
	b, err := frame.NewBuilder(defs)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.AppendRow(row...); err != nil {
		t.Fatal(err)
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	var diffErr error
	allocs := testing.AllocsPerRun(5, func() { diffErr = frametest.Diff(f, f) })
	if diffErr != nil {
		t.Fatal(diffErr)
	}
	if allocs > 100 {
		t.Errorf("Diff of %d fields made %v allocations, want a fixed few", n, allocs)
	}
}
