package obs

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

// FuzzOTLPURLs checks the endpoint parser: it never panics, a rejected
// endpoint yields ErrInvalidConfig without echoing the input, and an
// accepted endpoint yields http(s) signal URLs with a host and no user
// info, query or fragment.
func FuzzOTLPURLs(f *testing.F) {
	for _, seed := range []string{
		"http://localhost:4318",
		"https://collector.example.com/otlp/",
		"https://user:hunter2@collector.example.com",
		"https://collector.example.com?token=hunter2",
		"https://collector.example.com#hunter2",
		"http://:4318",
		"ftp://collector.example.com",
		"localhost:4318",
		"http://[::1]:4318",
		"http://%zz",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, endpoint string) {
		traces, metrics, err := otlpURLs(endpoint)
		if err != nil {
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("otlpURLs(%q) error %v is not ErrInvalidConfig", endpoint, err)
			}
			if len(endpoint) >= 8 && strings.Contains(err.Error(), endpoint) {
				t.Fatalf("otlpURLs(%q) error echoes the endpoint: %v", endpoint, err)
			}
			return
		}
		for _, raw := range []string{traces, metrics} {
			u, perr := url.Parse(raw)
			if perr != nil {
				t.Fatalf("otlpURLs(%q) produced unparsable URL %q: %v", endpoint, raw, perr)
			}
			if u.Scheme != "http" && u.Scheme != "https" {
				t.Fatalf("otlpURLs(%q) produced scheme %q", endpoint, u.Scheme)
			}
			if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				t.Fatalf("otlpURLs(%q) produced unsafe URL %q", endpoint, raw)
			}
		}
		if !strings.HasSuffix(traces, "/v1/traces") || !strings.HasSuffix(metrics, "/v1/metrics") {
			t.Fatalf("otlpURLs(%q) = %q, %q; want /v1/traces and /v1/metrics suffixes", endpoint, traces, metrics)
		}
	})
}
