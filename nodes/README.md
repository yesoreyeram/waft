# `nodes`

> **Status: planned, not implemented yet.** Layer 4 (Workflow engine). Tracked in [#39](https://github.com/yesoreyeram/waft/issues/39). This placeholder is replaced by the module's own README when it is implemented.

Standard node library.

## Scope

- `NodeKind` interface with config validation
- Kinds: source (connector, SQL, HTTP), extract, transform, combine (join, as-of, union), flow (loop, if, switch, merge), output, approval, action

## Facts

- **Module path:** `github.com/yesoreyeram/waft/nodes`
- **Depends on:** `engine`, `connector`, `sqlsource`, `extract`, `transform`, `join`, `actions`
- **License:** AGPL-3.0
