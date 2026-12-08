# `api`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#44](https://github.com/yesoreyeram/waft/issues/44). This placeholder is replaced by the module's own README when it is implemented.

HTTP/JSON API.

## Scope

- OpenAPI 3.1 spec as the source of truth; versioned under `/v1`
- Resources: connectors, manifests, workflows, runs, actions, approvals, catalog search
- OIDC and API key authentication; authorization through `policy`; audit for every change
- Request ids, per-caller rate limits, ETags for optimistic concurrency, RFC 9457 errors from `faults`

## Facts

- **Module path:** `github.com/yesoreyeram/waft/api`
- **Depends on:** `engine`, `registry`, `policy`, `actions`, `obs`, `audit`
- **License:** AGPL-3.0
