package redact

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestAssignmentValueEndsAtWhitespace checks that an unquoted assignment
// value runs to the next whitespace, whatever punctuation it holds.
func TestAssignmentValueEndsAtWhitespace(t *testing.T) {
	r := newDefault(t)
	tests := []struct{ in, want string }{
		// Punctuation inside and at the start of a value.
		{"password=alpha,hunter2 user=bob", "password=[redacted] user=bob"},
		{"password=,hunter2 user=bob", "password=[redacted] user=bob"},
		{"password=alpha;hunter2", "password=[redacted]"},
		{"password=;hunter2", "password=[redacted]"},
		{"password=alpha&hunter2", "password=[redacted]"},
		{"password=&hunter2", "password=[redacted]"},
		{"password=alpha}hunter2", "password=[redacted]"},
		{"password=}hunter2", "password=[redacted]"},
		{"password=alpha)hunter2", "password=[redacted]"},
		{"password=)hunter2", "password=[redacted]"},
		{"password=alpha]hunter2", "password=[redacted]"},
		{"password=]hunter2", "password=[redacted]"},
		{"password=alpha\thunter2", "password=[redacted]\thunter2"},
		// logfmt.
		{"level=info secret=a,b;c&d}e)f]g msg=ok", "level=info secret=[redacted] msg=ok"},
		{"level=info token=,hunter2 msg=ok", "level=info token=[redacted] msg=ok"},
		// URL-query-like.
		{"GET /cb?token=abc&x=1&hunter2 HTTP/1.1", "GET /cb?token=[redacted] HTTP/1.1"},
		{"GET /cb?api_key=&hunter2 HTTP/1.1", "GET /cb?api_key=[redacted] HTTP/1.1"},
		{"GET /cb?passwd=a;hunter2&b=1", "GET /cb?passwd=[redacted]"},
		// JSON-ish.
		{`{"password":hunter2,"id":1}`, `{"password":[redacted]`},
		{`{"password":,hunter2} next`, `{"password":[redacted] next`},
		{`{password: }hunter2}`, `{password: [redacted]`},
		{`f(token=)hunter2)`, `f(token=[redacted]`},
		{`[secret=]hunter2]`, `[secret=[redacted]`},
		{`{"password": "a,b;c&d}e)f]g", "id": 1}`, `{"password": "[redacted]", "id": 1}`},
		{`{"password": "a\",hunter2", "id": 1}`, `{"password": "[redacted]", "id": 1}`},
	}
	for _, tt := range tests {
		if got := r.String(tt.in); got != tt.want {
			t.Errorf("String(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
}

// TestRulesMatchOriginalText checks that one rule's replacement does not
// hide text that another rule matches in the original input.
func TestRulesMatchOriginalText(t *testing.T) {
	r := newDefault(t)
	tests := []struct{ in, want string }{
		{"password=4111 1111 1111 1111", "password=[redacted]"},
		{"Bearer 41111111 11111111", "Bearer [redacted]"},
		{"Bearer password=hunter2", "Bearer [redacted]"},
		{"token=" + testJWT + " ok", "token=[redacted] ok"},
		{"pw alice@example.com 4111 1111 1111 1111 x", "pw [redacted] [redacted] x"},
	}
	for _, tt := range tests {
		if got := r.String(tt.in); got != tt.want {
			t.Errorf("String(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
	// A merged span is hashed over its original text.
	h := newDefault(t, WithHashKey([]byte("k")))
	if got, want := h.String("password=4111 1111 1111 1111"), "password="+h.mask("4111 1111 1111 1111"); got != want {
		t.Errorf("hashed merged span = %q, want %q", got, want)
	}
}

// TestToOriginal checks the mapping from rendered text back to the input.
func TestToOriginal(t *testing.T) {
	// s = "ab" + "SECRET" + "cd" + "XY" + "e";
	// t = "ab" + "[redacted]" + "cd" + "[redacted]" + "e".
	segs := []segment{{2, 12, 2, 8}, {14, 24, 10, 12}}
	for _, tt := range []struct{ start, end, s0, s1 int }{
		{0, 2, 0, 2},     // before every mask
		{0, 3, 0, 8},     // into the first mask
		{5, 13, 2, 9},    // from inside the first mask beyond it
		{12, 14, 8, 10},  // between the masks
		{13, 25, 9, 13},  // across the second mask to the end
		{24, 25, 12, 13}, // after every mask
	} {
		if s0, s1 := toOriginal(segs, tt.start, tt.end); s0 != tt.s0 || s1 != tt.s1 {
			t.Errorf("toOriginal(%d, %d) = %d, %d; want %d, %d", tt.start, tt.end, s0, s1, tt.s0, tt.s1)
		}
	}
	got := merge([][2]int{{5, 7}, {0, 2}, {2, 3}, {6, 9}, {11, 12}})
	if want := [][2]int{{0, 3}, {5, 9}, {11, 12}}; !reflect.DeepEqual(got, want) {
		t.Errorf("merge = %v, want %v", got, want)
	}
}

// TestSameRuleNested checks that a value that holds another match of the
// same rule does not hide it (found by FuzzString).
func TestSameRuleNested(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		r := newDefault(t, opts...)
		for _, in := range []string{
			`password= secret: 'it\'s hunter2'`,
			`password= {"password": "abc\\\"hunter2"} x`,
			`{"token": " password="abc hunter2`,
			`password= Bearer password="a hunter2"`,
			`password=x,token= "abc hunter2" y`,
		} {
			got := r.String(in)
			if strings.Contains(got, "hunter2") {
				t.Errorf("String(%q) = %q: secret kept", in, got)
			}
			if again := r.String(got); again != got {
				t.Errorf("not idempotent for %q:\n once %q\ntwice %q", in, got, again)
			}
		}
	}
	r := newDefault(t)
	// Many ordinary values stay within the search budget, which grows
	// with the text: fewer of them show it as well under the race
	// detector.
	values := 20_000
	if raceEnabled {
		values = 2_000
	}
	long := strings.Repeat("password=abc token='x y' Bearer abcdefgh12345678 ", values) + "tail"
	if got, want := r.String(long), strings.Repeat("password=[redacted] token='[redacted]' Bearer [redacted] ", values)+"tail"; got != want {
		t.Errorf("long text redacted to %.80q", got)
	}
	// A pathological chain of nested values fails closed, having read
	// no more than each rule's allowance: work linear in the text, not
	// quadratic, as searching again inside each value would be. It is
	// counted, not timed.
	chain := func(n int) (string, int64) {
		in := strings.Repeat("password=", n) + `"a b`
		var got string
		w := measure(func() { got = r.String(in) })
		// Each rule reads the text once to prefilter it and at most
		// its allowance (see Redactor.matches), and a search may read a
		// short text whole past it.
		if bound := int64(len(r.patterns) * (9*len(in) + 4096 + shortSearch + 1)); w > bound {
			t.Fatalf("nested chain of %d: %d bytes of work, over %d", n, w, bound)
		}
		if got != Mask {
			t.Errorf("nested chain of %d = %.40q, want the mask", n, got)
		}
		return in, w
	}
	_, w1 := chain(5_000)
	_, w2 := chain(10_000)
	if w2 > 5*w1/2 {
		t.Errorf("nested chain: work grows from %d to %d when the text doubles", w1, w2)
	}
	chain(50_000)
}

// TestMasksChangeContext checks that the result stays idempotent when a
// mask removes a line break that ended another rule's value (found by
// FuzzString).
func TestMasksChangeContext(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		r := newDefault(t, opts...)
		in := `{"password": "abc\" ` + testPEM + ` password="abc\"hunter2" x"}`
		once := r.String(in)
		if strings.Contains(once, "hunter2") || strings.Contains(once, "PRIVATE") {
			t.Errorf("String(%q) = %q", in, once)
		}
		if twice := r.String(once); twice != once {
			t.Errorf("not idempotent:\n once %q\ntwice %q", once, twice)
		}
	}
}

// selfValuer logs as a group that holds itself.
type selfValuer struct{}

func (s selfValuer) LogValue() slog.Value { return slog.GroupValue(slog.Any("self", s)) }

// wideSelfValuer logs as a group that holds itself many times.
type wideSelfValuer struct{}

func (s wideSelfValuer) LogValue() slog.Value {
	attrs := make([]slog.Attr, 64)
	for i := range attrs {
		attrs[i] = slog.Any("self", s)
	}
	return slog.GroupValue(attrs...)
}

// node is a linked list node; a node that points to itself is a cycle.
type node struct {
	Secret string
	Next   *node
}

// TestTraversalBudget checks that self-referential, cyclic, very wide and
// very deep values finish quickly with bounded allocation and leak no
// secret, through Attr, the handler and a sensitive WithGroup, with and
// without a hash key.
func TestTraversalBudget(t *testing.T) {
	deep := slog.StringValue("password=hunter2")
	for range 100_000 {
		deep = slog.GroupValue(slog.Attr{Key: "g", Value: deep})
	}
	wide := make([]slog.Attr, 100_000)
	for i := range wide {
		wide[i] = slog.String("k", "password=hunter2")
	}
	selfMap := map[string]any{"k": "password=hunter2"}
	selfMap["self"] = selfMap
	selfSlice := []any{"password=hunter2", nil}
	selfSlice[1] = selfSlice
	loop := &node{Secret: "password=hunter2"}
	loop.Next = loop
	var deepSlice any = "password=hunter2"
	for range 100_000 {
		deepSlice = []any{deepSlice}
	}
	wideSlice := make([]string, 1_000_000)
	for i := range wideSlice {
		wideSlice[i] = "x"
	}
	wideSlice[len(wideSlice)-1] = "password=hunter2" // past the budget
	bigMap := make(map[int]string, 100_000)
	for i := range 100_000 {
		bigMap[i] = "password=hunter2"
	}
	var shared any = "password=hunter2" // 2^60 leaves, if not for the budget
	for range 60 {
		shared = []any{shared, shared}
	}
	tests := []struct {
		name      string
		attr      slog.Attr
		maxAllocs float64
	}{
		{"self", slog.Any("v", selfValuer{}), 2_000},
		{"wide self", slog.Any("v", wideSelfValuer{}), 100_000},
		{"deep", slog.Attr{Key: "v", Value: deep}, 2_000},
		// About 20 per redacted string (hashed, 30), for the 10,000 visits of
		// the budget.
		{"wide", slog.Attr{Key: "v", Value: slog.GroupValue(wide...)}, 300_000},
		{"self map", slog.Any("v", selfMap), 500},
		{"self slice", slog.Any("v", selfSlice), 500},
		{"pointer cycle", slog.Any("v", loop), 500},
		{"deep slices", slog.Any("v", deepSlice), 500},
		{"wide slice", slog.Any("v", wideSlice), 500},
		{"big map", slog.Any("v", bigMap), 500},
		{"shared slices", slog.Any("v", shared), 500},
		// Sensitive keys: the value is masked, or hashed with a key.
		{"sensitive deep", slog.Attr{Key: "password", Value: deep}, 500},
		{"sensitive self", slog.Any("password", selfValuer{}), 500},
		{"sensitive self map", slog.Group("password", slog.Any("m", selfMap)), 500},
		{"sensitive pointer cycle", slog.Any("token", loop), 500},
		{"sensitive deep slices", slog.Any("secret", deepSlice), 500},
		{"sensitive shared slices", slog.Any("secret", shared), 500},
	}
	for _, rd := range []struct {
		name string
		r    *Redactor
	}{
		{"plain", newDefault(t)},
		{"hashed", newDefault(t, WithHashKey([]byte("k")))},
	} {
		r := rd.r
		for _, tt := range tests {
			t.Run(rd.name+"/"+tt.name, func(t *testing.T) {
				done := make(chan slog.Attr, 1)
				go func() { done <- r.Attr(tt.attr) }()
				var got slog.Attr
				runBounded(t, func() { got = <-done })
				if got.Value.Kind() == slog.KindGroup {
					// Only check the start of a group, without walking it
					// all: the masked tail of a deep group is shallow.
					if s := got.String(); strings.Contains(s, "hunter2") {
						t.Errorf("secret survived: %.200s", s)
					}
				} else if strings.Contains(got.Value.String(), "hunter2") {
					t.Errorf("secret survived: %.200s", got.Value.String())
				}
				// Each run spends the budget: one under the race
				// detector, which makes that some ten times slower.
				runs := 3
				if raceEnabled {
					runs = 1
				}
				if allocs := testing.AllocsPerRun(runs, func() { r.Attr(tt.attr) }); allocs > tt.maxAllocs {
					t.Errorf("Attr made %v allocations, want at most %v", allocs, tt.maxAllocs)
				}
				// The handler shares one budget across a record or a
				// WithAttrs call; a sensitive WithGroup masks or hashes
				// every attribute.
				var buf bytes.Buffer
				done2 := make(chan struct{})
				go func() {
					defer close(done2)
					l := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
					l.With(tt.attr, tt.attr).WithGroup("g").Info("m", tt.attr, tt.attr)
					l.WithGroup("password").Info("m", tt.attr, tt.attr)
					l.WithGroup("password").With(tt.attr).Info("m")
				}()
				runBounded(t, func() { <-done2 })
				if strings.Contains(buf.String(), "hunter2") {
					t.Errorf("secret survived in handler output: %.200s", buf.String())
				}
			})
		}
	}
}

// TestFormatAny checks the text that values of kind slog.KindAny are
// logged as: close to fmt's %+v, with cycles and unsupported kinds masked.
func TestFormatAny(t *testing.T) {
	type inner struct {
		N int
		s string
	}
	type outer struct {
		Name  string
		In    inner
		P     *inner
		Err   error
		Any   any
		Tags  []string
		M     map[string]int
		Bytes []byte
	}
	loop := &node{Secret: "x"}
	loop.Next = loop
	selfMap := map[string]any{"a": 1}
	selfMap["self"] = selfMap
	selfSlice := []any{1, nil}
	selfSlice[1] = selfSlice
	shared := &inner{N: 1}
	tests := []struct {
		in   any
		want string
		cut  bool
	}{
		{nil, "<nil>", false},
		{true, "true", false},
		{-42, "-42", false},
		{uint8(7), "7", false},
		{1.5, "1.5", false},
		{float32(0.1), "0.1", false},
		{complex(1, -2), "(1-2i)", false},
		{"text", "text", false},
		{[]int{1, 2, 3}, "[1 2 3]", false},
		{[2]string{"a", "b"}, "[a b]", false},
		{[]int(nil), "[]", false},
		{map[string]int(nil), "map[]", false},
		{map[int]string{10: "b", 2: "a", -1: "c"}, "map[-1:c 2:a 10:b]", false},
		{map[string]bool{"b": true, "a": false}, "map[a:false b:true]", false},
		{map[any]int{"b": 1, 2: 2, nil: 0, 1: 3}, "map[<nil>:0 1:3 2:2 b:1]", false},
		{
			outer{
				Name: "n", In: inner{1, "x"}, P: &inner{2, "y"}, Any: 3,
				Tags: []string{"t"}, M: map[string]int{"k": 1}, Bytes: []byte("hi"),
			},
			"{Name:n In:{N:1 s:x} P:&{N:2 s:y} Err:<nil> Any:3 Tags:[t] M:map[k:1] Bytes:[104 105]}",
			false,
		},
		{&inner{N: 1}, "&{N:1 s:}", false},
		{(*inner)(nil), "<nil>", false},
		{[]*inner{shared, shared}, "[&{N:1 s:} &{N:1 s:}]", false}, // shared is not a cycle
		{errors.New("boom"), "boom", false},
		{time.Duration(1500) * time.Millisecond, "1.5s", false},
		{struct{ D time.Duration }{time.Second}, "{D:1s}", false},
		{struct{ d time.Duration }{time.Second}, "{d:1000000000}", false}, // methods of unexported fields are not called
		{leakyError{}, "boom", false},                                     // Error, not Format
		{loop, "&{Secret:x Next:[redacted]}", true},
		{selfMap, "map[a:1 self:[redacted]]", true},
		{selfSlice, "[1 [redacted]]", true},
		{make(chan int), Mask, true},
		{func() {}, Mask, true},
		{struct{ F func() }{}, "{F:[redacted]}", true},
		{(*derefStringer)(nil), Mask, true},
	}
	for _, tt := range tests {
		b := budget{left: maxVisits}
		got, cut := formatAny(tt.in, &b, 0)
		if got != tt.want || cut != tt.cut {
			t.Errorf("formatAny(%T) = %q, %v; want %q, %v", tt.in, got, cut, tt.want, tt.cut)
		}
	}
	// Past the depth, a value is masked.
	var deep any = 1
	for range 200 {
		deep = []any{deep}
	}
	b := budget{left: maxVisits}
	got, cut := formatAny(deep, &b, 0)
	if !cut || !strings.Contains(got, Mask) || strings.Count(got, "[") > 2*maxDepth+2 {
		t.Errorf("formatAny(deep) = %.300q, %v", got, cut)
	}
}

// TestFormattedSecretsMasked checks that a secret inside a struct, map,
// slice or pointer is found in the formatted text, so the value is masked
// whole, and that hashing a sensitive value gives a stable hash.
func TestFormattedSecretsMasked(t *testing.T) {
	type creds struct {
		User string
		Conn *string
	}
	isolated := isolatedSecrets(t, fuzzSamples()) // compiles every rule
	for _, rd := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		for i, sample := range fuzzSamples() {
			secrets := isolated[i]
			for _, v := range []any{
				creds{User: "bob", Conn: &sample},
				map[string]any{"a": []any{1, sample}},
				[]*string{&sample},
				&struct{ Any any }{[1]string{sample}},
			} {
				got := rd.Attr(slog.Any("v", v)).Value.String()
				if !isMask(got) {
					t.Errorf("Attr(%T holding %q) = %q, want a mask", v, sample, got)
				}
				for _, secret := range secrets {
					if strings.Contains(unmasked(got), secret) {
						t.Errorf("secret %q survived: %q", secret, got)
					}
				}
			}
		}
	}
	hashed := newDefault(t, WithHashKey([]byte("k")))
	a := hashed.Attr(slog.Group("password", slog.Any("m", map[string]int{"b": 2, "a": 1})))
	b := hashed.Attr(slog.Group("password", slog.Any("m", map[string]int{"a": 1, "b": 2})))
	if a.Value.String() != b.Value.String() || a.Value.String() == Mask || !isMask(a.Value.String()) {
		t.Errorf("hashed group = %q and %q, want the same hashed mask", a.Value, b.Value)
	}
}
