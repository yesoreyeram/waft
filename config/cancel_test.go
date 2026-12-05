package config

import (
	"context"
	"errors"
	"testing"

	"go.yaml.in/yaml/v3"
)

// cancelOnDecode cancels its context when yaml.v3 decodes it, standing in
// for a context that is done while Load decodes.
type cancelOnDecode struct{ Value string }

var cancelDecoding context.CancelFunc

func (c *cancelOnDecode) UnmarshalYAML(n *yaml.Node) error {
	cancelDecoding()
	return n.Decode(&c.Value)
}

func TestLoadCancelledWhileDecoding(t *testing.T) {
	path := writeFile(t, "field: x\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelDecoding = cancel
	var dst struct {
		Field cancelOnDecode `yaml:"field"`
	}
	if err := Load(ctx, path, &dst); !errors.Is(err, context.Canceled) {
		t.Errorf("Load = %v, want context.Canceled", err)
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
