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
