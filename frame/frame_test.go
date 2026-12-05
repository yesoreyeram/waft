package frame_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/frame/frametest"
)

var t0 = time.Date(2026, 12, 5, 10, 0, 0, 123, time.UTC)

// allKinds is a schema with one nullable field of every kind.
func allKinds() []frame.FieldDef {
	return []frame.FieldDef{
		{Name: "b", Type: frame.NullableOf(frame.Bool)},
		{Name: "i", Type: frame.NullableOf(frame.Int64)},
		{Name: "f", Type: frame.NullableOf(frame.Float64), Meta: frame.FieldMeta{Unit: "ms", Role: frame.RoleMetric}},
		{Name: "s", Type: frame.NullableOf(frame.String), Meta: frame.FieldMeta{Classification: frame.ClassPII}},
		{Name: "t", Type: frame.NullableOf(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
		{Name: "d", Type: frame.NullableOf(frame.Duration)},
		{Name: "y", Type: frame.NullableOf(frame.Bytes)},
		{Name: "j", Type: frame.NullableOf(frame.JSON)},
	}
}

func build(t testing.TB, defs []frame.FieldDef, rows [][]any, opts ...frame.Option) *frame.Frame {
	t.Helper()
	b, err := frame.NewBuilder(defs, opts...)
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
	return f
}

func sampleAllKinds(t testing.TB) *frame.Frame {
	return build(t, allKinds(), [][]any{
		{true, int64(1), 1.5, "a", t0, time.Second, []byte{1, 2}, json.RawMessage(`{"a": 1}`)},
		{nil, nil, nil, nil, nil, nil, nil, nil},
		{false, 3, math.NaN(), "", time.Time{}, time.Duration(0), []byte{}, json.RawMessage(`[1, 2]`)},
		{frame.Missing, int64(-4), math.Inf(-1), "c", t0.Add(time.Hour), -time.Minute, []byte("x"), json.RawMessage(`null`)},
	}, frame.WithName("sample"))
}

func TestTypeStringAndParse(t *testing.T) {
	tests := []struct {
		typ  frame.Type
		name string
	}{
		{frame.NonNull(frame.Int64), "int64"},
		{frame.NullableOf(frame.Float64), "float64?"},
		{frame.NonNull(frame.JSON), "json"},
		{frame.NullableOf(frame.Time), "time?"},
	}
	for _, tt := range tests {
		if got := tt.typ.String(); got != tt.name {
			t.Errorf("String() = %q, want %q", got, tt.name)
		}
		got, err := frame.ParseType(tt.name)
		if err != nil || got != tt.typ {
			t.Errorf("ParseType(%q) = %v, %v; want %v", tt.name, got, err, tt.typ)
		}
	}
	for _, bad := range []string{"", "?", "invalid", "int32", "int64??"} {
		if _, err := frame.ParseType(bad); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("ParseType(%q) error = %v, want ErrInvalid", bad, err)
		}
	}
	if s := frame.Kind(200).String(); s != "kind(200)" {
		t.Errorf("unknown kind String() = %q", s)
	}
}

func TestNewBuilderRejectsBadSchemas(t *testing.T) {
	tests := map[string][]frame.FieldDef{
		"empty name":   {{Name: "", Type: frame.NonNull(frame.Int64)}},
		"duplicate":    {{Name: "a", Type: frame.NonNull(frame.Int64)}, {Name: "a", Type: frame.NonNull(frame.String)}},
		"invalid kind": {{Name: "a", Type: frame.Type{Kind: frame.KindInvalid}}},
	}
	for name, defs := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := frame.NewBuilder(defs); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestAppendRowErrors(t *testing.T) {
	defs := []frame.FieldDef{
		{Name: "id", Type: frame.NonNull(frame.Int64)},
		{Name: "j", Type: frame.NullableOf(frame.JSON)},
	}
	tests := []struct {
		name string
		row  []any
		want error
	}{
		{"wrong arity", []any{int64(1)}, frame.ErrInvalid},
		{"wrong type", []any{"1", nil}, frame.ErrTypeMismatch},
		{"null in non-nullable", []any{nil, nil}, frame.ErrNullNotAllowed},
		{"missing in non-nullable", []any{frame.Missing, nil}, frame.ErrNullNotAllowed},
		{"invalid json", []any{int64(1), json.RawMessage(`{`)}, frame.ErrInvalid},
		{"json wrong go type", []any{int64(1), "{}"}, frame.ErrTypeMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := frame.NewBuilder(defs)
			if err := b.AppendRow(tt.row...); !errors.Is(err, tt.want) {
				t.Fatalf("AppendRow error = %v, want %v", err, tt.want)
			}
			if b.Len() != 0 {
				t.Fatalf("a rejected row was appended")
			}
		})
	}
}

func TestBuilderAcceptsConvenientGoTypes(t *testing.T) {
	f := build(t, []frame.FieldDef{
		{Name: "i", Type: frame.NonNull(frame.Int64)},
		{Name: "f", Type: frame.NonNull(frame.Float64)},
		{Name: "j", Type: frame.NonNull(frame.JSON)},
	}, [][]any{{7, float32(0.5), []byte(`{}`)}})
	fi, _ := f.Field("i")
	ff, _ := f.Field("f")
	if v, _ := frame.At[int64](fi, 0); v != 7 {
		t.Errorf("int converted to %d", v)
	}
	if v, _ := frame.At[float64](ff, 0); v != 0.5 {
		t.Errorf("float32 converted to %v", v)
	}
}

func TestNullsAndAccessors(t *testing.T) {
	f := sampleAllKinds(t)
	if f.Len() != 4 || f.Name() != "sample" || f.Status() != frame.StatusComplete {
		t.Fatalf("Len=%d Name=%q Status=%s", f.Len(), f.Name(), f.Status())
	}
	b, _ := f.Field("b")
	if b.NullCount() != 2 || b.MissingCount() != 1 {
		t.Errorf("b NullCount=%d MissingCount=%d, want 2 and 1", b.NullCount(), b.MissingCount())
	}
	if !b.IsNull(1) || !b.IsNull(3) || b.IsNull(0) || b.IsNull(2) {
		t.Error("IsNull wrong for field b")
	}

	// Zero values are not null.
	s, _ := f.Field("s")
	if v, ok := frame.At[string](s, 2); !ok || v != "" {
		t.Errorf("empty string read as %q, %v", v, ok)
	}
	tf, _ := f.Field("t")
	if v, ok := frame.At[time.Time](tf, 2); !ok || !v.IsZero() {
		t.Errorf("zero time read as %v, %v", v, ok)
	}
	fl, _ := f.Field("f")
	if v, ok := frame.At[float64](fl, 2); !ok || !math.IsNaN(v) {
		t.Errorf("NaN read as %v, %v", v, ok)
	}
	if _, ok := frame.At[float64](fl, 1); ok {
		t.Error("null read as valid")
	}

	// Values returns zero values for nulls and is a copy.
	i, _ := f.Field("i")
	vals := frame.Values[int64](i)
	if want := []int64{1, 0, 3, -4}; !equalInts(vals, want) {
		t.Errorf("Values = %v, want %v", vals, want)
	}
	vals[0] = 99
	if v, _ := frame.At[int64](i, 0); v != 1 {
		t.Error("Values did not return a copy")
	}

	// All yields validity and stops early.
	var seen []frame.Null[int64]
	for r, v := range frame.All[int64](i) {
		seen = append(seen, v)
		if r == 1 {
			break
		}
	}
	if len(seen) != 2 || !seen[0].Valid || seen[1].Valid || seen[1].V != 0 {
		t.Errorf("All yielded %+v", seen)
	}

	// Value returns copies of byte slices.
	y, _ := f.Field("y")
	got := y.Value(0).([]byte)
	got[0] = 9
	if again := y.Value(0).([]byte); again[0] != 1 {
		t.Error("Value did not copy bytes")
	}
	if y.Value(1) != nil {
		t.Error("Value of null is not nil")
	}
}

func equalInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNonNullableFieldHasNoNulls(t *testing.T) {
	f := build(t, []frame.FieldDef{{Name: "id", Type: frame.NonNull(frame.Int64)}}, [][]any{{int64(1)}, {int64(2)}})
	id, _ := f.Field("id")
	if id.NullCount() != 0 || id.IsNull(0) {
		t.Fatal("non-nullable field reports nulls")
	}
}

func TestAccessorPanics(t *testing.T) {
	f := build(t, []frame.FieldDef{{Name: "id", Type: frame.NonNull(frame.Int64)}}, [][]any{{int64(1)}})
	id, _ := f.Field("id")
	mustPanic(t, "wrong type", func() { frame.At[string](id, 0) })
	mustPanic(t, "out of range", func() { id.IsNull(5) })
	mustPanic(t, "bad slice", func() { f.Slice(1, 0) })
}

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: did not panic", name)
		}
	}()
	fn()
}

func TestLenientWidensNullability(t *testing.T) {
	f := build(t, []frame.FieldDef{{Name: "id", Type: frame.NonNull(frame.Int64)}},
		[][]any{{int64(1)}, {nil}, {frame.Missing}, {int64(4)}}, frame.Lenient())
	id, _ := f.Field("id")
	if !id.Type().Nullable || id.NullCount() != 2 || id.MissingCount() != 1 {
		t.Fatalf("type=%s nulls=%d missing=%d", id.Type(), id.NullCount(), id.MissingCount())
	}
	reasons := f.Meta().Reasons
	if len(reasons) != 1 || reasons[0].Code != frame.ReasonNullabilityWidened || reasons[0].Count != 2 {
		t.Fatalf("reasons = %+v", reasons)
	}
	if f.Status() != frame.StatusComplete {
		t.Errorf("widening is a warning, status = %s", f.Status())
	}
}

func TestLimits(t *testing.T) {
	defs := []frame.FieldDef{{Name: "s", Type: frame.NonNull(frame.String)}}
	tests := []struct {
		name     string
		limits   frame.Limits
		wantRows int
		wantCode string
	}{
		{"row cap", frame.Limits{MaxRows: 2}, 2, frame.ReasonRowCap},
		{"byte cap", frame.Limits{MaxBytes: 60}, 2, frame.ReasonByteCap},
		{"no cap", frame.Limits{}, 5, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := frame.NewBuilder(defs, frame.WithLimits(tt.limits))
			var err error
			for range 5 {
				if err = b.AppendRow("0123456789"); err != nil {
					break
				}
			}
			if tt.wantCode == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantCode != "" {
				if !errors.Is(err, frame.ErrTruncated) {
					t.Fatalf("error = %v, want ErrTruncated", err)
				}
				if err := b.AppendRow("more"); !errors.Is(err, frame.ErrTruncated) {
					t.Fatalf("append after truncation = %v", err)
				}
			}
			f, _ := b.Build()
			if f.Len() != tt.wantRows {
				t.Fatalf("rows = %d, want %d", f.Len(), tt.wantRows)
			}
			if tt.wantCode != "" {
				m := f.Meta()
				if f.Status() != frame.StatusTruncated || len(m.Reasons) != 1 || m.Reasons[0].Code != tt.wantCode {
					t.Fatalf("status=%s reasons=%+v", f.Status(), m.Reasons)
				}
			}
			if f.Size() <= 0 || f.Meta().Stats.Rows != f.Len() {
				t.Errorf("Size=%d Stats.Rows=%d", f.Size(), f.Meta().Stats.Rows)
			}
		})
	}
}

func TestBuilderAfterBuild(t *testing.T) {
	b, _ := frame.NewBuilder(nil)
	if _, err := b.Build(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Build(); !errors.Is(err, frame.ErrBuilt) {
		t.Errorf("second Build error = %v", err)
	}
	if err := b.AppendRow(); !errors.Is(err, frame.ErrBuilt) {
		t.Errorf("AppendRow after Build error = %v", err)
	}
}

func TestBuilderMetaIsKept(t *testing.T) {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "a", Type: frame.NonNull(frame.Int64)}})
	b.Meta.Status = frame.StatusStale
	b.Meta.AsOf = t0
	b.Meta.Lineage = []frame.Source{{Connector: "conn_1", Operation: "list"}}
	_ = b.AppendRow(int64(1))
	f, _ := b.Build()
	m := f.Meta()
	if m.Status != frame.StatusStale || !m.AsOf.Equal(t0) || len(m.Lineage) != 1 || m.Stats.Rows != 1 {
		t.Fatalf("meta = %+v", m)
	}
	m.Lineage[0].Connector = "changed"
	if f.Meta().Lineage[0].Connector != "conn_1" {
		t.Error("Meta() is not a copy")
	}
}

func TestSlice(t *testing.T) {
	f := sampleAllKinds(t)
	s := f.Slice(1, 3)
	if s.Len() != 2 || s.Meta().Stats.Rows != 2 {
		t.Fatalf("Len=%d", s.Len())
	}
	i, _ := s.Field("i")
	if !i.IsNull(0) || i.IsNull(1) || i.NullCount() != 1 {
		t.Error("slice nulls wrong")
	}
	if v, _ := frame.At[int64](i, 1); v != 3 {
		t.Errorf("slice value = %d", v)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	empty := f.Slice(2, 2)
	if empty.Len() != 0 || empty.Size() != 0 {
		t.Errorf("empty slice Len=%d Size=%d", empty.Len(), empty.Size())
	}
}

func TestMergeMeta(t *testing.T) {
	old, newer := t0, t0.Add(time.Hour)
	src := frame.Source{Connector: "a"}
	m := frame.MergeMeta(
		frame.Meta{Status: frame.StatusStale, AsOf: newer, Reasons: []frame.Reason{{Code: "x", Node: "n1"}},
			Stats: frame.Stats{Rows: 1, Pages: 1, CacheHit: true}, Lineage: []frame.Source{src}, Shape: frame.ShapeLogs},
		frame.Meta{Status: frame.StatusPartial, AsOf: old, Reasons: []frame.Reason{{Code: "y", Node: "n2"}},
			Stats: frame.Stats{Rows: 2, Requests: 3, Duration: time.Second}, Lineage: []frame.Source{src}, Shape: frame.ShapeLogs},
		frame.Meta{Shape: frame.ShapeTable},
	)
	if m.Status != frame.StatusPartial {
		t.Errorf("status = %s", m.Status)
	}
	if len(m.Reasons) != 2 || len(m.Lineage) != 1 {
		t.Errorf("reasons=%v lineage=%v", m.Reasons, m.Lineage)
	}
	if m.Stats.Rows != 3 || m.Stats.Pages != 1 || m.Stats.Requests != 3 || m.Stats.Duration != time.Second || m.Stats.CacheHit {
		t.Errorf("stats = %+v", m.Stats)
	}
	if !m.AsOf.Equal(old) || m.Shape != frame.ShapeTable {
		t.Errorf("asOf=%v shape=%s", m.AsOf, m.Shape)
	}
	if z := frame.MergeMeta(); z.Status != frame.StatusComplete {
		t.Error("empty merge")
	}
	if frame.Worse(frame.StatusFailed, frame.StatusStale) != frame.StatusFailed {
		t.Error("Worse")
	}
}

func TestStatusText(t *testing.T) {
	for s := frame.StatusComplete; s <= frame.StatusFailed; s++ {
		b, err := s.MarshalText()
		if err != nil {
			t.Fatal(err)
		}
		var back frame.Status
		if err := back.UnmarshalText(b); err != nil || back != s {
			t.Errorf("round trip %s: %v %v", s, back, err)
		}
	}
	if _, err := frame.Status(9).MarshalText(); err == nil {
		t.Error("invalid status marshalled")
	}
	var s frame.Status
	if err := s.UnmarshalText([]byte("bogus")); err == nil {
		t.Error("bogus status parsed")
	}
	if frame.Status(9).String() != "status(9)" {
		t.Error("unknown status String")
	}
}

func TestConcatWidens(t *testing.T) {
	a := build(t, []frame.FieldDef{
		{Name: "id", Type: frame.NonNull(frame.Int64)},
		{Name: "v", Type: frame.NonNull(frame.Int64)},
		{Name: "only_a", Type: frame.NonNull(frame.String)},
	}, [][]any{{int64(1), int64(10), "x"}})
	b := build(t, []frame.FieldDef{
		{Name: "id", Type: frame.NullableOf(frame.String)},
		{Name: "v", Type: frame.NonNull(frame.Float64)},
	}, [][]any{{"two", 2.5}, {nil, 3.5}})

	got, err := frame.Concat(a, b)
	if err != nil {
		t.Fatal(err)
	}
	want := build(t, []frame.FieldDef{
		{Name: "id", Type: frame.NullableOf(frame.JSON)},
		{Name: "v", Type: frame.NonNull(frame.Float64)},
		{Name: "only_a", Type: frame.NullableOf(frame.String)},
	}, [][]any{
		{json.RawMessage(`1`), 10.0, "x"},
		{json.RawMessage(`"two"`), 2.5, frame.Missing},
		{nil, 3.5, frame.Missing},
	})
	want = want.WithMeta(frame.Meta{Reasons: []frame.Reason{
		{Code: frame.ReasonTypeWidened}, {Code: frame.ReasonTypeWidened}, {Code: frame.ReasonFieldMissingInBatch},
	}})
	frametest.Equal(t, got, want)
	onlyA, _ := got.Field("only_a")
	if onlyA.MissingCount() != 2 {
		t.Errorf("MissingCount = %d", onlyA.MissingCount())
	}
	if _, err := frame.Concat(); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("empty Concat error = %v", err)
	}
}

func TestConcatJSONWidensEveryKind(t *testing.T) {
	f := sampleAllKinds(t)
	other := build(t, []frame.FieldDef{
		{Name: "b", Type: frame.NonNull(frame.String)}, {Name: "i", Type: frame.NonNull(frame.String)},
		{Name: "f", Type: frame.NonNull(frame.String)}, {Name: "s", Type: frame.NonNull(frame.Int64)},
		{Name: "t", Type: frame.NonNull(frame.String)}, {Name: "d", Type: frame.NonNull(frame.String)},
		{Name: "y", Type: frame.NonNull(frame.String)}, {Name: "j", Type: frame.NonNull(frame.String)},
	}, [][]any{{"b", "i", "f", int64(1), "t", "d", "y", "j"}})
	got, err := frame.Concat(f, other)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range got.Fields() {
		if fd.Type().Kind != frame.JSON {
			t.Errorf("field %s kind %s, want json", fd.Name(), fd.Type().Kind)
		}
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
}

func stream(frames []*frame.Frame, failAt int) frame.Stream {
	return func(yield func(*frame.Frame, error) bool) {
		for i, f := range frames {
			if i == failAt {
				yield(nil, errors.New("upstream 503 with secret token abc"))
				return
			}
			if !yield(f, nil) {
				return
			}
		}
	}
}

func batches(t *testing.T) []*frame.Frame {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	return []*frame.Frame{
		build(t, defs, [][]any{{int64(1)}, {int64(2)}}),
		build(t, defs, [][]any{{int64(3)}, {int64(4)}}),
		build(t, defs, [][]any{{int64(5)}}),
	}
}

func TestCollect(t *testing.T) {
	t.Run("all", func(t *testing.T) {
		f, err := frame.Collect(stream(batches(t), -1), frame.Limits{})
		if err != nil || f.Len() != 5 || f.Status() != frame.StatusComplete {
			t.Fatalf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
		}
	})
	t.Run("row cap", func(t *testing.T) {
		f, err := frame.Collect(stream(batches(t), -1), frame.Limits{MaxRows: 3})
		if err != nil || f.Len() != 3 || f.Status() != frame.StatusTruncated {
			t.Fatalf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
		}
	})
	t.Run("byte cap", func(t *testing.T) {
		// The first batch costs 129 bytes of overhead (64 for the batch, 64
		// + 1 for field "n") plus 18 of cells; the second's overhead no
		// longer fits.
		f, err := frame.Collect(stream(batches(t), -1), frame.Limits{MaxBytes: 200})
		if err != nil || f.Len() != 2 || f.Status() != frame.StatusTruncated {
			t.Fatalf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
		}
	})
	t.Run("stream error", func(t *testing.T) {
		f, err := frame.Collect(stream(batches(t), 1), frame.Limits{})
		if err == nil || f.Len() != 2 || f.Status() != frame.StatusPartial {
			t.Fatalf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
		}
		for _, r := range f.Meta().Reasons {
			if strings.Contains(r.Message, "secret") {
				t.Error("stream error text leaked into a reason")
			}
		}
	})
	t.Run("empty", func(t *testing.T) {
		f, err := frame.Collect(stream(nil, -1), frame.Limits{})
		if err != nil || f.Len() != 0 {
			t.Fatalf("Len=%d err=%v", f.Len(), err)
		}
	})
}

func TestJSONRoundTrip(t *testing.T) {
	f := sampleAllKinds(t)
	f = f.WithMeta(frame.Meta{
		Status:  frame.StatusPartial,
		Reasons: []frame.Reason{{Code: "rate_limited", Node: "flags", Count: 2}},
		Lineage: []frame.Source{{Connector: "conn_1", Version: "1.0.0", FetchedAt: t0}},
		AsOf:    t0,
		Shape:   frame.ShapeTable,
	})
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"frameVersion":1`, `"NaN"`, `"-Inf"`, `"type":"float64","nullable":true`, `"missing":[3]`, `"status":"partial"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("JSON lacks %s:\n%s", want, data)
		}
	}
	var back frame.Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	frametest.Equal(t, &back, f)
	b, _ := back.Field("b")
	if b.MissingCount() != 1 {
		t.Errorf("MissingCount after round trip = %d", b.MissingCount())
	}
	if m := back.Meta(); len(m.Lineage) != 1 || !m.AsOf.Equal(t0) {
		t.Errorf("meta after round trip = %+v", m)
	}
}

func TestUnmarshalRejectsInvalid(t *testing.T) {
	tests := map[string]string{
		"not json":          `{`,
		"version":           `{"frameVersion":2,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"unknown field":     `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}},"x":1}`,
		"bad kind":          `{"frameVersion":1,"fields":[{"name":"a","type":"int32","values":[]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"length mismatch":   `{"frameVersion":1,"fields":[{"name":"a","type":"int64","values":[1]},{"name":"b","type":"int64","values":[]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"null in non-null":  `{"frameVersion":1,"fields":[{"name":"a","type":"int64","values":[null]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"bad value":         `{"frameVersion":1,"fields":[{"name":"a","type":"int64","values":["x"]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"bad float string":  `{"frameVersion":1,"fields":[{"name":"a","type":"float64","values":["Infinity"]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"bad time":          `{"frameVersion":1,"fields":[{"name":"a","type":"time","values":["yesterday"]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"missing not null":  `{"frameVersion":1,"fields":[{"name":"a","type":"int64","nullable":true,"missing":[0],"values":[1]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"missing range":     `{"frameVersion":1,"fields":[{"name":"a","type":"int64","nullable":true,"missing":[1],"values":[null]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"missing order":     `{"frameVersion":1,"fields":[{"name":"a","type":"int64","nullable":true,"missing":[1,0],"values":[null,null]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"missing duplicate": `{"frameVersion":1,"fields":[{"name":"a","type":"int64","nullable":true,"missing":[0,0],"values":[null,null]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"bad status":        `{"frameVersion":1,"fields":[],"meta":{"status":"great","stats":{"rows":0,"bytes":0}}}`,
		"duplicate field":   `{"frameVersion":1,"fields":[{"name":"a","type":"int64","values":[]},{"name":"a","type":"int64","values":[]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			if err := json.Unmarshal([]byte(in), &f); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestValidate(t *testing.T) {
	if err := sampleAllKinds(t).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := sampleAllKinds(t).WithMeta(frame.Meta{Status: 42}).Validate(); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("bad status Validate = %v", err)
	}
}

func TestLogValueHidesValues(t *testing.T) {
	f := build(t, []frame.FieldDef{{Name: "email", Type: frame.NonNull(frame.String)}}, [][]any{{"alice@example.com"}}, frame.WithName("users"))
	f = f.WithMeta(frame.Meta{Status: frame.StatusPartial, Reasons: []frame.Reason{{Code: "rate_limited"}}})
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("result", "frame", f)
	out := buf.String()
	if strings.Contains(out, "alice") {
		t.Fatalf("log contains a value: %s", out)
	}
	for _, want := range []string{"frame.name=users", "frame.rows=1", "frame.status=partial", "rate_limited"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
}

func TestSchemaAndFieldsAreCopies(t *testing.T) {
	f := sampleAllKinds(t)
	fs := f.Fields()
	fs[0] = nil
	if f.Fields()[0] == nil {
		t.Error("Fields() is not a copy")
	}
	if len(f.Schema()) != 8 {
		t.Error("Schema length")
	}
	if _, ok := f.Field("nope"); ok {
		t.Error("unknown field found")
	}
}

func TestConcurrentReads(t *testing.T) {
	f := sampleAllKinds(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for _, fd := range f.Fields() {
				for r := range f.Len() {
					_ = fd.Value(r)
				}
			}
			_, _ = json.Marshal(f)
		})
	}
	wg.Wait()
}

// Property: for every nullable field, Len - NullCount equals the number of
// valid values yielded by All.
func TestNullCountProperty(t *testing.T) {
	f := sampleAllKinds(t)
	i, _ := f.Field("i")
	valid := 0
	for _, v := range frame.All[int64](i) {
		if v.Valid {
			valid++
		}
	}
	if i.Len()-i.NullCount() != valid {
		t.Fatalf("Len-NullCount=%d valid=%d", i.Len()-i.NullCount(), valid)
	}
}

func FuzzJSONRoundTrip(f *testing.F) {
	data, _ := json.Marshal(sampleAllKinds(f))
	f.Add(data)
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`))
	f.Add([]byte(invalidUTF8String))
	f.Add([]byte(`{"frameVersion":1,"fields":[{"name":"j","type":"json","values":[{"s":"<>&"}]}],"meta":{"status":"complete","stats":{"rows":1,"bytes":36}}}`))
	f.Add([]byte(`{"frameVersion":1,"fields":[{"name":"t","type":"time","values":["9999-12-31T23:59:59-23:59"]}],"meta":{"status":"stale","reasons":[{"code":"\ufffd"}],"stats":{"rows":1,"bytes":25},"lineage":[{"fetchedAt":"0000-01-01T00:00:00+23:59"}],"asOf":"2026-01-01T00:00:00+00:01","shape":"x"}} `))
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}} {}`))
	f.Add([]byte(wire("string", `["\ud800","\ud83d\ude00","\ufffd"]`, `"status":"complete","stats":{"rows":3,"bytes":0}`)))
	f.Add([]byte(wire("json", `[{"\udc00":"\ud800A"}]`, okMeta)))
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","Status":"failed","stats":{"rows":0,"bytes":0}}}`))
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","status":"failed","stats":{"rows":0,"bytes":0}}}`))
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"status":null,"stats":{"rows":0,"bytes":0}}}`))
	f.Add([]byte(`{"frameVersion":1,"fields":[],"meta":{"stats":{"rows":0,"bytes":0},"shape":"t"}}`))
	// hasReplacement reports whether b holds U+FFFD, literally or escaped.
	hasReplacement := func(b []byte) bool {
		return bytes.Contains(b, []byte("\uFFFD")) || bytes.Contains(bytes.ToLower(b), []byte(`\ufffd`))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		var fr frame.Frame
		if err := json.Unmarshal(in, &fr); err != nil {
			return
		}
		if err := fr.Validate(); err != nil {
			t.Fatalf("decoded frame is invalid: %v", err)
		}
		out, err := json.Marshal(&fr)
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		if hasReplacement(out) && !hasReplacement(in) {
			// Decoding replaced something (a lone surrogate, invalid UTF-8).
			t.Fatalf("decoding produced U+FFFD that the input did not hold:\n%s", out)
		}
		var again frame.Frame
		if err := json.Unmarshal(out, &again); err != nil {
			t.Fatalf("decode of re-encoded frame: %v\n%s", err, out)
		}
		if err := frametest.Diff(&again, &fr); err != nil {
			t.Fatalf("round trip changed the frame: %v", err)
		}
		if g, w := comparableMeta(again.Meta()), comparableMeta(fr.Meta()); !reflect.DeepEqual(g, w) {
			t.Fatalf("metadata changed:\n got  %+v\n want %+v", g, w)
		}
	})
}

// FuzzBuildRoundTrip builds frames from arbitrary strings, numbers and
// times, and checks that every frame Build accepts survives
// MarshalJSON and UnmarshalJSON unchanged: cells and schema by
// frametest.Diff, metadata field by field.
func FuzzBuildRoundTrip(f *testing.F) {
	f.Add("sample", "api", int64(1), 1.5, []byte("x"), int64(1767225600), int64(123), 0)
	f.Add("sample", "api\xff", int64(1), 1.5, []byte(nil), int64(1767225600), int64(0), 0)
	f.Add("n\xff", "api", int64(1), 1.5, []byte{}, int64(1767225600), int64(0), 0)
	f.Add("", "", int64(-1), math.NaN(), []byte(nil), int64(1767225600), int64(999999999), 61)
	f.Add("", "\u00e9", int64(math.MaxInt64), math.Inf(1), []byte(nil), int64(253402300799), int64(0), 1)
	f.Add("", "<>&", int64(math.MinInt64), math.Copysign(0, -1), []byte(nil), int64(253402300800), int64(0), -3600)
	f.Add("", "x", int64(0), 0.0, []byte(nil), int64(-62135596801), int64(0), 25*3600)
	f.Add("", "x", int64(0), 0.0, []byte(" { \"a\" : [\"<\u2028>&\", 1.0, {}] } "), int64(0), int64(0), 0)
	f.Fuzz(func(t *testing.T, name, str string, i int64, x float64, raw []byte, sec, nsec int64, offset int) {
		ts := time.Unix(sec, nsec).In(time.FixedZone("z", offset))
		defs := []frame.FieldDef{
			{Name: "s" + name, Type: frame.NullableOf(frame.String), Meta: frame.FieldMeta{Unit: str, DisplayName: name}},
			{Name: "i", Type: frame.NonNull(frame.Int64)},
			{Name: "f", Type: frame.NonNull(frame.Float64)},
			{Name: "t", Type: frame.NonNull(frame.Time)},
			{Name: "b", Type: frame.NonNull(frame.Bytes)},
			{Name: "j", Type: frame.NullableOf(frame.JSON)},
		}
		b, err := frame.NewBuilder(defs, frame.WithName(name))
		if err != nil {
			return
		}
		b.Meta = frame.Meta{
			Status:  frame.StatusStale,
			Reasons: []frame.Reason{{Code: str, Message: name, Node: str, Count: int(i % 1000)}},
			Lineage: []frame.Source{{Connector: str, Version: name, Operation: str, CredentialID: name, FetchedAt: ts}},
			AsOf:    ts,
			Shape:   frame.Shape(str),
		}
		for _, row := range [][]any{
			{str, i, x, ts, raw, json.RawMessage(raw)},
			{nil, i, x, ts, []byte(str), frame.Missing},
		} {
			if err := b.AppendRow(row...); err != nil && !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("AppendRow: %v", err)
			}
		}
		fr, err := b.Build()
		if err != nil {
			return // not a valid frame
		}
		if j, _ := fr.Field("j"); !j.IsNull(0) {
			checkCanonicalJSON(t, raw, j)
		}
		data, err := json.Marshal(fr)
		if err != nil {
			t.Fatalf("marshal of a valid frame: %v", err)
		}
		var back frame.Frame
		if err := json.Unmarshal(data, &back); err != nil {
			t.Fatalf("unmarshal: %v\n%s", err, data)
		}
		if err := frametest.Diff(&back, fr); err != nil {
			t.Fatalf("round trip changed the frame: %v", err)
		}
		if g, w := comparableMeta(back.Meta()), comparableMeta(fr.Meta()); !reflect.DeepEqual(g, w) {
			t.Fatalf("metadata changed:\n got  %+v\n want %+v", g, w)
		}
	})
}

// comparableMeta returns m with its times in UTC, so reflect.DeepEqual
// compares instants.
func comparableMeta(m frame.Meta) frame.Meta {
	m.AsOf = m.AsOf.UTC()
	for i := range m.Lineage {
		m.Lineage[i].FetchedAt = m.Lineage[i].FetchedAt.UTC()
	}
	return m
}

// checkCanonicalJSON checks that the json cell in row 0 of j, built from
// in, holds the same JSON value as in, and that storing it again changes
// nothing: canonicalising is idempotent.
func checkCanonicalJSON(t *testing.T, in []byte, j *frame.Field) {
	t.Helper()
	stored, _ := frame.At[json.RawMessage](j, 0)
	decode := func(data []byte) any {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("decode %q: %v", data, err)
		}
		return v
	}
	if g, w := decode(stored), decode(in); !reflect.DeepEqual(g, w) {
		t.Fatalf("stored json value %s differs from %s", stored, in)
	}
	again := build(t, []frame.FieldDef{{Name: "j", Type: frame.NonNull(frame.JSON)}}, [][]any{{stored}})
	f, _ := again.Field("j")
	if twice, _ := frame.At[json.RawMessage](f, 0); !bytes.Equal(twice, stored) {
		t.Fatalf("canonical form is not idempotent: %s, then %s", stored, twice)
	}
	if want := 24 + 1 + int64(len(stored)); again.Size() != want {
		t.Fatalf("Size = %d, want %d", again.Size(), want)
	}
}

// FuzzNullBitmap appends a pattern of nulls and values and checks every
// accessor agrees with the pattern.
func FuzzNullBitmap(f *testing.F) {
	f.Add([]byte{0, 1, 1, 0, 2})
	f.Add(bytes.Repeat([]byte{1}, 130))
	f.Fuzz(func(t *testing.T, pattern []byte) {
		b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NullableOf(frame.Int64)}})
		nulls, missing := 0, 0
		for i, p := range pattern {
			var v any = int64(i)
			switch p % 3 {
			case 0:
				v, nulls = nil, nulls+1
			case 1:
				v, nulls, missing = frame.Missing, nulls+1, missing+1
			}
			if err := b.AppendRow(v); err != nil {
				t.Fatal(err)
			}
		}
		fr, _ := b.Build()
		fd, _ := fr.Field("v")
		if fd.NullCount() != nulls || fd.MissingCount() != missing || fd.Len() != len(pattern) {
			t.Fatalf("counts: nulls %d/%d missing %d/%d len %d/%d", fd.NullCount(), nulls, fd.MissingCount(), missing, fd.Len(), len(pattern))
		}
		for i, p := range pattern {
			if fd.IsNull(i) != (p%3 != 2) {
				t.Fatalf("row %d: IsNull=%v pattern=%d", i, fd.IsNull(i), p)
			}
		}
		if err := fr.Validate(); err != nil {
			t.Fatal(err)
		}
	})
}

func BenchmarkAppendRow(b *testing.B) {
	defs := []frame.FieldDef{
		{Name: "t", Type: frame.NonNull(frame.Time)},
		{Name: "v", Type: frame.NullableOf(frame.Float64)},
		{Name: "s", Type: frame.NonNull(frame.String)},
	}
	bld, _ := frame.NewBuilder(defs, frame.WithCapacity(b.N))
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		_ = bld.AppendRow(t0, float64(i), "label")
	}
}

func BenchmarkAt(b *testing.B) {
	bld, _ := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NullableOf(frame.Float64)}}, frame.WithCapacity(1024))
	for i := range 1024 {
		_ = bld.AppendRow(float64(i))
	}
	f, _ := bld.Build()
	v, _ := f.Field("v")
	b.ReportAllocs()
	var sum float64
	for i := 0; b.Loop(); i++ {
		x, _ := frame.At[float64](v, i%1024)
		sum += x
	}
	_ = sum
}

func BenchmarkAll(b *testing.B) {
	bld, _ := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NullableOf(frame.Int64)}}, frame.WithCapacity(1024))
	for i := range 1024 {
		_ = bld.AppendRow(int64(i))
	}
	f, _ := bld.Build()
	v, _ := f.Field("v")
	b.ReportAllocs()
	for b.Loop() {
		var sum int64
		for _, x := range frame.All[int64](v) {
			sum += x.V
		}
		_ = sum
	}
}

var _ iter.Seq2[*frame.Frame, error] = frame.Stream(nil)

func TestConcatKeepsMostSensitiveClassification(t *testing.T) {
	tests := []struct {
		name string
		in   []frame.Classification
		want frame.Classification
	}{
		{"later pii wins", []frame.Classification{frame.ClassPublic, frame.ClassPII}, frame.ClassPII},
		{"earlier pii kept", []frame.Classification{frame.ClassPII, frame.ClassInternal}, frame.ClassPII},
		{"unset loses", []frame.Classification{"", frame.ClassConfidential, frame.ClassInternal}, frame.ClassConfidential},
		{"unknown is strictest", []frame.Classification{frame.ClassPII, "secret"}, "secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var frames []*frame.Frame
			for _, c := range tt.in {
				defs := []frame.FieldDef{{Name: "email", Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Classification: c, Unit: "u"}}}
				frames = append(frames, build(t, defs, [][]any{{"x"}}))
			}
			out, err := frame.Concat(frames...)
			if err != nil {
				t.Fatal(err)
			}
			fd, _ := out.Field("email")
			if got := fd.Meta(); got.Classification != tt.want || got.Unit != "u" {
				t.Errorf("meta = %+v, want classification %q", got, tt.want)
			}
		})
	}
}

func TestUnmarshalErrorsHideCellValues(t *testing.T) {
	const secret = "SECRET-4111111111111111"
	tests := map[string]string{
		"float": `{"frameVersion":1,"fields":[{"name":"a","type":"float64","values":["` + secret + `"]}],"meta":{"status":"complete","stats":{"rows":1,"bytes":0}}}`,
		"time":  `{"frameVersion":1,"fields":[{"name":"a","type":"time","values":["` + secret + `"]}],"meta":{"status":"complete","stats":{"rows":1,"bytes":0}}}`,
		"bytes": `{"frameVersion":1,"fields":[{"name":"a","type":"bytes","values":["` + secret + `!"]}],"meta":{"status":"complete","stats":{"rows":1,"bytes":0}}}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			err := json.Unmarshal([]byte(in), &f)
			if !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
			if strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), `field "a" row 0`) {
				t.Errorf("error = %q", err)
			}
		})
	}
}

func TestNullCellsCountTowardSize(t *testing.T) {
	defs := []frame.FieldDef{{Name: "t", Type: frame.NullableOf(frame.Time)}}
	b, _ := frame.NewBuilder(defs, frame.WithLimits(frame.Limits{MaxBytes: 100}))
	n := 0
	for ; n < 100; n++ {
		if err := b.AppendRow(nil); err != nil {
			break
		}
	}
	if n != 4 { // 24-byte slot + 1 validity byte per row
		t.Errorf("accepted %d null rows under a 100-byte limit, want 4", n)
	}
	f := build(t, defs, [][]any{{nil}, {t0}, {frame.Missing}})
	if f.Size() != 75 {
		t.Errorf("Size = %d, want 75", f.Size())
	}
	if s := f.Slice(0, 3); s.Size() != f.Size() {
		t.Errorf("Slice Size = %d, Builder Size = %d", s.Size(), f.Size())
	}
	if s := f.Slice(0, 1); s.Size() != 25 {
		t.Errorf("null row Slice Size = %d, want 25", s.Size())
	}
}

func TestLimitsCheckedBeforeCopying(t *testing.T) {
	bigBytes := bytes.Repeat([]byte("a"), 1<<20)
	// A JSON string of indented, HTML-heavy text: canonicalising it would
	// allocate both a compacted and an escaped copy.
	bigJSON := json.RawMessage(`"` + strings.Repeat("<a> & ", 1<<20/6) + `"`)
	for _, c := range []struct {
		kind frame.Kind
		big  any
	}{{frame.Bytes, bigBytes}, {frame.JSON, bigJSON}} {
		defs := []frame.FieldDef{{Name: "y", Type: frame.NonNull(c.kind)}}
		small := func() any {
			if c.kind == frame.JSON {
				return json.RawMessage(`1`)
			}
			return []byte("x")
		}
		full, _ := frame.NewBuilder(defs, frame.WithLimits(frame.Limits{MaxRows: 1}))
		_ = full.AppendRow(small())
		_ = full.AppendRow(small()) // reaches the row limit
		over, _ := frame.NewBuilder(defs, frame.WithLimits(frame.Limits{MaxBytes: 100}))
		for name, b := range map[string]*frame.Builder{"row limit": full, "byte limit": over} {
			t.Run(c.kind.String()+" "+name, func(t *testing.T) {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				err := b.AppendRow(c.big)
				runtime.ReadMemStats(&after)
				if !errors.Is(err, frame.ErrTruncated) {
					t.Fatalf("error = %v", err)
				}
				if got := after.TotalAlloc - before.TotalAlloc; got >= 1<<20 {
					t.Errorf("rejected row allocated %d bytes", got)
				}
			})
		}
	}
}

func TestLogValueForValueAndPointer(t *testing.T) {
	defs := []frame.FieldDef{{Name: "email", Type: frame.NonNull(frame.String)}}
	f := build(t, defs, [][]any{{"alice@example.com"}})
	for name, v := range map[string]any{"pointer": f, "value": *f} {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "frame", v)
		if strings.Contains(buf.String(), "alice") {
			t.Errorf("%s: log holds a cell value: %s", name, buf.String())
		}
		if !strings.Contains(buf.String(), `"rows":1`) {
			t.Errorf("%s: log has no summary: %s", name, buf.String())
		}
	}
}

func TestConcatSliceCollectKeepMissing(t *testing.T) {
	defs := []frame.FieldDef{{Name: "v", Type: frame.NullableOf(frame.Int64)}}
	f := build(t, defs, [][]any{{frame.Missing}, {nil}, {int64(1)}, {frame.Missing}})
	check := func(name string, got *frame.Frame, want []bool) {
		t.Helper()
		fd, _ := got.Field("v")
		n := 0
		for i, w := range want {
			if fd.IsMissing(i) != w {
				t.Errorf("%s: IsMissing(%d) = %v", name, i, !w)
			}
			if w {
				n++
			}
		}
		if fd.MissingCount() != n {
			t.Errorf("%s: MissingCount = %d, want %d", name, fd.MissingCount(), n)
		}
	}
	check("built", f, []bool{true, false, false, true})
	check("slice all", f.Slice(0, 4), []bool{true, false, false, true})
	check("slice tail", f.Slice(1, 4), []bool{false, false, true})
	c, err := frame.Concat(f, f.Slice(1, 2))
	if err != nil {
		t.Fatal(err)
	}
	check("concat", c, []bool{true, false, false, true, false})
	got, err := frame.Collect(stream([]*frame.Frame{f, f}, -1), frame.Limits{MaxRows: 5})
	if err != nil {
		t.Fatal(err)
	}
	check("collect", got, []bool{true, false, false, true, true})
	data, _ := json.Marshal(f)
	var back frame.Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	check("json", &back, []bool{true, false, false, true})
}

func TestCollectByteCapSlicesOnce(t *testing.T) {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	rows := make([][]any, 1000)
	for i := range rows {
		rows[i] = []any{int64(i)}
	}
	big := build(t, defs, rows)
	collect := func(l frame.Limits) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, _ := frame.Collect(stream([]*frame.Frame{big}, -1), l)
		runtime.ReadMemStats(&after)
		if got.Len() != 999 || got.Status() != frame.StatusTruncated {
			t.Fatalf("Len=%d status=%s", got.Len(), got.Status())
		}
		return after.Mallocs - before.Mallocs
	}
	byRows := collect(frame.Limits{MaxRows: 999})
	byBytes := collect(frame.Limits{MaxBytes: 9*999 + 129}) // 129: the overhead Collect counts for the batch and field "n"
	// Finding the cut-off must not copy the batch again and again.
	if byBytes > byRows+50 {
		t.Errorf("byte cap made %d allocations, row cap %d", byBytes, byRows)
	}
}

func TestAccessorsDoNotExposeBuffers(t *testing.T) {
	f := build(t, []frame.FieldDef{
		{Name: "y", Type: frame.NonNull(frame.Bytes)},
		{Name: "j", Type: frame.NonNull(frame.JSON)},
	}, [][]any{{[]byte("abc"), json.RawMessage(`[1]`)}})
	y, _ := f.Field("y")
	j, _ := f.Field("j")
	v, _ := frame.At[[]byte](y, 0)
	v[0] = 'X'
	for _, n := range frame.All[[]byte](y) {
		n.V[1] = 'X'
	}
	frame.Values[[]byte](y)[0][2] = 'X'
	r, _ := frame.At[json.RawMessage](j, 0)
	r[0] = '{'
	for _, n := range frame.All[json.RawMessage](j) {
		n.V[1] = '2'
	}
	frame.Values[json.RawMessage](j)[0][2] = '}'
	if got, _ := frame.At[[]byte](y, 0); string(got) != "abc" {
		t.Errorf("bytes changed to %q", got)
	}
	if got, _ := frame.At[json.RawMessage](j, 0); string(got) != "[1]" {
		t.Errorf("json changed to %q", got)
	}
}

func TestUnrepresentableTimesRejected(t *testing.T) {
	// RFC 3339 needs a four-digit year, in UTC when the offset is not a
	// whole minute: 23:59:59.5 at -00:00:01 is year 10000 in UTC.
	bad := map[string]time.Time{
		"year 10000":      time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
		"year -1":         time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC),
		"10000 after UTC": time.Date(9999, 12, 31, 23, 59, 59, 5e8, time.FixedZone("x", -1)),
	}
	defs := []frame.FieldDef{{Name: "t", Type: frame.NonNull(frame.Time)}}
	for name, ts := range bad {
		t.Run(name, func(t *testing.T) {
			b, _ := frame.NewBuilder(defs)
			if err := b.AppendRow(ts); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("AppendRow error = %v, want ErrInvalid", err)
			}
			for where, m := range map[string]frame.Meta{
				"asOf":      {AsOf: ts},
				"fetchedAt": {Lineage: []frame.Source{{FetchedAt: ts}}},
			} {
				b, _ := frame.NewBuilder(defs)
				b.Meta = m
				if _, err := b.Build(); !errors.Is(err, frame.ErrInvalid) {
					t.Errorf("%s: Build error = %v, want ErrInvalid", where, err)
				}
				f := build(t, defs, nil).WithMeta(m)
				if err := f.Validate(); !errors.Is(err, frame.ErrInvalid) {
					t.Errorf("%s: Validate error = %v, want ErrInvalid", where, err)
				}
				if _, err := json.Marshal(f); err == nil {
					t.Errorf("%s: marshal succeeded", where)
				}
			}
		})
	}
}

func TestTimesRoundTripExactly(t *testing.T) {
	times := map[string]time.Time{
		"sub-minute offset": time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("x", 61)),
		"offset past 24h":   time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("y", 25*3600)),
		"monotonic":         time.Now(),
		"year 9999 at +1s":  time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("z", 1)),
	}
	defs := []frame.FieldDef{{Name: "t", Type: frame.NonNull(frame.Time)}}
	for name, ts := range times {
		t.Run(name, func(t *testing.T) {
			f := build(t, defs, [][]any{{ts}}).WithMeta(frame.Meta{
				AsOf:    ts,
				Lineage: []frame.Source{{Connector: "c", FetchedAt: ts}},
			})
			data, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			var back frame.Frame
			if err := json.Unmarshal(data, &back); err != nil {
				t.Fatal(err)
			}
			frametest.Equal(t, &back, f)
			got, _ := frame.At[time.Time](back.Fields()[0], 0)
			m := back.Meta()
			for what, g := range map[string]time.Time{"cell": got, "asOf": m.AsOf, "fetchedAt": m.Lineage[0].FetchedAt} {
				if !g.Equal(ts) {
					t.Errorf("%s = %v, want %v", what, g, ts)
				}
			}
			if f.Meta().AsOf != ts {
				t.Error("MarshalJSON changed the frame's metadata")
			}
		})
	}
}

func TestBuilderDropsMonotonicClock(t *testing.T) {
	now := time.Now()
	f := build(t, []frame.FieldDef{{Name: "t", Type: frame.NonNull(frame.Time)}}, [][]any{{now}})
	if got, _ := frame.At[time.Time](f.Fields()[0], 0); got != now.Round(0) {
		t.Errorf("stored %v, want %v without the monotonic reading", got, now.Round(0))
	}
}

func TestMetaStringsMustBeUTF8(t *testing.T) {
	const bad = "api\xff"
	tests := map[string]frame.Meta{
		"reason code":       {Reasons: []frame.Reason{{Code: bad}}},
		"reason message":    {Reasons: []frame.Reason{{Code: "c", Message: bad}}},
		"reason node":       {Reasons: []frame.Reason{{Code: "c", Node: bad}}},
		"lineage connector": {Lineage: []frame.Source{{Connector: bad}}},
		"lineage version":   {Lineage: []frame.Source{{Version: bad}}},
		"lineage operation": {Lineage: []frame.Source{{Operation: bad}}},
		"lineage cred":      {Lineage: []frame.Source{{CredentialID: bad}}},
		"shape":             {Shape: bad},
	}
	for name, m := range tests {
		t.Run(name, func(t *testing.T) {
			b, _ := frame.NewBuilder(nil)
			b.Meta = m
			if _, err := b.Build(); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("Build error = %v, want ErrInvalid", err)
			}
			f := zeroColumn(t, 1).WithMeta(m)
			if err := f.Validate(); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("Validate error = %v, want ErrInvalid", err)
			}
			if _, err := json.Marshal(f); err == nil {
				t.Error("marshal succeeded; the round trip would turn the byte into U+FFFD")
			}
		})
	}
}

func TestUnmarshalRejectsTrailingData(t *testing.T) {
	valid := `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`
	for _, trailing := range []string{" x", "{}", `{"frameVersion":1}`, "]"} {
		var f frame.Frame
		if err := f.UnmarshalJSON([]byte(valid + trailing)); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("trailing %q: error = %v, want ErrInvalid", trailing, err)
		}
	}
	var f frame.Frame
	if err := f.UnmarshalJSON([]byte(valid + " \n\t")); err != nil {
		t.Errorf("trailing whitespace: %v", err)
	}
}

func TestParseKindHidesInput(t *testing.T) {
	if _, err := frame.ParseType("SECRET?"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("error = %v", err)
	}
}

func TestJSONKeepsRowsOfZeroColumnFrame(t *testing.T) {
	b, _ := frame.NewBuilder(nil)
	for range 3 {
		_ = b.AppendRow()
	}
	f, _ := b.Build()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var back frame.Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Len() != 3 {
		t.Errorf("Len after round trip = %d, want 3", back.Len())
	}
	bad := `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":-1,"bytes":0}}}`
	if err := json.Unmarshal([]byte(bad), &back); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("negative rows error = %v", err)
	}
}

func TestCapacityClampedToLimits(t *testing.T) {
	defs := []frame.FieldDef{{Name: "t", Type: frame.NonNull(frame.Time)}}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	b, err := frame.NewBuilder(defs, frame.WithCapacity(1_000_000), frame.WithLimits(frame.Limits{MaxRows: 1_000_000, MaxBytes: 25}))
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("NewBuilder allocated %d bytes, want the capacity clamped to the byte limit", got)
	}
	runtime.GC()
	runtime.ReadMemStats(&before)
	b2, _ := frame.NewBuilder(defs, frame.WithCapacity(1_000_000), frame.WithLimits(frame.Limits{MaxRows: 1}))
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("NewBuilder allocated %d bytes, want the capacity clamped to the row limit", got)
	}
	if err := b.AppendRow(t0); err != nil {
		t.Fatal(err)
	}
	if _, err := frame.NewBuilder(defs, frame.WithCapacity(-1)); err != nil {
		t.Errorf("negative capacity: %v", err)
	}
	runtime.KeepAlive(b2)
}

func TestInvalidUTF8Rejected(t *testing.T) {
	b, _ := frame.NewBuilder([]frame.FieldDef{
		{Name: "s", Type: frame.NullableOf(frame.String)},
		{Name: "j", Type: frame.NullableOf(frame.JSON)},
	})
	if err := b.AppendRow(string([]byte{0xff}), nil); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("invalid UTF-8 string error = %v", err)
	}
	if err := b.AppendRow(nil, json.RawMessage("\"\xff\"")); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("invalid UTF-8 JSON error = %v", err)
	}
	if b.Len() != 0 {
		t.Errorf("Len = %d", b.Len())
	}
}

// zeroColumn returns a valid zero-column frame with n rows.
func zeroColumn(t *testing.T, n int) *frame.Frame {
	t.Helper()
	var f frame.Frame
	data := fmt.Sprintf(`{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":%d,"bytes":0}}}`, n)
	if err := json.Unmarshal([]byte(data), &f); err != nil {
		t.Fatal(err)
	}
	return &f
}

func TestCollectZeroColumnRowsCannotOverflow(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f, err := frame.Collect(stream([]*frame.Frame{zeroColumn(t, 1), zeroColumn(t, math.MaxInt)}, -1), frame.Limits{MaxRows: 1})
		if err != nil || f.Len() != 1 || f.Status() != frame.StatusTruncated {
			t.Errorf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
		}
		if _, err := frame.Concat(zeroColumn(t, 1), zeroColumn(t, math.MaxInt)); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("Concat overflow error = %v", err)
		}
		// With fields, the zero-column rows would become cells: the totals
		// are checked before any is copied.
		oneRow := build(t, []frame.FieldDef{{Name: "a", Type: frame.Type{Kind: frame.Int64}}}, [][]any{{int64(1)}})
		for _, frames := range [][]*frame.Frame{
			{zeroColumn(t, math.MaxInt), oneRow},
			{oneRow, zeroColumn(t, math.MaxInt)},
			{zeroColumn(t, math.MaxInt/2), oneRow},
		} {
			if _, err := frame.Concat(frames...); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("Concat with fields = %v, want ErrInvalid", err)
			}
		}
		f, err = frame.Concat(zeroColumn(t, 2), zeroColumn(t, math.MaxInt-2))
		if err != nil || f.Len() != math.MaxInt {
			t.Errorf("Concat Len=%d err=%v", f.Len(), err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Collect or Concat iterated over the advertised rows")
	}
}

func TestCollectBoundsEmptyBatches(t *testing.T) {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	empty := build(t, defs, nil).WithMeta(frame.Meta{Lineage: []frame.Source{{Connector: "api"}}})
	endless := func(yield func(*frame.Frame, error) bool) {
		for yield(empty, nil) {
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f, err := frame.Collect(endless, frame.Limits{MaxBytes: 1 << 20})
		if err != nil || f.Status() != frame.StatusTruncated || f.Len() != 0 {
			t.Errorf("Len=%d status=%s err=%v", f.Len(), f.Status(), err)
			return
		}
		if got := f.Meta().Lineage; len(got) != 1 || got[0].Connector != "api" {
			t.Errorf("lineage = %v", got)
		}
		if _, ok := f.Field("n"); !ok {
			t.Error("schema of the empty batches was lost")
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Collect never stopped reading empty batches")
	}
}

func TestBuildValidatesMeta(t *testing.T) {
	b, _ := frame.NewBuilder(nil)
	b.Meta.Status = frame.Status(42)
	if _, err := b.Build(); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("Build error = %v", err)
	}
}

func TestConcatWidenReasonIndependentOfOrder(t *testing.T) {
	fl := build(t, []frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.Float64)}}, [][]any{{1.5}})
	in := build(t, []frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.Int64)}}, [][]any{{int64(2)}})
	js := build(t, []frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.JSON)}}, [][]any{{json.RawMessage(`"x"`)}})
	for name, frames := range map[string][]*frame.Frame{
		"float first": {fl, in},
		"int first":   {in, fl},
		"json first":  {js, in},
		"json last":   {in, js},
	} {
		got, err := frame.Concat(frames...)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		for _, r := range got.Meta().Reasons {
			if r.Code == frame.ReasonTypeWidened {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d type_widened reasons, want 1", name, n)
		}
	}
}

func BenchmarkConcatWide(b *testing.B) {
	defs := make([]frame.FieldDef, 500)
	row := make([]any, len(defs))
	for i := range defs {
		defs[i] = frame.FieldDef{Name: fmt.Sprint("c", i), Type: frame.NonNull(frame.Int64)}
		row[i] = int64(i)
	}
	f := build(b, defs, [][]any{row})
	for b.Loop() {
		_, _ = frame.Concat(f, f)
	}
}

func TestSliceZeroColumnDoesNotIterateRows(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f := zeroColumn(t, math.MaxInt)
		if s := f.Slice(1, math.MaxInt); s.Len() != math.MaxInt-1 || s.Size() != 0 {
			t.Errorf("Slice Len=%d Size=%d", s.Len(), s.Size())
		}
		got, err := frame.Collect(stream([]*frame.Frame{f}, -1), frame.Limits{MaxRows: math.MaxInt - 1})
		if err != nil || got.Len() != math.MaxInt-1 || got.Status() != frame.StatusTruncated {
			t.Errorf("Collect Len=%d status=%s err=%v", got.Len(), got.Status(), err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Slice iterated over the rows of a zero-column frame")
	}
}

func TestSchemaStringsMustBeUTF8(t *testing.T) {
	str := frame.NonNull(frame.String)
	cases := map[string]struct {
		defs []frame.FieldDef
		opts []frame.Option
	}{
		"field names": {defs: []frame.FieldDef{{Name: "a\xff", Type: str}, {Name: "a\xfe", Type: str}}},
		"unit":        {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Unit: "m\xff"}}}},
		"role":        {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Role: "\xff"}}}},
		"entity":      {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Entity: "\xff"}}}},
		"class":       {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Classification: "\xff"}}}},
		"display":     {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{DisplayName: "\xff"}}}},
		"origin":      {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Origin: "\xff"}}}},
		"split":       {defs: []frame.FieldDef{{Name: "a", Type: str, Meta: frame.FieldMeta{Unit: "\xc3", Role: "\xa9"}}}},
		"frame name":  {defs: []frame.FieldDef{{Name: "a", Type: str}}, opts: []frame.Option{frame.WithName("\xff")}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := frame.NewBuilder(c.defs, c.opts...); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestCollectAppliesBothLimitsBeforeCopying(t *testing.T) {
	defs := []frame.FieldDef{{Name: "t", Type: frame.NonNull(frame.Time)}}
	b, _ := frame.NewBuilder(defs, frame.WithCapacity(1_000_000))
	for range 1_000_000 {
		_ = b.AppendRow(t0)
	}
	big, _ := b.Build()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, _ := frame.Collect(stream([]*frame.Frame{big}, -1), frame.Limits{MaxRows: 500_000, MaxBytes: 160}) // 129 of overhead, 25 per row
	runtime.ReadMemStats(&after)
	if got.Len() != 1 || got.Status() != frame.StatusTruncated {
		t.Fatalf("Len=%d status=%s", got.Len(), got.Status())
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("Collect allocated %d bytes, want only the rows that fit", n)
	}
}

// invalidUTF8String is a wire frame whose string cell holds the raw byte 0xff.
const invalidUTF8String = "{\"frameVersion\":1,\"fields\":[{\"name\":\"s\",\"type\":\"string\",\"values\":[\"\xff\"]}],\"meta\":{\"status\":\"complete\",\"stats\":{\"rows\":1,\"bytes\":0}}}"

func TestUnmarshalRejectsInvalidUTF8(t *testing.T) {
	var f frame.Frame
	if err := json.Unmarshal([]byte(invalidUTF8String), &f); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("error = %v, want ErrInvalid", err)
	}
}

func TestBuildKeepsTruncation(t *testing.T) {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	for name, reset := range map[string]func(b *frame.Builder){
		"status overwritten": func(b *frame.Builder) { b.Meta.Status = frame.StatusComplete },
		"meta replaced":      func(b *frame.Builder) { b.Meta = frame.Meta{} },
	} {
		t.Run(name, func(t *testing.T) {
			b, err := frame.NewBuilder(defs, frame.WithLimits(frame.Limits{MaxRows: 1}))
			if err != nil {
				t.Fatal(err)
			}
			if err := b.AppendRow(int64(1)); err != nil {
				t.Fatal(err)
			}
			if err := b.AppendRow(int64(2)); !errors.Is(err, frame.ErrTruncated) {
				t.Fatalf("second row: err = %v, want ErrTruncated", err)
			}
			reset(b)
			f, err := b.Build()
			if err != nil {
				t.Fatal(err)
			}
			m := f.Meta()
			if m.Status != frame.StatusTruncated {
				t.Errorf("status = %v, want truncated after dropped rows", m.Status)
			}
			n := 0
			for _, r := range m.Reasons {
				if r.Code == frame.ReasonRowCap {
					n++
				}
			}
			if n != 1 {
				t.Errorf("row_cap reasons = %d, want 1: %+v", n, m.Reasons)
			}
		})
	}
}

func TestCollectRejectsSchemaChange(t *testing.T) {
	rows := func(n int) [][]any {
		out := make([][]any, n)
		for i := range out {
			out[i] = []any{int64(i)}
		}
		return out
	}
	a := build(t, []frame.FieldDef{{Name: "a", Type: frame.NonNull(frame.Int64)}}, rows(1000))
	b := build(t, []frame.FieldDef{{Name: "b", Type: frame.NonNull(frame.Int64)}}, rows(1000))
	f := build(t, []frame.FieldDef{{Name: "a", Type: frame.NonNull(frame.Float64)}}, [][]any{{1.5}})
	for name, second := range map[string]*frame.Frame{"other column": b, "other kind": f} {
		t.Run(name, func(t *testing.T) {
			const max = 18_128 // both batches fit by their own schemas
			got, err := frame.Collect(stream([]*frame.Frame{a, second}, -1), frame.Limits{MaxBytes: max})
			if !errors.Is(err, frame.ErrSchemaMismatch) {
				t.Fatalf("err = %v, want ErrSchemaMismatch", err)
			}
			if got == nil || got.Len() != 1000 || got.Status() != frame.StatusPartial {
				t.Fatalf("result = %v, want the first batch marked partial", got)
			}
			if got.Size() > max {
				t.Errorf("Size() = %d exceeds MaxBytes %d", got.Size(), max)
			}
		})
	}
}

func TestNullableJSONRejectsNonJSONWhitespace(t *testing.T) {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "j", Type: frame.NullableOf(frame.JSON)}})
	if err := b.AppendRow(json.RawMessage(" \t\r\nnull\n")); err != nil {
		t.Fatalf("null with JSON whitespace: %v", err)
	}
	for _, in := range []string{"\vnull\v", "\fnull", "null\u0085", " null"} {
		if err := b.AppendRow(json.RawMessage(in)); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("AppendRow(%q) = %v, want ErrInvalid", in, err)
		}
	}
}

func TestCollectKeepsSchemaWhenFirstBatchOverBudget(t *testing.T) {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64), Meta: frame.FieldMeta{Unit: "ms"}}}
	batch := build(t, defs, [][]any{{int64(1)}}, frame.WithName("orders")).
		WithMeta(frame.Meta{Status: frame.StatusStale, Lineage: []frame.Source{{Connector: "api"}}})
	// The name and schema cost 64 + 6 + 64 + 1 + 2 = 137 bytes, the lineage 67.
	got, err := frame.Collect(stream([]*frame.Frame{batch}, -1), frame.Limits{MaxBytes: 150})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name() != "orders" || got.Len() != 0 || got.Status() != frame.StatusTruncated {
		t.Fatalf("got name=%q len=%d status=%s", got.Name(), got.Len(), got.Status())
	}
	if s := got.Schema(); len(s) != 1 || s[0].Name != "n" || s[0].Meta.Unit != "ms" {
		t.Errorf("schema = %v", s)
	}
	if l := got.Meta().Lineage; len(l) != 0 {
		t.Errorf("lineage = %v, want none", l)
	}

	// With the name and schema over budget too, neither is kept.
	got, err = frame.Collect(stream([]*frame.Frame{batch}, -1), frame.Limits{MaxBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name() != "" || len(got.Schema()) != 0 || got.Len() != 0 || got.Status() != frame.StatusTruncated {
		t.Errorf("got name=%q schema=%v len=%d status=%s", got.Name(), got.Schema(), got.Len(), got.Status())
	}
}

func TestUnmarshalErrorsHideInputValues(t *testing.T) {
	const secret = "SECRET"
	const digits = "41111111111111111111111"
	field := func(typ, values string) string {
		return `{"frameVersion":1,"fields":[{"name":"a","type":"` + typ + `","values":` + values + `}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`
	}
	meta := func(m string) string {
		return `{"frameVersion":1,"fields":[],"meta":{` + m + `}}`
	}
	tests := map[string]string{
		"status":                meta(`"status":"` + secret + `","stats":{"rows":0,"bytes":0}`),
		"asOf":                  meta(`"status":"complete","stats":{"rows":0,"bytes":0},"asOf":"` + secret + `"`),
		"fetchedAt":             meta(`"status":"complete","stats":{"rows":0,"bytes":0},"lineage":[{"fetchedAt":"` + secret + `"}]`),
		"rows":                  meta(`"status":"complete","stats":{"rows":` + digits + `,"bytes":0}`),
		"frameVersion":          `{"frameVersion":` + digits + `,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"frameVersion in range": `{"frameVersion":4111111111,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"trailing data":         `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}} "` + secret + `"`,
		"missing":               `{"frameVersion":1,"fields":[{"name":"a","type":"int64","missing":[` + digits + `],"values":[]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"kind":                  field(secret, `[]`),
		"unknown key":           `{"frameVersion":1,"` + secret + `":1}`,
		"int cell":              field("int64", `["`+secret+`"]`),
		"big int cell":          field("int64", `[`+digits+`]`),
		"string cell":           field("string", `[`+digits+`]`),
		"syntax":                `{"frameVersion":1,"name":"` + secret + `" ` + secret + `}`,
		"case key":              `{"frameVersion":1,"` + strings.ToUpper("fields") + secret + `":[]}`,
		"duplicate key":         `{"frameVersion":1,"name":"` + secret + `","name":"` + secret + `"}`,
		"surrogate in key":      `{"frameVersion":1,"` + secret + `\ud800":1}`,
		"surrogate in cell":     field("string", `["`+secret+`\ud800"]`),
		"null status":           meta(`"status":null,"stats":{"rows":0,"bytes":0}`),
		"rows mismatch":         field("int64", `[1]`),
		"rows in range":         strings.Replace(field("int64", `[1]`), `"rows":0`, `"rows":4111111111`, 1),
		"bytes mismatch":        strings.Replace(field("int64", `[]`), `"bytes":0`, `"bytes":4111111111`, 1),
		"zero-column bytes":     meta(`"status":"complete","stats":{"rows":0,"bytes":4111111111}`),
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			err := f.UnmarshalJSON([]byte(in)) // json.Unmarshal checks syntax first
			if !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
			if msg := err.Error(); strings.Contains(msg, secret) || strings.Contains(msg, "4111") {
				t.Errorf("error exposes the input: %q", msg)
			}
		})
	}
}

// wire returns a wire frame with one nullable field of kind typ holding
// values, and the given meta object members.
func wire(typ, values, meta string) string {
	return `{"frameVersion":1,"fields":[{"name":"a","type":"` + typ + `","nullable":true,"values":` + values + `}],"meta":{` + meta + `}}`
}

// okMeta is the metadata of a frame holding one null string cell.
const okMeta = `"status":"complete","stats":{"rows":1,"bytes":17}`

func TestUnmarshalRejectsLoneSurrogates(t *testing.T) {
	tests := map[string]string{
		"high in string cell":     wire("string", `["\ud800"]`, okMeta),
		"low in string cell":      wire("string", `["a\uDC00b"]`, okMeta),
		"high then non-low":       wire("string", `["\ud800A"]`, okMeta),
		"high then high":          wire("string", `["\ud800\ud800"]`, okMeta),
		"high at end of string":   wire("string", `["x\uD83D"]`, okMeta),
		"high then escaped quote": wire("string", `["\ud800\""]`, okMeta),
		"in json cell":            wire("json", `[{"k":"\ud800"}]`, okMeta),
		"in json cell key":        wire("json", `[{"\udfff":1}]`, okMeta),
		"in field name":           `{"frameVersion":1,"fields":[{"name":"\ud800","type":"int64","values":[]}],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"in frame name":           `{"frameVersion":1,"name":"\ud800","fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"in reason code":          wire("string", `[null]`, okMeta+`,"reasons":[{"code":"\ud800"}]`),
		"in lineage":              wire("string", `[null]`, okMeta+`,"lineage":[{"connector":"\ud800"}]`),
		"in shape":                wire("string", `[null]`, okMeta+`,"shape":"\udc00"`),
		"in object key":           `{"frameVersion":1,"\ud800":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			if err := json.Unmarshal([]byte(in), &f); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
		})
	}

	// A valid pair is one character, in any case; an escaped backslash
	// starts no escape.
	var f frame.Frame
	in := wire("string", `["\ud83d\uDE00","\\ud800"]`, `"status":"complete","stats":{"rows":2,"bytes":44}`)
	if err := json.Unmarshal([]byte(in), &f); err != nil {
		t.Fatal(err)
	}
	a, _ := f.Field("a")
	if got := []any{a.Value(0), a.Value(1)}; got[0] != "\U0001F600" || got[1] != `\ud800` {
		t.Errorf("values = %q", got)
	}
}

func TestBuilderRejectsLoneSurrogateInJSON(t *testing.T) {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "j", Type: frame.NonNull(frame.JSON)}})
	if err := b.AppendRow(json.RawMessage(`"\ud800"`)); !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("error = %v, want ErrInvalid", err)
	}
	if err := b.AppendRow(json.RawMessage(`"\ud83d\ude00 \\ud800"`)); err != nil {
		t.Errorf("valid pair: %v", err)
	}
}

func TestUnmarshalRequiresFieldsAndRejectsNull(t *testing.T) {
	const field = `{"name":"a","type":"int64","values":[]}`
	frameWith := func(top, fld, meta string) string {
		return `{` + top + `"fields":[` + fld + `],"meta":{` + meta + `}}`
	}
	const v1 = `"frameVersion":1,`
	const meta = `"status":"complete","stats":{"rows":0,"bytes":0}`
	tests := map[string]string{
		"status omitted":       frameWith(v1, field, `"stats":{"rows":0,"bytes":0}`),
		"status null":          frameWith(v1, field, `"status":null,"stats":{"rows":0,"bytes":0}`),
		"frameVersion omitted": frameWith(``, field, meta),
		"frameVersion null":    frameWith(`"frameVersion":null,`, field, meta),
		"fields omitted":       `{"frameVersion":1,"meta":{` + meta + `}}`,
		"fields null":          `{"frameVersion":1,"fields":null,"meta":{` + meta + `}}`,
		"meta omitted":         `{"frameVersion":1,"fields":[]}`,
		"meta null":            `{"frameVersion":1,"fields":[],"meta":null}`,
		"name null":            frameWith(v1+`"name":null,`, field, meta),
		"stats omitted":        frameWith(v1, field, `"status":"complete"`),
		"stats null":           frameWith(v1, field, `"status":"complete","stats":null`),
		"rows omitted":         frameWith(v1, field, `"status":"complete","stats":{"bytes":0}`),
		"bytes null":           frameWith(v1, field, `"status":"complete","stats":{"rows":0,"bytes":null}`),
		"field name omitted":   frameWith(v1, `{"type":"int64","values":[]}`, meta),
		"field type omitted":   frameWith(v1, `{"name":"a","values":[]}`, meta),
		"field type null":      frameWith(v1, `{"name":"a","type":null,"values":[]}`, meta),
		"values omitted":       frameWith(v1, `{"name":"a","type":"int64"}`, meta),
		"values null":          frameWith(v1, `{"name":"a","type":"int64","values":null}`, meta),
		"field null":           frameWith(v1, `null`, meta),
		"nullable null":        frameWith(v1, `{"name":"a","type":"int64","nullable":null,"values":[]}`, meta),
		"field meta null":      frameWith(v1, `{"name":"a","type":"int64","meta":null,"values":[]}`, meta),
		"field meta unit null": frameWith(v1, `{"name":"a","type":"int64","meta":{"unit":null},"values":[]}`, meta),
		"missing null":         frameWith(v1, `{"name":"a","type":"int64","nullable":true,"missing":null,"values":[null]}`, meta),
		"missing entry null":   frameWith(v1, `{"name":"a","type":"int64","nullable":true,"missing":[null],"values":[null]}`, meta),
		"reasons null":         frameWith(v1, field, meta+`,"reasons":null`),
		"reason null":          frameWith(v1, field, meta+`,"reasons":[null]`),
		"reason code omitted":  frameWith(v1, field, meta+`,"reasons":[{"message":"m"}]`),
		"reason count null":    frameWith(v1, field, meta+`,"reasons":[{"code":"c","count":null}]`),
		"lineage null":         frameWith(v1, field, meta+`,"lineage":null`),
		"source null":          frameWith(v1, field, meta+`,"lineage":[null]`),
		"fetchedAt null":       frameWith(v1, field, meta+`,"lineage":[{"fetchedAt":null}]`),
		"asOf null":            frameWith(v1, field, meta+`,"asOf":null`),
		"shape null":           frameWith(v1, field, meta+`,"shape":null`),
		"top level null":       `null`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			if err := f.UnmarshalJSON([]byte(in)); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
		})
	}

	// Null cells, and nulls inside json cells, are allowed.
	var f frame.Frame
	in := `{"frameVersion":1,"fields":[{"name":"j","type":"json","nullable":true,"missing":[1],"values":[{"k":null},null]}],"meta":{"status":"complete","stats":{"rows":2,"bytes":60}}}`
	if err := json.Unmarshal([]byte(in), &f); err != nil {
		t.Fatal(err)
	}
}

func TestUnmarshalRejectsDuplicateAndCaseMismatchedKeys(t *testing.T) {
	const meta = `"meta":{"status":"complete","stats":{"rows":0,"bytes":0}}`
	tests := map[string]string{
		"duplicate frameVersion": `{"frameVersion":1,"frameVersion":1,"fields":[],` + meta + `}`,
		"duplicate name":         `{"frameVersion":1,"name":"a","name":"b","fields":[],` + meta + `}`,
		"duplicate status":       `{"frameVersion":1,"fields":[],"meta":{"status":"failed","status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"duplicate rows":         `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"rows":5,"bytes":0}}}`,
		"duplicate field key":    `{"frameVersion":1,"fields":[{"name":"a","type":"int64","type":"string","values":[]}],` + meta + `}`,
		"duplicate escaped":      `{"frameVersion":1,"name":"a","name":"b","fields":[],` + meta + `}`,
		"FrameVersion":           `{"FrameVersion":1,"fields":[],` + meta + `}`,
		"Status":                 `{"frameVersion":1,"fields":[],"meta":{"Status":"complete","stats":{"rows":0,"bytes":0}}}`,
		"case duplicate":         `{"frameVersion":1,"fields":[],"meta":{"status":"complete","STATUS":"failed","stats":{"rows":0,"bytes":0}}}`,
		"NAME in field":          `{"frameVersion":1,"fields":[{"NAME":"a","type":"int64","values":[]}],` + meta + `}`,
		"kelvin sign":            `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":0,"bytes":0},"lineage":[{"\u212aonnector":"x"}]}}`,
		"key from other object":  `{"frameVersion":1,"fields":[],"meta":{"status":"complete","code":"x","stats":{"rows":0,"bytes":0}}}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			if err := f.UnmarshalJSON([]byte(in)); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
		})
	}

	// Inside a json cell, keys are data and are kept as written.
	var f frame.Frame
	in := `{"frameVersion":1,"fields":[{"name":"j","type":"json","values":[{"k":1,"k":2,"K":3}]}],"meta":{"status":"complete","stats":{"rows":1,"bytes":44}}}`
	if err := json.Unmarshal([]byte(in), &f); err != nil {
		t.Fatal(err)
	}
}

// metaVariants returns, for every string in Meta (directly or in the
// element of a slice) and every slice in Meta, a Meta where that part alone
// is large. It finds them by reflection, so a field added to Meta later is
// covered too.
func metaVariants() map[string]frame.Meta {
	big := strings.Repeat("x", 1<<20)
	out := map[string]frame.Meta{}
	typ := reflect.TypeFor[frame.Meta]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		set := func(name string, v reflect.Value) {
			var m frame.Meta
			reflect.ValueOf(&m).Elem().Field(i).Set(v)
			out[name] = m
		}
		switch f.Type.Kind() {
		case reflect.String:
			set(f.Name, reflect.ValueOf(big).Convert(f.Type))
		case reflect.Slice:
			set(f.Name+" length", reflect.MakeSlice(f.Type, 1<<16, 1<<16))
			elem := f.Type.Elem()
			for j := range elem.NumField() {
				if elem.Field(j).Type.Kind() == reflect.String {
					s := reflect.MakeSlice(f.Type, 1, 1)
					s.Index(0).Field(j).SetString(big)
					set(f.Name+"."+elem.Field(j).Name, s)
				}
			}
		}
	}
	return out
}

// TestCollectCountsEveryMetaPart grows each part of Meta in turn and checks
// that what Collect keeps stays within MaxBytes, whether the large batch
// comes first or later.
func TestCollectCountsEveryMetaPart(t *testing.T) {
	const maxBytes = 4096
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	small := build(t, defs, [][]any{{int64(1)}})
	variants := metaVariants()
	if len(variants) < 10 {
		t.Fatalf("found only %d variants", len(variants))
	}
	for name, m := range variants {
		large := build(t, defs, nil).WithMeta(m)
		for _, batches := range [][]*frame.Frame{{large}, {small, large}} {
			got, err := frame.Collect(stream(batches, -1), frame.Limits{MaxBytes: maxBytes})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			kept := got.Meta()
			if n := len(kept.Reasons); n > 0 && kept.Reasons[n-1].Code == frame.ReasonByteCap {
				kept.Reasons = kept.Reasons[:n-1] // added by Collect itself
			}
			enc, _ := json.Marshal(kept)
			if size := got.Size() + int64(len(enc)); size > maxBytes {
				t.Errorf("%s, %d batches: kept about %d bytes, over MaxBytes %d", name, len(batches), size, maxBytes)
			}
			if got.Status() != frame.StatusTruncated {
				t.Errorf("%s, %d batches: status = %s, want truncated", name, len(batches), got.Status())
			}
		}
	}
}

func TestCollectCountsShape(t *testing.T) {
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	empty := build(t, defs, nil).WithMeta(frame.Meta{Shape: frame.Shape(strings.Repeat("x", 1<<20))})
	got, err := frame.Collect(stream([]*frame.Frame{empty}, -1), frame.Limits{MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Meta().Shape; len(s) > 128 || got.Status() != frame.StatusTruncated {
		t.Errorf("kept a shape of %d bytes, status %s", len(s), got.Status())
	}
}

func TestUnmarshalChecksStats(t *testing.T) {
	// One non-null int64 cell: 1 row of 8 + 1 bytes.
	one := func(rows, bytes string) string {
		return `{"frameVersion":1,"fields":[{"name":"a","type":"int64","values":[7]}],"meta":{"status":"complete","stats":{"rows":` + rows + `,"bytes":` + bytes + `}}}`
	}
	none := func(rows, bytes string) string {
		return `{"frameVersion":1,"fields":[],"meta":{"status":"complete","stats":{"rows":` + rows + `,"bytes":` + bytes + `}}}`
	}
	for name, in := range map[string]string{"one": one("1", "9"), "none": none("3", "0")} {
		var f frame.Frame
		if err := json.Unmarshal([]byte(in), &f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	tests := map[string]string{
		"rows -1":         one("-1", "9"),
		"rows 0":          one("0", "9"),
		"rows 2":          one("2", "9"),
		"bytes 0":         one("1", "0"),
		"bytes 10":        one("1", "10"),
		"bytes -9":        one("1", "-9"),
		"no fields bytes": none("3", "1"),
		"no fields rows":  none("-1", "0"),
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			var f frame.Frame
			if err := json.Unmarshal([]byte(in), &f); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestMarshalWritesDecodedSize checks that stats.bytes on the wire is the
// size of the frame it decodes to, which counts json cells in their stored,
// canonical form: compacted, with <, > and & escaped.
func TestMarshalWritesDecodedSize(t *testing.T) {
	f := build(t, []frame.FieldDef{{Name: "j", Type: frame.NonNull(frame.JSON)}}, [][]any{{json.RawMessage(`{ "a" : "<&>" }`)}})
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var back frame.Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	again, _ := json.Marshal(&back)
	if !bytes.Equal(again, data) {
		t.Errorf("second encoding differs:\n%s\n%s", data, again)
	}
}

// schemaVariants returns frames with one huge string in the name, a field
// name or each string of the field metadata.
func schemaVariants(t *testing.T) map[string]*frame.Frame {
	big := strings.Repeat("x", 1<<20)
	out := map[string]*frame.Frame{
		"name":       build(t, []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}, nil, frame.WithName(big)),
		"field name": build(t, []frame.FieldDef{{Name: big, Type: frame.NonNull(frame.Int64)}}, nil),
	}
	typ := reflect.TypeFor[frame.FieldMeta]()
	for i := range typ.NumField() {
		var m frame.FieldMeta
		reflect.ValueOf(&m).Elem().Field(i).SetString(big)
		out["field meta "+typ.Field(i).Name] = build(t, []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64), Meta: m}}, nil)
	}
	return out
}

func TestCollectCountsNameAndSchema(t *testing.T) {
	const maxBytes = 4096
	for name, batch := range schemaVariants(t) {
		got, err := frame.Collect(stream([]*frame.Frame{batch}, -1), frame.Limits{MaxBytes: maxBytes})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		enc, _ := json.Marshal(got)
		if len(enc) > maxBytes || got.Status() != frame.StatusTruncated {
			t.Errorf("%s: kept %d bytes of JSON, status %s; want at most %d, truncated", name, len(enc), got.Status(), maxBytes)
		}
	}
}

func TestCollectRejectingMetaAllocatesLittle(t *testing.T) {
	const n = 1 << 16
	m := frame.Meta{Reasons: make([]frame.Reason, n), Lineage: make([]frame.Source, n)}
	for i := range m.Lineage {
		m.Lineage[i].Connector = fmt.Sprint(i) // distinct, so a merge would keep each
	}
	defs := []frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}}
	batches := map[string]*frame.Frame{
		"meta":   build(t, defs, nil).WithMeta(m),
		"schema": schemaVariants(t)["name"],
	}
	for name, batch := range batches {
		res := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				got, _ := frame.Collect(stream([]*frame.Frame{batch}, -1), frame.Limits{MaxBytes: 1024})
				if got.Status() != frame.StatusTruncated {
					b.Fatalf("status = %s", got.Status())
				}
			}
		})
		if got := res.AllocedBytesPerOp(); got > 16<<10 {
			t.Errorf("%s: rejecting the batch allocated %d bytes per Collect", name, got)
		}
	}
}

// TestMarshalJSONValueAndPointer checks that a Frame encodes the same as a
// value, a pointer, and inside slices, maps and structs: a pointer-receiver
// MarshalJSON made json.Marshal write {} for a Frame value.
func TestMarshalJSONValueAndPointer(t *testing.T) {
	f := sampleAllKinds(t)
	want, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	w := string(want)
	type holder struct {
		F frame.Frame
		P *frame.Frame
	}
	tests := map[string]struct {
		v    any
		want string
	}{
		"value":       {*f, w},
		"pointer":     {f, w},
		"value slice": {[]frame.Frame{*f}, "[" + w + "]"},
		"ptr slice":   {[]*frame.Frame{f}, "[" + w + "]"},
		"value map":   {map[string]frame.Frame{"a": *f}, `{"a":` + w + `}`},
		"ptr map":     {map[string]*frame.Frame{"a": f}, `{"a":` + w + `}`},
		"struct":      {holder{F: *f, P: f}, `{"F":` + w + `,"P":` + w + `}`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(tc.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}

	// Containers of frames decode back through UnmarshalJSON.
	var m map[string]frame.Frame
	if err := json.Unmarshal([]byte(tests["value map"].want), &m); err != nil {
		t.Fatal(err)
	}
	a := m["a"]
	frametest.Equal(t, &a, f)
	var s []frame.Frame
	if err := json.Unmarshal([]byte(tests["value slice"].want), &s); err != nil {
		t.Fatal(err)
	}
	frametest.Equal(t, &s[0], f)

	// Status encodes as its name as a value, a pointer and a map key.
	st := frame.StatusPartial
	for _, v := range []any{st, &st, map[frame.Status]int{st: 1}} {
		got, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(got, []byte(`"partial"`)) {
			t.Errorf("json.Marshal(%T) = %s", v, got)
		}
	}
}

// jsonCellFrame returns a frame whose json cells are objects and arrays with
// whitespace and characters encoding/json escapes.
func jsonCellFrame(t *testing.T) *frame.Frame {
	return build(t, []frame.FieldDef{{Name: "j", Type: frame.NullableOf(frame.JSON)}}, [][]any{
		{json.RawMessage(`{ "a" : [1, 2, {"b": "<&>"}], "c": {} }`)},
		{json.RawMessage(`[ "\u2028\u2029", "` + "\u2028\u2029" + `", "\u003c", [] ]`)},
		{json.RawMessage(" \"x\" ")},
		{nil},
		{json.RawMessage(`1.50`)},
	})
}

// TestJSONCellsRoundTripIndented checks that json cells survive every way
// encoding/json can write a frame: compact or indented, with or without
// HTML escaping. Indentation and escaping change the bytes of a json cell
// on the wire, so decoding must count them as the frame stores them.
func TestJSONCellsRoundTripIndented(t *testing.T) {
	f := jsonCellFrame(t)
	encode := func(indent, escape bool) func() ([]byte, error) {
		return func() ([]byte, error) {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			if indent {
				enc.SetIndent("", "\t")
			}
			enc.SetEscapeHTML(escape)
			err := enc.Encode(f)
			return buf.Bytes(), err
		}
	}
	for name, enc := range map[string]func() ([]byte, error){
		"Marshal":          func() ([]byte, error) { return json.Marshal(f) },
		"MarshalIndent":    func() ([]byte, error) { return json.MarshalIndent(f, "", "  ") },
		"Encoder":          encode(false, true),
		"Encoder indent":   encode(true, true),
		"Encoder noescape": encode(false, false),
		"Encoder both":     encode(true, false),
	} {
		t.Run(name, func(t *testing.T) {
			data, err := enc()
			if err != nil {
				t.Fatal(err)
			}
			var back frame.Frame
			if err := json.Unmarshal(data, &back); err != nil {
				t.Fatalf("%v\n%s", err, data)
			}
			if err := frametest.Diff(&back, f); err != nil {
				t.Fatal(err)
			}
			if back.Size() != f.Size() {
				t.Errorf("Size = %d, want %d", back.Size(), f.Size())
			}
		})
	}
}

// TestJSONCellsStoredCanonical checks that a json cell is stored as
// encoding/json writes a RawMessage: compacted, with <, >, &, U+2028 and
// U+2029 escaped. Size counts the stored form.
func TestJSONCellsStoredCanonical(t *testing.T) {
	f := jsonCellFrame(t)
	j, _ := f.Field("j")
	got := frame.Values[json.RawMessage](j)
	want := []string{
		`{"a":[1,2,{"b":"\u003c\u0026\u003e"}],"c":{}}`,
		`["\u2028\u2029","\u2028\u2029","\u003c",[]]`,
		`"x"`,
		``,
		`1.50`,
	}
	var size int64
	for i, w := range want {
		if string(got[i]) != w {
			t.Errorf("row %d = %s, want %s", i, got[i], w)
		}
		size += 24 + 1 + int64(len(w))
	}
	if f.Size() != size {
		t.Errorf("Size = %d, want %d", f.Size(), size)
	}
}

// TestConcatDisjointFieldsWithEmptyFrames checks that each frame's columns
// are cleared after use, empty frames included, so no value lands in a
// field the frame does not have.
func TestConcatDisjointFieldsWithEmptyFrames(t *testing.T) {
	def := func(name string) []frame.FieldDef {
		return []frame.FieldDef{{Name: name, Type: frame.Type{Kind: frame.Int64}}}
	}
	a := build(t, def("a"), [][]any{{int64(1)}})
	b := build(t, def("b"), nil)
	c := build(t, def("c"), [][]any{{int64(3)}})
	out, err := frame.Concat(a, b, a.Slice(0, 0), c)
	if err != nil {
		t.Fatal(err)
	}
	var got [][]any
	for r := range out.Len() {
		var row []any
		for _, f := range out.Fields() {
			row = append(row, f.Value(r))
		}
		got = append(got, row)
	}
	want := [][]any{{int64(1), nil, nil}, {nil, nil, int64(3)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}

// TestMergeMetaDedupsSourcesByInstant checks that sources fetched at the
// same instant are duplicates whatever the time's location or monotonic
// reading, as when frames come from different decoders or clocks.
func TestMergeMetaDedupsSourcesByInstant(t *testing.T) {
	now := time.Now() // has a monotonic reading
	src := frame.Source{Connector: "c", FetchedAt: now}
	inZone := src
	inZone.FetchedAt = now.In(time.FixedZone("x", 3600))
	stripped := src
	stripped.FetchedAt = now.Round(0).UTC()
	later := src
	later.FetchedAt = now.Add(time.Second)
	m := frame.MergeMeta(
		frame.Meta{Lineage: []frame.Source{src}},
		frame.Meta{Lineage: []frame.Source{inZone, stripped, later}},
	)
	if len(m.Lineage) != 2 || m.Lineage[0] != src || m.Lineage[1] != later {
		t.Errorf("lineage = %v, want the first source and the later one", m.Lineage)
	}
}
