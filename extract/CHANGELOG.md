# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: the `Extractor` interface, `Spec` with `Column` mappings (name, path, type, nullable), `Strict` and `Lenient` modes, and `Limits` (payload bytes, frame bytes, rows, columns, JSON depth, line length) with defaults.
- Extractors on the standard library: `NewJSON` (streams the array at a root JSON path), `NewNDJSON`, `NewCSV`, `NewTSV`, `NewRegex` (named groups) and `NewLogfmt`.
- A small JSON path syntax: `$`, `.name`, `[index]`, `["key"]`.
- Column and type inference, including nullability.
- Truncated frames with reasons (`row_cap`, `byte_cap`, `column_cap`, `depth_cap`, `line_cap`) when a limit stops a read; partial frames with `record_skipped` and `value_invalid` reasons in lenient mode.
- Error codes `extract.spec_invalid`, `extract.syntax`, `extract.value_invalid` and `extract.read_failed`, listed by `Codes`; details name the row and path, never payload text.
- Fuzz tests for the JSON path parser and every format.

### Fixed (review of the initial version)

- `Limits.MaxBytes` of `math.MaxInt64` no longer overflows the read budget and panics.
- `MaxFrameBytes` also bounds the records held while reading (40 bytes a cell plus text), checked per record, so many declared columns over empty records cannot use memory far past the budget. A record that does not fit stops the read (`byte_cap`) and adds no inferred column.
- Columns dropped by `MaxColumns` from a CSV header or regex groups mark the frame `truncated` (`column_cap`) even without records; the reason counts distinct dropped columns.
- Declared column types and nullability are checked per record while reading, so a bad value is an `extract.value_invalid` error at its row before any later malformed record, in strict and lenient mode alike; text that is not valid UTF-8 is checked the same way in inferred columns.
- A CSV parse error after `MaxRows` rows returns the rows read, truncated with `row_cap`, instead of an error.
