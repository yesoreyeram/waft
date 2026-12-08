# `secrets`

> **Status: planned, not implemented yet.** Layer 1 (Platform services). Tracked in [#18](https://github.com/yesoreyeram/waft/issues/18). This placeholder is replaced by the module's own README when it is implemented.

Resolve secret references without ever exposing values.

## Scope

- `Store` interface: `Get(ctx, ref) (Secret, error)`; env and file implementations here; Vault in a separate `secrets/vault` module
- `Secret` type whose `String`, `Format`, `MarshalJSON` and `LogValue` always print `[redacted]`; `Reveal()` is the only way to the value
- Caching with TTL and rotation support
- Audit hook on every access (who, which reference, never the value)

## Facts

- **Module path:** `github.com/yesoreyeram/waft/secrets`
- **Depends on:** `faults`, `obs`, `redact`
- **License:** Apache-2.0
