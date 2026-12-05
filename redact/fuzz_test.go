package redact

import (
	"net/url"
	"strings"
	"testing"
)

func FuzzString(f *testing.F) {
	f.Add("", "", uint8(0))
	f.Add("password=", " tail", uint8(1))
	f.Add("Bearer", "", uint8(2))
	f.Add(`{"token": "`, `"}`, uint8(3))
	f.Add("-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----", uint8(4))
	f.Add("postgres://u:", "@h", uint8(5))
	f.Add("[redacted", "]", uint8(6))
	f.Add("toKen=", "x", uint8(7))
	secrets := []string{testJWT, testAWS, testGitHub, testGitPAT, testGitLab, testSlack, testStripe, testGoogle, testSK, testPEM, testCard, "alice@example.com"}
	r := newDefault(f)
	hashed := newDefault(f, WithHashKey([]byte("fuzz")))
	unfiltered := newUnfiltered(f)

	f.Fuzz(func(t *testing.T, before, after string, pick uint8) {
		// Prefilters are an optimisation only: they must never change the
		// result.
		if got, want := r.String(before+after), unfiltered.String(before+after); got != want {
			t.Fatalf("prefilter changed the result for %q: %q, want %q", before+after, got, want)
		}
		for _, rd := range []*Redactor{r, hashed} {
			_ = rd.String(before + after) // must not panic

			secret := secrets[int(pick)%len(secrets)]
			got := rd.String(before + " " + secret + " " + after)
			if strings.Contains(got, secret) {
				t.Fatalf("secret %q survived in %q", secret, got)
			}
		}
	})
}

func FuzzURL(f *testing.F) {
	f.Add("https://user:pass@example.com/path?token=abc&q=1#access_token=x")
	f.Add("postgres://app:hunter2@db:5432/x?sslmode=disable")
	f.Add("//u:p@h")
	f.Add("http://x.io/?%zz=1&password=%")
	f.Add("mailto:alice@example.com")
	f.Add("https://x.io/?" + testJWT)
	r := newDefault(f)

	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		got := r.URL(u) // must not panic

		// Only check round trips for URLs that the standard library itself
		// can print and parse again.
		if _, err := url.Parse(u.String()); err != nil {
			return
		}
		back, err := url.Parse(got)
		if err != nil {
			t.Fatalf("URL(%q) = %q, which does not parse: %v", raw, got, err)
		}
		if _, had := u.User.Password(); had && u.Opaque == "" {
			if pw, ok := back.User.Password(); !ok || pw != Mask {
				t.Fatalf("URL(%q) = %q: password not masked", raw, got)
			}
		}
		for key, values := range u.Query() {
			if !r.SensitiveKey(key) {
				continue
			}
			for _, v := range values {
				if len(v) > 3 && strings.Contains(got, url.QueryEscape(v)) && !strings.Contains(Mask, v) {
					t.Fatalf("URL(%q) = %q: value of %q not masked", raw, got, key)
				}
			}
		}
	})
}
