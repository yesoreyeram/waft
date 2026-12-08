# `sqlsource`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#31](https://github.com/yesoreyeram/waft/issues/31). This placeholder is replaced by the module's own README when it is implemented.

Read-only SQL queries into frames.

## Scope

- Read-only transactions where supported; statement timeout; row and byte caps
- Parameter binding only, never string concatenation
- Column type to frame type mapping, nullability from `ColumnType.Nullable()`
- Optional cost check hook (EXPLAIN) before running; spans per query; caller supplies the driver

## Facts

- **Module path:** `github.com/yesoreyeram/waft/sqlsource`
- **Depends on:** `frame`, `faults`, `obs`
- **License:** Apache-2.0
