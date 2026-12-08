package redact

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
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
		{"fragment keeps plus", "https://app.io/cb#Bearer%20abc+def+ghi", "https://app.io/cb#[redacted]"},
		{"query plus is space", "https://x.io/?q=a+b", "https://x.io/?q=a+b"},
		{"malformed value", "https://x.io/?q=alice%40example.com%zz&page=2", "https://x.io/?q=[redacted]&page=2"},
		{"malformed key", "https://x.io/?alice%40example.com%zz=1&page=2", "https://x.io/?[redacted]&page=2"},
		{"malformed key no value", "https://x.io/?%zz=&page=2", "https://x.io/?[redacted]&page=2"},
		{"malformed bare", "https://x.io/?alice%40example.com%zz&page=2", "https://x.io/?[redacted]&page=2"},
		// A padding '=' splits a token into a key and a value: the key
		// is checked too, and the whole parameter masked.
		{"padded bearer fragment", "https://app.io/cb#Bearer%20abcdefgh==&state=s", "https://app.io/cb#[redacted]&state=s"},
		{"padded bearer query", "https://x.io/?Bearer%20abcdefgh==&page=2", "https://x.io/?[redacted]&page=2"},
		{"key pattern with value", "https://x.io/?alice%40example.com=1&page=2", "https://x.io/?[redacted]&page=2"},
		{"whole parameter pattern", "https://x.io/?secret%22=hunter2&page=2", "https://x.io/?[redacted]&page=2"},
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

// TestURLClasses checks that a Redactor without secret rules keeps userinfo
// passwords but still masks personal data.
func TestURLClasses(t *testing.T) {
	in := "postgres://app:hunter2@db/x?q=alice%40example.com&page=2"
	u, err := url.Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	pii := newDefault(t, WithClasses(ClassPII))
	if got, want := pii.URL(u), "postgres://app:hunter2@db/x?q=[redacted]&page=2"; got != want {
		t.Errorf("PII only: URL(%q)\n got %q\nwant %q", in, got, want)
	}
	secret := newDefault(t, WithClasses(ClassSecret))
	if got, want := secret.URL(u), "postgres://app:%5Bredacted%5D@db/x?q=alice%40example.com&page=2"; got != want {
		t.Errorf("secret only: URL(%q)\n got %q\nwant %q", in, got, want)
	}
	// A password that holds personal data is masked even without secret rules.
	u, _ = url.Parse("ftp://bob:alice%40example.com@h/")
	if got, want := pii.URL(u), "ftp://bob:%5Bredacted%5D@h/"; got != want {
		t.Errorf("PII password: got %q, want %q", got, want)
	}
}

// TestURLWholeParameterEmptyValue checks that a parameter with an empty
// value is checked as a whole, "key=", as String would see it, so a rule
// that needs the '=' after a key matches in a URL too; and that the user
// name and password are checked as a whole.
func TestURLWholeParameterEmptyValue(t *testing.T) {
	rules := Rules{Patterns: []PatternRule{
		{Name: "ticket", Class: ClassSecret, Pattern: `TKT-(\d+)=`},
		{Name: "pair", Class: ClassSecret, Pattern: `bob:open`},
	}}
	r, err := New(rules, WithClasses(ClassSecret))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.String("TKT-123="); got != "TKT-[redacted]=" {
		t.Fatalf("String = %q", got)
	}
	tests := []struct{ in, want string }{
		{"https://h/?TKT-123=", "https://h/?[redacted]"},
		{"https://h/#TKT-123=", "https://h/#[redacted]"},
		{"https://h/?a=1&TKT-123=&b=", "https://h/?a=1&[redacted]&b="},
		{"https://h/?TKT-123=&TKT-9=x", "https://h/?[redacted]&[redacted]"},
		// Empty parameters without a match are kept as they are.
		{"https://h/?a=&b&c=1#d=&e", "https://h/?a=&b&c=1#d=&e"},
		{"https://h/?TKT-123", "https://h/?TKT-123"},
		// The user name and password as a whole: both are masked (and
		// the password always is, with secret rules).
		{"https://bob:open@h/", "https://%5Bredacted%5D:%5Bredacted%5D@h/"},
		{"https://bob:shut@h/", "https://bob:%5Bredacted%5D@h/"},
	}
	for _, tt := range tests {
		u, err := url.Parse(tt.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.URL(u); got != tt.want {
			t.Errorf("URL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestURLOverlappingRules checks that every candidate in a URL is checked
// and the union of what they cover is masked, when rules overlap: the
// user name, the password, and the two as a whole; a parameter's key, its
// value, and the parameter as a whole.
func TestURLOverlappingRules(t *testing.T) {
	rules := Rules{Patterns: []PatternRule{
		{Name: "pair", Class: ClassPII, Pattern: `bob:open`},
		{Name: "word", Class: ClassPII, Pattern: `open`},
		{Name: "user", Class: ClassPII, Pattern: `^carl$`},
		{Name: "carl pair", Class: ClassPII, Pattern: `carl:shut`},
		{Name: "ticket", Class: ClassPII, Pattern: `TKT-(\d+)=`},
		{Name: "email", Class: ClassPII, Pattern: `[a-z]+@[a-z.]+`},
	}}
	// Without secret rules, passwords are masked only on a match.
	r, err := New(rules, WithClasses(ClassPII))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ in, want string }{
		// The password matches alone, and the pair as a whole: both.
		{"https://bob:open@h/", "https://%5Bredacted%5D:%5Bredacted%5D@h/"},
		// The user name matches alone, and the pair as a whole: both.
		{"https://carl:shut@h/", "https://%5Bredacted%5D:%5Bredacted%5D@h/"},
		// Only the password: the user name stays.
		{"https://dan:open@h/", "https://dan:%5Bredacted%5D@h/"},
		{"https://carl@h/", "https://%5Bredacted%5D@h/"},
		// The value matches alone, and the key with '=' as a whole.
		{"https://h/?TKT-123=alice%40example.com", "https://h/?[redacted]"},
		{"https://h/#TKT-123=alice%40example.com", "https://h/#[redacted]"},
		{"https://h/?TKT-123=%zz", "https://h/?[redacted]"},
		// Only the value.
		{"https://h/?id=alice%40example.com", "https://h/?id=[redacted]"},
	}
	for _, tt := range tests {
		u, err := url.Parse(tt.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.URL(u); got != tt.want {
			t.Errorf("URL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestURLCoverageFromSpans checks that which part of "name:password" or
// "key=value" a match covers is found from the ranges it masks in the
// original text, not from the rendered result: when a part holds mask
// text, a pair masked from its start can render as text that still starts
// with that part.
func TestURLCoverageFromSpans(t *testing.T) {
	rules := Rules{Patterns: []PatternRule{
		{Name: "pair", Class: ClassPII, Pattern: `\[redacted\]hunter2:hunter2:`},
		{Name: "param", Class: ClassPII, Pattern: `\[redacted\]hunter2=hunter2=`},
		{Name: "word", Class: ClassPII, Pattern: `secret`},
	}}
	for _, opts := range [][]Option{{WithClasses(ClassPII)}, {WithClasses(ClassPII), WithHashKey([]byte("k"))}} {
		r, err := New(rules, opts...)
		if err != nil {
			t.Fatal(err)
		}
		// "[redacted]hunter2:hunter2:hunter2:" redacts to
		// "[redacted]hunter2:", which starts with the user name.
		u := &url.URL{Scheme: "https", Host: "h", User: url.UserPassword("[redacted]hunter2", "hunter2:hunter2:")}
		if got := r.URL(u); strings.Contains(got, "hunter2") {
			t.Errorf("URL(%q) = %q", u, got)
		}
		// "[redacted]hunter2=hunter2=hunter2=x-secret" redacts to
		// "[redacted]hunter2=x-[redacted]", which starts with the key and
		// '='; the value matches alone too, so only it was masked.
		for _, in := range []string{
			"https://h/?%5Bredacted%5Dhunter2=hunter2%3Dhunter2%3Dx-secret",
			"https://h/#%5Bredacted%5Dhunter2=hunter2=hunter2=x-secret",
			"https://h/?%5Bredacted%5Dhunter2=hunter2%3Dhunter2%3D",
		} {
			u, err := url.Parse(in)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.URL(u); strings.Contains(got, "hunter2") {
				t.Errorf("URL(%q) = %q", in, got)
			}
		}
	}
}

// maskRules returns a Redactor whose rules match "open" and each of
// extra, all of class PII, which may match mask text: a mask put in
// place of a part can then make a new match with its neighbour.
func maskRules(t testing.TB, extra []string, opts ...Option) *Redactor {
	t.Helper()
	rules := Rules{Patterns: []PatternRule{{Name: "open", Class: ClassPII, Pattern: `open`}}}
	for i, e := range extra {
		rules.Patterns = append(rules.Patterns, PatternRule{Name: "extra" + string(rune('a'+i)), Class: ClassPII, Pattern: e})
	}
	// PII only: a password is masked only if a rule covers it.
	r, err := New(rules, append([]Option{WithClasses(ClassPII)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// urlTwice returns URL of raw, and URL of that result parsed again.
func urlTwice(t *testing.T, r *Redactor, raw string) (once, twice string) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	once = r.URL(u)
	back, err := url.Parse(once)
	if err != nil {
		t.Fatalf("URL(%q) = %q does not parse: %v", raw, once, err)
	}
	return once, r.URL(back)
}

// TestURLIdempotent checks that a mask put in place of a part, which
// makes a new match with its neighbour, is caught when the part is
// emitted: the part is masked further at once, from its original text, so
// a second call changes nothing. The path is never changed.
func TestURLIdempotent(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra []string
		in    string
		want  string
	}{
		{"query value", []string{`q=\[redacted\]`}, "https://h/?q=x-open-y&a=1", "https://h/?[redacted]&a=1"},
		{"fragment value", []string{`q=\[redacted\]`}, "https://h/p#q=x-open-y&a=1", "https://h/p#[redacted]&a=1"},
		{"query key", []string{`\[redacted\]=v`}, "https://h/?x-open-y=v", "https://h/?[redacted]"},
		{"password makes pair", []string{`bob:\[redacted\]`}, "https://bob:x-open-y@h/", "https://%5Bredacted%5D:%5Bredacted%5D@h/"},
		{"name makes pair", []string{`bob`, `\[redacted\]:pw`}, "https://x-bob-y:pw@h/", "https://%5Bredacted%5D:%5Bredacted%5D@h/"},
		{"name alone", []string{`\[redacted\]@`}, "https://x-open-y@h/", "https://%5Bredacted%5D@h/"},
		{"path", []string{`q=\[redacted\]`}, "https://h/x-open-y/q=x-open-y", "https://h/x-open-y/q=x-open-y"},
		{"no new match", []string{`q=\[redacted\]x`}, "https://h/?q=x-open-y", "https://h/?q=[redacted]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := maskRules(t, c.extra)
			once, twice := urlTwice(t, r, c.in)
			if once != c.want {
				t.Errorf("URL(%q) = %q, want %q", c.in, once, c.want)
			}
			if twice != once {
				t.Errorf("not idempotent: once %q, twice %q", once, twice)
			}
		})
	}
	// A part masked further is masked from its original text, so its
	// hash still correlates with the same text elsewhere.
	r := maskRules(t, []string{`q=\[redacted:[0-9a-f]{8}\]`}, WithHashKey([]byte("k")))
	once, twice := urlTwice(t, r, "https://h/?q=x-open-y")
	if want := "https://h/?" + r.mask("q=x-open-y"); once != want || twice != once {
		t.Errorf("hashed: once %q, twice %q, want %q", once, twice, want)
	}
}

// FuzzURLIdempotent checks that URL is a fixed point on its own results
// for rule sets whose patterns match mask text next to other text, so
// that masking one part can make a new match: with the user name, the
// password, a parameter's key or its value. The whole URL is masked only
// as a last resort, which no input is known to reach.
func FuzzURLIdempotent(f *testing.F) {
	f.Add("https://h/?q=x-open-y", uint8(0))
	f.Add("https://bob:x-open-y@h/#q=open&r=1", uint8(1))
	f.Add("https://bob:pw@h/?open=1&q=", uint8(2))
	f.Add("https://open:open@h/?q=x-open-y#q=x-open-y", uint8(3))
	sets := [][]string{
		{`q=\[redacted\]`},
		{`bob:\[redacted\]`, `\[redacted\]&`},
		{`bob`, `\[redacted\]:pw`, `\[redacted\]=1`},
		{`\]:\[`, `=\[red`, `acted\]$`},
		{`[a-z]+[=:]\[redacted[^\]]*\]`, `\[redacted[^\]]*\][=:][a-z]+`},
	}
	var rs []*Redactor
	for _, set := range sets {
		rs = append(rs, maskRules(f, set), maskRules(f, set, WithHashKey([]byte("k"))))
		rules := DefaultRules()
		for _, e := range append(set, `open`) {
			rules.Patterns = append(rules.Patterns, PatternRule{Name: e, Class: ClassPII, Pattern: e})
		}
		d, err := New(rules)
		if err != nil {
			f.Fatal(err)
		}
		rs = append(rs, d)
	}
	f.Fuzz(func(t *testing.T, raw string, pick uint8) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		if _, err := url.Parse(u.String()); err != nil {
			return
		}
		r := rs[int(pick)%len(rs)]
		once := r.URL(u)
		if once == Mask {
			t.Fatalf("URL(%q) fell back to the whole mask", raw)
		}
		back, err := url.Parse(once)
		if err != nil {
			t.Fatalf("URL(%q) = %q does not parse: %v", raw, once, err)
		}
		if twice := r.URL(back); twice != once {
			t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", raw, once, twice)
		}
	})
}

// TestURLHandBuilt checks that URL redacts what the text of a URL means,
// not its fields as set: String writes the Opaque of a URL built by hand
// as it is, and its Host or Path where a parser finds a userinfo, so
// {Scheme: "https", Opaque: "//u:hunter2@example.com/path"}, whose User is
// nil, was written with the password. Every URL here is parsed again
// before it is redacted, or masked.
func TestURLHandBuilt(t *testing.T) {
	r := newDefault(t)
	pw := "%5Bredacted%5D"
	for _, tt := range []struct {
		u    *url.URL
		want string
	}{
		{&url.URL{Scheme: "https", Opaque: "//u:hunter2@example.com/path"}, "https://u:" + pw + "@example.com/path"},
		{&url.URL{Scheme: "https", Opaque: "//u:hunter2@example.com/p", RawQuery: "x=1", Fragment: "token=hunter2"},
			"https://u:" + pw + "@example.com/p?x=1#token=[redacted]"},
		{&url.URL{Scheme: "https", Opaque: "//example.com/p?token=hunter2"}, "https://example.com/p?token=[redacted]"},
		{&url.URL{Scheme: "https", Opaque: "//example.com/p", RawQuery: "token=hunter2"}, "https://example.com/p?token=[redacted]"},
		{&url.URL{Scheme: "https", Path: "u:hunter2@example.com"}, "https://u:" + pw + "@example.com"},
		{&url.URL{Scheme: "https", Opaque: "u:hunter2@example.com"}, "https:" + Mask},
		{&url.URL{Scheme: "mailto", Opaque: "alice@example.com"}, "mailto:" + Mask},
		{&url.URL{Scheme: "https", Host: "u:hunter2@example.com"}, Mask},
		{&url.URL{Scheme: "https", Host: "example.com", User: url.UserPassword("u", "hunter2")}, "https://u:" + pw + "@example.com"},
		{&url.URL{Scheme: "urn", Opaque: "isbn:0451450523"}, "urn:isbn:0451450523"},
	} {
		got := r.URL(tt.u)
		if strings.Contains(got, "hunter2") && !strings.Contains(tt.want, "hunter2") {
			t.Errorf("URL(%q) = %q: password kept", tt.u, got)
		}
		if got != tt.want {
			t.Errorf("URL(%q) = %q, want %q", tt.u, got, tt.want)
		}
		if got == Mask {
			continue
		}
		back, err := url.Parse(got)
		if err != nil {
			t.Fatalf("URL(%q) = %q does not parse: %v", tt.u, got, err)
		}
		if again := r.URL(back); again != got {
			t.Errorf("URL(%q) = %q, then %q", tt.u, got, again)
		}
	}
}

// TestFormattedURLPasswordMasked checks that a URL or a userinfo written
// by the formatter, as a value, a pointer, through an unexported field or
// as the URL of a *url.Error, never holds its password, whatever the
// rules: their String methods write it, and the fields of a url.URL
// value, written as fields, hold it. A rule set without ClassSecret, whose
// rules match no password, shows it.
func TestFormattedURLPasswordMasked(t *testing.T) {
	u := &url.URL{Scheme: "https", Host: "example.com", User: url.UserPassword("u", "hunter2"), Path: "/p"}
	opaque := &url.URL{Scheme: "https", Opaque: "//u:hunter2@example.com/path"}
	type hidden struct{ u *url.URL }
	type hiddenInfo struct{ u url.Userinfo }
	cases := map[string]any{
		"pointer":             u,
		"value":               *u,
		"opaque":              opaque,
		"opaque value":        *opaque,
		"host":                &url.URL{Scheme: "https", Host: "u:hunter2@example.com"},
		"unexported":          hidden{u},
		"userinfo":            u.User,
		"userinfo value":      *u.User,
		"unexported userinfo": hiddenInfo{*u.User},
		"url error":           &url.Error{Op: "Get", URL: "https://u:hunter2@example.com/", Err: errors.New("x")},
		"url error opaque":    &url.Error{Op: "Get", URL: "https:u:hunter2@example.com", Err: errors.New("x")},
		"url error bad":       &url.Error{Op: "Get", URL: "https://u:hunter2@exa mple.com/\x01", Err: errors.New("x")},
		"wrapped url error":   []error{&url.Error{Op: "Get", URL: "https://u:hunter2@example.com/", Err: errors.New("x")}},
		"slice of urls":       []*url.URL{u, opaque},
		"map of urls":         map[string]url.URL{"a": *u},
	}
	for _, r := range []*Redactor{newDefault(t), newDefault(t, WithClasses(ClassPII))} {
		for name, v := range cases {
			if got := formatTest(v); strings.Contains(got, "hunter2") {
				t.Errorf("%s: format = %q", name, got)
			}
			if got := r.Attr(slog.Any("v", v)).Value.String(); strings.Contains(got, "hunter2") {
				t.Errorf("%s: Attr = %q", name, got)
			}
		}
	}
	// Without a password, a URL is written as its String method writes
	// it, and so is the URL of a *url.Error.
	plain := &url.URL{Scheme: "https", Host: "example.com", User: url.User("u"), Path: "/p", RawQuery: "q=1"}
	if got, want := formatTest(plain), plain.String(); got != want {
		t.Errorf("format = %q, want %q", got, want)
	}
	if got, want := formatTest(u), "https://u:"+"%5Bredacted%5D"+"@example.com/p"; got != want {
		t.Errorf("format = %q, want %q", got, want)
	}
	if got := formatTest((*url.URL)(nil)); got != "<nil>" {
		t.Errorf("format(nil) = %q", got)
	}
}

// FuzzURLFields checks URL and the formatter on URLs built from fields,
// as by hand: the result never holds the password that the text of the
// URL gives its userinfo, and URL's result, parsed, gives itself again.
func FuzzURLFields(f *testing.F) {
	f.Add("https", "//u:hunter2@example.com/path", "", "", "", "")
	f.Add("https", "", "u:hunter2@example.com", "", "", "")
	f.Add("https", "", "", "u:hunter2@example.com", "", "")
	f.Add("https", "u:hunter2@example.com", "", "", "q=1", "")
	f.Add("", "", "h", "//u:hunter2@x/", "", "f")
	r := newDefault(f)
	f.Fuzz(func(t *testing.T, scheme, opaque, host, path, query, fragment string) {
		u := &url.URL{Scheme: scheme, Opaque: opaque, Host: host, Path: path, RawQuery: query, Fragment: fragment}
		secret := func(s string) string {
			p, err := url.Parse(s)
			if err != nil || p.User == nil {
				return ""
			}
			pw, _ := p.User.Password()
			if pw == "" || strings.Contains(Mask, pw) || strings.Contains(scheme, pw) {
				return ""
			}
			return pw
		}
		pw := secret(u.String())
		once := r.URL(u)
		if pw != "" && strings.Contains(once, pw) {
			t.Fatalf("URL(%q) = %q holds the password %q", u, once, pw)
		}
		if got := formatTest(u); pw != "" && strings.Contains(got, pw) {
			t.Fatalf("format(%q) = %q holds the password %q", u, got, pw)
		}
		if once == Mask {
			return
		}
		back, err := url.Parse(once)
		if err != nil {
			t.Fatalf("URL(%q) = %q does not parse: %v", u, once, err)
		}
		if twice := r.URL(back); twice != once {
			t.Fatalf("not idempotent for %q:\n once %q\ntwice %q", u, once, twice)
		}
	})
}

// urlStringer is a Stringer that writes a URL with its password.
type urlStringer struct{}

func (urlStringer) String() string { return "conn https://u:hunter2@example.com/db" }

// TestMethodURLPasswordMasked checks that the password of a URL in the
// text of an Error or String method is masked whatever the rules: an
// error from outside the standard library that wraps a *url.Error writes
// its message, URL and password, itself, where the formatter cannot mask
// the url.URL it came from. Only the password is replaced; the rest of
// the message, and the error, are kept.
func TestMethodURLPasswordMasked(t *testing.T) {
	ue := &url.Error{Op: "Get", URL: "https://u:hunter2@example.com/p", Err: errors.New("timeout")}
	cases := map[string]struct {
		v    any
		want string
	}{
		"wrapped url error": {userWrapper{ue}, `user: Get "https://u:[redacted]@example.com/p": timeout`},
		"wrapped twice":     {userWrapper{userWrapper{ue}}, `user: user: Get "https://u:[redacted]@example.com/p": timeout`},
		"joined":            {userWrapper{errors.Join(ue, errors.New("x"))}, "user: Get \"https://u:[redacted]@example.com/p\": timeout\nx"},
		"message":           {errors.New("dial postgres://app:hunter2@db:5432/app and ftp://a:b%40c@h/"), "dial postgres://app:[redacted]@db:5432/app and ftp://a:[redacted]@h/"},
		"stringer":          {urlStringer{}, "conn https://u:[redacted]@example.com/db"},
		"at in path":        {errors.New("see https://example.com/u:hunter2@x"), "see https://example.com/u:hunter2@x"},
		"no password":       {errors.New("https://u@example.com/"), "https://u@example.com/"},
	}
	// Rules of ClassPII only: none of them matches a URL password.
	for _, r := range []*Redactor{newDefault(t, WithClasses(ClassPII)), newDefault(t), newDefault(t, WithHashKey([]byte("k")))} {
		for name, tt := range cases {
			got := formatTest(tt.v)
			if got != tt.want {
				t.Errorf("%s: format = %q, want %q", name, got, tt.want)
			}
			a := r.Attr(slog.Any("e", tt.v)).Value.String()
			if name != "at in path" && strings.Contains(a, "hunter2") {
				t.Errorf("%s: Attr = %q", name, a)
			}
			if err, ok := tt.v.(error); ok {
				once := r.Error(err)
				if name != "at in path" && strings.Contains(once, "hunter2") {
					t.Errorf("%s: Error = %q", name, once)
				}
				if twice := r.Error(errors.New(once)); twice != once {
					t.Errorf("%s: Error not idempotent: %q, then %q", name, once, twice)
				}
			}
		}
	}
	if got := maskURLPasswords("a://u:" + Mask + "@h b://v:[redacted:0123abcd]@h"); got != "a://u:"+Mask+"@h b://v:[redacted:0123abcd]@h" {
		t.Errorf("masks masked again: %q", got)
	}
}
