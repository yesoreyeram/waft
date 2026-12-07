package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// leakyMarshaler fails to encode with its value in the panic or error, as
// careless custom marshalers do.
type leakyMarshaler struct {
	value  string
	panics bool
}

func (m leakyMarshaler) MarshalYAML() (any, error) {
	if m.panics {
		panic("cannot encode " + m.value)
	}
	return nil, errors.New("cannot encode " + m.value)
}

func TestDescribeFailuresNeverQuoteValues(t *testing.T) {
	const want = "config: describe: value of type struct { V config.leakyMarshaler } could not be encoded"
	for _, panics := range []bool{false, true} {
		out, err := Describe(struct{ V leakyMarshaler }{leakyMarshaler{"hunter2", panics}})
		if out != "" || err == nil || err.Error() != want {
			t.Errorf("panics %v: Describe = %q, %v; want error %q", panics, out, err, want)
		}
	}
}

func TestDecodeCyclicMerge(t *testing.T) {
	err := Decode([]byte("http: &h {port: 1, port: 2, <<: *h}\n"), &testConfig{})
	if de := (*DecodeError)(nil); !errors.As(err, &de) {
		t.Fatalf("Decode = %v, want *DecodeError", err)
	}
}

func TestCheckerBudget(t *testing.T) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte("ports: [1, 2]\nlimits: {a: 1}\n"), &root); err != nil {
		t.Fatal(err)
	}
	c := checker{budget: 3}
	c.check(&root, reflect.TypeFor[testShapes](), nil)
	if !slices.Equal(c.problems, []string{errTooComplex}) {
		t.Errorf("problems = %q", c.problems)
	}
}

func TestDecodeMergePrecedence(t *testing.T) {
	tests := []struct{ name, yaml string }{
		{"explicit key wins", "nested: {<<: {weight: 2.5}, weight: 4}\n"},
		{"earlier merge wins", "nested: {<<: [{weight: 4}, {weight: 2.5}]}\n"},
		{"nested merge wins", "nested: {<<: [{<<: {weight: 4}}, {weight: 2.5}]}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got testShapes
			if err := Decode([]byte(tt.yaml), &got); err != nil || got.Nested.Weight != 4 {
				t.Errorf("Decode = %v, weight %d", err, got.Nested.Weight)
			}
		})
	}
	for _, in := range []string{
		"nested: {<<: [{weight: 2.5}, {weight: 4}]}\n",
		"nested: {<<: {weight: 2.5}, other: 1}\n",
	} {
		if err := Decode([]byte(in), &testShapes{}); err == nil || !strings.Contains(err.Error(), "cannot unmarshal !!float into int") {
			t.Errorf("Decode(%q) = %v, want float error", in, err)
		}
	}
}

// echoTypeError fails with yaml.v3-shaped type errors that carry its input
// where a type or field name would be.
type echoTypeError struct{}

func (*echoTypeError) UnmarshalYAML(n *yaml.Node) error {
	return &yaml.TypeError{Errors: []string{
		fmt.Sprintf("line %d: cannot unmarshal !!str into %s", n.Line, n.Value),
		fmt.Sprintf("line %d: field %s not found in type %s", n.Line, n.Value, n.Value),
		fmt.Sprintf("line %d: field v already set in type %s", n.Line, n.Value),
		fmt.Sprintf("line %d: mapping key %q already defined at line 1", n.Line, n.Value),
	}}
}

func TestDecodeCustomTypeErrorsNeverQuoteInput(t *testing.T) {
	var dst struct {
		V echoTypeError `yaml:"v"`
	}
	err := Decode([]byte("\nv: hunter2\n"), &dst)
	want := errRejected
	if err == nil || err.Error() != want {
		t.Errorf("Decode = %v, want %q", err, want)
	}
}

func TestDecodeSensitive(t *testing.T) {
	var cfg testConfig
	if err := Decode([]byte("db:\n  user: \"1234\"\n"), &cfg); err != nil || cfg.DB.User.Reveal() != "1234" {
		t.Errorf("Decode(quoted number) = %v, user %q", err, cfg.DB.User.Reveal())
	}
	// As for a string field, null keeps the current value.
	if err := Decode([]byte("db:\n  user: ~\n"), &cfg); err != nil || cfg.DB.User.Reveal() != "1234" {
		t.Errorf("Decode(null) = %v, user %q", err, cfg.DB.User.Reveal())
	}
	err := Decode([]byte("db:\n  user: [hunter2]\n"), &cfg)
	if err == nil || err.Error() != "line 2: "+errSensitiveNotString {
		t.Errorf("Decode(list) = %v", err)
	}
}

// Sensitive is not comparable, so it cannot be a map key; SecretRef can.
func TestSecretMapKeysEncodeSafely(t *testing.T) {
	user := NewSensitive("private-host")
	ref, err := ParseSecretRef("env://X")
	if err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(map[SecretRef]int{ref: 1, {}: 2})
	if err != nil || string(j) != `{"":2,"env://X":1}` {
		t.Errorf("json(map[SecretRef]) = %s, %v", j, err)
	}
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "users", map[string]Sensitive{"a": user}, "refs", map[SecretRef]int{ref: 1})
	if got := buf.String(); strings.Contains(got, "private-host") || !strings.Contains(got, `"users":{"a":"[redacted]"}`) || !strings.Contains(got, `"refs":{"env://X":1}`) {
		t.Errorf("JSON log = %s", got)
	}
	out, err := Describe(map[SecretRef]Sensitive{ref: user})
	if err != nil || out != "env://X: '[redacted]'\n" {
		t.Errorf("Describe = %q, %v", out, err)
	}
}

// TestDescribeRejectsCyclicAndHugeValues checks that values yaml.v3 would
// follow without a bound fail with an error naming only the type.
func TestDescribeRejectsCyclicAndHugeValues(t *testing.T) {
	selfMap := map[string]any{}
	selfMap["self"] = selfMap
	selfSlice := []any{nil}
	selfSlice[0] = selfSlice
	type node struct{ Next *node }
	loop := &node{}
	loop.Next = loop
	shared := []any{"leaf"}
	for range 40 {
		shared = []any{shared, shared}
	}
	deep := any("leaf")
	for range 200 {
		deep = []any{deep}
	}
	for name, v := range map[string]any{
		"self map":   selfMap,
		"self slice": selfSlice,
		"pointer":    loop,
		"shared":     shared,
		"deep":       deep,
		"in struct":  struct{ M map[string]any }{selfMap},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Describe(v)
			if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") || strings.Contains(err.Error(), "leaf") {
				t.Errorf("Describe = %q, %v", out, err)
			}
		})
	}
	big := strings.Repeat("x", 1<<20)
	manyBig := make([]string, 32) // 32 MiB of strings in 33 values
	for i := range manyBig {
		manyBig[i] = big
	}
	// 8 MiB of control characters, each escaped as \x01: 32 MiB of YAML.
	escaped := strings.Repeat("\x01", 8<<20)
	for name, v := range map[string]any{
		"repeated string": manyBig,
		"inline loop":     selfInline{Name: "leaf"},
		"marshaler result": func() any {
			var p selfPtrValue
			p = &p
			return struct{ R marshalsTo }{marshalsTo{p}}
		}(),
		"marshaler returns itself": struct{ R returnsItself }{},
		"inline map with MarshalYAML": func() any {
			var p selfPtrValue
			p = &p
			return struct {
				M yamlHookMap `yaml:",inline"`
			}{yamlHookMap{"p": p}}
		}(),
		"inline map with MarshalText": func() any {
			var p selfPtrValue
			p = &p
			return struct {
				M textHookMap `yaml:",inline"`
			}{textHookMap{"p": p}}
		}(),
		"inline marshaler": func() any {
			var p selfPtrValue
			p = &p
			return withInlineMarshaler{Inner: marshalsItself{P: p}}
		}(),
		"escaped output": escaped,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Describe(v)
			if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") || strings.Contains(err.Error(), "leaf") {
				t.Errorf("Describe = %q, %v", out, err)
			}
		})
	}
	// Fields yaml.v3 skips are not walked.
	type withIgnored struct {
		Name  string         `yaml:"name"`
		Cache map[string]any `yaml:"-"`
	}
	if out, err := Describe(withIgnored{Name: "app", Cache: selfMap}); err != nil || out != "name: app\n" {
		t.Errorf("Describe(ignored cyclic field) = %q, %v", out, err)
	}
	// Sharing without a cycle is fine while it stays small.
	leaf := map[string]int{"a": 1}
	if out, err := Describe(map[string]any{"x": leaf, "y": leaf}); err != nil || !strings.Contains(out, "a: 1") {
		t.Errorf("Describe(shared leaf) = %q, %v", out, err)
	}
}

// selfPtrValue is a pointer type that points to itself.
type selfPtrValue *selfPtrValue

// marshalsItself has a MarshalYAML method that yaml.v3 does not call when
// the struct is inlined: it encodes the fields instead.
type marshalsItself struct {
	P selfPtrValue `yaml:"p"`
}

func (marshalsItself) MarshalYAML() (any, error) { return "leaf", nil }

type withInlineMarshaler struct {
	Inner marshalsItself `yaml:",inline"`
}

func TestDescribeInlineFieldSelection(t *testing.T) {
	// An inlined struct that decodes itself is not encoded at all, so a
	// cycle in it does not stop Describe.
	selfMap := map[string]any{}
	selfMap["self"] = selfMap
	out, err := Describe(withInlineUnmarshaler{Name: "app", Inner: decodesItself{M: selfMap}})
	if err != nil || out != "name: app\n" {
		t.Errorf("Describe(inline unmarshaler) = %q, %v", out, err)
	}
	// A nil inlined pointer contributes no fields.
	if out, err := Describe(withInlinePtr{Name: "app"}); err != nil || out != "name: app\n" {
		t.Errorf("Describe(nil inline pointer) = %q, %v", out, err)
	}
	// Inlined fields are encoded in place.
	if out, err := Describe(withInlinePtr{Name: "app", Inner: &inlinedLeaf{Port: 80}}); err != nil || out != "name: app\nport: 80\n" {
		t.Errorf("Describe(inline pointer) = %q, %v", out, err)
	}
}

type decodesItself struct {
	M map[string]any `yaml:"m"`
}

func (*decodesItself) UnmarshalYAML(*yaml.Node) error { return nil }

type withInlineUnmarshaler struct {
	Name  string        `yaml:"name"`
	Inner decodesItself `yaml:",inline"`
}

type inlinedLeaf struct {
	Port int `yaml:"port"`
}

type withInlinePtr struct {
	Name  string       `yaml:"name"`
	Inner *inlinedLeaf `yaml:",inline"`
}

// marshalsTo marshals as the value it holds.
type marshalsTo struct{ v any }

func (m marshalsTo) MarshalYAML() (any, error) { return m.v, nil }

// returnsItself marshals as itself, which yaml.v3 marshals again, forever.
type returnsItself struct{}

func (r returnsItself) MarshalYAML() (any, error) { return r, nil }

func TestDescribeMarshalerResults(t *testing.T) {
	// A marshaler's result is encoded and checked like any other value.
	if out, err := Describe(struct {
		R marshalsTo `yaml:"r"`
	}{marshalsTo{[]int{1, 2}}}); err != nil || out != "r:\n  - 1\n  - 2\n" {
		t.Errorf("Describe(marshaler) = %q, %v", out, err)
	}
	// A nil pointer to a marshaler is null, without calling the method.
	if out, err := Describe(struct {
		R *marshalsTo `yaml:"r"`
	}{}); err != nil || out != "r: null\n" {
		t.Errorf("Describe(nil marshaler) = %q, %v", out, err)
	}
}

// yamlHookMap and textHookMap have marshal hooks that yaml.v3 ignores when
// the map is inlined: it encodes the entries instead.
type yamlHookMap map[string]any

func (yamlHookMap) MarshalYAML() (any, error) { return "leaf", nil }

type textHookMap map[string]any

func (textHookMap) MarshalText() ([]byte, error) { return []byte("leaf"), nil }

func TestDescribeInlineHookMapEntries(t *testing.T) {
	out, err := Describe(struct {
		Name string      `yaml:"name"`
		M    yamlHookMap `yaml:",inline"`
	}{"app", yamlHookMap{"port": 80}})
	if err != nil || out != "name: app\nport: 80\n" {
		t.Errorf("Describe(inline hook map) = %q, %v", out, err)
	}
}

func TestDescribeOmitsEmptyFieldsBeforeWalking(t *testing.T) {
	// yaml.v3 skips an empty ,omitempty field, so Describe must not
	// refuse the value over what the field would have held.
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	out, err := Describe(struct {
		Name string        `yaml:"name"`
		Skip zeroByMethod  `yaml:"skip,omitempty"`
		Big  []string      `yaml:"big,omitempty"`
		Loop omitIfEmptied `yaml:"loop,omitempty"`
	}{Name: "app", Skip: zeroByMethod{cyclic}})
	if err != nil || out != "name: app\n" {
		t.Errorf("Describe(omitted fields) = %q, %v", out, err)
	}
	// A non-empty ,omitempty field is still checked.
	out, err = Describe(struct {
		Loop map[string]any `yaml:"loop,omitempty"`
	}{cyclic})
	if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") {
		t.Errorf("Describe(non-empty cyclic) = %q, %v", out, err)
	}
	// An IsZero that panics counts as non-empty, so the field is walked
	// and the panic reported rather than raised.
	out, err = Describe(struct {
		P panicsOnIsZero `yaml:"p,omitempty"`
	}{})
	if out != "" || err == nil {
		t.Errorf("Describe(panicking IsZero) = %q, %v", out, err)
	}
}

// zeroByMethod reports itself empty whatever it holds.
type zeroByMethod struct{ M map[string]any }

func (zeroByMethod) IsZero() bool { return true }

// omitIfEmptied is a struct whose fields are all empty.
type omitIfEmptied struct{ A string }

type panicsOnIsZero struct{ A int }

func (panicsOnIsZero) IsZero() bool { panic("boom") }

func TestDescribeNodeAliases(t *testing.T) {
	// yaml.v3 writes only an alias's name, so a node whose alias points
	// back at an ancestor encodes fine and Describe accepts it.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("a: &x\n  b: 1\nc: *x\n"), &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	alias := root.Content[3]
	if alias.Kind != yaml.AliasNode {
		t.Fatalf("kind = %v", alias.Kind)
	}
	alias.Alias = root // a loop only through the alias
	out, err := Describe(struct {
		N *yaml.Node `yaml:"n"`
	}{root})
	if err != nil || !strings.Contains(out, "*x") {
		t.Errorf("Describe(alias loop) = %q, %v", out, err)
	}
	// A loop through Content is still refused.
	loop := &yaml.Node{Kind: yaml.SequenceNode}
	loop.Content = []*yaml.Node{loop}
	out, err = Describe(struct {
		N *yaml.Node `yaml:"n"`
	}{loop})
	if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") {
		t.Errorf("Describe(content loop) = %q, %v", out, err)
	}
	// Node text counts toward the byte limit.
	big := &yaml.Node{Kind: yaml.SequenceNode}
	s := strings.Repeat("x", 1<<20)
	for range 20 {
		big.Content = append(big.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: s})
	}
	if out, err = Describe(struct {
		N yaml.Node `yaml:"n"`
	}{*big}); out != "" || err == nil {
		t.Errorf("Describe(huge node) = %d bytes, %v", len(out), err)
	}
}

// hugeText encodes as text far past Describe's byte budget.
type hugeText struct{}

func (hugeText) MarshalText() ([]byte, error) { return bytes.Repeat([]byte("x"), 17<<20), nil }

// failingText fails or panics in MarshalText.
type failingText struct{ panics bool }

func (f failingText) MarshalText() ([]byte, error) {
	if f.panics {
		panic("boom")
	}
	return nil, errors.New("no")
}

// countsMarshalYAML counts its MarshalYAML calls: the walk calls it
// once, and the encoder once more.
type countsMarshalYAML struct{ calls *int }

func (c countsMarshalYAML) MarshalYAML() (any, error) {
	*c.calls++
	return "x", nil
}

func TestDescribeCountsMarshalText(t *testing.T) {
	// Huge text is refused by the walk, before yaml.v3 would hold it all
	// in memory, so the encoder never runs.
	calls := 0
	out, err := Describe(struct {
		C countsMarshalYAML `yaml:"c"`
		T hugeText          `yaml:"t"`
	}{C: countsMarshalYAML{&calls}})
	if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") {
		t.Errorf("Describe(huge MarshalText) = %d bytes, %v", len(out), err)
	}
	if calls != 1 {
		t.Errorf("MarshalYAML called %d times, want 1: the encoder ran despite the huge text", calls)
	}
	// Text within the budget, a nil pointer and failing methods behave
	// as before: encoded, null, and refused without the method's error.
	if out, err := Describe(struct {
		T *hugeText `yaml:"t"`
		N net.IP    `yaml:"ip"`
	}{N: net.IPv4(10, 0, 0, 1)}); err != nil || out != "t: null\nip: 10.0.0.1\n" {
		t.Errorf("Describe(small text) = %q, %v", out, err)
	}
	for _, panics := range []bool{false, true} {
		out, err := Describe(struct {
			F failingText `yaml:"f"`
		}{failingText{panics}})
		if out != "" || err == nil || strings.Contains(err.Error(), "boom") {
			t.Errorf("Describe(failing MarshalText, panics=%v) = %q, %v", panics, out, err)
		}
	}
}

type rawNode = yaml.Node

// embedsNode embeds yaml.Node through an unexported alias, a field that
// reflection cannot read as an interface.
type embedsNode struct{ rawNode }

func TestDescribeInaccessibleFieldReturnsError(t *testing.T) {
	var out string
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Describe panicked: %v", r)
			}
		}()
		out, err = Describe(embedsNode{})
	}()
	if out != "" || err == nil || !strings.Contains(err.Error(), "embedsNode") {
		t.Errorf("Describe(unexported embedded node) = %q, %v", out, err)
	}
}

// Zero-sized structs built from two copies of the one before: checking
// whether z20 is empty, as yaml.v3's isZero does, visits 2^21 values,
// twice the walk's value budget; each level more doubles it.
type (
	z0  struct{ A, B struct{} }
	z1  struct{ A, B z0 }
	z2  struct{ A, B z1 }
	z3  struct{ A, B z2 }
	z4  struct{ A, B z3 }
	z5  struct{ A, B z4 }
	z6  struct{ A, B z5 }
	z7  struct{ A, B z6 }
	z8  struct{ A, B z7 }
	z9  struct{ A, B z8 }
	z10 struct{ A, B z9 }
	z11 struct{ A, B z10 }
	z12 struct{ A, B z11 }
	z13 struct{ A, B z12 }
	z14 struct{ A, B z13 }
	z15 struct{ A, B z14 }
	z16 struct{ A, B z15 }
	z17 struct{ A, B z16 }
	z18 struct{ A, B z17 }
	z19 struct{ A, B z18 }
	z20 struct{ A, B z19 }
)

func TestDescribeBoundsEmptinessChecks(t *testing.T) {
	done := make(chan struct{})
	var out string
	var err error
	go func() {
		defer close(done)
		out, err = Describe(struct {
			Z z20 `yaml:"z,omitempty"`
		}{})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Describe did not return: the omitempty check is unbounded")
	}
	if out != "" || err == nil || !strings.Contains(err.Error(), "cyclic, too deep or too large") {
		t.Errorf("Describe(exponential omitempty) = %q, %v", out, err)
	}
	// A small empty struct is still omitted.
	if out, err := Describe(struct {
		Name string `yaml:"name"`
		Z    z3     `yaml:"z,omitempty"`
	}{Name: "app"}); err != nil || out != "name: app\n" {
		t.Errorf("Describe(small omitempty) = %q, %v", out, err)
	}
}
