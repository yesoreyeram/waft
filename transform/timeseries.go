package transform

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/yesoreyeram/waft/frame"
)

// WideSpec describes the long frame that [ToWide] reads.
type WideSpec struct {
	// Time is the Time field. Rows with a null time are skipped and
	// counted in a [ReasonNullTimeSkipped] reason.
	Time string
	// Labels are the String fields whose values name a series, for
	// example "host" and "region". With no labels there is one series.
	Labels []string
	// Values are the fields holding the measurements; at least one.
	Values []string
}

// ToWide turns a long time series frame (one row per time and series) into
// a wide one (one row per time, one field per series and value field).
//
// The result has the time field, non-nullable, with one row per distinct
// instant in ascending order (the first row's time value is kept), then
// for each series in order of first appearance, one nullable field per
// value field. Its metadata is the value field's, with the most sensitive
// classification of the value field and the labels
// ([frame.MoreSensitive]), since its name holds label values. A field is named after the value field and the series
// labels in Prometheus style, value{host="a",region="b"}; a null label is
// left out, and with no labels the field keeps the value field's name. Two
// result fields with the same name are an error ([CodeInvalidArgument]). A
// time at which a series has no row holds [frame.Missing].
//
// Two rows with the same instant and series are an error
// ([CodeDuplicatePoint]). At most [Limits.MaxGroups] series and
// [Limits.MaxFields] result fields are allowed ([CodeGroupLimit],
// [CodeFieldLimit]). The result keeps f's status, reasons and lineage, with
// shape [frame.ShapeTimeSeriesWide].
func ToWide(ctx context.Context, f *frame.Frame, spec WideSpec, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if len(spec.Values) == 0 {
		return nil, errorf(CodeInvalidArgument, "ToWide: no value fields")
	}
	all := append(append([]string{spec.Time}, spec.Labels...), spec.Values...)
	cols, err := columns(f, all)
	if err != nil {
		return nil, err
	}
	timeCol, labelCols, valueCols := cols[0], cols[1:1+len(spec.Labels)], cols[1+len(spec.Labels):]
	if timeCol.kind != frame.Time {
		return nil, errorf(CodeTypeMismatch, "ToWide: time field %s has kind %s, want time", fieldNameOf(spec.Time, timeCol.fd.Meta().Classification), timeCol.kind)
	}
	for _, lc := range labelCols {
		if lc.kind != frame.String {
			return nil, errorf(CodeTypeMismatch, "ToWide: label field %s has kind %s, want string", fieldName(lc.fd), lc.kind)
		}
	}
	c := newConfig(opts)

	times := map[string]int{}  // instant key -> time index
	var timeRows []int         // first row of each time
	series := map[string]int{} // label key -> series index
	var seriesRows []int       // first row of each series
	points := map[[2]int]int{} // (time, series) -> row
	if len(spec.Labels) == 0 {
		// Without labels there is one series, whatever the rows hold, so its
		// value fields are kept even for an empty input. It counts against
		// MaxFields like any series.
		if n := 1 + len(valueCols); n > c.limits.MaxFields {
			return nil, errorf(CodeFieldLimit, "ToWide: more than %d fields", c.limits.MaxFields)
		}
		series[""] = 0
		seriesRows = append(seriesRows, 0)
	}
	skipped := 0
	var key []byte
	tc := []*column{timeCol}
	for r := range f.Len() {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		if timeCol.null(r) {
			skipped++
			continue
		}
		key = rowKey(key, tc, r)
		t, ok := times[string(key)]
		if !ok {
			t = len(timeRows)
			times[string(key)] = t
			timeRows = append(timeRows, r)
		}
		key = rowKey(key, labelCols, r)
		s, ok := series[string(key)]
		if !ok {
			if len(seriesRows) >= c.limits.MaxGroups {
				return nil, errorf(CodeGroupLimit, "ToWide: more than %d series", c.limits.MaxGroups)
			}
			if n := 1 + (len(seriesRows)+1)*len(valueCols); n > c.limits.MaxFields {
				return nil, errorf(CodeFieldLimit, "ToWide: more than %d fields", c.limits.MaxFields)
			}
			s = len(seriesRows)
			series[string(key)] = s
			seriesRows = append(seriesRows, r)
		}
		if prev, ok := points[[2]int{t, s}]; ok {
			return nil, errorf(CodeDuplicatePoint, "ToWide: rows %d and %d have the same time and series", prev, r)
		}
		points[[2]int{t, s}] = r
	}

	// A series field's name holds label values, so it is as sensitive as
	// the most sensitive label, whatever the value field says.
	var labelClass frame.Classification
	for _, lc := range labelCols {
		labelClass = frame.MoreSensitive(labelClass, lc.fd.Meta().Classification)
	}
	tfd := timeCol.fd
	defs := []frame.FieldDef{{Name: tfd.Name(), Type: frame.NonNull(frame.Time), Meta: tfd.Meta()}}
	// Generated names are charged to the byte limit as they are made, so
	// long label values cannot multiply into an unbounded amount of text.
	var nameBytes int64
	for _, sr := range seriesRows {
		for _, vc := range valueCols {
			m := vc.fd.Meta()
			m.Classification = frame.MoreSensitive(m.Classification, labelClass)
			name := seriesName(vc.fd.Name(), labelCols, sr)
			nameBytes += int64(len(name))
			if nameBytes > c.limits.MaxBytes {
				return nil, errorf(CodeFieldLimit, "ToWide: generated field names exceed %d bytes", c.limits.MaxBytes)
			}
			defs = append(defs, frame.FieldDef{
				Name: name,
				Type: frame.NullableOf(vc.kind),
				Meta: m,
			})
		}
	}
	// Field names hold label values: check them here, so no error quotes one.
	seen := make(map[string]bool, len(defs))
	for _, d := range defs {
		if seen[d.Name] {
			return nil, errorf(CodeInvalidArgument, "ToWide: two result fields would have the same name")
		}
		seen[d.Name] = true
	}
	meta := f.Meta()
	meta.Shape = frame.ShapeTimeSeriesWide
	if skipped > 0 {
		meta.Reasons = append(meta.Reasons, frame.Reason{
			Code:    ReasonNullTimeSkipped,
			Message: fmt.Sprintf("%d rows with a null time in field %s were skipped", skipped, fieldNameOf(spec.Time, timeCol.fd.Meta().Classification)),
			Count:   skipped,
		})
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	order := make([]int, len(timeRows)) // time indices by instant
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return timeCol.compare(timeRows[a], timeRows[b]) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out, err := newOutput(f.Name(), defs, meta, c.limits, len(order))
	if err != nil {
		return nil, err
	}
	row := make([]any, len(defs))
	for k, t := range order {
		if err := checkCtx(ctx, k); err != nil {
			return nil, err
		}
		row[0] = tfd.Value(timeRows[t])
		i := 1
		for s := range seriesRows {
			pr, ok := points[[2]int{t, s}]
			for _, vc := range valueCols {
				if ok {
					row[i] = cell(vc.fd, pr)
				} else {
					row[i] = frame.Missing
				}
				i++
			}
		}
		if ok, err := out.add(row...); err != nil {
			return nil, err
		} else if !ok {
			break
		}
	}
	return out.build()
}

// seriesName names the wide field of value field name for the series of
// row r: name{label="value",...}, leaving out null labels.
func seriesName(name string, labels []*column, r int) string {
	var b strings.Builder
	b.WriteString(name)
	n := 0
	for _, lc := range labels {
		if lc.null(r) {
			continue
		}
		if n == 0 {
			b.WriteByte('{')
		} else {
			b.WriteByte(',')
		}
		b.WriteString(lc.fd.Name())
		b.WriteByte('=')
		b.WriteString(strconv.Quote(lc.s[r]))
		n++
	}
	if n > 0 {
		b.WriteByte('}')
	}
	return b.String()
}

// LongSpec describes the wide frame that [ToLong] reads.
type LongSpec struct {
	// Time is the Time field. It is copied to every row.
	Time string
	// Fields are the value fields; empty means every field but Time. They
	// must have one kind, or mix Int64 and Float64 (read as Float64).
	Fields []string
	// Series names the result field that holds each value's field name;
	// default "series".
	Series string
	// Value names the result field that holds the values; default "value".
	Value string
}

// ToLong turns a wide frame (one field per series) into a long one: for
// each input row and each value field in order, one row with the time, the
// value field's name and its value. Null and missing values are left out,
// so the value field is non-nullable.
//
// The result keeps f's status, reasons and lineage, with shape
// [frame.ShapeTimeSeriesLong]. Its value field takes the metadata of the
// first value field, with the most sensitive classification of all of them
// ([frame.MoreSensitive]); the series field, which holds their names, gets
// that classification too.
func ToLong(ctx context.Context, f *frame.Frame, spec LongSpec, opts ...Option) (*frame.Frame, error) {
	if err := checkFrame(f); err != nil {
		return nil, err
	}
	if spec.Series == "" {
		spec.Series = "series"
	}
	if spec.Value == "" {
		spec.Value = "value"
	}
	tfd, err := lookup(f, spec.Time)
	if err != nil {
		return nil, err
	}
	if k := tfd.Type().Kind; k != frame.Time {
		return nil, errorf(CodeTypeMismatch, "ToLong: time field %s has kind %s, want time", fieldNameOf(spec.Time, tfd.Meta().Classification), k)
	}
	fields := spec.Fields
	if len(fields) == 0 {
		for _, fd := range f.Fields() {
			if fd.Name() != spec.Time {
				fields = append(fields, fd.Name())
			}
		}
	}
	if len(fields) == 0 {
		return nil, errorf(CodeInvalidArgument, "ToLong: no value fields")
	}
	if slices.Contains(fields, spec.Time) {
		return nil, errorf(CodeInvalidArgument, "ToLong: time field %s is also a value field", fieldNameOf(spec.Time, tfd.Meta().Classification))
	}
	if err := distinct([]string{spec.Time, spec.Series, spec.Value}); err != nil {
		return nil, err
	}
	cols, err := columns(f, fields)
	if err != nil {
		return nil, err
	}
	kind := cols[0].kind
	meta0 := cols[0].fd.Meta()
	for i, vc := range cols[1:] {
		switch {
		case vc.kind == kind:
		case isNumber(vc.kind) && isNumber(kind):
			kind = frame.Float64
		default:
			// Field names may be generated from label values, so the error
			// gives positions only.
			return nil, errorf(CodeTypeMismatch, "ToLong: value field %d has kind %s, value field 0 has kind %s",
				i+1, vc.kind, cols[0].kind)
		}
		meta0.Classification = frame.MoreSensitive(meta0.Classification, vc.fd.Meta().Classification)
	}
	c := newConfig(opts)
	defs := []frame.FieldDef{
		{Name: tfd.Name(), Type: tfd.Type(), Meta: tfd.Meta()},
		// The series cells are the value fields' names, which may hold
		// label values (see [ToWide]): they keep the classification.
		{Name: spec.Series, Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Role: frame.RoleDimension, Classification: meta0.Classification}},
		{Name: spec.Value, Type: frame.NonNull(kind), Meta: meta0},
	}
	meta := f.Meta()
	meta.Shape = frame.ShapeTimeSeriesLong
	out, err := newOutput(f.Name(), defs, meta, c.limits, min(f.Len(), c.limits.MaxRows))
	if err != nil {
		return nil, err
	}
	emitted := 0 // one input row can produce many output rows
	for r := range f.Len() {
		if err := checkCtx(ctx, r); err != nil {
			return nil, err
		}
		t := cell(tfd, r)
		for i, vc := range cols {
			if vc.null(r) {
				continue
			}
			if err := checkCtx(ctx, emitted); err != nil {
				return nil, err
			}
			emitted++
			var v any
			if kind == frame.Float64 {
				v = vc.float(r)
			} else {
				v = vc.fd.Value(r)
			}
			if ok, err := out.add(t, fields[i], v); err != nil {
				return nil, err
			} else if !ok {
				return out.build()
			}
		}
	}
	return out.build()
}

func isNumber(k frame.Kind) bool { return k == frame.Int64 || k == frame.Float64 }
