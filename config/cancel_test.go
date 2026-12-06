package config

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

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

// sh0 to sh40 form a chain in which each type inlines the one below it
// twice, so the inline tree of sh40 holds 2^40 copies of sh0.
type sh0 struct{}

type sh1 struct {
	A  *sh0   `yaml:",inline"`
	B  *sh0   `yaml:",inline"`
	K1 string `yaml:"k1"`
}

type sh2 struct {
	A  *sh1   `yaml:",inline"`
	B  *sh1   `yaml:",inline"`
	K2 string `yaml:"k2"`
}

type sh3 struct {
	A  *sh2   `yaml:",inline"`
	B  *sh2   `yaml:",inline"`
	K3 string `yaml:"k3"`
}

type sh4 struct {
	A  *sh3   `yaml:",inline"`
	B  *sh3   `yaml:",inline"`
	K4 string `yaml:"k4"`
}

type sh5 struct {
	A  *sh4   `yaml:",inline"`
	B  *sh4   `yaml:",inline"`
	K5 string `yaml:"k5"`
}

type sh6 struct {
	A  *sh5   `yaml:",inline"`
	B  *sh5   `yaml:",inline"`
	K6 string `yaml:"k6"`
}

type sh7 struct {
	A  *sh6   `yaml:",inline"`
	B  *sh6   `yaml:",inline"`
	K7 string `yaml:"k7"`
}

type sh8 struct {
	A  *sh7   `yaml:",inline"`
	B  *sh7   `yaml:",inline"`
	K8 string `yaml:"k8"`
}

type sh9 struct {
	A  *sh8   `yaml:",inline"`
	B  *sh8   `yaml:",inline"`
	K9 string `yaml:"k9"`
}

type sh10 struct {
	A   *sh9   `yaml:",inline"`
	B   *sh9   `yaml:",inline"`
	K10 string `yaml:"k10"`
}

type sh11 struct {
	A   *sh10  `yaml:",inline"`
	B   *sh10  `yaml:",inline"`
	K11 string `yaml:"k11"`
}

type sh12 struct {
	A   *sh11  `yaml:",inline"`
	B   *sh11  `yaml:",inline"`
	K12 string `yaml:"k12"`
}

type sh13 struct {
	A   *sh12  `yaml:",inline"`
	B   *sh12  `yaml:",inline"`
	K13 string `yaml:"k13"`
}

type sh14 struct {
	A   *sh13  `yaml:",inline"`
	B   *sh13  `yaml:",inline"`
	K14 string `yaml:"k14"`
}

type sh15 struct {
	A   *sh14  `yaml:",inline"`
	B   *sh14  `yaml:",inline"`
	K15 string `yaml:"k15"`
}

type sh16 struct {
	A   *sh15  `yaml:",inline"`
	B   *sh15  `yaml:",inline"`
	K16 string `yaml:"k16"`
}

type sh17 struct {
	A   *sh16  `yaml:",inline"`
	B   *sh16  `yaml:",inline"`
	K17 string `yaml:"k17"`
}

type sh18 struct {
	A   *sh17  `yaml:",inline"`
	B   *sh17  `yaml:",inline"`
	K18 string `yaml:"k18"`
}

type sh19 struct {
	A   *sh18  `yaml:",inline"`
	B   *sh18  `yaml:",inline"`
	K19 string `yaml:"k19"`
}

type sh20 struct {
	A   *sh19  `yaml:",inline"`
	B   *sh19  `yaml:",inline"`
	K20 string `yaml:"k20"`
}

type sh21 struct {
	A   *sh20  `yaml:",inline"`
	B   *sh20  `yaml:",inline"`
	K21 string `yaml:"k21"`
}

type sh22 struct {
	A   *sh21  `yaml:",inline"`
	B   *sh21  `yaml:",inline"`
	K22 string `yaml:"k22"`
}

type sh23 struct {
	A   *sh22  `yaml:",inline"`
	B   *sh22  `yaml:",inline"`
	K23 string `yaml:"k23"`
}

type sh24 struct {
	A   *sh23  `yaml:",inline"`
	B   *sh23  `yaml:",inline"`
	K24 string `yaml:"k24"`
}

type sh25 struct {
	A   *sh24  `yaml:",inline"`
	B   *sh24  `yaml:",inline"`
	K25 string `yaml:"k25"`
}

type sh26 struct {
	A   *sh25  `yaml:",inline"`
	B   *sh25  `yaml:",inline"`
	K26 string `yaml:"k26"`
}

type sh27 struct {
	A   *sh26  `yaml:",inline"`
	B   *sh26  `yaml:",inline"`
	K27 string `yaml:"k27"`
}

type sh28 struct {
	A   *sh27  `yaml:",inline"`
	B   *sh27  `yaml:",inline"`
	K28 string `yaml:"k28"`
}

type sh29 struct {
	A   *sh28  `yaml:",inline"`
	B   *sh28  `yaml:",inline"`
	K29 string `yaml:"k29"`
}

type sh30 struct {
	A   *sh29  `yaml:",inline"`
	B   *sh29  `yaml:",inline"`
	K30 string `yaml:"k30"`
}

type sh31 struct {
	A   *sh30  `yaml:",inline"`
	B   *sh30  `yaml:",inline"`
	K31 string `yaml:"k31"`
}

type sh32 struct {
	A   *sh31  `yaml:",inline"`
	B   *sh31  `yaml:",inline"`
	K32 string `yaml:"k32"`
}

type sh33 struct {
	A   *sh32  `yaml:",inline"`
	B   *sh32  `yaml:",inline"`
	K33 string `yaml:"k33"`
}

type sh34 struct {
	A   *sh33  `yaml:",inline"`
	B   *sh33  `yaml:",inline"`
	K34 string `yaml:"k34"`
}

type sh35 struct {
	A   *sh34  `yaml:",inline"`
	B   *sh34  `yaml:",inline"`
	K35 string `yaml:"k35"`
}

type sh36 struct {
	A   *sh35  `yaml:",inline"`
	B   *sh35  `yaml:",inline"`
	K36 string `yaml:"k36"`
}

type sh37 struct {
	A   *sh36  `yaml:",inline"`
	B   *sh36  `yaml:",inline"`
	K37 string `yaml:"k37"`
}

type sh38 struct {
	A   *sh37  `yaml:",inline"`
	B   *sh37  `yaml:",inline"`
	K38 string `yaml:"k38"`
}

type sh39 struct {
	A   *sh38  `yaml:",inline"`
	B   *sh38  `yaml:",inline"`
	K39 string `yaml:"k39"`
}

type sh40 struct {
	A   *sh39  `yaml:",inline"`
	B   *sh39  `yaml:",inline"`
	K40 string `yaml:"k40"`
}

func TestDecodeRejectsSharedInline(t *testing.T) {
	done := make(chan error, 1)
	go func() { done <- Decode([]byte("unknown: 1\n"), &sh40{}) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Errorf("Decode = %v, want a repeated inline error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Decode did not return: the inline tree is walked exponentially")
	}
	// One inline struct, once, is fine.
	type once struct {
		S shared `yaml:",inline"`
		N string `yaml:"n"`
	}
	var o once
	if err := Decode([]byte("v: a\nn: b\n"), &o); err != nil || o.S.V != "a" || o.N != "b" {
		t.Errorf("Decode(once) = %v, %+v", err, o)
	}
}

// TestSameValueSeesSensitiveFields checks that the differential tests'
// comparison is not fooled by redacted encodings.
func TestSameValueSeesSensitiveFields(t *testing.T) {
	type holder struct {
		S Sensitive
		F float64
	}
	if sameValue(holder{S: NewSensitive("a")}, holder{S: NewSensitive("b")}) {
		t.Error("sameValue ignores a changed Sensitive value")
	}
	nan := math.NaN()
	if !sameValue(holder{S: NewSensitive("a"), F: nan}, holder{S: NewSensitive("a"), F: nan}) {
		t.Error("sameValue: NaN differs from NaN")
	}
}
