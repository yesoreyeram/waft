# `secrets/vault`

> **Status: planned, not implemented yet.** Layer 1 (Platform services). Tracked in [#18](https://github.com/yesoreyeram/waft/issues/18). This placeholder is replaced by the module's own README when it is implemented.

HashiCorp Vault backend for `secrets`, in its own module so the Vault client dependency stays out of the core `secrets` module.

## Scope

- Implements the `secrets.Store` interface for Vault KV v1 and v2
- Token, AppRole and Kubernetes auth; lease renewal and rotation
- Every access goes through the `secrets` audit hook; values never reach logs, spans or errors

## Facts

- **Module path:** `github.com/yesoreyeram/waft/secrets/vault`
- **Depends on:** `secrets`, `faults`, `obs`, the Vault API client
- **License:** Apache-2.0
