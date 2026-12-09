package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// secretValuer logs itself as a group that contains a secret.
type secretValuer struct{ token string }

func (s secretValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("token", s.token), slog.String("user", "bob"))
}

// emailValuer logs itself as a plain string with an email address.
type emailValuer struct{}

func (emailValuer) LogValue() slog.Value { return slog.StringValue("owner alice@example.com") }

type user struct {
	Name  string
	Email string
}

func TestAttr(t *testing.T) {
	r := newDefault(t)
	tests := []struct {
		name string
		in   slog.Attr
		want string // slog.Value.String() of the result
	}{
		{"sensitive key", slog.String("password", "hunter2"), "[redacted]"},
		{"sensitive int", slog.Int("pin_token", 1234), "[redacted]"},
		{"sensitive group", slog.Group("credentials", slog.String("user", "bob")), "[redacted]"},
		{"string pattern", slog.String("msg", "mail alice@example.com"), "mail [redacted]"},
		{"string plain", slog.String("msg", "hello"), "hello"},
		{"int", slog.Int("n", 3), "3"},
		{"duration", slog.Duration("d", time.Second), "1s"},
		{"nested group", slog.Group("req", slog.String("authorization", "Basic x"), slog.Int("n", 1)), "[authorization=[redacted] n=1]"},
		{"log valuer group", slog.Any("auth", secretValuer{token: "t"}), "[token=[redacted] user=bob]"},
		{"log valuer string", slog.Any("v", emailValuer{}), "owner [redacted]"},
		{"error with secret", slog.Any("err", errors.New("bad password=x")), "bad password=[redacted]"},
		{"error plain", slog.Any("err", errors.New("boom")), "boom"},
		{"any with secret", slog.Any("u", user{Name: "a", Email: "a@b.io"}), "[redacted]"},
		{"any plain", slog.Any("u", user{Name: "a"}), "{Name:a Email:}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.Attr(tt.in)
			if got.Key != tt.in.Key {
				t.Errorf("key = %q, want %q", got.Key, tt.in.Key)
			}
			if s := got.Value.String(); s != tt.want {
				t.Errorf("value = %q, want %q", s, tt.want)
			}
		})
	}
}

func TestAttrDoesNotMutateGroup(t *testing.T) {
	r := newDefault(t)
	inner := []slog.Attr{slog.String("token", "abc"), slog.String("email", "a@b.io")}
	a := slog.Attr{Key: "g", Value: slog.GroupValue(inner...)}
	_ = r.Attr(a)
	if inner[0].Value.String() != "abc" || a.Value.Group()[0].Value.String() != "abc" {
		t.Error("Attr changed the caller's group")
	}
}

func newJSONLogger(t *testing.T, r *Redactor) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(NewHandler(h, r)), &buf
}

func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("bad log line %q: %v", buf.String(), err)
	}
	buf.Reset()
	return m
}

func TestHandler(t *testing.T) {
	r := newDefault(t)
	log, buf := newJSONLogger(t, r)

	log.Info("login by alice@example.com",
		"password", "hunter2",
		"auth", secretValuer{token: "t"},
		slog.Group("req", "url", "https://x.io/?q=1", "header", "Bearer "+testGitHub),
		"count", 3,
	)
	got := decode(t, buf)
	if got["msg"] != "login by [redacted]" {
		t.Errorf("msg = %v", got["msg"])
	}
	if got["password"] != "[redacted]" {
		t.Errorf("password = %v", got["password"])
	}
	if auth := got["auth"].(map[string]any); auth["token"] != "[redacted]" || auth["user"] != "bob" {
		t.Errorf("auth = %v", auth)
	}
	if req := got["req"].(map[string]any); req["header"] != "Bearer [redacted]" || req["url"] != "https://x.io/?q=1" {
		t.Errorf("req = %v", req)
	}
	if got["count"] != 3.0 {
		t.Errorf("count = %v", got["count"])
	}
	if strings.Contains(buf.String(), "hunter2") {
		t.Error("secret leaked")
	}
}

func TestHandlerWithAttrsAndGroups(t *testing.T) {
	r := newDefault(t)
	log, buf := newJSONLogger(t, r)

	log.With("api_key", "k1", "svc", "s").WithGroup("").WithGroup("db").With("dsn", "postgres://u:p@h/db").Info("ok", "rows", 2)
	got := decode(t, buf)
	if got["api_key"] != "[redacted]" || got["svc"] != "s" {
		t.Errorf("with attrs = %v", got)
	}
	db := got["db"].(map[string]any)
	if db["dsn"] != "postgres://u:[redacted]@h/db" || db["rows"] != 2.0 {
		t.Errorf("db group = %v", db)
	}

	log.WithGroup("credentials").With("user", "bob").Info("ok", "id", 7)
	got = decode(t, buf)
	creds := got["credentials"].(map[string]any)
	if creds["user"] != "[redacted]" || creds["id"] != "[redacted]" {
		t.Errorf("sensitive group = %v", creds)
	}
}

func TestHandlerURLCredentials(t *testing.T) {
	r := newDefault(t)
	log, buf := newJSONLogger(t, r)
	dsn := "postgres://u:alpha@hunter2@db:5432/x"
	log.Info("dial "+dsn, "dsn", dsn, "err", errors.New("dial "+dsn))
	got := decode(t, buf)
	want := "postgres://u:[redacted]@db:5432/x"
	if got["msg"] != "dial "+want || got["dsn"] != want || got["err"] != "dial "+want {
		t.Errorf("got %v", got)
	}
}

// leakyError has a clean Error message but leaks a secret through every
// other representation a handler might use.
type leakyError struct{}

func (leakyError) Error() string                { return "boom" }
func (leakyError) MarshalText() ([]byte, error) { return []byte("password=hunter2"), nil }
func (leakyError) MarshalJSON() ([]byte, error) { return []byte(`"password=hunter2"`), nil }
func (leakyError) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "password=hunter2") }

// valuerError logs itself as text with a secret.
type valuerError struct{}

func (valuerError) Error() string        { return "boom" }
func (valuerError) LogValue() slog.Value { return slog.StringValue("password=hunter2") }

func TestHandlerErrorRepresentation(t *testing.T) {
	r := newDefault(t)
	for name, newHandler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(NewHandler(newHandler(&buf), r))
			log.Info("x", "err", leakyError{}, "valuer", valuerError{}, slog.Group("g", "err", leakyError{}))
			out := buf.String()
			if strings.Contains(out, "hunter2") {
				t.Errorf("secret leaked: %s", out)
			}
			if !strings.Contains(out, "boom") || !strings.Contains(out, "password=[redacted]") {
				t.Errorf("unexpected output: %s", out)
			}
		})
	}
	if v := r.Attr(slog.Any("err", leakyError{})).Value; v.Kind() != slog.KindString || v.String() != "boom" {
		t.Errorf("Attr(error) = %v (%v), want string %q", v, v.Kind(), "boom")
	}
}

// leakyValue prints cleanly but marshals to a secret, like a type whose
// String method hides a field that its JSON or text encoding exposes.
type leakyValue struct{}

func (leakyValue) String() string               { return "ok" }
func (leakyValue) MarshalJSON() ([]byte, error) { return []byte(`"password=hunter2"`), nil }
func (leakyValue) MarshalText() ([]byte, error) { return []byte("password=hunter2"), nil }

func TestHandlerAnyRepresentation(t *testing.T) {
	r := newDefault(t)
	for name, newHandler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(NewHandler(newHandler(&buf), r))
			log.Info("x", "v", leakyValue{}, slog.Group("g", "v", leakyValue{}))
			out := buf.String()
			if strings.Contains(out, "hunter2") {
				t.Errorf("secret leaked: %s", out)
			}
			if !strings.Contains(out, "ok") {
				t.Errorf("unexpected output: %s", out)
			}
		})
	}
	if v := r.Attr(slog.Any("v", leakyValue{})).Value; v.Kind() != slog.KindString || v.String() != "ok" {
		t.Errorf("Attr(any) = %v (%v), want string %q", v, v.Kind(), "ok")
	}
}

func TestHandlerEnabled(t *testing.T) {
	r := newDefault(t)
	h := NewHandler(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelWarn}), r)
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("info enabled")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("error disabled")
	}
}

func TestHandlerDoesNotMutateRecord(t *testing.T) {
	r := newDefault(t)
	h := NewHandler(slog.NewTextHandler(&bytes.Buffer{}, nil), r)
	rec := slog.NewRecord(time.Now(), slog.LevelInfo, "mail a@b.io", 0)
	rec.AddAttrs(slog.String("token", "abc"))
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if rec.Message != "mail a@b.io" {
		t.Errorf("message changed: %q", rec.Message)
	}
	rec.Attrs(func(a slog.Attr) bool {
		if a.Value.String() != "abc" {
			t.Errorf("attr changed: %v", a)
		}
		return true
	})
}

func TestNewHandlerPanics(t *testing.T) {
	r := newDefault(t)
	next := slog.NewTextHandler(&bytes.Buffer{}, nil)
	for name, f := range map[string]func(){
		"nil handler":  func() { NewHandler(nil, r) },
		"nil redactor": func() { NewHandler(next, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			f()
		})
	}
}

func TestZeroAttrStaysOmitted(t *testing.T) {
	r := newDefault(t)
	if got := r.Attr(slog.Attr{}); !got.Equal(slog.Attr{}) {
		t.Errorf("Attr(zero) = %v, want the zero Attr", got)
	}
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
	log.Info("x", slog.Attr{}, slog.Group("g", slog.Attr{}, "k", "v"))
	log.WithGroup("password").Info("y", slog.Attr{}, "k", "v")
	out := buf.String()
	if strings.Contains(out, `"":`) || strings.Contains(out, "<nil>") {
		t.Errorf("zero attribute became a field: %s", out)
	}
	if !strings.Contains(out, `"g":{"k":"v"}`) || !strings.Contains(out, `"password":{"k":"[redacted]"}`) {
		t.Errorf("unexpected output: %s", out)
	}
}

// emptyValuer logs itself as an empty group.
type emptyValuer struct{}

func (emptyValuer) LogValue() slog.Value { return slog.GroupValue() }

// TestEmptyGroupStaysOmitted checks that empty groups, which handlers omit,
// are not turned into masked fields, even under sensitive keys.
func TestEmptyGroupStaysOmitted(t *testing.T) {
	r := newDefault(t)
	for _, a := range []slog.Attr{slog.Group("credentials"), slog.Any("password", emptyValuer{}), slog.Group("g")} {
		got := r.Attr(a)
		if got.Key != a.Key || got.Value.Kind() != slog.KindGroup || len(got.Value.Group()) != 0 {
			t.Errorf("Attr(%v) = %v, want an empty group", a, got)
		}
	}
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
	log.Info("a", slog.Group("credentials"), slog.Any("token", emptyValuer{}), "k", "v")
	log.With(slog.Group("credentials"), slog.Any("token", emptyValuer{})).Info("b", "k", "v")
	log.WithGroup("password").Info("c", slog.Group("g"), slog.Any("empty", emptyValuer{}), "k", "v")
	log.WithGroup("password").With(slog.Group("g"), slog.Any("empty", emptyValuer{})).Info("d", "k", "v")
	out := buf.String()
	for _, s := range []string{"credentials", "token", `"g"`, "empty"} {
		if strings.Contains(out, s) {
			t.Errorf("empty group %s became a field: %s", s, out)
		}
	}
	if strings.Count(out, `"k":"v"`) != 2 || strings.Count(out, `"password":{"k":"[redacted]"}`) != 2 {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestHandlerWithEmptyGroupName(t *testing.T) {
	h := NewHandler(slog.NewJSONHandler(&bytes.Buffer{}, nil), newDefault(t))
	if h.WithGroup("") != slog.Handler(h) {
		t.Error("WithGroup(\"\") did not return the handler itself")
	}
}

// derefError dereferences its receiver, so a typed nil panics.
type derefError struct{ msg string }

func (e *derefError) Error() string { return e.msg }

// derefStringer dereferences its receiver, so a typed nil panics.
type derefStringer struct{ s string }

func (p *derefStringer) String() string { return p.s }

// panicky panics in every method that logging might call.
type panicky struct{}

func (panicky) Error() string        { panic("boom hunter2") }
func (panicky) LogValue() slog.Value { panic("boom hunter2") }

type panickyStringer struct{}

func (panickyStringer) String() string { panic("boom hunter2") }

type panickyFormatter struct{}

func (panickyFormatter) Format(fmt.State, rune) { panic("boom hunter2") }

// panickyValuer panics in LogValue only.
type panickyValuer struct{}

func (panickyValuer) LogValue() slog.Value { panic("boom hunter2") }

// TestUserCodePanics checks every entry point that calls methods of the
// values it is given: a panic, or a typed nil whose method dereferences its
// receiver, yields a mask, never the panic or the original value.
func TestUserCodePanics(t *testing.T) {
	values := map[string]any{
		"nil error":       (*derefError)(nil),
		"nil stringer":    (*derefStringer)(nil),
		"panicky error":   panicky{},
		"panicky string":  panickyStringer{},
		"panicky format":  panickyFormatter{},
		"panicky valuer":  panickyValuer{},
		"group of valuer": slog.GroupValue(slog.Any("v", panickyValuer{})),
	}
	leaked := func(s string) bool {
		return strings.Contains(s, "hunter2") || strings.Contains(s, "boom") || strings.Contains(s, "PANIC")
	}
	for _, rd := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		for name, v := range values {
			for _, key := range []string{"v", "token"} {
				a := slog.Any(key, v)
				if s := rd.Attr(a).Value.String(); leaked(s) {
					t.Errorf("%s: Attr(%s) = %q", name, key, s)
				}
				var buf bytes.Buffer
				h := NewHandler(slog.NewJSONHandler(&buf, nil), rd)
				slog.New(h).Info("m", a)
				slog.New(h.WithAttrs([]slog.Attr{a})).Info("m")
				slog.New(h.WithGroup("secret")).Info("m", a)
				if leaked(buf.String()) {
					t.Errorf("%s: handler output %s", name, buf.String())
				}
			}
		}
		for _, err := range []error{(*derefError)(nil), panicky{}} {
			if got := rd.Error(err); got != Mask {
				t.Errorf("Error(%T) = %q, want %q", err, got, Mask)
			}
		}
	}
	// A typed nil error is passed on as a mask, the way a panic is.
	if v := newDefault(t).Attr(slog.Any("err", (*derefError)(nil))).Value; v.String() != Mask {
		t.Errorf("Attr(nil error) = %q, want %q", v.String(), Mask)
	}
}

// TestSensitiveMaskKept checks that the value of a sensitive key that is
// a mask already is kept as it is, with or without a hash key: a hashed
// mask is a correlation token, made by an earlier redaction with a key,
// and redacting the record again (a second handler, a redactor without
// the key) must not lose it. Without a hash key, the value of a sensitive
// key was the plain mask whatever it held, while String, Header and URL
// keep a mask that is there; with a key, it was kept.
func TestSensitiveMaskKept(t *testing.T) {
	const token = "[redacted:0123abcd]"
	for _, r := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		hashed := r.hashKey != nil
		for _, a := range []slog.Attr{
			slog.String("password", token),
			slog.String("password", Mask),
			slog.Any("password", slog.StringValue(token)),
		} {
			if got := r.Attr(a); got.Value.String() != a.Value.String() {
				t.Errorf("hashed=%v: Attr(%v) = %v, want the mask kept", hashed, a, got)
			}
			// Through a handler, twice, and under a sensitive group.
			for _, h := range []func(slog.Handler) *slog.Logger{
				func(next slog.Handler) *slog.Logger { return slog.New(NewHandler(next, r)) },
				func(next slog.Handler) *slog.Logger { return slog.New(NewHandler(NewHandler(next, r), r)) },
			} {
				var c capture
				h(&c).Info("m", a)
				if got := c.attrs[0].Value.String(); got != a.Value.String() {
					t.Errorf("hashed=%v: handler wrote %q, want %q", hashed, got, a.Value.String())
				}
			}
		}
		// Under a sensitive group, whose every attribute is masked.
		var c capture
		slog.New(NewHandler(&c, r)).WithGroup("password").Info("m", "k", token)
		if got := c.attrs[0].Value.String(); got != token { // capture keeps no group
			t.Errorf("hashed=%v: under a sensitive group: %q", hashed, got)
		}
		// A value that is not a mask is still masked, and hashed with a
		// key.
		got := r.Attr(slog.String("password", "hunter2")).Value.String()
		if hashed && (got == Mask || !isMask(got)) || !hashed && got != Mask {
			t.Errorf("hashed=%v: password = %q", hashed, got)
		}
		// Header and URL keep a mask that is there, as before.
		if h := r.Header(http.Header{"Authorization": {token}}); h["Authorization"][0] != token {
			t.Errorf("hashed=%v: Header = %q", hashed, h["Authorization"])
		}
	}
}
