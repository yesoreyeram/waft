package config

import (
	"errors"
	"fmt"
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
// other error is recorded with path prefix. A nil err records nothing, so
// the result of a part's Validate can be passed directly:
//
//	errs.Nest("http", c.HTTP.Validate())
func (e *Errors) Nest(prefix string, err error) {
	if err == nil {
		return
	}
	if isNilFieldError(err) {
		// A nil *Errors or *FieldError in a non-nil error is almost
		// always a bug in a Validate method, and err != nil reports a
		// failure to its other callers, so it is a problem here too.
		e.Add(prefix, fmt.Sprintf("validation returned a nil %T as its error", err))
		return
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok && !hasFieldErrors(err) {
		// Each error of a join is its own problem, even without field
		// errors.
		before := len(e.list)
		for _, inner := range j.Unwrap() {
			e.Nest(prefix, inner)
		}
		if len(e.list) == before {
			e.Add(prefix, err.Error())
		}
		return
	}
	if !hasFieldErrors(err) {
		if !e.nestWrappedJoin(prefix, err) {
			e.Add(prefix, err.Error())
		}
		return
	}
	switch x := err.(type) {
	case *Errors:
		if len(x.list) == 0 {
			// An empty *Errors is a failure to its other callers, so it
			// must not pass here.
			e.Add(prefix, "validation returned an empty *config.Errors as its error")
			return
		}
		for _, fe := range x.list {
			e.Add(joinPath(prefix, fe.Path), fe.Message)
		}
		return
	case *FieldError:
		e.Add(joinPath(prefix, x.Path), x.Message)
		return
	case FieldError:
		e.Add(joinPath(prefix, x.Path), x.Message)
		return
	}
	before := len(e.list)
	// Field errors the error's own As method exposes, which wrapping
	// alone would not reveal, such as those of a multi-error type.
	var whole bool
	if a, ok := err.(interface{ As(any) bool }); ok {
		whole = e.nestAs(prefix, a, err.Error())
	}
	fromAs := len(e.list)
	switch x := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range x.Unwrap() {
			e.Nest(prefix, inner)
		}
	case interface{ Unwrap() error }:
		e.Nest(prefix, x.Unwrap())
	default:
		if fromAs > before && !whole {
			// As yields at most one error of each type, so an error
			// that exposes its parts only through As may hold more
			// problems than were recorded: keep its whole text too.
			e.Add(prefix, err.Error())
		}
	}
	e.dropRepeats(before, fromAs)
	if len(e.list) == before {
		// Never let a non-nil error record nothing, which would let an
		// invalid configuration pass.
		e.Add(prefix, err.Error())
	}
}

// nestWrappedJoin records each error of a join that err wraps through
// single-error wrappers, such as fmt.Errorf("context: %w", errors.Join(a,
// b)), as its own problem, and reports whether it did. The wrappers' text
// is kept: each problem reads as the wrapper's text does, with the join's
// text replaced by that one error's. It records nothing when the wrappers'
// text does not end with the join's, so no text is lost.
func (e *Errors) nestWrappedJoin(prefix string, err error) bool {
	text := err.Error()
	var j interface{ Unwrap() []error }
	for inner, depth := err, 0; inner != nil && depth < maxWrapDepth; depth++ {
		if jj, ok := inner.(interface{ Unwrap() []error }); ok {
			j = jj
			break
		}
		w, ok := inner.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		inner = w.Unwrap()
	}
	if j == nil {
		return false
	}
	joined, ok := j.(error)
	if !ok {
		return false
	}
	context, found := strings.CutSuffix(text, joined.Error())
	if !found {
		return false
	}
	var parts Errors
	parts.Nest(prefix, joined)
	if len(parts.list) == 0 {
		return false
	}
	for _, fe := range parts.list {
		e.Add(fe.Path, context+fe.Message)
	}
	return true
}

// maxWrapDepth bounds the wrappers nestWrappedJoin looks through.
const maxWrapDepth = 64

// nestAs records under prefix the field errors that a's own As method
// yields. As yields at most one value of each type. It reports whether
// one of them is the whole error, whose text is text.
func (e *Errors) nestAs(prefix string, a interface{ As(any) bool }, text string) (whole bool) {
	var many *Errors
	if a.As(&many) && many != nil {
		for _, fe := range many.list {
			e.Add(joinPath(prefix, fe.Path), fe.Message)
		}
		whole = len(many.list) > 0 && many.Error() == text
	}
	var onePtr *FieldError
	if a.As(&onePtr) && onePtr != nil {
		e.Add(joinPath(prefix, onePtr.Path), onePtr.Message)
		whole = whole || onePtr.Error() == text
	}
	var one FieldError
	if a.As(&one) && (onePtr == nil || one != *onePtr) {
		e.Add(joinPath(prefix, one.Path), one.Message)
		whole = whole || one.Error() == text
	}
	return whole
}

// dropRepeats removes from e.list[mid:] each entry that repeats one in
// e.list[from:mid], once per repeat, so field errors that an As method
// exposes and that wrapping also reaches are recorded once.
func (e *Errors) dropRepeats(from, mid int) {
	if mid == from || mid == len(e.list) {
		return
	}
	seen := map[FieldError]int{}
	for _, fe := range e.list[from:mid] {
		seen[fe]++
	}
	kept := e.list[:mid]
	for _, fe := range e.list[mid:] {
		if seen[fe] > 0 {
			seen[fe]--
			continue
		}
		kept = append(kept, fe)
	}
	clear(e.list[len(kept):])
	e.list = kept
}

// isNilFieldError reports whether err is a nil *Errors or *FieldError.
func isNilFieldError(err error) bool {
	switch x := err.(type) {
	case *Errors:
		return x == nil
	case *FieldError:
		return x == nil
	}
	return false
}

// hasFieldErrors reports whether err is or wraps a field error.
func hasFieldErrors(err error) bool {
	var many *Errors
	var one FieldError
	var onePtr *FieldError
	return errors.As(err, &many) || errors.As(err, &one) || errors.As(err, &onePtr)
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
