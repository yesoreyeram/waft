package frame

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

// Missing marks a value that was absent in the source (for example a JSON
// key that was not present). It is stored as a null and tracked per row; see
// [Field.MissingCount] and [Field.IsMissing]. Use nil for an explicit null.
var Missing = missing{}

type missing struct{}

// Limits bound the size of a frame. Zero means no limit.
type Limits struct {
	MaxRows  int
	MaxBytes int64
}

// Option configures a [Builder].
type Option func(*Builder)

// WithName sets the frame name.
func WithName(name string) Option { return func(b *Builder) { b.name = name } }

// WithLimits sets the row and byte limits. When a limit is reached the
// builder stops accepting rows, returns [ErrTruncated] and marks the frame
// [StatusTruncated] with a reason.
func WithLimits(l Limits) Option { return func(b *Builder) { b.limits = l } }

// WithCapacity preallocates room for n rows. The capacity is clamped to the
// limits (see [WithLimits]), so it never allocates more than they allow;
// a negative n is treated as 0.
func WithCapacity(n int) Option { return func(b *Builder) { b.capacity = n } }

// Lenient makes the builder accept a null in a non-nullable field: the field
// becomes nullable and the frame gets a [ReasonNullabilityWidened] reason.
// By default the builder is strict and rejects the row with
// [ErrNullNotAllowed].
func Lenient() Option { return func(b *Builder) { b.lenient = true } }

// Builder builds a frame row by row. It is not safe for concurrent use.
// Set Meta to record status, reasons, stats and lineage; the builder adds its
// own reasons (limits, widening) and the row and byte counts.
type Builder struct {
	Meta Meta

	name     string
	limits   Limits
	capacity int
	lenient  bool

	fields     []*Field
	rows       int
	bytes      int64
	truncated  bool
	truncation Reason         // why the builder truncated, kept apart from the public Meta
	widened    map[string]int // field name -> nulls received while declared non-nullable
	built      bool
}

// NewBuilder returns a builder for frames with the given fields.
// Field names must be unique and non-empty, every kind valid, and the frame
// name, field names and field metadata valid UTF-8.
func NewBuilder(defs []FieldDef, opts ...Option) (*Builder, error) {
	b := &Builder{widened: map[string]int{}}
	for _, o := range opts {
		o(b)
	}
	if err := checkSchema(b.name, defs); err != nil {
		return nil, err
	}
	var rowSize int64 // fixed size of one row, payloads excluded
	for _, d := range defs {
		rowSize += cellSize(d.Type.Kind, 0)
	}
	capacity := b.clampCapacity(rowSize)
	for _, d := range defs {
		b.fields = append(b.fields, &Field{
			name:   d.Name,
			typ:    d.Type,
			meta:   d.Meta,
			values: newStorage(d.Type.Kind, capacity),
		})
	}
	return b, nil
}

// checkSchema checks a frame name and field definitions: field names must
// be unique and non-empty, every kind valid, and the frame name, field names
// and field metadata valid UTF-8 (see [validUTF8]).
func checkSchema(name string, defs []FieldDef) error {
	if !validUTF8(name) {
		return fmt.Errorf("%w: frame name is not valid UTF-8", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, d := range defs {
		m := d.Meta
		switch {
		case d.Name == "":
			return fmt.Errorf("%w: empty field name", ErrInvalid)
		case !validUTF8(d.Name):
			return fmt.Errorf("%w: field name %q is not valid UTF-8", ErrInvalid, d.Name)
		case seen[d.Name]:
			return fmt.Errorf("%w: duplicate field name %q", ErrInvalid, d.Name)
		case !d.Type.Kind.Valid():
			return fmt.Errorf("%w: field %q has invalid kind %s", ErrInvalid, d.Name, d.Type.Kind)
		case !validUTF8(m.Unit, string(m.Role), m.Entity, string(m.Classification), m.DisplayName, m.Origin):
			return fmt.Errorf("%w: field %q metadata is not valid UTF-8", ErrInvalid, d.Name)
		}
		seen[d.Name] = true
	}
	return nil
}

// validUTF8 reports whether every string is valid UTF-8. Every string a
// frame holds is checked with it: JSON cannot carry invalid UTF-8, and the
// wire format would replace it with U+FFFD, so two distinct strings could
// decode as one.
func validUTF8(ss ...string) bool {
	for _, s := range ss {
		if !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// clampCapacity returns the requested capacity, limited to the number of
// rows of rowSize bytes that fit in the limits.
func (b *Builder) clampCapacity(rowSize int64) int {
	n := max(b.capacity, 0)
	if b.limits.MaxRows > 0 {
		n = min(n, b.limits.MaxRows)
	}
	if b.limits.MaxBytes > 0 && rowSize > 0 {
		n = int(min(int64(n), b.limits.MaxBytes/rowSize))
	}
	return n
}

// Len returns the number of rows appended so far.
func (b *Builder) Len() int { return b.rows }

// AppendRow appends one row. vals must have one value per field, in field
// order. A value is nil for null, [Missing] for an absent value, or a value
// of the field's Go type (see [Value]); Int64 fields also accept int, and
// Float64 fields accept float32.
//
// A row is appended entirely or not at all. After a limit is reached,
// AppendRow returns [ErrTruncated] for every further row.
func (b *Builder) AppendRow(vals ...any) error {
	if b.built {
		return ErrBuilt
	}
	if b.truncated {
		return ErrTruncated
	}
	if len(vals) != len(b.fields) {
		return fmt.Errorf("%w: row has %d values, frame has %d fields", ErrInvalid, len(vals), len(b.fields))
	}

	if b.limits.MaxRows > 0 && b.rows >= b.limits.MaxRows {
		return b.truncate(ReasonRowCap, fmt.Sprintf("row limit %d reached", b.limits.MaxRows))
	}

	// Check and measure every value before changing anything, so a bad row
	// leaves no trace. Bytes payloads are copied only once the row fits.
	norm := make([]any, len(vals))
	var size int64
	for i, v := range vals {
		f := b.fields[i]
		if f.typ.Kind == JSON && isJSONNull(v) {
			v = nil // the JSON value null is a null, so the wire format stays unambiguous
		}
		if v == nil || v == Missing {
			if !f.typ.Nullable && !b.lenient {
				return fmt.Errorf("%w: field %q", ErrNullNotAllowed, f.name)
			}
			norm[i] = v
			size += cellSize(f.typ.Kind, 0)
			continue
		}
		n, err := normalize(f.typ.Kind, v)
		if err != nil {
			return fmt.Errorf("field %q: %w", f.name, err)
		}
		norm[i] = n
		size += cellSize(f.typ.Kind, payloadLen(n))
	}
	if b.limits.MaxBytes > 0 && b.bytes+size > b.limits.MaxBytes {
		return b.truncate(ReasonByteCap, fmt.Sprintf("byte limit %d reached", b.limits.MaxBytes))
	}

	for i, v := range norm {
		b.appendValue(b.fields[i], v)
	}
	b.rows++
	b.bytes += size
	return nil
}

func (b *Builder) truncate(code, msg string) error {
	b.truncated = true
	b.truncation = Reason{Code: code, Message: msg}
	b.Meta.Status = Worse(b.Meta.Status, StatusTruncated)
	b.Meta.Reasons = append(b.Meta.Reasons, b.truncation)
	return ErrTruncated
}

func (b *Builder) appendValue(f *Field, v any) {
	row := b.rows
	if v == nil || v == Missing {
		if !f.typ.Nullable {
			f.typ.Nullable = true // lenient mode: widen
			b.widened[f.name]++
		} else if _, ok := b.widened[f.name]; ok {
			b.widened[f.name]++
		}
		if f.validity == nil {
			f.validity = allValid(row)
		}
		f.validity.set(row, false)
		f.nulls++
		if v == Missing {
			f.missingRows.set(row, true)
			f.missing++
		}
		f.values = appendZero(f.values)
		return
	}
	if f.validity != nil {
		f.validity.set(row, true)
	}
	switch s := f.values.(type) {
	case []bool:
		f.values = append(s, v.(bool))
	case []int64:
		f.values = append(s, v.(int64))
	case []float64:
		f.values = append(s, v.(float64))
	case []string:
		f.values = append(s, v.(string))
	case []time.Time:
		f.values = append(s, v.(time.Time))
	case []time.Duration:
		f.values = append(s, v.(time.Duration))
	case [][]byte:
		f.values = append(s, slices.Clone(v.([]byte))) // the caller may reuse its buffer
	case []json.RawMessage:
		f.values = append(s, canonicalJSON(v.(pendingJSON).raw, v.(pendingJSON).size)) // a new slice: the caller may reuse its buffer
	}
}

func appendZero(values any) any {
	switch s := values.(type) {
	case []bool:
		return append(s, false)
	case []int64:
		return append(s, 0)
	case []float64:
		return append(s, 0)
	case []string:
		return append(s, "")
	case []time.Time:
		return append(s, time.Time{})
	case []time.Duration:
		return append(s, 0)
	case [][]byte:
		return append(s, nil)
	case []json.RawMessage:
		return append(s, nil)
	}
	panic("frame: unknown storage")
}

// normalize converts v to the Go type of kind k. It does not copy bytes or
// json values: appendValue does, once the row is within the limits. A json
// value becomes a pendingJSON holding the length of its canonical form (see
// [canonicalJSON]), measured without allocating it.
func normalize(k Kind, v any) (any, error) {
	switch k {
	case Bool:
		if x, ok := v.(bool); ok {
			return x, nil
		}
	case Int64:
		switch x := v.(type) {
		case int64:
			return x, nil
		case int:
			return int64(x), nil
		}
	case Float64:
		switch x := v.(type) {
		case float64:
			return x, nil
		case float32:
			return float64(x), nil
		}
	case String:
		if x, ok := v.(string); ok {
			if !validUTF8(x) {
				return nil, fmt.Errorf("%w: string is not valid UTF-8", ErrInvalid)
			}
			return x, nil
		}
	case Time:
		if x, ok := v.(time.Time); ok {
			if !validTime(x) {
				return nil, fmt.Errorf("%w: time outside years 0 to 9999", ErrInvalid)
			}
			return x.Round(0), nil // the monotonic reading cannot be encoded
		}
	case Duration:
		if x, ok := v.(time.Duration); ok {
			return x, nil
		}
	case Bytes:
		if x, ok := v.([]byte); ok {
			return x, nil
		}
	case JSON:
		var raw []byte
		switch x := v.(type) {
		case json.RawMessage:
			raw = x
		case []byte:
			raw = x
		default:
			return nil, fmt.Errorf("%w: got %T, want json.RawMessage", ErrTypeMismatch, v)
		}
		// Like strings, a JSON value must decode to what it says: a lone
		// surrogate escape would become U+FFFD.
		if !json.Valid(raw) || !utf8.Valid(raw) || !pairedSurrogates(raw) {
			return nil, fmt.Errorf("%w: invalid JSON value", ErrInvalid)
		}
		return pendingJSON{raw: raw, size: canonicalLen(raw)}, nil
	}
	return nil, fmt.Errorf("%w: got %T for kind %s", ErrTypeMismatch, v, k)
}

// slotSize is the fixed in-memory size of one value of each kind. Every row
// takes a slot, null or not.
var slotSize = [...]int64{
	Bool:     1,
	Int64:    8,
	Float64:  8,
	String:   16,
	Time:     24,
	Duration: 8,
	Bytes:    24,
	JSON:     24,
}

// cellSize estimates the in-memory size of one cell of kind k in bytes: its
// slot, one byte for validity, and payload bytes of a string, bytes or JSON
// value (0 for null). Builder and Slice both use it, so [Frame.Size] does
// not depend on how a frame was made.
func cellSize(k Kind, payload int) int64 {
	return slotSize[k] + 1 + int64(payload)
}

// payloadLen returns the length of the variable-size part of a normalized
// value.
func payloadLen(v any) int {
	switch x := v.(type) {
	case string:
		return len(x)
	case []byte:
		return len(x)
	case pendingJSON:
		return x.size
	}
	return 0
}

// Build returns the frame. The builder cannot be used afterwards.
func (b *Builder) Build() (*Frame, error) {
	if b.built {
		return nil, ErrBuilt
	}
	b.built = true

	meta := b.Meta.clone()
	// Rows were dropped: the frame is truncated whatever the caller set
	// in the public Meta afterwards.
	if b.truncated {
		meta.Status = Worse(meta.Status, StatusTruncated)
		if !slices.ContainsFunc(meta.Reasons, func(r Reason) bool {
			return r.Code == b.truncation.Code && r.Message == b.truncation.Message
		}) {
			meta.Reasons = append(meta.Reasons, b.truncation)
		}
	}
	for _, f := range b.fields {
		if n := b.widened[f.name]; n > 0 {
			meta.Reasons = append(meta.Reasons, Reason{
				Code:    ReasonNullabilityWidened,
				Message: fmt.Sprintf("field %q is declared non-nullable but received nulls", f.name),
				Count:   n,
			})
		}
	}
	meta.Stats.Rows = b.rows
	meta.Stats.Bytes = b.bytes

	f := &Frame{name: b.name, fields: b.fields, meta: meta}
	b.fields = nil
	if err := f.Validate(); err != nil { // Meta is public and may hold an unknown status
		return nil, err
	}
	return f, nil
}

// isJSONNull reports whether v is the JSON literal null, allowing only the
// whitespace JSON allows around it.
func isJSONNull(v any) bool {
	var raw []byte
	switch x := v.(type) {
	case json.RawMessage:
		raw = x
	case []byte:
		raw = x
	default:
		return false
	}
	return string(bytes.Trim(raw, " \t\n\r")) == "null"
}

// pendingJSON is a checked json value not yet copied into the frame, with
// the length of its canonical form.
type pendingJSON struct {
	raw  []byte
	size int
}

// canonicalLen returns the length of canonicalJSON(raw) for valid JSON raw, without
// allocating: whitespace outside strings is dropped, and <, >, & (one byte)
// and U+2028, U+2029 (three bytes) become six-byte \u escapes.
func canonicalLen(raw []byte) int {
	n := 0
	inString, escaped := false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case !inString:
			switch c {
			case ' ', '\t', '\n', '\r':
				continue
			case '"':
				inString = true
			}
			n++
		case escaped:
			escaped = false
			n++
		case c == '\\':
			escaped = true
			n++
		case c == '"':
			inString = false
			n++
		case c == '<' || c == '>' || c == '&':
			n += 6
		case c == 0xE2 && i+2 < len(raw) && raw[i+1] == 0x80 && (raw[i+2] == 0xA8 || raw[i+2] == 0xA9):
			n += 6
			i += 2
		default:
			n++
		}
	}
	return n
}

// canonicalJSON returns the valid JSON value raw in the one form a frame
// stores: compacted, with <, >, &, U+2028 and U+2029 escaped, which is how
// encoding/json writes a json.RawMessage with HTML escaping on. Every wire
// form of a value (indented or not, escaped or not) has the same canonical
// form, so [Frame.Size] and stats.bytes do not depend on how a frame was
// written. It never changes the JSON value, and canonicalJSON of a
// canonical value returns the same bytes.
//
// size must be canonicalLen(raw). The result is a new slice of exactly that
// length, written in one pass: no temporary buffer the size of raw is
// allocated, however much whitespace raw holds.
func canonicalJSON(raw []byte, size int) json.RawMessage {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, size)
	inString, escaped := false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case !inString:
			switch c {
			case ' ', '\t', '\n', '\r':
				continue
			case '"':
				inString = true
			}
			out = append(out, c)
		case escaped:
			escaped = false
			out = append(out, c)
		case c == '\\':
			escaped = true
			out = append(out, c)
		case c == '"':
			inString = false
			out = append(out, c)
		case c == '<' || c == '>' || c == '&':
			out = append(out, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xF])
		case c == 0xE2 && i+2 < len(raw) && raw[i+1] == 0x80 && (raw[i+2] == 0xA8 || raw[i+2] == 0xA9):
			out = append(out, '\\', 'u', '2', '0', '2', hex[raw[i+2]&0xF])
			i += 2
		default:
			out = append(out, c)
		}
	}
	if len(out) != size {
		panic("frame: canonicalJSON size mismatch") // callers pass canonicalLen(raw)
	}
	return out
}
