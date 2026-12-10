# extract

Turns payloads into frames: the `Extractor` interface and extractors for JSON, NDJSON, CSV/TSV, regex lines and logfmt, built on the standard library.

```sh
go get github.com/yesoreyeram/waft/extract
```

Layer 2. Depends only on `frame`, `faults` and the standard library.

## What it gives you

- `Extractor`: `Extract(ctx, io.Reader) (*frame.Frame, error)`. Extractors are immutable and safe for concurrent use.
- `Spec`: frame name, `Columns` (name, path, type, nullable), `Mode` (`Strict` or `Lenient`) and `Limits`.
- `NewJSON(spec, root)`: one JSON document; `root` is a JSON path to the records. An array there is streamed one element at a time.
- `NewNDJSON(spec)`: one JSON value per line.
- `NewCSV(spec, CSVOptions)` and `NewTSV`: `encoding/csv`, with a header row or columns named `c1`, `c2`, ...
- `NewRegex(spec, *regexp.Regexp)`: each named capture group is a column; one record per line.
- `NewLogfmt(spec)`: `key=value key2="quoted value" flag` lines.
- Error codes `extract.*`, listed by `Codes`; reason codes `column_cap`, `depth_cap`, `line_cap`, `record_skipped`, `value_invalid`.

## Columns and inference

Each `Column` takes the value at its `Path` in every record: a JSON path for JSON and NDJSON, the header name (or `c1`, ...) for CSV, the group name for regex, the key for logfmt. With no columns the extractor infers them from the payload, in order of first appearance. A column without a `Type` infers its kind and nullability from all its values:

| Values | Kind |
| --- | --- |
| JSON booleans | `bool` |
| JSON numbers | `int64` if all fit, else `float64`, else `json` |
| JSON strings | `time` if all are RFC 3339, else `string` |
| JSON objects, arrays, mixed kinds | `json` |
| Text (CSV, regex, logfmt) | `bool` (`true`/`false`), `int64` (no leading zeros, so `007` stays a string), `float64` (decimal only, so `NaN` stays a string), `time` (RFC 3339), else `string` |

`duration` and `bytes` are never inferred; declare them (`time.ParseDuration` text or JSON integer nanoseconds; standard base64). A JSON `null` is null, a missing path or key is `frame.Missing`, and empty text is null in every kind except `string`.

## JSON paths

```
$                 the record itself ("" too)
$.user.name       object keys; "$." may be left out: user.name
$.items[0]        an array element, from 0
$["a key"]        any key, as a JSON string literal
```

Names are letters, digits, `_` and `-`. No wildcards, filters or recursive descent: use the `extract/jq` or `extract/jsonata` modules for those.

## Strict and lenient

| | `Strict` (default) | `Lenient` |
| --- | --- | --- |
| Malformed record (bad NDJSON line, regex miss, bad logfmt, ragged CSV row, duplicate key) | error `extract.syntax` | skipped, reason `record_skipped`, status `partial` |
| Value that does not convert | error `extract.value_invalid` | null, reason `value_invalid`, status `partial` |
| Null in a non-nullable column | error `extract.value_invalid` | column widened, reason `nullability_widened` |
| Malformed JSON document, CSV quoting error | error `extract.syntax` | error `extract.syntax` (reading cannot resume) |

## Limits

Every read is bounded; a zero field takes its default, and there is no unlimited.

| Limit | Default | When reached |
| --- | --- | --- |
| `MaxBytes` (payload) | 64 MiB | read stops, reason `byte_cap` |
| `MaxFrameBytes` (`Frame.Size`, and the records held while reading at 40 bytes a cell plus text) | 256 MiB | read stops at the first record that does not fit, reason `byte_cap` |
| `MaxRows` | 1,000,000 | read stops, reason `row_cap` |
| `MaxColumns` | 1,000 | extra inferred columns dropped, reason `column_cap`; more declared columns are a spec error |
| `MaxDepth` (JSON nesting) | 64 | read stops, reason `depth_cap` |
| `MaxLineBytes` | 1 MiB | read stops, reason `line_cap` |

A limit is not an error: the frame keeps the rows read so far and has status `truncated` with the reason. `Extract` checks its context before every read and record.

## Errors

| Code | Category | Meaning |
| --- | --- | --- |
| `extract.spec_invalid` | invalid | bad spec, path, pattern or option |
| `extract.syntax` | invalid | malformed payload or record |
| `extract.value_invalid` | invalid | value does not convert, null in a non-nullable column, or JSON root path not found |
| `extract.read_failed` | retryable | the reader failed (the cause is its error) |

A cancelled or expired context is returned as the context's error. Error details name the row (records counted from 1), path, byte offset or column number, never a value or other payload text.

## Example

```go
x, err := extract.NewJSON(extract.Spec{
	Name: "users",
	Columns: []extract.Column{
		{Name: "id", Type: frame.Int64},
		{Name: "name", Path: "$.user.name", Type: frame.String},
		{Name: "score", Type: frame.Float64, Nullable: true},
	},
	Limits: extract.Limits{MaxRows: 10_000},
}, "$.data.items")
if err != nil {
	return err
}
f, err := x.Extract(ctx, resp.Body)
if err != nil {
	return err // faults.CodeOf(err) == "extract.value_invalid", ...
}
if f.Status() == frame.StatusTruncated {
	// f.Meta().Reasons says which limit stopped the read
}
```

## Non-goals

- jq, JSONata and XML extraction (`extract/jq`, `extract/jsonata`, `extract/xml`).
- JSON path wildcards, filters or slices.
- Transformations after extraction (`transform`, `join`).
- Fetching payloads (`httpx`, connectors) or pagination (`paginate`).
