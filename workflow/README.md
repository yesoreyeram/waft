# `workflow`

> **Status: planned, not implemented yet.** Layer 4 (Workflow engine). Tracked in [#37](https://github.com/yesoreyeram/waft/issues/37). This placeholder is replaced by the module's own README when it is implemented.

Workflow definitions.

## Scope

- Model: nodes, edges, parameters, policy; YAML load; JSON Schema in `spec/workflow`
- Validation: cycles, missing inputs, type compatibility, unknown node kinds
- Compile to an immutable plan (topological stages, fused pure transforms); version hash

## Facts

- **Module path:** `github.com/yesoreyeram/waft/workflow`
- **Depends on:** `frame`, `faults`, `go.yaml.in/yaml/v3`
- **License:** AGPL-3.0
