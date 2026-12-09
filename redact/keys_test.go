package redact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// textStringer is a value whose String method writes the given text.
type textStringer string

func (s textStringer) String() string { return string(s) }

// TestURLPasswordWithRules checks that the URL passwords of a message and
// what the rules match in it are found in the same text, and masked
// together: masking the password first took the opening quote of
// `"password":"alice@example.com hunter2"` for part of one, and the rule
// for a quoted value, which no longer saw the quote, stopped at the space
// and left "hunter2". Each form is checked through Error, Attr (as an
// error, wrapped, and as a Stringer) and a handler, with and without a
// hash key, and Error is checked to be a fixed point.
func TestURLPasswordWithRules(t *testing.T) {
	inputs := []string{
		`{"password":"alice@example.com hunter2"}`,
		`{'password':'alice@example.com hunter2'}`,
		`{"password": "alice@example.com hunter2"}`,
		`password:'alice@example.com hunter2'`,
		`password:"alice@example.com hunter2"`,
		`password="alice@example.com hunter2"`,
		`password='alice@example.com hunter2'`,
		`{"token":"bob@example.io hunter2"}`,
		`{"secret":"u:p@db hunter2"}`,
		`{"api_key":"alice@example.com:x@y hunter2"}`,
		`config {"password":"alice@example.com hunter2","user":"bob"}`,
		`dial postgres://u:alice@example.com@db/x {"password":"alice@example.com hunter2"}`,
	}
	for _, r := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		hashed := r.hashKey != nil
		for _, in := range inputs {
			for _, err := range []error{errors.New(in), fmt.Errorf("w: %w", errors.New(in))} {
				once := r.Error(err)
				if strings.Contains(once, "hunter2") {
					t.Errorf("hashed=%v: Error(%q) = %q", hashed, err, once)
				}
				if twice := r.Error(errors.New(once)); twice != once {
					t.Errorf("hashed=%v: Error(%q) not idempotent: %q, then %q", hashed, err, once, twice)
				}
				if a := r.Attr(slog.Any("err", err)).Value.String(); strings.Contains(a, "hunter2") {
					t.Errorf("hashed=%v: Attr(%q) = %q", hashed, err, a)
				}
				var buf bytes.Buffer
				slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r)).Info("m", "err", err)
				if strings.Contains(buf.String(), "hunter2") {
					t.Errorf("hashed=%v: handler wrote %s", hashed, buf.String())
				}
			}
			if a := r.Attr(slog.Any("v", textStringer(in))).Value.String(); strings.Contains(a, "hunter2") {
				t.Errorf("hashed=%v: Attr(Stringer %q) = %q", hashed, in, a)
			}
		}
	}
	// The exact message of the report, under the default rules.
	r := newDefault(t)
	in := `{"password":"alice@example.com hunter2"}`
	if got := r.Error(errors.New(in)); strings.Contains(got, "hunter2") || strings.Contains(got, "alice") {
		t.Errorf("Error(%q) = %q", in, got)
	}
}

// FuzzErrorURLRules checks that Error is a fixed point when the rules and
// the URL passwords of a message cover parts of the same text, that the
// value of a quoted JSON password is never left in part, and that a
// value written by a String method is passed on as it is or masked whole.
func FuzzErrorURLRules(f *testing.F) {
	f.Add(`{"password":"alice@example.com hunter2"}`, "u")
	f.Add(`{'password':'a:b@c hunter2'}`, "x:y@z")
	f.Add("dial postgres://u:p@ss@db/x password=a@b", "//[redacted:0123abcd]:x@h")
	f.Add(Mask+":"+Mask+"@h", "a:"+Mask+Mask+"@b")
	f.Add("x", "\nhunter2") // a line end ends a quoted value: not planted
	rs := []*Redactor{newDefault(f), newDefault(f, WithHashKey([]byte("k")))}
	f.Fuzz(func(t *testing.T, s, pw string) {
		for _, r := range rs {
			once := r.Error(errors.New(s))
			if twice := r.Error(errors.New(once)); twice != once {
				t.Fatalf("not idempotent: %q -> %q -> %q", s, once, twice)
			}
			// A quoted value ends at a line end, by design (see the
			// unterminated assignment in TestString): a password with
			// one is not planted.
			if strings.ContainsAny(pw, "\"\\ \n") || len(pw) < 4 || strings.Contains(Mask, pw) {
				continue
			}
			in := `{"password":"alice@example.com ` + pw + `"}`
			if got := r.Error(errors.New(in)); strings.Contains(got, pw) {
				t.Fatalf("Error(%q) = %q", in, got)
			}
			if got := r.Attr(slog.Any("v", textStringer(s+pw))).Value.String(); got != s+pw && !isMask(got) {
				t.Fatalf("Stringer %q passed on as %q", s+pw, got)
			}
		}
	})
}

// TestNestedStdErrorURLPassword checks that the text the formatter writes
// for a standard library error that wraps another (*fs.PathError,
// *os.LinkError, *os.SyscallError, *net.OpError), and for errors.Join,
// is looked at for URL passwords as an Error method's text is, wherever
// the error is found: inside a slice, a struct, a map or a join, not only
// at the top. The formatter writes that text itself, field by field, and
// it was not marked as an error's message, so a password in a path with
// no scheme, which the url-credentials rule does not match, was logged.
func TestNestedStdErrorURLPassword(t *testing.T) {
	x := errors.New("denied")
	pe := &fs.PathError{Op: "open", Path: "//u:hunter2@db/x", Err: x}
	errs := map[string]error{
		"path":    pe,
		"opaque":  &fs.PathError{Op: "open", Path: "https:u:hunter2@db", Err: x},
		"link":    &os.LinkError{Op: "link", Old: "//u:hunter2@a/x", New: "b", Err: x},
		"syscall": &os.SyscallError{Syscall: "u:hunter2@db", Err: x},
		"join":    errors.Join(errors.New("a"), pe),
		"nested":  &fs.PathError{Op: "open", Path: "p", Err: pe},
		"url":     &url.Error{Op: "Get", URL: "x", Err: pe},
	}
	type holder struct {
		Name string
		Err  error
	}
	for _, r := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		hashed := r.hashKey != nil
		for name, err := range errs {
			for vname, v := range map[string]any{
				"error":  err,
				"slice":  []error{err},
				"struct": holder{"n", err},
				"ptr":    &holder{"n", err},
				"map":    map[string]error{"k": err},
				"any":    []any{1, err},
			} {
				a := r.Attr(slog.Any("v", v)).Value.String()
				if strings.Contains(a, "hunter2") {
					t.Errorf("hashed=%v %s in %s: Attr = %q", hashed, name, vname, a)
				}
				var buf bytes.Buffer
				slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r)).Info("m", "v", v)
				if strings.Contains(buf.String(), "hunter2") {
					t.Errorf("hashed=%v %s in %s: handler wrote %s", hashed, name, vname, buf.String())
				}
			}
			if got := r.Error(err); strings.Contains(got, "hunter2") {
				t.Errorf("hashed=%v %s: Error = %q", hashed, name, got)
			}
		}
	}
	// A struct of plain strings is still not looked at for URLs.
	if got := newDefault(t).Attr(slog.Any("v", holder{"a:b@c", nil})).Value.String(); got != "{Name:a:b@c Err:<nil>}" {
		t.Errorf("plain struct = %q", got)
	}
}

// TestKeysRedacted checks that attribute keys and group names are
// redacted by the pattern rules as values are, in every form an attribute
// is passed on: a plain value, a group and the keys in it, an empty group,
// a value past maxDepth, the value of a sensitive key, a sensitive group
// through a handler, WithAttrs and WithGroup. Whether a key is sensitive
// is found from the key itself, and the result is a fixed point.
func TestKeysRedacted(t *testing.T) {
	const addr = "alice@example.com"
	deep := slog.String(addr, "x")
	for range maxDepth + 1 {
		deep = slog.Group(addr, deep)
	}
	for _, r := range []*Redactor{newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		hashed := r.hashKey != nil
		attrs := map[string]slog.Attr{
			"string":        slog.String(addr, "ok"),
			"any":           slog.Any(addr, 7),
			"group":         slog.Group(addr, slog.String(addr, "ok"), slog.Int("n", 1)),
			"empty group":   slog.Group(addr),
			"deep":          deep,
			"sensitive":     slog.String(addr+".password", "hunter2"),
			"sensitive grp": slog.Group(addr+"_token", slog.String("k", "hunter2")),
			"valuer":        slog.Any(addr, emailValuer{}),
		}
		for name, a := range attrs {
			got := r.Attr(a)
			s := attrText(got)
			// The key itself too: handlers omit an empty group.
			if strings.Contains(s, addr) || strings.Contains(got.Key, addr) {
				t.Errorf("hashed=%v %s: Attr = %s", hashed, name, s)
			}
			if strings.Contains(s, "hunter2") {
				t.Errorf("hashed=%v %s: Attr = %s, the value of a sensitive key kept", hashed, name, s)
			}
			if again := r.Attr(got); !again.Equal(got) {
				t.Errorf("hashed=%v %s: Attr not idempotent: %s, then %s", hashed, name, s, attrText(again))
			}
			// Through a handler, as a record attribute and with WithAttrs.
			var buf bytes.Buffer
			log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
			log.Info("m", a)
			log.With(a).Info("m")
			if out := buf.String(); strings.Contains(out, addr) || strings.Contains(out, "hunter2") {
				t.Errorf("hashed=%v %s: handler wrote %s", hashed, name, out)
			}
		}
		// Group names given to WithGroup, plain and nested, and the keys
		// of a sensitive group, whose values are masked.
		var buf bytes.Buffer
		log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), r))
		log.WithGroup(addr).Info("m", "k", "v")
		log.WithGroup("g").WithGroup("bob@example.com").With(addr, 1).Info("m")
		log.WithGroup("password").Info("m", addr, "hunter2", slog.Group(addr))
		log.WithGroup(addr+".password").Info("m", "k", "hunter2")
		if out := buf.String(); strings.Contains(out, "@example.com") || strings.Contains(out, "hunter2") {
			t.Errorf("hashed=%v: WithGroup wrote %s", hashed, out)
		}
		if out := buf.String(); strings.Count(out, `"k":"v"`) != 1 {
			t.Errorf("hashed=%v: WithGroup lost a plain value: %s", hashed, out)
		}
		// The keys passed on in a sensitive group, that of an empty
		// group included (a record drops it, so it is given directly).
		var c capture
		h := NewHandler(&c, r).WithGroup("password").(*Handler)
		b := budget{left: maxVisits}
		for _, a := range []slog.Attr{slog.Group(addr), slog.String(addr, "hunter2")} {
			got := h.attr(a, &b)
			if strings.Contains(got.Key, addr) || strings.Contains(got.Value.String(), "hunter2") {
				t.Errorf("hashed=%v: in a sensitive group: %v", hashed, got)
			}
		}
	}
	// A key with no match is passed on as it is.
	r := newDefault(t)
	if got := r.Attr(slog.String("user", "bob")); got.Key != "user" {
		t.Errorf("Attr kept no key: %v", got)
	}
}

// TestKeyGrowthCharged checks that a key whose masks are longer than the
// text they replace is charged for what it grows to, as a string value is
// (see [Redactor.redactText]), and that a key the budget cannot pay for is
// not passed on.
func TestKeyGrowthCharged(t *testing.T) {
	r := newDefault(t)
	key := strings.Repeat("a@b.io ", 64<<10/7) // masks are longer
	b := budget{left: maxVisits}
	red, ok := r.key(key, &b)
	if !ok || len(red) <= len(key) || strings.Contains(red, "a@b.io") {
		t.Fatalf("key = %.40q (%d bytes), %v", red, len(red), ok)
	}
	if want := maxVisits - 1 - textCost(len(red)); b.left != want {
		t.Errorf("budget left %d, want %d: the growth was not charged", b.left, want)
	}
	b = budget{left: 1 + textCost(len(key))} // the key, not its growth
	if _, ok := r.key(key, &b); ok || b.left != 0 {
		t.Errorf("a key whose growth does not fit: ok %v, %d left", ok, b.left)
	}
	if got := r.attr(slog.String(key, "v"), &budget{left: 1 + textCost(len(key))}, 0); !got.Equal(restAttr) {
		t.Errorf("Attr past the budget = %.40v", got)
	}
}

// attrText writes a as a handler might, with every key and value.
func attrText(a slog.Attr) string {
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey || a.Key == slog.LevelKey || a.Key == slog.MessageKey {
			return slog.Attr{}
		}
		return a
	}})
	rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "", 0)
	rec.AddAttrs(a)
	_ = h.Handle(context.Background(), rec)
	return buf.String()
}
