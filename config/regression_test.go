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

func TestHasFraction(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{"8080", false},
		{"8080.0", false},
		{"8080.", false},
		{"+1.0", false},
		{"-1.0", false},
		{"1e3", false},
		{"1.5e1", false},
		{"0.15e2", false},
		{"1_000.000", false},
		{"0.0", false},
		{"0e-99999999999999999999", false},
		{"1e99999999999999999999", false},
		{".inf", false},
		{".nan", false},
		{"8080.5", true},
		{".5", true},
		{"15e-1", true},
		{"-0.5", true},
		{"8080.0000000000000001", true},
		{"1.0000000000000000000001e3", true},
		{"1_000.000_000_000_000_000_1", true},
		{"5e-1000000000", true},
		{"1e-99999999999999999999", true},
	}
	for _, tt := range tests {
		if got := hasFraction(tt.text); got != tt.want {
			t.Errorf("hasFraction(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestDecodeFractionBelowFloatPrecision(t *testing.T) {
	for _, in := range []string{
		"plain: 8080.0000000000000001\n",
		"plain: 1.0000000000000000000001e3\n",
		"plain: 1_000.000_000_000_000_000_1\n",
		"plain: !!float 8080.0000000000000001\n",
		"plain: 5e-1000000000\n",
	} {
		err := Decode([]byte(in), &testShapes{})
		if err == nil || !strings.Contains(err.Error(), "line 1: cannot unmarshal !!float with a fractional part into int") {
			t.Errorf("Decode(%q) = %v, want fraction error", in, err)
		}
	}
	for in, want := range map[string]int{"plain: 1e3\n": 1000, "plain: +1.0\n": 1, "plain: 1_000.0\n": 1000, "plain: !!float 0x10\n": 16} {
		var got testShapes
		if err := Decode([]byte(in), &got); err != nil || got.Plain != want {
			t.Errorf("Decode(%q) = %v, plain %d; want %d", in, err, got.Plain, want)
		}
	}
}

func TestDecodeMergeKeyTypes(t *testing.T) {
	type anyKeys struct {
		M map[any]int `yaml:"m"`
	}
	type stringKeys struct {
		M map[string]int `yaml:"m"`
	}
	// A quoted "1" and a plain 1 are different keys in a map[any]int, so
	// the merged 1 is set, truncated, unless reported.
	if err := Decode([]byte("m: {<<: {1: 2.5}, \"1\": 4}\n"), &anyKeys{}); err == nil || !strings.Contains(err.Error(), "fractional part") {
		t.Errorf("map[any]int, different keys: %v, want fraction error", err)
	}
	var a anyKeys
	if err := Decode([]byte("m: {<<: {\"1\": 2.5}, \"1\": 4}\n"), &a); err != nil || a.M["1"] != 4 {
		t.Errorf("map[any]int, same key: %v, %v", err, a.M)
	}
	// yaml.v3 compares the merged key, decoded as a string, with the
	// mapping's own key, decoded as any: "1" does not match 1, so the
	// merged value overwrites the explicit one.
	if err := Decode([]byte("m: {<<: {\"1\": 2.5}, 1: 4}\n"), &stringKeys{}); err == nil || !strings.Contains(err.Error(), "fractional part") {
		t.Errorf("map[string]int, int key in mapping: %v, want fraction error", err)
	}
	var s stringKeys
	if err := Decode([]byte("m: {<<: {1: 2.5}, \"1\": 4}\n"), &s); err != nil || s.M["1"] != 4 {
		t.Errorf("map[string]int, string key in mapping: %v, %v", err, s.M)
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
