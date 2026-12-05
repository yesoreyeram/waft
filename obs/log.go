package obs

import (
	"context"
	"io"
	"log/slog"
	"os"

	"go.opentelemetry.io/otel/trace"
)

// Format selects the output format of a logger built with [NewLogger].
type Format int

const (
	// FormatJSON writes one JSON object per line. It is the default.
	FormatJSON Format = iota
	// FormatText writes logfmt-style key=value lines, for local use.
	FormatText
)

// String returns "json" or "text".
func (f Format) String() string {
	if f == FormatText {
		return "text"
	}
	return "json"
}

// Options configures [NewLogger]. The zero value logs JSON at Info level to
// standard error.
type Options struct {
	// Format is the output format. Unknown values are treated as
	// [FormatJSON].
	Format Format
	// Level is the minimum level logged. Nil means slog.LevelInfo. Pass a
	// *slog.LevelVar to change the level at run time.
	Level slog.Leveler
	// Writer receives the log lines. Nil means os.Stderr.
	Writer io.Writer
	// Attrs are added to every record, for example the service name.
	Attrs []slog.Attr
}

// NewLogger returns a logger that writes in the chosen format and adds the
// attributes carried by the context (see [WithAttrs]) and the trace and span
// ids of the context's active span to every record. Use the context-aware
// logging methods (InfoContext, ErrorContext, ...) to benefit from them.
//
// NewLogger does not replace the default logger; call slog.SetDefault
// yourself if you want that.
func NewLogger(opts Options) *slog.Logger {
	w := opts.Writer
	if w == nil {
		w = os.Stderr
	}
	ho := &slog.HandlerOptions{Level: opts.Level}
	var h slog.Handler
	if opts.Format == FormatText {
		h = slog.NewTextHandler(w, ho)
	} else {
		h = slog.NewJSONHandler(w, ho)
	}
	if len(opts.Attrs) > 0 {
		h = h.WithAttrs(opts.Attrs)
	}
	return slog.New(NewContextHandler(h))
}

// NewContextHandler wraps next so that every record also carries the
// attributes in its context (see [WithAttrs]) and, when the context has a
// valid span, [AttrTraceID] and [AttrSpanID].
//
// Context attributes are added when the record is handled, so on a logger
// derived with WithGroup they appear inside the group.
func NewContextHandler(next slog.Handler) slog.Handler {
	return contextHandler{next: next}
}

type contextHandler struct {
	next slog.Handler
}

func (h contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	attrs := AttrsFrom(ctx)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs,
			slog.String(AttrTraceID, sc.TraceID().String()),
			slog.String(AttrSpanID, sc.SpanID().String()),
		)
	}
	if len(attrs) > 0 {
		// Clone so the caller's record is never changed.
		r = r.Clone()
		r.AddAttrs(attrs...)
	}
	return h.next.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{next: h.next.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{next: h.next.WithGroup(name)}
}
