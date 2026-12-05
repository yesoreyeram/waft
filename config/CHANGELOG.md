# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Load(ctx, path, dst)` and `Decode`: strict YAML decoding with line-numbered errors that never quote values. Fractions for integer fields are rejected; `Load` reads only regular files and honours the context.
- `Env`: explicit environment overrides for string, int, bool, duration, comma-separated list, `SecretRef` and `Sensitive` fields.
- `Validator`, `Errors` and `FieldError`: validation that reports every problem with its field path.
- `SecretRef`: references to secrets (`env://`, `file:///`, `vault://path#key`) that reject literal values. It is a struct created by `ParseSecretRef`, decoding or `Env`, so it cannot hold an invalid reference; `IsZero` reports an unset one.
- `Sensitive` and `Describe`: render the effective configuration with sensitive values redacted. `Sensitive` is a struct created with `NewSensitive` and read with `Reveal`. Both types implement `fmt.Formatter`, `slog.LogValuer` and `encoding.TextMarshaler`, which JSON and YAML use for values and map keys, so no formatting or encoding path leaks a value. `Describe` errors name only the Go type, never the encoder's message or a marshaler's panic.
