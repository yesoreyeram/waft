package redact

import (
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// plantedLines hold the marker "hunter2" in a value: plain, quoted, with
// escaped quotes, unterminated, behind something that looks like a mask
// and behind punctuation. FuzzString checks that the marker never
// survives.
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
	`postgres://u:alpha@hunter2@db:5432/x`,
	`http://bob@corp:hunter2@host/x?next=a@b`,
	`postgres://u:[redacted]@hunter2@db/x`,
	`Bearer password=hunter2`,
	`Bearer password="a hunter2"`,
	`access_token: Bearer hunter2abcdefgh`,
	`password=hunter2[redacted]`,
	`password=[redacted][redacted:0123abcd]hunter2`,
	`postgres://[redacted]:hunter2@db/x`,
	`postgres://[redacted:0123abcd]:hunter2@db/x`,
	`postgres://x[redacted]:hunter2@db/x`,
	// Punctuation in unquoted values (review round 7).
	`password=alpha,hunter2`,
	`password=,hunter2`,
	`password=alpha;hunter2`,
	`token=;hunter2`,
	`secret=alpha&hunter2`,
	`api_key=&hunter2`,
	`passwd=alpha}hunter2`,
	`token=}hunter2`,
	`password=a)hunter2`,
	`password=]hunter2`,
	`{"password":hunter2,"id":1}`,
	`?token=abc&x=1&hunter2`,
}

// fuzzSamples are texts that default rules match: the test secrets, the
// planted lines and the inputs of past review findings.
func fuzzSamples() []string {
	return append([]string{
		testJWT, testAWS, testGitHub, testGitPAT, testGitLab, testSlack, testStripe,
		testGoogle, testSK, testPEM, testCard, "alice@example.com",
		"Bearer abcdefgh12345678",
		// A card behind an assignment or a bearer token (review round 7).
		"password=4111 1111 1111 1111",
		"Bearer 41111111 11111111",
	}, plantedLines...)
}

// isolatedSecrets returns, for each sample, the texts that each default
// rule replaces in the sample on its own. It fails if a default rule
// matches no sample.
func isolatedSecrets(t testing.TB, samples []string) [][]string {
	t.Helper()
	out := make([][]string, len(samples))
	for _, p := range DefaultRules().Patterns {
		single, err := New(Rules{Patterns: []PatternRule{p}})
		if err != nil {
			t.Fatal(err)
		}
		used := false
		for i, s := range samples {
			found, _ := single.matches(s)
			for _, sp := range found {
				out[i] = append(out[i], s[sp[0]:sp[1]])
				used = true
			}
		}
		if !used {
			t.Fatalf("rule %q matches no fuzz sample", p.Name)
		}
	}
	return out
}

// unmasked returns s with every mask replaced by a NUL byte, so that text
// inside a hashed mask cannot be taken for a secret.
func unmasked(s string) string {
	spans := maskSpans(s)
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(s[last:sp[0]])
		b.WriteByte(0)
		last = sp[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// FuzzString checks, among other properties, that a secret that a default
// rule matches in a sample on its own never survives when the sample is
// embedded in random text next to a sample of another rule.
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
	f.Add("postgres://u:alpha@", "hunter2@db:5432/x", uint8(13))
	f.Add("Bearer ", "password=hunter2", uint8(14))
	f.Add("token: Bearer ", "abcdefgh12345678", uint8(15))
	f.Add("abc", "123", uint8(16))
	f.Add("[redacted]", "[redacted:0123abcd]", uint8(17))
	f.Add("abc", "def", uint8(18))
	f.Add("postgres://[redacted]:", "hunter2@db/x", uint8(19))
	f.Add("postgres://[redacted:0123abcd]:", "hunter2@db/x", uint8(20))
	// Review round 7.
	f.Add("password=alpha", ",hunter2", uint8(21))
	f.Add("password=", ",hunter2", uint8(22))
	f.Add("password=", "4111 1111 1111 1111", uint8(23))
	f.Add("Bearer 41111111", " 11111111", uint8(24))
	f.Add("x secret=a", "}hunter2;b&c)d]e", uint8(25))
	f.Add(`{"password":`, `hunter2,"id":1}`, uint8(26))
	// Review round 14: parts that hold mask text, split at a separator.
	f.Add("[redacted]hunter2", "hunter2:hunter2:", uint8(27))
	f.Add("[redacted:0123abcd]hunter2", "hunter2=hunter2=", uint8(28))

	samples := fuzzSamples()
	secrets := isolatedSecrets(f, samples)
	r := newDefault(f)
	hashed := newDefault(f, WithHashKey([]byte("fuzz")))
	unfiltered := newUnfiltered(f)
	// Custom patterns that match the text of masks.
	customRules := DefaultRules()
	customRules.Patterns = append(customRules.Patterns,
		PatternRule{Name: "letters", Regexp: regexp.MustCompile(`[a-z]+`)},
		PatternRule{Name: "digits", Regexp: regexp.MustCompile(`\d+`)},
	)
	custom, err := New(customRules)
	if err != nil {
		f.Fatal(err)
	}
	customHashed, err := New(customRules, WithHashKey([]byte("fuzz")))
	if err != nil {
		f.Fatal(err)
	}
	// A rule that matches any text in fixed-width chunks, so its matches
	// run into the masks it wrote.
	chunkRules := Rules{Patterns: []PatternRule{{Name: "three", Regexp: regexp.MustCompile(`.{3}`)}}}
	chunks, err := New(chunkRules)
	if err != nil {
		f.Fatal(err)
	}
	chunksHashed, err := New(chunkRules, WithHashKey([]byte("fuzz")))
	if err != nil {
		f.Fatal(err)
	}
	// The same rules in reverse order must give the same results.
	reversed := func(rules Rules, opts ...Option) *Redactor {
		rules.Keys = slices.Clone(rules.Keys)
		rules.Patterns = slices.Clone(rules.Patterns)
		slices.Reverse(rules.Keys)
		slices.Reverse(rules.Patterns)
		rd, err := New(rules, opts...)
		if err != nil {
			f.Fatal(err)
		}
		return rd
	}
	orderPairs := [][2]*Redactor{
		{r, reversed(DefaultRules())},
		{hashed, reversed(DefaultRules(), WithHashKey([]byte("fuzz")))},
		{custom, reversed(customRules)},
		{customHashed, reversed(customRules, WithHashKey([]byte("fuzz")))},
	}

	f.Fuzz(func(t *testing.T, before, after string, pick uint8) {
		// Prefilters are an optimisation only: they must never change the
		// result.
		if got, want := r.String(before+after), unfiltered.String(before+after); got != want {
			t.Fatalf("prefilter changed the result for %q: %q, want %q", before+after, got, want)
		}
		// Redacting twice changes nothing, and the order of the rules does
		// not change the result.
		for _, pair := range orderPairs {
			once := pair[0].String(before + after)
			if twice := pair[0].String(once); twice != once {
				t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", before+after, once, twice)
			}
			if rev := pair[1].String(before + after); rev != once {
				t.Fatalf("rule order changed the result for %q:\n %q\n %q", before+after, once, rev)
			}
		}
		for _, rd := range []*Redactor{custom, customHashed} {
			once := rd.String(before + after)
			if twice := rd.String(once); twice != once {
				t.Fatalf("custom rules not idempotent for %q:\n once %q\ntwice %q", before+after, once, twice)
			}
			// The ranges String masks are those of the original text:
			// rendering them gives its result, and a part is reported
			// touched exactly when a range reaches into it or the
			// separator.
			whole := before + ":" + after
			covered, rendered, all := rd.coverage(whole)
			if !all {
				if got, _ := rd.render(whole, covered); got != rendered || rendered != rd.String(whole) {
					t.Fatalf("coverage of %q renders %q, String gives %q", whole, got, rd.String(whole))
				}
			}
			inA, inB := rd.touched(before, ":", after)
			for _, c := range covered {
				if c[0] < len(before)+1 && !inA || c[1] > len(before) && !inB {
					t.Fatalf("touched(%q, %q) = %v, %v, but %v is masked", before, after, inA, inB, c)
				}
			}
			if rd.matched(whole) != (all || len(covered) > 0) || all && !(inA && inB) {
				t.Fatalf("matched/touched disagree with coverage for %q", whole)
			}
		}
		// Chunks shift when a mask replaces one, but String runs the rules
		// until the result is stable, so even this rule is idempotent.
		for _, rd := range []*Redactor{chunks, chunksHashed} {
			once := rd.String(before + after)
			if twice := rd.String(once); twice != once {
				t.Fatalf(".{3} not idempotent for %q:\n once %q\ntwice %q", before+after, once, twice)
			}
		}

		// Two samples, usually of different rules, in random text.
		i, j := int(pick)%len(samples), (int(pick)*7+3)%len(samples)
		sep := " "
		if pick&0x80 != 0 {
			sep = "\n"
		}
		in := before + sep + samples[i] + " " + samples[j] + sep + after
		for _, rd := range []*Redactor{r, hashed} {
			once := rd.String(before + after)
			if twice := rd.String(once); twice != once {
				t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", before+after, once, twice)
			}

			got := rd.String(in)
			visible := unmasked(got)
			for _, k := range []int{i, j} {
				// Text that one sample hides may be plain text in the
				// other, such as "password=" in "Bearer password=x".
				other := unmasked(rd.String(samples[i+j-k]))
				for _, secret := range secrets[k] {
					if strings.Contains(before, secret) || strings.Contains(after, secret) ||
						strings.Contains(other, secret) {
						continue
					}
					if strings.Contains(visible, secret) {
						t.Fatalf("secret %q of sample %q survived in %q: %q", secret, samples[k], in, got)
					}
				}
			}
			if !strings.Contains(before, "hunter2") && !strings.Contains(after, "hunter2") &&
				strings.Contains(got, "hunter2") {
				t.Fatalf("planted secret survived in %q: %q", in, got)
			}
			if again := rd.String(got); again != got {
				t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", in, got, again)
			}

			// The same text inside a value of kind slog.KindAny, written
			// by the package's own formatter, is masked whole if it
			// holds a match.
			anyIn := struct {
				L []any
				M map[string]*string
			}{[]any{1, in}, map[string]*string{"k": &in}}
			anyGot := rd.Attr(slog.Any("v", anyIn)).Value.String()
			if got != in && !isMask(anyGot) {
				t.Fatalf("formatted value holding %q not masked: %q", in, anyGot)
			}
			if !strings.Contains(before, "hunter2") && !strings.Contains(after, "hunter2") &&
				strings.Contains(anyGot, "hunter2") {
				t.Fatalf("planted secret survived in formatted %q: %q", in, anyGot)
			}

			// Redacted output with a secret glued to masks on both sides
			// is redacted again: the masks do not shield the secret.
			for _, secret := range secrets[i] {
				if strings.Contains(once, secret) {
					continue
				}
				for _, m := range []string{Mask, rd.mask("x")} {
					in := once + "\n" + m + samples[i] + m + "\n"
					if got := unmasked(rd.String(in)); strings.Contains(got, secret) {
						t.Fatalf("secret next to a mask survived in %q: %q", in, got)
					}
				}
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
	// Bypasses found in review.
	f.Add("https://app.io/cb#Bearer%20abc+def+ghi")
	f.Add("https://x.io/?q=alice%40example.com%zz")
	f.Add("https://x.io/?alice%40example.com%zz=1")
	f.Add("https://app.io/cb#Bearer%20abcdefgh==")
	f.Add("https://x.io/?Bearer%20abcdefgh==&page=2")
	f.Add("https://app.io/cb#Bearer%20abcd=efgh&ijkl=mnop==")
	f.Add("https://x.io/?q=Bearer%20abc%26defghijk%3D%3D")
	f.Add("https://x.io/?alice%40example.com=1")
	f.Add("https://%5Bredacted%5D:hunter2@db/x")
	f.Add("https://%5Bredacted:0123abcd%5D@db/x?[redacted]=" + testJWT)
	// Review round 7.
	f.Add("https://x.io/?token=alpha,hunter2&q=1")
	f.Add("https://x.io/?q=password%3D%2Chunter2")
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
			// Every other value holds no pattern match.
			for key, values := range back.Query() {
				for _, v := range values {
					if v == "" || isMask(v) {
						continue
					}
					if rd.SensitiveKey(key) {
						t.Fatalf("URL(%q) = %q: value %q of %q not masked", raw, got, v, key)
					}
					if rd.String(v) != v {
						t.Fatalf("URL(%q) = %q: value %q of %q holds a pattern match", raw, got, v, key)
					}
				}
			}
			if again := rd.URL(back); again != got {
				t.Fatalf("URL not idempotent for %q:\n once %q\ntwice %q", raw, got, again)
			}

			// Parameters that glue a secret to a mask, added to the
			// redacted URL, are redacted again.
			planted := *back
			sep := ""
			if planted.RawQuery != "" {
				sep = "&"
			}
			planted.RawQuery += sep + "x=" + Mask + testJWT + "&" + Mask + testJWT + Mask
			planted.Fragment += "&" + Mask + "=" + testJWT
			planted.RawFragment = ""
			if out := rd.URL(&planted); strings.Count(out, testJWT) > strings.Count(got, testJWT) {
				t.Fatalf("secret next to a mask survived in %q: %q", planted.String(), out)
			}
		}
	})
}
