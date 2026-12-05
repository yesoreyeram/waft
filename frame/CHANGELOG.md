# Changelog

## Unreleased

- Initial `frame` module: column-oriented immutable frames, nullable types with validity bitmaps, result status and reasons, metadata merge, builder with row and byte limits, strict and lenient null handling, `Concat` with schema widening, `Collect` for streams, versioned JSON wire format (v1), and `frametest` assertions.
- Review fixes before the first release: `Concat` keeps the most sensitive classification (`MoreSensitive`); missing values are tracked per row (`Field.IsMissing`) and survive `Slice`, `Concat`, `Collect` and JSON (wire field `missing` replaces `missingCount`); null cells count their slot in `Size` and byte limits; the row limit is checked and byte payloads measured before they are copied; `At`, `All` and `Values` copy `bytes` and `json` values; JSON decode errors no longer include cell values; times past year 9999 fail to marshal; zero-column frames keep their row count in JSON; `Collect` finds the byte cut-off in one pass; `frametest.Diff` compares missing versus null.
