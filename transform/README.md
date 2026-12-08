# `transform`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#29](https://github.com/yesoreyeram/waft/issues/29). This placeholder is replaced by the module's own README when it is implemented.

Pure, deterministic operations on frames.

## Scope

- Filter (typed predicates, null rules), select, rename, cast, sort (nulls last), limit/offset, dedupe
- Group by with count, sum, avg, min, max and percentiles
- Long to wide and wide to long for time series
- Every operation is bounded and keeps status, reasons and lineage

## Facts

- **Module path:** `github.com/yesoreyeram/waft/transform`
- **Depends on:** `frame`, `faults`
- **License:** Apache-2.0
