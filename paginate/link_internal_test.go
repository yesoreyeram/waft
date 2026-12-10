package paginate

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

func TestParseLink(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []link
		wantErr bool
	}{
		{name: "empty", in: ""},
		{name: "blank", in: "  \t "},
		{name: "one next", in: `<https://a.example/1>; rel="next"`, want: []link{{"https://a.example/1", true}}},
		{name: "unquoted rel", in: `<https://a.example/1>; rel=next`, want: []link{{"https://a.example/1", true}}},
		{name: "rel list", in: `<https://a.example/1>; rel="prev next"`, want: []link{{"https://a.example/1", true}}},
		{name: "rel with other names", in: `<https://a.example/1>; rel="nextish"`, want: []link{{"https://a.example/1", false}}},
		{name: "two links", in: `<https://a.example/1>; rel=prev, <https://a.example/2>; rel=next`,
			want: []link{{"https://a.example/1", false}, {"https://a.example/2", true}}},
		{name: "no params", in: `<https://a.example/1>`, want: []link{{"https://a.example/1", false}}},
		{name: "stray commas", in: `,<https://a.example/1>;rel=next,,`, want: []link{{"https://a.example/1", true}}},
		{name: "comma and semicolon in target", in: `<https://a.example/?a=1,b;c>; rel=next`,
			want: []link{{"https://a.example/?a=1,b;c", true}}},
		{name: "escaped quote in title", in: `<https://a.example/1>; title="a\"b, rel=next"; rel=prev`,
			want: []link{{"https://a.example/1", false}}},
		{name: "unknown parameter with token value", in: `<https://a.example/1>; type=text/html; rel=next`,
			want: []link{{"https://a.example/1", true}}},
		{name: "not starting with angle", in: `https://a.example/1; rel=next`, wantErr: true},
		{name: "unterminated target", in: `<https://a.example/1; rel=next`, wantErr: true},
		{name: "empty target", in: `<>; rel=next`, wantErr: true},
		{name: "missing semicolon", in: `<https://a.example/1> rel=next`, wantErr: true},
		{name: "empty parameter name", in: `<https://a.example/1>;;rel=next`, wantErr: true},
		{name: "unterminated quote", in: `<https://a.example/1>; rel="next`, wantErr: true},
		{name: "junk after quote", in: `<https://a.example/1>; rel="next"x`, wantErr: true},
		{name: "quote ends in escape", in: `<https://a.example/1>; rel="next\`, wantErr: true},
		{name: "too long", in: "<https://a.example/1>; rel=prev" + strings.Repeat(" ", maxLinkHeader), wantErr: true},
		{name: "too many links", in: strings.Repeat("<https://a.example/1>, ", maxLinks+1), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLink(tt.in)
			if tt.wantErr {
				if faults.CodeOf(err) != CodeBadLink {
					t.Fatalf("err = %v, want %s", err, CodeBadLink)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d links, want %d: %+v", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("link %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestParseLinkAtTheLimits(t *testing.T) {
	links, err := parseLink(strings.Repeat("<https://a.example/1>, ", maxLinks))
	if err != nil || len(links) != maxLinks {
		t.Errorf("at the link limit: %d links, err %v", len(links), err)
	}
}

func TestNextLinkFirstWins(t *testing.T) {
	target, ok, err := nextLink([]string{`<https://a.example/1>; rel=next`, `<https://a.example/2>; rel=next`})
	if err != nil || !ok || target != "https://a.example/1" {
		t.Errorf("nextLink = (%q, %v, %v)", target, ok, err)
	}
	if _, ok, err := nextLink(nil); ok || err != nil {
		t.Errorf("nextLink(nil) = (%v, %v)", ok, err)
	}
}

// FuzzParseLink checks that the Link parser never panics, that every error
// is a bad-link error, and that every target it returns is a non-empty
// string without '>' that parses to the same links again.
func FuzzParseLink(f *testing.F) {
	f.Add(`<https://a.example/1>; rel="next"`)
	f.Add(`<https://a.example/1>; rel=prev, <https://a.example/2>; rel="next last"`)
	f.Add(`<https://a.example/?a=1,b>; title="x\"y"; rel=next`)
	f.Add(`<>; rel=next`)
	f.Add(`<x`)
	f.Add(`;;`)
	f.Add(`<a>;rel="`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, s string) {
		links, err := parseLink(s)
		if err != nil {
			if faults.CodeOf(err) != CodeBadLink {
				t.Fatalf("error code %s, want %s", faults.CodeOf(err), CodeBadLink)
			}
			return
		}
		if len(links) > maxLinks {
			t.Fatalf("%d links, more than %d", len(links), maxLinks)
		}
		for _, l := range links {
			if l.target == "" || strings.ContainsRune(l.target, '>') {
				t.Fatalf("bad target %q", l.target)
			}
		}
		again, err := parseLink(s)
		if err != nil || len(again) != len(links) {
			t.Fatalf("second parse differs: %v", err)
		}
		for i := range links {
			if again[i] != links[i] {
				t.Fatalf("second parse differs at %d", i)
			}
		}
	})
}

// FuzzLinkNext checks that a next link returned by Link.Next always stays on
// the origin of the start URL, whatever the header says.
func FuzzLinkNext(f *testing.F) {
	const start = "https://api.example.com/v1/items"
	f.Add(`</v1/items?page=2>; rel=next`)
	f.Add(`<https://evil.example.net/x>; rel=next`)
	f.Add(`<//evil.example.net/x>; rel=next`)
	f.Add(`<http://api.example.com/x>; rel=next`)
	f.Add(`<../../x?y=1#frag>; rel=next`)
	f.Add(`<https://api.example.com@evil.example.net/x>; rel=next`)
	f.Fuzz(func(t *testing.T, header string) {
		l, err := NewLink(start)
		if err != nil {
			t.Fatal(err)
		}
		prev := Request{URL: start + "?page=1"}
		next, ok, err := l.Next(prev, Response{Header: http.Header{"Link": {header}}})
		if err != nil {
			if c := faults.CodeOf(err); c != CodeBadLink && c != CodeCrossOriginLink {
				t.Fatalf("error code %s", c)
			}
			return
		}
		if !ok {
			return
		}
		u, err := url.Parse(next.URL)
		if err != nil {
			t.Fatalf("next URL does not parse: %v", err)
		}
		if u.Scheme != "https" || !strings.EqualFold(u.Host, "api.example.com") {
			t.Fatalf("next URL leaves the origin: %s", next.URL)
		}
	})
}
