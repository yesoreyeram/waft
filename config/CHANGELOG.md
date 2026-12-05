# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Load(ctx, path, dst)` and `Decode`: strict YAML decoding with line-numbered errors that never quote values. Fractions for integer fields are rejected; `Load` reads only regular files and honours the context.
- `Env`: explicit environment overrides for string, int, bool, duration, comma-separated list, `SecretRef` and `Sensitive` fields.
- `Validator`, `Errors` and `FieldError`: validation that reports every problem with its field path.
- `SecretRef`: references to secrets (`env://`, `file:///`, `vault://path#key`) that reject literal values.
- `Sensitive` and `Describe`: render the effective configuration with sensitive values redacted. `Sensitive` and `SecretRef` implement `fmt.Formatter`, `json.Marshaler` and `encoding.TextMarshaler` so no formatting or encoding path leaks a value.
