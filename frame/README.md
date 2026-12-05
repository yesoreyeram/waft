# frame

`frame` is the tabular data type every Waft module produces or consumes: connectors, extractors, joins, workflow nodes, the API, MCP and the Grafana plugin all pass frames to each other.

- **Column-oriented and immutable.** One typed slice per field; frames are safe to share between goroutines once built.
- **Nullable types.** Nullability is part of the type (`int64` vs `int64?`). Non-nullable fields never hold nulls; nullable fields keep a validity bitmap allocated only when the first null arrives. `null`, `""`, `0`, zero time and `NaN` are all distinct.
- **Honest results.** Every frame has a status (`complete`, `stale`, `partial`, `truncated`, `failed`), reasons, statistics and lineage. Combining frames keeps the worst status and every reason.
- **Bounded.** Builders enforce row and byte limits and mark the frame `truncated` instead of growing without bound.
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
| `json` | `json.RawMessage` | raw JSON; the JSON value `null` is a null |

Null is JSON `null` in every kind.

## Null rules

- A null in a non-nullable field is rejected (`ErrNullNotAllowed`), or with `Lenient()` widens the field to nullable and adds a `nullability_widened` reason.
- `Missing` marks an absent value: stored as null, counted in `MissingCount`.
- `Concat`: a field is nullable if it is nullable or absent in any batch; `int64` + `float64` widen to `float64`; other mismatches widen to `json`, with a `type_widened` reason.
- The rules for filters, joins, aggregates and sorting are implemented by `transform` and `join`: predicates never match null unless they test for it, null join keys never match, aggregates skip nulls, nulls sort last.

## Wire format

```json
{"frameVersion":1,"name":"demo","fields":[{"name":"n","type":"int64","nullable":true,"values":[7,null]}],
 "meta":{"status":"complete","stats":{"rows":2,"bytes":10}}}
```

`UnmarshalJSON` rejects unknown versions and fields and validates the result. The `frametest` package compares frames in tests.
