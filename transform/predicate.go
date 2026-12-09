package transform

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// Predicate is a condition on a row of a frame, for [Filter]. Build one
// with [Eq], [Ne], [Lt], [Le], [Gt], [Ge], [In], [Contains], [HasPrefix],
// [HasSuffix], [IsNull] and [IsNotNull], and combine them with [And], [Or]
// and [Not].
//
// Predicates follow SQL's three-valued logic: a comparison with a null value
// is unknown, not false, and Not of unknown is unknown. [Filter] keeps only
// rows for which the predicate is true, so a predicate never matches a null
// unless it tests for null with [IsNull] or [IsNotNull].
//
// A predicate is checked against the frame's schema when [Filter] runs: the
// field must exist and the value must suit its kind, or Filter returns
// [CodeFieldNotFound] or [CodeTypeMismatch].
type Predicate interface {
	// bind checks the predicate against f and returns its evaluator.
	bind(f *frame.Frame) (eval, error)
}

// truth is a three-valued truth value.
type truth uint8

const (
	tFalse truth = iota
	tTrue
	tUnknown
)

func truthOf(b bool) truth {
	if b {
		return tTrue
	}
	return tFalse
}

// eval evaluates a bound predicate on a row.
type eval func(r int) truth

// op is a comparison operator.
type op uint8

const (
	opEq op = iota
	opNe
	opLt
	opLe
	opGt
	opGe
)

var opNames = [...]string{opEq: "Eq", opNe: "Ne", opLt: "Lt", opLe: "Le", opGt: "Gt", opGe: "Ge"}

// holds reports whether a comparison result c satisfies o.
func (o op) holds(c int) bool {
	switch o {
	case opEq:
		return c == 0
	case opNe:
		return c != 0
	case opLt:
		return c < 0
	case opLe:
		return c <= 0
	case opGt:
		return c > 0
	default:
		return c >= 0
	}
}

type compare struct {
	field string
	op    op
	value any
}

// Eq is true when the field equals value. value must have the Go type of
// the field's kind (see [frame.Value]); an Int64 or Float64 field accepts
// any of int, int64, float32 and float64 and compares numerically and
// exactly. A JSON field compares canonical forms, so formatting does not
// matter. Floats compare as [cmp.Compare] does: NaN equals NaN.
func Eq(field string, value any) Predicate { return compare{field, opEq, value} }

// Ne is true when the field is not null and differs from value. See [Eq].
func Ne(field string, value any) Predicate { return compare{field, opNe, value} }

// Lt is true when the field is less than value. Bools order false before
// true, strings and bytes bytewise, times as instants, and NaN before every
// other float. JSON fields have no order. See [Eq] for the value types.
func Lt(field string, value any) Predicate { return compare{field, opLt, value} }

// Le is true when the field is less than or equal to value. See [Lt].
func Le(field string, value any) Predicate { return compare{field, opLe, value} }

// Gt is true when the field is greater than value. See [Lt].
func Gt(field string, value any) Predicate { return compare{field, opGt, value} }

// Ge is true when the field is greater than or equal to value. See [Lt].
func Ge(field string, value any) Predicate { return compare{field, opGe, value} }

func (p compare) bind(f *frame.Frame) (eval, error) {
	fd, err := lookup(f, p.field)
	if err != nil {
		return nil, err
	}
	k := fd.Type().Kind
	if p.op != opEq && p.op != opNe && !orderable(k) {
		return nil, errorf(CodeTypeMismatch, "%s: field %s of kind %s has no order", opNames[p.op], fieldNameOf(p.field, fd.Meta().Classification), k)
	}
	lit, err := newLiteral(k, p.value)
	if err != nil {
		return nil, wrapf(err, faults.CodeOf(err), "%s: value for field %s of kind %s", opNames[p.op], fieldNameOf(p.field, fd.Meta().Classification), k)
	}
	c := newColumn(fd)
	o := p.op
	return func(r int) truth {
		if c.null(r) {
			return tUnknown
		}
		return truthOf(o.holds(lit.compare(c, r)))
	}, nil
}

type in struct {
	field  string
	values []any
}

// In is true when the field equals one of values (see [Eq]). A null in
// the field never matches; with no values, In is false for every non-null
// value.
func In(field string, values ...any) Predicate { return in{field, values} }

func (p in) bind(f *frame.Frame) (eval, error) {
	fd, err := lookup(f, p.field)
	if err != nil {
		return nil, err
	}
	k := fd.Type().Kind
	lits := make([]literal, len(p.values))
	for i, v := range p.values {
		if lits[i], err = newLiteral(k, v); err != nil {
			return nil, wrapf(err, faults.CodeOf(err), "In: value %d for field %s of kind %s", i, fieldNameOf(p.field, fd.Meta().Classification), k)
		}
	}
	c := newColumn(fd)
	return func(r int) truth {
		if c.null(r) {
			return tUnknown
		}
		for _, l := range lits {
			if l.compare(c, r) == 0 {
				return tTrue
			}
		}
		return tFalse
	}, nil
}

type stringMatch struct {
	name  string
	field string
	sub   string
	match func(s, sub string) bool
}

// Contains is true when the String field contains sub.
func Contains(field, sub string) Predicate {
	return stringMatch{"Contains", field, sub, strings.Contains}
}

// HasPrefix is true when the String field starts with prefix.
func HasPrefix(field, prefix string) Predicate {
	return stringMatch{"HasPrefix", field, prefix, strings.HasPrefix}
}

// HasSuffix is true when the String field ends with suffix.
func HasSuffix(field, suffix string) Predicate {
	return stringMatch{"HasSuffix", field, suffix, strings.HasSuffix}
}

func (p stringMatch) bind(f *frame.Frame) (eval, error) {
	fd, err := lookup(f, p.field)
	if err != nil {
		return nil, err
	}
	if k := fd.Type().Kind; k != frame.String {
		return nil, errorf(CodeTypeMismatch, "%s: field %s has kind %s, want string", p.name, fieldNameOf(p.field, fd.Meta().Classification), k)
	}
	c := newColumn(fd)
	return func(r int) truth {
		if c.null(r) {
			return tUnknown
		}
		return truthOf(p.match(c.s[r], p.sub))
	}, nil
}

type nullTest struct {
	field string
	want  bool
}

// IsNull is true when the field is null, including missing values. It is
// never unknown.
func IsNull(field string) Predicate { return nullTest{field, true} }

// IsNotNull is true when the field is not null. It is never unknown.
func IsNotNull(field string) Predicate { return nullTest{field, false} }

func (p nullTest) bind(f *frame.Frame) (eval, error) {
	fd, err := lookup(f, p.field)
	if err != nil {
		return nil, err
	}
	return func(r int) truth { return truthOf(fd.IsNull(r) == p.want) }, nil
}

type logic struct {
	and   bool
	preds []Predicate
}

// And is true when every predicate is true, false when any is false, and
// unknown otherwise. And with no predicates is true.
func And(preds ...Predicate) Predicate { return logic{true, preds} }

// Or is true when any predicate is true, false when every one is false,
// and unknown otherwise. Or with no predicates is false.
func Or(preds ...Predicate) Predicate { return logic{false, preds} }

func (p logic) bind(f *frame.Frame) (eval, error) {
	evals := make([]eval, len(p.preds))
	for i, q := range p.preds {
		if q == nil {
			return nil, errorf(CodeInvalidArgument, "predicate %d is nil", i)
		}
		e, err := q.bind(f)
		if err != nil {
			return nil, err
		}
		evals[i] = e
	}
	// short is the value that decides the result on its own.
	short, rest := tFalse, tTrue
	if !p.and {
		short, rest = tTrue, tFalse
	}
	return func(r int) truth {
		out := rest
		for _, e := range evals {
			switch e(r) {
			case short:
				return short
			case tUnknown:
				out = tUnknown
			}
		}
		return out
	}, nil
}

type not struct{ p Predicate }

// Not is true when p is false, false when p is true, and unknown when p is
// unknown: Not(Eq("x", 1)) does not match a null x.
func Not(p Predicate) Predicate { return not{p} }

func (p not) bind(f *frame.Frame) (eval, error) {
	if p.p == nil {
		return nil, errorf(CodeInvalidArgument, "predicate is nil")
	}
	e, err := p.p.bind(f)
	if err != nil {
		return nil, err
	}
	return func(r int) truth {
		switch t := e(r); t {
		case tTrue:
			return tFalse
		case tFalse:
			return tTrue
		default:
			return t
		}
	}, nil
}

// literal is a predicate value converted to a field's kind.
type literal struct {
	isFloat bool // for Int64 and Float64 fields: the value is f, not i
	b       bool
	i       int64
	f       float64
	s       string
	t       time.Time
	d       time.Duration
	by      []byte
}

var errLiteral = errorf(CodeTypeMismatch, "value type does not match the field kind")

// newLiteral converts v to a literal for a field of kind k. Its error does
// not quote v.
func newLiteral(k frame.Kind, v any) (literal, error) {
	var l literal
	ok := false
	switch k {
	case frame.Bool:
		l.b, ok = v.(bool)
	case frame.Int64, frame.Float64:
		ok = true
		switch x := v.(type) {
		case int:
			l.i = int64(x)
		case int64:
			l.i = x
		case float32:
			l.f, l.isFloat = float64(x), true
		case float64:
			l.f, l.isFloat = x, true
		default:
			ok = false
		}
	case frame.String:
		l.s, ok = v.(string)
	case frame.Time:
		l.t, ok = v.(time.Time)
	case frame.Duration:
		l.d, ok = v.(time.Duration)
	case frame.Bytes:
		l.by, ok = v.([]byte)
	case frame.JSON:
		var raw []byte
		switch x := v.(type) {
		case json.RawMessage:
			raw, ok = x, true
		case []byte:
			raw, ok = x, true
		}
		if ok {
			c, err := canonical(raw)
			if err != nil {
				return l, err
			}
			l.by = c
		}
	}
	if !ok {
		return l, errLiteral
	}
	return l, nil
}

// canonical returns the JSON value raw in the form frames store it:
// compacted and HTML-escaped, as encoding/json writes a json.RawMessage.
func canonical(raw []byte) ([]byte, error) {
	var compact, out bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, errorf(CodeInvalidArgument, "invalid JSON value")
	}
	json.HTMLEscape(&out, compact.Bytes())
	return out.Bytes(), nil
}

// compare compares the non-null value at row r of c with l.
func (l literal) compare(c *column, r int) int {
	switch c.kind {
	case frame.Bool:
		return cmpBool(c.b[r], l.b)
	case frame.Int64:
		if l.isFloat {
			return cmpIntFloat(c.i[r], l.f)
		}
		return cmp.Compare(c.i[r], l.i)
	case frame.Float64:
		if l.isFloat {
			return cmp.Compare(c.f[r], l.f)
		}
		return -cmpIntFloat(l.i, c.f[r])
	case frame.String:
		return cmp.Compare(c.s[r], l.s)
	case frame.Time:
		return c.t[r].Compare(l.t)
	case frame.Duration:
		return cmp.Compare(c.d[r], l.d)
	default:
		return bytes.Compare(c.by[r], l.by)
	}
}
