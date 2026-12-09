package transform

import (
	"fmt"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// Error codes of this package. Every error an operation returns is a
// [*faults.Error] with one of these codes, except a context error, which is
// returned as [context.Context.Err] gives it (faults classifies it). Read
// the code with [faults.CodeOf]. Codes are part of the public contract and
// never change meaning. Errors name fields, kinds and row indices, never
// cell values.
const (
	// CodeInvalidArgument: an argument is malformed, for example a nil
	// frame, a negative offset, an empty or duplicate field name, or a
	// percentile outside 0 to 100. Category invalid.
	CodeInvalidArgument = "transform.invalid_argument"
	// CodeFieldNotFound: a named field is not in the frame. Category
	// invalid.
	CodeFieldNotFound = "transform.field_not_found"
	// CodeTypeMismatch: an operation does not apply to a field's kind, or a
	// predicate value does not match it. Category invalid.
	CodeTypeMismatch = "transform.type_mismatch"
	// CodeCastFailed: a value cannot be converted to a non-nullable target
	// type. Category invalid.
	CodeCastFailed = "transform.cast_failed"
	// CodeOverflow: an integer or duration sum overflowed. Category
	// invalid.
	CodeOverflow = "transform.overflow"
	// CodeDuplicatePoint: [ToWide] found two rows for the same time and
	// series. Category invalid.
	CodeDuplicatePoint = "transform.duplicate_point"
	// CodeGroupLimit: [GroupBy] found more groups than [Limits.MaxGroups].
	// Category limit.
	CodeGroupLimit = "transform.group_limit"
	// CodeFieldLimit: [ToWide] would produce more fields than
	// [Limits.MaxFields]. Category limit.
	CodeFieldLimit = "transform.field_limit"
	// CodeInternal: the frame module rejected a frame this package built;
	// this is a bug. Category internal.
	CodeInternal = "transform.internal"
)

// Codes returns every error code this package can return, for
// documentation and tests.
func Codes() []string {
	return []string{
		CodeInvalidArgument,
		CodeFieldNotFound,
		CodeTypeMismatch,
		CodeCastFailed,
		CodeOverflow,
		CodeDuplicatePoint,
		CodeGroupLimit,
		CodeFieldLimit,
		CodeInternal,
	}
}

// Reason codes this package adds to the frames it returns. Reasons the
// input frame carries are kept.
const (
	// ReasonCastNull: [Cast] turned values it could not convert into
	// nulls; Count says how many.
	ReasonCastNull = "cast_null"
	// ReasonNullTimeSkipped: [ToWide] skipped rows whose time is null;
	// Count says how many.
	ReasonNullTimeSkipped = "null_time_skipped"
)

// publicMessage returns the client-safe message for code.
func publicMessage(code string) string {
	switch code {
	case CodeInvalidArgument:
		return "The transform arguments are invalid."
	case CodeFieldNotFound:
		return "A field named by the transform does not exist."
	case CodeTypeMismatch:
		return "The transform does not apply to the field type."
	case CodeCastFailed:
		return "A value cannot be converted to the requested type."
	case CodeOverflow:
		return "An aggregate overflowed."
	case CodeDuplicatePoint:
		return "The time series has two values for the same time."
	case CodeGroupLimit:
		return "The transform produced too many groups."
	case CodeFieldLimit:
		return "The transform produced too many fields."
	default:
		return "The transform failed."
	}
}

// category returns the category of code.
func category(code string) faults.Category {
	switch code {
	case CodeGroupLimit, CodeFieldLimit:
		return faults.Limit
	case CodeInternal:
		return faults.Internal
	default:
		return faults.Invalid
	}
}

// fieldName names a field in an error (see [fieldNameOf]).
func fieldName(fd *frame.Field) string {
	return fieldNameOf(fd.Name(), fd.Meta().Classification)
}

// fieldNameOf names a field in an error only when its data is public or
// internal. A name may be built from label values (see [ToWide]), so any other
// field, including one with no classification, is described by its
// classification instead.
func fieldNameOf(name string, cl frame.Classification) string {
	switch cl {
	case frame.ClassPublic, frame.ClassInternal:
		return fmt.Sprintf("%q", name)
	case "":
		return "an unclassified field"
	}
	return "a " + string(cl) + " field"
}

// errorf returns a classified error with an internal detail. Callers pass
// only field names, kinds, row indices, counts and fixed text, never cell
// values.
func errorf(code, format string, args ...any) *faults.Error {
	return faults.New(category(code), code, publicMessage(code)).WithDetail(fmt.Sprintf(format, args...))
}

// wrapf is errorf with a cause. Causes come from the frame module, whose
// errors never quote cell values either.
func wrapf(cause error, code, format string, args ...any) *faults.Error {
	return errorf(code, format, args...).WithCause(cause)
}
