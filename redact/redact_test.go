package redact

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// Test secrets are assembled at run time so that secret scanners do not flag
// the source. None of them is a real credential.
var (
	testJWT    = "eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0" + ".dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	testAWS    = "AKIA" + "IOSFODNN7EXAMPLE"
	testGitHub = "ghp_" + strings.Repeat("aB3", 12)
	testGitPAT = "github_pat_" + strings.Repeat("x1", 15)
	testGitLab = "glpat-" + strings.Repeat("Z9", 10)
	testSlack  = "xoxb-" + "1234567890-abcdef"
	testStripe = "sk_" + "live_" + strings.Repeat("q7", 12)
	testGoogle = "AIza" + strings.Repeat("Sy", 17) + "X"
	testSK     = "sk-" + strings.Repeat("proj", 6)
	testPEM    = "-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf\n-----END RSA PRIVATE KEY-----"
	testCard   = "4111 1111 1111 1111"
)

func newDefault(t testing.TB, opts ...Option) *Redactor {
	t.Helper()
	r, err := New(DefaultRules(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// newUnfiltered returns a Redactor with the default rules minus their
// prefilters.
func newUnfiltered(t testing.TB) *Redactor {
	t.Helper()
	rules := DefaultRules()
	for i := range rules.Patterns {
		rules.Patterns[i].Prefilter = nil
	}
	r, err := New(rules)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPrefilters(t *testing.T) {
	r, unfiltered := newDefault(t), newUnfiltered(t)
	for _, in := range []string{
		"",
		"plain text",
		"BEARER abcdefgh12345678",
		"toKen=abc",
		"paſsword: x",
		"Password = 'a b'",
		"x 4111111111111111",
		"short 4111",
		testJWT + " " + testAWS + " " + testPEM,
	} {
		if got, want := r.String(in), unfiltered.String(in); got != want {
			t.Errorf("String(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestString(t *testing.T) {
	r := newDefault(t)
	tests := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"plain", "nothing to see here", "nothing to see here"},
		{"bearer", "Authorization: Bearer abcdef0123456789", "Authorization: Bearer [redacted]"},
		{"bearer lower case", "bearer abcdef0123456789xyz", "bearer [redacted]"},
		{"bearer too short", "bearer abc", "bearer abc"},
		{"bearer next line", "bearer\npassword=hunter2", "bearer\npassword=[redacted]"},
		{"jwt", "token " + testJWT + " end", "token [redacted] end"},
		{"aws", "key " + testAWS, "key [redacted]"},
		{"github", "use " + testGitHub, "use [redacted]"},
		{"github pat", testGitPAT, "[redacted]"},
		{"gitlab", testGitLab, "[redacted]"},
		{"slack", testSlack, "[redacted]"},
		{"stripe", testStripe, "[redacted]"},
		{"google", testGoogle, "[redacted]"},
		{"sk", testSK, "[redacted]"},
		{"pem", "key:\n" + testPEM + "\ndone", "key:\n[redacted]\ndone"},
		{"email", "mail alice.smith+x@mail.example.com now", "mail [redacted] now"},
		{"card spaces", "card " + testCard, "card [redacted]"},
		{"card dashes", "card 5555-5555-5555-4444.", "card [redacted]."},
		{"card next to digits", "n 0 4111 1111 1111 1111 0", "n [redacted]"},
		{"card after group", "1234 4111 1111 1111 1111", "[redacted]"},
		{"card bad luhn", "card 4111111111111112", "card 4111111111111112"},
		{"card timestamp", "ts 1733400000000005", "ts 1733400000000005"},
		{"card too long", "id 41111111111111111111111", "id 41111111111111111111111"},
		{"url credentials", "dial postgres://app:hunter2@db:5432/x failed", "dial postgres://app:[redacted]@db:5432/x failed"},
		{"url credentials at in password", "postgres://u:alpha@hunter2@db:5432/x", "postgres://u:[redacted]@db:5432/x"},
		{"url credentials at in user", "http://bob@corp:pw@host/x", "http://bob@corp:[redacted]@host/x"},
		{"url credentials masked before", "postgres://u:[redacted]@hunter2@db/x", "postgres://u:[redacted]@db/x"},
		{"url port then at in path", "https://host:8080/a?u=x:y@z", "https://host:8080/a?u=x:y@z"},
		{"url at in query", "https://u:pw@h?next=a@b", "https://u:[redacted]@h?next=a@b"},
		{"url at in fragment", "https://u:pw@h#x@y", "https://u:[redacted]@h#x@y"},
		{"url mask in user", "a://[redacted:0123abcd]x@h", "a://[redacted:0123abcd]x@h"},
		{"url two on a line", "a://u:p@h b://v:q@i", "a://u:[redacted]@h b://v:[redacted]@i"},
		{"bearer assignment", "Bearer password=hunter2", "Bearer [redacted]"},
		{"bearer assignment quoted", `Bearer password="hunter 2"`, `Bearer [redacted]"[redacted]"`},
		{"assignment bearer value", "access_token: Bearer abcdefgh12345678", "access_token: [redacted]"},
		{"assignment", "password=hunter2 user=bob", "password=[redacted] user=bob"},
		{"assignment json", `{"client_secret": "s3cr3t", "id": 1}`, `{"client_secret": "[redacted]", "id": 1}`},
		{"assignment single quotes", "api_key: 'abc def'", "api_key: '[redacted]'"},
		{"assignment unclosed quote", `token="abc`, `token="[redacted]`},
		{"not assignment", "max_tokens=500 tokens: 3", "max_tokens=500 tokens: 3"},
		{"already masked", "password=[redacted]", "password=[redacted]"},
		{"already hash masked", "password=[redacted:0123abcd]", "password=[redacted:0123abcd]"},
		{"already masked quoted", `{"password": "[redacted]"}`, `{"password": "[redacted]"}`},
		{"mask prefix bypass", "password=[redacted]hunter2", "password=[redacted]"},
		{"bad hash mask", "password=[redacted:0123ABCD]", "password=[redacted]"},
		{"mask prefix only", "password=[redacted", "password=[redacted]"},
		{"assignment escaped quote", `{"password": "abc\"hunter2", "id": 1}`, `{"password": "[redacted]", "id": 1}`},
		{"assignment escaped single quote", `secret='it\'s hunter2' ok`, `secret='[redacted]' ok`},
		{"assignment unterminated", "password=\"abc hunter2\nnext line", "password=\"[redacted]\nnext line"},
		{"assignment unterminated backslash", `token="abc\`, `token="[redacted]`},
		{"assignment quoted then text", `token:""0 secret="a"b`, `token:""0 secret="[redacted]"b`},
		{"assignment next line", "password=\nhunter2", "password=\nhunter2"},
		{"several", "a@b.io and c@d.io", "[redacted] and [redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := r.String(tt.in); got != tt.want {
				t.Errorf("String(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStringIdempotent(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		r := newDefault(t, opts...)
		in := "password=" + testJWT + " Bearer " + testGitHub + " " + testCard + " x@y.io"
		once := r.String(in)
		if twice := r.String(once); twice != once {
			t.Errorf("not idempotent:\n once %q\ntwice %q", once, twice)
		}
	}
}

// TestCustomRulesIdempotent checks that custom patterns that match the text
// of a mask do not redact it again, while text glued to a mask is still
// redacted.
func TestCustomRulesIdempotent(t *testing.T) {
	letters := PatternRule{Name: "letters", Pattern: `[a-z]+`}
	digits := PatternRule{Name: "digits", Pattern: `\d+`}
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		for _, p := range []PatternRule{letters, digits} {
			r, err := New(Rules{Patterns: []PatternRule{p}}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			value := map[string]string{"letters": "xyz", "digits": "789"}[p.Name]
			for _, in := range []string{"xyz", "789", "xyz 789 [redacted] [redacted:0123abcd]", "[redacted]xyz", "[redacted:0123abcd]789"} {
				once := r.String(in)
				if strings.Contains(once, value) {
					t.Errorf("%s: String(%q) = %q, value not redacted", p.Name, in, once)
				}
				if twice := r.String(once); twice != once {
					t.Errorf("%s: not idempotent for %q:\n once %q\ntwice %q", p.Name, in, once, twice)
				}
			}
		}
	}
	// A fixed-width rule: the chunks shift when one is masked, but String
	// runs the rules until the result is stable.
	for _, opts := range [][]Option{nil, {WithHashKey([]byte("k"))}} {
		r, err := New(Rules{Patterns: []PatternRule{{Name: "three", Pattern: `.{3}`}}}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range []string{"abcdef", "abcdefgh", "[redacted][redacted]x", "ab[redacted]cdef", "x[redacted]y[redacted:0123abcd]z"} {
			once := r.String(in)
			if twice := r.String(once); twice != once {
				t.Errorf(".{3}: not idempotent for %q:\n once %q\ntwice %q", in, once, twice)
			}
		}
	}
	// A match that extends beyond a mask is still redacted.
	r, err := New(Rules{Patterns: []PatternRule{{Name: "x", Pattern: `\[redacted\]\w+`}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.String("[redacted]hunter2"); got != Mask {
		t.Errorf("mask followed by text = %q, want %q", got, Mask)
	}
}

func TestHashIdempotent(t *testing.T) {
	r := newDefault(t, WithHashKey([]byte("k")))
	h := r.Header(http.Header{"Authorization": {"Bearer abc"}})
	if again := r.Header(h); again.Get("Authorization") != h.Get("Authorization") {
		t.Errorf("Header rehashed: %q -> %q", h.Get("Authorization"), again.Get("Authorization"))
	}
	a := r.Attr(slog.String("password", "hunter2"))
	if again := r.Attr(a); again.Value.String() != a.Value.String() {
		t.Errorf("Attr rehashed: %q -> %q", a.Value, again.Value)
	}
	u, _ := url.Parse("https://u:pw@x.io/?token=abc#password=x")
	once := r.URL(u)
	back, err := url.Parse(once)
	if err != nil {
		t.Fatal(err)
	}
	if twice := r.URL(back); twice != once {
		t.Errorf("URL rehashed: %q -> %q", once, twice)
	}
}

// TestMatchingModes checks that each rule is compiled with its own
// syntax and matching mode: leftmost-first by default, leftmost-longest
// with Longest or SyntaxPOSIX, and an unknown syntax or an empty or
// invalid pattern is an error.
func TestMatchingModes(t *testing.T) {
	r, err := New(Rules{Patterns: []PatternRule{
		{Name: "x", Pattern: `q|qr`},
		{Name: "y", Pattern: `z|zw`, Longest: true},
		{Name: "z", Pattern: `k|kl`, Syntax: SyntaxPOSIX},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.String("qr zw kl"), "[redacted]r [redacted] [redacted]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, p := range []PatternRule{{Name: "empty"}, {Name: "bad", Pattern: `(`}, {Name: "syntax", Pattern: `a`, Syntax: 7}, {Name: "posix", Pattern: `(?i)a`, Syntax: SyntaxPOSIX}} {
		if _, err := New(Rules{Patterns: []PatternRule{p}}); err == nil {
			t.Errorf("%s: New accepted %+v", p.Name, p)
		}
	}
}

func TestHashKey(t *testing.T) {
	r := newDefault(t, WithHashKey([]byte("correlation-key")))
	a := r.String("user alice@example.com")
	b := r.String("again alice@example.com")
	c := r.String("user bob@example.com")
	re := regexp.MustCompile(`^user \[redacted:[0-9a-f]{8}\]$`)
	if !re.MatchString(a) {
		t.Fatalf("unexpected hashed output %q", a)
	}
	if strings.TrimPrefix(a, "user ") != strings.TrimPrefix(b, "again ") {
		t.Errorf("equal values hash differently: %q, %q", a, b)
	}
	if a == c {
		t.Errorf("different values hash equally: %q", a)
	}
	other := newDefault(t, WithHashKey([]byte("other-key")))
	if other.String("user alice@example.com") == a {
		t.Error("different keys produce equal hashes")
	}
}

func TestHashKeyCopied(t *testing.T) {
	key := []byte("key-one")
	r := newDefault(t, WithHashKey(key))
	before := r.String(testJWT)
	copy(key, "changed")
	if after := r.String(testJWT); after != before {
		t.Errorf("changing the caller's key changed the output: %q -> %q", before, after)
	}
}

func TestNewErrors(t *testing.T) {
	tests := []struct {
		name  string
		rules Rules
		opts  []Option
		want  string
	}{
		{"empty key", Rules{Keys: []KeyRule{{Name: "_-"}}}, nil, "key rule 0 has an empty name"},
		{"empty pattern", Rules{Patterns: []PatternRule{{Name: "x"}}}, nil, `pattern rule 0: empty pattern`},
		{"empty hash key", Rules{}, []Option{WithHashKey(nil)}, "hash key is empty"},
		{"no classes", Rules{}, []Option{WithClasses()}, "at least one class"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.rules, tt.opts...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New() = %v, %v; want error containing %q", r, err, tt.want)
			}
		})
	}
}

// TestNewErrorsHoldNoRuleText checks that no error from New holds the text
// of a rule: neither its Pattern, which may match a literal credential,
// nor its Name. The error of the regexp package quotes the pattern, and
// New wrapped it with the rule's name, so a rule rejected at start-up
// leaked both into the log that reported it. Each error names the rule
// by its index and wraps a reason from a fixed set.
func TestNewErrorsHoldNoRuleText(t *testing.T) {
	const secret = "hunter2-s3cr3t"
	name := "name-" + secret
	tests := []struct {
		name string
		p    PatternRule
		want error
	}{
		{"empty", PatternRule{Name: name}, ErrEmptyPattern},
		{"perl", PatternRule{Name: name, Pattern: secret + "("}, ErrInvalidPattern},
		{"perl repeat", PatternRule{Name: name, Pattern: secret + "**"}, ErrInvalidPattern},
		{"perl class", PatternRule{Name: name, Pattern: "[" + secret}, ErrInvalidPattern},
		{"perl escape", PatternRule{Name: name, Pattern: secret + `\x{zz}`}, ErrInvalidPattern},
		{"perl utf-8", PatternRule{Name: name, Pattern: secret + "\xff"}, ErrInvalidPattern},
		{"posix", PatternRule{Name: name, Pattern: "(?i)" + secret, Syntax: SyntaxPOSIX}, ErrInvalidPattern},
		{"posix longest", PatternRule{Name: name, Pattern: secret + `\d(`, Syntax: SyntaxPOSIX, Longest: true}, ErrInvalidPattern},
		{"syntax", PatternRule{Name: name, Pattern: secret, Syntax: 7}, ErrUnknownSyntax},
		{"syntax negative", PatternRule{Name: name, Pattern: secret, Syntax: -1}, ErrUnknownSyntax},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// After a valid rule, so the index is not 0, and with
			// classes that drop the rule: it is checked all the same.
			rules := Rules{Patterns: []PatternRule{{Name: "ok", Pattern: "a"}, tt.p}}
			for _, opts := range [][]Option{nil, {WithClasses(ClassPII)}} {
				_, err := New(rules, opts...)
				if err == nil {
					t.Fatalf("New accepted %+v", tt.p)
				}
				if !errors.Is(err, tt.want) {
					t.Errorf("error %q does not wrap %q", err, tt.want)
				}
				if !strings.Contains(err.Error(), "pattern rule 1: ") {
					t.Errorf("error %q does not name rule 1", err)
				}
				for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
					if strings.Contains(text, "hunter2") {
						t.Errorf("error holds rule text: %q", text)
					}
				}
				// Nothing it wraps holds it either.
				for e := err; e != nil; e = errors.Unwrap(e) {
					if strings.Contains(e.Error(), "hunter2") {
						t.Errorf("wrapped %T holds rule text: %q", e, e)
					}
				}
			}
		})
	}
	// The other errors hold no caller text either.
	for _, rules := range []Rules{{Keys: []KeyRule{{Name: "_-_"}}}} {
		if _, err := New(rules); err == nil || strings.Contains(err.Error(), "_-_") {
			t.Errorf("New(%+v) = %v", rules, err)
		}
	}
}

func TestWithClasses(t *testing.T) {
	r := newDefault(t, WithClasses(ClassSecret))
	in := "alice@example.com password=x " + testCard
	want := "alice@example.com password=[redacted] " + testCard
	if got := r.String(in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if r.SensitiveKey("email") {
		t.Error("pii key rule kept")
	}
	if !r.SensitiveKey("password") {
		t.Error("secret key rule dropped")
	}
}

func TestCustomRules(t *testing.T) {
	rules := DefaultRules()
	rules.Keys = append(rules.Keys, KeyRule{Name: "ssn", Class: ClassPII})
	rules.Patterns = append(rules.Patterns, PatternRule{
		Name:    "ticket",
		Class:   ClassSecret,
		Pattern: `TKT-(\d+)`,
		Check:   func(s string) bool { return s != "0" },
	})
	r, err := New(rules)
	if err != nil {
		t.Fatal(err)
	}
	if !r.SensitiveKey("user_SSN") {
		t.Error("custom key rule not applied")
	}
	if got, want := r.String("TKT-42 TKT-0"), "TKT-[redacted] TKT-0"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Changing the rules after New must not affect the redactor.
	rules.Patterns[len(rules.Patterns)-1].Pattern = `never`
	if got := r.String("TKT-42"); got != "TKT-[redacted]" {
		t.Errorf("redactor changed after rules were modified: %q", got)
	}
}

func TestSensitiveKey(t *testing.T) {
	r := newDefault(t)
	tests := []struct {
		key  string
		want bool
	}{
		{"password", true},
		{"DB_PASSWORD", true},
		{"Authorization", true},
		{"Proxy-Authorization", true},
		{"X-Api-Key", true},
		{"api.key", true},
		{"Set-Cookie", true},
		{"access_token", true},
		{"X-Amz-Security-Token", true},
		{"aws_secret_access_key", true},
		{"client_secret", true},
		{"user.email", true},
		{"max_tokens", false},
		{"token_count", false},
		{"username", false},
		{"", false},
		{strings.Repeat("long", 40) + "_token", true},
	}
	for _, tt := range tests {
		if got := r.SensitiveKey(tt.key); got != tt.want {
			t.Errorf("SensitiveKey(%q) = %v, want %v", tt.key, got, tt.want)
		}
	}
}

func TestError(t *testing.T) {
	r := newDefault(t)
	if got := r.Error(nil); got != "" {
		t.Errorf("Error(nil) = %q", got)
	}
	err := fmt.Errorf("connect: %w", errors.New("auth failed for bob@example.com with token="+testGitHub))
	want := "connect: auth failed for [redacted] with token=[redacted]"
	if got := r.Error(err); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	err = errors.New("dial postgres://u:alpha@hunter2@db:5432/x: timeout")
	want = "dial postgres://u:[redacted]@db:5432/x: timeout"
	if got := r.Error(err); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// TestMaskedUsername checks that a URL whose user name is already a mask
// still has its password masked.
func TestMaskedUsername(t *testing.T) {
	r := newDefault(t)
	for _, in := range []string{
		"postgres://[redacted]:hunter2@db/x",
		"postgres://[redacted:0123abcd]:hunter2@db/x",
		"postgres://a[redacted]b:hunter2@db/x",
		"postgres://[redacted][redacted]:hunter2@db/x",
	} {
		got := r.String(in)
		if strings.Contains(got, "hunter2") {
			t.Errorf("String(%q) = %q: password kept", in, got)
		}
		if again := r.String(got); again != got {
			t.Errorf("String(%q) not idempotent: %q then %q", in, got, again)
		}
		if got := r.Error(errors.New("dial " + in)); strings.Contains(got, "hunter2") {
			t.Errorf("Error(%q) = %q: password kept", in, got)
		}
	}
	// An IPv6 host is not taken for a user name.
	if in := "http://[::1]:8080/x"; r.String(in) != in {
		t.Errorf("String(%q) = %q", in, r.String(in))
	}
}

func TestIsCardNumber(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"4111111111111111", true},
		{"0 4111 1111 1111 1111 0", true},    // card inside a run
		{"1234 5678 9012 3456 7890", false},  // no window passes
		{"378282246310005", true},            // 15 digits
		{"2223003122003222", true},           // 2-series
		{"6011 1111 1111 1117", true},        // spaced
		{"4111111111111112", false},          // Luhn
		{"1111111111111117", false},          // first digit
		{"411111111111", false},              // too short
		{"41111111111111111111", false},      // too long
		{"4111a11111111111", false},          // not a digit
		{"7111111111111111111111", false},    // too long and bad prefix
		{"4-1-1-1-1-1-1-1-1-1-1-1-1", false}, // 13 digits, bad Luhn
	}
	for _, tt := range tests {
		if got := isCardNumber(tt.in); got != tt.want {
			t.Errorf("isCardNumber(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	r := newDefault(t, WithHashKey([]byte("k")))
	want := r.String("token=" + testJWT)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if got := r.String("token=" + testJWT); got != want {
					t.Errorf("got %q, want %q", got, want)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestMaskSpansMergesAdjacent(t *testing.T) {
	s := "a[redacted][redacted:0123abcd] [redacted]"
	want := [][2]int{{1, 30}, {31, 41}}
	if got := maskSpans(s); !reflect.DeepEqual(got, want) {
		t.Errorf("maskSpans(%q) = %v, want %v", s, got, want)
	}
}
