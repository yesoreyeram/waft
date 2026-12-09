package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/yesoreyeram/waft/frame"
)

// Cast returns f with the named field converted to type to. Other fields
// are unchanged.
//
// Nulls stay null; a non-nullable target type requires a field without
// nulls. A value that cannot be converted (the string "abc" to int64, the
// float 1.5 to int64, bytes that are not UTF-8 to string, ...) becomes null
// when to is nullable, and the result gets one [ReasonCastNull] reason that
// counts them; when to is not nullable it is an error ([CodeCastFailed])
// that names the row, never the value.
//
// Supported conversions, besides any kind to itself:
//
//   - to String: from bool ("true"), int64, float64 (shortest form that
//     round-trips, "NaN", "+Inf"), time (RFC 3339 with nanoseconds, in UTC
//     when the offset is not whole minutes within ±24 hours),
//     duration ("1h2m"), bytes (must be UTF-8) and JSON (its stored text:
//     compacted, with <, > and & escaped as \u003c, \u003e and \u0026).
//   - from String: to bool ([strconv.ParseBool]), int64 (base 10), float64
//     ([strconv.ParseFloat]), time (RFC 3339, years 0 to 9999), duration
//     ([time.ParseDuration]), bytes and JSON (must be a valid JSON value).
//   - between Int64 and Float64: a float converts only when it is a whole
//     number in the int64 range.
//   - Bool to Int64 (0 or 1) and Int64 to Bool (0 is false, anything else
//     true).
//   - between Int64 and Duration, as nanoseconds.
//
// Any other pair is an error ([CodeTypeMismatch]).
func Cast(ctx context.Context, f *frame.Frame, field string, to frame.Type, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	fd, err := lookup(f, field)
	if err != nil {
		return nil, err
	}
	if !to.Kind.Valid() {
		return nil, errorf(CodeInvalidArgument, "Cast: invalid target kind")
	}
	from := fd.Type().Kind
	conv := converter(from, to.Kind)
	if conv == nil {
		return nil, errorf(CodeTypeMismatch, "Cast: field %s cannot be converted from %s to %s", fieldName(fd), from, to.Kind)
	}
	if !to.Nullable && fd.NullCount() > 0 {
		return nil, errorf(CodeCastFailed, "Cast: field %s holds nulls, target type %s is not nullable", fieldName(fd), to)
	}
	c := newConfig(opts)

	srcs := sources(f)
	idx := 0
	defs := make([]frame.FieldDef, len(srcs))
	for i, s := range srcs {
		defs[i] = s.def
		if s.def.Name == field {
			idx = i
			defs[i].Type = to
		}
	}
	meta := f.Meta()
	col := newColumn(fd)
	out, err := newOutput(f.Name(), defs, meta, c.limits, capRows(f.Len(), c.limits.MaxRows))
	if err != nil {
		return nil, err
	}
	// Each row is converted as it is appended, so a result cut by the limits
	// never holds the values past the cut. A failed conversion is counted
	// only once its row is kept.
	row := make([]any, len(srcs))
	kept, added := 0, 0
	for r := range f.Len() {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		// The row past MaxRows only tells the builder the result is cut. It
		// is not converted: the builder refuses it on the row cap first.
		var v any
		failed := false
		if kept < c.limits.MaxRows {
			switch {
			case col.null(r):
				v = cell(fd, r)
			default:
				cv, ok := conv(col, r)
				if !ok {
					if !to.Nullable {
						return nil, errorf(CodeCastFailed, "Cast: field %s row %d cannot be converted from %s to %s", fieldName(fd), r, from, to.Kind)
					}
					failed = true
				} else {
					v = cv
				}
			}
		}
		for i, s := range srcs {
			if i == idx {
				row[i] = v
			} else {
				row[i] = cell(s.fd, r)
			}
		}
		ok, err := out.add(row...)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		kept++
		if failed {
			added++
		}
	}
	if added > 0 {
		out.b.Meta.Reasons = append(out.b.Meta.Reasons, frame.Reason{
			Code:    ReasonCastNull,
			Message: fmt.Sprintf("%d values of field %s could not be converted to %s", added, fieldName(fd), to.Kind),
			Count:   added,
		})
	}
	return out.build()
}

// conversion converts the non-null value at row r. It reports false when
// the value cannot be converted.
type conversion func(c *column, r int) (any, bool)

// converter returns the conversion from kind from to kind to, or nil when
// there is none.
func converter(from, to frame.Kind) conversion {
	if from == to {
		return func(c *column, r int) (any, bool) { return c.fd.Value(r), true }
	}
	switch to {
	case frame.String:
		return toString(from)
	case frame.Int64:
		switch from {
		case frame.String:
			return func(c *column, r int) (any, bool) {
				v, err := strconv.ParseInt(c.s[r], 10, 64)
				return v, err == nil
			}
		case frame.Float64:
			return func(c *column, r int) (any, bool) {
				x := c.f[r]
				if x != math.Trunc(x) || x < -0x1p63 || x >= 0x1p63 { // NaN fails the first test
					return nil, false
				}
				return int64(x), true
			}
		case frame.Bool:
			return func(c *column, r int) (any, bool) {
				if c.b[r] {
					return int64(1), true
				}
				return int64(0), true
			}
		case frame.Duration:
			return func(c *column, r int) (any, bool) { return int64(c.d[r]), true }
		}
	case frame.Float64:
		switch from {
		case frame.String:
			return func(c *column, r int) (any, bool) {
				v, err := strconv.ParseFloat(c.s[r], 64)
				return v, err == nil
			}
		case frame.Int64:
			return func(c *column, r int) (any, bool) { return float64(c.i[r]), true }
		}
	case frame.Bool:
		switch from {
		case frame.String:
			return func(c *column, r int) (any, bool) {
				v, err := strconv.ParseBool(c.s[r])
				return v, err == nil
			}
		case frame.Int64:
			return func(c *column, r int) (any, bool) { return c.i[r] != 0, true }
		}
	case frame.Duration:
		switch from {
		case frame.String:
			return func(c *column, r int) (any, bool) {
				v, err := time.ParseDuration(c.s[r])
				return v, err == nil
			}
		case frame.Int64:
			return func(c *column, r int) (any, bool) { return time.Duration(c.i[r]), true }
		}
	case frame.Time:
		if from == frame.String {
			return func(c *column, r int) (any, bool) {
				v, err := time.Parse(time.RFC3339Nano, c.s[r])
				if err != nil || !encodable(v) {
					return nil, false
				}
				return v, true
			}
		}
	case frame.Bytes:
		if from == frame.String {
			return func(c *column, r int) (any, bool) { return []byte(c.s[r]), true }
		}
	case frame.JSON:
		if from == frame.String {
			return func(c *column, r int) (any, bool) {
				raw := []byte(c.s[r])
				if !json.Valid(raw) || !pairedSurrogates(raw) || isNullLiteral(raw) {
					return nil, false
				}
				return json.RawMessage(raw), true
			}
		}
	}
	return nil
}

// toString returns the conversion from kind from to String.
func toString(from frame.Kind) conversion {
	switch from {
	case frame.Bool:
		return func(c *column, r int) (any, bool) { return strconv.FormatBool(c.b[r]), true }
	case frame.Int64:
		return func(c *column, r int) (any, bool) { return strconv.FormatInt(c.i[r], 10), true }
	case frame.Float64:
		return func(c *column, r int) (any, bool) { return strconv.FormatFloat(c.f[r], 'g', -1, 64), true }
	case frame.Time:
		return func(c *column, r int) (any, bool) { return rfc3339(c.t[r]), true }
	case frame.Duration:
		return func(c *column, r int) (any, bool) { return c.d[r].String(), true }
	case frame.Bytes:
		return func(c *column, r int) (any, bool) {
			if !utf8.Valid(c.by[r]) {
				return nil, false
			}
			return string(c.by[r]), true
		}
	case frame.JSON:
		return func(c *column, r int) (any, bool) { return string(c.by[r]), true }
	}
	return nil
}

// rfc3339 formats t in RFC 3339 with nanoseconds. RFC 3339 offsets have
// whole minutes and stay within ±24 hours, so a time with any other offset
// is written in UTC, as the frame wire format does: the instant is kept.
func rfc3339(t time.Time) string {
	if _, off := t.Zone(); off%60 != 0 || off <= -24*3600 || off >= 24*3600 {
		t = t.UTC()
	}
	return t.Format(time.RFC3339Nano)
}

// encodable reports whether a frame can hold t: the wire format needs a
// four-digit year, in t's own offset and in UTC.
func encodable(t time.Time) bool {
	// The frame writes t in UTC only when its offset is not whole minutes or
	// is out of range, and checks the year in the form it writes.
	if _, off := t.Zone(); off%60 != 0 || off <= -24*3600 || off >= 24*3600 {
		t = t.UTC()
	}
	y := t.Year()
	return y >= 0 && y <= 9999
}

// isNullLiteral reports whether the valid JSON value raw is null: a frame
// stores it as a null, so a cast from a string would turn a value into a
// null silently.
// isNullLiteral reports whether raw, which is valid JSON, is the null literal.
// It checks the text only, so large values are not decoded.
func isNullLiteral(raw []byte) bool {
	return bytes.Equal(bytes.Trim(raw, " \t\r\n"), []byte("null"))
}

// pairedSurrogates reports whether every \u escape of a UTF-16 surrogate in
// the valid JSON data is a high surrogate directly followed by a low one,
// as frames require (a lone surrogate would decode as U+FFFD).
func pairedSurrogates(data []byte) bool {
	hex := func(i int) rune { // the 4 hex digits at data[i:], or -1
		if i+4 > len(data) {
			return -1
		}
		r, err := strconv.ParseUint(string(data[i:i+4]), 16, 32)
		if err != nil {
			return -1
		}
		return rune(r)
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++ // the escaped character
		if i >= len(data) || data[i] != 'u' {
			continue
		}
		r := hex(i + 1)
		i += 4
		switch {
		case r >= 0xd800 && r < 0xdc00: // high: a low one must follow
			if i+2 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return false
			}
			if lo := hex(i + 3); lo < 0xdc00 || lo > 0xdfff {
				return false
			}
			i += 6
		case r >= 0xdc00 && r <= 0xdfff: // low without a high one
			return false
		}
	}
	return true
}
