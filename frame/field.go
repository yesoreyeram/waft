package frame

import (
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"time"
)

// FieldDef declares a field when building a frame.
type FieldDef struct {
	Name string
	Type Type
	Meta FieldMeta
}

// Field is one column of a frame. It is immutable: read it with [At], [All],
// [Values] or [Field.Value].
type Field struct {
	name     string
	typ      Type
	meta     FieldMeta
	values   any    // []bool, []int64, []float64, []string, []time.Time, []time.Duration, [][]byte or []json.RawMessage
	validity bitmap // nil means every value is valid
	nulls    int

	// missingRows marks the null rows that were absent in the source. It
	// is nil until the first missing value and may be shorter than the
	// field: rows past its end are not missing.
	missingRows bitmap
	missing     int
}

// Name returns the field name.
func (f *Field) Name() string { return f.name }

// Type returns the field type.
func (f *Field) Type() Type { return f.typ }

// Meta returns the field metadata.
func (f *Field) Meta() FieldMeta { return f.meta }

// Len returns the number of values in the field.
func (f *Field) Len() int { return lenOf(f.values) }

// NullCount returns the number of null values. When it is 0, no value needs
// a null check.
func (f *Field) NullCount() int { return f.nulls }

// MissingCount returns how many of the nulls were absent in the source
// rather than explicitly null.
func (f *Field) MissingCount() int { return f.missing }

// IsNull reports whether the value at row i is null.
func (f *Field) IsNull(i int) bool {
	if i < 0 || i >= f.Len() {
		panic(fmt.Sprintf("frame: row %d out of range [0,%d) in field %q", i, f.Len(), f.name))
	}
	return f.validity != nil && !f.validity.get(i)
}

// IsMissing reports whether the value at row i was absent in the source
// ([Missing]). A missing value is always null.
func (f *Field) IsMissing(i int) bool {
	return f.IsNull(i) && f.missingRows.has(i)
}

// Value returns the value at row i as an any, or nil when it is null.
// Prefer the typed accessors [At] and [All] in hot paths.
func (f *Field) Value(i int) any {
	if f.IsNull(i) {
		return nil
	}
	switch v := f.values.(type) {
	case []bool:
		return v[i]
	case []int64:
		return v[i]
	case []float64:
		return v[i]
	case []string:
		return v[i]
	case []time.Time:
		return v[i]
	case []time.Duration:
		return v[i]
	case [][]byte:
		return slices.Clone(v[i])
	case []json.RawMessage:
		return slices.Clone(v[i])
	}
	panic("frame: unknown storage")
}

// cellSize estimates the in-memory size of row i in bytes, as the builder
// counts it.
func (f *Field) cellSize(i int) int64 {
	n := 0
	if !f.IsNull(i) {
		switch v := f.values.(type) {
		case []string:
			n = len(v[i])
		case [][]byte:
			n = len(v[i])
		case []json.RawMessage:
			n = len(v[i])
		}
	}
	return cellSize(f.typ.Kind, n)
}

// typed returns the field storage as []T. It panics when T does not match
// the field kind: that is a programming error, like an index out of range.
func typed[T Value](f *Field) []T {
	v, ok := f.values.([]T)
	if !ok {
		var zero T
		panic(fmt.Sprintf("frame: field %q has kind %s, not %T", f.name, f.typ.Kind, zero))
	}
	return v
}

// clone returns a copy of a []byte or json.RawMessage value, so callers
// cannot change a frame through the slices they read. Other kinds are
// returned as they are.
func clone[T Value](x T) T {
	switch c := any(x).(type) {
	case []byte:
		return any(slices.Clone(c)).(T)
	case json.RawMessage:
		return any(slices.Clone(c)).(T)
	}
	return x
}

// isSlice reports whether values of kind k are byte slices that accessors
// must copy.
func isSlice(k Kind) bool { return k == Bytes || k == JSON }

// At returns the value at row i and true, or the zero value and false when
// the value is null. Bytes and JSON values are copies. It panics if T does
// not match the field kind or i is out of range.
func At[T Value](f *Field, i int) (T, bool) {
	v := typed[T](f)
	if f.IsNull(i) {
		var zero T
		return zero, false
	}
	if isSlice(f.typ.Kind) {
		return clone(v[i]), true
	}
	return v[i], true
}

// All iterates over every row of the field, yielding the row index and the
// value with its validity. Bytes and JSON values are copies. It panics if T does not match the field kind.
func All[T Value](f *Field) iter.Seq2[int, Null[T]] {
	v := typed[T](f)
	copyValues := isSlice(f.typ.Kind)
	return func(yield func(int, Null[T]) bool) {
		for i, x := range v {
			n := Null[T]{V: x, Valid: f.validity == nil || f.validity.get(i)}
			switch {
			case !n.Valid:
				n.V = *new(T)
			case copyValues:
				n.V = clone(x)
			}
			if !yield(i, n) {
				return
			}
		}
	}
}

// Values returns a copy of the field values; Bytes and JSON values are
// copied too. Null rows hold the zero value;
// check [Field.IsNull] or [Field.NullCount] to tell them apart. It panics if
// T does not match the field kind.
func Values[T Value](f *Field) []T {
	out := slices.Clone(typed[T](f))
	copyValues := isSlice(f.typ.Kind)
	if f.validity == nil && !copyValues {
		return out
	}
	for i := range out {
		switch {
		case f.validity != nil && !f.validity.get(i):
			out[i] = *new(T)
		case copyValues:
			out[i] = clone(out[i])
		}
	}
	return out
}

func lenOf(values any) int {
	switch v := values.(type) {
	case []bool:
		return len(v)
	case []int64:
		return len(v)
	case []float64:
		return len(v)
	case []string:
		return len(v)
	case []time.Time:
		return len(v)
	case []time.Duration:
		return len(v)
	case [][]byte:
		return len(v)
	case []json.RawMessage:
		return len(v)
	}
	return 0
}

// newStorage returns empty storage for kind k with the given capacity.
func newStorage(k Kind, capacity int) any {
	switch k {
	case Bool:
		return make([]bool, 0, capacity)
	case Int64:
		return make([]int64, 0, capacity)
	case Float64:
		return make([]float64, 0, capacity)
	case String:
		return make([]string, 0, capacity)
	case Time:
		return make([]time.Time, 0, capacity)
	case Duration:
		return make([]time.Duration, 0, capacity)
	case Bytes:
		return make([][]byte, 0, capacity)
	case JSON:
		return make([]json.RawMessage, 0, capacity)
	}
	panic(fmt.Sprintf("frame: invalid kind %s", k))
}

// bitmap is a validity bitmap: bit i is set when row i is valid.
type bitmap []uint64

func (b bitmap) get(i int) bool { return b[i/64]&(1<<(uint(i)%64)) != 0 }

// has is like get, but treats rows past the end of the bitmap as unset.
func (b bitmap) has(i int) bool { return i/64 < len(b) && b.get(i) }

// set marks row i valid or null, growing the bitmap as needed.
func (b *bitmap) set(i int, valid bool) {
	for len(*b) <= i/64 {
		*b = append(*b, 0)
	}
	if valid {
		(*b)[i/64] |= 1 << (uint(i) % 64)
	} else {
		(*b)[i/64] &^= 1 << (uint(i) % 64)
	}
}

// allValid returns a bitmap with rows [0,n) valid.
func allValid(n int) bitmap {
	b := bitmap{} // non-nil even for n == 0: a nil bitmap means "no nulls"
	for i := range n {
		b.set(i, true)
	}
	return b
}
