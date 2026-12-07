package config

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestDecodeMergedMapKeys(t *testing.T) {
	var m struct {
		M map[string]int `yaml:"m"`
	}
	// A quoted key and a plain one with the same text are the same key, so
	// the explicit 4 shadows the merged 2.5.
	if err := Decode([]byte("m: {<<: {\"a\": 2.5}, a: 4}\n"), &m); err != nil || m.M["a"] != 4 {
		t.Errorf("Decode(shadowed key) = %v, %v", err, m.M)
	}
	if err := Decode([]byte("m: {<<: {a: 2.5}, b: 4}\n"), &m); err == nil || err.Error() != "line 1: cannot unmarshal !!float into int" {
		t.Errorf("Decode(merged key) = %v, want float error", err)
	}
}

func TestSensitiveInUnexportedFields(t *testing.T) {
	type holder struct {
		user Sensitive
		ptr  *Sensitive
	}
	s := NewSensitive("hunter2")
	h := holder{user: s, ptr: &s}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x"} {
		for _, v := range []any{h, &h, []holder{h}, map[string]holder{"a": h}} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, "hunter2") || strings.Contains(got, "68756e74657232") {
				t.Errorf("Sprintf(%q, %T) = %s", verb, v, got)
			}
		}
	}
	var text, js strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Info("x", "cfg", h, "ptr", &h)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("x", "cfg", h, "ptr", &h)
	for _, got := range []string{text.String(), js.String()} {
		if strings.Contains(got, "hunter2") {
			t.Errorf("log leaks: %s", got)
		}
	}
}

func TestSensitiveZeroAndEquality(t *testing.T) {
	var zero Sensitive
	if !zero.IsZero() || zero.Reveal() != "" || !NewSensitive("").IsZero() {
		t.Error("zero Sensitive is not empty")
	}
	if !reflect.DeepEqual(NewSensitive("a"), NewSensitive("a")) || reflect.DeepEqual(NewSensitive("a"), NewSensitive("b")) {
		t.Error("DeepEqual does not compare the values")
	}
	if !reflect.DeepEqual(NewSensitive(""), zero) {
		t.Error("NewSensitive(\"\") differs from the zero value")
	}
	if reflect.TypeFor[Sensitive]().Comparable() {
		t.Error("Sensitive is comparable with ==, which would compare pointers")
	}
}

func TestSecretsRequireStringTag(t *testing.T) {
	for _, in := range []string{
		"db:\n  password: !!int env://X\n",
		"db:\n  password: !custom env://X\n",
	} {
		err := Decode([]byte(in), &testConfig{})
		if err == nil || err.Error() != "line 2: "+errSecretNotString {
			t.Errorf("Decode(%q) = %v", in, err)
		}
	}
	for _, in := range []string{
		"db:\n  user: !!int 1234\n",
		"db:\n  user: 1234\n",
		"db:\n  user: true\n",
		"db:\n  user: !custom x\n",
	} {
		err := Decode([]byte(in), &testConfig{})
		if err == nil || err.Error() != "line 2: "+errSensitiveNotString {
			t.Errorf("Decode(%q) = %v", in, err)
		}
	}
	var cfg testConfig
	in := "db:\n  user: !!str 1234\n  password: !!str env://X\n"
	if err := Decode([]byte(in), &cfg); err != nil || cfg.DB.User.Reveal() != "1234" || cfg.DB.Password.String() != "env://X" {
		t.Errorf("Decode(!!str) = %v, %+v", err, cfg)
	}
	// Null keeps the current values, as for a string field.
	if err := Decode([]byte("db:\n  user: ~\n  password: null\n"), &cfg); err != nil || cfg.DB.User.Reveal() != "1234" || cfg.DB.Password.String() != "env://X" {
		t.Errorf("Decode(null) = %v, %+v", err, cfg)
	}
}

func TestErrorsNestJoined(t *testing.T) {
	addr := FieldError{Path: "addr", Message: "must not be empty"}
	port := &FieldError{Path: "port", Message: "out of range"}
	var inner Errors
	inner.Add("[0]", "first")
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"join", errors.Join(addr, port), []string{"http.addr: must not be empty", "http.port: out of range"}},
		{"wrapped join", fmt.Errorf("ctx: %w", errors.Join(addr, port)), []string{"http.addr: must not be empty", "http.port: out of range"}},
		{"multiple %w", fmt.Errorf("%w; %w", addr, *port), []string{"http.addr: must not be empty", "http.port: out of range"}},
		{"nested join", errors.Join(addr, errors.Join(port, inner.Err())), []string{"http.addr: must not be empty", "http.port: out of range", "http[0]: first"}},
		{"join with plain error", errors.Join(addr, errors.New("boom")), []string{"http.addr: must not be empty", "http: boom"}},
		{"wrapped plain error", fmt.Errorf("ctx: %w", errors.New("boom")), []string{"http: ctx: boom"}},
		{"typed nil", (*Errors)(nil), []string{"http: validation returned a nil *config.Errors as its error"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// asMulti exposes its field errors only through As, as some multi-error
// types do.
type asMulti struct{ inner *Errors }

func (m asMulti) Error() string { return m.inner.Error() }

func (m asMulti) As(target any) bool {
	if p, ok := target.(**Errors); ok {
		*p = m.inner
		return true
	}
	return false
}

// asOne exposes one field error, by value and by pointer.
type asOne struct{ fe FieldError }

func (a asOne) Error() string { return a.fe.Error() }

func (a asOne) As(target any) bool {
	switch p := target.(type) {
	case *FieldError:
		*p = a.fe
		return true
	case **FieldError:
		*p = &a.fe
		return true
	}
	return false
}

func TestErrorsNestFoundThroughAs(t *testing.T) {
	var inner Errors
	inner.Add("addr", "must not be empty")
	inner.Add("[1].port", "out of range")
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"several through As", asMulti{&inner}, []string{"http.addr: must not be empty", "http[1].port: out of range"}},
		{"joined", errors.Join(asMulti{&inner}, errors.New("boom")), []string{"http.addr: must not be empty", "http[1].port: out of range", "http: boom"}},
		{"one by value and pointer", asOne{FieldError{"tls", "bad"}}, []string{"http.tls: bad"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// asAndUnwrap exposes field errors through As and also wraps a cause.
type asAndUnwrap struct {
	inner *Errors
	cause error
}

func (a asAndUnwrap) Error() string { return "invalid" }
func (a asAndUnwrap) Unwrap() error { return a.cause }

func (a asAndUnwrap) As(target any) bool {
	if p, ok := target.(**Errors); ok {
		*p = a.inner
		return true
	}
	return false
}

// asSelfAndUnwrap's As yields the same *Errors its Unwrap returns.
type asSelfAndUnwrap struct{ inner *Errors }

func (a asSelfAndUnwrap) Error() string { return a.inner.Error() }
func (a asSelfAndUnwrap) Unwrap() error { return a.inner }

func (a asSelfAndUnwrap) As(target any) bool {
	if p, ok := target.(**Errors); ok {
		*p = a.inner
		return true
	}
	return false
}

// unwrapsToNil exposes field errors only through As, and unwraps to nil.
type unwrapsToNil struct{ fe FieldError }

func (u unwrapsToNil) Error() string { return "bad config" }
func (u unwrapsToNil) Unwrap() error { return nil }

func (u unwrapsToNil) As(target any) bool {
	if p, ok := target.(*FieldError); ok {
		*p = u.fe
		return true
	}
	return false
}

func TestErrorsNestAsAndUnwrap(t *testing.T) {
	var inner Errors
	inner.Add("addr", "must not be empty")
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"nil cause", asAndUnwrap{&inner, nil}, []string{"http.addr: must not be empty"}},
		{"plain cause", asAndUnwrap{&inner, errors.New("boom")}, []string{"http.addr: must not be empty", "http: boom"}},
		{"field cause", asAndUnwrap{&inner, FieldError{"port", "out of range"}}, []string{"http.addr: must not be empty", "http.port: out of range"}},
		{"same through both", asSelfAndUnwrap{&inner}, []string{"http.addr: must not be empty"}},
		{"As exposes nil only", asAndUnwrap{nil, FieldError{"port", "bad"}}, []string{"http.port: bad"}},
		{"value only, nil cause", unwrapsToNil{FieldError{"tls", "bad"}}, []string{"http.tls: bad"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if errs.Err() == nil {
				t.Error("a non-nil validation error left Err() nil")
			}
		})
	}
}

func TestErrorsNestNeverDropsOrCollapses(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"join of plain errors", errors.Join(errors.New("a"), errors.New("b")), []string{"http: a", "http: b"}},
		{"nested join of plain errors", errors.Join(errors.New("a"), errors.Join(errors.New("b"), errors.New("c"))), []string{"http: a", "http: b", "http: c"}},
		{"several %w", fmt.Errorf("%w; %w", errors.New("a"), errors.New("b")), []string{"http: a", "http: b"}},
		{"nil *FieldError", (*FieldError)(nil), []string{"http: validation returned a nil *config.FieldError as its error"}},
		{"nil *Errors in a join", errors.Join((*Errors)(nil), errors.New("b")), []string{"http: validation returned a nil *config.Errors as its error", "http: b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
	if s := (*Errors)(nil).Error(); s != "" {
		t.Errorf("nil Errors.Error() = %q", s)
	}
}

// asList holds several errors, as some multi-error types do, and exposes
// them only through As, which yields the first match of each type.
type asList []error

func (l asList) Error() string {
	s := make([]string, len(l))
	for i, err := range l {
		s[i] = err.Error()
	}
	return strings.Join(s, "; ")
}

func (l asList) As(target any) bool {
	for _, err := range l {
		if errors.As(err, target) {
			return true
		}
	}
	return false
}

func TestErrorsNestNeverMasksFailures(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"empty *Errors", &Errors{}, []string{"http: validation returned an empty *config.Errors as its error"}},
		{"empty *Errors wrapped", fmt.Errorf("x: %w", &Errors{}), []string{"http: validation returned an empty *config.Errors as its error"}},
		{"As-only list with a plain failure", asList{FieldError{"tls", "bad"}, errors.New("db down")}, []string{"http.tls: bad", "http: tls: bad; db down"}},
		{"As-only list of two field errors", asList{FieldError{"a", "bad"}, FieldError{"b", "bad"}}, []string{"http.a: bad", "http: a: bad; b: bad"}},
		{"As-only error that is the field error", asOne{FieldError{"tls", "bad"}}, []string{"http.tls: bad"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDecodeKeepsSeparateProblemsOnOneLine(t *testing.T) {
	var dst struct {
		Ports []int `yaml:"ports"`
		Other []int `yaml:"other"`
	}
	tests := []struct {
		name string
		yaml string
		want int
	}{
		{"two bad values on one line", "ports: [bad, worse]\n", 2},
		{"three bad values on one line", "ports: [a, b, c]\n", 3},
		{"one alias repeated", "ports: [&a bad, *a, *a]\n", 1},
		{"one anchor used by two fields", "ports: &a [bad]\nother: *a\n", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var de *DecodeError
			if err := Decode([]byte(tt.yaml), &dst); !errors.As(err, &de) {
				t.Fatalf("got %v, want a *DecodeError", err)
			}
			if len(de.Problems) != tt.want {
				t.Errorf("got %d problems %q, want %d", len(de.Problems), de.Problems, tt.want)
			}
		})
	}
}

func TestErrorsNestWrappedJoin(t *testing.T) {
	ab := errors.Join(errors.New("a"), errors.New("b"))
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"wrapped join", fmt.Errorf("context: %w", ab), []string{"http: context: a", "http: context: b"}},
		{"twice wrapped join", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", ab)), []string{"http: outer: inner: a", "http: outer: inner: b"}},
		{"wrapped nested join", fmt.Errorf("c: %w", errors.Join(errors.New("a"), errors.Join(errors.New("b"), errors.New("d")))), []string{"http: c: a", "http: c: b", "http: c: d"}},
		{"wrapper text after the join", wrapAfter{ab}, []string{"http: a\nb (after)"}},
		{"plain wrapper", fmt.Errorf("c: %w", errors.New("a")), []string{"http: c: a"}},
		{"wrapped mixed join", fmt.Errorf("connect database: %w", errors.Join(FieldError{"port", "invalid"}, errors.New("refused"))), []string{"http.port: invalid", "http: connect database: refused"}},
		{"twice wrapped mixed join", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", errors.Join(errors.New("a"), FieldError{"port", "bad"}))), []string{"http: outer: inner: a", "http.port: bad"}},
		{"wrapped mixed join, text after", wrapAfter{errors.Join(FieldError{"port", "bad"}, errors.New("a"))}, []string{"http.port: bad", "http: a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// wrapAfter puts its own text after the error it wraps.
type wrapAfter struct{ err error }

func (w wrapAfter) Error() string { return w.err.Error() + " (after)" }
func (w wrapAfter) Unwrap() error { return w.err }

func TestDecodeCheckStopsAtProblemCap(t *testing.T) {
	var root yaml.Node
	in := "[" + strings.Repeat("x, ", 50000) + "x]"
	if err := yaml.Unmarshal([]byte(in), &root); err != nil {
		t.Fatal(err)
	}
	c := checker{budget: maxVisits}
	c.check(&root, reflect.TypeFor[[]int](), nil)
	if len(c.problems) != maxProblems+1 || c.problems[maxProblems] != errMoreProblems {
		t.Fatalf("got %d problems, want %d and the marker", len(c.problems), maxProblems+1)
	}
	if len(c.reported) != 0 {
		t.Errorf("%d reports kept after the cap", len(c.reported))
	}
	if used := maxVisits - c.budget; used > 2*maxProblems {
		t.Errorf("the check went on after the cap: %d visits", used)
	}
}

func TestErrorsNestBounded(t *testing.T) {
	fields := func(err error) []FieldError {
		var errs Errors
		errs.Nest("http", err)
		return errs.Fields()
	}
	truncated := FieldError{"http", errNestTruncated}

	// Shared joins: 17 distinct errors that reach one field error 2^16
	// ways.
	var shared error = FieldError{"port", "bad"}
	for range 16 {
		shared = errors.Join(shared, shared)
	}
	got := fields(shared)
	if len(got) != maxNestProblems+1 || got[maxNestProblems] != truncated {
		t.Errorf("shared joins: got %d problems, want %d ending with the truncation", len(got), maxNestProblems+1)
	}

	// Far more sharing finishes quickly too.
	for range 48 {
		shared = errors.Join(shared, shared)
	}
	start := time.Now()
	if got := fields(shared); got[len(got)-1] != truncated {
		t.Errorf("64 levels of shared joins: last problem %v", got[len(got)-1])
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("64 levels of shared joins took %v", d)
	}

	// A chain built by err = errors.Join(err, e) records every error
	// while it fits the limits, and is truncated past them.
	chain := func(n int) error {
		var err error
		for i := range n {
			err = errors.Join(err, FieldError{fmt.Sprint(i), "bad"})
		}
		return err
	}
	if got := fields(chain(500)); len(got) != 500 || got[499] != (FieldError{"http.499", "bad"}) {
		t.Errorf("chain of 500: got %d problems, last %v", len(got), got[len(got)-1])
	}
	if got := fields(chain(5000)); len(got) > maxNestProblems+1 || got[len(got)-1] != truncated {
		t.Errorf("chain of 5000: got %d problems, last %v", len(got), got[len(got)-1])
	}

	// A truncated tree still fails validation.
	var errs Errors
	errs.Nest("http", shared)
	if errs.Err() == nil {
		t.Error("a truncated tree left Err() nil")
	}
}

// countingErrors exposes a large collector through As and counts how
// often its text is formatted.
type countingErrors struct {
	inner     *Errors
	formatted *int
}

func (c countingErrors) Error() string { *c.formatted++; return "many problems" }

func (c countingErrors) As(target any) bool {
	if p, ok := target.(**Errors); ok {
		*p = c.inner
		return true
	}
	return false
}

func TestErrorsNestStopsAtCapInCollectors(t *testing.T) {
	var big Errors
	for i := range 50 * maxNestProblems {
		big.Add(fmt.Sprint(i), "bad")
	}
	truncated := FieldError{"http", errNestTruncated}

	// Directly.
	var errs Errors
	errs.Nest("http", &big)
	if got := errs.Fields(); len(got) != maxNestProblems+1 || got[maxNestProblems] != truncated {
		t.Errorf("direct: got %d problems", len(got))
	}

	// Through As: the collector and the error are not formatted once
	// the cap is reached.
	formatted := 0
	var through Errors
	through.Nest("http", countingErrors{&big, &formatted})
	if got := through.Fields(); len(got) != maxNestProblems+1 || got[maxNestProblems] != truncated {
		t.Errorf("through As: got %d problems", len(got))
	}
	if formatted != 0 {
		t.Errorf("the error was formatted %d times after the cap", formatted)
	}
}

// panicking is an error whose Error method panics.
type panicking struct{}

func (panicking) Error() string { panic("boom") }

func TestErrorsNestErrorMethodPanics(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"typed nil in a wrapped join", fmt.Errorf("ctx: %w", errors.Join((*FieldError)(nil), errors.New("boom"))), []string{"http: validation returned a nil *config.FieldError as its error", "http: boom"}},
		// The join cannot be formatted, so "b: " is not applied; "a: " is,
		// as fmt.Errorf formatted b, with a PANIC marker, when it was made.
		{"typed nil in a twice wrapped join", fmt.Errorf("a: %w", fmt.Errorf("b: %w", errors.Join(errors.New("x"), (*FieldError)(nil)))), []string{"http: a: x", "http: validation returned a nil *config.FieldError as its error"}},
		{"panicking leaf", panicking{}, []string{"http: validation returned a config.panicking whose Error method panicked"}},
		{"panicking leaf in a join", errors.Join(panicking{}, errors.New("b")), []string{"http: validation returned a config.panicking whose Error method panicked", "http: b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest("http", tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
