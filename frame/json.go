package frame

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
//   - json as the raw JSON value
//
// The rows of each field that hold [Missing] are listed in "missing".
// Metadata times are encoded like time values. MarshalJSON validates the
// frame first (see [Frame.Validate]), so it never writes what
// [Frame.UnmarshalJSON] would decode differently.
func (f *Frame) MarshalJSON() ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	w := wireFrame{FrameVersion: FrameVersion, Name: f.name, Fields: make([]wireField, len(f.fields)), Meta: f.meta.wire()}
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
		var buf bytes.Buffer
		if err := json.Compact(&buf, v.(json.RawMessage)); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return json.Marshal(v)
}

// UnmarshalJSON decodes a frame from the wire format and validates it.
// Input that is not valid UTF-8, data after the frame and unknown frame
// versions are rejected.
func (f *Frame) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		// encoding/json would silently replace it with U+FFFD.
		return fmt.Errorf("%w: input is not valid UTF-8", ErrInvalid)
	}
	var w wireFrame
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return decodeError(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		// json.Unmarshal checks this itself, but direct calls do not.
		return fmt.Errorf("%w: data after the frame", ErrInvalid)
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
	for _, wf := range w.Fields {
		if rows == -1 {
			rows = len(wf.Values)
		} else if len(wf.Values) != rows {
			return fmt.Errorf("%w: field %q has %d values, want %d", ErrInvalid, wf.Name, len(wf.Values), rows)
		}
		for i, m := range wf.Missing {
			if m < 0 || m >= len(wf.Values) || (i > 0 && m <= wf.Missing[i-1]) {
				return fmt.Errorf("%w: field %q has missing rows out of order or range", ErrInvalid, wf.Name)
			}
		}
	}

	row := make([]any, len(defs))
	next := make([]int, len(defs)) // per field, the next entry of Missing
	for r := range max(rows, 0) {
		for i, wf := range w.Fields {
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
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return fmt.Errorf("%w: unknown field", ErrInvalid)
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
		return json.RawMessage(raw), nil
	}
	return nil, fmt.Errorf("invalid kind %s", k)
}
