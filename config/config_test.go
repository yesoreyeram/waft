package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type testConfig struct {
	Name string   `yaml:"name"`
	HTTP testHTTP `yaml:"http"`
	DB   testDB   `yaml:"db"`
}

// testShapes has the shapes that the float check walks.
type testShapes struct {
	Ports      []int             `yaml:"ports"`
	Limits     map[string]uint16 `yaml:"limits"`
	Retries    *int              `yaml:"retries"`
	Nested     testNested        `yaml:"nested"`
	Ratio      float64           `yaml:"ratio"`
	Any        any               `yaml:"any"`
	Ref        SecretRef         `yaml:"ref"`
	Skipped    int               `yaml:"-"`
	When       time.Time         `yaml:"when"`
	Plain      int
	testInline `yaml:",inline"`
	Rest       map[string]int `yaml:",inline"`
}

type testNested struct {
	Weight int `yaml:"weight"`
}

type testInline struct {
	N int `yaml:"inline_n"`
}

type testHTTP struct {
	Addr    string        `yaml:"addr"`
	Port    int           `yaml:"port"`
	Debug   bool          `yaml:"debug"`
	Timeout time.Duration `yaml:"timeout"`
	Origins []string      `yaml:"origins"`
}

type testDB struct {
	User     Sensitive `yaml:"user"`
	Password SecretRef `yaml:"password"`
}

func (c testConfig) Validate() error {
	var errs Errors
	if c.Name == "" {
		errs.Add("name", "must not be empty")
	}
	errs.Nest("http", c.HTTP.Validate())
	errs.Nest("db.password", c.DB.Password.Validate())
	return errs.Err()
}

func (h testHTTP) Validate() error {
	var errs Errors
	if h.Addr == "" {
		errs.Add("addr", "must not be empty")
	}
	if h.Port < 1 || h.Port > 65535 {
		errs.Addf("port", "must be between 1 and 65535, got %d", h.Port)
	}
	for i, o := range h.Origins {
		if !strings.HasPrefix(o, "https://") {
			errs.Addf(fmt.Sprintf("origins[%d]", i), "must start with https://")
		}
	}
	return errs.Err()
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad(t *testing.T) {
	path := writeFile(t, `
name: waft
http:
  addr: localhost
  timeout: 5s
  origins: [https://a, https://b]
db:
  user: admin
  password: vault://kv/db#password
`)
	cfg := testConfig{HTTP: testHTTP{Port: 8080, Timeout: time.Minute}} // defaults
	if err := Load(t.Context(), path, &cfg); err != nil {
		t.Fatal(err)
	}
	want := testConfig{
		Name: "waft",
		HTTP: testHTTP{Addr: "localhost", Port: 8080, Timeout: 5 * time.Second, Origins: []string{"https://a", "https://b"}},
		DB:   testDB{User: NewSensitive("admin"), Password: mustRef("vault://kv/db#password")},
	}
	if fmt.Sprint(cfg.HTTP) != fmt.Sprint(want.HTTP) || cfg.Name != want.Name || !reflect.DeepEqual(cfg.DB, want.DB) {
		t.Errorf("cfg = %+v, want %+v", cfg, want)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate = %v", err)
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		want    []string
		notWant string
	}{
		{name: "unknown field", yaml: "name: x\nhttp:\n  adress: y\n", want: []string{"line 3: field adress not found"}},
		{name: "all problems", yaml: "bogus: 1\nhttp:\n  port: hunter2-secret\n", want: []string{"line 1: field bogus not found", "line 3: invalid value for int"}, notWant: "hunter2"},
		{name: "short value scrubbed", yaml: "http:\n  port: pw\n", want: []string{"line 2: invalid value for int"}, notWant: "pw`"},
		{name: "duplicate key", yaml: "name: a\nname: b\n", want: []string{`line 2: mapping key "name" already defined`}},
		{name: "secret literal", yaml: "db:\n  password: hunter2\n", want: []string{"line 2: invalid secret reference"}, notWant: "hunter2"},
		{name: "secret not scalar", yaml: "db:\n  password: [a]\n", want: []string{"line 2: secret reference must be a string"}},
		{name: "two documents", yaml: "name: a\n---\nname: b\n", want: []string{"only one YAML document"}},
		{name: "syntax", yaml: "name: [\n", want: []string{"line 1: invalid YAML syntax"}},
		{name: "float port", yaml: "http:\n  port: 8080.9\n", want: []string{"line 2: cannot unmarshal !!float into int"}, notWant: "8080"},
		{name: "float into int list", yaml: "ports: [1, 2.5]\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "float into map", yaml: "limits:\n  a: 0.5\n", want: []string{"line 2: cannot unmarshal !!float into uint16"}},
		{name: "float into pointer", yaml: "retries: 1.5\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "float through alias", yaml: "x: &n 1.5\nhttp:\n  port: *n\n", want: []string{"line 1: field x not found", "line 1: cannot unmarshal !!float into int"}},
		{name: "float through merge", yaml: "extra: &e {weight: 2.5}\nnested:\n  <<: *e\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "float through merge list", yaml: "extra: &e {weight: 2.5}\nnested:\n  <<: [*e]\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "float into inline", yaml: "inline_n: 3.25\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "float into inline map", yaml: "other: 3.25\n", want: []string{"line 1: cannot unmarshal !!float into int"}},
		{name: "unknown anchor", yaml: "db:\n  password: *hunter2\n", want: []string{"unknown anchor referenced"}, notWant: "hunter2"},
		{name: "backtick value", yaml: "http:\n  port: '`s3cr3t'\n", want: []string{"line 2: invalid value for int"}, notWant: "s3cr3t"},
		{name: "backticks and quotes", yaml: "http:\n  port: \"a`b'c`d into x\"\n", want: []string{"line 2: invalid value for int"}, notWant: "`"},
		{name: "custom tag", yaml: "http:\n  port: !s3cr3t x\n", want: []string{"line 2: invalid value for int"}, notWant: "s3cr3t"},
		{name: "odd key withheld", yaml: "\"s3cr3t value\": 1\n", want: []string{"line 1: field (name withheld) not found"}, notWant: "s3cr3t"},
		{name: "odd duplicate key withheld", yaml: "\"s3 cr3t\": 1\n\"s3 cr3t\": 2\n", want: []string{"line 2: duplicate mapping key, first defined at line 1"}, notWant: "cr3t"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst any = &testConfig{}
			if strings.HasPrefix(tt.name, "float into") || strings.Contains(tt.name, "merge") {
				dst = &testShapes{}
			}
			err := Decode([]byte(tt.yaml), dst)
			if err == nil {
				t.Fatal("Decode succeeded")
			}
			if de := (*DecodeError)(nil); !errors.As(err, &de) {
				t.Errorf("error %T is not a *DecodeError", err)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			if tt.notWant != "" && strings.Contains(err.Error(), tt.notWant) {
				t.Errorf("error %q leaks %q", err, tt.notWant)
			}
		})
	}
}

func TestDecodeEmpty(t *testing.T) {
	cfg := testConfig{Name: "default"}
	for _, in := range []string{"", "\n", "# only a comment\n"} {
		if err := Decode([]byte(in), &cfg); err != nil || cfg.Name != "default" {
			t.Errorf("Decode(%q) = %v, name %q", in, err, cfg.Name)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	big := writeFile(t, "name: "+strings.Repeat("x", MaxFileBytes)+"\n")
	tests := []struct{ name, path, want string }{
		{"missing", filepath.Join(t.TempDir(), "nope.yaml"), "no such file"},
		{"too large", big, "larger than"},
		{"invalid", writeFile(t, "nope: 1\n"), "config.yaml: line 1: field nope not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg testConfig
			err := Load(t.Context(), tt.path, &cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.HasPrefix(err.Error(), "config: ") {
				t.Errorf("Load = %v, want %q", err, tt.want)
			}
		})
	}
	var de *DecodeError
	if err := Load(t.Context(), tests[2].path, &testConfig{}); !errors.As(err, &de) || len(de.Problems) != 1 {
		t.Errorf("Load error %v is not a DecodeError with one problem", err)
	}
}

func TestEnvApply(t *testing.T) {
	var cfg testConfig
	cfg.HTTP.Origins = []string{"https://default"}
	env := Env{
		"A_STRING":   &cfg.Name,
		"A_INT":      &cfg.HTTP.Port,
		"A_BOOL":     &cfg.HTTP.Debug,
		"A_DURATION": &cfg.HTTP.Timeout,
		"A_LIST":     &cfg.HTTP.Origins,
		"A_SECRET":   &cfg.DB.Password,
		"A_USER":     &cfg.DB.User,
		"A_UNSET":    &cfg.HTTP.Addr,
	}
	vars := map[string]string{
		"A_STRING":   "waft",
		"A_INT":      " 9090 ",
		"A_BOOL":     "true",
		"A_DURATION": "1m30s",
		"A_LIST":     "https://a, ,https://b ,",
		"A_SECRET":   "env://DB_PASSWORD",
		"A_USER":     "admin",
	}
	if err := env.Apply(lookup(vars)); err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "waft" || cfg.HTTP.Port != 9090 || !cfg.HTTP.Debug || cfg.HTTP.Timeout != 90*time.Second ||
		!slices.Equal(cfg.HTTP.Origins, []string{"https://a", "https://b"}) || cfg.DB.Password.String() != "env://DB_PASSWORD" ||
		cfg.DB.User.Reveal() != "admin" || cfg.HTTP.Addr != "" {
		t.Errorf("cfg = %#v", cfg)
	}
}

func TestEnvApplyEmptyValues(t *testing.T) {
	cfg := testConfig{Name: "x", HTTP: testHTTP{Origins: []string{"a"}}}
	env := Env{"S": &cfg.Name, "L": &cfg.HTTP.Origins}
	if err := env.Apply(lookup(map[string]string{"S": "", "L": ""})); err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "" || cfg.HTTP.Origins == nil || len(cfg.HTTP.Origins) != 0 {
		t.Errorf("cfg = %#v", cfg)
	}
}

func TestEnvApplyErrors(t *testing.T) {
	var (
		n      int
		b      bool
		d      time.Duration
		ref    SecretRef
		f      float64
		nilInt *int
	)
	env := Env{
		"E_INT":      &n,
		"E_BOOL":     &b,
		"E_DURATION": &d,
		"E_SECRET":   &ref,
		"E_FLOAT":    &f,
		"E_NIL":      nilInt,
		"E_NIL_ANY":  nil,
	}
	vars := map[string]string{
		"E_INT":      "s3cret-int",
		"E_BOOL":     "s3cret-bool",
		"E_DURATION": "s3cret-dur",
		"E_SECRET":   "s3cret-literal",
	}
	err := env.Apply(lookup(vars))
	var errs *Errors
	if !errors.As(err, &errs) {
		t.Fatalf("Apply = %v, want *Errors", err)
	}
	want := []string{
		"E_BOOL: must be true or false",
		"E_DURATION: must be a duration such as 30s or 5m",
		"E_FLOAT: unsupported target type *float64",
		"E_INT: must be an integer",
		"E_NIL: target is a nil pointer",
		"E_NIL_ANY: unsupported target type <nil>",
		"E_SECRET: " + ErrInvalidSecretRef.Error(),
	}
	if got := strings.Split(err.Error(), "\n"); !slices.Equal(got, want) {
		t.Errorf("errors:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error leaks a value: %v", err)
	}
	if n != 0 || b || d != 0 || !ref.IsZero() {
		t.Error("invalid values changed fields")
	}
}

func lookup(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

func TestValidateCollectsAllErrors(t *testing.T) {
	cfg := testConfig{HTTP: testHTTP{Port: 0, Origins: []string{"https://ok", "http://bad"}}, DB: testDB{}}
	err := cfg.Validate()
	want := []string{
		"name: must not be empty",
		"http.addr: must not be empty",
		"http.port: must be between 1 and 65535, got 0",
		"http.origins[1]: must start with https://",
		"db.password: " + ErrInvalidSecretRef.Error(),
	}
	if err == nil {
		t.Fatal("Validate succeeded")
	}
	if got := strings.Split(err.Error(), "\n"); !slices.Equal(got, want) {
		t.Errorf("errors:\n%s\nwant:\n%s", err, strings.Join(want, "\n"))
	}
	var errs *Errors
	if !errors.As(err, &errs) || errs.Len() != len(want) || errs.Fields()[1].Path != "http.addr" {
		t.Errorf("error is not an *Errors with %d fields: %#v", len(want), err)
	}
}

func TestErrorsNest(t *testing.T) {
	inner := &Errors{}
	inner.Add("", "whole section is wrong")
	inner.Add("[0]", "first item")
	inner.Add("name", "bad")
	tests := []struct {
		name   string
		prefix string
		err    error
		want   []string
	}{
		{"nil", "a", nil, nil},
		{"errors", "a", inner.Err(), []string{"a: whole section is wrong", "a[0]: first item", "a.name: bad"}},
		{"field error", "a", FieldError{Path: "b", Message: "m"}, []string{"a.b: m"}},
		{"wrapped", "a", fmt.Errorf("ctx: %w", FieldError{Path: "b", Message: "m"}), []string{"a.b: m"}},
		{"plain", "a", errors.New("boom"), []string{"a: boom"}},
		{"empty prefix", "", FieldError{Path: "b", Message: "m"}, []string{"b: m"}},
		{"no path", "", FieldError{Message: "m"}, []string{"m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs Errors
			errs.Nest(tt.prefix, tt.err)
			var got []string
			for _, fe := range errs.Fields() {
				got = append(got, fe.Error())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
	var empty Errors
	if empty.Err() != nil {
		t.Error("empty Errors.Err() != nil")
	}
}

func TestSecretRef(t *testing.T) {
	tests := []struct {
		in     string
		scheme string // "" means invalid
	}{
		{"env://DB_PASSWORD", "env"},
		{"env://_x1", "env"},
		{"file:///run/secrets/db", "file"},
		{"vault://secret/data/db#password", "vault"},
		{"vault://kv#api-key.v2", "vault"},
		{"", ""},
		{"hunter2", ""},
		{"env://", ""},
		{"env://1ABC", ""},
		{"env://A-B", ""},
		{"ENV://A", ""},
		{"file://relative/path", ""},
		{"file:///", ""},
		{"file:///a/../etc/passwd", ""},
		{"file:///a//b", ""},
		{"file:///a b", ""},
		{"file:///a\u009bb", ""},      // C1 control (CSI)
		{"file:///a\u0085b", ""},      // next line
		{"file:///a\u2028b", ""},      // line separator
		{"file:///a\u202eb", ""},      // bidirectional override
		{"file:///a\xffb", ""},        // invalid UTF-8
		{"file:///caf\u00e9", "file"}, // printable non-ASCII is fine
		{"vault://path", ""},
		{"vault://path#", ""},
		{"vault://#key", ""},
		{"vault://a//b#k", ""},
		{"vault://a/../b#k", ""},
		{"vault://a/b#k#k", ""},
		{"https://example.com", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			ref, err := ParseSecretRef(tt.in)
			if tt.scheme == "" {
				if !errors.Is(err, ErrInvalidSecretRef) {
					t.Fatalf("ParseSecretRef = %q, %v; want ErrInvalidSecretRef", ref, err)
				}
				if err.Error() != ErrInvalidSecretRef.Error() {
					t.Errorf("error %q is not the fixed message, it may leak the input", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSecretRef = %v", err)
			}
			if ref.Scheme() != tt.scheme || ref.String() != tt.in || ref.LogValue().String() != tt.in {
				t.Errorf("scheme %q, string %q, log %q", ref.Scheme(), ref.String(), ref.LogValue())
			}
		})
	}
}

func TestSecretRefZeroAndText(t *testing.T) {
	var ref SecretRef
	if !ref.IsZero() || ref.String() != "" || ref.Scheme() != "" || ref.Validate() != ErrInvalidSecretRef {
		t.Errorf("zero: String %q, Scheme %q, Validate %v", ref.String(), ref.Scheme(), ref.Validate())
	}
	if err := ref.UnmarshalText([]byte("hunter2")); err != ErrInvalidSecretRef || !ref.IsZero() {
		t.Errorf("UnmarshalText(literal) = %v, ref %v", err, ref)
	}
	if err := ref.UnmarshalText([]byte("env://X")); err != nil || ref.String() != "env://X" || ref.Validate() != nil {
		t.Errorf("UnmarshalText(valid) = %v, ref %v", err, ref)
	}
	if err := ref.UnmarshalText(nil); err != nil || !ref.IsZero() {
		t.Errorf("UnmarshalText(empty) = %v, ref %v", err, ref)
	}
}

// mustRef parses a reference that the test knows is valid.
func mustRef(s string) SecretRef {
	ref, err := ParseSecretRef(s)
	if err != nil {
		panic(err)
	}
	return ref
}

func TestSensitive(t *testing.T) {
	s := NewSensitive("admin")
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "user", s)
	for _, got := range []string{s.String(), s.GoString(), fmt.Sprint(s), fmt.Sprintf("%v %s %#v", s, s, s), buf.String()} {
		if strings.Contains(got, "admin") || !strings.Contains(got, Redacted) {
			t.Errorf("leaks or does not redact: %q", got)
		}
	}
	if txt, _ := s.MarshalText(); string(txt) != Redacted {
		t.Errorf("MarshalText = %s", txt)
	}
	if s.Reveal() != "admin" || s.IsZero() || !(Sensitive{}).IsZero() {
		t.Errorf("Reveal = %q", s.Reveal())
	}
	var u Sensitive
	if err := u.UnmarshalText([]byte("admin")); err != nil || u.Reveal() != s.Reveal() {
		t.Errorf("UnmarshalText = %v", err)
	}
}

func TestDescribe(t *testing.T) {
	cfg := testConfig{
		Name: "waft",
		HTTP: testHTTP{Addr: "localhost", Port: 8080, Timeout: 30 * time.Second, Origins: []string{"https://a"}},
		DB:   testDB{User: NewSensitive("admin"), Password: mustRef("env://DB_PASSWORD")},
	}
	got, err := Describe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := `name: waft
http:
  addr: localhost
  port: 8080
  debug: false
  timeout: 30s
  origins:
    - https://a
db:
  user: '[redacted]'
  password: env://DB_PASSWORD
`
	if got != want {
		t.Errorf("Describe =\n%s\nwant\n%s", got, want)
	}
	// Describe output decodes back, except for redacted values.
	var back testConfig
	if err := Decode([]byte(got), &back); err != nil || back.HTTP.Timeout != 30*time.Second {
		t.Errorf("round trip: %v, %+v", err, back)
	}
	if _, err := Describe(func() {}); err == nil {
		t.Error("Describe(func) succeeded")
	}
}
