package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// panicYAML panics with its input, as a careless UnmarshalYAML might.
type panicYAML struct{}

func (*panicYAML) UnmarshalYAML(n *yaml.Node) error { panic("bad value " + n.Value) }

// panicText panics with its input, as a careless UnmarshalText might.
type panicText struct{}

func (*panicText) UnmarshalText(b []byte) error { panic(errors.New("bad value " + string(b))) }

// decodeNoPanic runs Decode, turning an escaped panic into an error that
// the test reports.
func decodeNoPanic(data string, dst any) (panicked any, err error) {
	defer func() { panicked = recover() }()
	return nil, Decode([]byte(data), dst)
}

// Review 4812051557: a panicking unmarshaler must not escape Decode, and
// the error must not format the panic payload.
func TestDecodeRecoversUnmarshalerPanics(t *testing.T) {
	for name, dst := range map[string]any{
		"yaml": &struct {
			V panicYAML `yaml:"v"`
		}{},
		"text": &struct {
			V panicText `yaml:"v"`
		}{},
	} {
		p, err := decodeNoPanic("v: s3cr3t\n", dst)
		if p != nil {
			t.Errorf("%s: panic escaped Decode: %v", name, p)
			continue
		}
		var de *DecodeError
		if !errors.As(err, &de) || err.Error() != errRejected || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: Decode = %v, want %q", name, err, errRejected)
		}
	}
}

// Review 4812051579: an array of the wrong length is reported with its
// line, alongside the other problems.
func TestDecodeArrayLength(t *testing.T) {
	var dst struct {
		A [2]string `yaml:"a"`
		B int       `yaml:"b"`
	}
	err := Decode([]byte("a: [x]\nb: nope\n"), &dst)
	want := "line 1: invalid array: want 2 elements but got 1\nline 2: invalid value for int"
	if err == nil || err.Error() != want {
		t.Errorf("Decode = %v, want %q", err, want)
	}
}

// Review 4812051596: a yaml.Node field holds the raw subtree, which is not
// checked against yaml.Node's own fields.
func TestDecodeRawNode(t *testing.T) {
	var dst struct {
		Raw yaml.Node `yaml:"raw"`
	}
	if err := Decode([]byte("raw: {line: 2.5, bogus: [1]}\n"), &dst); err != nil || dst.Raw.Kind != yaml.MappingNode {
		t.Errorf("Decode = %v, kind %v", err, dst.Raw.Kind)
	}
}

// strictHook succeeds only on a receiver whose Mode was set by defaults,
// and counts its calls.
type strictHook struct{ Mode string }

var strictHookCalls int

func (h *strictHook) UnmarshalYAML(n *yaml.Node) error {
	strictHookCalls++
	if h.Mode == "" {
		return fmt.Errorf("line %d: no mode", n.Line)
	}
	return nil
}

// Review 4812051613: custom unmarshalers run at most once, on the real
// receiver, so a hook that depends on defaults is not reported because of
// an unrelated problem.
func TestDecodeRunsHooksOnce(t *testing.T) {
	type cfg struct {
		H strictHook `yaml:"h"`
		B int        `yaml:"b"`
	}
	strictHookCalls = 0
	dst := cfg{H: strictHook{Mode: "x"}}
	err := Decode([]byte("h: ok\nb: nope\n"), &dst)
	if err == nil || err.Error() != "line 2: invalid value for int" || strictHookCalls != 0 {
		t.Errorf("Decode = %v after %d hook calls, want only line 2 and no calls", err, strictHookCalls)
	}
	strictHookCalls = 0
	if err := Decode([]byte("h: ok\nb: 1\n"), &dst); err != nil || strictHookCalls != 1 || dst.B != 1 {
		t.Errorf("Decode = %v after %d hook calls, want nil after 1", err, strictHookCalls)
	}
}

// Values for an empty interface are checked node by node, not decoded as a
// whole: yaml.v3 limits the share of aliases in a decode, and a subtree
// can exceed it when the whole document does not. Found while writing
// FuzzDecodeMatchesYAMLv3.
func TestDecodeAliasesIntoInterface(t *testing.T) {
	pad := "pad: [" + strings.Repeat("1, ", 2000) + "1]\n"
	in := "a: &a [" + strings.Repeat("1, ", 500) + "1]\n" + pad + "any: [" + strings.Repeat("*a, ", 200) + "*a]\n"
	var dst struct {
		A   []int `yaml:"a"`
		Any any   `yaml:"any"`
		Pad []int `yaml:"pad"`
	}
	if err := Decode([]byte(in), &dst); err != nil || len(dst.Any.([]any)) != 201 {
		t.Errorf("Decode = %v", err)
	}
	// Without the padding, yaml.v3 itself refuses the document.
	in = strings.Replace(in, pad, "", 1)
	if err := Decode([]byte(in), new(any)); err == nil || err.Error() != errAliasing {
		t.Errorf("Decode(aliases only) = %v, want %q", err, errAliasing)
	}
}

// Each node is checked once for each type, however many aliases repeat it.
func TestDecodeCheckIsLinearInAliases(t *testing.T) {
	in := "a: &a [" + strings.Repeat("0, ", 1000) + "0]\nb: [" + strings.Repeat("*a, ", 3900) + "*a]\n"
	start := time.Now()
	err := Decode([]byte(in), new(map[string][][]int))
	// Each of the 1001 values is reported once, however many aliases
	// repeat it, and the list stops at maxProblems.
	var de *DecodeError
	if !errors.As(err, &de) || len(de.Problems) != maxProblems+1 || de.Problems[0] != "line 1: invalid value for []int" || de.Problems[maxProblems] != errMoreProblems {
		t.Errorf("Decode = %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Decode took %v", elapsed)
	}
}

// A pointer to a yaml.Node is rejected: yaml.v3 decodes it as a struct.
func TestDecodeRejectsNodePointers(t *testing.T) {
	var dst struct {
		Raw *yaml.Node `yaml:"raw"`
	}
	if err := Decode([]byte("raw: x\n"), &dst); err == nil || !strings.Contains(err.Error(), "*yaml.Node is not supported") {
		t.Errorf("Decode = %v", err)
	}
}

func TestDecodeIntoRootNode(t *testing.T) {
	// The destination itself may be a yaml.Node: yaml.v3 stores the
	// document there, as for a yaml.Node field.
	var n yaml.Node
	if err := Decode([]byte("a: 2.5\nb: [x]\n"), &n); err != nil {
		t.Fatalf("Decode(&yaml.Node) = %v", err)
	}
	var m struct {
		A float64  `yaml:"a"`
		B []string `yaml:"b"`
	}
	if err := n.Decode(&m); err != nil || m.A != 2.5 || len(m.B) != 1 {
		t.Errorf("decoded node = %+v, %v", m, err)
	}
}
