# `spec/frame`

> **Status: planned, not implemented yet.** Tracked in [#10](https://github.com/yesoreyeram/waft/issues/10).

The JSON wire format of a [`frame`](../../frame), version 1. A frame is Waft's tabular result: typed columns, nullable values, and metadata that says how far the result can be trusted: a status (`complete`, `stale`, `partial`, `truncated` or `failed`, from best to worst) with `reasons`, plus stats, lineage and `asOf`.

## Planned contents

- JSON Schema for the wire format
- Encoding rules for every field type, including how null is represented for each type
- Status and reason semantics, matching the v1 wire format the Go module already implements (`frame/meta.go`), and what each status means to clients and alerting
- Golden files that the Go `frame` module must round-trip byte for byte
- Versioning and compatibility policy

## License

Apache-2.0.
