package frame

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"
)

// Stream is a sequence of frame batches with one schema, for results too
// large to hold at once. A paginated source yields one batch per page. Every
// batch has the same field names, in the same order, with the same kinds;
// nullability may differ. [Collect] enforces this.
type Stream = iter.Seq2[*Frame, error]

// Concat appends frames into one frame. Schemas are merged by field name in
// order of first appearance:
//
//   - A field is nullable in the result if it is nullable in any input, or
//     missing from any input (its values there are counted as missing).
//   - Int64 and Float64 widen to Float64; any other kind mismatch widens to
//     JSON. Each field whose kind differs between inputs adds one
//     [ReasonTypeWidened] reason, whatever the order of the inputs.
//   - Field metadata comes from the first input that has the field, except
//     the classification, which is the most sensitive one of any input
//     (see [MoreSensitive]).
//   - Missing values stay missing (see [Field.IsMissing]).
//   - Metadata is merged with [MergeMeta].
//
// Concat copies every row: frames without fields contribute their rows as
// nulls of the merged fields. A total row count that overflows int, or
// whose cells could not be sized in an int64, is [ErrInvalid] before
// anything is copied. Concat applies no limits; use [Collect] to bound the
// result.
func Concat(frames ...*Frame) (*Frame, error) {
	if len(frames) == 0 {
		return nil, fmt.Errorf("%w: nothing to concatenate", ErrInvalid)
	}

	// Merge schemas.
	var defs []FieldDef
	index := map[string]int{}
	present := map[string]int{} // field name -> number of frames that have it
	var mixed []bool            // per output field: inputs disagree on the kind
	var reasons []Reason
	for _, fr := range frames {
		for _, fd := range fr.fields {
			present[fd.name]++
			i, ok := index[fd.name]
			if !ok {
				index[fd.name] = len(defs)
				defs = append(defs, FieldDef{Name: fd.name, Type: fd.typ, Meta: fd.meta})
				mixed = append(mixed, false)
				continue
			}
			d := &defs[i]
			d.Meta.Classification = MoreSensitive(d.Meta.Classification, fd.meta.Classification)
			d.Type.Nullable = d.Type.Nullable || fd.typ.Nullable
			if fd.typ.Kind != d.Type.Kind {
				// Widening is monotonic, so any disagreement means some input
				// is converted, whichever order the batches come in.
				mixed[i] = true
				d.Type.Kind = widen(d.Type.Kind, fd.typ.Kind)
			}
		}
	}
	for i := range defs {
		if mixed[i] {
			reasons = append(reasons, Reason{
				Code:    ReasonTypeWidened,
				Message: fmt.Sprintf("field %q has different kinds across batches and was widened to %s", defs[i].Name, defs[i].Type.Kind),
			})
		}
	}
	for i := range defs {
		if present[defs[i].Name] < len(frames) {
			defs[i].Type.Nullable = true
			reasons = append(reasons, Reason{
				Code:    ReasonFieldMissingInBatch,
				Message: fmt.Sprintf("field %q is missing from %d of %d batches", defs[i].Name, len(frames)-present[defs[i].Name], len(frames)),
			})
		}
	}

	// Check the totals before copying anything, whatever the schema: a
	// frame without fields can claim any row count, and with fields every
	// one of its rows becomes cells.
	total := 0
	for _, fr := range frames {
		if fr.Len() > math.MaxInt-total {
			return nil, fmt.Errorf("%w: total row count overflows", ErrInvalid)
		}
		total += fr.Len()
	}
	var rowSize int64
	for _, d := range defs {
		rowSize += cellSize(d.Type.Kind, 0)
	}
	if rowSize > 0 && int64(total) > math.MaxInt64/rowSize {
		return nil, fmt.Errorf("%w: %d rows of %d fields are too large to concatenate", ErrInvalid, total, len(defs))
	}

	b, err := NewBuilder(defs, WithName(frames[0].name))
	if err != nil {
		return nil, err
	}
	if len(defs) == 0 {
		b.rows = total // without fields there are no cells to copy
	} else if err := appendFrames(b, frames, defs, index); err != nil {
		return nil, err
	}
	out, err := b.Build()
	if err != nil {
		return nil, err
	}

	metas := make([]Meta, len(frames))
	for i, fr := range frames {
		metas[i] = fr.meta
	}
	m := MergeMeta(metas...)
	m.Reasons = append(m.Reasons, reasons...)
	return out.WithMeta(m), nil
}

// appendFrames appends the rows of frames to b, converting each value to the
// merged schema defs. index maps a field name to its position in defs.
func appendFrames(b *Builder, frames []*Frame, defs []FieldDef, index map[string]int) error {
	row := make([]any, len(defs))
	cols := make([]*Field, len(defs)) // per output field, the input field (nil when absent)
	for _, fr := range frames {
		if fr.Len() == 0 {
			continue // nothing to copy: do not touch the merged schema
		}
		for _, fd := range fr.fields {
			cols[index[fd.name]] = fd
		}
		for r := range fr.Len() {
			for i, d := range defs {
				v, err := convertValue(cols[i], r, d.Type.Kind)
				if err != nil {
					return err
				}
				row[i] = v
			}
			if err := b.AppendRow(row...); err != nil {
				return err
			}
		}
		// Unset only what this frame set, so a frame costs its own fields,
		// not the whole merged schema.
		for _, fd := range fr.fields {
			cols[index[fd.name]] = nil
		}
	}
	return nil
}

// widen returns the kind that can hold values of both a and b.
func widen(a, b Kind) Kind {
	switch {
	case a == b:
		return a
	case (a == Int64 && b == Float64) || (a == Float64 && b == Int64):
		return Float64
	default:
		return JSON
	}
}

// convertValue reads row r of field f (nil when the field is absent) as a
// value of kind to.
func convertValue(f *Field, r int, to Kind) (any, error) {
	if f == nil || f.IsMissing(r) {
		return Missing, nil
	}
	v := f.Value(r)
	if v == nil || f.typ.Kind == to {
		return v, nil
	}
	switch to {
	case Float64:
		if x, ok := v.(int64); ok {
			return float64(x), nil
		}
	case JSON:
		return encodeValue(f.typ.Kind, v)
	}
	return nil, fmt.Errorf("%w: cannot convert %s to %s", ErrTypeMismatch, f.typ.Kind, to)
}

// Collect reads a stream into one frame, applying limits. When a limit is
// reached it stops reading and returns a frame marked [StatusTruncated].
// When the stream yields an error, Collect returns the rows read so far
// marked [StatusPartial], together with the error. A batch whose schema
// differs from the first batch's (see [Stream]) stops the stream the same
// way, with [ErrSchemaMismatch], so the limits always apply to the schema of
// the result.
//
// Every batch is kept until the end, so besides its cells each batch counts
// a fixed overhead plus the size of its name, schema (field names and
// metadata) and metadata (reasons, lineage and shape, with every string)
// toward MaxBytes. With MaxBytes set, a stream of empty batches therefore
// stops too; with only MaxRows set, only rows are bounded. If the first
// batch alone is over MaxBytes, the result keeps that batch's name and
// schema, without rows, reasons, lineage or shape, or, when the name and
// schema are over MaxBytes too, no fields at all. A rejected batch is never
// copied. The overhead is not part of the result's [Frame.Size].
func Collect(s Stream, limits Limits) (*Frame, error) {
	var batches []*Frame
	var rows int
	var bytes int64
	var streamErr error
	truncated := ""

	for batch, err := range s {
		if err != nil {
			streamErr = err
			break
		}
		if len(batches) > 0 && !sameShape(batches[0], batch) {
			streamErr = fmt.Errorf("%w: batch %d", ErrSchemaMismatch, len(batches))
			break
		}
		// Find how many rows fit both limits, then slice once. Compare with
		// the remaining budget: adding to it could overflow.
		n := batch.Len()
		if limits.MaxRows > 0 && n > limits.MaxRows-rows {
			n = limits.MaxRows - rows
			truncated = ReasonRowCap
		}
		overhead := batch.overhead()
		if limits.MaxBytes > 0 && overhead > limits.MaxBytes-bytes {
			truncated = ReasonByteCap
			if len(batches) == 0 {
				batches = append(batches, schemaOnly(batch, limits.MaxBytes))
			}
			break
		}
		if limits.MaxBytes > 0 && batch.Size() > limits.MaxBytes-bytes-overhead {
			if fit := fitRows(batch, n, limits.MaxBytes-bytes-overhead); fit < n {
				n = fit
				truncated = ReasonByteCap
			}
		}
		if n < batch.Len() {
			batch = batch.Slice(0, n)
		}
		batches = append(batches, batch)
		rows += batch.Len()
		bytes += batch.Size() + overhead
		if truncated != "" {
			break
		}
	}

	if len(batches) == 0 {
		b, _ := NewBuilder(nil)
		empty, _ := b.Build()
		batches = append(batches, empty)
	}
	out, err := Concat(batches...)
	if err != nil {
		return nil, errors.Join(err, streamErr)
	}
	m := out.Meta()
	if truncated != "" {
		m.Status = Worse(m.Status, StatusTruncated)
		m.Reasons = append(m.Reasons, Reason{Code: truncated, Message: "limit reached while collecting the stream"})
	}
	if streamErr != nil {
		m.Status = Worse(m.Status, StatusPartial)
		m.Reasons = append(m.Reasons, Reason{Code: ReasonStreamError, Message: "the stream stopped with an error; rows read so far are kept"})
	}
	return out.WithMeta(m), streamErr
}

// schemaOnly returns f without rows or variable-length metadata (reasons,
// lineage, shape): what [Collect] keeps of a first batch whose overhead is
// over the byte budget max. If even the name and schema are over max, it
// keeps neither. The metadata is stripped before anything is copied, so the
// rejected parts are never allocated again.
func schemaOnly(f *Frame, max int64) *Frame {
	m := f.meta
	m.Reasons, m.Lineage, m.Shape = nil, nil, ""
	out := &Frame{name: f.name, fields: f.fields, meta: m}
	if out.overhead() > max {
		out = &Frame{meta: m}
	}
	return out.Slice(0, 0)
}

// sameShape reports whether a and b have the same field names, in the same
// order, with the same kinds, so concatenating them adds or widens nothing.
func sameShape(a, b *Frame) bool {
	return slices.EqualFunc(a.fields, b.fields, func(x, y *Field) bool {
		return x.name == y.name && x.typ.Kind == y.typ.Kind
	})
}

// fitRows returns how many of the first n rows of f fit in max bytes. It
// measures the rows in place, without copying them.
func fitRows(f *Frame, n int, max int64) int {
	var used int64
	for r := range n {
		used += f.rowSize(r)
		if used > max {
			return r
		}
	}
	return n
}

// encodeValue returns v (of kind k) as a JSON value, using the wire format.
func encodeValue(k Kind, v any) (json.RawMessage, error) {
	return marshalValue(k, v)
}
