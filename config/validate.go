package config

import (
	"fmt"
	"slices"
	"strings"
)

// Validator is implemented by configuration types that check themselves.
// Validate should report every problem, not just the first, usually by
// collecting them in an [Errors].
type Validator interface {
	Validate() error
}

// FieldError is one problem with one configuration field.
type FieldError struct {
	// Path is the field path, for example "http.addr" or "sources[2].url".
	Path string
	// Message says what is wrong, for example "must not be empty".
	Message string
}

// Error returns "path: message".
func (e FieldError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// Errors collects validation problems so they can be reported all at once.
// The zero value is ready to use:
//
//	func (c HTTP) Validate() error {
//		var errs config.Errors
//		if c.Addr == "" {
//			errs.Add("addr", "must not be empty")
//		}
//		if c.Timeout <= 0 {
//			errs.Addf("timeout", "must be positive, got %s", c.Timeout)
//		}
//		return errs.Err()
//	}
//
// A parent nests the problems of its parts under a prefix with [Errors.Nest],
// which gives exact paths such as "http.addr: must not be empty".
type Errors struct {
	list []FieldError
}

// Add records that the field at path has a problem.
func (e *Errors) Add(path, message string) {
	e.list = append(e.list, FieldError{Path: path, Message: message})
}

// Addf is Add with a formatted message. Do not format secret values into
// messages.
func (e *Errors) Addf(path, format string, args ...any) {
	e.Add(path, fmt.Sprintf(format, args...))
}

// Nest records the problems in err under prefix. Field errors (an
// [*Errors], a [FieldError] or a [*FieldError]) keep their paths, each
// becoming prefix.path, or prefix[i] when the path starts with "[". Nest
// looks for them through wrapped errors and every error of a join (such as
// [errors.Join] or fmt.Errorf with several %w), so each problem is
// recorded; the text of a wrapper around field errors is dropped. Field
// errors an error exposes through its own As method are recorded with
// their paths too, alongside those its Unwrap reaches (each once), but As
// can expose only one value of each type, so multi-error types should
// implement Unwrap() []error; when an error exposes field errors only
// through As and is not itself one of them, its whole text is recorded
// under prefix as well, so no problem it holds is lost. An empty, non-nil
// [*Errors] is recorded as a problem. Each error of a join is its own problem,
// whether or not it holds field errors, and so is each error of a join
// that single-error wrappers such as fmt.Errorf("ctx: %w", join) wrap,
// keeping the wrappers' text: "ctx: a" and "ctx: b". A non-nil err always records at
// least one problem: if nothing else is found, its text under prefix. A
// nil *Errors or *FieldError passed as a non-nil error is recorded as a
// problem too, since err != nil reports a failure to other callers. Any
// other error is recorded with path prefix. Nest walks err's tree once,
// visiting at most 10,000 errors at most 1,000 deep and recording at most
// 1,000 problems; past those limits, which a tree of shared joins can
// reach with few distinct errors, it records "error tree too large: more
// problems not shown" under prefix. A nil err records nothing, so
// the result of a part's Validate can be passed directly:
//
//	errs.Nest("http", c.HTTP.Validate())
func (e *Errors) Nest(prefix string, err error) {
	if err == nil {
		return
	}
	var n nester
	n.walk(prefix, err, 0)
	for _, en := range n.out {
		e.list = append(e.list, en.fe)
	}
	if n.full {
		e.Add(prefix, errNestTruncated)
	}
}

// Nest visits each error of err's tree once for each way it is reached,
// so it stops, recording errNestTruncated, past these limits: a tree of
// shared joins can otherwise reach exponentially many errors.
const (
	maxNestVisits   = 10000 // errors visited
	maxNestDepth    = 1000  // wrappers and joins from the root
	maxNestProblems = 1000  // problems recorded
)

const errNestTruncated = "error tree too large: more problems not shown"

// nester walks an error tree once, in post-order.
type nester struct {
	out    []entry
	visits int
	full   bool // a limit was reached: record nothing more
}

// entry is a recorded problem. field reports that it came from a field
// error, which drops the text of the wrappers around it.
type entry struct {
	fe    FieldError
	field bool
}

func (n *nester) add(path, message string, field bool) {
	if n.full {
		return
	}
	if len(n.out) >= maxNestProblems {
		n.full = true
		return
	}
	n.out = append(n.out, entry{FieldError{path, message}, field})
}

// addAll records list under prefix, stopping at the limit.
func (n *nester) addAll(prefix string, list []FieldError) {
	for _, fe := range list {
		if n.add(joinPath(prefix, fe.Path), fe.Message, true); n.full {
			return
		}
	}
}

// walk records the problems in err under prefix.
func (n *nester) walk(prefix string, err error, depth int) {
	if n.full {
		return
	}
	if n.visits++; n.visits > maxNestVisits || depth > maxNestDepth {
		n.full = true
		return
	}
	switch x := err.(type) {
	case *Errors:
		switch {
		case x == nil:
			// A nil *Errors or *FieldError in a non-nil error is almost
			// always a bug in a Validate method, and err != nil reports
			// a failure to its other callers, so it is a problem here
			// too.
			n.add(prefix, fmt.Sprintf("validation returned a nil %T as its error", err), true)
			return
		case len(x.list) == 0:
			// So is an empty *Errors.
			n.add(prefix, "validation returned an empty *config.Errors as its error", true)
		}
		n.addAll(prefix, x.list)
		return
	case *FieldError:
		if x == nil {
			n.add(prefix, fmt.Sprintf("validation returned a nil %T as its error", err), true)
			return
		}
		n.add(joinPath(prefix, x.Path), x.Message, true)
		return
	case FieldError:
		n.add(joinPath(prefix, x.Path), x.Message, true)
		return
	}
	start := len(n.out)
	// Field errors the error's own As method exposes, which wrapping
	// alone would not reveal, such as those of a multi-error type.
	var whole bool
	if a, ok := err.(interface{ As(any) bool }); ok {
		whole = n.nestAs(prefix, a, err)
	}
	fromAs := len(n.out)
	switch x := err.(type) {
	case interface{ Unwrap() []error }:
		// Each error of a join is its own problem.
		for _, inner := range x.Unwrap() {
			if inner != nil {
				n.walk(prefix, inner, depth+1)
			}
		}
	case interface{ Unwrap() error }:
		if inner := x.Unwrap(); inner != nil {
			n.walk(prefix, inner, depth+1)
			n.wrap(prefix, err, inner, start, fromAs)
		}
	default:
		if fromAs > start && !whole && !n.full {
			// As yields at most one error of each type, so an error
			// that exposes its parts only through As may hold more
			// problems than were recorded: keep its whole text too.
			n.add(prefix, errorText(err), false)
		}
	}
	n.dropRepeats(start, fromAs)
	if len(n.out) == start && !n.full {
		// Never let a non-nil error record nothing, which would let an
		// invalid configuration pass.
		n.add(prefix, errorText(err), false)
	}
}

// wrap applies the text of wrapper w to the plain problems (those not
// from field errors) that its error inner recorded, n.out[from:]. If w's
// text is inner's with text in front, as with fmt.Errorf("ctx: %w",
// inner), that text goes in front of each plain problem, so a wrapped join
// stays one problem per error and field errors keep their paths.
// Otherwise, when no field error was recorded under w, its own As
// included (n.out[start:]), w's whole text replaces them, so nothing it
// says is lost; when one was, they are kept as they are.
func (n *nester) wrap(prefix string, w, inner error, start, from int) {
	if n.full || len(n.out) == from {
		return
	}
	field, plain := false, false
	for i, en := range n.out[start:] {
		field = field || en.field
		plain = plain || (!en.field && start+i >= from)
	}
	if !plain {
		return // field errors only: the wrapper's text is dropped
	}
	text, ok := safeText(w)
	innerText, innerOK := safeText(inner)
	if !ok || !innerOK {
		return // keep what was recorded: the text is not available
	}
	if context, ok := strings.CutSuffix(text, innerText); ok {
		// The context goes in front of each plain problem; field errors
		// keep their paths and messages.
		for i := from; i < len(n.out); i++ {
			if !n.out[i].field {
				n.out[i].fe.Message = context + n.out[i].fe.Message
			}
		}
		return
	}
	if field {
		return // the text cannot be split without repeating field errors
	}
	clear(n.out[from:])
	n.out = n.out[:from]
	n.add(prefix, text, false)
}

// safeText returns err's text, or false if its Error method panics, as
// a typed nil in a join does when the join formats it.
func safeText(err error) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	return err.Error(), true
}

// errorText returns err's text, or a fixed problem if its Error method
// panics, so the error is still recorded as a problem.
func errorText(err error) string {
	if text, ok := safeText(err); ok {
		return text
	}
	return fmt.Sprintf("validation returned a %T whose Error method panicked", err)
}

// nestAs records under prefix the field errors that a's own As method
// yields. As yields at most one value of each type. It reports whether
// one of them is the whole error err.
func (n *nester) nestAs(prefix string, a interface{ As(any) bool }, err error) (whole bool) {
	var texts []string
	var many *Errors
	if a.As(&many) && many != nil {
		n.addAll(prefix, many.list)
		if n.full {
			return false // too large to compare: nothing more is recorded
		}
		if len(many.list) > 0 {
			texts = append(texts, many.Error())
		}
	}
	var onePtr *FieldError
	if a.As(&onePtr) && onePtr != nil {
		n.add(joinPath(prefix, onePtr.Path), onePtr.Message, true)
		texts = append(texts, onePtr.Error())
	}
	var one FieldError
	if a.As(&one) && (onePtr == nil || one != *onePtr) {
		n.add(joinPath(prefix, one.Path), one.Message, true)
		texts = append(texts, one.Error())
	}
	if len(texts) == 0 {
		return false
	}
	text, ok := safeText(err)
	return ok && slices.Contains(texts, text)
}

// dropRepeats removes from n.out[mid:] each entry that repeats one in
// n.out[from:mid], once per repeat, so field errors that an As method
// exposes and that wrapping also reaches are recorded once.
func (n *nester) dropRepeats(from, mid int) {
	if mid == from || mid == len(n.out) {
		return
	}
	seen := map[FieldError]int{}
	for _, en := range n.out[from:mid] {
		seen[en.fe]++
	}
	kept := n.out[:mid]
	for _, en := range n.out[mid:] {
		if seen[en.fe] > 0 {
			seen[en.fe]--
			continue
		}
		kept = append(kept, en)
	}
	clear(n.out[len(kept):])
	n.out = kept
}

// Len returns the number of problems recorded.
func (e *Errors) Len() int { return len(e.list) }

// Fields returns a copy of the problems, in the order they were recorded.
func (e *Errors) Fields() []FieldError {
	return append([]FieldError(nil), e.list...)
}

// Err returns nil if no problem was recorded and the collected problems
// otherwise. Return it from Validate.
func (e *Errors) Err() error {
	if len(e.list) == 0 {
		return nil
	}
	return &Errors{list: e.Fields()}
}

// Error lists every problem, one per line.
func (e *Errors) Error() string {
	if e == nil {
		return ""
	}
	lines := make([]string, len(e.list))
	for i, fe := range e.list {
		lines[i] = fe.Error()
	}
	return strings.Join(lines, "\n")
}

func joinPath(prefix, path string) string {
	switch {
	case prefix == "":
		return path
	case path == "":
		return prefix
	case strings.HasPrefix(path, "["):
		return prefix + path
	default:
		return prefix + "." + path
	}
}
