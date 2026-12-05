package frame

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// Frame is an immutable, column-oriented table with metadata about the
// result it holds. Build one with a [Builder]. A frame is safe for
// concurrent reads.
type Frame struct {
	name   string
	fields []*Field
	meta   Meta
}

// Name returns the frame name.
func (f *Frame) Name() string { return f.name }

// Meta returns a copy of the frame metadata.
func (f *Frame) Meta() Meta { return f.meta.clone() }

// Status returns the frame status.
func (f *Frame) Status() Status { return f.meta.Status }

// Len returns the number of rows.
func (f *Frame) Len() int {
	if len(f.fields) == 0 {
		return f.meta.Stats.Rows
	}
	return f.fields[0].Len()
}

// Fields returns the fields in order. The slice is a copy; the fields are
// shared and immutable.
func (f *Frame) Fields() []*Field { return slices.Clone(f.fields) }

// Field returns the field with the given name.
func (f *Frame) Field(name string) (*Field, bool) {
	for _, fd := range f.fields {
		if fd.name == name {
			return fd, true
		}
	}
	return nil, false
}

// Schema returns the field definitions of the frame.
func (f *Frame) Schema() []FieldDef {
	defs := make([]FieldDef, len(f.fields))
	for i, fd := range f.fields {
		defs[i] = FieldDef{Name: fd.name, Type: fd.typ, Meta: fd.meta}
	}
	return defs
}

// Size returns the estimated in-memory size of the frame in bytes, for
// budgets and limits.
func (f *Frame) Size() int64 { return f.meta.Stats.Bytes }

// WithMeta returns a frame that shares this frame's data and has metadata m.
// Use it to attach lineage or reasons after a frame is built.
func (f *Frame) WithMeta(m Meta) *Frame {
	m = m.clone()
	m.Stats.Rows = f.meta.Stats.Rows
	m.Stats.Bytes = f.meta.Stats.Bytes
	return &Frame{name: f.name, fields: f.fields, meta: m}
}

// Slice returns the rows [start, end) as a new frame with the same schema
// and metadata (row and byte counts updated). It panics if the range is
// invalid.
func (f *Frame) Slice(start, end int) *Frame {
	n := f.Len()
	if start < 0 || end < start || end > n {
		panic(fmt.Sprintf("frame: slice [%d:%d] out of range [0:%d]", start, end, n))
	}
	out := &Frame{name: f.name, meta: f.meta.clone()}
	for _, fd := range f.fields {
		nf := &Field{name: fd.name, typ: fd.typ, meta: fd.meta, values: sliceStorage(fd.values, start, end)}
		if fd.validity != nil {
			for i := start; i < end; i++ {
				valid := fd.validity.get(i)
				if !valid {
					if nf.validity == nil {
						nf.validity = allValid(i - start)
					}
					nf.nulls++
				}
				if nf.validity != nil {
					nf.validity.set(i-start, valid)
				}
				if fd.missingRows.has(i) {
					nf.missingRows.set(i-start, true)
					nf.missing++
				}
			}
		}
		out.fields = append(out.fields, nf)
	}
	var bytes int64
	if len(out.fields) > 0 { // without fields rows take no space: do not visit them
		for r := range end - start {
			bytes += out.rowSize(r)
		}
	}
	out.meta.Stats.Rows = end - start
	out.meta.Stats.Bytes = bytes
	return out
}

// rowSize estimates the in-memory size of row r in bytes, as the builder
// counts it.
func (f *Frame) rowSize(r int) int64 {
	var n int64
	for _, fd := range f.fields {
		n += fd.cellSize(r)
	}
	return n
}

// sliceStorage copies values[start:end], so slices never alias each other.
func sliceStorage(values any, start, end int) any {
	switch v := values.(type) {
	case []bool:
		return slices.Clone(v[start:end])
	case []int64:
		return slices.Clone(v[start:end])
	case []float64:
		return slices.Clone(v[start:end])
	case []string:
		return slices.Clone(v[start:end])
	case []time.Time:
		return slices.Clone(v[start:end])
	case []time.Duration:
		return slices.Clone(v[start:end])
	case [][]byte:
		return slices.Clone(v[start:end])
	case []json.RawMessage:
		return slices.Clone(v[start:end])
	}
	panic("frame: unknown storage")
}

// Validate checks the frame rules: unique, non-empty field names, valid
// kinds, equal field lengths, no nulls in non-nullable fields, a valid
// status, valid UTF-8 in every string (frame name, field names, field
// metadata and metadata) and metadata times that the wire format can encode
// (see [Frame.MarshalJSON]). Cells are checked as they are appended. Frames
// from a [Builder] are always valid, but [Frame.WithMeta] does not check its
// argument: call Validate on frames received across a trust boundary.
func (f *Frame) Validate() error {
	if err := checkSchema(f.name, f.Schema()); err != nil {
		return err
	}
	n := -1
	for _, fd := range f.fields {
		if n == -1 {
			n = fd.Len()
		} else if fd.Len() != n {
			return fmt.Errorf("%w: field %q has %d values, want %d", ErrInvalid, fd.name, fd.Len(), n)
		}
		if !fd.typ.Nullable && fd.nulls > 0 {
			return fmt.Errorf("%w: non-nullable field %q holds %d nulls", ErrInvalid, fd.name, fd.nulls)
		}
		if fd.missing > fd.nulls {
			return fmt.Errorf("%w: field %q counts more missing values than nulls", ErrInvalid, fd.name)
		}
	}
	return f.meta.check()
}

// LogValue implements slog.LogValuer. It logs a summary and never the values.
// It has a value receiver, like [Frame.MarshalJSON], so a Frame value is
// summarised too rather than encoded with its cells.
func (f Frame) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("name", f.name),
		slog.Int("rows", f.Len()),
		slog.Int("fields", len(f.fields)),
		slog.String("status", f.meta.Status.String()),
	}
	if len(f.meta.Reasons) > 0 {
		codes := make([]string, len(f.meta.Reasons))
		for i, r := range f.meta.Reasons {
			codes[i] = r.Code
		}
		attrs = append(attrs, slog.Any("reasons", codes))
	}
	return slog.GroupValue(attrs...)
}
