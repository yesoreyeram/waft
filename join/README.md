# `join`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#30](https://github.com/yesoreyeram/waft/issues/30). This placeholder is replaced by the module's own README when it is implemented.

Join frames from different sources.

## Scope

- Inner, left and as-of (backward, with tolerance) joins on one or more keys
- Hash join; null keys never match; right-side fields nullable on left join; name collision suffixes
- Row caps mark the result `truncated`; status and lineage merged from inputs

## Facts

- **Module path:** `github.com/yesoreyeram/waft/join`
- **Depends on:** `frame`, `faults`
- **License:** Apache-2.0
