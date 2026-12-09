package transform

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"math"
	"time"

	"github.com/yesoreyeram/waft/frame"
)

// column gives typed access to the values of a field without boxing them.
// Only the slice of the field's kind is set; null rows hold the zero value.
type column struct {
	fd   *frame.Field
	kind frame.Kind
	b    []bool
	i    []int64
	f    []float64
	s    []string
	t    []time.Time
	d    []time.Duration
	by   [][]byte // Bytes and JSON values
}

func newColumn(fd *frame.Field) *column {
	c := &column{fd: fd, kind: fd.Type().Kind}
	switch c.kind {
	case frame.Bool:
		c.b = frame.Values[bool](fd)
	case frame.Int64:
		c.i = frame.Values[int64](fd)
	case frame.Float64:
		c.f = frame.Values[float64](fd)
	case frame.String:
		c.s = frame.Values[string](fd)
	case frame.Time:
		c.t = frame.Values[time.Time](fd)
	case frame.Duration:
		c.d = frame.Values[time.Duration](fd)
	case frame.Bytes:
		c.by = frame.Values[[]byte](fd)
	case frame.JSON:
		raw := frame.Values[json.RawMessage](fd)
		c.by = make([][]byte, len(raw))
		for i, v := range raw {
			c.by[i] = v
		}
	}
	return c
}

func (c *column) null(r int) bool { return c.fd.IsNull(r) }

// orderable reports whether values of kind k have an order. JSON values
// only have equality.
func orderable(k frame.Kind) bool { return k != frame.JSON }

// compare compares the non-null values at rows a and b. Floats use
// [cmp.Compare]: NaN equals NaN and sorts before every other number. Times
// compare as instants, bools as false < true, strings and bytes bytewise.
func (c *column) compare(a, b int) int {
	switch c.kind {
	case frame.Bool:
		return cmpBool(c.b[a], c.b[b])
	case frame.Int64:
		return cmp.Compare(c.i[a], c.i[b])
	case frame.Float64:
		return cmp.Compare(c.f[a], c.f[b])
	case frame.String:
		return cmp.Compare(c.s[a], c.s[b])
	case frame.Time:
		return c.t[a].Compare(c.t[b])
	case frame.Duration:
		return cmp.Compare(c.d[a], c.d[b])
	default: // Bytes, JSON (stored canonical, so equal values have equal bytes)
		return bytes.Compare(c.by[a], c.by[b])
	}
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

// cmpIntFloat compares an int64 with a float64 exactly, without rounding
// the integer to a float. NaN is smaller than every integer, as in
// [cmp.Compare].
func cmpIntFloat(i int64, f float64) int {
	switch {
	case math.IsNaN(f):
		return 1
	case f >= 0x1p63:
		return -1
	case f < -0x1p63:
		return 1
	}
	t := math.Trunc(f)
	if c := cmp.Compare(i, int64(t)); c != 0 {
		return c
	}
	return cmp.Compare(0, f-t) // i == trunc(f): the fraction decides
}

// appendKey appends an encoding of row r to key, such that two rows have
// the same encoding exactly when their values are equal: nulls (and missing
// values) are equal to each other, floats compare by value with every NaN
// equal and -0 equal to +0, and times compare as instants.
func (c *column) appendKey(key []byte, r int) []byte {
	if c.null(r) {
		return append(key, 0)
	}
	key = append(key, 1)
	switch c.kind {
	case frame.Bool:
		if c.b[r] {
			return append(key, 1)
		}
		return append(key, 0)
	case frame.Int64:
		return binary.LittleEndian.AppendUint64(key, uint64(c.i[r]))
	case frame.Float64:
		f := c.f[r]
		switch {
		case math.IsNaN(f):
			f = math.NaN()
		case f == 0:
			f = 0
		}
		return binary.LittleEndian.AppendUint64(key, math.Float64bits(f))
	case frame.String:
		key = binary.AppendUvarint(key, uint64(len(c.s[r])))
		return append(key, c.s[r]...)
	case frame.Time:
		key = binary.LittleEndian.AppendUint64(key, uint64(c.t[r].Unix()))
		return binary.LittleEndian.AppendUint32(key, uint32(c.t[r].Nanosecond()))
	case frame.Duration:
		return binary.LittleEndian.AppendUint64(key, uint64(c.d[r]))
	default:
		key = binary.AppendUvarint(key, uint64(len(c.by[r])))
		return append(key, c.by[r]...)
	}
}

// rowKey returns the key of row r over the columns cols, reusing buf.
func rowKey(buf []byte, cols []*column, r int) []byte {
	buf = buf[:0]
	for _, c := range cols {
		buf = c.appendKey(buf, r)
	}
	return buf
}

// columns returns the named fields of f as columns. Names must be distinct.
func columns(f *frame.Frame, names []string) ([]*column, error) {
	if err := distinct(names); err != nil {
		return nil, err
	}
	cols := make([]*column, len(names))
	for i, n := range names {
		fd, err := lookup(f, n)
		if err != nil {
			return nil, err
		}
		cols[i] = newColumn(fd)
	}
	return cols, nil
}

// distinct reports an empty or repeated name.
func distinct(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" {
			return errorf(CodeInvalidArgument, "empty field name")
		}
		if seen[n] {
			// The name is not quoted: a name built from label values may be
			// personal data, and the position is not known here.
			return errorf(CodeInvalidArgument, "a field name is given twice")
		}
		seen[n] = true
	}
	return nil
}
