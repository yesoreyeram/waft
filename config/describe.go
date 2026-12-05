package config

import (
	"bytes"
	"fmt"

	"go.yaml.in/yaml/v3"
)

// Describe renders cfg, the effective configuration, as YAML for start-up
// logs and debugging. [SecretRef] fields show the reference, [Sensitive]
// fields show [Redacted], and durations are written like "30s".
//
// Describe redacts by type: a secret held in a plain string field is
// printed. Keep secrets in SecretRef fields and other sensitive values in
// Sensitive fields.
//
// If cfg cannot be encoded, the error names only the Go type of cfg: the
// encoder's error, or the panic of a custom MarshalYAML method, might
// contain a value.
func Describe(cfg any) (out string, err error) {
	failed := fmt.Errorf("config: describe: value of type %T could not be encoded", cfg)
	// yaml.v3 panics on types it cannot encode, such as funcs and channels.
	defer func() {
		if recover() != nil {
			out, err = "", failed
		}
	}()
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if enc.Encode(cfg) != nil || enc.Close() != nil {
		return "", failed
	}
	return buf.String(), nil
}
