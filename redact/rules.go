package redact

import (
	"regexp"
	"strings"
)

// DefaultRules returns a fresh copy of the built-in rules, so callers may
// append to it freely.
//
// Key rules (see [KeyRule] for how keys match): password, passwd,
// passphrase, secret, secretkey, token, authorization, apikey, accesskey,
// privatekey, credential, credentials, cookie, signature and sessionid are
// [ClassSecret]; email is [ClassPII].
//
// Pattern rules. Each finds its matches in the original text, so a match
// is found even where it overlaps another rule's match; overlapping and
// adjacent matches are replaced with one mask (see [Redactor.String]):
//
//   - "private-key": PEM private key blocks ([ClassSecret]).
//   - "url-credentials": the password in scheme://user:password@host
//     ([ClassSecret]). As in [net/url], the user information ends at the
//     last '@' before the path, query or fragment, so both the user name
//     and the password may contain '@'. A user name that is already a mask,
//     such as "[redacted]" or "[redacted:0123abcd]", does not hide the
//     password after it.
//   - "assignment": the value in password=..., "token": "...", api_key: ...
//     and similar, on the same line as the key ([ClassSecret]). A quoted
//     value runs to its closing quote, honouring backslash escapes; the
//     quotes are kept, and a value that is not closed is replaced up to the
//     end of the line. An unquoted value ends only at whitespace or the end
//     of the text: punctuation such as ',', ';', '&', '}', ')' or ']' is
//     part of it, even at its start. In {"password":x,"id":1} the rest of
//     the object is therefore replaced too; this fails closed. An unquoted
//     value that starts with "Bearer " is replaced together with the token
//     after it.
//   - "bearer": the token after "Bearer " on the same line ([ClassSecret]).
//   - "jwt": JSON Web Tokens ([ClassSecret]).
//   - "api-key": well-known key shapes from AWS, GitHub, GitLab, Slack,
//     Stripe, Google and "sk-" style keys ([ClassSecret]).
//   - "email": email addresses ([ClassPII]).
//   - "card": runs of digits, optionally grouped by single spaces or dashes,
//     that contain 13 to 19 digits in consecutive whole groups starting
//     with 2 to 6 and passing the Luhn check ([ClassPII]). The whole run is
//     replaced.
func DefaultRules() Rules {
	secret := func(name string) KeyRule { return KeyRule{Name: name, Class: ClassSecret} }
	return Rules{
		Keys: []KeyRule{
			secret("password"),
			secret("passwd"),
			secret("passphrase"),
			secret("secret"),
			secret("secretkey"),
			secret("token"),
			secret("authorization"),
			secret("apikey"),
			secret("accesskey"),
			secret("privatekey"),
			secret("credential"),
			secret("credentials"),
			secret("cookie"),
			secret("signature"),
			secret("sessionid"),
			{Name: "email", Class: ClassPII},
		},
		Patterns: []PatternRule{
			{
				Name:      "private-key",
				Class:     ClassSecret,
				Regexp:    regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
				Prefilter: containsAny("PRIVATE KEY-----"),
			},
			{
				Name:  "url-credentials",
				Class: ClassSecret,
				// The user name may hold complete masks, whose ':' is not the
				// password separator, but no other '[', so an IPv6 host such
				// as [::1] is not taken for a user name.
				Regexp:    regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://(?:[^\s:/?#[]|\[redacted(?::[0-9a-f]{8})?\])*:([^\s/?#]+)@`),
				Prefilter: containsAny("://"),
			},
			{
				Name:  "assignment",
				Class: ClassSecret,
				Regexp: regexp.MustCompile(`(?i)(?:password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)` +
					`["']?[ \t]*[=:][ \t]*(?:"((?:[^"\\\n]|\\.)*\\?)"?|'((?:[^'\\\n]|\\.)*\\?)'?|((?:bearer[ \t]+)?\S+))`),
				Prefilter: containsAnyFold("pass", "secret", "token", "key"),
			},
			{
				Name:      "bearer",
				Class:     ClassSecret,
				Regexp:    regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9\-._~+/]{8,}=*)`),
				Prefilter: containsAnyFold("bearer"),
			},
			{
				Name:      "jwt",
				Class:     ClassSecret,
				Regexp:    regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`),
				Prefilter: containsAny("eyJ"),
			},
			{
				Name:  "api-key",
				Class: ClassSecret,
				Regexp: regexp.MustCompile(`\b(?:` +
					`(?:AKIA|ASIA)[0-9A-Z]{16}\b` + // AWS access key ID
					`|gh[pousr]_[A-Za-z0-9]{36,}` + // GitHub token
					`|github_pat_[A-Za-z0-9_]{22,}` + // GitHub fine-grained token
					`|glpat-[A-Za-z0-9_-]{20,}` + // GitLab token
					`|xox[abposr]-[A-Za-z0-9-]{10,}` + // Slack token
					`|[rs]k_(?:live|test)_[A-Za-z0-9]{16,}` + // Stripe key
					`|AIza[0-9A-Za-z_-]{35}` + // Google API key
					`|sk-[A-Za-z0-9_-]{20,}` + // "sk-" style API key
					`)`),
				Prefilter: containsAny("AKIA", "ASIA", "gh", "github_pat_", "glpat-", "xox", "k_live_", "k_test_", "AIza", "sk-"),
			},
			{
				Name:      "email",
				Class:     ClassPII,
				Regexp:    regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`),
				Prefilter: containsAny("@"),
			},
			{
				Name:      "card",
				Class:     ClassPII,
				Regexp:    regexp.MustCompile(`\b\d(?:[ -]?\d){12,}\b`),
				Check:     isCardNumber,
				Prefilter: hasDigits(13),
			},
		},
	}
}

// containsAny returns a prefilter that reports whether s contains one of
// the literals.
func containsAny(literals ...string) func(string) bool {
	return func(s string) bool {
		for _, l := range literals {
			if strings.Contains(s, l) {
				return true
			}
		}
		return false
	}
}

// containsAnyFold is like containsAny but ignores case. The literals must be
// lower-case ASCII. Because (?i) regexps also fold the long s (U+017F) to
// "s" and the Kelvin sign (U+212A) to "k", text with either of them always
// passes.
func containsAnyFold(literals ...string) func(string) bool {
	return func(s string) bool {
		if strings.Contains(s, "ſ") || strings.Contains(s, "K") {
			return true
		}
		for _, l := range literals {
			if indexFold(s, l) >= 0 {
				return true
			}
		}
		return false
	}
}

// indexFold returns the index of the lower-case ASCII literal lower in s,
// ignoring ASCII case, or -1. It does not allocate.
func indexFold(s, lower string) int {
	first, upper := lower[0], lower[0]
	if 'a' <= first && first <= 'z' {
		upper = first - ('a' - 'A')
	}
	for i := 0; i+len(lower) <= len(s); i++ {
		if c := s[i]; c != first && c != upper {
			continue
		}
		j := 1
		for j < len(lower) {
			c := s[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lower[j] {
				break
			}
			j++
		}
		if j == len(lower) {
			return i
		}
	}
	return -1
}

// hasDigits returns a prefilter that reports whether s has at least n
// decimal digits.
func hasDigits(n int) func(string) bool {
	return func(s string) bool {
		count := 0
		for i := 0; i < len(s); i++ {
			if '0' <= s[i] && s[i] <= '9' {
				count++
				if count >= n {
					return true
				}
			}
		}
		return false
	}
}

// isCardNumber reports whether s, a run of digit groups separated by single
// spaces or dashes, holds a card number: one or more consecutive whole
// groups with 13 to 19 digits in total that start with a card network digit
// (2 to 6) and pass the Luhn check. A single group longer than 19 digits is
// never a card number.
func isCardNumber(s string) bool {
	groups := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '-' })
	var digits [19]byte
	for i := range groups {
		n := 0
		for _, g := range groups[i:] {
			if n+len(g) > len(digits) {
				break
			}
			for k := 0; k < len(g); k++ {
				if g[k] < '0' || g[k] > '9' {
					return false
				}
				digits[n] = g[k] - '0'
				n++
			}
			if n >= 13 && digits[0] >= 2 && digits[0] <= 6 && luhn(digits[:n]) {
				return true
			}
		}
	}
	return false
}

// luhn reports whether digits pass the Luhn checksum.
func luhn(digits []byte) bool {
	sum := 0
	for i := range digits {
		d := int(digits[len(digits)-1-i])
		if i%2 == 1 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}
