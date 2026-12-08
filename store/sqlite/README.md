# `store/sqlite`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#43](https://github.com/yesoreyeram/waft/issues/43). This placeholder is replaced by the module's own README when it is implemented.

SQLite implementation of the `store` interfaces, for single-node and development deployments.

## Scope

- Implements the `store` repositories with embedded, versioned migrations
- WAL mode, bounded connection pool, context on every query

## Facts

- **Module path:** `github.com/yesoreyeram/waft/store/sqlite`
- **Depends on:** `store`, a SQLite driver chosen in an ADR
- **License:** AGPL-3.0
