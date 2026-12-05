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

// Nest records the problems in err under prefix. If err holds field errors
// (an [*Errors], a [FieldError] or a [*FieldError], possibly wrapped), each path becomes prefix.path, or
// prefix[i] when the path starts with "[". Any other error is recorded with
// path prefix. A nil err records nothing, so the result of a part's
// Validate can be passed directly:
//
//	errs.Nest("http", c.HTTP.Validate())
func (e *Errors) Nest(prefix string, err error) {
	if err == nil {
		return
	}
	var many *Errors
	var one FieldError
	var onePtr *FieldError
	switch {
	case errors.As(err, &many) && many != nil:
		for _, fe := range many.list {
			e.Add(joinPath(prefix, fe.Path), fe.Message)
		}
	case errors.As(err, &onePtr) && onePtr != nil:
		e.Add(joinPath(prefix, onePtr.Path), onePtr.Message)
	case errors.As(err, &one):
		e.Add(joinPath(prefix, one.Path), one.Message)
	default:
		e.Add(prefix, err.Error())
	}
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
