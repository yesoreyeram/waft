# config

Typed configuration for Waft programs: defaults in code, a YAML file, explicit environment overrides, and validation that reports every problem at once. Start-up fails fast on any error.

## Usage

```go
type Config struct {
	HTTP struct {
		Addr    string        `yaml:"addr"`
		Timeout time.Duration `yaml:"timeout"`
		Origins []string      `yaml:"origins"`
	} `yaml:"http"`
	DB struct {
		User     config.Sensitive `yaml:"user"`     // printed as [redacted]
		Password config.SecretRef `yaml:"password"` // env://, file:/// or vault:// only
	} `yaml:"db"`
}

func load(ctx context.Context) (Config, error) {
	var cfg Config
	cfg.HTTP.Addr = ":8080" // 1. defaults
	cfg.HTTP.Timeout = 30 * time.Second

	if err := config.Load(ctx, "waft.yaml", &cfg); err != nil { // 2. file
		return cfg, err
	}
	env := config.Env{ // 3. environment, mapped by hand
		"WAFT_HTTP_ADDR":    &cfg.HTTP.Addr,
		"WAFT_HTTP_TIMEOUT": &cfg.HTTP.Timeout,
		"WAFT_HTTP_ORIGINS": &cfg.HTTP.Origins, // comma-separated
		"WAFT_DB_PASSWORD":  &cfg.DB.Password,
	}
	if err := env.Apply(os.LookupEnv); err != nil {
		return cfg, err
	}
	if err := cfg.Validate(); err != nil { // 4. validation
		return cfg, err
	}
	effective, _ := config.Describe(cfg) // Sensitive values redacted
	slog.Info("configuration loaded", "config", effective)
	return cfg, nil
}

func (c Config) Validate() error {
	var errs config.Errors
	if c.HTTP.Addr == "" {
		errs.Add("http.addr", "must not be empty")
	}
	if c.HTTP.Timeout <= 0 {
		errs.Addf("http.timeout", "must be positive, got %s", c.HTTP.Timeout)
	}
	errs.Nest("db.password", c.DB.Password.Validate())
	return errs.Err() // nil, or every problem: "http.addr: must not be empty\n..."
}
```

## What it does

- **Strict YAML.** `Load` and `Decode` reject unknown keys, duplicate keys, wrong types and multiple documents, listing every problem with its line number (`line 3: field adress not found in type main.HTTP`, `line 4: invalid value for int`). Integer fields take only integers: any float (`!!float`), such as `8080.5`, `8080.0`, `1e3` or `9007199254740993.0`, is rejected, because yaml.v3 converts floats through `float64` and would truncate or round them; write `8080`. Float fields accept both. The check follows aliases and YAML merge precedence.
- **A configuration subset of YAML.** Every mapping key must be an untagged string, plain or quoted: keys such as `1`, `true`, `~`, `!!str port`, `!!binary cG9ydA==`, `[a]` or an alias are errors (`line 2: mapping key must be an untagged string`); quote them (`"1": x`) instead. The merge key `<<` works, and the mappings it merges follow the same rule. Every map that is decoded into must have keys of type `string`: a destination holding `map[int]T`, `map[*string]T`, `map[any]T`, a struct key or a named string key type is an error before decoding. (Types with their own `UnmarshalYAML`, and fields ignored with `yaml:"-"`, may hold any map.) With these rules every key decodes to its text, so the float check compares keys exactly as yaml.v3 does. `,inline` fields follow yaml.v3: inlined structs that decode themselves contribute no fields, and only a struct's own `,inline` map takes its unknown keys.
- **Errors never quote the file.** Problems are written from the parsed document and the destination type, never copied from yaml.v3's messages or those of a custom `UnmarshalYAML`, which may repeat the input. Line numbers come from the document's nodes, Go types from the destination, and mapping keys are shown only when they look like identifiers.
- **Check first, decode once.** `Decode` first walks the document against the destination type without running any custom unmarshaler, and reports unknown fields, wrong kinds, wrong scalar values, array lengths and floats for integers, each with its line. If it finds any, `dst` is left unchanged. Values that custom code decodes (types with `UnmarshalYAML`, scalars for types with `UnmarshalText` such as `time.Time`, non-empty interfaces) and `yaml.Node` fields, which hold the raw subtree, are not checked then; `SecretRef` and `Sensitive` are. Only then does yaml.v3 decode into `dst`, running each custom unmarshaler exactly once. If one rejects its value or panics, the error is the single problem `a value was rejected by its type's unmarshaler`, without a line, the unmarshaler's message or the panic value, and `dst` may be partly updated. A destination holding a `*yaml.Node` field, element or value is rejected (yaml.v3 decodes it as a struct; use `yaml.Node`), but `dst` itself may be a `*yaml.Node`, which receives the whole document.
- **Bounded work.** Before decoding, a linear pass over the parsed document rejects duplicate mapping keys (reporting the first) and documents too costly to decode: more than 2^22 nodes, 2^25 pairs of keys within mappings (about 8,000 keys in one mapping) or 64 MiB of scalar text, counting every alias as a copy of its anchor, so an aliased large scalar cannot be decoded many times. yaml.v3 compares every pair of keys in a mapping and records an error for each duplicate pair, so without this pass a 50 KiB file could cost gigabytes, and a 4 MiB file of distinct keys minutes.
- **Bounded, cancellable reads.** `Load` takes a `context.Context`, reads only regular files (no directories, FIFOs or devices; on Unix it opens without blocking, so a path swapped for a FIFO is rejected rather than waited on) and limits them to 4 MiB.
- **Explicit environment overrides.** `Env` maps variable names to field pointers: `*string`, `*int`, `*bool`, `*time.Duration`, `*[]string` (comma-separated), `*SecretRef`, `*Sensitive`. The map is the documentation of the variables a program reads. Mapping mistakes (nil or unsupported pointers) fail even when the variable is unset. Errors never include variable values.
- **Validation.** Types implement `Validator`. `Errors` collects problems with exact paths; `Nest` prefixes the problems of a part (`http` + `addr` gives `http.addr`, `origins` + `[2]` gives `origins[2]`), finding field errors through wrapping and in every error of an `errors.Join`.
- **Secret references.** `SecretRef` accepts only `env://NAME`, `file:///absolute/clean/path` and `vault://path#key`; it is set only by `ParseSecretRef`, decoding or `Env`, so it never holds anything else. A literal secret fails to load, and the error does not repeat it. In YAML, `SecretRef` and `Sensitive` must be strings: other scalars (`1234`, `true`) and other tags (`!!int`) are rejected. Resolving references belongs to the `secrets` module.
- **Redacted output.** `Sensitive` (created with `NewSensitive`, read with `Reveal`) prints (with every `fmt` verb), logs and encodes (YAML, JSON, text) as `[redacted]`. The value sits behind a pointer, so a `Sensitive` in an unexported struct field, which `fmt` and `slog` print without calling its methods, shows only an address. `Sensitive` is therefore not comparable with `==` and cannot be a map key; compare with `Reveal` or `reflect.DeepEqual`. `Describe` renders the effective configuration as YAML; if it cannot, its error names only the Go type.

## Non-goals

- Struct-tag driven environment binding, flags parsing or reflection-based wiring.
- Resolving secret references (see `secrets`).
- Hot reloading, remote configuration sources, or formats other than YAML.
- Redacting plain `string` fields: use `SecretRef` or `Sensitive` for anything that must not be printed.

## Dependencies

`go.yaml.in/yaml/v3`, the maintained home of yaml.v3: the standard library has no YAML decoder, and yaml.v3 gives strict decoding with line numbers.
