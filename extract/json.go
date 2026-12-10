package extract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"unicode/utf8"

	"github.com/yesoreyeram/waft/faults"
)

// object is a decoded JSON object that keeps its key order.
type object struct {
	keys  []string
	vals  []any
	index map[string]int // built once the object has more than smallObject keys
}

const smallObject = 16

func (o *object) find(key string) (int, bool) {
	if o.index != nil {
		i, ok := o.index[key]
		return i, ok
	}
	for i, k := range o.keys {
		if k == key {
			return i, true
		}
	}
	return 0, false
}

// add adds a member and reports false if key is a duplicate.
func (o *object) add(key string, v any) bool {
	if _, dup := o.find(key); dup {
		return false
	}
	o.keys = append(o.keys, key)
	o.vals = append(o.vals, v)
	if o.index != nil {
		o.index[key] = len(o.keys) - 1
	} else if len(o.keys) > smallObject {
		o.index = make(map[string]int, len(o.keys))
		for i, k := range o.keys {
			o.index[k] = i
		}
	}
	return true
}

// jsonValue converts a decoded JSON value to a value.
func jsonValue(v any) value {
	switch x := v.(type) {
	case nil:
		return value{kind: vNull}
	case bool:
		if x {
			return value{kind: vBool, s: "true"}
		}
		return value{kind: vBool, s: "false"}
	case json.Number:
		return value{kind: vNumber, s: string(x)}
	case string:
		return value{kind: vString, s: x}
	}
	return value{kind: vComposite, c: v}
}

// jsonSource is a record of a JSON format.
type jsonSource struct{ v any }

func (s jsonSource) get(c *column) value {
	v := s.v
	for _, seg := range c.segs {
		switch x := v.(type) {
		case *object:
			i, ok := x.find(seg.key)
			if seg.index >= 0 || !ok {
				return value{}
			}
			v = x.vals[i]
		case []any:
			if seg.index < 0 || seg.index >= len(x) {
				return value{}
			}
			v = x[seg.index]
		default:
			return value{}
		}
	}
	return jsonValue(v)
}

func (s jsonSource) members() ([]member, string) {
	o, ok := s.v.(*object)
	if !ok {
		return nil, "record is not an object"
	}
	m := make([]member, len(o.keys))
	for i, k := range o.keys {
		m[i] = member{k, jsonValue(o.vals[i])}
	}
	return m, ""
}

// appendJSON appends v as JSON text, keeping object key order.
func appendJSON(b []byte, v value) []byte {
	switch v.kind {
	case vNull:
		return append(b, "null"...)
	case vBool, vNumber:
		return append(b, v.s...)
	case vString:
		q, _ := json.Marshal(v.s) // a string always marshals
		return append(b, q...)
	}
	switch x := v.c.(type) {
	case *object:
		b = append(b, '{')
		for i, k := range x.keys {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendJSON(b, value{kind: vString, s: k})
			b = append(b, ':')
			b = appendJSON(b, jsonValue(x.vals[i]))
		}
		return append(b, '}')
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendJSON(b, jsonValue(e))
		}
		return append(b, ']')
	}
	return append(b, "null"...)
}

// jsonReader decodes JSON values token by token, so it can stop at a depth
// limit and stream the elements of a large array.
type jsonReader struct {
	dec      *json.Decoder
	maxDepth int
	dup      bool  // a duplicate key was seen since the last reset
	left     int64 // bytes the current record may still take; see charge
}

func newJSONReader(r io.Reader, maxDepth int) *jsonReader {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return &jsonReader{dec: dec, maxDepth: maxDepth, left: math.MaxInt64}
}

// charge takes n bytes from the current record's budget as its value is
// decoded, so a record past MaxFrameBytes stops before its storage grows. The
// costs are lower bounds of decodedBytes for the same value, so a record that
// fits here is never refused by the record check for being too large.
func (j *jsonReader) charge(n int64) error {
	j.left -= n
	if j.left < 0 {
		return errFrameLimit
	}
	return nil
}

// value reads one value; depth is the nesting depth of its container.
func (j *jsonReader) value(depth int) (any, error) {
	tok, err := j.dec.Token()
	if err != nil {
		return nil, err
	}
	return j.from(tok, depth, true)
}

// recordValue reads one record. The record's own container and its keys are
// not held as a value (its fields become cells), so only what is inside them
// is charged.
func (j *jsonReader) recordValue(depth int) (any, error) {
	tok, err := j.dec.Token()
	if err != nil {
		return nil, err
	}
	return j.from(tok, depth, false)
}

// from finishes reading the value that starts with tok. charged says whether
// the value itself is held as one cell, so its container and keys count.
func (j *jsonReader) from(tok json.Token, depth int, charged bool) (any, error) {
	d, ok := tok.(json.Delim)
	if !ok {
		// A string is held as its bytes, so they are charged, as decodedBytes
		// charges them for a value inside a cell.
		if s, isStr := tok.(string); isStr {
			if err := j.charge(int64(len(s))); err != nil {
				return nil, err
			}
		}
		return tok, nil
	}
	depth++
	if depth > j.maxDepth {
		return nil, errDepthLimit
	}
	if d == '{' {
		if charged {
			if err := j.charge(64); err != nil {
				return nil, err
			}
		}
		o := &object{}
		for j.dec.More() {
			kt, err := j.dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := kt.(string) // json.Decoder only returns strings in key position
			if charged {
				if err := j.charge(32 + int64(len(key))); err != nil {
					return nil, err
				}
			}
			v, err := j.value(depth)
			if err != nil {
				return nil, err
			}
			if !o.add(key, v) {
				j.dup = true
			}
		}
		_, err := j.dec.Token() // }
		return o, err
	}
	if charged {
		if err := j.charge(24); err != nil {
			return nil, err
		}
	}
	a := []any{}
	for j.dec.More() {
		if err := j.charge(16); err != nil {
			return nil, err
		}
		v, err := j.value(depth)
		if err != nil {
			return nil, err
		}
		a = append(a, v)
	}
	_, err := j.dec.Token() // ]
	return a, err
}

// skip reads and discards one value; depth is the nesting depth of its
// container.
func (j *jsonReader) skip(depth int) error {
	for open := 0; ; {
		tok, err := j.dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			open++
			if depth+open > j.maxDepth {
				return errDepthLimit
			}
		case json.Delim('}'), json.Delim(']'):
			open--
		}
		if open == 0 {
			return nil
		}
	}
}

// jsonError turns a decoding error into an extraction error. Limits, the
// context and errors already classified pass through.
func (r *run) jsonError(err error, offset int64) error {
	var syn *json.SyntaxError
	var rf readFailure
	var raw errRawText
	switch {
	case errors.As(err, &rf):
		// The caller's reader failed. Its own faults keep their text but are
		// reported as a read failure, not passed through with their code.
		return readError(rf.err)
	case errors.As(err, &raw):
		return rowError(CodeSyntax, r.row, "", raw.msg)
	case errors.Is(err, errByteLimit), errors.Is(err, errDepthLimit), errors.Is(err, errRowLimit),
		errors.Is(err, errLineLimit), errors.Is(err, errFrameLimit), r.ctx.Err() != nil:
		return err
	case errors.As(err, &syn):
		return rowError(CodeSyntax, r.row, "", fmt.Sprintf("malformed JSON at byte %d", syn.Offset))
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return rowError(CodeSyntax, r.row, "", fmt.Sprintf("unexpected end of JSON at byte %d", offset))
	}
	if _, ok := faults.As(err); ok {
		return err
	}
	return readError(err)
}

// readFailure marks an error returned by the caller's reader, so it can be
// told apart from errors the decoder and the limits produce.
type readFailure struct{ err error }

func (e readFailure) Error() string { return e.err.Error() }
func (e readFailure) Unwrap() error { return e.err }

// failingReader marks reads that failed in the caller's reader. Limit
// errors pass through unmarked.
type failingReader struct{ r io.Reader }

func (f failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF && !errors.Is(err, errByteLimit) {
		err = readFailure{err}
	}
	return n, err
}

// readJSON reads one JSON document and the records at the root path.
func (r *run) readJSON(rd io.Reader) error {
	// Input must reach the decoder unchanged: json.Decoder would replace
	// invalid UTF-8, and in strict mode lone surrogates, with U+FFFD.
	src := &rawChecker{r: failingReader{rd}, surrogates: r.x.mode != Lenient}
	j := newJSONReader(src, r.x.limits.MaxDepth)
	found := false
	if err := r.walk(j, r.x.root, 0, &found); err != nil {
		return r.jsonError(err, j.dec.InputOffset())
	}
	if _, err := j.dec.Token(); err != io.EOF {
		if err == nil {
			return rowError(CodeSyntax, r.row, "", fmt.Sprintf("data after the JSON document at byte %d", j.dec.InputOffset()))
		}
		return r.jsonError(err, j.dec.InputOffset())
	}
	if !found {
		return rowError(CodeValueInvalid, 0, formatPath(r.x.root), "root path not found")
	}
	return nil
}

// walk reads one value, descending into the root path segs. The value at
// the end of the path is read as records; everything else is skipped.
func (r *run) walk(j *jsonReader, segs []segment, depth int, found *bool) error {
	if len(segs) == 0 && !*found {
		*found = true
		return r.records(j, depth)
	}
	if *found {
		return j.skip(depth)
	}
	tok, err := j.dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil // a scalar on the path: not found
	}
	depth++
	if depth > j.maxDepth {
		return errDepthLimit
	}
	seg := segs[0]
	for i := 0; j.dec.More(); i++ {
		match := false
		if d == '{' {
			kt, err := j.dec.Token()
			if err != nil {
				return err
			}
			key, _ := kt.(string)
			match = seg.index < 0 && key == seg.key
		} else {
			match = seg.index == i
		}
		if match && !*found {
			err = r.walk(j, segs[1:], depth, found)
		} else {
			err = j.skip(depth)
		}
		if err != nil {
			return err
		}
	}
	_, err = j.dec.Token() // } or ]
	return err
}

// records reads the value at the root path: the elements of an array, or
// one record.
func (r *run) records(j *jsonReader, depth int) error {
	tok, err := j.dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('[') {
		if err := r.begin(); err != nil {
			return err
		}
		j.left = r.x.limits.MaxFrameBytes - r.held - int64(len(r.cols))*heldCellBytes
		v, err := j.from(tok, depth, false)
		if err != nil {
			return err
		}
		return r.jsonRecord(j, v)
	}
	if depth+1 > j.maxDepth {
		return errDepthLimit
	}
	for j.dec.More() {
		if err := r.begin(); err != nil {
			return err
		}
		j.dup = false
		j.left = r.x.limits.MaxFrameBytes - r.held - int64(len(r.cols))*heldCellBytes
		v, err := j.recordValue(depth + 1)
		if err != nil {
			return err
		}
		if err := r.jsonRecord(j, v); err != nil {
			return err
		}
	}
	_, err = j.dec.Token() // ]
	return err
}

func (r *run) jsonRecord(j *jsonReader, v any) error {
	if j.dup {
		return r.malformed("duplicate key")
	}
	return r.add(jsonSource{v})
}

// readNDJSON reads one JSON value per line.
func (r *run) readNDJSON(rd io.Reader) error {
	lines := newLineReader(rd, r.x.limits.MaxLineBytes)
	for {
		line, err := lines.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return lineError(err)
		}
		// Only JSON whitespace is blank. A line of Unicode whitespace such as
		// U+00A0 is not JSON and must be refused, not dropped.
		if len(bytes.Trim(line, " \t\r\n")) == 0 {
			continue
		}
		if err := r.begin(); err != nil {
			return err
		}
		// encoding/json would replace a lone surrogate escape with U+FFFD, so
		// the value would not be what the text says. The frame refuses such
		// values, and so does the reader.
		// Invalid UTF-8 would be replaced with U+FFFD the same way, so it is
		// refused too, as the frame and CSV readers refuse it.
		if !utf8.Valid(line) || (json.Valid(line) && !pairedSurrogates(line)) {
			if err := r.malformed("a value is not valid UTF-8 or holds an unpaired surrogate escape"); err != nil {
				return err
			}
			continue
		}
		j := newJSONReader(bytes.NewReader(line), r.x.limits.MaxDepth)
		j.left = r.x.limits.MaxFrameBytes - r.held - int64(len(r.cols))*heldCellBytes
		v, err := j.recordValue(0)
		if err == nil {
			_, err = j.dec.Token()
			if err == nil {
				err = r.malformed("data after the JSON value")
				if err != nil {
					return err
				}
				continue
			}
			if err == io.EOF {
				err = nil
			}
		}
		switch {
		case errors.Is(err, errDepthLimit), errors.Is(err, errFrameLimit):
			return err
		case err != nil:
			if err := r.malformed("malformed JSON"); err != nil {
				return err
			}
		default:
			if err := r.jsonRecord(j, v); err != nil {
				return err
			}
		}
	}
}

// lineError passes limits and the context's error through and wraps the
// reader's errors.
func lineError(err error) error {
	if errors.Is(err, errByteLimit) || errors.Is(err, errLineLimit) ||
		errors.Is(err, errRowLimit) || errors.Is(err, errDepthLimit) {
		return err
	}
	return readError(err)
}
