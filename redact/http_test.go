package redact

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

func TestHeader(t *testing.T) {
	r := newDefault(t)
	in := http.Header{
		"Authorization": {"Bearer " + testGitHub},
		"Cookie":        {"session=abc", "theme=dark"},
		"X-Api-Key":     {"k"},
		"X-Request-Id":  {"42"},
		"X-Forwarded":   {"for=alice@example.com"},
		"Empty":         nil,
	}
	orig := in.Clone()
	got := r.Header(in)
	want := http.Header{
		"Authorization": {"[redacted]"},
		"Cookie":        {"[redacted]", "[redacted]"},
		"X-Api-Key":     {"[redacted]"},
		"X-Request-Id":  {"42"},
		"X-Forwarded":   {"for=[redacted]"},
		"Empty":         {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Header()\n got %v\nwant %v", got, want)
	}
	if !reflect.DeepEqual(in, orig) {
		t.Errorf("input header changed: %v", in)
	}
	if r.Header(nil) != nil {
		t.Error("Header(nil) != nil")
	}
}

func TestURL(t *testing.T) {
	r := newDefault(t)
	tests := []struct {
		name, in, want string
	}{
		{"plain", "https://example.com/a?b=c", "https://example.com/a?b=c"},
		{"password", "postgres://app:hunter2@db:5432/x", "postgres://app:%5Bredacted%5D@db:5432/x"},
		{"username only", "https://bob@example.com/", "https://bob@example.com/"},
		{"token username", "https://" + testGitHub + "@github.com/o/r.git", "https://%5Bredacted%5D@github.com/o/r.git"},
		{"sensitive query", "https://x.io/?access_token=abc&page=2", "https://x.io/?access_token=[redacted]&page=2"},
		{"encoded key", "https://x.io/?api%5Fkey=abc", "https://x.io/?api%5Fkey=[redacted]"},
		{"value pattern", "https://x.io/?q=alice%40example.com&x", "https://x.io/?q=[redacted]&x"},
		{"bare value pattern", "https://x.io/?" + testJWT, "https://x.io/?[redacted]"},
		{"empty value", "https://x.io/?password=&a=1", "https://x.io/?password=&a=1"},
		{"bad escape", "https://x.io/?token=%zz", "https://x.io/?token=[redacted]"},
		{"signed url", "https://s3.io/o?X-Amz-Signature=abcd&X-Amz-Expires=60", "https://s3.io/o?X-Amz-Signature=[redacted]&X-Amz-Expires=60"},
		{"fragment", "https://app.io/cb#access_token=abc&state=s", "https://app.io/cb#access_token=[redacted]&state=s"},
		{"plain fragment", "https://app.io/doc#section-2", "https://app.io/doc#section-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			before := *u
			if got := r.URL(u); got != tt.want {
				t.Errorf("URL(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			if !reflect.DeepEqual(*u, before) {
				t.Errorf("input URL changed: %#v", u)
			}
		})
	}
	if got := r.URL(nil); got != "" {
		t.Errorf("URL(nil) = %q", got)
	}
}

func TestURLHashed(t *testing.T) {
	r := newDefault(t, WithHashKey([]byte("k")))
	u, _ := url.Parse("https://u:pw@x.io/?token=abc")
	got := r.URL(u)
	back, err := url.Parse(got)
	if err != nil {
		t.Fatalf("redacted URL %q does not parse: %v", got, err)
	}
	pw, _ := back.User.Password()
	if pw != r.mask("pw") {
		t.Errorf("password = %q, want %q", pw, r.mask("pw"))
	}
	if tok := back.Query().Get("token"); tok != r.mask("abc") {
		t.Errorf("token = %q, want %q", tok, r.mask("abc"))
	}
}
