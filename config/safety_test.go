package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDecodeShapesAccepted(t *testing.T) {
	var got testShapes
	in := `
ports: [1, 2.0, 1e3]
limits: {a: 7}
retries: 3
nested: {weight: 4}
ratio: 0.5
any: 1.5
ref: env://X
when: 2026-01-02T03:04:05Z
plain: 5
inline_n: 6
other: 8
`
	if err := Decode([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Ports, []int{1, 2, 1000}) || got.Limits["a"] != 7 || *got.Retries != 3 || got.Nested.Weight != 4 ||
		got.Ratio != 0.5 || got.Any != 1.5 || got.Ref != "env://X" || got.Plain != 5 || got.N != 6 || got.Rest["other"] != 8 {
		t.Errorf("got %+v", got)
	}
}

// leakyUnmarshaler fails with an error that repeats its input, as careless
// custom unmarshalers do.
type leakyUnmarshaler struct{}

func (*leakyUnmarshaler) UnmarshalYAML(n *yaml.Node) error {
	return fmt.Errorf("line %d: bad value %q", n.Line, n.Value)
}

// leakyTypeError fails with a yaml.TypeError that repeats its input.
type leakyTypeError struct{}

func (*leakyTypeError) UnmarshalYAML(n *yaml.Node) error {
	return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: bad value %q", n.Line, n.Value), "no line: " + n.Value}}
}

func TestDecodeErrorsNeverQuoteInput(t *testing.T) {
	tests := []struct {
		name string
		dst  any
		yaml string
		want string
	}{
		{"custom error", &struct {
			V leakyUnmarshaler `yaml:"v"`
		}{}, "\nv: s3cr3t\n", "line 2: invalid value"},
		{"custom type error", &struct {
			V leakyTypeError `yaml:"v"`
		}{}, "\nv: s3cr3t\n", "line 2: invalid value\ninvalid value"},
		{"self alias", &struct {
			A any `yaml:"a"`
		}{}, "a: &s3cr3t [*s3cr3t]\n", "anchor value contains itself"},
		{"bad base64", &struct {
			A []byte `yaml:"a"`
		}{}, "a: !!binary s3cr3t!\n", "invalid value"},
		{"second document broken", &testConfig{}, "name: a\n---\n[s3cr3t\n", "only one YAML document is allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Decode([]byte(tt.yaml), tt.dst)
			if err == nil || err.Error() != tt.want {
				t.Errorf("Decode = %v, want %q", err, tt.want)
			}
		})
	}
	if err := Decode([]byte("a: 1"), testConfig{}); err == nil || !strings.Contains(err.Error(), "non-nil pointer") {
		t.Errorf("Decode(non-pointer) = %v", err)
	}
	if err := Decode([]byte("a: 1"), (*testConfig)(nil)); err == nil {
		t.Error("Decode(nil pointer) succeeded")
	}
}

func TestSafeProblem(t *testing.T) {
	tests := []struct{ in, want string }{
		{"line 2: cannot unmarshal !!str `a`b` into int", "line 2: cannot unmarshal !!str into int"},
		{"line 2: cannot unmarshal !!str `x into y` into int", "line 2: cannot unmarshal !!str into int"},
		{"line 2: cannot unmarshal !!str `s3cr3t...", "line 2: invalid value"},
		{"line 3: field a.b-c_1 already set in type T", "line 3: field a.b-c_1 already set in type T"},
		{"line 3: field s3 cr3t already set in type T", "line 3: field (name withheld) already set in type T"},
		{"line 3: field s3cr3t", "line 3: invalid value"},
		{`line 4: mapping key "k" already defined at line 1`, `line 4: mapping key "k" already defined at line 1`},
		{"line 4: mapping key s3cr3t already defined at line 1", "line 4: duplicate mapping key, first defined at line 1"},
		{"line 4: mapping key s3cr3t", "line 4: invalid value"},
		{"line 5: s3cr3t", "line 5: invalid value"},
		{"s3cr3t", "invalid value"},
		{"line 6: " + ErrInvalidSecretRef.Error(), "line 6: " + ErrInvalidSecretRef.Error()},
	}
	for _, tt := range tests {
		if got := safeProblem(tt.in); got != tt.want {
			t.Errorf("safeProblem(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestLoadContextAndDirectory(t *testing.T) {
	path := writeFile(t, "name: x\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Load(ctx, path, &testConfig{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Load(canceled) = %v", err)
	}
	if _, err := readFile(ctx, path, MaxFileBytes); !errors.Is(err, context.Canceled) {
		t.Errorf("readFile(canceled) = %v", err)
	}
	if err := Load(t.Context(), t.TempDir(), &testConfig{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Load(dir) = %v", err)
	}
}

func TestSecretRefFormatsAndEncodesSafely(t *testing.T) {
	bad := SecretRef("hunter2")
	good := SecretRef("env://X")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "%10s"} {
		if got := fmt.Sprintf(verb, bad); strings.Contains(got, "hunter2") || strings.Contains(got, "68756e") {
			t.Errorf("Sprintf(%q) = %q leaks", verb, got)
		}
	}
	if got := fmt.Sprintf("%v %q %#v", good, good, good); got != `env://X "env://X" env://X` {
		t.Errorf("valid reference formats as %q", got)
	}
	type holder struct {
		Ref  SecretRef   `json:"ref"`
		Refs []SecretRef `json:"refs"`
	}
	j, err := json.Marshal(holder{Ref: bad, Refs: []SecretRef{good, bad}})
	if err != nil || string(j) != `{"ref":"[invalid secret reference]","refs":["env://X","[invalid secret reference]"]}` {
		t.Errorf("json = %s, %v", j, err)
	}
	if txt, _ := bad.MarshalText(); string(txt) != "[invalid secret reference]" {
		t.Errorf("MarshalText = %s", txt)
	}
	if j, _ := json.Marshal(good); string(j) != `"env://X"` {
		t.Errorf("json(valid) = %s", j)
	}
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "cfg", holder{Ref: bad})
	if strings.Contains(buf.String(), "hunter2") {
		t.Errorf("JSON log leaks: %s", buf.String())
	}
}

func TestSensitiveFormatsSafely(t *testing.T) {
	s := Sensitive("hunter2")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x", "%X", "%c", "%U", "%10.3s", "%08d"} {
		if got := fmt.Sprintf(verb, s); got != Redacted {
			t.Errorf("Sprintf(%q) = %q, want %q", verb, got, Redacted)
		}
	}
	if got := fmt.Sprintf("%q", s); got != `"[redacted]"` {
		t.Errorf("%%q = %s", got)
	}
	j, err := json.Marshal(struct{ User Sensitive }{s})
	if err != nil || string(j) != `{"User":"[redacted]"}` {
		t.Errorf("json = %s, %v", j, err)
	}
	if txt, _ := s.MarshalText(); string(txt) != Redacted {
		t.Errorf("MarshalText = %s", txt)
	}
}

func TestErrorsNestPointerFieldError(t *testing.T) {
	var ptr error = &FieldError{Path: "addr", Message: "bad"}
	tests := []error{ptr, fmt.Errorf("ctx: %w", ptr)}
	for _, err := range tests {
		var errs Errors
		errs.Nest("http", err)
		if got := errs.Fields(); len(got) != 1 || got[0] != (FieldError{Path: "http.addr", Message: "bad"}) {
			t.Errorf("Nest(%v) = %+v", err, got)
		}
	}
}
