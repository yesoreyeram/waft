// Package config loads typed configuration explicitly: defaults in code,
// then a YAML file, then environment overrides, then validation that
// reports every problem at once. Start-up fails fast on any error.
//
// A program declares its configuration as a plain struct, sets the defaults,
// and loads in this order:
//
//	cfg := Config{HTTP: HTTP{Addr: ":8080", Timeout: 30 * time.Second}} // defaults
//	if err := config.Load(ctx, "waft.yaml", &cfg); err != nil {          // file
//		return err
//	}
//	env := config.Env{                                                   // overrides
//		"WAFT_HTTP_ADDR":    &cfg.HTTP.Addr,
//		"WAFT_HTTP_TIMEOUT": &cfg.HTTP.Timeout,
//	}
//	if err := env.Apply(os.LookupEnv); err != nil {
//		return err
//	}
//	if err := cfg.Validate(); err != nil {                               // validation
//		return err
//	}
//
// There is no struct-tag magic and no reflection-based wiring: the YAML
// decoder maps keys to fields as yaml.v3 does, and every environment
// variable is mapped to a field by hand in an [Env], which also documents
// the variables the program reads.
//
// Secrets never appear in configuration. A [SecretRef] holds only a
// reference (env://NAME, file:///path or vault://path#key) that a secrets
// store resolves later. Other values that must not be printed use the
// [Sensitive] type. [Describe] renders the effective configuration with
// Sensitive values redacted, for start-up logs and debugging.
package config
