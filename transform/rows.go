package transform

import (
	"context"
	"slices"

	"github.com/yesoreyeram/waft/frame"
)

// source is one result field: its definition and the input field it copies.
type source struct {
	def frame.FieldDef
	fd  *frame.Field
}

// sources returns one source per field of f, unchanged.
func sources(f *frame.Frame) []source {
	fields := f.Fields()
	out := make([]source, len(fields))
	for i, fd := range fields {
		out[i] = source{def: frame.FieldDef{Name: fd.Name(), Type: fd.Type(), Meta: fd.Meta()}, fd: fd}
	}
	return out
}

// rowSet selects input rows: row k of the result is rows[k], or start+k
// when rows is nil, for k in [0, n).
type rowSet struct {
	rows     []int
	start, n int
}

// allRows selects every row of f.
func allRows(f *frame.Frame) rowSet { return rowSet{n: f.Len()} }

// pick selects the given rows.
func pick(rows []int) rowSet { return rowSet{rows: rows, n: len(rows)} }

// capRows returns n, or max+1 when n is larger: one row past the cap is
// enough for the builder to mark the result truncated. It never overflows.
func capRows(n, max int) int {
	if n > max {
		return max + 1 // max < n <= math.MaxInt
	}
	return n
}

// gather builds a frame from the selected rows of the input fields. The
// result keeps f's name and metadata (status, reasons, lineage, as-of and
// shape); the row and byte counts are recomputed. It stops at the limits
// and marks the result truncated; it never visits or allocates more than
// one row past [Limits.MaxRows].
func gather(ctx context.Context, f *frame.Frame, srcs []source, set rowSet, lim Limits) (*frame.Frame, error) {
	n := capRows(set.n, lim.MaxRows)
	defs := make([]frame.FieldDef, len(srcs))
	for i, s := range srcs {
		defs[i] = s.def
	}
	out, err := newOutput(f.Name(), defs, f.Meta(), lim, n)
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(srcs))
	for k := range n {
		if err := checkCtx(ctx, k); err != nil {
			return nil, err
		}
		r := set.start + k
		if set.rows != nil {
			r = set.rows[k]
		}
		for i, s := range srcs {
			vals[i] = cell(s.fd, r)
		}
		if ok, err := out.add(vals...); err != nil {
			return nil, err
		} else if !ok {
			break
		}
	}
	return out.build()
}

// Filter returns the rows of f for which p is true, in their original
// order. A predicate is unknown for a comparison with a null, so such rows
// are dropped (see [Predicate]). The result keeps f's schema, status,
// reasons and lineage.
func Filter(ctx context.Context, f *frame.Frame, p Predicate, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errorf(CodeInvalidArgument, "predicate is nil")
	}
	c := newConfig(opts)
	e, err := p.bind(f)
	if err != nil {
		return nil, err
	}
	// Without fields every row is alike, so the predicate is evaluated once and
	// the result is all of the rows or none of them: no row list is built.
	if len(f.Schema()) == 0 {
		if f.Len() > 0 && e(0) == tTrue {
			return gather(ctx, f, sources(f), allRows(f), c.limits)
		}
		return gather(ctx, f, sources(f), pick([]int{}), c.limits)
	}
	var rows []int
	for r := range f.Len() {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		if e(r) == tTrue {
			rows = append(rows, r)
		}
		if len(rows) > c.limits.MaxRows { // the result is cut there anyway
			break
		}
	}
	if rows == nil {
		rows = []int{}
	}
	return gather(ctx, f, sources(f), pick(rows), c.limits)
}

// Select returns a frame with only the named fields, in the order given.
// Every name must exist in f and appear once.
func Select(ctx context.Context, f *frame.Frame, names []string, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if err := distinct(names); err != nil {
		return nil, err
	}
	srcs := make([]source, len(names))
	for i, n := range names {
		fd, err := lookup(f, n)
		if err != nil {
			return nil, err
		}
		srcs[i] = source{def: frame.FieldDef{Name: n, Type: fd.Type(), Meta: fd.Meta()}, fd: fd}
	}
	return gather(ctx, f, srcs, allRows(f), newConfig(opts).limits)
}

// Rename returns f with fields renamed: names maps an old name to a new
// one. Fields keep their order, type and metadata. Every old name must
// exist, and the new names must be non-empty and unique in the result.
func Rename(ctx context.Context, f *frame.Frame, names map[string]string, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	for _, old := range sortedKeys(names) { // sorted, so the error is deterministic
		fd, err := lookup(f, old)
		if err != nil {
			return nil, err
		}
		if names[old] == "" {
			return nil, errorf(CodeInvalidArgument, "new name for field %s is empty", fieldName(fd))
		}
	}
	srcs := sources(f)
	// seen holds the most sensitive classification of each name in use, so a
	// collision is described as sensitive when either field is.
	seen := make(map[string]frame.Classification, len(srcs))
	for i := range srcs {
		if n, ok := names[srcs[i].def.Name]; ok {
			srcs[i].def.Name = n
		}
		cl := srcs[i].def.Meta.Classification
		if prev, dup := seen[srcs[i].def.Name]; dup {
			cl = frame.MoreSensitive(prev, cl)
			return nil, errorf(CodeInvalidArgument, "two fields would be named %s", fieldNameOf(srcs[i].def.Name, cl))
		}
		seen[srcs[i].def.Name] = cl
	}
	return gather(ctx, f, srcs, allRows(f), newConfig(opts).limits)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Limit returns at most count rows of f, starting at row offset. An offset
// past the end returns no rows. offset and count must not be negative.
func Limit(ctx context.Context, f *frame.Frame, offset, count int, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if offset < 0 || count < 0 {
		return nil, errorf(CodeInvalidArgument, "offset and count must not be negative")
	}
	n := f.Len()
	start := min(offset, n)
	end := n
	if count < n-start {
		end = start + count
	}
	return gather(ctx, f, sources(f), rowSet{start: start, n: end - start}, newConfig(opts).limits)
}

// SortKey is one key of [Sort]: a field and a direction.
type SortKey struct {
	Field string
	Desc  bool // descending; nulls still sort last
}

// Asc returns an ascending sort key.
func Asc(field string) SortKey { return SortKey{Field: field} }

// Desc returns a descending sort key.
func Desc(field string) SortKey { return SortKey{Field: field, Desc: true} }

// Sort returns f with its rows ordered by keys, the first key first. The
// sort is stable: rows with equal keys keep their order. Nulls sort last
// in both directions. Values order as in [Lt]; JSON fields cannot be
// sorted. The context is checked before and after the sort itself.
func Sort(ctx context.Context, f *frame.Frame, keys []SortKey, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.Field
	}
	cols, err := columns(f, names)
	if err != nil {
		return nil, err
	}
	for _, c := range cols {
		if !orderable(c.kind) {
			return nil, errorf(CodeTypeMismatch, "Sort: field %s of kind %s has no order", fieldName(c.fd), c.kind)
		}
	}
	if len(cols) == 0 { // nothing to sort by: no index per row is needed
		return gather(ctx, f, sources(f), allRows(f), newConfig(opts).limits)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Every row is read to sort, and a frame with a key field holds every
	// row in memory, so one index per row is bounded by the input.
	rows := make([]int, f.Len())
	for i := range rows {
		rows[i] = i
	}
	slices.SortStableFunc(rows, func(a, b int) int {
		for i, c := range cols {
			na, nb := c.null(a), c.null(b)
			switch {
			case na && nb:
				continue
			case na:
				return 1
			case nb:
				return -1
			}
			r := c.compare(a, b)
			if keys[i].Desc {
				r = -r
			}
			if r != 0 {
				return r
			}
		}
		return 0
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return gather(ctx, f, sources(f), pick(rows), newConfig(opts).limits)
}

// Dedupe returns f without duplicate rows, keeping the first row of each
// set of duplicates. Rows are duplicates when the named fields are equal,
// or every field when no name is given. Nulls (and missing values) equal
// each other, floats compare by value (every NaN is equal, -0 equals +0)
// and times compare as instants.
func Dedupe(ctx context.Context, f *frame.Frame, names []string, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		for _, fd := range f.Fields() {
			names = append(names, fd.Name())
		}
	}
	cols, err := columns(f, names)
	if err != nil {
		return nil, err
	}
	c := newConfig(opts)
	if len(cols) == 0 { // a frame without fields: every row equals the first
		return gather(ctx, f, nil, rowSet{n: min(f.Len(), 1)}, c.limits)
	}
	seen := map[string]bool{}
	rows := []int{}
	var key []byte
	for r := range f.Len() {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		key = rowKey(key, cols, r)
		if seen[string(key)] {
			continue
		}
		seen[string(key)] = true
		rows = append(rows, r)
		if len(rows) > c.limits.MaxRows { // the result is cut there anyway
			break
		}
	}
	return gather(ctx, f, sources(f), pick(rows), c.limits)
}
