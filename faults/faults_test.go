package faults_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

var errRateLimited = faults.New(faults.Limit, "connector.rate_limited", "The upstream rate limit was reached.")

func TestCategory(t *testing.T) {
	tests := []struct {
		cat    faults.Category
		valid  bool
		status int
	}{
		{faults.Internal, true, http.StatusInternalServerError},
		{faults.Retryable, true, http.StatusServiceUnavailable},
		{faults.Permanent, true, http.StatusInternalServerError},
		{faults.Auth, true, http.StatusUnauthorized},
		{faults.Limit, true, http.StatusTooManyRequests},
		{faults.Policy, true, http.StatusForbidden},
		{faults.Invalid, true, http.StatusBadRequest},
		{faults.NotFound, true, http.StatusNotFound},
		{faults.Conflict, true, http.StatusConflict},
		{"", false, http.StatusInternalServerError},
		{"bogus", false, http.StatusInternalServerError},
	}
	seen := map[string]faults.Category{}
	for _, tt := range tests {
		t.Run(string(tt.cat), func(t *testing.T) {
			if got := tt.cat.Valid(); got != tt.valid {
				t.Errorf("Valid() = %v, want %v", got, tt.valid)
			}
			if got := tt.cat.HTTPStatus(); got != tt.status {
				t.Errorf("HTTPStatus() = %d, want %d", got, tt.status)
			}
			msg := tt.cat.DefaultMessage()
			if msg == "" {
				t.Error("DefaultMessage() is empty")
			}
			if tt.valid {
				if other, dup := seen[msg]; dup {
					t.Errorf("DefaultMessage() %q shared with %q", msg, other)
				}
				seen[msg] = tt.cat
			} else if msg != faults.Internal.DefaultMessage() {
				t.Errorf("DefaultMessage() = %q, want the Internal message", msg)
			}
		})
	}
}

func TestErrorString(t *testing.T) {
	tests := []struct {
		name string
		err  *faults.Error
		want string
	}{
		{"code only", &faults.Error{Code: "a.b"}, "a.b"},
		{"empty", &faults.Error{}, ""},
		{"message", faults.New(faults.Invalid, "a.b", "Bad input."), "a.b: Bad input."},
		{"detail", faults.New(faults.Invalid, "a.b", "Bad input.").WithDetail("field x"), "a.b: Bad input.: field x"},
		{"cause", faults.Wrap(io.EOF, faults.Retryable, "a.b", ""), "a.b: EOF"},
		{"all", faults.Wrap(io.EOF, faults.Retryable, "a.b", "M").WithDetail("D"), "a.b: M: D: EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWithMethodsCopy(t *testing.T) {
	base := faults.New(faults.Limit, "a.b", "M").WithAttrs(slog.Int("n", 1))
	d := base.WithDetail("D")
	c := base.WithCause(io.EOF)
	a := base.WithAttrs(slog.String("k", "v"))
	if base.Detail != "" || base.Cause != nil || len(base.Attrs) != 1 {
		t.Fatalf("template was modified: %+v", base)
	}
	if d.Detail != "D" || c.Cause != io.EOF || len(a.Attrs) != 2 {
		t.Fatalf("copies wrong: %+v %+v %+v", d, c, a)
	}
	// Appending to one copy must not affect another copy's attributes.
	a2 := base.WithAttrs(slog.String("k2", "v2"))
	if a.Attrs[1].Key != "k" || a2.Attrs[1].Key != "k2" {
		t.Fatalf("attribute slices share storage: %v %v", a.Attrs, a2.Attrs)
	}
}

func TestErrorsIsAs(t *testing.T) {
	wrapped := fmt.Errorf("fetch: %w", errRateLimited.WithDetail("429 from upstream").WithCause(io.EOF))
	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"same code", wrapped, errRateLimited, true},
		{"cause", wrapped, io.EOF, true},
		{"other code", wrapped, faults.New(faults.Limit, "connector.quota", ""), false},
		{"empty code never matches", &faults.Error{}, &faults.Error{}, false},
		{"plain target", errRateLimited, io.EOF, false},
		{"joined", errors.Join(io.ErrUnexpectedEOF, errRateLimited), errRateLimited, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Errorf("errors.Is = %v, want %v", got, tt.want)
			}
		})
	}

	var fe *faults.Error
	if !errors.As(wrapped, &fe) || fe.Detail != "429 from upstream" {
		t.Errorf("errors.As = %v, %+v", fe != nil, fe)
	}
	if got := errors.Unwrap(faults.Wrap(io.EOF, faults.Internal, "a.b", "")); got != io.EOF {
		t.Errorf("Unwrap = %v, want io.EOF", got)
	}
}

func TestClassification(t *testing.T) {
	inner := faults.Wrap(io.EOF, faults.Retryable, "httpx.unavailable", "Upstream unavailable.")
	outer := faults.Wrap(fmt.Errorf("attempt 3: %w", inner), faults.Permanent, "resilience.budget_exhausted", "")
	var nilErr *faults.Error

	tests := []struct {
		name      string
		err       error
		category  faults.Category
		code      string
		retryable bool
		public    string
		status    int
	}{
		{"nil", nil, faults.Internal, "", false, "", http.StatusOK},
		{"plain", errors.New("db password=hunter2"), faults.Internal, faults.CodeUnknown, false, faults.Internal.DefaultMessage(), 500},
		{"typed nil", nilErr, faults.Internal, faults.CodeUnknown, false, faults.Internal.DefaultMessage(), 500},
		{"deadline", context.DeadlineExceeded, faults.Retryable, faults.CodeDeadlineExceeded, true, faults.Retryable.DefaultMessage(), 503},
		{"wrapped deadline", fmt.Errorf("query: %w", context.DeadlineExceeded), faults.Retryable, faults.CodeDeadlineExceeded, true, faults.Retryable.DefaultMessage(), 503},
		{"canceled", fmt.Errorf("query: %w", context.Canceled), faults.Permanent, faults.CodeCanceled, false, faults.Permanent.DefaultMessage(), 500},
		{"faults wins over context", faults.Wrap(context.DeadlineExceeded, faults.Limit, "a.b", "M"), faults.Limit, "a.b", false, "M", 429},
		{"inner", fmt.Errorf("x: %w", inner), faults.Retryable, "httpx.unavailable", true, "Upstream unavailable.", 503},
		{"outermost wins", outer, faults.Permanent, "resilience.budget_exhausted", false, faults.Permanent.DefaultMessage(), 500},
		{"unknown category", &faults.Error{Code: "a.b", Category: "weird"}, faults.Internal, "a.b", false, faults.Internal.DefaultMessage(), 500},
		{"limit not retryable", errRateLimited, faults.Limit, "connector.rate_limited", false, errRateLimited.Message, 429},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := faults.CategoryOf(tt.err); got != tt.category {
				t.Errorf("CategoryOf = %q, want %q", got, tt.category)
			}
			if got := faults.CodeOf(tt.err); got != tt.code {
				t.Errorf("CodeOf = %q, want %q", got, tt.code)
			}
			if got := faults.IsRetryable(tt.err); got != tt.retryable {
				t.Errorf("IsRetryable = %v, want %v", got, tt.retryable)
			}
			if got := faults.PublicMessage(tt.err); got != tt.public {
				t.Errorf("PublicMessage = %q, want %q", got, tt.public)
			}
			if got := faults.HTTPStatus(tt.err); got != tt.status {
				t.Errorf("HTTPStatus = %d, want %d", got, tt.status)
			}
		})
	}
}

func TestAs(t *testing.T) {
	if _, ok := faults.As(nil); ok {
		t.Error("As(nil) found an *Error")
	}
	if _, ok := faults.As(io.EOF); ok {
		t.Error("As(io.EOF) found an *Error")
	}
	e, ok := faults.As(fmt.Errorf("x: %w", errRateLimited))
	if !ok || e.Code != "connector.rate_limited" {
		t.Errorf("As = %+v, %v", e, ok)
	}
}

func TestAsSkipsTypedNil(t *testing.T) {
	var typedNil *faults.Error
	retry := faults.New(faults.Retryable, "connector.unavailable", "Unavailable.")
	cases := map[string]error{
		"join":         errors.Join(typedNil, retry),
		"wrapped join": fmt.Errorf("op: %w", errors.Join(io.EOF, typedNil, retry)),
		"multi %w":     fmt.Errorf("%w; %w", typedNil, retry),
		"nested joins": errors.Join(errors.Join(typedNil), fmt.Errorf("x: %w", retry)),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			e, ok := faults.As(err)
			if !ok || e != retry {
				t.Fatalf("As = %v, %v; want the retryable error", e, ok)
			}
			if !faults.IsRetryable(err) {
				t.Error("IsRetryable = false")
			}
			if got := faults.HTTPStatus(err); got != 503 {
				t.Errorf("HTTPStatus = %d, want 503", got)
			}
		})
	}
	if _, ok := faults.As(errors.Join(typedNil)); ok {
		t.Error("As found an *Error in a join holding only a typed nil")
	}
	if _, ok := faults.As(typedNil); ok {
		t.Error("As(typed nil) reported ok")
	}
}

func TestAccessors(t *testing.T) {
	e := faults.New(faults.Limit, "connector.rate_limited", "")
	if e.ErrorCode() != "connector.rate_limited" || e.ErrorCategory() != "limit" {
		t.Errorf("accessors = %q, %q", e.ErrorCode(), e.ErrorCategory())
	}
	for _, c := range []faults.Category{"", "bogus"} {
		e := &faults.Error{Code: "a.b", Category: c}
		if got, want := e.ErrorCategory(), string(faults.CategoryOf(e)); got != want || got != "internal" {
			t.Errorf("category %q: ErrorCategory = %q, CategoryOf = %q", c, got, want)
		}
	}
	var typedNil *faults.Error
	if typedNil.ErrorCode() != "" || typedNil.ErrorCategory() != "" {
		t.Error("accessors on a nil *Error are not empty")
	}
	// The interface packages such as obs use to read a classification.
	var _ interface {
		ErrorCode() string
		ErrorCategory() string
	} = e
}

func TestCopiesDoNotShareAttrs(t *testing.T) {
	tmpl := faults.New(faults.Limit, "connector.rate_limited", "").
		WithAttrs(slog.String("connector", "github"))
	copies := []*faults.Error{
		tmpl.WithDetail("d"),
		tmpl.WithCause(io.EOF),
		tmpl.WithAttrs(slog.Int("n", 1)),
	}
	for i, c := range copies {
		c.Attrs[0] = slog.String("connector", "changed")
		if got := tmpl.Attrs[0].Value.String(); got != "github" {
			t.Fatalf("copy %d changed the template: %q", i, got)
		}
	}
}

func TestPublicMessageNeverLeaks(t *testing.T) {
	const secret = "token=s3cr3t"
	errs := []error{
		errors.New(secret),
		faults.Wrap(errors.New(secret), faults.Auth, "auth.failed", ""),
		faults.New(faults.Auth, "auth.failed", "").WithDetail(secret),
		fmt.Errorf("%s: %w", secret, faults.New(faults.Invalid, "a.b", "Bad input.")),
	}
	for i, err := range errs {
		if got := faults.PublicMessage(err); strings.Contains(got, secret) {
			t.Errorf("%d: PublicMessage leaked: %q", i, got)
		}
		b, jerr := json.Marshal(faults.NewProblem(err))
		if jerr != nil {
			t.Fatal(jerr)
		}
		if strings.Contains(string(b), secret) {
			t.Errorf("%d: problem leaked: %s", i, b)
		}
	}
}

func TestNewProblem(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			"faults error",
			fmt.Errorf("fetch: %w", errRateLimited.WithDetail("internal")),
			`{"title":"Too Many Requests","status":429,"detail":"The upstream rate limit was reached.","code":"connector.rate_limited"}`,
		},
		{
			"plain error",
			errors.New("boom"),
			`{"title":"Internal Server Error","status":500,"detail":"An internal error occurred.","code":"internal.unknown"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(faults.NewProblem(tt.err))
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tt.want {
				t.Errorf("got  %s\nwant %s", b, tt.want)
			}
			var back faults.Problem
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			if back != faults.NewProblem(tt.err) {
				t.Errorf("round trip = %+v", back)
			}
		})
	}
}

func TestLogValue(t *testing.T) {
	tests := []struct {
		name string
		err  *faults.Error
		want string
	}{
		{
			"minimal",
			&faults.Error{Code: "a.b"},
			`{"msg":"m","err":{"code":"a.b","category":"internal"}}`,
		},
		{
			"full",
			faults.Wrap(io.EOF, faults.Retryable, "a.b", "M").WithDetail("D").WithAttrs(slog.Int("status", 502)),
			`{"msg":"m","err":{"code":"a.b","category":"retryable","message":"M","detail":"D","cause":"EOF","attrs":{"status":502}}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: dropTimeAndLevel}))
			log.Info("m", "err", tt.err)
			if got := strings.TrimSpace(buf.String()); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestTypedNil(t *testing.T) {
	var e *faults.Error
	if got := e.Error(); got != "<nil>" {
		t.Errorf("Error() = %q", got)
	}
	if e.Unwrap() != nil {
		t.Error("Unwrap() != nil")
	}
	if e.Is(errRateLimited) || errRateLimited.Is(e) {
		t.Error("typed nil matched")
	}
	if got := e.LogValue().String(); got != "<nil>" {
		t.Errorf("LogValue() = %q", got)
	}
}

func dropTimeAndLevel(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
		return slog.Attr{}
	}
	return a
}
