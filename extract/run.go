package extract

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// vkind is the kind of a decoded value, before it is converted to a column
// type.
type vkind uint8

const (
	vMissing   vkind = iota // absent
	vNull                   // JSON null
	vText                   // text from a text format (CSV, regex, logfmt)
	vBool                   // JSON boolean; s is "true" or "false"
	vNumber                 // JSON number; s is its text
	vString                 // JSON string
	vComposite              // JSON object or array, in c
	vCell                   // converted to its declared column type: c is the cell (nil for null)
)

// value is one decoded value.
type value struct {
	kind vkind
	s    string
	c    any // *object, []any, or the cell of a vCell
}

// heldCellBytes is the in-memory size of a value on 64-bit platforms. The
// records held while reading count it per cell, plus text, toward
// MaxFrameBytes; it is more than any frame slot (at most 24 bytes plus one
// for validity), so a frame built from them fits the same budget.
const heldCellBytes = 40

// member is a key and its value in a record.
type member struct {
	key string
	v   value
}

// source is one decoded record.
type source interface {
	// get returns the value of the column's key, or a missing value.
	get(c *column) value
	// members returns the record's top-level keys and values in order, or
	// an error message (no payload text) if the record has none.
	members() ([]member, string)
}

// kvSource is a record of a text format: keys and their text values.
type kvSource struct {
	keys  []string
	vals  []value
	index map[string]int
}

func (s kvSource) get(c *column) value {
	if i, ok := s.index[c.path]; ok {
		return s.vals[i]
	}
	return value{}
}

func (s kvSource) members() ([]member, string) {
	m := make([]member, len(s.keys))
	for i, k := range s.keys {
		m[i] = member{k, s.vals[i]}
	}
	return m, ""
}

// record is one accepted record: its input row number (from 1) and its
// values by column index; columns past len(vals) are missing.
type record struct {
	row  int
	vals []value
}

func (r record) at(i int) value {
	if i < len(r.vals) {
		return r.vals[i]
	}
	return value{}
}

// run is the state of one Extract call.
type run struct {
	ctx   context.Context
	x     *extractor
	cols  []column
	index map[string]int // inferred columns by key
	recs  []record
	row   int // records begun so far

	skipped, firstSkipped int             // lenient: malformed records
	dropped               map[string]bool // inferred columns beyond MaxColumns
	dropBytes             int64           // bytes held by dropped, charged to the frame budget
	invalid               []int           // lenient: values that did not convert, by column
	held                  int64           // estimated bytes of recs (see heldCellBytes)
	stop                  frame.Reason
	stopped               bool
}

func (x *extractor) newRun(ctx context.Context) *run {
	r := &run{ctx: ctx, x: x, cols: slices.Clone(x.cols)} // build sets inferred kinds
	if x.cols == nil {
		r.index = map[string]int{}
	}
	return r
}

// Extract implements [Extractor].
func (x *extractor) Extract(ctx context.Context, rd io.Reader) (*frame.Frame, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := x.newRun(ctx)
	lr := &limitedReader{ctx: ctx, r: rd, n: x.limits.MaxBytes}
	var err error
	switch x.format {
	case formatJSON:
		err = r.readJSON(lr)
	case formatNDJSON:
		err = r.readNDJSON(lr)
	case formatCSV:
		err = r.readCSV(lr)
	case formatRegex:
		err = r.readRegex(lr)
	default:
		err = r.readLogfmt(lr)
	}
	if cerr := ctx.Err(); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		l := x.limits
		switch {
		case errors.Is(err, errByteLimit):
			r.stopAt(frame.ReasonByteCap, fmt.Sprintf("payload byte limit %d reached", l.MaxBytes))
		case errors.Is(err, errRowLimit):
			r.stopAt(frame.ReasonRowCap, fmt.Sprintf("row limit %d reached", l.MaxRows))
		case errors.Is(err, errLineLimit):
			r.stopAt(ReasonLineCap, fmt.Sprintf("line limit %d bytes reached", l.MaxLineBytes))
		case errors.Is(err, errFrameLimit):
			r.stopAt(frame.ReasonByteCap, fmt.Sprintf("frame byte limit %d reached", l.MaxFrameBytes))
		case errors.Is(err, errDepthLimit):
			r.stopAt(ReasonDepthCap, fmt.Sprintf("depth limit %d reached", l.MaxDepth))
		default:
			return nil, err
		}
	}
	return r.build()
}

func (r *run) stopAt(code, msg string) {
	r.stopped = true
	r.stop = frame.Reason{Code: code, Message: msg}
}

// droppedEntryBytes is the estimated cost of one dropped key beyond its text:
// the map entry and its header.
const droppedEntryBytes = 48

// errRow is the row to report for an error: the current row, or row 1 when
// the error comes before the first record begins (rows are 1-based).
func (r *run) errRow() int {
	return max(r.row, 1)
}

// begin starts the next record. It returns errRowLimit when the frame is
// full, since a further record exists.
func (r *run) begin() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.full() {
		return errRowLimit
	}
	r.row++
	return nil
}

// full reports whether the frame has MaxRows rows.
func (r *run) full() bool { return len(r.recs) >= r.x.limits.MaxRows }

// malformed reports the current record as malformed: an error in strict
// mode, a skipped record in lenient mode. msg must not hold payload text.
func (r *run) malformed(msg string) error {
	if r.x.mode == Strict {
		return rowError(CodeSyntax, r.row, "", msg)
	}
	if r.skipped == 0 {
		r.firstSkipped = r.row
	}
	r.skipped++
	return nil
}

// declare adds inferred columns for keys known before any record (a CSV
// header, regex groups), so a payload without records keeps its columns.
func (r *run) declare(keys []string, origin func(string) string) {
	if r.index == nil {
		return
	}
	for _, k := range keys {
		r.column(k, origin)
	}
}

// column returns the index of the inferred column for key, adding it if
// there is room, or -1 after recording key as dropped.
func (r *run) column(key string, origin func(string) string) int {
	if i, ok := r.index[key]; ok {
		return i
	}
	if len(r.cols) >= r.x.limits.MaxColumns {
		if r.dropped == nil {
			r.dropped = map[string]bool{}
		}
		if !r.dropped[key] {
			r.dropped[key] = true
			r.dropBytes += int64(len(key)) + droppedEntryBytes
		}
		return -1
	}
	r.index[key] = len(r.cols)
	r.cols = append(r.cols, column{name: key, path: origin(key)})
	return len(r.cols) - 1
}

func keyPath(k string) string { return k }

// add accepts a record. It returns errFrameLimit, without adding it, when
// the record would take the records held past MaxFrameBytes.
func (r *run) add(src source) error {
	rec := record{row: r.row}
	if r.index == nil {
		rec.vals = make([]value, len(r.cols))
		for i := range r.cols {
			rec.vals[i] = src.get(&r.cols[i])
		}
		return r.admit(rec, 0)
	}
	ms, msg := src.members()
	if msg != "" {
		return r.malformed(msg)
	}
	for n, m := range ms {
		if m.key == "" || !utf8.ValidString(m.key) {
			return r.malformed(fmt.Sprintf("key %d is empty or not valid UTF-8", n+1))
		}
	}
	ncols := len(r.cols)
	for _, m := range ms {
		i := r.column(m.key, keyPath)
		if i < 0 {
			continue
		}
		for len(rec.vals) <= i {
			rec.vals = append(rec.vals, value{})
		}
		rec.vals[i] = m.v
	}
	err := r.admit(rec, len(r.cols)-ncols)
	if errors.Is(err, errFrameLimit) {
		// The record does not fit: it leaves no column behind.
		for _, c := range r.cols[ncols:] {
			delete(r.index, c.name)
		}
		r.cols = r.cols[:ncols]
	}
	return err
}

// errSkipRow reports a record the frame would refuse, which a lenient read
// drops. It is decided before the record is held, so it does not count
// toward the row limit.
var errSkipRow = errors.New("extract: row does not fit the frame")

// admit holds rec, and turns a lenient refusal into a skipped row.
func (r *run) admit(rec record, added int) error {
	err := r.keep(rec, added)
	if errors.Is(err, errSkipRow) {
		return r.malformed("row does not fit the frame rules")
	}
	return err
}

// keep checks rec against the byte budget and its columns, then holds it.
// A value of a typed column is converted now, so a bad value is reported
// at its row, before any later malformed record: an error in strict mode,
// a null counted as invalid in lenient mode. Text that is not valid UTF-8
// can only be a string, so it is checked now in inferred columns too.
//
// added is the number of columns this record adds. Every record held so far
// gets a cell in each of them, so that width is charged too.
func (r *run) keep(rec record, added int) error {
	// Every record holds a cell for each column, including the trailing
	// columns a short record leaves absent.
	size := int64(len(r.cols)) * heldCellBytes
	// Invalid counts wait until the record is accepted, so a record that is
	// skipped or refused leaves none behind.
	var invalid []int
	for i, v := range rec.vals {
		size += valueBytes(v, mayBeJSON(r.cols[i].kind))
	}
	size += int64(added) * int64(len(r.recs)) * heldCellBytes
	if r.held+r.dropBytes+size > r.x.limits.MaxFrameBytes {
		return errFrameLimit
	}
	strict := r.x.mode == Strict
	for i := range rec.vals {
		c, v := &r.cols[i], &rec.vals[i]
		if c.kind == frame.KindInvalid {
			if v.kind == vText && !utf8.ValidString(v.s) {
				if strict {
					return rowError(CodeValueInvalid, rec.row, c.path, "value does not convert to string")
				}
				invalid = append(invalid, i)
				*v = value{kind: vNull}
			}
			continue
		}
		// A JSON text that is valid but holds an unpaired surrogate escape is
		// refused by the frame. It is refused here, before the row is held.
		if c.kind == frame.JSON && v.kind == vText && json.Valid([]byte(v.s)) &&
			utf8.ValidString(v.s) && !pairedSurrogates([]byte(v.s)) {
			if strict {
				return rowError(CodeValueInvalid, rec.row, "", "row does not fit the frame rules")
			}
			return errSkipRow
		}
		cell, ok := convert(c.kind, *v)
		if !ok {
			if strict {
				return rowError(CodeValueInvalid, rec.row, c.path, "value does not convert to "+c.kind.String())
			}
			invalid = append(invalid, i)
			cell = nil
		}
		if (cell == nil || cell == frame.Missing) && !c.nullable && strict {
			return rowError(CodeValueInvalid, rec.row, c.path, "no value for a non-nullable column")
		}
		*v = value{kind: vCell, c: cell}
	}
	for _, i := range invalid {
		r.countInvalid(i)
	}
	r.held += size
	r.recs = append(r.recs, rec)
	return nil
}

// valueBytes is the retained size of a value's text. A composite JSON value
// keeps its contents in c, so its encoded size is charged instead.
//
// In a JSON column, a value is stored as its JSON encoding, which can be much
// longer than its text (escaping), so the encoding is charged there.
func valueBytes(v value, jsonCol bool) int64 {
	switch {
	case jsonCol && v.kind == vText:
		// The original text is retained until the frame is built, and the
		// canonical form may be shorter or longer: the larger is charged.
		return int64(max(len(v.s), canonicalJSONLen(v.s)))
	case v.kind == vComposite:
		// The decoded tree is retained as well as its encoding, so both are
		// charged: a composite can take much more memory than its text.
		return int64(len(appendJSON(nil, v))) + decodedBytes(v.c)
	case jsonCol && v.kind != vText:
		return int64(len(appendJSON(nil, v)))
	}
	return int64(len(v.s))
}

// decodedBytes estimates the memory of a decoded JSON tree: object and array
// headers, slots, keys and strings. It is deliberately generous.
func decodedBytes(x any) int64 {
	switch x := x.(type) {
	case *object:
		n := int64(64)
		for i, k := range x.keys {
			n += 32 + int64(len(k))
			n += decodedBytes(x.vals[i])
		}
		return n
	case []any:
		n := int64(24)
		for _, e := range x {
			n += 16 + decodedBytes(e)
		}
		return n
	case string:
		return 16 + int64(len(x))
	}
	return 16
}

// mayBeJSON reports whether a column may hold JSON: a JSON column, or an
// inferred one, which becomes JSON if a value later needs it. Values in such a
// column are charged by their JSON encoding, since that is what they may take.
func mayBeJSON(k frame.Kind) bool {
	return k == frame.JSON || k == frame.KindInvalid
}

// canonicalJSONLen is the stored size of the valid JSON text s in the form a
// frame keeps it: whitespace outside strings is dropped, and <, >, &, U+2028
// and U+2029 take six bytes each. It mirrors the frame's own measure, so
// text JSON is charged for what it will occupy.
func canonicalJSONLen(s string) int {
	n := 0
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case !inString:
			switch c {
			case ' ', '\t', '\n', '\r':
				continue
			case '"':
				inString = true
			}
			n++
		case escaped:
			escaped = false
			n++
		case c == '\\':
			escaped = true
			n++
		case c == '"':
			inString = false
			n++
		case c == '<' || c == '>' || c == '&':
			n += 6
		case c == 0xE2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xA8 || s[i+2] == 0xA9):
			n += 6
			i += 2
		default:
			n++
		}
	}
	return n
}

func (r *run) countInvalid(i int) {
	for len(r.invalid) <= i {
		r.invalid = append(r.invalid, 0)
	}
	r.invalid[i]++
}

// build converts the records into a frame.
func (r *run) build() (*frame.Frame, error) {
	defs := make([]frame.FieldDef, len(r.cols))
	for i := range r.cols {
		c := &r.cols[i]
		if c.kind == frame.KindInvalid {
			t := r.infer(i)
			c.kind, c.nullable = t.Kind, t.Nullable || c.nullable
		}
		defs[i] = frame.FieldDef{
			Name: c.name,
			Type: frame.Type{Kind: c.kind, Nullable: c.nullable},
			Meta: frame.FieldMeta{Origin: c.path},
		}
	}
	opts := []frame.Option{
		frame.WithName(r.x.name),
		frame.WithCapacity(len(r.recs)),
		frame.WithLimits(frame.Limits{MaxBytes: r.x.limits.MaxFrameBytes}),
	}
	lenient := r.x.mode == Lenient
	if lenient {
		opts = append(opts, frame.Lenient())
	}
	b, err := frame.NewBuilder(defs, opts...)
	if err != nil { // names were checked; unreachable in practice
		return nil, faults.Wrap(err, faults.Invalid, CodeSyntax, publicMessage(CodeSyntax))
	}
	vals := make([]any, len(r.cols))
	widened := false // a null reached a declared non-nullable column (lenient)
	for n, rec := range r.recs {
		if n%1024 == 0 {
			if err := r.ctx.Err(); err != nil {
				return nil, err
			}
		}
		for i := range r.cols {
			c := &r.cols[i]
			// Typed values were converted and checked while reading (see
			// keep), and an inferred kind accepts every value it was
			// inferred from, so this conversion does not fail.
			cell, ok := convert(c.kind, rec.at(i))
			if !ok {
				cell = nil // defensive: the builder then rejects or widens the row
			}
			if cell == nil && lenient && !c.nullable {
				widened = true
			}
			vals[i] = cell
		}
		if err := b.AppendRow(vals...); err != nil {
			if errors.Is(err, frame.ErrTruncated) {
				break
			}
			// The frame refused a converted value (for example a JSON
			// text with an unpaired surrogate escape).
			if !lenient {
				return nil, rowError(CodeValueInvalid, rec.row, "", "row does not fit the frame rules")
			}
			r.row = rec.row
			_ = r.malformed("")
		}
	}

	m := &b.Meta
	if widened {
		// The frame adds the nullability_widened reason; the status must
		// say the data is partial too.
		m.Status = frame.Worse(m.Status, frame.StatusPartial)
	}
	partial := func(code, msg string, count int) {
		m.Status = frame.Worse(m.Status, frame.StatusPartial)
		m.Reasons = append(m.Reasons, frame.Reason{Code: code, Message: msg, Count: count})
	}
	if r.stopped {
		m.Status = frame.Worse(m.Status, frame.StatusTruncated)
		m.Reasons = append(m.Reasons, r.stop)
	}
	if len(r.dropped) > 0 {
		m.Status = frame.Worse(m.Status, frame.StatusTruncated)
		m.Reasons = append(m.Reasons, frame.Reason{
			Code:    ReasonColumnCap,
			Message: fmt.Sprintf("columns beyond the limit of %d were dropped", r.x.limits.MaxColumns),
			Count:   len(r.dropped),
		})
	}
	if r.skipped > 0 {
		partial(ReasonRecordSkipped, fmt.Sprintf("malformed records skipped, the first at row %d", r.firstSkipped), r.skipped)
	}
	for i, n := range r.invalid { // lenient: counted while reading
		if n > 0 {
			partial(ReasonValueInvalid, fmt.Sprintf("column %q: values that do not convert to %s stored as null", r.cols[i].name, r.cols[i].kind), n)
		}
	}
	return b.Build()
}

// infer returns the type of inferred column i from its values.
func (r *run) infer(i int) frame.Type {
	var (
		n                          [vCell + 1]int
		nulls, empty               bool
		tBool, tInt, tFloat, tTime = true, true, true, true // every non-empty text is one
		jInt, jFloat, jTime        = true, true, true       // every JSON number or string is one
	)
	for _, rec := range r.recs {
		v := rec.at(i)
		switch v.kind {
		case vMissing, vNull:
			nulls = true
			continue
		case vText:
			if v.s == "" {
				empty = true
				continue
			}
			tBool = tBool && isBoolText(v.s)
			tInt = tInt && isIntText(v.s)
			tFloat = tFloat && isFloatText(v.s)
			tTime = tTime && isTime(v.s)
		case vNumber:
			_, err := strconv.ParseInt(v.s, 10, 64)
			jInt = jInt && err == nil
			_, err = strconv.ParseFloat(v.s, 64)
			jFloat = jFloat && err == nil
		case vString:
			jTime = jTime && isTime(v.s)
		}
		n[v.kind]++
	}
	kinds := 0
	for _, c := range n {
		if c > 0 {
			kinds++
		}
	}
	text := r.x.format != formatJSON && r.x.format != formatNDJSON
	switch {
	case n[vText] > 0:
		k := frame.String
		switch {
		case tBool:
			k = frame.Bool
		case tInt:
			k = frame.Int64
		case tFloat:
			k = frame.Float64
		case tTime:
			k = frame.Time
		}
		return frame.Type{Kind: k, Nullable: nulls || empty && k != frame.String}
	case kinds == 0 && (text || empty):
		return frame.Type{Kind: frame.String, Nullable: nulls}
	case kinds == 0:
		return frame.Type{Kind: frame.JSON, Nullable: nulls}
	case kinds > 1:
		return frame.Type{Kind: frame.JSON, Nullable: nulls}
	case n[vBool] > 0:
		return frame.Type{Kind: frame.Bool, Nullable: nulls}
	case n[vNumber] > 0 && jInt:
		return frame.Type{Kind: frame.Int64, Nullable: nulls}
	case n[vNumber] > 0 && jFloat:
		return frame.Type{Kind: frame.Float64, Nullable: nulls}
	case n[vString] > 0 && jTime:
		return frame.Type{Kind: frame.Time, Nullable: nulls}
	case n[vString] > 0:
		return frame.Type{Kind: frame.String, Nullable: nulls}
	}
	return frame.Type{Kind: frame.JSON, Nullable: nulls} // objects, arrays, numbers beyond float64
}

// isBoolText reports whether s is a boolean word strconv.ParseBool accepts
// (not "1", "0", "t" or "f", which are more likely numbers or letters).
func isBoolText(s string) bool {
	switch s {
	case "true", "TRUE", "True", "false", "FALSE", "False":
		return true
	}
	return false
}

// isIntText reports whether s is a decimal int64 without leading zeros, so
// identifiers such as "007" stay strings.
func isIntText(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil && !leadingZero(s)
}

// isFloatText reports whether s is a finite decimal number, without
// leading zeros, made only of digits, signs, "." and exponents (so "NaN",
// "Inf" and hexadecimal stay strings).
func isFloatText(s string) bool {
	if leadingZero(s) || strings.Trim(s, "0123456789+-.eE") != "" || strings.Trim(s, "+-.eE") == "" {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

func leadingZero(s string) bool {
	s = strings.TrimLeft(s, "+-")
	return len(s) > 1 && s[0] == '0' && s[1] >= '0' && s[1] <= '9'
}

func isTime(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

// convert converts v to a cell of kind k: a Go value of the kind, nil for
// null or frame.Missing. ok is false if v does not convert. An empty text
// is null in every kind except String.
func convert(k frame.Kind, v value) (cell any, ok bool) {
	switch {
	case v.kind == vCell:
		return v.c, true
	case v.kind == vMissing:
		return frame.Missing, true
	case v.kind == vNull, v.kind == vText && v.s == "" && k != frame.String:
		return nil, true
	}
	text := v.kind == vText || v.kind == vString
	var err error
	switch k {
	case frame.Bool:
		if v.kind == vBool || v.kind == vText {
			cell, err = strconv.ParseBool(v.s)
			return cell, err == nil
		}
	case frame.Int64:
		if v.kind == vNumber || v.kind == vText {
			cell, err = strconv.ParseInt(v.s, 10, 64)
			return cell, err == nil
		}
	case frame.Float64:
		if v.kind == vNumber || v.kind == vText {
			cell, err = strconv.ParseFloat(v.s, 64)
			return cell, err == nil
		}
	case frame.String:
		if v.kind != vComposite {
			return v.s, utf8.ValidString(v.s)
		}
	case frame.Time:
		if text {
			cell, err = time.Parse(time.RFC3339, v.s)
			return cell, err == nil
		}
	case frame.Duration:
		if text {
			cell, err = time.ParseDuration(v.s)
			return cell, err == nil
		}
		if v.kind == vNumber {
			n, err := strconv.ParseInt(v.s, 10, 64)
			return time.Duration(n), err == nil
		}
	case frame.Bytes:
		if text {
			cell, err = base64.StdEncoding.DecodeString(v.s)
			return cell, err == nil
		}
	case frame.JSON:
		if v.kind == vText {
			// JSON null is a null value, not a JSON document, so a non-nullable
			// column rejects it at its row.
			if strings.Trim(v.s, " \t\r\n") == "null" {
				return nil, true
			}
			ok := json.Valid([]byte(v.s)) && utf8.ValidString(v.s) && pairedSurrogates([]byte(v.s))
			return json.RawMessage(v.s), ok
		}
		return json.RawMessage(appendJSON(nil, v)), true
	}
	return nil, false
}

// pairedSurrogates reports whether every \u escape of a UTF-16 surrogate in
// valid JSON text is a high surrogate directly followed by a low one, the
// rule the frame applies to JSON values. An unpaired escape is rejected here,
// so no row is later dropped for it.
func pairedSurrogates(raw []byte) bool {
	for i := 0; i < len(raw); {
		if raw[i] != '\\' || i+1 >= len(raw) || raw[i+1] != 'u' {
			if raw[i] == '\\' {
				i += 2 // an escaped backslash or other escape, not \u
			} else {
				i++
			}
			continue
		}
		u, ok := hex4(raw, i+2)
		if !ok {
			return false
		}
		switch {
		case u >= 0xDC00 && u <= 0xDFFF:
			return false
		case u >= 0xD800 && u <= 0xDBFF:
			lo, ok := hex4(raw, i+8)
			if !ok || i+7 >= len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' || lo < 0xDC00 || lo > 0xDFFF {
				return false
			}
			i += 12
		default:
			i += 6
		}
	}
	return true
}

// hex4 reads the four hex digits at raw[i:i+4].
func hex4(raw []byte, i int) (int, bool) {
	if i+4 > len(raw) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(raw[i:i+4]), 16, 16)
	return int(n), err == nil
}
