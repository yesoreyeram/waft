# `registry`

> **Status: planned, not implemented yet.** Layer 3 (Connector runtime). Tracked in [#36](https://github.com/yesoreyeram/waft/issues/36). This placeholder is replaced by the module's own README when it is implemented.

Versioned, signed manifests with trust levels.

## Scope

- Publish, version (semver), list, get, deprecate and diff manifests
- Signatures (ed25519 first) and verification; provenance
- Trust levels draft, verified, certified, with the evidence each transition requires; durable denylist
- Defines its own `Repository` interface; `store` implements it

## Facts

- **Module path:** `github.com/yesoreyeram/waft/registry`
- **Depends on:** `manifest`, `audit`, `faults`
- **License:** AGPL-3.0
