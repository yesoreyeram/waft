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
	"time"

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
	records  extract.Extractor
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
	records, err := extract.NewNDJSON(spec)
	if err != nil {
		return nil, err
	}
	expr, err := bj.Compile(expression)
	if err != nil {
		return nil, faults.Wrap(err, faults.Invalid, CodeExpressionInvalid, "the expression does not compile")
	}
	x := &extractor{
		expr:     expr,
		records:  records,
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
	raw, err := io.ReadAll(io.LimitReader(r, x.maxBytes+1))
	if err != nil {
		return nil, faults.Wrap(err, faults.Retryable, extract.CodeReadFailed, "the payload could not be read")
	}
	if int64(len(raw)) > x.maxBytes {
		return nil, faults.New(faults.Limit, CodeLimitExceeded,
			fmt.Sprintf("the payload is larger than %d bytes", x.maxBytes))
	}
	doc, err := x.decode(raw)
	if err != nil {
		return nil, err
	}
	result, err := x.eval(ctx, doc)
	if err != nil {
		return nil, err
	}
	lines, err := recordLines(result)
	if err != nil {
		return nil, err
	}
	return x.records.Extract(ctx, bytes.NewReader(lines))
}

// decode parses one JSON value from raw and checks its nesting depth.
func (x *extractor) decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, faults.Wrap(err, faults.Invalid, extract.CodeSyntax, "the payload is not valid JSON")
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
				done <- outcome{err: fmt.Errorf("panic: %v", p)}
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
			return nil, faults.Wrap(o.err, faults.Invalid, CodeEvaluation, "the expression failed on this payload")
		}
		return o.v, nil
	case <-timer.C:
		return nil, faults.New(faults.Limit, CodeTimeout,
			fmt.Sprintf("the expression did not finish within %s", x.timeout))
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// recordLines turns an evaluation result into NDJSON, one object per line.
// Nothing (undefined or null) means no records.
func recordLines(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, faults.Wrap(err, faults.Invalid, CodeResultInvalid, "the expression result cannot be encoded")
	}
	switch b[0] {
	case '{':
		return append(b, '\n'), nil
	case 'n':
		return nil, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(b, &items); err != nil {
			return nil, faults.Wrap(err, faults.Invalid, CodeResultInvalid, "the expression result is not a list")
		}
		var buf bytes.Buffer
		for _, it := range items {
			if len(it) == 0 || it[0] != '{' {
				return nil, faults.New(faults.Invalid, CodeResultInvalid,
					"the expression must return objects, not scalars or lists")
			}
			buf.Write(it)
			buf.WriteByte('\n')
		}
		return buf.Bytes(), nil
	default:
		return nil, faults.New(faults.Invalid, CodeResultInvalid,
			"the expression must return objects, not scalars")
	}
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
