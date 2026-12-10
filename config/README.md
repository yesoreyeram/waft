# `config`

Typed program configuration. A program declares its settings as a plain Go struct, sets defaults in code, then loads a YAML file and environment overrides. Every validation problem is reported at once, so start-up fails fast.

## When to use

- Your service or tool reads settings from a YAML file and environment variables.
- You want secrets referenced by name (`env://`, `file://`, `vault://`) rather than stored in the file.
- You want values that are sensitive to be redacted when the config is printed.

## Example

```go
type Config struct {
	HTTP struct {
		Addr    string        `yaml:"addr"`
		Timeout time.Duration `yaml:"timeout"`
	} `yaml:"http"`
}

cfg := Config{}
cfg.HTTP.Addr = ":8080"              // defaults in code
cfg.HTTP.Timeout = 30 * time.Second

if err := config.Load(ctx, "waft.yaml", &cfg); err != nil { // file overrides defaults
	return err
}
```

`config.Describe(cfg)` prints the effective settings. Only fields of type `config.Sensitive` are masked as `[redacted]`, and `SecretRef` fields show their reference. Ordinary strings are printed unchanged, even ones named `password`, so declare secrets with `config.Sensitive`.

## Learn more

- `go doc github.com/yesoreyeram/waft/config` for the full reference.
