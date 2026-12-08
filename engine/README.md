# `engine`

> **Status: planned, not implemented yet.** Layer 4 (Workflow engine). Tracked in [#38](https://github.com/yesoreyeram/waft/issues/38). This placeholder is replaced by the module's own README when it is implemented.

Execute plans.

## Scope

- Bounded parallel scheduler; per-node `on_error` (fail, partial, stale, fallback); budgets (calls, rows, bytes, time); deadlines and cancellation
- Loops with adaptive concurrency; per-node cache
- Query mode (stateless) and action mode (durable): `RunStore` interface for checkpoints, resume and idempotency
- One trace per run and one span per node; audit events; run metrics

## Facts

- **Module path:** `github.com/yesoreyeram/waft/engine`
- **Depends on:** `workflow`, `frame`, `resilience`, `obs`, `audit`, `faults`
- **License:** AGPL-3.0
