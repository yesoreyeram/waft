package transform

import (
	"context"
	"errors"

	"github.com/yesoreyeram/waft/frame"
)

// Limits bound the resources an operation may use. A zero or negative field
// means the matching field of [DefaultLimits]: nothing is unlimited.
type Limits struct {
	// MaxRows is the most rows a result holds. A longer result is cut and
	// marked [frame.StatusTruncated] with a [frame.ReasonRowCap] reason.
	MaxRows int
	// MaxBytes is the most bytes a result holds, as [frame.Frame.Size]
	// counts them. A larger result is cut and marked
	// [frame.StatusTruncated] with a [frame.ReasonByteCap] reason.
	MaxBytes int64
	// MaxGroups is the most groups [GroupBy] and the most series [ToWide]
	// keep in memory. More is an error ([CodeGroupLimit]): a partial
	// aggregate would be wrong.
	MaxGroups int
	// MaxFields is the most fields [ToWide] produces. More is an error
	// ([CodeFieldLimit]).
	MaxFields int
}

// DefaultLimits returns the limits used for every field a caller leaves
// unset: 1,000,000 rows, 256 MiB, 100,000 groups and 10,000 fields. Each
// call returns a new value, so the defaults cannot be changed.
func DefaultLimits() Limits {
	return Limits{
		MaxRows:   1_000_000,
		MaxBytes:  256 << 20,
		MaxGroups: 100_000,
		MaxFields: 10_000,
	}
}

// withDefaults returns l with every unset field taken from [DefaultLimits].
func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxRows <= 0 {
		l.MaxRows = d.MaxRows
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = d.MaxBytes
	}
	if l.MaxGroups <= 0 {
		l.MaxGroups = d.MaxGroups
	}
	if l.MaxFields <= 0 {
		l.MaxFields = d.MaxFields
	}
	return l
}

// Option configures an operation.
type Option func(*config)

type config struct {
	limits Limits
}

// WithLimits sets the limits of an operation. Unset fields keep their
// defaults (see [Limits]).
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

func newConfig(opts []Option) config {
	var c config
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	c.limits = c.limits.withDefaults()
	return c
}

// checkEvery is how many rows a loop handles between two context checks.
const checkEvery = 1024

// checkCtx returns ctx.Err() on every checkEvery-th iteration i.
func checkCtx(ctx context.Context, i int) error {
	if i%checkEvery == 0 {
		return ctx.Err()
	}
	return nil
}

// output builds a result frame within the limits. Once the builder reaches
// a limit, the frame is marked truncated and further rows are dropped.
type output struct {
	b    *frame.Builder
	full bool
}

// newOutput returns an output for a frame named name with the given fields
// and metadata. The builder sets the row and byte counts. capacity is a
// hint, clamped by the builder to the limits.
func newOutput(name string, defs []frame.FieldDef, meta frame.Meta, lim Limits, capacity int) (*output, error) {
	b, err := frame.NewBuilder(defs,
		frame.WithName(name),
		frame.WithLimits(frame.Limits{MaxRows: lim.MaxRows, MaxBytes: lim.MaxBytes}),
		frame.WithCapacity(capacity))
	if err != nil {
		// The builder's message quotes field names, which may be built from
		// label values. Only public and internal names are passed on.
		for _, d := range defs {
			switch d.Meta.Classification {
			case frame.ClassPublic, frame.ClassInternal:
				continue
			}
			return nil, errorf(CodeInvalidArgument, "result schema is invalid")
		}
		return nil, wrapf(err, CodeInvalidArgument, "result schema is invalid")
	}
	b.Meta = meta
	return &output{b: b}, nil
}

// add appends a row. It reports false once the result is full: the caller
// stops producing rows.
func (o *output) add(vals ...any) (bool, error) {
	if o.full {
		return false, nil
	}
	switch err := o.b.AppendRow(vals...); {
	case err == nil:
		return true, nil
	case errors.Is(err, frame.ErrTruncated):
		o.full = true
		return false, nil
	default:
		return false, wrapf(err, CodeInternal, "append row")
	}
}

// build returns the result frame.
func (o *output) build() (*frame.Frame, error) {
	f, err := o.b.Build()
	if err != nil {
		return nil, wrapf(err, CodeInternal, "build result")
	}
	return f, nil
}

// cell returns the value of row r of fd as [frame.Builder.AppendRow] takes
// it: nil for null, [frame.Missing] for a missing value.
func cell(fd *frame.Field, r int) any {
	if fd.IsNull(r) {
		if fd.IsMissing(r) {
			return frame.Missing
		}
		return nil
	}
	return fd.Value(r)
}

// checkFrame rejects a nil frame.
func checkFrame(f *frame.Frame) error {
	if f == nil {
		return errorf(CodeInvalidArgument, "frame is nil")
	}
	return nil
}

// lookup returns the named field of f.
func lookup(f *frame.Frame, name string) (*frame.Field, error) {
	fd, ok := f.Field(name)
	if !ok {
		return nil, errorf(CodeFieldNotFound, "field %q not found", name)
	}
	return fd, nil
}
