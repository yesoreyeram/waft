// Package frame is the tabular data type that every Waft module produces or
// consumes.
//
// A [Frame] is column-oriented: it holds a list of [Field] values that all
// have the same length. Each field has a [Type], made of a [Kind] and a
// nullable flag, and optional [FieldMeta] such as the unit or the semantic
// role of the column. A frame also carries [Meta]: a result [Status] with
// the [Reason] behind it, statistics, lineage and the time the data was
// true.
//
// Frames are immutable once built. Build them with a [Builder], read them
// with the generic accessors [At], [All] and [Values], and combine batches
// with [Concat] or [Collect].
//
// # Nullable types
//
// Nullability is part of the type. A field declared with Nullable false
// never holds a null: appending one fails (or, with [Lenient], widens the
// field to nullable and records a reason). A nullable field keeps a validity
// bitmap that is only allocated once the first null arrives.
//
// Null is distinct from every zero value: "", 0, the zero [time.Time] and NaN
// are ordinary values. An absent value ([Missing]) is stored as null and
// counted separately in [Field.MissingCount]. In JSON fields, the JSON
// value null is stored as a null.
//
// # Status
//
// Every frame says how far its data can be trusted: [StatusComplete],
// [StatusStale], [StatusPartial], [StatusTruncated] or [StatusFailed].
// When frames are combined, the result takes the worst status and keeps all
// reasons ([MergeMeta]).
//
// The JSON wire format is versioned; see [Frame.MarshalJSON].
package frame
