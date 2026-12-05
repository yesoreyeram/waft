package frame

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
)

// Stream is a sequence of frame batches with one schema, for results too
// large to hold at once. A paginated source yields one batch per page.
type Stream = iter.Seq2[*Frame, error]

// Concat appends frames into one frame. Schemas are merged by field name in
// order of first appearance:
//
//   - A field is nullable in the result if it is nullable in any input, or
//     missing from any input (its values there are counted as missing).
//   - Int64 and Float64 widen to Float64; any other kind mismatch widens to
//     JSON. Each widening adds a [ReasonTypeWidened] reason.
//   - Field metadata comes from the first input that has the field, except
//     the classification, which is the most sensitive one of any input
//     (see [MoreSensitive]).
//   - Missing values stay missing (see [Field.IsMissing]).
//   - Metadata is merged with [MergeMeta].
func Concat(frames ...*Frame) (*Frame, error) {
	if len(frames) == 0 {
		return nil, fmt.Errorf("%w: nothing to concatenate", ErrInvalid)
	}

	// Merge schemas.
	var defs []FieldDef
	index := map[string]int{}
	present := map[string]int{} // field name -> number of frames that have it
	var reasons []Reason
	for _, fr := range frames {
		for _, fd := range fr.fields {
			present[fd.name]++
			i, ok := index[fd.name]
			if !ok {
				index[fd.name] = len(defs)
				defs = append(defs, FieldDef{Name: fd.name, Type: fd.typ, Meta: fd.meta})
				continue
			}
			d := &defs[i]
			d.Meta.Classification = MoreSensitive(d.Meta.Classification, fd.meta.Classification)
			d.Type.Nullable = d.Type.Nullable || fd.typ.Nullable
			if k := widen(d.Type.Kind, fd.typ.Kind); k != d.Type.Kind {
				reasons = append(reasons, Reason{
					Code:    ReasonTypeWidened,
					Message: fmt.Sprintf("field %q widened from %s to %s across batches", fd.name, d.Type.Kind, k),
				})
				d.Type.Kind = k
			}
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

	b, err := NewBuilder(defs, WithName(frames[0].name))
	if err != nil {
		return nil, err
	}
	row := make([]any, len(defs))
	for _, fr := range frames {
		cols := make([]*Field, len(defs))
		for i, d := range defs {
			cols[i], _ = fr.Field(d.Name)
		}
		for r := range fr.Len() {
			for i, d := range defs {
				row[i], err = convertValue(cols[i], r, d.Type.Kind)
				if err != nil {
					return nil, err
				}
			}
			if err := b.AppendRow(row...); err != nil {
				return nil, err
			}
		}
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
// marked [StatusPartial], together with the error.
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
		if limits.MaxRows > 0 && rows+batch.Len() > limits.MaxRows {
			batch = batch.Slice(0, limits.MaxRows-rows)
			truncated = ReasonRowCap
		}
		if limits.MaxBytes > 0 && bytes+batch.Size() > limits.MaxBytes {
			batch = fitBytes(batch, limits.MaxBytes-bytes)
			truncated = ReasonByteCap
		}
		batches = append(batches, batch)
		rows += batch.Len()
		bytes += batch.Size()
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

// fitBytes returns the longest prefix of f whose size fits in max bytes.
func fitBytes(f *Frame, max int64) *Frame {
	var used int64
	n := 0
	for ; n < f.Len(); n++ {
		used += f.rowSize(n)
		if used > max {
			break
		}
	}
	return f.Slice(0, n)
}

// encodeValue returns v (of kind k) as a JSON value, using the wire format.
func encodeValue(k Kind, v any) (json.RawMessage, error) {
	return marshalValue(k, v)
}
