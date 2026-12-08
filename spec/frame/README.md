# `spec/frame`

> **Status: planned, not implemented yet.** Tracked in [#10](https://github.com/yesoreyeram/waft/issues/10).

The JSON wire format of a [`frame`](../../frame), version 1. A frame is Waft's tabular result: typed columns, nullable values, and a result status (`ok`, `partial` or `error`) with notices.

## Planned contents

- JSON Schema for the wire format
- Encoding rules for every field type, including how null is represented for each type
- Status and notice semantics, especially what `partial` means to clients and alerting
- Golden files that the Go `frame` module must round-trip byte for byte
- Versioning and compatibility policy

## License

Apache-2.0.
