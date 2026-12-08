package redact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
				// Counted, not timed: a walk over the leaves would
				// take 2^20 steps for each call.
				var w int64
				runBounded(t, func() {
					w = measure(func() {
						got = formatTest(in)
						attr = r.Attr(slog.Any("v", in))
					})
				})
				// The distinct types once, then a few steps a call.
				if w > 1_000 {
					t.Errorf("finding the cost of the key took %d steps", w)
				}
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
		Pattern:   `never`,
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

// TestHeaderBounded checks that Header shares one budget per call: a 1 MiB
// value repeated 10,000 times, under one key or across many, is scanned
// (or hashed) only while the budget lasts, and every value left gets the
// plain mask, keeping the keys and the number of values.
func TestHeaderBounded(t *testing.T) {
	var scanned atomic.Int64
	rules := DefaultRules()
	rules.Patterns = append(rules.Patterns, PatternRule{
		Name:      "count",
		Pattern:   `never`,
		Prefilter: func(s string) bool { scanned.Add(int64(len(s))); return false },
	})
	plain, err := New(rules)
	if err != nil {
		t.Fatal(err)
	}
	hashed, err := New(rules, WithHashKey([]byte("k")))
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 1<<20)
	values := make([]string, 10_000)
	for i := range values {
		values[i] = big
	}
	manyKeys := http.Header{}
	for i := range 10_000 {
		manyKeys["X-Big-"+strconv.Itoa(i)] = []string{big}
	}
	for _, tt := range []struct {
		name string
		r    *Redactor
		h    http.Header
	}{
		{"one key", plain, http.Header{"X-Big": values}},
		{"many keys", plain, manyKeys},
		{"sensitive hashed", hashed, http.Header{"Authorization": values}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scanned.Store(0)
			var got http.Header
			var bytes uint64
			runBounded(t, func() { bytes = allocBytes(func() { got = tt.r.Header(tt.h) }) })
			if n := scanned.Load(); n > 16<<20 {
				t.Errorf("scanned %d bytes", n)
			}
			// The copy of the header (string headers, slices and the
			// map) is linear in its entries. Value text is copied only to
			// hash it, for the about 10 MiB the budget allows.
			if bytes > 16<<20 {
				t.Errorf("allocated %d bytes", bytes)
			}
			if len(got) != len(tt.h) {
				t.Fatalf("got %d keys, want %d", len(got), len(tt.h))
			}
			masked := 0
			for k, vs := range tt.h {
				if len(got[k]) != len(vs) {
					t.Fatalf("key %s: got %d values, want %d", k, len(got[k]), len(vs))
				}
				for _, v := range got[k] {
					if v == Mask {
						masked++
					}
				}
			}
			if masked < 9_000 {
				t.Errorf("%d values masked plainly, want those past the budget", masked)
			}
		})
	}
	// Within the budget, Header is unchanged.
	h := http.Header{"Authorization": {"Basic dXNlcjpwYXNz"}, "Accept": {"application/json"}}
	if got := plain.Header(h); got["Accept"][0] != "application/json" || got["Authorization"][0] != Mask {
		t.Errorf("Header = %v", got)
	}
}

// userWrapper is an error type the formatter does not know that wraps
// another error and writes its message.
type userWrapper struct{ err error }

func (w userWrapper) Error() string { return "user: " + w.err.Error() }
func (w userWrapper) Unwrap() error { return w.err }

// selfWrapper is an error that wraps itself: its Error method never
// returns.
type selfWrapper struct{}

func (s selfWrapper) Error() string { return "self: " + s.Unwrap().Error() }
func (selfWrapper) Unwrap() error   { return selfWrapper{} }

// TestErrorWrappersBounded checks that an error that wraps others is not
// asked for its message when that message would hold an unbounded number
// of wrapped messages: an errors.Join tree whose Error method writes 2^60
// messages, wrapped by a standard library error that writes its message
// after fields of its own, or by an unknown wrapper. (An error made by
// fmt.Errorf with %w makes its message when it is made, so one wrapping
// that tree cannot be made at all.)
func TestErrorWrappersBounded(t *testing.T) {
	join := sharedJoin(60)
	r := newDefault(t)
	h := slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), r))
	for name, err := range map[string]error{
		"path":         &fs.PathError{Op: "open", Path: "/x", Err: join},
		"link":         &os.LinkError{Op: "link", Old: "a", New: "b", Err: join},
		"syscall":      os.NewSyscallError("read", join),
		"url":          &url.Error{Op: "Get", URL: "http://h/", Err: join},
		"op":           &net.OpError{Op: "dial", Net: "tcp", Err: join},
		"user":         userWrapper{join},
		"user of path": userWrapper{&fs.PathError{Op: "open", Path: "/x", Err: join}},
		"path of user": &fs.PathError{Op: "open", Path: "/x", Err: userWrapper{join}},
		"fmt of path":  fmt.Errorf("ctx: %w", &fs.PathError{Op: "open", Path: "/x", Err: userWrapper{errors.New("leaf")}}),
		"self":         selfWrapper{},
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			var bytes uint64
			runBounded(t, func() {
				bytes = allocBytes(func() {
					got = r.Error(err)
					r.Attr(slog.Any("err", err))
					h.Info("m", "err", err)
				})
			})
			if name == "fmt of path" {
				if got != err.Error() {
					t.Errorf("Error = %q, want %q", got, err.Error())
				}
				return
			}
			if !strings.Contains(got, Mask) || len(got) > 2*maxFormatLen {
				t.Errorf("Error = %.200q (%d bytes)", got, len(got))
			}
			if bytes > 64<<20 {
				t.Errorf("allocated %d bytes", bytes)
			}
		})
	}
}

// TestErrorWrappersText checks that the standard library wrappers the
// formatter writes itself, and unknown wrappers whose wrapped errors fit
// in the budget, are written as their Error methods write them.
func TestErrorWrappersText(t *testing.T) {
	leaf := errors.New("boom")
	small := errors.Join(leaf, errors.New("bang"))
	addr := &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 80}
	for _, err := range []error{
		&fs.PathError{Op: "open", Path: "/etc/x", Err: small},
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: leaf},
		os.NewSyscallError("read", leaf),
		&url.Error{Op: "Get", URL: "http://h/\"q\"\x01", Err: leaf},
		&net.OpError{Op: "dial", Net: "tcp", Addr: addr, Err: leaf},
		&net.OpError{Op: "read", Net: "tcp", Source: addr, Addr: addr, Err: leaf},
		&net.OpError{Op: "read", Err: leaf},
		(*net.OpError)(nil),
		userWrapper{&fs.PathError{Op: "open", Path: "/x", Err: small}},
		fmt.Errorf("a: %w", &fs.PathError{Op: "open", Path: "/x", Err: leaf}),
		fmt.Errorf("a: %w, %w", leaf, small),
		userWrapper{sharedJoin(10)}, // 1,024 messages fit
	} {
		if got := formatTest(err); got != err.Error() {
			t.Errorf("format(%T) = %.200q, want %.200q", err, got, err.Error())
		}
	}
	// A nil wrapped error, whose Error method panics, is masked.
	for _, err := range []error{&fs.PathError{Op: "open"}, &url.Error{Op: "Get"}, (*fs.PathError)(nil)} {
		if got := formatTest(err); !strings.Contains(got, Mask) {
			t.Errorf("format(%#v) = %q, want it masked", err, got)
		}
	}
}

// TestOversizedKeysNotForwarded checks that an attribute whose key costs
// more than the budget left is not passed on with its key: eight
// attributes sharing a 16 MiB key make little output.
func TestOversizedKeysNotForwarded(t *testing.T) {
	r := newDefault(t)
	key := strings.Repeat("k", 16<<20)
	attrs := make([]any, 8)
	for i := range attrs {
		attrs[i] = slog.Int(key, i)
	}
	var buf bytes.Buffer
	h := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
	runBounded(t, func() {
		h.Info("m", attrs...)
		h.With(attrs...).Info("m")
		h.WithGroup("password").Info("m", attrs...)
		h.Info("m", slog.Group("g", attrs...))
	})
	if buf.Len() > 1<<20 {
		t.Errorf("handler wrote %d bytes", buf.Len())
	}
	if got := r.Attr(slog.Int(key, 1)); got.Key != Mask || got.Value.String() != Mask {
		t.Errorf("Attr kept a %d-byte key", len(got.Key))
	}
}

// TestLongMapKeysCharged checks that the bytes of string keys, which
// sorting compares, are charged before sorting: a map whose keys share a
// 4 MiB prefix, logged by 10,000 attributes, is not sorted for each.
func TestLongMapKeysCharged(t *testing.T) {
	prefix := strings.Repeat("p", 4<<20)
	type key struct{ S string }
	strs := map[string]int{}
	structs := map[key]int{}
	anys := map[any]int{}
	for i := range 8 {
		s := prefix + strconv.Itoa(i)
		strs[s], structs[key{s}], anys[s] = i, i, i
	}
	r := newDefault(t)
	for name, m := range map[string]any{"string": strs, "struct": structs, "any": anys} {
		t.Run(name, func(t *testing.T) {
			attrs := make([]slog.Attr, 10_000)
			for i := range attrs {
				attrs[i] = slog.Any("m", m)
			}
			g := slog.Attr{Key: "g", Value: slog.GroupValue(attrs...)}
			var w int64
			runBounded(t, func() { w = measure(func() { r.Attr(g) }) })
			// Sorting the keys once would compare their 4 MiB
			// prefixes; masking the map compares none.
			if w > 1<<20 {
				t.Errorf("Attr did %d bytes of work", w)
			}
			if got := formatTest(m); got != Mask {
				t.Errorf("format = %.100q", got)
			}
		})
	}
	// Short string keys are still written in order.
	if got := formatTest(map[string]int{"b": 2, "a": 1}); got != "map[a:1 b:2]" {
		t.Errorf("format = %q", got)
	}
}

// panicError is an error whose Error method panics.
type panicError struct{}

func (panicError) Error() string { panic("boom") }

// TestCutTextMasked checks that text with a part the formatter could not
// write (here a panic or a function) is not passed on at all: the parts
// written hold a PEM header and body whose footer was cut, which the
// private-key rule, needing the footer, would not match.
func TestCutTextMasked(t *testing.T) {
	const body = "MIIEsecretbodyline"
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + body + "\n"
	err := errors.Join(errors.New(pem), panicError{})
	val := struct {
		Key  string
		Tail func()
	}{pem, nil}
	for _, rd := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		if got := rd.Error(err); got != Mask {
			t.Errorf("Error = %q, want %q", got, Mask)
		}
		for _, v := range []any{err, val} {
			if got := rd.Attr(slog.Any("v", v)).Value.String(); got != Mask {
				t.Errorf("Attr(%T) = %q, want %q", v, got, Mask)
			}
		}
		var buf bytes.Buffer
		slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), rd)).Info("m", "err", err, "v", val)
		if strings.Contains(buf.String(), body) {
			t.Errorf("handler output holds the key body: %s", buf.String())
		}
	}
}

// nilChildWrapper is an unknown error type whose Unwrap method returns
// child, which may be a typed nil pointer.
type nilChildWrapper struct{ child error }

func (w nilChildWrapper) Error() string { return "outer" }
func (w nilChildWrapper) Unwrap() error { return w.child }

// TestTypedNilWrappedErrors checks that a typed nil pointer of a standard
// library wrapper type, wherever it is reached (returned by an Unwrap
// method, wrapped by a standard wrapper, or held by errors.Join), is
// masked without a panic, through Error, Attr and the handler.
func TestTypedNilWrappedErrors(t *testing.T) {
	nils := []error{
		(*fs.PathError)(nil),
		(*os.LinkError)(nil),
		(*os.SyscallError)(nil),
		(*url.Error)(nil),
		(*net.OpError)(nil),
	}
	r := newDefault(t)
	var buf bytes.Buffer
	h := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
	for _, n := range nils {
		for _, err := range []error{
			nilChildWrapper{n},
			userWrapper{nilChildWrapper{n}},
			&fs.PathError{Op: "open", Path: "/x", Err: n},
			&url.Error{Op: "Get", URL: "http://h/", Err: n},
			errors.Join(errors.New("a"), n),
		} {
			var got, attr string
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("%T around %T: panic %v", err, n, p)
					}
				}()
				got = r.Error(err)
				attr = r.Attr(slog.Any("err", err)).Value.String()
				h.Info("m", "err", err)
			}()
			// A nil *net.OpError's Error method writes "<nil>", and the
			// formatter does too where it writes the error itself.
			if _, op := n.(*net.OpError); op && strings.HasSuffix(got, "<nil>") && attr == got {
				continue
			}
			if got != Mask || attr != Mask {
				t.Errorf("%T around %T: Error = %q, Attr = %q; want %q", err, n, got, attr, Mask)
			}
		}
	}
}

// TestOversizedGroupNamesNotForwarded checks that a group name, from
// WithGroup or a group attribute, gets the same protection as a key: one
// that costs more than the budget is not passed on, so the next handler
// does not write it with every record.
func TestOversizedGroupNamesNotForwarded(t *testing.T) {
	r := newDefault(t)
	name := strings.Repeat("g", 16<<20)
	var buf bytes.Buffer
	h := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
	runBounded(t, func() {
		g := h.WithGroup(name)
		for range 8 {
			g.Info("m", "k", "password=hunter2")
		}
		h.Info("m", slog.Group(name, "k", 1))
		h.With(slog.Group(name, "k", 1)).Info("m")
	})
	if buf.Len() > 1<<20 || strings.Contains(buf.String(), "hunter2") {
		t.Errorf("handler wrote %d bytes: %.300s", buf.Len(), buf.String())
	}
	if got := r.Attr(slog.Group(name, "k", 1)); got.Key != Mask {
		t.Errorf("Attr kept a %d-byte group name", len(got.Key))
	}
	if got := formatTest(slog.Group(name, "k", 1)); len(got) > 1<<10 {
		t.Errorf("format wrote %d bytes", len(got))
	}
	// A short sensitive group name still masks its attributes.
	buf.Reset()
	h.WithGroup("password").Info("m", "k", "v")
	if !strings.Contains(buf.String(), `"password":{"k":"[redacted]"}`) {
		t.Errorf("handler wrote %s", buf.String())
	}
}

// TestHeaderSortCharged checks that sorting header names is charged to the
// budget, a visit per comparison and one more per KiB compared: a header
// with more names than the budget can sort has every value masked, unread,
// and keeps its names and value counts.
func TestHeaderSortCharged(t *testing.T) {
	r := newDefault(t)
	prefix := strings.Repeat("p", 512)
	for name, h := range map[string]http.Header{
		"many names":  {},
		"long prefix": {},
	} {
		for i := range 5_000 {
			n := "X-" + strconv.Itoa(i)
			if name == "long prefix" {
				n = prefix + n
			}
			h[n] = []string{"x", "y"}
		}
		t.Run(name, func(t *testing.T) {
			var got http.Header
			var w int64
			runBounded(t, func() { w = measure(func() { got = r.Header(h) }) })
			// The names are not sorted at all, nor the values read.
			if w > 4<<10 {
				t.Errorf("Header did %d bytes of work", w)
			}
			if len(got) != len(h) {
				t.Fatalf("got %d names, want %d", len(got), len(h))
			}
			for k, vs := range h {
				if len(got[k]) != len(vs) || got[k][0] != Mask || got[k][1] != Mask {
					t.Fatalf("%s: got %q", k, got[k])
				}
			}
		})
	}
	// A header of usual size is sorted and redacted.
	h := http.Header{"B": {"x"}, "A": {"y"}, "Authorization": {"Bearer abc"}}
	if got := r.Header(h); got["A"][0] != "y" || got["B"][0] != "x" || got["Authorization"][0] != Mask {
		t.Errorf("Header = %v", got)
	}
}

// TestRuleOrderIndependent checks that the limit on searching again inside
// replaced values does not make the result depend on the order of the
// rules. Rule k searches again many times inside a long run of "k=", at a
// cost a little under the limit; rule q searches once, at a cost of about
// the length of the text. A count shared by both rules and checked before
// each search was passed only when q's search came last, so one order
// masked the whole text and the other did not.
func TestRuleOrderIndependent(t *testing.T) {
	// Parallel: it measures no allocations or time, and only CPU-bound
	// tests that do not run alongside the tests that do.
	t.Parallel()
	k := PatternRule{Name: "k", Pattern: `k=(\S+)`}
	q := PatternRule{Name: "q", Pattern: `q=(\S+)`}
	kq, err := New(Rules{Patterns: []PatternRule{k, q}})
	if err != nil {
		t.Fatal(err)
	}
	qk, err := New(Rules{Patterns: []PatternRule{q, k}})
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("y", 100_000)
	for _, j := range []int{10, 850, 875, 900, 5_000} {
		s := "q=v " + filler + " " + strings.Repeat("k=", j) + "v"
		a, b := kq.String(s), qk.String(s)
		if a != b {
			t.Errorf("j=%d: order k,q gives %.40q (%d bytes), q,k gives %.40q (%d bytes)", j, a, len(a), b, len(b))
		}
		if again := kq.String(a); again != a {
			t.Errorf("j=%d: not idempotent", j)
		}
	}
}

// headerOf returns a header with names X-0 to X-(n-1), each with one value,
// inserted in the order given by perm.
func headerOf(perm []int) http.Header {
	h := make(http.Header, len(perm))
	for _, i := range perm {
		h["X-"+strconv.Itoa(i)] = []string{"v" + strconv.Itoa(i)}
	}
	return h
}

// TestHeaderDeterministicNearLimit checks that the same header, built in
// many insertion orders and so iterated in many orders, gives the same
// result near the budget limit, and that redacting it again changes
// nothing: the cost of sorting names is decided before sorting, from the
// names alone, not counted comparison by comparison in whatever order the
// sort meets them.
func TestHeaderDeterministicNearLimit(t *testing.T) {
	// Parallel: it measures no allocations or time, and only CPU-bound
	// tests that do not run alongside the tests that do.
	t.Parallel()
	r := newDefault(t)
	rng := rand.New(rand.NewPCG(1, 2))
	for n := 600; n <= 1_100; n += 20 {
		var first http.Header
		for try := range 20 {
			perm := rng.Perm(n)
			if try == 0 {
				slices.Sort(perm)
			}
			got := r.Header(headerOf(perm))
			if first == nil {
				first = got
				if again := r.Header(got); !reflect.DeepEqual(again, got) {
					t.Fatalf("n=%d: redacting again changed the header", n)
				}
				continue
			}
			if !reflect.DeepEqual(got, first) {
				t.Fatalf("n=%d: insertion order %d changed the result", n, try)
			}
		}
	}
}

// TestMapKeyCostDeterministic checks that a map whose key cost depends on
// the values of its keys is charged as a whole before any key is: whether
// it is masked, and the budget left after it, do not depend on the order
// map iteration gives the keys.
func TestMapKeyCostDeterministic(t *testing.T) {
	m := map[any]int{}
	for i := range 40 {
		m[strings.Repeat("k", 1<<10*(i%5))+strconv.Itoa(i)] = i
	}
	in := []any{m, "after"}
	for left := 1; left < 200; left++ {
		var first string
		var firstLeft int
		for try := range 10 {
			b := budget{left: left}
			got, _ := formatAny(in, &b, 0)
			if try == 0 {
				first, firstLeft = got, b.left
			} else if got != first || b.left != firstLeft {
				t.Fatalf("left=%d: got %.80q (left %d), then %.80q (left %d)", left, first, firstLeft, got, b.left)
			}
		}
	}
}

// FuzzHeader checks that Header gives the same result whatever the order
// in which the header was built, and for rules in reverse order, and that
// redacting its result again changes nothing.
func FuzzHeader(f *testing.F) {
	f.Add("Authorization", "Bearer abcdefgh12345678", uint16(3))
	f.Add("X-Data", "password=hunter2", uint16(900))
	f.Add("[redacted]", "[redacted:0123abcd]x", uint16(1_000))
	f.Add(strings.Repeat("n", 2000), "v", uint16(400))
	r := newDefault(f)
	rules := DefaultRules()
	slices.Reverse(rules.Patterns)
	slices.Reverse(rules.Keys)
	rev, err := New(rules)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, name, value string, count uint16) {
		n := int(count % 1_500)
		build := func(order []int) http.Header {
			h := make(http.Header, n+1)
			h[name] = []string{value, value + "2"}
			for _, i := range order {
				h[name+"-"+strconv.Itoa(i)] = []string{value}
			}
			return h
		}
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		got := r.Header(build(order))
		slices.Reverse(order)
		if again := r.Header(build(order)); !reflect.DeepEqual(again, got) {
			t.Fatalf("insertion order changed the result")
		}
		if again := rev.Header(build(order)); !reflect.DeepEqual(again, got) {
			t.Fatalf("rule order changed the result")
		}
		if again := r.Header(got); !reflect.DeepEqual(again, got) {
			t.Fatalf("redacting again changed the result")
		}
	})
}

// bigWrapper is an error with value receivers and a 1 MiB value: each call
// of Error or Unwrap through the error interface copies 1 MiB.
type bigWrapper struct {
	pad   [1 << 20]byte
	err   error
	calls *atomic.Int64
}

func (w bigWrapper) Error() string { w.calls.Add(1); return "big" + string(w.pad[:1]) }
func (w bigWrapper) Unwrap() error { w.calls.Add(1); return w.err }

// TestLargeErrorReceiversCharged checks that every call of Error or Unwrap
// on a large value-receiver error is charged for the copy of its
// receiver, one visit per KiB, before the call: a 1 MiB wrapper reached on
// thousands of paths of a shared errors.Join tree was unwrapped once per
// path, gigabytes of copying, while each path cost one visit. The tree
// is reached at the top, through a pointer (whose value Interface copies
// too), and inside a slice, through Error, Attr and the handler.
func TestLargeErrorReceiversCharged(t *testing.T) {
	var calls atomic.Int64
	var shared error = bigWrapper{err: errors.New("leaf"), calls: &calls}
	for range 13 { // 8,192 paths to the wrapper
		shared = errors.Join(shared, shared)
	}
	top := bigWrapper{err: shared, calls: &calls}
	r := newDefault(t)
	// Each call copies 1 MiB, so costs about 1,024 visits: about ten
	// fit in the budget of one top-level call.
	const most = maxVisits/1024 + 2
	for name, run := range map[string]func(){
		"Error":        func() { r.Error(top) },
		"Error joined": func() { r.Error(shared) },
		"Attr pointer": func() { r.Attr(slog.Any("e", &top)) },
		"Attr slice":   func() { r.Attr(slog.Any("e", []error{top, top, top})) },
		"handler": func() {
			h := NewHandler(slog.NewTextHandler(io.Discard, nil), r)
			rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
			rec.AddAttrs(slog.Any("e", top), slog.Any("f", shared))
			if err := h.Handle(context.Background(), rec); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls.Store(0)
			runBounded(t, run)
			if n := calls.Load(); n > most {
				t.Errorf("%d calls copied a 1 MiB receiver, want at most %d", n, most)
			}
		})
	}
}

// panicAddr is a net.Addr whose String method panics.
type panicAddr struct{}

func (panicAddr) Network() string { return "tcp" }
func (panicAddr) String() string  { panic("addr") }

// TestWrappedStdErrorFieldsCounted checks that the text of every field
// that the Error method of a standard library error writes is counted
// before a wrapper from outside the standard library is asked for its
// message: an oversized value in any one of them, reached on many paths
// of a shared errors.Join tree, must give the mask without the message
// being made once per path. The fields of a *net.OpError were listed by
// hand and its Source and Addr, a net.Addr whose String method is user
// code, were left out; a *net.DNSError, *strconv.NumError and
// *exec.Error were not counted at all.
func TestWrappedStdErrorFieldsCounted(t *testing.T) {
	big := strings.Repeat("x", 2*maxFormatLen)
	addr := &net.UnixAddr{Name: big, Net: "unix"}
	small := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
	inner := errors.New("inner")
	cases := map[string]error{
		"PathError.Op":        &fs.PathError{Op: big, Path: "p", Err: inner},
		"PathError.Path":      &fs.PathError{Op: "open", Path: big, Err: inner},
		"LinkError.Op":        &os.LinkError{Op: big, Old: "a", New: "b", Err: inner},
		"LinkError.Old":       &os.LinkError{Op: "link", Old: big, New: "b", Err: inner},
		"LinkError.New":       &os.LinkError{Op: "link", Old: "a", New: big, Err: inner},
		"SyscallError":        &os.SyscallError{Syscall: big, Err: inner},
		"url.Error.Op":        &url.Error{Op: big, URL: "u", Err: inner},
		"url.Error.URL":       &url.Error{Op: "Get", URL: big, Err: inner},
		"OpError.Op":          &net.OpError{Op: big, Err: inner},
		"OpError.Net":         &net.OpError{Op: "dial", Net: big, Err: inner},
		"OpError.Source":      &net.OpError{Op: "dial", Source: addr, Addr: small, Err: inner},
		"OpError.Addr":        &net.OpError{Op: "dial", Addr: addr, Err: inner},
		"OpError.Addr panics": &net.OpError{Op: "dial", Addr: panicAddr{}, Err: inner},
		"DNSError.Err":        &net.DNSError{Err: big, Name: "n", UnwrapErr: inner},
		"DNSError.Name":       &net.DNSError{Err: "e", Name: big, UnwrapErr: inner},
		"DNSError.Server":     &net.DNSError{Err: "e", Name: "n", Server: big, UnwrapErr: inner},
		"AddrError.Err":       &net.AddrError{Err: big, Addr: "a"},
		"AddrError.Addr":      &net.AddrError{Err: "e", Addr: big},
		"ParseError.Type":     &net.ParseError{Type: big, Text: "t"},
		"ParseError.Text":     &net.ParseError{Type: "IP address", Text: big},
		"NumError.Func":       &strconv.NumError{Func: big, Num: "1", Err: inner},
		"NumError.Num":        &strconv.NumError{Func: "Atoi", Num: big, Err: inner},
		"exec.Error.Name":     &exec.Error{Name: big, Err: inner},
	}
	r := newDefault(t)
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			shared := e
			for range 6 { // 64 paths
				shared = errors.Join(shared, shared)
			}
			in := userWrapper{err: shared}
			for kind, run := range map[string]func() string{
				"Error": func() string { return r.Error(in) },
				"Attr":  func() string { return r.Attr(slog.Any("e", in)).Value.String() },
				"top":   func() string { return r.Error(userWrapper{err: e}) },
				"slice": func() string { return r.Attr(slog.Any("e", []error{in})).Value.String() },
			} {
				var got string
				n := allocBytes(func() { got = run() })
				if !strings.Contains(got, Mask) {
					t.Errorf("%s: got %.40q..., want the mask", kind, got)
				}
				// The oversized value is read, and may be copied,
				// a few times; the message is not made per path.
				if n > 16*maxFormatLen {
					t.Errorf("%s: allocated %d MiB", kind, n>>20)
				}
			}
		})
	}
}

// TestTimeZoneNameBounded checks that a time is bounded by the length of
// its zone name before its text is made: time.FixedZone takes any name,
// and the String method of a time writes it. A sensitive slog.Time,
// hashed, and a time.Time inside a value or a pointer to one were each
// formatted in full, then found too long and masked without the budget
// being charged, so a record of a few hundred such attributes made
// gigabytes of text.
func TestTimeZoneNameBounded(t *testing.T) {
	zone := time.FixedZone(strings.Repeat("z", 2*maxFormatLen), 3600)
	tm := time.Date(2026, 1, 2, 3, 4, 5, 6, zone)
	type holder struct{ T time.Time }
	hashed := newDefault(t, WithHashKey([]byte("k")))
	plain := newDefault(t)
	const n = 200
	for name, tt := range map[string]struct {
		r *Redactor
		a slog.Attr
	}{
		"sensitive time":    {hashed, slog.Time("password", tm)},
		"sensitive any":     {hashed, slog.Any("password", tm)},
		"sensitive field":   {hashed, slog.Any("password", holder{tm})},
		"sensitive pointer": {hashed, slog.Any("password", &tm)},
		"field":             {plain, slog.Any("v", holder{tm})},
		"pointer":           {plain, slog.Any("v", &tm)},
		"slice":             {plain, slog.Any("v", []time.Time{tm})},
	} {
		t.Run(name, func(t *testing.T) {
			attrs := make([]any, n)
			for i := range attrs {
				attrs[i] = tt.a
			}
			var got slog.Attr
			bytes := allocBytes(func() { got = tt.r.Attr(slog.Group("g", attrs...)) })
			if s := got.Value.String(); strings.Contains(s, "zzzz") {
				t.Errorf("zone name passed on: %.80q", s)
			}
			// The name is never copied: the attributes cost little.
			if bytes > 16*maxFormatLen {
				t.Errorf("%d attributes allocated %d MiB", n, bytes>>20)
			}
		})
	}
	// A time with a short zone name is written as its String method
	// writes it, in a value or hashed.
	short := time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("ABC", 3600))
	if got, want := formatTest(holder{short}), "{T:"+short.String()+"}"; got != want {
		t.Errorf("format = %q, want %q", got, want)
	}
	if got, want := formatTest(&short), short.String(); got != want {
		t.Errorf("format = %q, want %q", got, want)
	}
	if got := hashed.Attr(slog.Time("password", short)).Value.String(); got != hashed.mask(short.String()) {
		t.Errorf("hashed time = %q", got)
	}
}
