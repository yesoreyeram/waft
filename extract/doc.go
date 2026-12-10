// Package extract turns payloads into frames.
//
// An [Extractor] reads a payload from an [io.Reader] and returns a
// [frame.Frame]. This package has extractors for JSON ([NewJSON]),
// newline-delimited JSON ([NewNDJSON]), CSV and TSV ([NewCSV], [NewTSV]),
// lines matched by a regular expression with named groups ([NewRegex]) and
// logfmt ([NewLogfmt]), all built on the standard library. Each takes a
// [Spec]: the frame name, the columns, the [Mode] and the [Limits].
// Extractors are immutable and safe for concurrent use.
//
// # Records and columns
//
// A payload is a list of records: the elements of the JSON array at the
// root path (or the single value there), one JSON value per NDJSON line,
// one CSV row, or one regex or logfmt line. Each [Column] takes the value
// at its Path in every record. Row numbers in errors and reasons count
// records from 1, including skipped ones and not counting a CSV header.
//
// With no columns in the spec, they are inferred: the keys of every JSON
// or logfmt record in order of first appearance, the CSV header (or c1,
// c2, ... with [CSVOptions].NoHeader), or the regex's named groups.
// Inferred JSON columns have the path $.key (or $["key"]) and hold the
// top-level values; nested objects and arrays become json fields.
//
// # JSON paths
//
// A path selects a value inside a JSON record, or the records inside a
// document for [NewJSON]:
//
//	$                 the record itself ("" too)
//	$.user.name       object keys; a leading "$." may be left out: user.name
//	$.items[0]        an array element, counted from 0
//	$["a key"]        a key that is not a name, as a JSON string literal
//
// A name is letters, digits, "_" and "-". There are no wildcards, slices,
// filters or recursive descent; the jq and jsonata modules cover those. A
// path that does not exist in a record gives a missing value.
//
// # Types and inference
//
// A column with a Type converts every value to it; one without infers the
// kind from all its values:
//
//   - JSON booleans are bool; numbers are int64 if every one fits, else
//     float64 (else json); strings are time if every one is RFC 3339,
//     else string; objects, arrays and mixed kinds are json.
//   - Text (CSV, TSV, regex and logfmt values) is bool if every non-empty
//     value is true or false (also TRUE, True, ...), else int64 if every
//     one is a decimal integer without leading zeros (so "007" stays a
//     string), else float64 for decimal numbers, else time for RFC 3339,
//     else string.
//
// Duration and bytes are never inferred. Conversions to a declared type:
// bool from JSON booleans or [strconv.ParseBool] text; int64 and float64
// from JSON numbers or decimal text; string from any scalar (numbers and
// booleans as their JSON text), and it must be valid UTF-8; time from RFC
// 3339 text; duration from [time.ParseDuration] text or a JSON integer of
// nanoseconds; bytes from standard base64; json from any JSON value, or
// text that is valid JSON.
//
// A JSON null and a missing value are null ([frame.Missing] for missing).
// Empty text is null in every kind except string, where it is "". An
// inferred column is nullable if it holds a null.
//
// # Modes
//
// [Strict] (the default) fails on the first malformed record, value that
// does not convert or null in a non-nullable column. [Lenient] skips
// malformed records, stores bad values as null and widens columns, and
// says so in the frame's reasons with status [frame.StatusPartial].
//
// # Limits
//
// Every read is bounded by [Limits]: payload bytes, frame bytes, rows,
// columns, JSON depth and line length. A limit that stops the read is not
// an error: the frame keeps the rows read so far and has status
// [frame.StatusTruncated] with a reason naming the limit. Extract checks
// its context before every read and record.
//
// Known gaps in the frame-bytes budget: [Limits.MaxFrameBytes] charges
// cell values as they are stored and string tokens once decoded, so memory
// held before a value is charged is not bounded by it. Top-level JSON
// fields and the bookkeeping for dropped keys are not charged while they
// are decoded, and a string token is fully allocated before its length is
// checked. Callers reading untrusted input should also bound the payload
// with [Limits.MaxBytes] and [Limits.MaxLineBytes], and set a memory limit
// on the process. Tracked for a follow-up change.
//
// # Errors
//
// Errors are [*faults.Error] values with the codes in [Codes]. Their
// detail names the row, path, byte offset or column number, never a value
// or other payload text, which may be secret.
package extract
