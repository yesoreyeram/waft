package extract

import (
	"fmt"
	"log/slog"

	"github.com/yesoreyeram/waft/faults"
)

// Error codes of this package. Every error an extractor returns, except a
// cancelled or expired context (returned as the context's error, which
// [faults.CodeOf] reads as "context.canceled" or
// "context.deadline_exceeded"), is a [*faults.Error] with one of these
// codes. Codes are part of the public contract and never change meaning.
const (
	// CodeSpecInvalid: a constructor was given an invalid [Spec], path,
	// pattern or option. Category invalid.
	CodeSpecInvalid = "extract.spec_invalid"
	// CodeSyntax: the payload is malformed: invalid JSON, CSV, logfmt, a
	// line the pattern does not match, a ragged CSV row, a duplicate key
	// or header, or a record that is not an object when columns are
	// inferred. Category invalid.
	CodeSyntax = "extract.syntax"
	// CodeValueInvalid: a value does not convert to its column's type, a
	// non-nullable column has no value, or the JSON root path is not in
	// the document. Category invalid.
	CodeValueInvalid = "extract.value_invalid"
	// CodeReadFailed: the reader returned an error. The cause is the
	// reader's error. Category retryable.
	CodeReadFailed = "extract.read_failed"
)

// Codes returns every error code this package can return, for
// documentation and tests.
func Codes() []string {
	return []string{CodeSpecInvalid, CodeSyntax, CodeValueInvalid, CodeReadFailed}
}

// Reason codes this package adds to a frame's metadata, in addition to
// the frame package's [frame.ReasonRowCap] ("row_cap"), [frame.ReasonByteCap]
// ("byte_cap") and [frame.ReasonNullabilityWidened].
const (
	// ReasonColumnCap: more distinct columns than [Limits.MaxColumns]
	// were found; the extra columns were dropped. Status truncated.
	ReasonColumnCap = "column_cap"
	// ReasonDepthCap: a JSON value nested deeper than [Limits.MaxDepth]
	// stopped the read. Status truncated.
	ReasonDepthCap = "depth_cap"
	// ReasonLineCap: a line longer than [Limits.MaxLineBytes] stopped
	// the read. Status truncated.
	ReasonLineCap = "line_cap"
	// ReasonRecordSkipped: in [Lenient] mode, malformed records were
	// skipped. Status partial.
	ReasonRecordSkipped = "record_skipped"
	// ReasonValueInvalid: in [Lenient] mode, values that did not convert
	// to their column's type were stored as null. Status partial.
	ReasonValueInvalid = "value_invalid"
)

func publicMessage(code string) string {
	switch code {
	case CodeSpecInvalid:
		return "The extraction spec is invalid."
	case CodeSyntax:
		return "The payload is malformed."
	case CodeValueInvalid:
		return "A value does not match its column."
	default:
		return "The payload could not be read."
	}
}

func category(code string) faults.Category {
	if code == CodeReadFailed {
		return faults.Retryable
	}
	return faults.Invalid
}

// specError returns a CodeSpecInvalid error. detail names spec parts
// (column names, paths, options), never payload text.
func specError(format string, args ...any) *faults.Error {
	return faults.New(faults.Invalid, CodeSpecInvalid, publicMessage(CodeSpecInvalid)).
		WithDetail(fmt.Sprintf(format, args...))
}

// rowError returns an error about record row (1-based) and path ("" when
// the error is about the whole record). msg must never hold payload text.
func rowError(code string, row int, path, msg string) *faults.Error {
	detail := fmt.Sprintf("row %d: %s", row, msg)
	attrs := []slog.Attr{slog.Int("row", row)}
	if path != "" {
		detail = fmt.Sprintf("row %d, path %s: %s", row, path, msg)
		attrs = append(attrs, slog.String("path", path))
	}
	return faults.New(category(code), code, publicMessage(code)).WithDetail(detail).WithAttrs(attrs...)
}

// readError wraps an error returned by the caller's reader. The reader's
// message is not kept, since it may hold credentials or response text;
// the chain is kept so errors.Is still finds the reader's error.
func readError(err error) *faults.Error {
	return faults.Wrap(redactedCause{err}, faults.Retryable, CodeReadFailed, publicMessage(CodeReadFailed))
}

// redactedCause hides the text of a wrapped error and keeps the chain.
type redactedCause struct{ err error }

func (redactedCause) Error() string { return "reader error" }

func (r redactedCause) Unwrap() error { return r.err }
