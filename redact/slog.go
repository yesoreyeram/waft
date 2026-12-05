package redact

import (
	"context"
	"fmt"
	"log/slog"
)

// Attr returns a redacted copy of a; a itself is not changed. It resolves
// [slog.LogValuer] values first. Every method of a value that Attr calls
// (LogValue, Error, String, Format) is guarded: if it panics, as it may for
// a typed nil pointer, the value is replaced with the mask, and the panic
// message is not passed on. Then:
//
//   - if the key is sensitive, the whole value (a group included) is
//     replaced with the mask;
//   - strings are redacted with [Redactor.String];
//   - groups are redacted attribute by attribute;
//   - errors are replaced with their redacted message, a string, so the next
//     handler never sees another form of the error (MarshalText, MarshalJSON
//     or Format output);
//   - other values of kind [slog.KindAny] are formatted with %+v and passed
//     on as that string, replaced with the mask as a whole if it contains a
//     pattern match; the value itself never reaches the next handler, so its
//     MarshalJSON or MarshalText output cannot leak. Implement
//     [slog.LogValuer] to control how a type is logged.
//
// Numbers, booleans, times and durations are kept unless their key is
// sensitive. The zero Attr and empty groups, which handlers omit, are
// passed on unchanged, even under a sensitive key: they hold no data.
//
// The traversal is bounded, so a LogValuer that returns itself, or very
// deep or wide groups, cannot make it run without end. Each call has one
// budget, shared by every nested group and LogValue call: at most
// 100 levels of groups and LogValuers on any path, and at most
// 10,000 attributes and LogValue calls in all. An attribute reached
// after the budget runs out keeps its key, and its value is replaced with
// the mask.
func (r *Redactor) Attr(a slog.Attr) slog.Attr {
	b := budget{left: maxVisits}
	return r.attr(a, &b, 0)
}

// maxDepth is the deepest level of nested groups and LogValuer calls that
// [Redactor.Attr] and [Handler] look into. A value below it is masked.
const maxDepth = 100

// maxVisits is the number of attributes and LogValue calls that one call
// to [Redactor.Attr], or one [Handler.Handle] or [Handler.WithAttrs] call,
// visits. Values reached after that are masked.
const maxVisits = 10_000

// budget bounds one traversal: one is made per top-level call (Attr,
// Handle, WithAttrs) and passed to every recursive step.
type budget struct {
	left int // attributes and LogValue calls still allowed
}

// take uses up one visit, or reports false if none is left.
func (b *budget) take() bool {
	if b.left <= 0 {
		return false
	}
	b.left--
	return true
}

// attr redacts a at the given depth, using up budget b.
func (r *Redactor) attr(a slog.Attr, b *budget, depth int) slog.Attr {
	if a.Equal(slog.Attr{}) {
		return a // the zero Attr tells handlers to omit it
	}
	if depth > maxDepth || !b.take() {
		return slog.String(a.Key, Mask)
	}
	v, depth := resolve(a.Value, b, depth)
	if isEmptyGroup(v) {
		return slog.Attr{Key: a.Key, Value: v} // handlers omit empty groups
	}
	if r.SensitiveKey(a.Key) {
		return slog.String(a.Key, r.mask(text(v.String)))
	}
	return slog.Attr{Key: a.Key, Value: r.value(v, b, depth)}
}

// value redacts a resolved value whose key is not sensitive, found at the
// given depth, using up budget b.
func (r *Redactor) value(v slog.Value, b *budget, depth int) slog.Value {
	switch v.Kind() {
	case slog.KindString:
		s := v.String()
		if red := r.String(s); red != s {
			return slog.StringValue(red)
		}
	case slog.KindGroup:
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, a := range group {
			out[i] = r.attr(a, b, depth+1)
		}
		return slog.GroupValue(out...)
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			// Always pass on the checked message: the next handler
			// might log another form of the error, such as its
			// MarshalText or MarshalJSON output.
			return slog.StringValue(r.String(text(err.Error)))
		}
		// Pass on only the checked text, never the value itself: the next
		// handler might log another form of it, such as its MarshalJSON or
		// MarshalText output.
		s := text(func() string { return fmt.Sprintf("%+v", v.Any()) })
		if r.String(s) != s {
			return slog.StringValue(r.mask(s))
		}
		return slog.StringValue(s)
	}
	return v
}

// Handler is a [slog.Handler] that redacts the message and attributes of
// every record before passing it to the next handler. Build it with
// [NewHandler]. Records and attributes passed to it are not changed.
// Attributes are redacted as by [Redactor.Attr], except that all the
// attributes of one record, or of one WithAttrs call, share one traversal
// budget.
type Handler struct {
	next slog.Handler
	r    *Redactor
	// maskAll is set inside a group whose name is a sensitive key: every
	// attribute in it is replaced with the mask.
	maskAll bool
}

// NewHandler returns a Handler that redacts records with r and passes them
// to next. It panics if next or r is nil.
func NewHandler(next slog.Handler, r *Redactor) *Handler {
	if next == nil || r == nil {
		panic("redact: NewHandler needs a non-nil handler and redactor")
	}
	return &Handler{next: next, r: r}
}

// Enabled reports whether the next handler handles records at level.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle redacts the message and attributes of rec into a new record and
// passes it to the next handler.
func (h *Handler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, h.r.String(rec.Message), rec.PC)
	b := budget{left: maxVisits}
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a, &b))
		return true
	})
	return h.next.Handle(ctx, out)
}

// WithAttrs returns a Handler whose next handler has the redacted attrs.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	b := budget{left: maxVisits}
	for i, a := range attrs {
		out[i] = h.attr(a, &b)
	}
	return &Handler{next: h.next.WithAttrs(out), r: h.r, maskAll: h.maskAll}
}

// WithGroup returns a Handler that opens group name on the next handler. If
// name is a sensitive key, every attribute added to the group is masked.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &Handler{
		next:    h.next.WithGroup(name),
		r:       h.r,
		maskAll: h.maskAll || h.r.SensitiveKey(name),
	}
}

// attr redacts a top-level attribute of a record or WithAttrs call, using
// up budget b.
func (h *Handler) attr(a slog.Attr, b *budget) slog.Attr {
	if !h.maskAll {
		return h.r.attr(a, b, 0)
	}
	if a.Equal(slog.Attr{}) {
		return a // the zero Attr tells handlers to omit it
	}
	if !b.take() {
		return slog.String(a.Key, Mask)
	}
	v, _ := resolve(a.Value, b, 0)
	if isEmptyGroup(v) {
		return slog.Attr{Key: a.Key, Value: v} // handlers omit empty groups
	}
	return slog.String(a.Key, h.r.mask(text(v.String)))
}

// resolve is like [slog.Value.Resolve], but it counts each LogValue call
// as one level of depth and one visit of budget b, and gives [Mask] once
// maxDepth or the budget is reached, or if a LogValue method panics,
// instead of an error value that holds the panic and a stack trace. It
// returns the depth after the calls.
func resolve(v slog.Value, b *budget, depth int) (slog.Value, int) {
	for v.Kind() == slog.KindLogValuer {
		depth++
		if depth > maxDepth || !b.take() {
			return slog.StringValue(Mask), depth
		}
		v = guard(v.LogValuer().LogValue, slog.StringValue(Mask))
	}
	return v, depth
}

// isEmptyGroup reports whether the resolved value v is a group with no
// attributes. Handlers omit such groups, so there is nothing to mask.
func isEmptyGroup(v slog.Value) bool {
	return v.Kind() == slog.KindGroup && len(v.Group()) == 0
}
