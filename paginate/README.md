# `paginate`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#24](https://github.com/yesoreyeram/waft/issues/24). This placeholder is replaced by the module's own README when it is implemented.

Page through any API safely.

## Scope

- Strategies: cursor (body path or header), offset/limit, page number, Link header (RFC 8288), next URL
- Guards: max pages, max rows, repeated cursor, empty page
- Serializable checkpoint to resume after a failure
- Yields pages through `iter.Seq2`; takes a fetch function, so it has no HTTP dependency

## Facts

- **Module path:** `github.com/yesoreyeram/waft/paginate`
- **Depends on:** `faults`
- **License:** Apache-2.0
