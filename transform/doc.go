// Package transform holds pure, deterministic operations on frames.
//
// Every operation takes a [*frame.Frame] and returns a new one; the input
// is never changed. The same input always gives the same output: groups,
// series and duplicates keep the order of their first row, and sorts are
// stable.
//
//   - Rows: [Filter] with typed [Predicate] values, [Sort], [Limit] and
//     [Dedupe].
//   - Fields: [Select], [Rename] and [Cast].
//   - Aggregates: [GroupBy] with [Count], [CountOf], [Sum], [Avg], [Min],
//     [Max] and [Percentile].
//   - Time series: [ToWide] and [ToLong].
//
// # Null rules
//
// Predicates never match a null unless they test for it ([IsNull],
// [IsNotNull]); they follow SQL's three-valued logic. Aggregates skip
// nulls. Nulls sort last in both directions. [Dedupe] and [GroupBy] treat
// nulls as equal to each other. Missing values ([frame.Missing]) are nulls
// for every rule here, and are kept as missing when copied.
//
// # Bounds
//
// Every operation is bounded by [Limits] (see [DefaultLimits]): a result
// with too many rows or bytes is cut and marked [frame.StatusTruncated],
// and too many groups, series or fields is an error. Operations check the
// context every 1024 rows; [Sort] checks it before and after sorting.
//
// # Status and lineage
//
// A result keeps the input's metadata: status, reasons, lineage, as-of
// time and statistics; the row and byte counts are recomputed. An operation
// can only add reasons or make the status worse (truncation), never hide
// one. [GroupBy], [ToWide] and [ToLong] set the shape of their result.
//
// # Errors
//
// Errors are [*github.com/yesoreyeram/waft/faults.Error] values with the
// codes listed in [Codes]. They name fields, kinds and row indices, never
// cell values.
package transform
