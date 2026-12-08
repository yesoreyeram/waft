# `actions`

> **Status: planned, not implemented yet.** Layer 4 (Workflow engine). Tracked in [#41](https://github.com/yesoreyeram/waft/issues/41). This placeholder is replaced by the module's own README when it is implemented.

Safe writes.

## Scope

- Lifecycle: proposed, approved or rejected, executing, succeeded, failed, compensated
- Idempotency keys; preview and dry run; approval rules (no self-approval for agents, quorum, expiry)
- Compensating steps; `ActionStore` interface; audit event for every transition

## Facts

- **Module path:** `github.com/yesoreyeram/waft/actions`
- **Depends on:** `policy`, `audit`, `faults`
- **License:** AGPL-3.0
