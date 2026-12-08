# `extract`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#25](https://github.com/yesoreyeram/waft/issues/25). This placeholder is replaced by the module's own README when it is implemented.

Turn payloads into frames; the `Extractor` interface plus standard-library extractors.

## Scope

- `Extractor` interface and a column mapping spec (name, path, type, nullable)
- Extractors: JSON paths, NDJSON, CSV/TSV, regex with named groups, logfmt
- Schema inference including nullability; strict and lenient modes; size limits
- Each extraction error names the path and row

## Facts

- **Module path:** `github.com/yesoreyeram/waft/extract`
- **Depends on:** `frame`, `faults`
- **License:** Apache-2.0
