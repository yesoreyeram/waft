// Package jsonata extracts frames from a JSON payload with a JSONata
// expression. The expression selects or reshapes the records; the result
// is then turned into a frame by [extract.NewNDJSON], so column typing,
// strict and lenient modes, and the frame limits behave exactly as they do
// for the other extractors.
//
// The expression must return an object (one record), an array of objects
// (one record each), or nothing (no records). Anything else is an error.
// Columns read the top-level keys of those records.
//
// Evaluation is the JSONata library's job (see docs/adr/0004). The library
// has no cancellation, so [Options.Timeout] is enforced by abandoning the
// evaluation, not stopping it: see the package's Known limits.
//
// # Known limits
//
//   - Evaluations run one at a time in the process. jsonata-go v1.5.4
//     writes shared state during evaluation, so parallel evaluation is a
//     data race. Throughput is one expression at a time.
//   - An expression that does not finish keeps the evaluation slot and its
//     CPU until it does. A timeout frees the caller, not the slot, so one
//     runaway expression delays every JSONata extraction in the process.
//     Run untrusted expressions under a process or container CPU limit.
//   - The whole payload is read and decoded before evaluation, so
//     [extract.Limits.MaxBytes] and MaxDepth are errors here, not truncated
//     frames: JSONata cannot run on part of a document.
//   - Numbers decode to float64, so integers above 2^53 lose precision.
//   - Records are re-encoded with keys sorted, so inferred columns come in
//     name order.
//   - Conformance follows jsonata-js 1.5.4 as implemented by
//     github.com/blues/jsonata-go; newer JSONata features are missing.
package jsonata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	bj "github.com/blues/jsonata-go"
	"github.com/blues/jsonata-go/jtypes"

	"github.com/yesoreyeram/waft/extract"
	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// Error codes of this package. Errors from the record stage carry the
// codes of [extract]; the ones below are this package's own.
const (
	// CodeExpressionInvalid: the expression does not compile.
	CodeExpressionInvalid = "jsonata.expression_invalid"
	// CodeEvaluation: the expression failed on this payload.
	CodeEvaluation = "jsonata.evaluation_failed"
	// CodeTimeout: evaluation did not finish within [Options.Timeout].
	CodeTimeout = "jsonata.timeout"
	// CodeLimitExceeded: the payload is over MaxBytes or MaxDepth.
	CodeLimitExceeded = "jsonata.limit_exceeded"
	// CodeResultInvalid: the expression returned something other than
	// objects.
	CodeResultInvalid = "jsonata.result_invalid"
)

// DefaultTimeout bounds evaluation when [Options.Timeout] is zero.
const DefaultTimeout = 5 * time.Second

// Codes returns every error code this package can return, for
// documentation and tests.
func Codes() []string {
	return []string{
		extract.CodeSpecInvalid, extract.CodeSyntax, extract.CodeValueInvalid, extract.CodeReadFailed,
		CodeExpressionInvalid, CodeEvaluation, CodeTimeout, CodeLimitExceeded, CodeResultInvalid,
	}
}

// Options configure [New].
type Options struct {
	// Timeout bounds the evaluation of the expression on one payload. Zero
	// means [DefaultTimeout]; a negative value is invalid.
	Timeout time.Duration
}

type extractor struct {
	expr     *bj.Expr
	spec     extract.Spec
	timeout  time.Duration
	maxBytes int64
	maxDepth int
}

// New compiles expression and returns an extractor that runs it on each
// payload and builds the result with spec. The spec is validated here,
// with the same rules as [extract.NewNDJSON].
func New(expression string, spec extract.Spec, opts Options) (extract.Extractor, error) {
	if opts.Timeout < 0 {
		return nil, faults.New(faults.Invalid, extract.CodeSpecInvalid, "the timeout is negative")
	}
	if _, err := extract.NewNDJSON(spec); err != nil {
		return nil, err
	}
	// The library's compile error can quote the expression, so its text is
	// not returned.
	expr, err := bj.Compile(expression)
	if err != nil {
		return nil, faults.New(faults.Invalid, CodeExpressionInvalid, "the expression does not compile")
	}
	// The caller's Columns slice is copied, as extract's constructors do, so
	// a later change by the caller cannot alter this extractor.
	spec.Columns = slices.Clone(spec.Columns)
	x := &extractor{
		expr:     expr,
		spec:     spec,
		timeout:  opts.Timeout,
		maxBytes: spec.Limits.MaxBytes,
		maxDepth: spec.Limits.MaxDepth,
	}
	if x.timeout == 0 {
		x.timeout = DefaultTimeout
	}
	if x.maxBytes == 0 {
		x.maxBytes = extract.DefaultMaxBytes
	}
	if x.maxDepth == 0 {
		x.maxDepth = extract.DefaultMaxDepth
	}
	return x, nil
}

// Extract implements [extract.Extractor].
func (x *extractor) Extract(ctx context.Context, r io.Reader) (*frame.Frame, error) {
	// One byte past the limit shows the payload is too large. The limit is
	// saturated so that MaxBytes = math.MaxInt64 does not overflow.
	readLimit := x.maxBytes
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	raw, err := io.ReadAll(io.LimitReader(ctxReader{ctx, r}, readLimit))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		// The reader's error is not kept: its text can hold credentials or
		// response content.
		return nil, faults.New(faults.Retryable, extract.CodeReadFailed, "the payload could not be read")
	}
	if int64(len(raw)) > x.maxBytes {
		return nil, faults.New(faults.Limit, CodeLimitExceeded,
			fmt.Sprintf("the payload is larger than %d bytes", x.maxBytes))
	}
	if err := checkText(raw); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc, err := x.decode(raw)
	if err != nil {
		return nil, err
	}
	result, err := x.eval(ctx, doc)
	if err != nil {
		return nil, err
	}
	lines, err := recordLines(ctx, result, x.maxBytes)
	if err != nil {
		return nil, err
	}
	// The generated lines are already bounded by MaxBytes above, so the
	// record stage's own byte cap is set to their exact size. The other
	// record limits still apply.
	spec := x.spec
	spec.Limits.MaxBytes = max(int64(len(lines)), 1)
	records, err := extract.NewNDJSON(spec)
	if err != nil {
		return nil, err
	}
	return records.Extract(ctx, bytes.NewReader(lines))
}

// ctxReader stops reading once ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// checkText rejects payloads with invalid UTF-8 or unpaired surrogate
// escapes. The decoder would silently replace them.
func checkText(raw []byte) error {
	if !utf8.Valid(raw) {
		return faults.New(faults.Invalid, extract.CodeSyntax, "the payload is not valid UTF-8")
	}
	unpaired := faults.New(faults.Invalid, extract.CodeSyntax, "the payload has an unpaired surrogate escape")
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if raw[i+1] == '\\' { // an escaped backslash
			i++
			continue
		}
		if raw[i+1] != 'u' || i+6 > len(raw) {
			continue
		}
		cp, ok := hex4(raw[i+2 : i+6])
		if !ok {
			continue
		}
		switch {
		case cp >= 0xD800 && cp <= 0xDBFF:
			if i+12 <= len(raw) && raw[i+6] == '\\' && raw[i+7] == 'u' {
				if lo, ok := hex4(raw[i+8 : i+12]); ok && lo >= 0xDC00 && lo <= 0xDFFF {
					i += 11
					continue
				}
			}
			return unpaired
		case cp >= 0xDC00 && cp <= 0xDFFF:
			return unpaired
		}
		i += 5
	}
	return nil
}

func hex4(b []byte) (rune, bool) {
	var v rune
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			v = v<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			v = v<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			v = v<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return v, true
}

// decode parses one JSON value from raw and checks its nesting depth.
func (x *extractor) decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, faults.New(faults.Invalid, extract.CodeSyntax, "the payload is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, faults.New(faults.Invalid, extract.CodeSyntax, "the payload has data after the JSON value")
	}
	if depth(doc) > x.maxDepth {
		return nil, faults.New(faults.Limit, CodeLimitExceeded,
			fmt.Sprintf("the payload nests deeper than %d levels", x.maxDepth))
	}
	return doc, nil
}

// evalSlot serializes evaluations in the process. jsonata-go v1.5.4 writes
// shared state during evaluation (a built-in function's name is set on
// each call), so two evaluations in parallel race, even on different
// expressions. One slot is the only safe setting with this library.
var evalSlot = make(chan struct{}, 1)

var errPanic = errors.New("panic in the expression library")

// eval runs the expression on doc within the timeout. The timeout covers
// the wait for the slot too. An evaluation that outlives its timeout is
// not stopped: it keeps the slot until the library returns, and its result
// is dropped. A panic in the library is returned as an error instead of
// crashing the process.
func (x *extractor) eval(ctx context.Context, doc any) (any, error) {
	type outcome struct {
		v   any
		err error
	}
	timer := time.NewTimer(x.timeout)
	defer timer.Stop()
	select {
	case evalSlot <- struct{}{}:
		// Both cases may be ready when the context has ended; the slot is
		// not taken for an evaluation that will not be wanted.
		if err := ctx.Err(); err != nil {
			<-evalSlot
			return nil, err
		}
	case <-timer.C:
		return nil, faults.New(faults.Limit, CodeTimeout,
			fmt.Sprintf("the expression did not finish within %s", x.timeout))
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() { <-evalSlot }()
		defer func() {
			if p := recover(); p != nil {
				done <- outcome{err: errPanic}
			}
		}()
		v, err := x.expr.Eval(doc)
		done <- outcome{v: v, err: err}
	}()
	select {
	case o := <-done:
		if errors.Is(o.err, bj.ErrUndefined) || errors.Is(o.err, jtypes.ErrUndefined) {
			return nil, nil
		}
		if o.err != nil {
			// Library errors can quote payload values; only the code is returned.
			return nil, faults.New(faults.Invalid, CodeEvaluation, "the expression failed on this payload")
		}
		return o.v, nil
	case <-timer.C:
		return nil, faults.New(faults.Limit, CodeTimeout,
			fmt.Sprintf("the expression did not finish within %s", x.timeout))
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// topLevelItems returns the records of a result: the elements of any slice
// or array, whatever its element type, or the value itself.
func topLevelItems(v any) []any {
	if items, ok := v.([]any); ok {
		return items
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return []any{v}
	}
	items := make([]any, rv.Len())
	for i := range items {
		items[i] = rv.Index(i).Interface()
	}
	return items
}

// recordLines turns an evaluation result into NDJSON, one object per line.
// Nothing (undefined or null) means no records. Each record is written by
// encoder, which stops at limit bytes and checks the context as it goes, so
// memory stays bounded even when the result is large or shares subtrees.
func recordLines(ctx context.Context, v any, limit int64) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	items := topLevelItems(v)
	e := &encoder{ctx: ctx, limit: limit}
	for _, it := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if m, ok := it.(map[string]any); ok {
			if err := e.value(m); err != nil {
				return nil, err
			}
		} else {
			b, err := json.Marshal(it)
			if err != nil || len(b) == 0 || b[0] != '{' {
				return nil, faults.New(faults.Invalid, CodeResultInvalid,
					"the expression must return objects, not scalars or lists")
			}
			if err := e.put(b...); err != nil {
				return nil, err
			}
		}
		if err := e.put('\n'); err != nil {
			return nil, err
		}
	}
	return e.buf.Bytes(), nil
}

// encoder writes JSON for a result tree. It writes objects with sorted keys
// and escapes strings as encoding/json does, so its output equals
// json.Marshal's. Every byte is checked against the limit as it is written,
// so the output never allocates past it, and cancellation is checked as the
// walk goes. Typed collections are walked by reflection; the rest (numbers,
// structs) is marshaled, and those are small.
type encoder struct {
	ctx   context.Context
	buf   bytes.Buffer
	limit int64
	steps int
	depth int
}

// maxEncodeDepth bounds nesting in a result, so a cyclic value is refused.
const maxEncodeDepth = 1000

func (e *encoder) put(b ...byte) error {
	if int64(e.buf.Len())+int64(len(b)) > e.limit {
		return faults.New(faults.Limit, CodeLimitExceeded,
			fmt.Sprintf("the expression result is larger than %d bytes", e.limit))
	}
	e.buf.Write(b)
	return nil
}

func (e *encoder) tick() error {
	e.steps++
	if e.steps%1024 == 0 {
		return e.ctx.Err()
	}
	return nil
}

func (e *encoder) value(v any) error {
	if err := e.tick(); err != nil {
		return err
	}
	switch t := v.(type) {
	case nil:
		return e.put([]byte("null")...)
	case string:
		return e.str(t)
	case bool:
		return e.put([]byte(strconv.FormatBool(t))...)
	case map[string]any:
		return e.object(len(t), func(yield func(string, any) error) error {
			for _, k := range slices.Sorted(maps.Keys(t)) {
				if err := yield(k, t[k]); err != nil {
					return err
				}
			}
			return nil
		})
	case []any:
		return e.array(len(t), func(i int) any { return t[i] })
	}
	return e.reflect(reflect.ValueOf(v))
}

// enter and leave track nesting for the cycle guard.
func (e *encoder) enter() error {
	e.depth++
	if e.depth > maxEncodeDepth {
		return resultInvalid()
	}
	return nil
}

func (e *encoder) leave() { e.depth-- }

func (e *encoder) object(n int, each func(yield func(string, any) error) error) error {
	if err := e.enter(); err != nil {
		return err
	}
	defer e.leave()
	if err := e.put('{'); err != nil {
		return err
	}
	i := 0
	err := each(func(k string, v any) error {
		if i > 0 {
			if err := e.put(','); err != nil {
				return err
			}
		}
		i++
		if err := e.str(k); err != nil {
			return err
		}
		if err := e.put(':'); err != nil {
			return err
		}
		return e.value(v)
	})
	if err != nil {
		return err
	}
	return e.put('}')
}

func (e *encoder) array(n int, at func(int) any) error {
	if err := e.enter(); err != nil {
		return err
	}
	defer e.leave()
	if err := e.put('['); err != nil {
		return err
	}
	for i := 0; i < n; i++ {
		if i > 0 {
			if err := e.put(','); err != nil {
				return err
			}
		}
		if err := e.value(at(i)); err != nil {
			return err
		}
	}
	return e.put(']')
}

// reflect walks a value that is not a plain map or slice.
func (e *encoder) reflect(rv reflect.Value) error {
	switch rv.Kind() {
	case reflect.Invalid:
		return e.put([]byte("null")...)
	case reflect.Interface, reflect.Pointer:
		if rv.IsNil() {
			return e.put([]byte("null")...)
		}
		return e.value(rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return e.put([]byte("null")...)
		}
		return e.array(rv.Len(), func(i int) any { return rv.Index(i).Interface() })
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			break
		}
		if rv.IsNil() {
			return e.put([]byte("null")...)
		}
		keys := rv.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		return e.object(len(keys), func(yield func(string, any) error) error {
			for _, k := range keys {
				if err := yield(k.String(), rv.MapIndex(k).Interface()); err != nil {
					return err
				}
			}
			return nil
		})
	case reflect.String:
		return e.str(rv.String())
	}
	b, err := json.Marshal(rv.Interface())
	if err != nil {
		return resultInvalid()
	}
	return e.put(b...)
}

const hexDigits = "0123456789abcdef"

// str writes s as a JSON string, escaped as encoding/json escapes it: quotes,
// backslashes, control characters, <, > and & (HTML-safe), U+2028 and U+2029,
// and invalid UTF-8, which becomes the raw U+FFFD character.
func (e *encoder) str(s string) error {
	if err := e.put('"'); err != nil {
		return err
	}
	for i := 0; i < len(s); {
		if err := e.tick(); err != nil {
			return err
		}
		c := s[i]
		if c < utf8.RuneSelf {
			i++
			switch c {
			case '"':
				err := e.put('\\', '"')
				if err != nil {
					return err
				}
			case '\\':
				if err := e.put('\\', '\\'); err != nil {
					return err
				}
			case '\n':
				if err := e.put('\\', 'n'); err != nil {
					return err
				}
			case '\r':
				if err := e.put('\\', 'r'); err != nil {
					return err
				}
			case '\t':
				if err := e.put('\\', 't'); err != nil {
					return err
				}
			default:
				if c >= 0x20 && c != '<' && c != '>' && c != '&' {
					if err := e.put(c); err != nil {
						return err
					}
					continue
				}
				if err := e.put('\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF]); err != nil {
					return err
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1:
			if err := e.put([]byte("\uFFFD")...); err != nil {
				return err
			}
		case r == '\u2028' || r == '\u2029':
			if err := e.put([]byte(`\u202`)...); err != nil {
				return err
			}
			if err := e.put(hexDigits[r&0xF]); err != nil {
				return err
			}
		default:
			if err := e.put([]byte(s[i-size : i])...); err != nil {
				return err
			}
		}
	}
	return e.put('"')
}

func resultInvalid() error {
	return faults.New(faults.Invalid, CodeResultInvalid, "the expression result cannot be encoded")
}

// depth returns the deepest nesting of objects and arrays in v; a scalar
// is depth 0.
func depth(v any) int {
	max := 0
	switch t := v.(type) {
	case map[string]any:
		for _, e := range t {
			if d := depth(e); d > max {
				max = d
			}
		}
		return max + 1
	case []any:
		for _, e := range t {
			if d := depth(e); d > max {
				max = d
			}
		}
		return max + 1
	}
	return 0
}
