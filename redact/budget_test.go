package redact

import (
	"io"
	"log/slog"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// The tests in this file check that work and memory that grow with the
// input are charged to the shared traversal budget before they are spent,
// so a value shared by many attributes, or a type with many leaves, cannot
// make one call do much more work than the budget allows.

// allocBytes returns the number of bytes allocated on the heap while f
// runs. No test in the package runs in parallel, so the count is f's.
func allocBytes(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// nestedKeyType returns a comparable struct type of n levels, each with two
// fields of the level below, ending in [0]float64: it takes no bytes but
// has 2^n leaves. Neither the compiler nor reflect.StructOf builds such a
// type in time linear in n in general (its name alone doubles with each
// level); a leaf that is not plain memory keeps StructOf linear, so n is
// bounded by the length of the name.
func nestedKeyType(n int) reflect.Type {
	t := reflect.TypeFor[[0]float64]()
	for range n {
		t = reflect.StructOf([]reflect.StructField{{Name: "A", Type: t}, {Name: "B", Type: t}})
	}
	return t
}

// TestMapKeyTypeWalkIsLinear checks that the cost of a map key type is
// found in time linear in its distinct types, not in its leaves, and that
// a key type with more leaves than the budget masks the map, even when the
// key takes no bytes and the map has one entry.
func TestMapKeyTypeWalkIsLinear(t *testing.T) {
	r := newDefault(t)
	zero := nestedKeyType(20) // 2^20 leaves
	// The same leaves after an interface field, whose cost depends on the
	// value it holds.
	withAny := reflect.StructOf([]reflect.StructField{{Name: "I", Type: reflect.TypeFor[any]()}, {Name: "N", Type: zero}})
	for _, kt := range []reflect.Type{zero, withAny} {
		m := reflect.MakeMap(reflect.MapOf(kt, reflect.TypeFor[int]()))
		m.SetMapIndex(reflect.New(kt).Elem(), reflect.ValueOf(1))
		for _, in := range []any{m.Interface(), map[any]int{reflect.New(kt).Elem().Interface(): 1}} {
			t.Run(kt.Field(0).Name+"/"+reflect.TypeOf(in).Key().Kind().String(), func(t *testing.T) {
				var got string
				var attr slog.Attr
				// Walking 2^20 leaves takes about 40ms: 500 calls would
				// take 20s.
				runBounded(t, func() {
					for range 500 {
						got = formatTest(in)
						attr = r.Attr(slog.Any("v", in))
					}
				})
				if got != Mask || attr.Value.String() != Mask {
					t.Errorf("format = %.200q, Attr = %.200q; want %q", got, attr.Value, Mask)
				}
			})
		}
	}
	// Small nested keys are still written.
	type k struct{ A, B struct{ C, D struct{} } }
	if got := formatTest(map[k]int{{}: 1}); got != "map[{A:{C:{} D:{}} B:{C:{} D:{}}}:1]" {
		t.Errorf("format = %q", got)
	}
}

// countAttrs returns the number of attributes in v, counting nested
// groups, and the deepest level of groups.
func countAttrs(v slog.Value) (n, depth int) {
	if v.Kind() != slog.KindGroup {
		return 0, 0
	}
	for _, a := range v.Group() {
		c, d := countAttrs(a.Value)
		n += 1 + c
		depth = max(depth, d+1)
	}
	return n, depth
}

// wideSharedGroup returns a group of n attributes whose first attribute
// is the group itself, and the others filler.
func wideSharedGroup(n int, filler slog.Attr) slog.Value {
	attrs := make([]slog.Attr, n)
	g := slog.GroupValue(attrs...) // shares attrs
	attrs[0] = slog.Attr{Key: "self", Value: g}
	for i := 1; i < n; i++ {
		attrs[i] = filler
	}
	return g
}

// TestWideSharedGroupBounded checks that copying a group is charged to the
// budget as its attributes are allocated: a wide group that holds itself
// is not copied whole at every level, and once the budget is spent the
// rest of a group is one masked attribute, not a copy of every sibling.
func TestWideSharedGroupBounded(t *testing.T) {
	r := newDefault(t)
	h := slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), r))
	for _, filler := range []slog.Attr{slog.Int("n", 1), {}} {
		a := slog.Attr{Key: "v", Value: wideSharedGroup(10_000, filler)}
		var got slog.Attr
		var bytes, hbytes uint64
		runBounded(t, func() {
			bytes = allocBytes(func() { got = r.Attr(a) })
			hbytes = allocBytes(func() { h.Info("m", a) })
		})
		n, depth := countAttrs(got.Value)
		if n > maxVisits+2*maxDepth+2 || depth > maxDepth+2 {
			t.Errorf("filler %v: Attr returned %d attributes, %d deep", filler, n, depth)
		}
		// About 10,000 attributes of 40 bytes, twice over for append
		// growth; the old code copied the group at every level.
		if bytes > 2<<20 || hbytes > 8<<20 {
			t.Errorf("filler %v: Attr allocated %d bytes, the handler %d", filler, bytes, hbytes)
		}
		// The deepest group ends with one masked attribute for the rest.
		last := got.Value
		for last.Group()[0].Value.Kind() == slog.KindGroup {
			last = last.Group()[0].Value
		}
		if grp := last.Group(); grp[len(grp)-1].String() != Mask+"="+Mask {
			t.Errorf("filler %v: deepest group ends with %v", filler, grp[len(grp)-1])
		}
	}
}

// largeValuer is a large value with a value-receiver LogValue method, so
// each call copies it.
type largeValuer [1 << 20]byte

var largeValuerCalls atomic.Int64

func (largeValuer) LogValue() slog.Value {
	largeValuerCalls.Add(1)
	return slog.StringValue("x")
}

// TestLargeLogValuerCharged checks that a LogValue call on a large value,
// which copies it, is charged one visit per KiB, like Error and String,
// whether the value or a pointer to it is logged.
func TestLargeLogValuerCharged(t *testing.T) {
	r := newDefault(t)
	hashed := newDefault(t, WithHashKey([]byte("k")))
	h := slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), r))
	for _, lv := range []slog.LogValuer{largeValuer{}, &largeValuer{}} {
		attrs := make([]any, 5_000)
		for i := range attrs {
			attrs[i] = slog.Any("k", lv)
		}
		group := slog.Group("g", attrs...)
		for name, f := range map[string]func(){
			"attr":      func() { r.Attr(group) },
			"handler":   func() { h.Info("m", attrs...) },
			"with":      func() { h.With(attrs...) },
			"sensitive": func() { hashed.Attr(slog.Group("password", attrs...)) },
			"format":    func() { formatTest(group) },
		} {
			largeValuerCalls.Store(0)
			runBounded(t, f)
			if n := largeValuerCalls.Load(); n > maxVisits>>10+1 {
				t.Errorf("%T/%s: LogValue called %d times", lv, name, n)
			}
		}
	}
}

// TestSharedTextCharged checks that text whose length depends on the
// input (strings, keys, formatted values) is charged to the budget, one
// visit per KiB, so a value shared by many attributes is not scanned or
// copied again for each of them.
func TestSharedTextCharged(t *testing.T) {
	var scanned atomic.Int64
	rules := DefaultRules()
	rules.Patterns = append(rules.Patterns, PatternRule{
		Name:      "count",
		Regexp:    regexp.MustCompile(`never`),
		Prefilter: func(s string) bool { scanned.Add(int64(len(s))); return false },
	})
	r, err := New(rules)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 1<<20-16)
	for name, a := range map[string]slog.Attr{
		"string": slog.String("k", big),
		"any":    slog.Any("k", struct{ S string }{big}),
		"key":    slog.Int(big, 1),
	} {
		attrs := make([]slog.Attr, 10_000)
		for i := range attrs {
			attrs[i] = a
		}
		g := slog.Attr{Key: "g", Value: slog.GroupValue(attrs...)}
		scanned.Store(0)
		var bytes uint64
		runBounded(t, func() { bytes = allocBytes(func() { r.Attr(g) }) })
		if n := scanned.Load(); n > 16<<20 {
			t.Errorf("%s: scanned %d bytes", name, n)
		}
		if bytes > 64<<20 {
			t.Errorf("%s: allocated %d bytes", name, bytes)
		}
	}
}

// TestSharedMapValuesCharged checks that copying the entries of a map,
// which reflect does for each key and value, is charged one visit per
// KiB copied.
func TestSharedMapValuesCharged(t *testing.T) {
	m := map[int][64 << 10]byte{1: {}}
	in := make([]any, 10_000)
	for i := range in {
		in[i] = m
	}
	var got string
	var bytes uint64
	runBounded(t, func() { bytes = allocBytes(func() { got = formatTest(in) }) })
	if bytes > 32<<20 || !strings.Contains(got, Mask) {
		t.Errorf("format allocated %d bytes; masked %v", bytes, strings.Contains(got, Mask))
	}
}
