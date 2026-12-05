package frame

import "errors"

// Errors returned by this package. Use errors.Is to test for them.
var (
	// ErrInvalid reports a frame, field or value that breaks the frame rules.
	ErrInvalid = errors.New("frame: invalid")
	// ErrTypeMismatch reports a value whose Go type does not match the field kind.
	ErrTypeMismatch = errors.New("frame: type mismatch")
	// ErrNullNotAllowed reports a null appended to a non-nullable field in strict mode.
	ErrNullNotAllowed = errors.New("frame: null not allowed")
	// ErrTruncated reports that a builder reached its row or byte limit and
	// accepts no more rows. The frame it builds has StatusTruncated.
	ErrTruncated = errors.New("frame: limit reached, frame truncated")
	// ErrBuilt reports use of a builder after Build.
	ErrBuilt = errors.New("frame: builder already built")
	// ErrSchemaMismatch reports a stream batch whose fields (names, order
	// or kinds) differ from the first batch's.
	ErrSchemaMismatch = errors.New("frame: stream batch schema differs from the first batch")
)

// Reason codes set by this package.
const (
	ReasonRowCap              = "row_cap"
	ReasonByteCap             = "byte_cap"
	ReasonContractViolation   = "contract_violation"
	ReasonNullabilityWidened  = "nullability_widened"
	ReasonTypeWidened         = "type_widened"
	ReasonFieldMissingInBatch = "field_missing_in_batch"
	ReasonStreamError         = "stream_error"
)
