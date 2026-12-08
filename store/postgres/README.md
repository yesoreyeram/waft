# `store/postgres`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#43](https://github.com/yesoreyeram/waft/issues/43). This placeholder is replaced by the module's own README when it is implemented.

PostgreSQL implementation of the `store` interfaces, for production and high-availability deployments.

## Scope

- Implements the `store` repositories with embedded, versioned migrations
- Bounded pool, statement timeouts, context on every query
- Row-level locking for approvals and run state

## Facts

- **Module path:** `github.com/yesoreyeram/waft/store/postgres`
- **Depends on:** `store`, a PostgreSQL driver chosen in an ADR
- **License:** AGPL-3.0
