# `extract`

> **Status: planned.** Layer 2. Tracked in [#25](https://github.com/yesoreyeram/waft/issues/25).

Turns payloads (JSON, NDJSON, CSV, TSV, regex and logfmt) into frames, through one `Extractor` interface with standard-library readers.

## When to use

- A connector gets a text payload and needs typed rows from it.
- Limits on size and row count apply to untrusted input.

## Example

No example yet: the API is not implemented. An example will be added with the first release of this package.
