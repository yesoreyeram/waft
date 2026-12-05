package redact

import (
	"net/url"
	"strings"
	"testing"
)

// plantedLines hold the marker "hunter2" in a value: plain, quoted, with
// escaped quotes, unterminated and behind something that looks like a mask.
// FuzzString checks that the marker never survives.
var plantedLines = []string{
	`password=hunter2`,
	`password=[redacted]hunter2`,
	`password=[redacted:0123abcd]hunter2`,
	`password="abc\"hunter2"`,
	`password="abc hunter2`,
	`password="abc hunter2\`,
	`{"password": "abc\"hunter2", "id": 1}`,
	`{"password": "abc\\\"hunter2"}`,
	`secret: 'it\'s hunter2'`,
	`token='abc hunter2`,
}

func FuzzString(f *testing.F) {
	f.Add("", "", uint8(0))
	f.Add("password=", " tail", uint8(1))
	f.Add("Bearer", "", uint8(2))
	f.Add(`{"token": "`, `"}`, uint8(3))
	f.Add("-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----", uint8(4))
	f.Add("postgres://u:", "@h", uint8(5))
	f.Add("[redacted", "]", uint8(6))
	f.Add("toKen=", "x", uint8(7))
	// Bypasses found in review.
	f.Add("password=[redacted]", "hunter2", uint8(8))
	f.Add(`{"password": "abc\"`, `hunter2"}`, uint8(9))
	f.Add(`password="abc `, "hunter2", uint8(10))
	f.Add("password=[redacted:0123abcd]", "", uint8(11))
	f.Add("bearer", "password=x", uint8(12))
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
			once := rd.String(before + after)
			if twice := rd.String(once); twice != once {
				t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", before+after, once, twice)
			}

			secret := secrets[int(pick)%len(secrets)]
			got := rd.String(before + " " + secret + " " + after)
			if strings.Contains(got, secret) {
				t.Fatalf("secret %q survived in %q", secret, got)
			}

			if strings.Contains(before, "hunter2") || strings.Contains(after, "hunter2") {
				continue
			}
			in := before + "\n" + plantedLines[int(pick)%len(plantedLines)] + "\n" + after
			if got := rd.String(in); strings.Contains(got, "hunter2") {
				t.Fatalf("planted secret survived in %q: %q", in, got)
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
	f.Add("https://x.io/abcd?token=abcd&q=abcd")
	r := newDefault(f)
	hashed := newDefault(f, WithHashKey([]byte("fuzz")))

	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		for _, rd := range []*Redactor{r, hashed} {
			got := rd.URL(u) // must not panic

			// Only check round trips for URLs that the standard library
			// itself can print and parse again.
			if _, err := url.Parse(u.String()); err != nil {
				return
			}
			back, err := url.Parse(got)
			if err != nil {
				t.Fatalf("URL(%q) = %q, which does not parse: %v", raw, got, err)
			}
			if _, had := u.User.Password(); had && u.Opaque == "" {
				if pw, ok := back.User.Password(); !ok || !isMask(pw) {
					t.Fatalf("URL(%q) = %q: password not masked", raw, got)
				}
			}
			// Every sensitive query parameter of the redacted URL holds a
			// mask or nothing. Checking the parsed output, not the input,
			// covers pairs that were malformed before masking and ignores
			// equal text elsewhere in the URL.
			for key, values := range back.Query() {
				if !rd.SensitiveKey(key) {
					continue
				}
				for _, v := range values {
					if v != "" && !isMask(v) {
						t.Fatalf("URL(%q) = %q: value %q of %q not masked", raw, got, v, key)
					}
				}
			}
			if again := rd.URL(back); again != got {
				t.Fatalf("URL not idempotent for %q:\n once %q\ntwice %q", raw, got, again)
			}
		}
	})
}
