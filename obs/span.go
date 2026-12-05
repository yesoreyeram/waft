package obs

import (
	"context"
	"fmt"
	"reflect"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// coder is implemented by errors that carry a stable code.
type coder interface {
	error
	ErrorCode() string
}

// categorizer is implemented by errors that carry a category.
type categorizer interface {
	error
	ErrorCategory() string
}

// StartSpan starts a span named name as a child of the span in ctx, with
// the given attributes, and returns a context holding the new span. A nil
// tracer starts a non-recording span, so callers never need a nil check.
//
// End the span with [End]:
//
//	ctx, span := obs.StartSpan(ctx, tracer, "connector.query",
//		attribute.String(obs.AttrConnectorUID, uid))
//	defer func() { obs.End(span, err) }()
func StartSpan(ctx context.Context, tracer trace.Tracer, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if tracer == nil {
		tracer = noop.NewTracerProvider().Tracer("")
	}
	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// End ends span. When err is not nil it first records err as with
// [RecordError]. A nil err leaves the status unset, as the OpenTelemetry
// conventions recommend.
func End(span trace.Span, err error) {
	if err != nil {
		RecordError(span, err)
	}
	span.End()
}

// RecordError records err on span as an "exception" event and sets the
// span status to Error, without ending the span. It adds [AttrErrorCode]
// and [AttrErrorCategory] when err, or an error it wraps, has an
// ErrorCode() string or ErrorCategory() string method. A nil err does
// nothing.
//
// Spans leave the process, so the raw error text, which can carry
// credentials (a URL with a token, say), is never recorded. The message is
// the error code when there is one and "error" otherwise, and the event
// carries the error's Go type. Code that can redact, such as a connector
// using the redact module, may add the redacted text as its own attribute.
func RecordError(span trace.Span, err error) {
	if err == nil {
		return
	}
	attrs := errorAttrs(err)
	span.SetAttributes(attrs...)
	msg := safeMessage(err)
	span.AddEvent("exception", trace.WithAttributes(
		attribute.String("exception.type", fmt.Sprintf("%T", err)),
		attribute.String("exception.message", msg),
	))
	span.SetStatus(codes.Error, msg)
}

// safeMessage returns a description of err that never includes its text.
func safeMessage(err error) string {
	if code := errorCode(err); code != "" {
		return code
	}
	return "error"
}

// errorAttrs returns the code and category attributes of err, if any.
func errorAttrs(err error) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	if code := errorCode(err); code != "" {
		attrs = append(attrs, attribute.String(AttrErrorCode, code))
	}
	if cat := find(err, func(e error) string {
		if c, ok := e.(categorizer); ok {
			return c.ErrorCategory()
		}
		return ""
	}); cat != "" {
		attrs = append(attrs, attribute.String(AttrErrorCategory, cat))
	}
	return attrs
}

func errorCode(err error) string {
	return find(err, func(e error) string {
		if c, ok := e.(coder); ok {
			return c.ErrorCode()
		}
		return ""
	})
}

// find walks err's chain depth-first, in the order [errors.As] uses, and
// returns the first non-empty value get reports. Nil pointers are skipped
// rather than called, so a typed-nil error in an errors.Join cannot hide
// the classification of a later one.
func find(err error, get func(error) string) string {
	if err == nil {
		return ""
	}
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
		return ""
	}
	if v := get(err); v != "" {
		return v
	}
	switch x := err.(type) {
	case interface{ Unwrap() error }:
		return find(x.Unwrap(), get)
	case interface{ Unwrap() []error }:
		for _, child := range x.Unwrap() {
			if v := find(child, get); v != "" {
				return v
			}
		}
	}
	return ""
}

// SetResultStatus sets [AttrFrameStatus] and [AttrFrameRows] on span, to
// describe the result a span produced, for example "partial" with 1000
// rows.
func SetResultStatus(span trace.Span, status string, rows int) {
	span.SetAttributes(
		attribute.String(AttrFrameStatus, status),
		attribute.Int(AttrFrameRows, rows),
	)
}
