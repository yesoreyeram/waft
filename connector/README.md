# `connector`

> **Status: planned, not implemented yet.** Layer 3 (Connector runtime). Tracked in [#35](https://github.com/yesoreyeram/waft/issues/35). This placeholder is replaced by the module's own README when it is implemented.

Run one manifest operation end to end into frames.

## Scope

- Builds requests from operation and parameters (bound values, pushed-down filters and time ranges)
- Auth, then `httpx`, then `paginate`, then `extract`, producing a `frame.Stream`
- Enforces the manifest's egress, limits and budgets; status and reasons on every frame
- Cache interface (TTL, stale serving); span per page; audit hook; record/replay for verification

## Facts

- **Module path:** `github.com/yesoreyeram/waft/connector`
- **Depends on:** `frame`, `manifest`, `httpx`, `auth`, `paginate`, `extract`, `obs`, `audit`
- **License:** AGPL-3.0
