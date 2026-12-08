# `store`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#43](https://github.com/yesoreyeram/waft/issues/43). This placeholder is replaced by the module's own README when it is implemented.

Persistence for registry, runs, actions, approvals and the audit index.

## Scope

- Implements the repository interfaces defined by `registry`, `engine` and `actions`
- SQLite (`store/sqlite`, pure Go) and Postgres (`store/postgres`, pgx) in separate modules
- Embedded, versioned migrations; transactions; optional encryption of sensitive columns
- One shared contract test suite run against every implementation

## Facts

- **Module path:** `github.com/yesoreyeram/waft/store`
- **Depends on:** `registry`, `engine`, `actions`, `faults`
- **License:** AGPL-3.0
