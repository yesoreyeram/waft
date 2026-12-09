package paginate_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/paginate"
)

func TestNewLink(t *testing.T) {
	tests := []struct {
		name  string
		start string
		ok    bool
	}{
		{"https", "https://api.example.com/items?limit=10", true},
		{"http with port", "http://localhost:8080/items", true},
		{"relative", "/items", false},
		{"empty", "", false},
		{"no host", "https:///items", false},
		{"not a URL", "https://[::1/items", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := paginate.NewLink(tt.start)
			if (err == nil) != tt.ok {
				t.Fatalf("NewLink(%q) err = %v", tt.start, err)
			}
			if err != nil {
				if faults.CodeOf(err) != paginate.CodeInvalidConfig {
					t.Errorf("code = %s", faults.CodeOf(err))
				}
				return
			}
			if l.First().URL != tt.start {
				t.Errorf("First().URL = %q, want %q", l.First().URL, tt.start)
			}
		})
	}
}

func TestNewLinkErrorHidesStart(t *testing.T) {
	_, err := paginate.NewLink("https://user:secret-password@[::1/items")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret-password") {
		t.Errorf("error leaks the start URL: %v", err)
	}
}

func TestLinkNext(t *testing.T) {
	const start = "https://api.example.com/v1/items?limit=10"
	const prev = "https://api.example.com/v1/items?page=1"
	tests := []struct {
		name    string
		header  http.Header
		prevURL string
		wantOK  bool
		wantURL string
		code    string
	}{
		{
			name:    "absolute next link",
			header:  http.Header{"Link": {`<https://api.example.com/v1/items?page=2>; rel="next"`}},
			prevURL: prev, wantOK: true, wantURL: "https://api.example.com/v1/items?page=2",
		},
		{
			name:    "relative next link is resolved against the request",
			header:  http.Header{"Link": {`</v1/items?page=3>; rel=next`}},
			prevURL: prev, wantOK: true, wantURL: "https://api.example.com/v1/items?page=3",
		},
		{
			name:    "next among other relations",
			header:  http.Header{"Link": {`<https://api.example.com/v1/items?page=1>; rel="prev", <https://api.example.com/v1/items?page=9>; rel="last"`}},
			prevURL: prev, wantOK: false,
		},
		{
			name:    "no Link header",
			header:  http.Header{},
			prevURL: prev, wantOK: false,
		},
		{
			name:    "nil header",
			prevURL: prev, wantOK: false,
		},
		{
			name:    "next in a second Link header",
			header:  http.Header{"Link": {`<https://api.example.com/a>; rel=prev`, `<https://api.example.com/b>; rel=next`}},
			prevURL: prev, wantOK: true, wantURL: "https://api.example.com/b",
		},
		{
			name:    "relation names are case-insensitive",
			header:  http.Header{"Link": {`<https://api.example.com/c>; REL="NEXT last"`}},
			prevURL: prev, wantOK: true, wantURL: "https://api.example.com/c",
		},
		{
			name:    "other host",
			header:  http.Header{"Link": {`<https://evil.example.net/items>; rel=next`}},
			prevURL: prev, code: paginate.CodeCrossOriginLink,
		},
		{
			name:    "other scheme",
			header:  http.Header{"Link": {`<http://api.example.com/items?page=2>; rel=next`}},
			prevURL: prev, code: paginate.CodeCrossOriginLink,
		},
		{
			name:    "other port",
			header:  http.Header{"Link": {`<https://api.example.com:8443/items?page=2>; rel=next`}},
			prevURL: prev, code: paginate.CodeCrossOriginLink,
		},
		{
			name:    "malformed header",
			header:  http.Header{"Link": {`<https://api.example.com/items; rel=next`}},
			prevURL: prev, code: paginate.CodeBadLink,
		},
		{
			name:    "target is not a URL",
			header:  http.Header{"Link": {`<https://[::1/items>; rel=next`}},
			prevURL: prev, code: paginate.CodeBadLink,
		},
		{
			name:    "malformed value after the next link",
			header:  http.Header{"Link": {`<https://api.example.com/b>; rel=next`, `<x`}},
			prevURL: prev, code: paginate.CodeBadLink,
		},
		{
			name:    "previous request URL is not a URL",
			header:  http.Header{"Link": {`</b>; rel=next`}},
			prevURL: "https://[::1/", code: paginate.CodeBadLink,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := paginate.NewLink(start)
			if err != nil {
				t.Fatal(err)
			}
			next, ok, err := l.Next(paginate.Request{URL: tt.prevURL}, paginate.Response{Header: tt.header})
			if tt.code != "" {
				if faults.CodeOf(err) != tt.code {
					t.Fatalf("code = %s (err %v), want %s", faults.CodeOf(err), err, tt.code)
				}
				if strings.Contains(err.Error(), "evil.example") {
					t.Errorf("error names the link target: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tt.wantOK || next.URL != tt.wantURL {
				t.Errorf("Next = (%q, %v), want (%q, %v)", next.URL, ok, tt.wantURL, tt.wantOK)
			}
		})
	}
}

func TestLinkNextUnusable(t *testing.T) {
	var zero paginate.Link
	if _, ok, err := zero.Next(paginate.Request{}, paginate.Response{}); ok || faults.CodeOf(err) != paginate.CodeInvalidConfig {
		t.Errorf("zero Link: ok = %v, code = %s", ok, faults.CodeOf(err))
	}
	var nilLink *paginate.Link
	if got := nilLink.First(); got != (paginate.Request{}) {
		t.Errorf("nil Link First() = %+v", got)
	}
	if _, _, err := nilLink.Next(paginate.Request{}, paginate.Response{}); faults.CodeOf(err) != paginate.CodeInvalidConfig {
		t.Errorf("nil Link Next: code = %s", faults.CodeOf(err))
	}
	if got := zero.First(); got != (paginate.Request{}) {
		t.Errorf("zero Link First() = %+v", got)
	}
}

func TestStrategies(t *testing.T) {
	t.Run("cursor", func(t *testing.T) {
		var s paginate.Cursor
		if s.First() != (paginate.Request{}) {
			t.Errorf("First = %+v", s.First())
		}
		next, ok, err := s.Next(paginate.Request{}, paginate.Response{Count: 1, Cursor: "abc"})
		if err != nil || !ok || next.Cursor != "abc" {
			t.Errorf("Next with cursor = (%+v, %v, %v)", next, ok, err)
		}
		if _, ok, _ := s.Next(paginate.Request{}, paginate.Response{Count: 1}); ok {
			t.Error("Next without cursor reports a next page")
		}
	})
	t.Run("offset", func(t *testing.T) {
		var s paginate.Offset
		if s.First() != (paginate.Request{}) {
			t.Errorf("First = %+v", s.First())
		}
		next, ok, _ := s.Next(paginate.Request{Offset: 4}, paginate.Response{Count: 3})
		if !ok || next.Offset != 7 {
			t.Errorf("Next = (%+v, %v), want offset 7", next, ok)
		}
		if _, ok, _ := s.Next(paginate.Request{Offset: 4}, paginate.Response{}); ok {
			t.Error("Next after an empty page reports a next page")
		}
	})
	t.Run("page number", func(t *testing.T) {
		var s paginate.PageNumber
		if s.First() != (paginate.Request{Page: 1}) {
			t.Errorf("First = %+v", s.First())
		}
		next, ok, _ := s.Next(paginate.Request{Page: 1}, paginate.Response{Count: 2})
		if !ok || next.Page != 2 {
			t.Errorf("Next = (%+v, %v), want page 2", next, ok)
		}
		if _, ok, _ := s.Next(paginate.Request{Page: 2}, paginate.Response{}); ok {
			t.Error("Next after an empty page reports a next page")
		}
	})
}
