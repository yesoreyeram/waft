package obs

import (
	"context"
	"errors"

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

// End ends span. When err is not nil it first records err as a span event,
// sets the span status to Error, and adds [AttrErrorCode] and
// [AttrErrorCategory] when err, or an error it wraps, has a
// ErrorCode() string or ErrorCategory() string method. A nil err leaves the status
// unset, as the OpenTelemetry conventions recommend.
func End(span trace.Span, err error) {
	if err != nil {
		RecordError(span, err)
	}
	span.End()
}

// RecordError records err on span and sets the span status to Error,
// without ending the span. It adds [AttrErrorCode] and [AttrErrorCategory]
// like [End]. A nil err does nothing.
func RecordError(span trace.Span, err error) {
	if err == nil {
		return
	}
	attrs := errorAttrs(err)
	span.SetAttributes(attrs...)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// errorAttrs returns the code and category attributes of err, if any.
func errorAttrs(err error) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	if c, ok := errors.AsType[coder](err); ok && c.ErrorCode() != "" {
		attrs = append(attrs, attribute.String(AttrErrorCode, c.ErrorCode()))
	}
	if c, ok := errors.AsType[categorizer](err); ok && c.ErrorCategory() != "" {
		attrs = append(attrs, attribute.String(AttrErrorCategory, c.ErrorCategory()))
	}
	return attrs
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
