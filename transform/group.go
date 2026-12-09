package transform

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/yesoreyeram/waft/frame"
)

// AggOp is an aggregate function of [GroupBy].
type AggOp uint8

// Aggregate functions. Every function but [OpCount] skips nulls, and its
// result is null for a group with no non-null value.
const (
	OpCount      AggOp = iota + 1 // rows in the group; Int64, never null
	OpCountField                  // non-null values of the field; Int64, never null
	OpSum                         // sum of an Int64, Float64 or Duration field, same kind
	OpAvg                         // mean of an Int64 or Float64 field (Float64) or a Duration field (Duration)
	OpMin                         // smallest value of any field but JSON, same kind
	OpMax                         // largest value of any field but JSON, same kind
	OpPercentile                  // percentile of an Int64 or Float64 field (Float64) or a Duration field (Duration)
)

var aggNames = [...]string{
	OpCount: "count", OpCountField: "count", OpSum: "sum", OpAvg: "avg",
	OpMin: "min", OpMax: "max", OpPercentile: "percentile",
}

// String returns the lower-case name of the function.
func (o AggOp) String() string {
	if o > 0 && int(o) < len(aggNames) {
		return aggNames[o]
	}
	return "invalid"
}

// Agg is one aggregate of [GroupBy]. Build it with [Count], [CountOf],
// [Sum], [Avg], [Min], [Max] or [Percentile].
type Agg struct {
	Op         AggOp
	Field      string  // input field; empty for OpCount
	Name       string  // result field name
	Percentile float64 // 0 to 100, for OpPercentile
}

// Count counts the rows of each group.
func Count(name string) Agg { return Agg{Op: OpCount, Name: name} }

// CountOf counts the non-null values of field in each group.
func CountOf(field, name string) Agg { return Agg{Op: OpCountField, Field: field, Name: name} }

// Sum adds the values of field. An Int64 or Duration sum that overflows is
// an error ([CodeOverflow]).
func Sum(field, name string) Agg { return Agg{Op: OpSum, Field: field, Name: name} }

// Avg returns the arithmetic mean of field, computed in float64.
func Avg(field, name string) Agg { return Agg{Op: OpAvg, Field: field, Name: name} }

// Min returns the smallest value of field, ordered as in [Lt]; the first
// one wins a tie.
func Min(field, name string) Agg { return Agg{Op: OpMin, Field: field, Name: name} }

// Max returns the largest value of field, ordered as in [Lt]; the first
// one wins a tie.
func Max(field, name string) Agg { return Agg{Op: OpMax, Field: field, Name: name} }

// Percentile returns the p-th percentile (0 to 100) of field, interpolated
// linearly between the closest ranks (the method of numpy's default and
// Excel's PERCENTILE.INC). Percentile(field, 50, name) is the median.
func Percentile(field string, p float64, name string) Agg {
	return Agg{Op: OpPercentile, Field: field, Name: name, Percentile: p}
}

// accumulator computes one aggregate for every group.
type accumulator interface {
	// add adds row r to group g; g is at most the number of groups so far.
	add(g, r int) error
	// value returns the result of group g as AppendRow takes it.
	value(g int) any
}

// GroupBy groups the rows of f by the values of the key fields and returns
// one row per group: the key fields, then one field per aggregate. Groups
// appear in the order of their first row. Null keys form their own group,
// as in SQL; floats, times and nulls compare as in [Dedupe]. Key values are
// taken from each group's first row. With no keys, the whole frame is one
// group, even when it has no rows.
//
// At most [Limits.MaxGroups] groups are kept; one more is an error
// ([CodeGroupLimit]). The result keeps f's status, reasons and lineage,
// with shape [frame.ShapeTable].
func GroupBy(ctx context.Context, f *frame.Frame, keys []string, aggs []Agg, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	keyCols, err := columns(f, keys)
	if err != nil {
		return nil, err
	}
	c := newConfig(opts)
	defs := make([]frame.FieldDef, 0, len(keys)+len(aggs))
	for _, kc := range keyCols {
		defs = append(defs, frame.FieldDef{Name: kc.fd.Name(), Type: kc.fd.Type(), Meta: kc.fd.Meta()})
	}
	accs := make([]accumulator, len(aggs))
	for i, a := range aggs {
		def, acc, err := newAccumulator(f, a)
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
		accs[i] = acc
	}
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
	}
	if err := distinct(names); err != nil {
		return nil, err
	}

	index := map[string]int{}
	var first []int // first row of each group
	if len(keys) == 0 {
		first = []int{-1} // one group, even without rows
	}
	// Without keys and with only row counts, every count is the number of
	// rows, so the rows need not be scanned.
	rows := f.Len()
	if len(keys) == 0 && countsOnly(accs) {
		for _, a := range accs {
			c := a.(*counter)
			c.n = grow(c.n, 0, 0)
			c.n[0] = int64(rows)
		}
		rows = 0
	}
	var key []byte
	for r := range rows {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		g := 0
		if len(keys) > 0 {
			key = rowKey(key, keyCols, r)
			var ok bool
			if g, ok = index[string(key)]; !ok {
				if len(first) >= c.limits.MaxGroups {
					return nil, errorf(CodeGroupLimit, "GroupBy: more than %d groups", c.limits.MaxGroups)
				}
				g = len(first)
				index[string(key)] = g
				first = append(first, r)
			}
		}
		for _, a := range accs {
			if err := a.add(g, r); err != nil {
				return nil, err
			}
		}
	}

	meta := f.Meta()
	meta.Shape = frame.ShapeTable
	out, err := newOutput(f.Name(), defs, meta, c.limits, len(first))
	if err != nil {
		return nil, err
	}
	row := make([]any, len(defs))
	for g, r := range first {
		if err := checkCtx(ctx, g); err != nil {
			return nil, err
		}
		for i, kc := range keyCols {
			row[i] = cell(kc.fd, r)
		}
		for i, a := range accs {
			row[len(keyCols)+i] = a.value(g)
		}
		if ok, err := out.add(row...); err != nil {
			return nil, err
		} else if !ok {
			break
		}
	}
	// Percentiles sort each group's values while the rows are written: a
	// cancellation during that work must not be reported as success.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out.build()
}

// newAccumulator checks a and returns its result field and accumulator.
func newAccumulator(f *frame.Frame, a Agg) (frame.FieldDef, accumulator, error) {
	def := frame.FieldDef{Name: a.Name, Meta: frame.FieldMeta{Role: frame.RoleMetric}}
	if a.Name == "" {
		return def, nil, errorf(CodeInvalidArgument, "GroupBy: aggregate %s has no name", a.Op)
	}
	if a.Op == OpCount {
		if a.Field != "" {
			return def, nil, errorf(CodeInvalidArgument, "GroupBy: count %q takes no field; use CountOf", a.Name)
		}
		def.Type = frame.NonNull(frame.Int64)
		return def, &counter{}, nil
	}
	if a.Op < OpCount || a.Op > OpPercentile {
		return def, nil, errorf(CodeInvalidArgument, "GroupBy: aggregate %q has an invalid function", a.Name)
	}
	fd, err := lookup(f, a.Field)
	if err != nil {
		return def, nil, err
	}
	col := newColumn(fd)
	k := col.kind
	// Aggregates keep the unit and classification of their input: a sum
	// of sensitive values is still sensitive.
	def.Meta.Unit = fd.Meta().Unit
	def.Meta.Classification = fd.Meta().Classification
	numeric := k == frame.Int64 || k == frame.Float64 || k == frame.Duration
	mismatch := func() error {
		return errorf(CodeTypeMismatch, "GroupBy: %s of field %s of kind %s", a.Op, fieldNameOf(a.Field, fd.Meta().Classification), k)
	}
	switch a.Op {
	case OpCountField:
		def.Type = frame.NonNull(frame.Int64)
		def.Meta.Unit = ""
		return def, &counter{col: col}, nil
	case OpSum:
		if !numeric {
			return def, nil, mismatch()
		}
		def.Type = frame.NullableOf(k)
		return def, &summer{col: col}, nil
	case OpAvg:
		if !numeric {
			return def, nil, mismatch()
		}
		def.Type = frame.NullableOf(meanKind(k))
		return def, &averager{col: col}, nil
	case OpMin, OpMax:
		if !orderable(k) {
			return def, nil, mismatch()
		}
		def.Type = frame.NullableOf(k)
		return def, &extreme{col: col, max: a.Op == OpMax}, nil
	default: // OpPercentile
		if !numeric {
			return def, nil, mismatch()
		}
		if !(a.Percentile >= 0 && a.Percentile <= 100) { // also rejects NaN
			return def, nil, errorf(CodeInvalidArgument, "GroupBy: percentile %q is outside 0 to 100", a.Name)
		}
		def.Type = frame.NullableOf(meanKind(k))
		return def, &percentile{col: col, p: a.Percentile}, nil
	}
}

// meanKind is the result kind of a mean or percentile of kind k.
func meanKind(k frame.Kind) frame.Kind {
	if k == frame.Duration {
		return frame.Duration
	}
	return frame.Float64
}

// grow extends s so that index g exists.
func grow[T any](s []T, g int, zero T) []T {
	for len(s) <= g {
		s = append(s, zero)
	}
	return s
}

// float returns the non-null numeric value at row r as a float64.
func (c *column) float(r int) float64 {
	switch c.kind {
	case frame.Int64:
		return float64(c.i[r])
	case frame.Duration:
		return float64(c.d[r])
	default:
		return c.f[r]
	}
}

// fromFloat returns x as a value of the mean kind of c. A Duration is
// rounded to the nanosecond and clamped to the Duration range, which a
// mean of durations can only leave by float rounding.
func (c *column) fromFloat(x float64) any {
	if c.kind != frame.Duration {
		return x
	}
	switch x = math.Round(x); {
	case x >= 0x1p63:
		return time.Duration(math.MaxInt64)
	case x <= -0x1p63:
		return time.Duration(math.MinInt64)
	}
	return time.Duration(x)
}

type counter struct {
	col *column // nil counts rows
	n   []int64
}

func (a *counter) add(g, r int) error {
	a.n = grow(a.n, g, 0)
	if a.col == nil || !a.col.null(r) {
		a.n[g]++
	}
	return nil
}

func (a *counter) value(g int) any {
	if g < len(a.n) {
		return a.n[g]
	}
	return int64(0)
}

type summer struct {
	col *column
	i   []int64 // Int64 and Duration
	f   []float64
	has []bool
}

func (a *summer) add(g, r int) error {
	a.has = grow(a.has, g, false)
	a.i = grow(a.i, g, 0)
	a.f = grow(a.f, g, 0)
	if a.col.null(r) {
		return nil
	}
	a.has[g] = true
	switch a.col.kind {
	case frame.Float64:
		a.f[g] += a.col.f[r]
	default:
		var v int64
		if a.col.kind == frame.Int64 {
			v = a.col.i[r]
		} else {
			v = int64(a.col.d[r])
		}
		s := a.i[g] + v
		if (v > 0 && s < a.i[g]) || (v < 0 && s > a.i[g]) {
			return errorf(CodeOverflow, "GroupBy: sum of field %s overflows", fieldName(a.col.fd))
		}
		a.i[g] = s
	}
	return nil
}

func (a *summer) value(g int) any {
	if g >= len(a.has) || !a.has[g] {
		return nil
	}
	switch a.col.kind {
	case frame.Float64:
		return a.f[g]
	case frame.Duration:
		return time.Duration(a.i[g])
	default:
		return a.i[g]
	}
}

// meanScale scales values down so that a sum of finite float64 values
// cannot overflow: |x| * 2^-64 summed over fewer than 2^64 rows stays
// finite.
const meanScale = 0x1p-64

type averager struct {
	col    *column
	sum    []float64 // plain sum: exact Inf and NaN semantics
	scaled []float64 // sum of x * meanScale: finite for finite inputs
	n      []int
}

func (a *averager) add(g, r int) error {
	a.sum = grow(a.sum, g, 0)
	a.scaled = grow(a.scaled, g, 0)
	a.n = grow(a.n, g, 0)
	if !a.col.null(r) {
		x := a.col.float(r)
		a.sum[g] += x
		a.scaled[g] += x * meanScale
		a.n[g]++
	}
	return nil
}

func (a *averager) value(g int) any {
	if g >= len(a.n) || a.n[g] == 0 {
		return nil
	}
	return a.col.fromFloat(mean(a.sum[g], a.scaled[g], a.n[g]))
}

// mean returns sum/n. When the plain sum overflowed but the scaled one did
// not, every input was finite and the mean is computed from the scaled
// sum, so [1e308, 1e308] averages to 1e308, not +Inf. An Inf or NaN input
// makes the scaled sum non-finite too, and the plain sum is kept: [Inf, 1]
// is Inf and [-Inf, Inf] is NaN.
func mean(sum, scaled float64, n int) float64 {
	if math.IsInf(sum, 0) && !math.IsInf(scaled, 0) && !math.IsNaN(scaled) {
		return scaled / float64(n) / meanScale
	}
	return sum / float64(n)
}

type extreme struct {
	col  *column
	max  bool
	best []int // row of the best value, -1 for none
}

func (a *extreme) add(g, r int) error {
	a.best = grow(a.best, g, -1)
	if a.col.null(r) {
		return nil
	}
	b := a.best[g]
	if b < 0 {
		a.best[g] = r
		return nil
	}
	c := a.col.compare(r, b)
	if (a.max && c > 0) || (!a.max && c < 0) {
		a.best[g] = r
	}
	return nil
}

func (a *extreme) value(g int) any {
	if g >= len(a.best) || a.best[g] < 0 {
		return nil
	}
	return a.col.fd.Value(a.best[g])
}

type percentile struct {
	col  *column
	p    float64
	vals [][]float64
}

func (a *percentile) add(g, r int) error {
	a.vals = grow(a.vals, g, nil)
	if !a.col.null(r) {
		a.vals[g] = append(a.vals[g], a.col.float(r))
	}
	return nil
}

func (a *percentile) value(g int) any {
	if g >= len(a.vals) || len(a.vals[g]) == 0 {
		return nil
	}
	v := a.vals[g]
	slices.Sort(v)
	rank := a.p / 100 * float64(len(v)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return a.col.fromFloat(v[lo])
	}
	return a.col.fromFloat(lerp(v[lo], v[hi], rank-float64(lo)))
}

// countsOnly reports whether every accumulator counts rows, with no field.
func countsOnly(accs []accumulator) bool {
	for _, a := range accs {
		if c, ok := a.(*counter); !ok || c.col != nil {
			return false
		}
	}
	return true
}

// lerp interpolates between a <= b at fraction t in (0, 1). For endpoints
// of the same sign b-a cannot overflow and the result is exact at equal
// endpoints; for opposite signs the weighted form is used, since b-a may
// overflow ([-1e308, 1e308]) while each weighted term cannot.
func lerp(a, b, t float64) float64 {
	if a == b {
		return a // also Inf == Inf, where b-a would be NaN
	}
	// Infinite endpoints also use the weighted form: b-a is infinite or NaN
	// there, while each weighted term stays at the endpoint's infinity.
	if (a < 0) != (b < 0) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return a*(1-t) + b*t
	}
	return a + (b-a)*t
}
