# `spec`

> **Status: planned, not implemented yet.** Tracked in [#10](https://github.com/yesoreyeram/waft/issues/10).

Language-neutral specifications of Waft's formats, so that clients in any language, agents and other tools can read and write them without the Go code. Golden tests keep each spec in sync with the Go modules that implement it.

## Planned

- [`frame/`](frame): JSON wire format of a frame, version 1
- [`manifest/`](manifest): JSON Schema and reference for connector manifests
- [`workflow/`](workflow): JSON Schema, node catalogue and null-propagation rules for workflows

Each spec has a versioning and compatibility policy.

## License

Apache-2.0.
