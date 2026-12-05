package faults

import "fmt"

// Codes used by this package for errors that carry no [*Error].
const (
	// CodeUnknown is the code of an error that carries no [*Error].
	CodeUnknown = "internal.unknown"
	// CodeCanceled is the code of [context.Canceled].
	CodeCanceled = "context.canceled"
	// CodeDeadlineExceeded is the code of [context.DeadlineExceeded].
	CodeDeadlineExceeded = "context.deadline_exceeded"
	// CodeInvalidCode is the code returned by [ValidateCode] for a malformed
	// code.
	CodeInvalidCode = "faults.invalid_code"
)

// MaxCodeLen is the maximum length of a code in bytes.
const MaxCodeLen = 128

// ValidateCode checks that code has the documented format and returns an
// [*Error] with category [Invalid] and code [CodeInvalidCode] if it does not.
//
// A valid code is at most [MaxCodeLen] bytes and has two or more segments
// separated by dots. Each segment starts with a lowercase ASCII letter
// followed by lowercase ASCII letters, digits or underscores. Examples:
// "connector.rate_limited", "auth.token_expired", "store.sql.deadlock".
//
// Constructors do not validate codes; call ValidateCode in tests for the
// codes a module declares.
func ValidateCode(code string) error {
	invalid := func(reason string) error {
		return New(Invalid, CodeInvalidCode, "invalid error code").
			WithDetail(fmt.Sprintf("code %q: %s", truncate(code, MaxCodeLen), reason))
	}
	if code == "" {
		return invalid("empty")
	}
	if len(code) > MaxCodeLen {
		return invalid(fmt.Sprintf("longer than %d bytes", MaxCodeLen))
	}
	segments := 1
	start := true // at the start of a segment
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case c == '.':
			if start {
				return invalid("empty segment")
			}
			segments++
			start = true
		case c >= 'a' && c <= 'z':
			start = false
		case (c >= '0' && c <= '9') || c == '_':
			if start {
				return invalid("segment must start with a lowercase letter")
			}
		default:
			return invalid(fmt.Sprintf("invalid character at byte %d", i))
		}
	}
	if start {
		return invalid("empty segment")
	}
	if segments < 2 {
		return invalid(`want "<namespace>.<reason>"`)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
