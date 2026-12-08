# `connector/sql`

> **Status: planned, not implemented yet.** Layer 3 (Connector runtime). Tracked in [#62](https://github.com/yesoreyeram/waft/issues/62). Design: [ADR 0002](../../docs/adr/0002-sql-connectors.md). This placeholder is replaced by the module's own README when it is implemented.

Run SQL connections declared in manifests, with the same governance as HTTP connectors.

## Scope

- Runs the manifest's named, parameterised queries in read-only transactions through `sqlsource`. Free-form SQL runs only when the manifest enables it and the caller passes an authorization decision.
- DSN assembled at connect time from manifest fields and a `secrets` reference; never stored, logged or put in errors. Driver errors are replaced by safe `faults` errors (class, SQLSTATE or vendor code), not wrapped.
- Every network dial goes through `netguard`'s `DialContext`; database hosts join the manifest's egress list.
- One bounded `*sql.DB` per connection, with health checks and replacement on secret rotation.
- Pushdown only into declared query parameters. A span and an audit record for every query.
- Drivers in their own modules: `postgres`, `mysql`, `sqlite` and `mssql`. SQLite is local-file only: off by default, read-only, and limited to directories the deployment allows.

## Facts

- **Module path:** `github.com/yesoreyeram/waft/connector/sql`
- **Depends on:** `connector`, `manifest`, `sqlsource`, `secrets`, `netguard`, `audit`, `obs`, `faults`
- **License:** AGPL-3.0
