# frame

`frame` is the tabular data type every Waft module produces or consumes: connectors, extractors, joins, workflow nodes, the API, MCP and the Grafana plugin all pass frames to each other.

- **Column-oriented and immutable.** One typed slice per field; frames are safe to share between goroutines once built.
- **Nullable types.** Nullability is part of the type (`int64` vs `int64?`). Non-nullable fields never hold nulls; nullable fields keep a validity bitmap allocated only when the first null arrives. `null`, `""`, `0`, zero time and `NaN` are all distinct.
- **Honest results.** Every frame has a status (`complete`, `stale`, `partial`, `truncated`, `failed`), reasons, statistics and lineage. Combining frames keeps the worst status and every reason.
- **Bounded.** Builders enforce row and byte limits and mark the frame `truncated` instead of growing without bound. `Size` estimates memory: every cell, null or not, counts its fixed slot (1 byte for `bool`, 8 for `int64`, `float64` and `duration`, 16 for `string`, 24 for `time`, `bytes` and `json`) plus one validity byte, plus the length of string, bytes and JSON payloads. `WithCapacity` is clamped to the limits. `Collect` also counts every batch's overhead toward `MaxBytes`: 64 bytes for the batch and for each field, reason and source, plus every string it holds (frame name, field names and field metadata, reasons, lineage, shape), so an endless stream of empty batches stops; with only `MaxRows` set, only rows are bounded. If the first batch alone is over `MaxBytes`, the result keeps its name and schema with no rows, or no fields at all when the name and schema are over `MaxBytes` too. A rejected batch is never copied, so rejecting one allocates nothing in proportion to it. Every batch of a stream must share the first batch's field names, order and kinds, so concatenation never adds or widens columns past the budget (`ErrSchemaMismatch`).
- **Lossless.** Every string in a frame must be valid UTF-8: string cells, JSON values, the frame name, field names, field metadata, and the reasons, lineage and shape in the metadata (`ErrInvalid` otherwise), so a JSON round trip never alters them or merges two names into one. Times, in cells, `AsOf` and lineage `FetchedAt`, must lie in years 0 to 9999 (RFC 3339 needs four digits); the builder drops their monotonic clock reading. `Build` and `Validate` check all of this, including a status set through `Builder.Meta`; `WithMeta` does not, so call `Validate` on metadata you did not build.
- **Safe to share.** Accessors (`Value`, `At`, `All`, `Values`) return copies of `bytes` and `json` values, so callers cannot change a built frame.
- **Portable.** A versioned JSON wire format; Arrow and Grafana conversions live in other modules.

Standard library only. Layer 0.

## Non-goals

No query engine or computation (see `transform` and `join`), no Arrow memory model, no general dataframe features.

## Example

```go
b, _ := frame.NewBuilder([]frame.FieldDef{
    {Name: "ts", Type: frame.NonNull(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
    {Name: "amount", Type: frame.NullableOf(frame.Float64), Meta: frame.FieldMeta{Unit: "currency:USD"}},
}, frame.WithLimits(frame.Limits{MaxRows: 100_000, MaxBytes: 256 << 20}))

_ = b.AppendRow(ts, 12.5)
_ = b.AppendRow(ts, nil) // null
f, _ := b.Build()

amount, _ := f.Field("amount")
v, ok := frame.At[float64](amount, 1) // ok == false: null
for row, x := range frame.All[float64](amount) { _ = row; _ = x.Valid }
```

## Kinds and Go types

| Kind | Go type | JSON wire value |
| --- | --- | --- |
| `bool` | `bool` | boolean |
| `int64` | `int64` | number (JavaScript loses precision above 2^53) |
| `float64` | `float64` | number; `"NaN"`, `"+Inf"`, `"-Inf"` as strings |
| `string` | `string` | string |
| `time` | `time.Time` | RFC 3339 string with nanoseconds |
| `duration` | `time.Duration` | integer nanoseconds |
| `bytes` | `[]byte` | standard base64 string |
| `json` | `json.RawMessage` | raw JSON, stored compacted and HTML-escaped (see below); the JSON value `null` (with only JSON whitespace around it) is a null |

Null is JSON `null` in every kind.

## Null rules

- A null in a non-nullable field is rejected (`ErrNullNotAllowed`), or with `Lenient()` widens the field to nullable and adds a `nullability_widened` reason.
- `Missing` marks an absent value: stored as null and tracked per row (`IsMissing`, `MissingCount`). `Slice`, `Concat`, `Collect` and the wire format keep it.
- `Concat`: a field is nullable if it is nullable or absent in any batch; `int64` + `float64` widen to `float64`; other mismatches widen to `json`. Each field whose kind differs between batches gets one `type_widened` reason, in any batch order. Field metadata comes from the first batch with the field, except the classification, which is the most sensitive of any batch: unset < `public` < `internal` < `confidential` < `pii` < any unknown value (`MoreSensitive`).
- The rules for filters, joins, aggregates and sorting are implemented by `transform` and `join`: predicates never match null unless they test for it, null join keys never match, aggregates skip nulls, nulls sort last.

## Wire format

```json
{"frameVersion":1,"name":"demo","fields":[{"name":"n","type":"int64","nullable":true,"values":[7,null]}],
 "meta":{"status":"complete","stats":{"rows":2,"bytes":18}}}
```

A field lists the rows that hold `Missing` in `"missing"` (ascending row indices, each a null). A frame without fields keeps its row count in `stats.rows`. `MarshalJSON` validates the frame first, so it fails rather than write something that would decode differently. Times are written in their own zone offset, or in UTC when the offset is not a whole number of minutes within ±24 hours (RFC 3339 cannot express it), so the instant always survives. `MarshalJSON` has a value receiver, so a `Frame` value, or one in a slice, map or struct field, encodes like a `*Frame`.

`json` cells are stored in one canonical form: compacted (`json.Compact`), then HTML-escaped: `<`, `>`, `&`, U+2028 and U+2029 become `\u003c`, `\u003e`, `\u0026`, `\u2028` and `\u2029`. That is exactly how encoding/json writes a `json.RawMessage` with HTML escaping on. `AppendRow` stores every `json` value this way, and `UnmarshalJSON` canonicalises each cell before counting it, so a frame written with `json.Marshal`, `json.MarshalIndent`, or an `Encoder` with `SetIndent` or `SetEscapeHTML(false)` decodes to the same stored bytes, and `Size` and `stats.bytes` count the canonical length. Canonicalising never changes the JSON value (key order, duplicate keys, number text and other escapes are kept) and is idempotent. `Value`, `At`, `All` and `Values` return the canonical form, not the bytes passed in.

`UnmarshalJSON` is strict, so two different inputs never decode to the same frame by accident. Outside cell values it rejects (`ErrInvalid`):

- a missing required member: `frameVersion`, `fields` and `meta`; a field's `name`, `type` and `values`; `meta.status` and `meta.stats`; `stats.rows` and `stats.bytes`; a reason's `code`. These are the members `MarshalJSON` always writes; the others (`name`, `nullable`, field `meta`, `missing`, `reasons`, `lineage`, `asOf`, `shape`, ...) may be omitted;
- `null` anywhere except as a cell in `values` or inside a `json` cell (omit an optional member instead);
- duplicate keys in an object, and keys that are not exactly a member name (encoding/json matches keys case-insensitively and keeps the last duplicate); keys inside `json` cells are data and are not checked;
- a `\u` escape of a UTF-16 surrogate that is not part of a high-low pair, in any string or key, `json` cells included (encoding/json would replace it with U+FFFD); `NewBuilder` rejects such `json` cells too;
- input that is not valid UTF-8, data after the frame, unknown versions and unknown members;
- a statistic the library derives itself that differs from the value it recomputes: `stats.rows` must equal the length of every field's `values` (or be non-negative without fields), and `stats.bytes` must equal the estimated size of the decoded cells (0 without fields). Decoding never overwrites wire data. `MarshalJSON` writes the size of the frame the wire decodes to.

It then validates the result. Its errors name the field, path, row or kind but never quote the input (cell values, statuses, times, numbers, kinds or keys), which may hold secrets. The `frametest` package compares frames in tests; it treats a nil and an empty non-null `bytes` value as equal, since JSON decodes one as the other, and compares `json` values by their stored bytes, which are canonical.
