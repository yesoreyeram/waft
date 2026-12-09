# transform

Pure, deterministic operations on [frames](../frame): filter, select, rename, cast, sort, limit, dedupe, group by with aggregates, and long to wide (and back) for time series.

```sh
go get github.com/yesoreyeram/waft/transform
```

Layer 2. Depends only on `frame`, `faults` and the standard library.

## What it gives you

Every operation takes a context, a `*frame.Frame` and options, and returns a new frame; the input is never changed.

| Operation | What it does |
| --- | --- |
| `Filter(ctx, f, p)` | Rows where the predicate is true, in order. |
| `Select(ctx, f, names)` | Only the named fields, in the order given. |
| `Rename(ctx, f, map[old]new)` | Fields renamed; order, types and metadata kept. |
| `Cast(ctx, f, field, type)` | One field converted to another type (see below). |
| `Sort(ctx, f, keys)` | Stable sort by `Asc`/`Desc` keys; nulls last in both directions. |
| `Limit(ctx, f, offset, count)` | A window of rows. |
| `Dedupe(ctx, f, names)` | First row of each set of duplicates, by the named fields or all of them. |
| `GroupBy(ctx, f, keys, aggs)` | One row per group: `Count`, `CountOf`, `Sum`, `Avg`, `Min`, `Max`, `Percentile`. |
| `ToWide(ctx, f, WideSpec)` | Long time series (time, labels, values) to one field per series. |
| `ToLong(ctx, f, LongSpec)` | Wide time series to rows of time, series name and value; the time field must be a `time`. |

**Predicates** are typed: `Eq`, `Ne`, `Lt`, `Le`, `Gt`, `Ge`, `In`, `Contains`, `HasPrefix`, `HasSuffix`, `IsNull`, `IsNotNull`, combined with `And`, `Or`, `Not`. A value must have the Go type of the field's kind (`Int64` and `Float64` fields accept `int`, `int64`, `float32` and `float64` and compare exactly); a mismatch is an error when `Filter` runs, not a silent false. JSON fields compare canonical forms and have no order.

**Deterministic.** Groups, series and dedupe keep the order of their first row; sorts are stable; ties in `Min`/`Max` keep the first row. Floats order as `cmp.Compare` does (NaN equals NaN and sorts first), times compare as instants.

**Status and lineage.** A result keeps the input's status, reasons, lineage, as-of time and statistics (row and byte counts recomputed). An operation may only add reasons or make the status worse: `Cast` adds `cast_null` when it turns values into nulls, `ToWide` adds `null_time_skipped`, and a cut result is `truncated` with the frame module's `row_cap` or `byte_cap` reason. `GroupBy`, `ToWide` and `ToLong` set the frame shape.

**Classification.** Aggregates keep their input field's classification. A `ToWide` field name holds label values, so the field takes the most sensitive classification of its value field and every label (`frame.MoreSensitive`); `ToLong` gives its value field and its series field (which holds those names) the most sensitive classification of the value fields.

## Null rules

- Predicates follow SQL three-valued logic: comparing with a null is unknown, `Not(unknown)` is unknown, and `Filter` keeps only true rows. A predicate never matches a null unless it tests for one with `IsNull` or `IsNotNull`.
- Aggregates skip nulls; `Sum`, `Avg`, `Min`, `Max` and `Percentile` of a group with no value are null, `Count` and `CountOf` are 0.
- Nulls sort last, ascending and descending.
- `Dedupe`, `GroupBy` keys and `ToWide` labels treat nulls as equal to each other.
- Missing values (`frame.Missing`) are nulls for every rule, and stay missing when copied. `ToWide` writes `frame.Missing` where a series has no point.

## Cast

Strings convert to and from every kind (`strconv`, RFC 3339 times with years 0 to 9999; a time whose offset is not whole minutes within ±24 hours is written in UTC, so the instant survives a round trip, `time.ParseDuration`, UTF-8 bytes, valid JSON values); `Int64` converts to and from `Float64` (whole numbers only), `Bool` and `Duration` (nanoseconds). A value that cannot be converted becomes null when the target type is nullable, counted in one `cast_null` reason; with a non-nullable target it is a `transform.cast_failed` error naming the row, never the value. Any other pair of kinds is `transform.type_mismatch`.

## Bounds

`WithLimits(Limits{...})` sets, per call:

| Limit | Default (`DefaultLimits()`) | When reached |
| --- | --- | --- |
| `MaxRows` | 1,000,000 | result cut, status `truncated`, reason `row_cap` |
| `MaxBytes` | 256 MiB | result cut, status `truncated`, reason `byte_cap` |
| `MaxGroups` | 100,000 | `GroupBy` groups and `ToWide` series: error `transform.group_limit` |
| `MaxFields` | 10,000 | `ToWide` result fields: error `transform.field_limit` |

A zero field keeps its default: nothing is unlimited. `DefaultLimits()` returns a new value on each call; there is no package state to change. Loops never visit or allocate more than one row past `MaxRows`, so a frame without fields that claims `math.MaxInt` rows is cheap to `Limit`, `Sort`, `Select` or `Dedupe`. Means and percentiles do not overflow: the mean of `[1e308, 1e308]` is `1e308`, and the median of `[-1e308, 1e308]` is `0`. Loops check the context every 1024 rows; `Sort` checks it before and after sorting. Memory is proportional to the input (one copy of the columns an operation reads, plus row indices) and to the bounded result.

## Errors

Every error is a `*faults.Error` (or the context's own error, which `faults` classifies). Errors name fields, kinds and row indices, never cell values.

| Code | Category | Meaning |
| --- | --- | --- |
| `transform.invalid_argument` | invalid | Nil frame or predicate, negative offset, empty or duplicate name, percentile outside 0 to 100, colliding result names. |
| `transform.field_not_found` | invalid | A named field does not exist. |
| `transform.type_mismatch` | invalid | The operation or predicate value does not suit the field's kind. |
| `transform.cast_failed` | invalid | A value cannot be converted to a non-nullable type. |
| `transform.overflow` | invalid | An `Int64` or `Duration` sum overflowed. |
| `transform.duplicate_point` | invalid | `ToWide` found two rows for one time and series. |
| `transform.group_limit` | limit | More groups or series than `MaxGroups`. |
| `transform.field_limit` | limit | More `ToWide` fields than `MaxFields`. |
| `transform.internal` | internal | The frame module rejected a frame this package built (a bug). |

## Example

```go
ctx := context.Background()

// Orders outside the US, totalled per region, largest first.
eu, err := transform.Filter(ctx, orders, transform.Ne("region", "us"))
if err != nil {
	return err
}
totals, err := transform.GroupBy(ctx, eu, []string{"region"}, []transform.Agg{
	transform.Count("orders"),
	transform.Sum("amount", "total"),
	transform.Percentile("amount", 95, "p95"),
}, transform.WithLimits(transform.Limits{MaxGroups: 1000}))
if err != nil {
	return err // faults.CodeOf(err) == transform.CodeGroupLimit past 1000 regions
}
top, err := transform.Sort(ctx, totals, []transform.SortKey{transform.Desc("total")})

// Prometheus-style long series to one column per host.
wide, err := transform.ToWide(ctx, cpu, transform.WideSpec{
	Time: "time", Labels: []string{"host"}, Values: []string{"usage"},
})
// fields: time, usage{host="a"}, usage{host="b"}, ...
```

## Non-goals

- A query language or expression parser: predicates and aggregates are Go values. Parsing user queries belongs to the layers above.
- Joins (see `join`) and window functions.
- Streaming or out-of-core processing: operations work on one in-memory frame, bounded by `Limits`.
- Parsing `ToWide` field names back into labels: `ToLong` keeps the field name as the series name.
- Locale-aware string ordering: strings compare bytewise.
