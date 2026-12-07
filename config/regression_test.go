package config

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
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
		{"typed nil", (*Errors)(nil), nil},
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
