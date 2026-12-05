package faults

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

// Error is a classified error with a stable code.
//
// Create one with [New] or [Wrap], or as a composite literal. The With
// methods return modified copies, so a package-level *Error can be used as a
// template without being changed.
type Error struct {
	// Code is the stable, machine-readable identifier, for example
	// "connector.rate_limited". See [ValidateCode].
	Code string
	// Category says how callers should react. An empty or unknown category
	// is read as [Internal].
	Category Category
	// Message is a short, human-readable description that is safe to show
	// to clients. It must not contain internal details or secrets.
	Message string
	// Detail is internal context for operators. It appears in logs and in
	// Error(), never in [PublicMessage] or [NewProblem]. It must not
	// contain secrets.
	Detail string
	// Cause is the underlying error, if any. It is returned by Unwrap.
	Cause error
	// Attrs are a few structured attributes for logs, such as a connector
	// name or an upstream status code. They are never shown to clients.
	Attrs []slog.Attr
}

// New returns an [*Error] with the given category, code and public message.
func New(category Category, code, message string) *Error {
	return &Error{Code: code, Category: category, Message: message}
}

// Wrap returns an [*Error] with the given category, code and public message
// that wraps cause. If cause is nil, Wrap behaves like [New]. The cause's
// text is treated as internal: it appears in logs, never in [PublicMessage].
func Wrap(cause error, category Category, code, message string) *Error {
	return &Error{Code: code, Category: category, Message: message, Cause: cause}
}

// WithDetail returns a copy of e with Detail set to detail.
func (e *Error) WithDetail(detail string) *Error {
	c := e.clone()
	c.Detail = detail
	return c
}

// WithCause returns a copy of e with Cause set to cause.
func (e *Error) WithCause(cause error) *Error {
	c := e.clone()
	c.Cause = cause
	return c
}

// WithAttrs returns a copy of e with attrs appended to its Attrs.
func (e *Error) WithAttrs(attrs ...slog.Attr) *Error {
	c := e.clone()
	c.Attrs = append(c.Attrs, attrs...)
	return c
}

// clone returns a copy of e that shares no Attrs backing array with it, so
// changing the copy can never change a template error or its siblings.
func (e *Error) clone() *Error {
	c := *e
	c.Attrs = slices.Clone(e.Attrs)
	return &c
}

// Error returns the code, public message, internal detail and cause, joined
// by ": ", skipping empty parts. It is meant for logs, not for clients; use
// [PublicMessage] for text that leaves the process. A nil *Error returns
// "<nil>".
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	parts := make([]string, 0, 4)
	for _, p := range []string{e.Code, e.Message, e.Detail} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if e.Cause != nil {
		parts = append(parts, e.Cause.Error())
	}
	return strings.Join(parts, ": ")
}

// ErrorCode returns e's code. Together with [Error.ErrorCategory] it lets
// packages that must not import faults, such as obs, read the
// classification through a small interface. It is safe on a nil *Error.
func (e *Error) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// ErrorCategory returns e's category as a string, normalised like
// [CategoryOf]: an empty or unknown category reads as "internal". It
// returns "" on a nil *Error. See [Error.ErrorCode].
func (e *Error) ErrorCategory() string {
	if e == nil {
		return ""
	}
	return string(categoryOrInternal(e.Category))
}

// Unwrap returns the cause, so [errors.Is] and [errors.As] see through e.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is reports whether target is an [*Error] with the same non-empty code. It
// lets [errors.Is] match against a template error:
//
//	var ErrRateLimited = faults.New(faults.Limit, "connector.rate_limited", "Rate limited.")
//	...
//	errors.Is(err, ErrRateLimited) // true for any *Error with that code
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && e != nil && t != nil && e.Code != "" && e.Code == t.Code
}

// LogValue implements [slog.LogValuer]. It logs the code, category, message,
// detail, cause text and attributes as a group. Empty fields are omitted.
func (e *Error) LogValue() slog.Value {
	if e == nil {
		return slog.StringValue("<nil>")
	}
	attrs := make([]slog.Attr, 0, 6)
	attrs = append(attrs,
		slog.String("code", e.Code),
		slog.String("category", string(categoryOrInternal(e.Category))),
	)
	if e.Message != "" {
		attrs = append(attrs, slog.String("message", e.Message))
	}
	if e.Detail != "" {
		attrs = append(attrs, slog.String("detail", e.Detail))
	}
	if e.Cause != nil {
		attrs = append(attrs, slog.String("cause", e.Cause.Error()))
	}
	if len(e.Attrs) > 0 {
		attrs = append(attrs, slog.Attr{Key: "attrs", Value: slog.GroupValue(e.Attrs...)})
	}
	return slog.GroupValue(attrs...)
}

// As returns the outermost [*Error] in err's chain, if there is one. It
// walks the chain in the same depth-first order as [errors.As], following
// both Unwrap() error and Unwrap() []error, but skips typed-nil *Error
// values so that one cannot hide a real classification behind it.
func As(err error) (*Error, bool) {
	switch x := err.(type) {
	case nil:
		return nil, false
	case *Error:
		if x != nil {
			return x, true
		}
		return nil, false
	case interface{ Unwrap() error }:
		return As(x.Unwrap())
	case interface{ Unwrap() []error }:
		for _, child := range x.Unwrap() {
			if e, ok := As(child); ok {
				return e, true
			}
		}
	}
	return nil, false
}

// CategoryOf returns the category of err: that of the outermost [*Error] in
// its chain, or the classification described in the package documentation
// for errors without one. CategoryOf(nil) returns [Internal]; check for nil
// first.
func CategoryOf(err error) Category {
	if e, ok := As(err); ok {
		return categoryOrInternal(e.Category)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return Retryable
	case errors.Is(err, context.Canceled):
		return Permanent
	default:
		return Internal
	}
}

// CodeOf returns the code of err: that of the outermost [*Error] in its
// chain, or [CodeDeadlineExceeded], [CodeCanceled] or [CodeUnknown] for
// errors without one. CodeOf(nil) returns "".
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := As(err); ok {
		return e.Code
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return CodeDeadlineExceeded
	case errors.Is(err, context.Canceled):
		return CodeCanceled
	default:
		return CodeUnknown
	}
}

// IsRetryable reports whether err is non-nil and in category [Retryable].
// Errors in category [Limit] are not reported as retryable: they may only be
// retried after the limit resets, which the caller must decide.
func IsRetryable(err error) bool {
	return err != nil && CategoryOf(err) == Retryable
}

// PublicMessage returns text about err that is safe to show to clients: the
// Message of the outermost [*Error] in its chain, or the
// [Category.DefaultMessage] of [CategoryOf](err) when that is empty or there
// is no [*Error]. It never returns internal detail or the text of a cause.
// PublicMessage(nil) returns "".
func PublicMessage(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := As(err); ok && e.Message != "" {
		return e.Message
	}
	return CategoryOf(err).DefaultMessage()
}

// HTTPStatus returns the HTTP status code for err, that of
// [CategoryOf](err). HTTPStatus(nil) returns 200.
func HTTPStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	return CategoryOf(err).HTTPStatus()
}

func categoryOrInternal(c Category) Category {
	if c.Valid() {
		return c
	}
	return Internal
}
