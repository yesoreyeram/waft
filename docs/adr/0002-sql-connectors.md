# ADR 0002: SQL connectors

- Status: accepted
- Date: 2026-12-08

## Context

Waft has to query SQL databases as well as HTTP APIs, and SQL sources must be governed the same way: declared, credentialed through `secrets`, egress-controlled, audited and subject to policy.

The roadmap plans only `sqlsource` (#31), a layer 2 library that runs read-only SQL into frames with a driver the caller supplies. That leaves these gaps:

- **No declaration.** `manifest` (#33) describes HTTP operations only, so a SQL source cannot be declared, reviewed, signed or published through `registry`.
- **Credentials.** Connection strings embed passwords. Nothing says where they come from or how they stay out of config, logs and errors.
- **Network safety.** `netguard` guards HTTP egress, but a database dial bypasses it. A connection pointed at an internal host is a server-side request forgery risk.
- **Connection lifecycle.** Without bounded pools per connection, concurrent workflows can exhaust database connections.
- **Arbitrary SQL.** Free-form SQL, even read-only, can read data the caller is not entitled to, especially when an agent writes it.
- **Drivers.** "The caller supplies the driver" leaves every deployment to choose and vet its own.
- **Pushdown.** Workflow filters and time ranges cannot reach the `WHERE` clause.

## Decision

1. **Two levels.** `sqlsource` (layer 2, Apache-2.0) stays a small library with no driver and no knowledge of manifests, secrets or policy. A new module, `connector/sql` (layer 3, AGPL-3.0), runs a SQL connection declared in a manifest, the way `connector` runs an HTTP operation.
2. **Declared in manifests.** `manifest` gains a SQL connection kind:
   - driver name, host, port, database and TLS mode;
   - a credentials reference resolved through `secrets`;
   - allowed schemas;
   - **named queries**: SQL text with typed, bound parameters, the result columns and pushdown rules;
   - limits on rows, bytes, statement time and connections.

   SQL text in a manifest is reviewed and signed with the rest of the manifest.
3. **Named queries by default.** `connector/sql` runs only the named queries in the manifest, with bound parameters. Free-form SQL is off unless the manifest enables it. When it is enabled, the caller passes an authorization decision into `connector/sql`; `policy` (#40, layer 4) makes that decision and `nodes` (#39) wires it in. Every run is in a read-only transaction where the database supports one. The database role should also be read-only; the docs require it, since a role is what actually enforces it.
4. **Credentials only through `secrets`.**
   - The DSN is assembled in memory at connect time from the manifest's fields and the resolved secret.
   - It is never stored, logged or put in an error.
   - Errors are wrapped so the DSN and the password never reach logs, spans or audit; `redact` masks URL credentials as a second line of defence.
   - Rotating a secret replaces the pool.
5. **Every dial through `netguard`.** Each driver is given `Guard.DialContext`, so a connection is checked after DNS resolution and just before `connect(2)`, the same as HTTP. Database hosts are part of the manifest's derived egress list. A driver that cannot take a custom dialer is not supported.
6. **Bounded pools.** `connector/sql` keeps one `*sql.DB` per connection and credential version, with the manifest's limits on open and idle connections, idle timeout and connection lifetime, plus a health check. Per-tenant quotas come from `policy`.
7. **Pushdown.** A named query declares the parameters that workflow filters and time ranges may bind, for example `:from` and `:to`. The engine pushes down only into those declared parameters, never by rewriting SQL text.
8. **Drivers in their own modules.** Each supported driver is registered by a small module that adapts the driver's dialer to `netguard`:
   - `connector/sql/postgres` (pgx)
   - `connector/sql/mysql` (go-sql-driver/mysql)
   - `connector/sql/sqlite` (pure Go)
   - `connector/sql/mssql` (go-mssqldb)

   `server` links the vetted set. Importing `connector/sql` alone pulls in no driver. Adding a driver needs an ADR covering its licence, its dialer support and how it maps types.
9. **Results.** Rows become frames through `sqlsource`'s type mapping, with nullability from the driver. Caps that stop a read set the status to `truncated`, and failures carry reasons. Every query gets a span and an audit record: who ran which named query, with which parameter names, never values. Field classifications from the manifest flow into the frame metadata for `policy` masking.

## Consequences

- SQL sources get the governance HTTP connectors have: review and signing, egress control, secret handling, audit and policy.
- `manifest` gains a SQL connection kind, and its JSON Schema and `spec/manifest` grow with it. `discover` (#34) can draft SQL manifests from `information_schema`.
- `sqlsource` stays usable on its own, with no Waft governance, for embedders that bring their own connection.
- Free-form SQL needs layer 4 to authorize it. `connector/sql` alone cannot run it without a decision passed in, so it fails closed.
- Four new driver modules join `go.work` and `layers.json` when they are built; each has its own dependencies and release.
- Integration tests need real databases: testcontainers-go in CI, with SQLite for fast unit tests.
