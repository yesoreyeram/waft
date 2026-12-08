# `manifest`

> **Status: planned, not implemented yet.** Layer 3 (Connector runtime). Tracked in [#33](https://github.com/yesoreyeram/waft/issues/33). This placeholder is replaced by the module's own README when it is implemented.

Connector manifest spec in Go.

## Scope

- Types: connection, credentials, auth entries with basis, entities, operations, pagination, extraction, pushdown, actions, limits, examples, provenance, uid
- JSON Schema published to `spec/manifest`; `Load` and `Validate` with exact error paths
- `apiVersion` with migrations between versions; canonical form and hash for signing
- Derived egress list

## Facts

- **Module path:** `github.com/yesoreyeram/waft/manifest`
- **Depends on:** `faults`, `config`, `go.yaml.in/yaml/v3`
- **License:** AGPL-3.0
