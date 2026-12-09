package redact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The tests in this file check two properties of every entry point:
//
//   - redacting a result again changes nothing, whatever its shape and
//     however close the first call came to the budget: the second call
//     never costs more than the first, so it never masks what the first
//     kept;
//   - work that grows with the input (copying, comparing and scanning
//     text) is charged to the budget before it is done, and a charge that
//     fails spends the budget, so everything after it fails closed.

// growRedactor returns a Redactor whose one rule masks every "x": "x x"
// becomes "[redacted] [redacted]", 5.5 times as long, so a result costs
// more to read than its input.
func growRedactor(t testing.TB, opts ...Option) *Redactor {
	t.Helper()
	r, err := New(Rules{
		Keys:     []KeyRule{{Name: "password", Class: ClassSecret}},
		Patterns: []PatternRule{{Name: "x", Class: ClassSecret, Pattern: `x`}},
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// growing returns n KiB of "x x x ...".
func growing(n int) string {
	return strings.Repeat("x ", n<<9)
}

// longFieldsValue returns a struct value of n string fields, each with a
// name and a value of almost 1 KiB: each field is one visit to write, but
// almost 2 KiB of text.
func longFieldsValue(n int) any {
	fields := make([]reflect.StructField, n)
	for i := range fields {
		name := fmt.Sprintf("F%04d", i) + strings.Repeat("a", 1018)
		fields[i] = reflect.StructField{Name: name, Type: reflect.TypeFor[string]()}
	}
	v := reflect.New(reflect.StructOf(fields)).Elem()
	for i := range n {
		v.Field(i).SetString(strings.Repeat("v", 1023))
	}
	return v.Interface()
}

// TestAttrIdempotent checks that Attr(Attr(a)) equals Attr(a) for values
// whose result is longer than the input (strings and error messages with
// many short matches), formatted values whose text costs more to read
// than to write, LogValuers, nested groups, masks and sensitive keys, with
// and without a hash key, near the budget limit and past it.
func TestAttrIdempotent(t *testing.T) {
	// Parallel: it measures no allocations or time, and only CPU-bound
	// tests that do not run alongside the tests that do.
	t.Parallel()
	group := func(n int, v func(i int) slog.Value) slog.Attr {
		attrs := make([]any, n)
		for i := range attrs {
			attrs[i] = slog.Attr{Key: "k" + strconv.Itoa(i), Value: v(i)}
		}
		return slog.Group("g", attrs...)
	}
	// Twelve values of these sizes, each near the text limit once
	// redacted, are past the budget. The race detector makes the
	// searches some ten times slower: under it, two smaller values show
	// the growth, and the job without it runs the full size (and
	// TestErrorIdempotent the text limit).
	members, kib, fields := 12, 150, 500
	if raceEnabled {
		members, kib, fields = 2, 40, 130
	}
	cases := map[string]slog.Attr{
		"growing strings": group(members, func(int) slog.Value { return slog.StringValue(growing(kib)) }),
		"growing errors": group(members, func(int) slog.Value {
			return slog.AnyValue(errors.New(growing(kib)))
		}),
		"long field names": group(members, func(int) slog.Value { return slog.AnyValue(longFieldsValue(fields)) }),
		"nested": slog.Group("g",
			slog.String("a", "x"),
			slog.Group("h", slog.Any("m", map[string]any{"password": "x", "k": []string{"x", Mask}})),
			slog.String("password", growing(1)),
			slog.Any("v", growLogValuer{}),
			slog.String("mask", Mask+"x"+Mask),
			slog.String(Mask, Mask),
		),
	}
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		r := growRedactor(t, opts...)
		for name, a := range cases {
			t.Run(fmt.Sprintf("%s/hash=%v", name, opts != nil), func(t *testing.T) {
				t.Parallel()
				once := r.Attr(a)
				if twice := r.Attr(once); !twice.Equal(once) {
					t.Fatalf("not idempotent:\n once %.200s\ntwice %.200s", once, twice)
				}
				// Through two handlers: the second sees what the first
				// passed on.
				var first, second capture
				one := NewHandler(&first, r)
				two := NewHandler(NewHandler(&second, r), r)
				for _, h := range []slog.Handler{one, two} {
					rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "msg x", 0)
					rec.AddAttrs(a)
					if err := h.Handle(context.Background(), rec); err != nil {
						t.Fatal(err)
					}
				}
				if !first.attrs[0].Equal(second.attrs[0]) || first.msg != second.msg {
					t.Fatalf("handlers not idempotent:\n once %.200s\ntwice %.200s", first.attrs[0], second.attrs[0])
				}
			})
		}
	}
}

// growLogValuer resolves to a string that grows when redacted.
type growLogValuer struct{}

func (growLogValuer) LogValue() slog.Value { return slog.StringValue("x x x") }

// capture is a handler that keeps the message and attributes of the last
// record.
type capture struct {
	msg   string
	attrs []slog.Attr
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }
func (c *capture) Handle(_ context.Context, rec slog.Record) error {
	c.msg, c.attrs = rec.Message, nil
	rec.Attrs(func(a slog.Attr) bool { c.attrs = append(c.attrs, a); return true })
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

// TestErrorIdempotent checks that the message Error returns, as an error,
// gives itself again: a message that grows past the text limit of the
// formatter when redacted is masked the first time, not the second.
func TestErrorIdempotent(t *testing.T) {
	// Parallel: it measures no allocations or time, and only CPU-bound
	// tests that do not run alongside the tests that do.
	t.Parallel()
	r := growRedactor(t)
	for _, n := range []int{1, 100, 200, 600} {
		once := r.Error(errors.New(growing(n)))
		if twice := r.Error(errors.New(once)); twice != once {
			t.Errorf("%d KiB: not idempotent: once %d bytes, twice %.40q (%d bytes)", n, len(once), twice, len(twice))
		}
		if again := r.String(once); again != once {
			t.Errorf("%d KiB: String changes the result", n)
		}
	}
}

// TestHeaderIdempotent checks that Header(Header(h)) equals Header(h) when
// redacting values makes them longer, and when names before a long one
// shrink: the second call must not reach a name the first could not
// afford, and then run out before a later one the first kept.
func TestHeaderIdempotent(t *testing.T) {
	// Parallel: it measures no allocations or time, and only CPU-bound
	// tests that do not run alongside the tests that do.
	t.Parallel()
	r := growRedactor(t)
	h := http.Header{}
	// Past the budget; under the race detector, two values that grow
	// (see TestAttrIdempotent).
	values, kib := 12, 150
	if raceEnabled {
		values, kib = 2, 40
	}
	for i := range values {
		h["X-"+strconv.Itoa(i)] = []string{growing(kib)}
	}
	once := r.Header(h)
	if twice := r.Header(once); !reflect.DeepEqual(twice, once) {
		t.Errorf("growing values: not idempotent")
	}

	shrink, err := New(Rules{Patterns: []PatternRule{{Name: "y", Pattern: `y+`}}})
	if err != nil {
		t.Fatal(err)
	}
	// Every length from 150 to 300 KiB; every tenth under the race
	// detector.
	step := 1
	if raceEnabled {
		step = 10
	}
	for l := 150; l <= 300; l += step {
		h := http.Header{"C": {"z"}, "B" + strings.Repeat("n", l<<10): slicesRepeat("v", 100)}
		for i := range 9 {
			h["A"+strconv.Itoa(i)] = []string{strings.Repeat("y", 4<<10)}
		}
		once := shrink.Header(h)
		if twice := shrink.Header(once); !reflect.DeepEqual(twice, once) {
			t.Fatalf("long name of %d KiB: not idempotent: C is %q, then %q", l, once["C"], twice["C"])
		}
	}
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// TestFailedChargeSpendsBudget checks that once a charge fails, nothing
// after it is looked into, even if it would cost less: a long string past
// the budget masks the attributes after it as well.
func TestFailedChargeSpendsBudget(t *testing.T) {
	r := newDefault(t)
	b := budget{left: 5}
	if b.takeN(6) || b.left != 0 {
		t.Fatalf("failed takeN left %d visits", b.left)
	}
	got := r.Attr(slog.Group("g", slog.String("long", strings.Repeat("a", 20<<20)), slog.String("short", "b")))
	attrs := got.Value.Group()
	if len(attrs) != 2 || attrs[0].Value.String() != Mask || !attrs[1].Equal(restAttr) {
		t.Fatalf("Attr = %v", got)
	}
}

// TestMapSortCharged checks that copying, sorting and checking the
// entries of a map for equal keys is charged before it is done: one visit
// per entry copied and, per comparison round of the sort and the check
// after it, the cost of every key. A map that costs more is masked whole,
// and the budget is spent.
func TestMapSortCharged(t *testing.T) {
	small := map[int]int{}
	for i := range 500 {
		small[i] = i
	}
	b := budget{left: maxVisits}
	if s, cut := formatAny(small, &b, 0); cut || !strings.HasPrefix(s, "map[0:0 1:1") {
		t.Fatalf("500 entries: got %.40q, cut %v", s, cut)
	}
	if used, sort := maxVisits-b.left, 500*(9+1); used < sort {
		t.Fatalf("500 entries used %d visits, less than the %d its sort costs", used, sort)
	}
	big := map[int]int{}
	for i := range 2_000 {
		big[i] = i
	}
	b = budget{left: maxVisits}
	if s, cut := formatAny([]any{big, 1}, &b, 0); !cut || s != "["+Mask+" "+Mask+"]" || b.left != 0 {
		t.Fatalf("2,000 entries: got %.40q, cut %v, %d visits left", s, cut, b.left)
	}
}

// longTypeName returns a type whose name is about n bytes long, ending in
// the name of last, but whose values are written as "{X:[]}".
func longTypeName(n int, last reflect.Type) reflect.Type {
	inner := reflect.StructOf([]reflect.StructField{{Name: "A" + strings.Repeat("a", n), Type: last}})
	return reflect.StructOf([]reflect.StructField{{Name: "X", Type: reflect.ArrayOf(0, inner)}})
}

// TestInterfaceKeyTypeNamesCharged checks that comparing interface map keys
// of different dynamic types, which compares their type names, is charged
// per KiB of those names: names that share a long prefix are read by each
// comparison, though the keys are written in a few bytes.
func TestInterfaceKeyTypeNamesCharged(t *testing.T) {
	m := map[any]int{}
	for i, last := range []reflect.Type{
		reflect.TypeFor[int](), reflect.TypeFor[int8](), reflect.TypeFor[int16](), reflect.TypeFor[int32](),
		reflect.TypeFor[int64](), reflect.TypeFor[uint](), reflect.TypeFor[uint8](), reflect.TypeFor[uint16](),
		reflect.TypeFor[uint32](), reflect.TypeFor[uint64](), reflect.TypeFor[float32](), reflect.TypeFor[float64](),
		reflect.TypeFor[bool](), reflect.TypeFor[string](), reflect.TypeFor[complex64](), reflect.TypeFor[complex128](),
	} {
		m[reflect.New(longTypeName(4<<20, last)).Elem().Interface()] = i
	}
	shared := make([]any, 5_000)
	for i := range shared {
		shared[i] = m
	}
	r := newDefault(t)
	var w int64
	runBounded(t, func() {
		w = measure(func() {
			for range 4 {
				r.Attr(slog.Any("m", shared))
			}
		})
	})
	// One comparison of two keys' type names would read 4 MiB.
	if w > 1<<20 {
		t.Errorf("Attr did %d bytes of work", w)
	}
}

// sharedString is a Stringer that returns the same long string each time,
// without building it.
type sharedString struct{ s *string }

func (s sharedString) String() string { return *s.s }

// TestMethodResultCheckedBeforeScan checks that the result of a String or
// Error method is checked against the text limit and the budget before it
// is scanned: a long string that a method returns each time, at no cost,
// is not scanned again for each attribute.
func TestMethodResultCheckedBeforeScan(t *testing.T) {
	long := strings.Repeat("(PANIC", 8<<20/6)
	attrs := make([]slog.Attr, 10_000)
	for i := range attrs {
		if i%2 == 0 {
			attrs[i] = slog.Any("s", sharedString{&long})
		} else {
			attrs[i] = slog.Any("e", errorString{&long})
		}
	}
	r := newDefault(t)
	var buf bytes.Buffer
	h := NewHandler(slog.NewTextHandler(&buf, nil), r)
	var w int64
	runBounded(t, func() {
		w = measure(func() {
			for range 4 {
				rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
				rec.AddAttrs(attrs...)
				if err := h.Handle(context.Background(), rec); err != nil {
					t.Error(err)
				}
			}
		})
	})
	// One scan of the result would read 8 MiB.
	if w > 1<<20 {
		t.Errorf("Handle did %d bytes of work", w)
	}
	if strings.Contains(buf.String(), "(PANIC(PANIC") {
		t.Fatalf("long method result passed on")
	}
}

// errorString is an error that returns the same long string each time.
type errorString struct{ s *string }

func (e errorString) Error() string { return *e.s }

// TestMessageCharged checks that a record's message is charged to the
// record's budget, as its attributes are: a message that costs more than
// the budget is masked, and so are the attributes after it.
func TestMessageCharged(t *testing.T) {
	var c capture
	h := NewHandler(&c, newDefault(t))
	rec := slog.NewRecord(time.Time{}, slog.LevelInfo, strings.Repeat("m", 20<<20), 0)
	rec.AddAttrs(slog.String("a", "b"))
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if c.msg != Mask || len(c.attrs) != 1 || !c.attrs[0].Equal(restAttr) {
		t.Fatalf("got message %.20q, attrs %v", c.msg, c.attrs)
	}
}

// FuzzAttrIdempotent checks that Attr, the handler and Error are fixed
// points on their own results, for values of every shape built from the
// fuzzed text, repeated n times so that the budget runs out at varying
// points: strings, errors, joined errors, maps, slices, structs, pointers,
// LogValuers, nested and sensitive groups, and the masks themselves, with
// the fuzzed text as keys and group names too.
func FuzzAttrIdempotent(f *testing.F) {
	f.Add("password=hunter2 x", uint16(3), uint8(0))
	f.Add("x x x x", uint16(2_000), uint8(1))
	f.Add(Mask+"x"+Mask, uint16(700), uint8(2))
	f.Add("[redacted:0123abcd]", uint16(5_000), uint8(3))
	f.Add(strings.Repeat("x ", 1<<9), uint16(2_500), uint8(4))
	plain, hashed := growRedactor(f), growRedactor(f, WithHashKey([]byte("k")))
	def := newDefault(f)
	f.Fuzz(func(t *testing.T, s string, count uint16, shape uint8) {
		n := int(count % 3_000)
		if raceEnabled {
			n %= 100 // the seeds past the budget run in the job without it
		}
		if len(s) > 1<<10 {
			s = s[:1<<10] // keep each run short; long text is tested above
		}
		type pair struct {
			K string
			V []any
		}
		values := []func() any{
			func() any { return s },
			func() any { return errors.New(s) },
			func() any { return errors.Join(errors.New(s), errors.New(s+s)) },
			func() any { return map[string]string{s: s, "password": s} },
			func() any { return []string{s, Mask, s} },
			func() any { return &pair{s, []any{s, 1}} },
			func() any { return slog.GroupValue(slog.String("password", s), slog.String("k", s)) },
			func() any { return growLogValuer{} },
		}
		attrs := make([]slog.Attr, n)
		for i := range attrs {
			key := "k"
			switch (i + int(shape)) % 5 {
			case 0:
				key = "password"
			case 3:
				key = s // keys are redacted too
			}
			attrs[i] = slog.Any(key, values[(i+int(shape))%len(values)]())
		}
		a := slog.Group("g", slog.Group("h", attrsAny(attrs)...), slog.String("s", s), slog.Group(s, slog.String(s, s)))
		for _, r := range []*Redactor{plain, hashed, def} {
			once := r.Attr(a)
			if twice := r.Attr(once); !twice.Equal(once) {
				t.Fatalf("Attr not idempotent for %q, n=%d", s, n)
			}
			var first, second capture
			for i, h := range []slog.Handler{NewHandler(&first, r), NewHandler(NewHandler(&second, r), r)} {
				rec := slog.NewRecord(time.Time{}, slog.LevelInfo, s, 0)
				rec.AddAttrs(attrs...)
				if err := h.Handle(context.Background(), rec); err != nil {
					t.Fatal(i, err)
				}
			}
			if first.msg != second.msg || !slices.EqualFunc(first.attrs, second.attrs, slog.Attr.Equal) {
				t.Fatalf("handler not idempotent for %q, n=%d", s, n)
			}
			err := errors.Join(errors.New(s), fmt.Errorf("w: %w", errors.New(s)))
			if once := r.Error(err); r.Error(errors.New(once)) != once || r.String(once) != once {
				t.Fatalf("Error not idempotent for %q", s)
			}
		}
	})
}

func attrsAny(attrs []slog.Attr) []any {
	out := make([]any, len(attrs))
	for i, a := range attrs {
		out[i] = a
	}
	return out
}
