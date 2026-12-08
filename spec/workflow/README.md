# `spec/workflow`

> **Status: planned, not implemented yet.** Tracked in [#10](https://github.com/yesoreyeram/waft/issues/10).

The workflow definition format. A workflow is a graph of nodes that query, join, filter, transform and act across sources.

## Planned contents

- JSON Schema for workflow definitions
- Node catalogue: each standard node's inputs, outputs and settings
- Null-propagation rules: how every node treats null values and `partial` results
- Golden workflows that the Go [`workflow`](../../workflow) module must accept or reject exactly as specified
- Versioning and compatibility policy

## License

Apache-2.0.
