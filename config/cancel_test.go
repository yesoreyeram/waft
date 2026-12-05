package config

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// cancelOnDecode cancels its context when yaml.v3 decodes it, standing in
// for a context that is done while Load decodes.
type cancelOnDecode struct{ Value string }

var (
	cancelDecoding context.CancelFunc
	afterCancel    func() error // what the unmarshaler does once it cancelled
)

func (c *cancelOnDecode) UnmarshalYAML(n *yaml.Node) error {
	cancelDecoding()
	if err := afterCancel(); err != nil {
		return err
	}
	return n.Decode(&c.Value)
}

func TestLoadCancelledWhileDecoding(t *testing.T) {
	path := writeFile(t, "field: x\n")
	for name, after := range map[string]func() error{
		"succeeds": func() error { return nil },
		"fails":    func() error { return errors.New("hook failed") },
		"panics":   func() error { panic("hook panicked") },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cancelDecoding, afterCancel = cancel, after
			var dst struct {
				Field cancelOnDecode `yaml:"field"`
			}
			if err := Load(ctx, path, &dst); !errors.Is(err, context.Canceled) {
				t.Errorf("Load = %v, want context.Canceled", err)
			}
		})
	}
}

func TestDecodeCancelledEmptyInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, in := range []string{"", "# only a comment\n"} {
		if err := decode(ctx, []byte(in), &testConfig{}); !errors.Is(err, context.Canceled) {
			t.Errorf("decode(%q) = %v, want context.Canceled", in, err)
		}
		if err := Decode([]byte(in), &testConfig{}); err != nil {
			t.Errorf("Decode(%q) = %v", in, err)
		}
	}
}

// selfInline inlines a pointer to itself: following its inline fields
// never ends.
type selfInline struct {
	Name string      `yaml:"name"`
	Next *selfInline `yaml:",inline"`
}

type inlineA struct {
	B *inlineB `yaml:",inline"`
}

type inlineB struct {
	X string   `yaml:"x"`
	A *inlineA `yaml:",inline"`
}

// diamond inlines the same struct twice without a cycle.
type diamond struct {
	L struct {
		S shared `yaml:",inline"`
	} `yaml:"l"`
	R struct {
		S shared `yaml:",inline"`
	} `yaml:"r"`
}

type shared struct {
	V string `yaml:"v"`
}

func TestDecodeRejectsCyclicInline(t *testing.T) {
	for name, dst := range map[string]any{"self": &selfInline{}, "mutual": &inlineA{}} {
		t.Run(name, func(t *testing.T) {
			if err := Decode([]byte("name: x\n"), dst); err == nil || !strings.Contains(err.Error(), "inlines itself") {
				t.Errorf("Decode = %v, want an inline cycle error", err)
			}
		})
	}
	var d diamond
	if err := Decode([]byte("l: {v: a}\nr: {v: b}\n"), &d); err != nil || d.L.S.V != "a" || d.R.S.V != "b" {
		t.Errorf("Decode(diamond) = %v, %+v", err, d)
	}
}

func TestDecodeStopsBeforeTouchingDst(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dst := testConfig{Name: "default"}
	if err := decode(ctx, []byte("name: x\n"), &dst); !errors.Is(err, context.Canceled) {
		t.Errorf("decode = %v, want context.Canceled", err)
	}
	if dst.Name != "default" {
		t.Errorf("dst.Name = %q, want it unchanged", dst.Name)
	}
}

type (
	selfPtr *selfPtr
	ptrA    *ptrB
	ptrB    *ptrA
	inlineP struct {
		P selfPtr `yaml:",inline"`
	}
	fieldP struct {
		P selfPtr `yaml:"p"`
	}
)

// TestDecodeRejectsPointerCycles checks that pointer types that point to
// themselves are rejected before decoding instead of looping forever.
func TestDecodeRejectsPointerCycles(t *testing.T) {
	for name, dst := range map[string]any{
		"self":   new(selfPtr),
		"mutual": new(ptrA),
		"inline": &inlineP{},
		"field":  &fieldP{},
	} {
		t.Run(name, func(t *testing.T) {
			for _, in := range []string{"", "null\n", "p: null\n"} {
				err := Decode([]byte(in), dst)
				if err == nil || !strings.Contains(err.Error(), "to itself") {
					t.Errorf("Decode(%q) = %v, want a pointer cycle error", in, err)
				}
			}
		})
	}
}
