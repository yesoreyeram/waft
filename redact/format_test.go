package redact

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// bigStringer returns a string longer than the text budget of a value.
type bigStringer struct{}

func (bigStringer) String() string { return strings.Repeat("x", 2<<20) }

// largeStringer is a large value with a value-receiver String method, so
// each call copies it.
type largeStringer [1 << 20]byte

func (largeStringer) String() string { return "s" }

// cyclicGroup returns a slog group that holds itself: its String method
// recurses without end.
func cyclicGroup() slog.Value {
	attrs := make([]slog.Attr, 1)
	g := slog.GroupValue(attrs...)
	attrs[0] = slog.Attr{Key: "self", Value: g}
	return g
}

// sharedGroup returns a slog group whose String method writes 2^n leaves.
func sharedGroup(n int) slog.Value {
	g := slog.StringValue("leaf")
	for range n {
		g = slog.GroupValue(slog.Attr{Key: "a", Value: g}, slog.Attr{Key: "b", Value: g})
	}
	return g
}

// sharedJoin returns an error made by errors.Join whose Error method writes
// 2^n messages.
func sharedJoin(n int) error {
	err := errors.New("leaf")
	for range n {
		err = errors.Join(err, err)
	}
	return err
}

// runBounded runs f, failing the test if it does not finish in time. The
// deadline is only a backstop against a hang, some hundred times what f
// should take; the tests assert their bounds on the work done (see
// [measure]), counted, not timed. Under the race detector, on a loaded
// machine, it has none: the test binary's own timeout stops a hang.
func runBounded(t *testing.T, f func()) {
	t.Helper()
	if raceEnabled {
		f()
		return
	}
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("did not finish")
	}
}

// measure returns the work, as [workMeter] counts it, that f does. A test
// that calls it must not run in parallel, so that no other test's work is
// counted.
func measure(f func()) int64 {
	var m atomic.Int64
	workMeter = &m
	defer func() { workMeter = nil }()
	f()
	return m.Load()
}

type formatCase struct {
	name string
	in   any
	want string // "" for any text that holds the mask
}

// boundsCases are values whose formatting costs more than the budget
// allows, unless the formatter charges all of its work to the budget.
func boundsCases() []formatCase {
	deepGroup := slog.StringValue("password=hunter2")
	for range 200 {
		deepGroup = slog.GroupValue(slog.Attr{Key: "g", Value: deepGroup})
	}
	deepAttr := slog.Attr{Key: "a", Value: deepGroup}
	long := strings.Repeat("x", 2<<20)
	type wide struct{ A, B, C, D, E, F, G, H, I, J string }
	var w wide
	for i := range reflect.ValueOf(w).NumField() {
		reflect.ValueOf(&w).Elem().Field(i).SetString(strings.Repeat("y", 200<<10))
	}
	shared := new(largeStringer)
	sharedLarge := make([]*largeStringer, 5_000)
	for i := range sharedLarge {
		sharedLarge[i] = shared
	}
	return []formatCase{
		{"deep group", struct{ V slog.Value }{deepGroup}, ""},
		{"deep attr", struct{ A slog.Attr }{deepAttr}, ""},
		{"deep group pointer", struct{ V *slog.Value }{&deepGroup}, ""},
		{"deep attr pointer", struct{ A *slog.Attr }{&deepAttr}, ""},
		{"self valuer", struct{ V slog.Value }{slog.AnyValue(selfValuer{})}, ""},
		{"shared group", struct{ V slog.Value }{sharedGroup(60)}, ""},
		{"shared join", struct{ E error }{sharedJoin(60)}, ""},
		{"long string", struct{ S string }{long}, "{S:" + Mask + "}"},
		{"long key", map[string]int{long: 1}, "map[" + Mask + ":" + Mask + "]"},
		{"long stringer", struct{ S bigStringer }{}, "{S:" + Mask + "}"},
		{"many strings", w, ""},
		{"long ip", make(net.IP, 2<<20), Mask},
		{"big int", new(big.Int).Lsh(big.NewInt(1), 1<<24), Mask}, // about 5 million digits
		{"large stringers", sharedLarge, ""},
		{"array keys", map[[1_000_000]byte]int{{}: 1, {999_999: 1}: 2}, Mask},
		{"array any keys", map[any]int{[1_000_000]byte{}: 1, [1_000_000]byte{999_999: 1}: 2}, Mask},
	}
}

// TestFormatterBoundsWork checks that the formatter charges every part of
// its work to the budget: slog values and attributes are written through
// the bounded slog path, not their String methods; a write past the text
// budget is masked before it is copied; and map keys too costly to sort
// mask the map.
func TestFormatterBoundsWork(t *testing.T) {
	for _, tt := range boundsCases() {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			var cut bool
			runBounded(t, func() {
				b := budget{left: maxVisits}
				got, cut = formatAny(tt.in, &b, 0)
			})
			if !cut || !strings.Contains(got, Mask) || (tt.want != "" && got != tt.want) {
				t.Errorf("formatAny = %.200q (%d bytes), %v; want %.200q, cut", got, len(got), cut, tt.want)
			}
			if len(got) > maxFormatLen+maxDepth*16 {
				t.Errorf("formatAny wrote %d bytes, want about %d at most", len(got), maxFormatLen)
			}
		})
	}
}

// TestAttrBoundsWork checks the values of TestFormatterBoundsWork through
// Attr, with and without a hash key, under a plain and a sensitive key: the
// result is bounded, and a hashed value that had to be cut is masked
// plainly.
func TestAttrBoundsWork(t *testing.T) {
	cases := append(boundsCases(), formatCase{"long slog string", slog.StringValue(strings.Repeat("x", 2<<20)), ""})
	for _, rd := range []struct {
		name string
		r    *Redactor
	}{
		{"plain", newDefault(t)},
		{"hashed", newDefault(t, WithHashKey([]byte("k")))},
	} {
		for _, tt := range cases {
			for _, key := range []string{"v", "password"} {
				if key == "v" && tt.name == "long slog string" {
					continue // a plain string is redacted, not formatted
				}
				t.Run(rd.name+"/"+key+"/"+tt.name, func(t *testing.T) {
					a := slog.Any(key, tt.in)
					var got slog.Attr
					runBounded(t, func() { got = rd.r.Attr(a) })
					s := got.Value.String()
					if key == "password" && s != Mask {
						t.Errorf("Attr = %.200q, want %q", s, Mask)
					}
					if len(s) > maxFormatLen+maxDepth*16 || strings.Contains(s, "hunter2") {
						t.Errorf("Attr = %.200q (%d bytes)", s, len(s))
					}
					runBounded(t, func() {
						if allocs := testing.AllocsPerRun(2, func() { rd.r.Attr(a) }); allocs > 200_000 {
							t.Errorf("Attr made %v allocations", allocs)
						}
					})
				})
			}
		}
	}
}

// TestFormatterCyclicGroup checks that a slog group that holds itself,
// whose String method overflows the stack, is masked. A stack overflow
// cannot be recovered, so the check runs in a subprocess.
func TestFormatterCyclicGroup(t *testing.T) {
	if os.Getenv("REDACT_CYCLIC_GROUP") == "1" {
		g := cyclicGroup()
		for _, in := range []any{
			struct{ V slog.Value }{g},
			struct{ V *slog.Value }{&g},
			struct{ A slog.Attr }{slog.Attr{Key: "k", Value: g}},
			&slog.Attr{Key: "k", Value: g},
		} {
			b := budget{left: maxVisits}
			got, cut := formatAny(in, &b, 0)
			if !cut || !strings.Contains(got, Mask) {
				fmt.Printf("formatAny(%T) = %.200q, %v\n", in, got, cut)
				os.Exit(1)
			}
		}
		for _, r := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
			r.Attr(slog.Any("v", struct{ V slog.Value }{g}))
			r.Attr(slog.Any("password", struct{ V slog.Value }{g}))
			if got := r.Attr(slog.Attr{Key: "password", Value: g}); got.Value.String() != Mask {
				fmt.Printf("Attr = %q\n", got.Value)
				os.Exit(1)
			}
		}
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFormatterCyclicGroup$")
	cmd.Env = append(os.Environ(), "REDACT_CYCLIC_GROUP=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("subprocess failed: %v\n%.2000s", err, out)
	}
}

// TestFormatSpecialTypes checks that the standard library types the
// formatter writes itself, rather than through their String or Error
// methods, are written as those methods write them.
func TestFormatSpecialTypes(t *testing.T) {
	group := slog.GroupValue(slog.String("a", "x"), slog.Int("n", 2), slog.Group("g", slog.Bool("b", true)))
	attr := slog.Attr{Key: "k", Value: group}
	type key struct {
		A [2]int
		S string
	}
	for _, in := range []any{
		group,
		&group,
		attr,
		&attr,
		[]slog.Attr{attr, slog.String("s", "v")},
		(*slog.Value)(nil),
		errors.Join(errors.New("a"), errors.Join(errors.New("b"), errors.New("c"))),
		big.NewInt(-12345678901234),
		big.NewRat(3, -4),
		(*big.Int)(nil),
		net.IPv4(10, 0, 0, 1),
		net.ParseIP("2001:db8::1"),
		net.IP{1, 2, 3},
		time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
		map[key]int{{[2]int{2, 1}, "b"}: 1, {[2]int{1, 2}, "a"}: 2},
	} {
		want := fmt.Sprintf("%+v", in)
		b := budget{left: maxVisits}
		if got, cut := formatAny(in, &b, 0); got != want || cut {
			t.Errorf("formatAny(%T) = %q, %v; want %q", in, got, cut, want)
		}
	}
}

// TestErrorBoundsSharedJoin checks that Error writes an errors.Join tree
// under the traversal budget instead of expanding every shared branch.
func TestErrorBoundsSharedJoin(t *testing.T) {
	r := newDefault(t)
	runBounded(t, func() {
		got := r.Error(sharedJoin(60))
		if !strings.Contains(got, Mask) || len(got) > 2*maxFormatLen {
			t.Errorf("Error(sharedJoin(60)) is %d bytes, masked=%v", len(got), strings.Contains(got, Mask))
		}
	})
	if got := r.Error(errors.Join(errors.New("a"), errors.New("b"))); got != "a\nb" {
		t.Errorf("Error(Join(a, b)) = %q, want %q", got, "a\nb")
	}
}

// TestNaNKeysHashDeterministically checks that a map whose keys compare
// equal (NaNs) is masked rather than written in random iteration order,
// so a hashed sensitive value is the same on every call.
func TestNaNKeysHashDeterministically(t *testing.T) {
	r := newDefault(t, WithHashKey([]byte("k")))
	nan := math.NaN()
	m := map[float64]string{nan: "a", math.Copysign(nan, -1): "b", 1: "c", 2: "d", 3: "e", 4: "f"}
	m[nan] = "g" // NaN keys never overwrite: each is a new entry
	first := r.Attr(slog.Any("password", m)).Value.String()
	for range 200 {
		if got := r.Attr(slog.Any("password", m)).Value.String(); got != first {
			t.Fatalf("hash changed between calls: %q then %q", first, got)
		}
	}
	if got := formatTest(m); !strings.Contains(got, Mask) {
		t.Errorf("format(NaN-keyed map) = %q, want it masked", got)
	}
	if got := formatTest(map[float64]int{2: 1, 1: 2}); got != "map[1:2 2:1]" {
		t.Errorf("format(map) = %q", got)
	}
}

func formatTest(x any) string {
	b := budget{left: maxVisits}
	s, _ := formatAny(x, &b, 0)
	return s
}
