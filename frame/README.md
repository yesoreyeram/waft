# `frame`

The tabular data type that every Waft module produces or consumes. A frame is column-oriented, with typed, nullable fields, and metadata that says how far the result can be trusted: a status (`complete`, `truncated`, ...) and the reason, for example `row_cap` when a limit cut the data short.

Frames are immutable once built. Build them with a `Builder`, read them with the helpers, and serialise them with `json.Marshal`.

## When to use

- A connector, query or transform needs to return rows and columns.
- You need to know whether a result is complete or was cut short by a limit.
- You want typed access to a column, with nulls handled explicitly.

## Example

```go
b, _ := frame.NewBuilder([]frame.FieldDef{
	{Name: "ts", Type: frame.NonNull(frame.Time)},
	{Name: "amount", Type: frame.NullableOf(frame.Float64)},
}, frame.WithName("invoices"), frame.WithLimits(frame.Limits{MaxRows: 1000}))

_ = b.AppendRow(time.Now(), 12.5)
_ = b.AppendRow(time.Now(), nil) // null amount

f, _ := b.Build()
amount, _ := f.Field("amount")
for row, v := range frame.All[float64](amount) {
	if v.Valid {
		fmt.Printf("row %d: %.2f\n", row, v.V)
	}
}
fmt.Println(f.Len(), f.Status()) // 2 complete
```

When a limit stops the builder, `AppendRow` returns an error and `Build` returns the rows kept so far, with `Status()` set to `truncated`.

## Learn more

- `frame/frametest` has `Equal` and `Diff` for asserting on frames in tests.
- `go doc github.com/yesoreyeram/waft/frame` for the full reference.
