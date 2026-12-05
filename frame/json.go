package frame

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// FrameVersion is the version of the JSON wire format written by
// [Frame.MarshalJSON].
const FrameVersion = 1

// wireFrame is the JSON wire format, version 1. It is specified in
// spec/frame; change both together.
type wireFrame struct {
	FrameVersion int         `json:"frameVersion"`
	Name         string      `json:"name,omitempty"`
	Fields       []wireField `json:"fields"`
	Meta         Meta        `json:"meta"`
}

type wireField struct {
	Name     string            `json:"name"`
	Type     string            `json:"type"`
	Nullable bool              `json:"nullable,omitempty"`
	Meta     *FieldMeta        `json:"meta,omitempty"`
	Missing  []int             `json:"missing,omitempty"` // rows whose null was absent in the source, ascending
	Values   []json.RawMessage `json:"values"`
}

// MarshalJSON encodes the frame in the versioned wire format. Values are
// stored per field:
//
//   - null as JSON null
//   - bool, string as JSON booleans and strings
//   - int64 as a JSON number (JavaScript readers lose precision above 2^53)
//   - float64 as a JSON number, with NaN, +Inf and -Inf as the strings
//     "NaN", "+Inf" and "-Inf"
//   - time as an RFC 3339 string with nanoseconds, in UTC when its zone
//     offset is not a whole number of minutes within ±24 hours (see [wireTime])
//   - duration as an integer number of nanoseconds
//   - bytes as a standard base64 string
//   - json as the raw JSON value, as the frame stores it: compacted, with
//     <, >, &, U+2028 and U+2029 escaped (see [Builder.AppendRow])
//
// The rows of each field that hold [Missing] are listed in "missing".
// Metadata times are encoded like time values. MarshalJSON validates the
// frame first (see [Frame.Validate]), so it never writes what
// [Frame.UnmarshalJSON] would decode differently.
//
// MarshalJSON has a value receiver, so a Frame value, or one held in a
// slice, map or struct, encodes like a *Frame instead of as {}. Indenting
// the output (json.MarshalIndent, Encoder.SetIndent) or turning HTML
// escaping off (Encoder.SetEscapeHTML) changes how json cells are written
// but not what they decode to: decoding stores them in canonical form.
func (f Frame) MarshalJSON() ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	w := wireFrame{FrameVersion: FrameVersion, Name: f.name, Fields: make([]wireField, len(f.fields)), Meta: f.meta.wire()}
	w.Meta.Stats.Bytes = 0 // the size of the frame the wire decodes to, summed below
	// Cells decode to the bytes stored here (json cells are canonical), so
	// that size is the sum of the stored cells.
	for i, fd := range f.fields {
		wf := wireField{Name: fd.name, Type: fd.typ.Kind.String(), Nullable: fd.typ.Nullable}
		if fd.meta != (FieldMeta{}) {
			m := fd.meta
			wf.Meta = &m
		}
		wf.Values = make([]json.RawMessage, fd.Len())
		for r := range fd.Len() {
			if fd.IsMissing(r) {
				wf.Missing = append(wf.Missing, r)
			}
			raw, err := marshalValue(fd.typ.Kind, fd.Value(r))
			if err != nil {
				return nil, fmt.Errorf("field %q row %d: %w", fd.name, r, err)
			}
			wf.Values[r] = raw
			w.Meta.Stats.Bytes += fd.cellSize(r)
		}
		w.Fields[i] = wf
	}
	return json.Marshal(w)
}

var jsonNull = json.RawMessage("null")

// wireTime returns t as the wire format writes it. RFC 3339 offsets have
// whole minutes and fewer than 24 hours, so a time with another offset is
// written in UTC; the monotonic reading is dropped. The instant is kept.
func wireTime(t time.Time) time.Time {
	t = t.Round(0)
	if _, off := t.Zone(); off%60 != 0 || off <= -24*3600 || off >= 24*3600 {
		t = t.UTC()
	}
	return t
}

// validTime reports whether the wire format can encode t: RFC 3339 needs a
// four-digit year.
func validTime(t time.Time) bool {
	y := wireTime(t).Year()
	return y >= 0 && y <= 9999
}

func marshalValue(k Kind, v any) (json.RawMessage, error) {
	if v == nil {
		return jsonNull, nil
	}
	switch k {
	case Float64:
		x := v.(float64)
		switch {
		case math.IsNaN(x):
			return json.RawMessage(`"NaN"`), nil
		case math.IsInf(x, 1):
			return json.RawMessage(`"+Inf"`), nil
		case math.IsInf(x, -1):
			return json.RawMessage(`"-Inf"`), nil
		}
	case Time:
		return wireTime(v.(time.Time)).MarshalJSON() // RFC 3339 with nanoseconds
	case Duration:
		return json.RawMessage(strconv.FormatInt(int64(v.(time.Duration)), 10)), nil
	case Bytes:
		return json.Marshal(base64.StdEncoding.EncodeToString(v.([]byte)))
	case JSON:
		// Stored in canonical form, which is how encoding/json writes it.
		return v.(json.RawMessage), nil
	}
	return json.Marshal(v)
}

// UnmarshalJSON decodes a frame from the wire format and validates it.
// Decoding is strict (see [checkWire]): input that is not valid UTF-8,
// unpaired surrogate escapes, duplicate, unknown or wrongly cased keys,
// missing required members, null outside cells, data after the frame and
// unknown frame versions are rejected.
func (f *Frame) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		// encoding/json would silently replace it with U+FFFD.
		return fmt.Errorf("%w: input is not valid UTF-8", ErrInvalid)
	}
	if err := checkWire(data); err != nil {
		return err
	}
	var w wireFrame
	if err := json.Unmarshal(data, &w); err != nil {
		return decodeError(err)
	}
	if w.FrameVersion != FrameVersion {
		return fmt.Errorf("%w: unsupported frameVersion", ErrInvalid) // never quote input
	}

	defs := make([]FieldDef, len(w.Fields))
	for i, wf := range w.Fields {
		k, err := ParseKind(wf.Type)
		if err != nil {
			return fmt.Errorf("%w: field %q: unknown type", ErrInvalid, wf.Name)
		}
		defs[i] = FieldDef{Name: wf.Name, Type: Type{Kind: k, Nullable: wf.Nullable}}
		if wf.Meta != nil {
			defs[i].Meta = *wf.Meta
		}
	}
	b, err := NewBuilder(defs, WithName(w.Name))
	if err != nil {
		return err
	}
	rows := -1
	for i := range w.Fields {
		wf := &w.Fields[i]
		if rows == -1 {
			rows = len(wf.Values)
		} else if len(wf.Values) != rows {
			return fmt.Errorf("%w: field %q has %d values, want %d", ErrInvalid, wf.Name, len(wf.Values), rows)
		}
		for j, m := range wf.Missing {
			if m < 0 || m >= len(wf.Values) || (j > 0 && m <= wf.Missing[j-1]) {
				return fmt.Errorf("%w: field %q has missing rows out of order or range", ErrInvalid, wf.Name)
			}
		}
	}

	row := make([]any, len(defs))
	next := make([]int, len(defs)) // per field, the next entry of Missing
	for r := range max(rows, 0) {
		for i := range w.Fields {
			wf := &w.Fields[i] // a pointer: this runs per cell
			// The error names the field, row and kind, never the value: cells
			// may hold secrets or personal data.
			v, err := unmarshalValue(defs[i].Type.Kind, wf.Values[r])
			if err != nil {
				return fmt.Errorf("%w: field %q row %d: invalid %s value", ErrInvalid, wf.Name, r, defs[i].Type.Kind)
			}
			if next[i] < len(wf.Missing) && wf.Missing[next[i]] == r {
				if v != nil {
					return fmt.Errorf("%w: field %q row %d is listed as missing but is not null", ErrInvalid, wf.Name, r)
				}
				v = Missing
				next[i]++
			}
			row[i] = v
		}
		if err := b.AppendRow(row...); err != nil {
			return err
		}
	}
	out, err := b.Build()
	if err != nil {
		return err
	}
	if len(w.Fields) == 0 {
		// Without fields, the row count lives only in the metadata.
		if w.Meta.Stats.Rows < 0 {
			return fmt.Errorf("%w: negative row count", ErrInvalid)
		}
		out.meta.Stats.Rows = w.Meta.Stats.Rows
	}
	// The library derives rows and bytes itself: wire values that disagree
	// are rejected, never silently replaced.
	if w.Meta.Stats.Rows != out.meta.Stats.Rows {
		return fmt.Errorf("%w: meta.stats.rows does not match the field lengths", ErrInvalid)
	}
	if w.Meta.Stats.Bytes != out.meta.Stats.Bytes {
		return fmt.Errorf("%w: meta.stats.bytes does not match the size of the cells", ErrInvalid)
	}
	out = out.WithMeta(w.Meta)
	if err := out.Validate(); err != nil {
		return err
	}
	*f = *out
	return nil
}

// decodeError describes a failure to decode the wire format without quoting
// the input, which may hold secrets: encoding/json, time.Parse and
// [Status.UnmarshalText] errors can include the offending value or key.
func decodeError(err error) error {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	var badTime *time.ParseError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("%w: malformed JSON at offset %d", ErrInvalid, syntax.Offset)
	case errors.As(err, &typ):
		return fmt.Errorf("%w: %s: wrong JSON type or out of range", ErrInvalid, typ.Field)
	case errors.As(err, &badTime):
		return fmt.Errorf("%w: meta: invalid time (asOf or fetchedAt)", ErrInvalid)
	case errors.Is(err, errUnknownStatus):
		return fmt.Errorf("%w: meta.status: unknown status", ErrInvalid)
	}
	return fmt.Errorf("%w: malformed frame JSON", ErrInvalid)
}

func unmarshalValue(k Kind, raw json.RawMessage) (any, error) {
	if bytes.Equal(bytes.TrimSpace(raw), jsonNull) {
		return nil, nil
	}
	switch k {
	case Bool:
		var v bool
		err := json.Unmarshal(raw, &v)
		return v, err
	case Int64:
		var v int64
		err := json.Unmarshal(raw, &v)
		return v, err
	case Float64:
		var s string
		if json.Unmarshal(raw, &s) == nil {
			switch s {
			case "NaN":
				return math.NaN(), nil
			case "+Inf":
				return math.Inf(1), nil
			case "-Inf":
				return math.Inf(-1), nil
			}
			return nil, ErrInvalid
		}
		var v float64
		err := json.Unmarshal(raw, &v)
		return v, err
	case String:
		var v string
		err := json.Unmarshal(raw, &v)
		return v, err
	case Time:
		var v time.Time
		err := v.UnmarshalJSON(raw)
		return v, err
	case Duration:
		var v int64
		err := json.Unmarshal(raw, &v)
		return time.Duration(v), err
	case Bytes:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(s)
	case JSON:
		return json.RawMessage(raw), nil // AppendRow stores it in canonical form
	}
	return nil, fmt.Errorf("invalid kind %s", k)
}

var (
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// checkWire applies the strictness rules of the wire format that
// encoding/json does not, before data is decoded:
//
//   - every object of the wire format has unique keys, each the exact name
//     of a member (encoding/json would match any case and keep the last
//     duplicate);
//   - every member without omitempty or omitzero is present: these are the
//     members [Frame.MarshalJSON] always writes;
//   - null appears only as a cell value or inside a json cell;
//   - nothing follows the frame;
//   - every \u escape of a UTF-16 surrogate is part of a pair (encoding/json
//     would replace a lone one with U+FFFD).
//
// The members come from the wire types by reflection, so the rules follow
// them. Errors name the path, never a key or value of the input.
func checkWire(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // numbers are checked when decoded, not here
	if err := checkValue(dec, reflect.TypeFor[wireFrame](), "frame"); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: data after the frame", ErrInvalid)
	}
	if !pairedSurrogates(data) {
		return fmt.Errorf("%w: a string holds an unpaired UTF-16 surrogate escape", ErrInvalid)
	}
	return nil
}

// checkValue reads the next JSON value from dec and checks it against the
// wire type t (see [checkWire]). path names the value in errors.
func checkValue(dec *json.Decoder, t reflect.Type, path string) error {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawMessageType { // a cell: any JSON value, null included
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return decodeError(err)
		}
		return nil
	}
	tok, err := dec.Token()
	if err != nil {
		return decodeError(err)
	}
	if tok == nil {
		return fmt.Errorf("%w: %s is null", ErrInvalid, path)
	}
	delim, isDelim := tok.(json.Delim)
	switch {
	case reflect.PointerTo(t).Implements(jsonUnmarshalerType) || reflect.PointerTo(t).Implements(textUnmarshalerType) ||
		(t.Kind() != reflect.Struct && t.Kind() != reflect.Slice):
		if isDelim {
			return fmt.Errorf("%w: %s: wrong JSON type", ErrInvalid, path)
		}
		return nil
	case t.Kind() == reflect.Slice:
		if delim != '[' {
			return fmt.Errorf("%w: %s: wrong JSON type", ErrInvalid, path)
		}
		for i := 0; dec.More(); i++ {
			if err := checkValue(dec, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	default:
		if delim != '{' {
			return fmt.Errorf("%w: %s: wrong JSON type", ErrInvalid, path)
		}
		members := wireMembers(t)
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return decodeError(err)
			}
			key, _ := tok.(string)
			m, ok := members[key]
			if !ok {
				return fmt.Errorf("%w: %s: unknown field (keys are case-sensitive)", ErrInvalid, path)
			}
			if seen[key] {
				return fmt.Errorf("%w: %s.%s: duplicate key", ErrInvalid, path, key)
			}
			seen[key] = true
			if err := checkValue(dec, m.typ, path+"."+key); err != nil {
				return err
			}
		}
		for key, m := range members {
			if m.required && !seen[key] {
				return fmt.Errorf("%w: %s.%s is required", ErrInvalid, path, key)
			}
		}
	}
	if _, err := dec.Token(); err != nil { // the closing ] or }
		return decodeError(err)
	}
	return nil
}

type wireMember struct {
	typ      reflect.Type
	required bool
}

// wireMembers returns the JSON members of the struct type t by name.
func wireMembers(t reflect.Type) map[string]wireMember {
	out := map[string]wireMember{}
	for f := range t.Fields() {
		tag := f.Tag.Get("json")
		if !f.IsExported() || tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		optional := strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")
		out[name] = wireMember{typ: f.Type, required: !optional}
	}
	return out
}

// pairedSurrogates reports whether every \u escape of a UTF-16 surrogate in
// the valid JSON data is a high surrogate directly followed by a low one.
// Outside strings valid JSON has no backslash, so every backslash starts an
// escape.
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
