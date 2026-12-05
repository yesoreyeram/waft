# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Load(ctx, path, dst)` and `Decode`: strict YAML decoding with line-numbered errors that never quote values. Floats are rejected for integer fields (see Changed), following aliases and merge precedence with keys compared by type, as yaml.v3 does. A linear pass rejects duplicate keys and documents over 2^22 nodes or 2^25 key pairs (aliases expanded) before yaml.v3, whose duplicate check is quadratic, sees them. `Load` reads only regular files, opening without blocking on Unix, and honours the context.
- `Env`: explicit environment overrides for string, int, bool, duration, comma-separated list, `SecretRef` and `Sensitive` fields.
- `Validator`, `Errors` and `FieldError`: validation that reports every problem with its field path. `Errors.Nest` finds field errors through wrapping and in every error of a join.
- `SecretRef`: references to secrets (`env://`, `file:///`, `vault://path#key`) that reject literal values. It is a struct created by `ParseSecretRef`, decoding or `Env`, so it cannot hold an invalid reference; `IsZero` reports an unset one. In YAML it must be a string (`!!str`).
- `Sensitive` and `Describe`: render the effective configuration with sensitive values redacted. `Sensitive` is a struct created with `NewSensitive` and read with `Reveal`; in YAML it must be a string (`!!str`). It holds its value behind a pointer, so it is not comparable with `==` and cannot be a map key, and as an unexported field it prints only an address. Both types implement `fmt.Formatter`, `slog.LogValuer` and `encoding.TextMarshaler`, which JSON and YAML use for values and map keys, so no formatting or encoding path leaks a value. `Describe` errors name only the Go type, never the encoder's message or a marshaler's panic.

### Changed

- Integer fields reject every YAML float (`!!float`), not only those with a fractional part: `8080.0`, `1e3` and `9007199254740993.0` (which `float64` rounds) are errors. Write integers as integers (`8080`). Float fields are unaffected.
