package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func TestFractionsBudget(t *testing.T) {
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
		if err := Decode([]byte(in), &testShapes{}); err == nil || !strings.Contains(err.Error(), "fractional part") {
			t.Errorf("Decode(%q) = %v, want fraction error", in, err)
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
	want := "line 2: cannot unmarshal !!str\nline 2: invalid value\nline 2: field v already set\nline 2: duplicate mapping key, first defined at line 1"
	if err == nil || err.Error() != want {
		t.Errorf("Decode = %v, want %q", err, want)
	}
}

func TestDecodeSensitive(t *testing.T) {
	var cfg testConfig
	if err := Decode([]byte("db:\n  user: 1234\n"), &cfg); err != nil || cfg.DB.User.Reveal() != "1234" {
		t.Errorf("Decode(number) = %v, user %q", err, cfg.DB.User.Reveal())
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

func TestSecretMapKeysEncodeSafely(t *testing.T) {
	user := NewSensitive("private-host")
	ref, err := ParseSecretRef("env://X")
	if err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(map[Sensitive]int{user: 1})
	if err != nil || string(j) != `{"[redacted]":1}` {
		t.Errorf("json(map[Sensitive]) = %s, %v", j, err)
	}
	j, err = json.Marshal(map[SecretRef]int{ref: 1, {}: 2})
	if err != nil || string(j) != `{"":2,"env://X":1}` {
		t.Errorf("json(map[SecretRef]) = %s, %v", j, err)
	}
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "users", map[Sensitive]int{user: 1}, "refs", map[SecretRef]int{ref: 1})
	if got := buf.String(); strings.Contains(got, "private-host") || !strings.Contains(got, `"users":{"[redacted]":1}`) || !strings.Contains(got, `"refs":{"env://X":1}`) {
		t.Errorf("JSON log = %s", got)
	}
	out, err := Describe(map[Sensitive]SecretRef{user: ref})
	if err != nil || out != "'[redacted]': env://X\n" {
		t.Errorf("Describe = %q, %v", out, err)
	}
}
