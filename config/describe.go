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
func Describe(cfg any) (out string, err error) {
	// yaml.v3 panics on types it cannot encode, such as funcs and channels.
	defer func() {
		if r := recover(); r != nil {
			out, err = "", fmt.Errorf("config: describe: %v", r)
		}
	}()
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return "", fmt.Errorf("config: describe: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("config: describe: %w", err)
	}
	return buf.String(), nil
}
