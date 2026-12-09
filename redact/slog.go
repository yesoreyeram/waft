package redact

import (
	"context"
	"iter"
	"log/slog"
	"reflect"
	"slices"
)

// Attr returns a redacted copy of a; a itself is not changed. It resolves
// [slog.LogValuer] values first. Every method of a value that Attr calls
// (LogValue, Error, String) is guarded: if it panics, as it may for a
// typed nil pointer, the value is replaced with the mask, and the panic
// message is not passed on. Then:
//
//   - every key and group name passed on is redacted with
//     [Redactor.String], as a value is, since the next handler writes it:
//     an email address used as a key is masked. Whether the key is
//     sensitive is found from the key as given;
//   - if the key is sensitive, the whole value (a group included) is
//     replaced with the mask, without being looked into. With
//     [WithHashKey] the mask is the hash of the value's text, written by
//     the package's own bounded formatter (see below); if a part of the
//     value had to be masked to write it (a cycle, or a part past the
//     budget), the plain [Mask] is used instead;
//   - strings are redacted with [Redactor.String];
//   - groups are redacted attribute by attribute;
//   - errors are replaced with their redacted message, a string, as
//     [Redactor.Error] gives it, so the next handler never sees another
//     form of the error (MarshalText, MarshalJSON or Format output);
//   - other values of kind [slog.KindAny] are written as text by the
//     package's own formatter and passed on as that string, replaced with
//     the mask as a whole if it contains a pattern match, or the password
//     of a URL in the text of an Error or String method or of an error
//     message the formatter writes (a join, or a standard library error
//     that wraps another, wherever it is found); the value itself
//     never reaches the next handler, so its MarshalJSON or MarshalText
//     output cannot leak. Implement [slog.LogValuer] to control how a type
//     is logged;
//   - an error or other value of kind [slog.KindAny] of which the
//     formatter could not write some part (a cycle, a channel or
//     function, a part past the budget or the text limit, or a method
//     that panicked) is replaced with the plain [Mask] as a whole: the
//     parts written could hold the start of a secret whose end was cut,
//     such as a PEM header and body without the footer the rule needs.
//
// The formatter never hands a value to fmt. Its text is close to %+v:
// "<nil>", numbers, booleans and strings as %v writes them; the result of
// Error or String for a type that has one (never Format); structs as
// "{Name:value Other:value}", slices and arrays as "[a b]", maps as
// "map[k:v k2:v2]" with sorted keys, and non-nil pointers as "&" and what
// they point to, at any depth. A slog.Value or slog.Attr (or a pointer to
// one) and an error made by errors.Join are written as their String or
// Error method would write them, but by the formatter itself, under the
// budget, since those methods recurse without a bound. It fails closed one
// part at a time: a channel, a function, an unsafe pointer, a pointer, map
// or slice that holds itself (a cycle), a map whose keys cost more to
// sort than the budget left (such as a map with [1000000]byte keys), and
// any part past the budget below is written as the mask. An Error, String
// or LogValue method that never returns, or that builds a huge string, is
// user code, and is not bounded; a result too long for the text budget is
// masked once it returns.
//
// Numbers, booleans, times and durations are kept unless their key is
// sensitive. The zero Attr and empty groups, which handlers omit, are
// passed on unchanged, even under a sensitive key: they hold no data.
//
// The traversal is bounded, so a LogValuer that returns itself, a map
// that holds itself, or very deep, wide or shared values, cannot make it
// run without end, or do or allocate much more than the budget allows.
// Each call has one budget, shared by every nested group, LogValue call
// and formatted value: at most 100 levels of groups, LogValuers and nested
// values on any path, and at most 10,000 visits in all, and at most 1 MiB
// of text for one formatted value. Each attribute (the zero Attr
// included), LogValue call and formatted value (each element, field, map
// entry and method call) is a visit, and so is a value too deep to look
// into. Work that grows with the input is charged before it is done: a
// LogValue, Error or String call on a value over 1 KiB costs one more
// visit per KiB it copies; each KiB of a key, of a string redacted, of
// formatted text written and again when it is checked, of a method's
// result (checked before it is read), and of the key and value of a map
// entry copied, one more; each map entry copied one more; and sorting a
// map and checking it for equal keys the cost of every key,
// ⌈log2(n+1)⌉+1 times for n keys (a map that costs more is masked
// whole). A redacted string or error message longer than its source
// (masks can be longer than what they replace) costs one more visit per
// KiB of the difference.
//
// A charge that fails spends the budget: the attribute it was for, and
// everything after it, fail closed, even parts that would cost less. An
// attribute reached after the budget runs out is not copied: the rest of
// its group (or record, or WithAttrs call) is replaced with one attribute
// whose key and value are [Mask]. So is an attribute whose key costs more
// than the visits left: its key is not passed on, since the next handler
// would write it. An attribute whose string value costs more than the
// visits left keeps its key, and its value is replaced with the mask. A
// string, key or method result that would take a formatted value past 1
// MiB, or past the budget, is masked before it is copied, and so is the
// rest of that value.
//
// The result is a fixed point: Attr of it is equal to it. Redacting
// already redacted text changes nothing (see [Redactor.String]), a mask
// is never masked or hashed again, and no part of the result costs more
// to redact than its source did, so a second call reaches every part that
// the first did, and passes it on unchanged.
func (r *Redactor) Attr(a slog.Attr) slog.Attr {
	b := budget{left: maxVisits}
	return r.attr(a, &b, 0)
}

// maxDepth is the deepest level of nested groups, LogValuer calls and
// formatted values that [Redactor.Attr] and [Handler] look into. A value
// below it is masked.
const maxDepth = 100

// maxVisits is the number of attributes, LogValue calls and formatted
// values (elements, fields, map entries, Error and String calls) that one
// call to [Redactor.Attr], or one [Handler.Handle] or [Handler.WithAttrs]
// call, visits; work that grows with the size of a value (text, and large
// values copied) costs one more visit per KiB. Values reached after that
// are masked.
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
	// Checking, redacting and passing on the key reads all of it:
	// charge it like any other text. A key that costs more than is left
	// is neither checked nor passed on (see [Redactor.key]). An
	// attribute too deep to look into uses up its visit too.
	key, ok := r.key(a.Key, b)
	if !ok {
		return restAttr
	}
	if depth > maxDepth {
		return slog.String(key, Mask)
	}
	v, depth, _ := resolve(a.Value, b, depth)
	if isEmptyGroup(v) {
		return slog.Attr{Key: key, Value: v} // handlers omit empty groups
	}
	if r.SensitiveKey(a.Key) {
		return slog.String(key, r.maskValue(v, b, depth))
	}
	return slog.Attr{Key: key, Value: r.value(v, b, depth)}
}

// key returns the key of an attribute, or the name of a group, redacted
// as [Redactor.String] redacts text, having charged budget b for it (see
// [chargeKey]), and for the result too if it is longer: the next handler
// writes the key as it writes a value, so an email address or a token
// used as a key is masked as it would be in a value. It reports false,
// the budget spent, if b does not have the charges. Whether the key is
// sensitive is found from the key itself, not from the result: a mask
// would hide the name a key rule looks for, as in "password" in
// "alice@example.com.password".
func (r *Redactor) key(key string, b *budget) (string, bool) {
	if !chargeKey(key, b) {
		return "", false
	}
	red := r.String(key)
	if !b.takeN(max(textCost(len(red))-textCost(len(key)), 0)) {
		return "", false
	}
	return red, true
}

// value redacts a resolved value whose key is not sensitive, found at the
// given depth, using up budget b.
func (r *Redactor) value(v slog.Value, b *budget, depth int) slog.Value {
	switch v.Kind() {
	case slog.KindString:
		// Redacting a string reads all of it: charge it before, so that
		// one long string shared by many attributes is not read again
		// for each of them past the budget; and charge a result longer
		// than s too (see [Redactor.redactText]).
		s := v.String()
		red, ok := r.redactText(s, b)
		if !ok {
			return slog.StringValue(Mask)
		}
		if red != s {
			return slog.StringValue(red)
		}
	case slog.KindGroup:
		group := v.Group()
		return slog.GroupValue(redactAttrs(slices.Values(group), len(group), b, func(a slog.Attr) slog.Attr {
			return r.attr(a, b, depth+1)
		})...)
	case slog.KindAny:
		if _, ok := v.Any().(error); ok {
			// Always pass on the checked message: the next handler
			// might log another form of the error, such as its
			// MarshalText or MarshalJSON output. The formatter writes
			// it as Error does, but under the budget: an error made by
			// errors.Join calls Error on every error it holds. Text
			// with a part cut is not passed on at all (see below).
			s, cut := formatAny(v.Any(), b, depth)
			if cut {
				return slog.StringValue(Mask)
			}
			// The message is then redacted as Error redacts it, URL
			// passwords included: writing it was charged, and so is
			// reading it to redact it.
			red, ok := r.redactMessage(s, b)
			if !ok {
				return slog.StringValue(Mask)
			}
			return slog.StringValue(red)
		}
		// Pass on only the checked text, never the value itself: the next
		// handler might log another form of it, such as its MarshalJSON or
		// MarshalText output. The value is never handed to fmt, whose
		// recursion has no bound and no cycle check. If a part of the
		// value was cut (a cycle, a part past the budget or the text
		// limit, an unsupported kind or a panic), the whole value is the
		// plain mask: the parts written could hold the start of a secret
		// whose end was cut, such as a PEM header and body without the
		// footer that the rule needs, and would pass the check. So is a
		// value whose text holds the password of a URL in what an Error
		// or String method wrote (see [urlPasswordSpans]): that method
		// is user code, which may write a URL itself. So is one whose
		// error message, written by the formatter (see
		// [formatter.message]), holds one, as in the path of a nested
		// *fs.PathError. Text the formatter
		// wrote, such as a struct's fields, is not looked at for URLs:
		// "{Name:a Addr:b@c}" holds no password.
		s, methods, cut := formatText(v.Any(), b, depth)
		// Checking the text reads it again: charge it as a string.
		if cut || !b.takeN(textCost(len(s))) {
			return slog.StringValue(Mask)
		}
		if r.matched(s) || hasURLPassword(s, methods) {
			return slog.StringValue(r.mask(s))
		}
		return slog.StringValue(s)
	}
	return v
}

// hasURLPassword reports whether one of the ranges of s holds the password
// of a URL (see [urlPasswordSpans]).
func hasURLPassword(s string, ranges [][2]int) bool {
	for _, m := range ranges {
		if len(urlPasswordSpans(s[m[0]:m[1]])) > 0 {
			return true
		}
	}
	return false
}

// restAttr stands for the attributes of a group, record or WithAttrs call
// that are left once the budget is spent, and for an attribute whose key
// costs more than the budget left: they are not copied or looked into,
// and their keys are not passed on.
var restAttr = slog.String(Mask, Mask)

// chargeKey uses up the visit of an attribute with the given key, and one
// more for each KiB of the key, or reports false if the budget does not
// have them. The next handler writes every key passed on to it, so a key
// that is not charged is not passed on either: one long key shared by
// many attributes is passed on, and written, only while the budget lasts.
func chargeKey(key string, b *budget) bool {
	return b.take() && b.takeN(textCost(len(key)))
}

// redactAttrs returns the n attributes of seq redacted with redact, using
// up budget b. Every attribute uses at least one visit, the zero Attr
// included, and the result grows as attributes are redacted, never sized
// by n beyond the visits left: a wide group shared by many attributes, or
// holding itself, is not copied whole each time it is reached. Once the
// budget is spent, the attributes left are replaced with one restAttr.
func redactAttrs(seq iter.Seq[slog.Attr], n int, b *budget, redact func(slog.Attr) slog.Attr) []slog.Attr {
	// Grow out as attributes are redacted: sizing it by the visits left
	// would reserve them again at every level of a group that holds
	// itself.
	out := make([]slog.Attr, 0, min(n, 8))
	for a := range seq {
		if b.left <= 0 {
			return append(out, restAttr)
		}
		if a.Equal(slog.Attr{}) {
			b.left-- // redact passes it on as it is, at no cost
		}
		out = append(out, redact(a))
	}
	return out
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
// passes it to the next handler. The message is redacted first, and is
// charged to the record's budget as a string attribute is: a message that
// costs more than the budget is replaced with [Mask], and so are the
// attributes after it.
func (h *Handler) Handle(ctx context.Context, rec slog.Record) error {
	b := budget{left: maxVisits}
	msg, ok := h.r.redactText(rec.Message, &b)
	if !ok {
		msg = Mask
	}
	out := slog.NewRecord(rec.Time, rec.Level, msg, rec.PC)
	out.AddAttrs(redactAttrs(rec.Attrs, rec.NumAttrs(), &b, func(a slog.Attr) slog.Attr {
		return h.attr(a, &b)
	})...)
	return h.next.Handle(ctx, out)
}

// WithAttrs returns a Handler whose next handler has the redacted attrs.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	b := budget{left: maxVisits}
	out := redactAttrs(slices.Values(attrs), len(attrs), &b, func(a slog.Attr) slog.Attr {
		return h.attr(a, &b)
	})
	return &Handler{next: h.next.WithAttrs(out), r: h.r, maskAll: h.maskAll}
}

// WithGroup returns a Handler that opens group name on the next handler. If
// name is a sensitive key, every attribute added to the group is masked as
// the value of a sensitive key is by [Redactor.Attr].
//
// The name is redacted and charged like a key, under a budget of its own:
// one visit, and one more per KiB, of the name and of what it grows to.
// The next handler is given the redacted name; whether the group is
// sensitive is found from the name itself. A name that costs more than
// the budget is neither checked nor passed on, since the next handler
// writes it with every record: the group is opened as [Mask] instead, and
// every attribute added to it is masked, as in a sensitive group.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	b := budget{left: maxVisits}
	red, ok := h.r.key(name, &b)
	if !ok {
		return &Handler{next: h.next.WithGroup(Mask), r: h.r, maskAll: true}
	}
	return &Handler{
		next:    h.next.WithGroup(red),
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
	key, ok := h.r.key(a.Key, b)
	if !ok {
		return restAttr
	}
	v, depth, _ := resolve(a.Value, b, 0)
	if isEmptyGroup(v) {
		return slog.Attr{Key: key, Value: v} // handlers omit empty groups
	}
	return slog.String(key, h.r.maskValue(v, b, depth))
}

// maskValue returns the mask for the resolved value v of a sensitive key,
// found at the given depth. A string that is a mask already, plain or
// hashed, is kept as it is, with or without a hash key, as
// [Redactor.String], Header and URL keep one: a hashed mask is the
// correlation token of an earlier redaction, and redacting the record
// again must not lose it. Otherwise, without a hash key it is [Mask], and
// v is not looked into at all. With one, it is the hash of the text of v,
// written by a [formatter] that uses up budget b; if some part of v was
// not looked into (a cycle, or a value past the depth or the budget) it
// is [Mask], since that text does not stand for v alone.
func (r *Redactor) maskValue(v slog.Value, b *budget, depth int) string {
	if v.Kind() == slog.KindString && isMask(v.String()) {
		return v.String() // as long as a mask: nothing to charge
	}
	if r.hashKey == nil {
		return Mask
	}
	f := formatter{b: b}
	f.slogValue(v, depth)
	if f.cut {
		return Mask
	}
	return r.mask(string(f.buf))
}

// resolve is like [slog.Value.Resolve], but it counts each LogValue call
// as one level of depth and one visit of budget b, and gives [Mask] once
// maxDepth or the budget is reached, or if a LogValue method panics,
// instead of an error value that holds the panic and a stack trace. It
// returns the depth after the calls, and false if it gave the mask.
func resolve(v slog.Value, b *budget, depth int) (slog.Value, int, bool) {
	for v.Kind() == slog.KindLogValuer {
		depth++
		lv := v.LogValuer()
		// A LogValue method with a value receiver copies its receiver,
		// as Error and String do: charge one more visit per KiB.
		if depth > maxDepth || !b.take() || !b.takeN(copyCost(reflect.TypeOf(lv), logValuerType)) {
			return slog.StringValue(Mask), depth, false
		}
		type result struct {
			v  slog.Value
			ok bool // false if LogValue panicked
		}
		res := guard(func() result { return result{lv.LogValue(), true} }, result{})
		if !res.ok {
			return slog.StringValue(Mask), depth, false
		}
		v = res.v
	}
	return v, depth, true
}

// isEmptyGroup reports whether the resolved value v is a group with no
// attributes. Handlers omit such groups, so there is nothing to mask.
func isEmptyGroup(v slog.Value) bool {
	return v.Kind() == slog.KindGroup && len(v.Group()) == 0
}
