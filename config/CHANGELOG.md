# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Load(ctx, path, dst)` and `Decode`: strict YAML decoding with line-numbered errors that never quote values. Floats are rejected for integer fields (see Changed), following aliases and merge precedence. A linear pass rejects duplicate keys and documents over 2^22 nodes, 2^25 key pairs or 64 MiB of scalar text (aliases expanded) before yaml.v3, whose duplicate check is quadratic, sees them. `Load` reads only regular files, opening without blocking on Unix, and honours the context.
- `Env`: explicit environment overrides for string, int, bool, duration, comma-separated list, `SecretRef` and `Sensitive` fields.
- `Validator`, `Errors` and `FieldError`: validation that reports every problem with its field path. `Errors.Nest` finds field errors through wrapping and in every error of a join.
- `SecretRef`: references to secrets (`env://`, `file:///`, `vault://path#key`) that reject literal values. It is a struct created by `ParseSecretRef`, decoding or `Env`, so it cannot hold an invalid reference; `IsZero` reports an unset one. In YAML it must be a string (`!!str`).
- `Sensitive` and `Describe`: render the effective configuration with sensitive values redacted. `Sensitive` is a struct created with `NewSensitive` and read with `Reveal`; in YAML it must be a string (`!!str`). It holds its value behind a pointer, so it is not comparable with `==` and cannot be a map key, and as an unexported field it prints only an address. Both types implement `fmt.Formatter`, `slog.LogValuer` and `encoding.TextMarshaler`, which JSON and YAML use for values and map keys, so no formatting or encoding path leaks a value. `Describe` errors name only the Go type, never the encoder's message or a marshaler's panic.

### Changed

- Integer fields reject every YAML float (`!!float`), not only those with a fractional part: `8080.0`, `1e3` and `9007199254740993.0` (which `float64` rounds) are errors. Write integers as integers (`8080`). Float fields are unaffected.
- `Decode` and `Load` accept a configuration subset of YAML: every mapping key must be an untagged string, plain or quoted (or the merge key `<<`); keys such as `1`, `true`, `~`, `!!binary ...`, other tags, aliases and collections are errors at the key's line. Destination maps must have keys of type `string`: other key types, named string types included, are rejected before decoding. Together these let the float check match yaml.v3's key resolution exactly.
- `,inline` fields are resolved as yaml.v3 resolves them: inlined structs with their own `UnmarshalYAML` contribute no fields, and only a struct's own `,inline` map takes unknown keys.
- Decode errors take line numbers only from the parsed document. The text of yaml.v3 type errors and of custom unmarshaler errors is discarded: wrong scalar types are reported as `line N: invalid value for int` rather than `cannot unmarshal !!str into int`.
- `Decode` checks the document against the destination type before decoding, without running custom unmarshalers, and decodes only if the check passes, so `dst` is unchanged when it reports problems. Custom `UnmarshalYAML` and `UnmarshalText` methods run exactly once, in the single yaml.v3 decode; they are no longer replayed on zero values to find line numbers. A value they reject, and a panic in them, is reported as the single problem `a value was rejected by its type's unmarshaler`, with no line, message or panic value. Previously such a panic escaped `Decode`.
- Arrays of the wrong length are reported at their line (`line 1: invalid array: want 2 elements but got 1`) along with the other problems, and a merge of anything but a mapping or a sequence of mappings at the merge's line.
- `yaml.Node` fields take any subtree unchecked, as in yaml.v3, instead of being checked against `yaml.Node`'s own fields. Destination types holding `*yaml.Node`, which yaml.v3 decodes as a struct, are rejected before decoding; `dst` itself may be a `*yaml.Node`, which receives the whole document.
- Every node is checked once per destination type, however many aliases repeat it, and values for `any` are checked node by node. yaml.v3's own alias limit is reported as `document contains excessive aliasing`.
- A differential fuzz test, `FuzzDecodeMatchesYAMLv3`, checks that `Decode` accepts what yaml.v3 with `KnownFields(true)` accepts, apart from the documented rules, and decodes the same values.
- `Load` never reports success once its context is done: decoding checks the context before and after decoding into the destination, and returns `ctx.Err()` (the destination is unchanged if decoding into it had not begun).
- A destination type that reaches itself through `,inline` fields (directly or through pointers) is an error before decoding instead of exhausting the stack; diamond-shaped inlining is still accepted.
- `Load` returns the context's error whenever the context is done by the time decoding returns, also when an unmarshaler fails or panics after the cancellation, or the file is empty or holds only comments.
- Pointer types that point to themselves (`type P *P`, or `type A *B; type B *A`), as a destination or a field, inline or not, are an error before decoding instead of an endless loop.
- A destination struct whose `,inline` fields reach the same struct more than once (through a cycle or by sharing) is an error before decoding: shared inlining at each of n levels made every key lookup walk 2^n copies. The differential tests compare decoded values field by field (NaN equal to NaN) instead of through their YAML encoding, which redacts `Sensitive` and could hide a changed secret.
- `Describe` walks the value before encoding it, without calling its methods, and refuses one that refers to itself, is nested more than 100 deep or would expand to more than 2^20 values, with an error naming only its type: yaml.v3 follows references without a bound, and the stack overflow or exhausted memory that follows cannot be recovered.
