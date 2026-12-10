# `transform`

Pure, deterministic operations on frames: filter, sort, limit and dedupe rows; select, rename and cast fields; group and aggregate; and reshape time series between wide and long forms. Each operation takes a frame and returns a new one, and the input is never changed. Output order is stable.

## When to use

- You have a frame from a connector and need to filter, sort or summarise it before showing or storing it.
- You need totals, averages or percentiles per group.
- You need to reshape a table, for example one column per series to one row per point.

## Example

```go
f, _ = transform.Filter(ctx, f, transform.Ne("region", "us"))

g, err := transform.GroupBy(ctx, f, []string{"region"}, []transform.Agg{
	transform.Count("orders"),
	transform.Sum("amount", "total"),
	transform.Percentile("amount", 50, "median"),
})
if err != nil {
	return err
}
g, _ = transform.Sort(ctx, g, []transform.SortKey{transform.Desc("total")})
```

Nulls never match a comparison, so `Ne("region", "us")` drops rows whose region is null. Use `transform.IsNull` or `transform.IsNotNull` to select nulls explicitly. Each operation accepts `transform.WithLimits` to bound rows, bytes, groups and fields.

## Learn more

- `go doc github.com/yesoreyeram/waft/transform` for every operation and aggregate.
