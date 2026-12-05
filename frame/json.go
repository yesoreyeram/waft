package frame

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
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
	Name         string            `json:"name"`
	Type         string            `json:"type"`
	Nullable     bool              `json:"nullable,omitempty"`
	Meta         *FieldMeta        `json:"meta,omitempty"`
	MissingCount int               `json:"missingCount,omitempty"`
	Values       []json.RawMessage `json:"values"`
}

// MarshalJSON encodes the frame in the versioned wire format. Values are
// stored per field:
//
//   - null as JSON null
//   - bool, string as JSON booleans and strings
//   - int64 as a JSON number (JavaScript readers lose precision above 2^53)
//   - float64 as a JSON number, with NaN, +Inf and -Inf as the strings
//     "NaN", "+Inf" and "-Inf"
//   - time as an RFC 3339 string with nanoseconds
//   - duration as an integer number of nanoseconds
//   - bytes as a standard base64 string
//   - json as the raw JSON value
func (f *Frame) MarshalJSON() ([]byte, error) {
	w := wireFrame{FrameVersion: FrameVersion, Name: f.name, Fields: make([]wireField, len(f.fields)), Meta: f.meta}
	for i, fd := range f.fields {
		wf := wireField{Name: fd.name, Type: fd.typ.Kind.String(), Nullable: fd.typ.Nullable, MissingCount: fd.missing}
		if fd.meta != (FieldMeta{}) {
			m := fd.meta
			wf.Meta = &m
		}
		wf.Values = make([]json.RawMessage, fd.Len())
		for r := range fd.Len() {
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
		return json.Marshal(v.(time.Time).Format(time.RFC3339Nano))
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
// Unknown frame versions are rejected.
func (f *Frame) UnmarshalJSON(data []byte) error {
	var w wireFrame
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if w.FrameVersion != FrameVersion {
		return fmt.Errorf("%w: unsupported frameVersion %d", ErrInvalid, w.FrameVersion)
	}

	defs := make([]FieldDef, len(w.Fields))
	for i, wf := range w.Fields {
		k, err := ParseKind(wf.Type)
		if err != nil {
			return err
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
		if wf.MissingCount < 0 {
			return fmt.Errorf("%w: field %q has a negative missingCount", ErrInvalid, wf.Name)
		}
	}

	row := make([]any, len(defs))
	for r := range max(rows, 0) {
		for i, wf := range w.Fields {
			v, err := unmarshalValue(defs[i].Type.Kind, wf.Values[r])
			if err != nil {
				return fmt.Errorf("%w: field %q row %d: %v", ErrInvalid, wf.Name, r, err)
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
	for i, wf := range w.Fields {
		if wf.MissingCount > out.fields[i].nulls {
			return fmt.Errorf("%w: field %q has missingCount above its null count", ErrInvalid, wf.Name)
		}
		out.fields[i].missing = wf.MissingCount
	}
	if err := out.Validate(); err != nil {
		return err
	}
	*f = *out.WithMeta(w.Meta)
	return nil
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
			return nil, fmt.Errorf("invalid float %q", s)
		}
		var v float64
		err := json.Unmarshal(raw, &v)
		return v, err
	case String:
		var v string
		err := json.Unmarshal(raw, &v)
		return v, err
	case Time:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return time.Parse(time.RFC3339Nano, s)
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
