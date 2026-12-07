package redact

import (
	"maps"
	"math/bits"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Header returns a redacted copy of h; h itself is not changed. Values of
// headers whose name is a sensitive key are replaced as a whole; other
// values are redacted with [Redactor.String]. Header returns nil if h is nil.
//
// The work is bounded as for [Redactor.Attr]: one call has a budget of
// 10,000 visits. Each value costs one visit, and each KiB of a value or a
// name one more, charged before it is read; so does each KiB by which a
// redacted value is longer than the value, since masks can be longer than
// what they replace. A charge that fails spends the budget: every value
// after it is masked too. Names are taken in sorted
// order, so which values the budget reaches does not depend on map
// iteration order. Sorting is charged before it starts, from quantities
// that do not depend on that order either: n·⌈log2(n+1)⌉ comparisons for
// n names, each one visit and one more per KiB of the longest name (see
// [sortCost]). If that costs more than the budget, every value is the
// plain [Mask], unread. So the same header gives the same result in any
// map order, and redacting the result again changes nothing: no part of
// the result costs more to redact again than its source did. A value the
// budget does not reach, or every value of a name it cannot afford to
// check, is replaced with the plain [Mask]
// without being read, hashed or copied. The result always has the same
// names, and the same number of values for each, as h; its slices are a
// copy, one entry per entry of h.
func (r *Redactor) Header(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	b := budget{left: maxVisits}
	out := make(http.Header, len(h))
	names, ok := sortNames(h, &b)
	if !ok {
		for name, values := range h {
			masked := make([]string, len(values))
			for i := range masked {
				masked[i] = Mask
			}
			out[name] = masked
		}
		return out
	}
	for _, name := range names {
		values := h[name]
		checked := b.takeN(textCost(len(name)))
		sensitive := checked && r.SensitiveKey(name)
		redacted := make([]string, len(values))
		for i, v := range values {
			switch {
			case !checked || !b.take():
				redacted[i] = Mask
			case sensitive:
				if b.takeN(textCost(len(v))) {
					redacted[i] = r.mask(v)
				} else {
					redacted[i] = Mask
				}
			default:
				if red, ok := r.redactText(v, &b); ok {
					redacted[i] = red
				} else {
					redacted[i] = Mask
				}
			}
		}
		out[name] = redacted
	}
	return out
}

// sortNames returns the names of h in sorted order, having charged budget
// b their [sortCost], or reports false, charging nothing and sorting
// nothing, if b does not have it: very many names, or long ones, are not
// sorted at the caller's expense. The cost is charged before sorting and
// depends only on the names, not on the order map iteration gives them, so
// whether a header fits does not change from call to call.
func sortNames(h http.Header, b *budget) (names []string, ok bool) {
	maxLen := 0
	for name := range h {
		maxLen = max(maxLen, len(name))
	}
	if !b.takeN(sortCost(len(h), maxLen, b.left)) {
		return nil, false
	}
	names = slices.Collect(maps.Keys(h))
	slices.Sort(names)
	return names, true
}

// sortCost is the number of visits that sorting n strings of at most
// maxLen bytes is charged: n·⌈log2(n+1)⌉ comparisons, each one visit and
// one more per KiB of maxLen, which a comparison may read. Past limit it
// returns limit+1.
func sortCost(n, maxLen, limit int) int {
	if n > limit {
		return limit + 1
	}
	per := 1 + textCost(maxLen)
	if per > limit {
		return limit + 1
	}
	return min(n*bits.Len(uint(n))*per, limit+1) // n, per <= maxVisits+1: no overflow
}

// URL returns u as a string with secrets removed; u itself is not changed.
// It replaces the userinfo password (if the Redactor has [ClassSecret]
// rules, or if the password contains a pattern match), the username if it
// contains a pattern match, and the value of every query or fragment
// parameter whose key is sensitive or whose value contains a pattern
// match. A parameter value is replaced as a whole. A parameter whose
// decoded key contains a pattern match is replaced entirely.
//
// Each part is also checked together with its neighbour, as
// [Redactor.String] would see them: "username:password", and a
// parameter's decoded "key=value" ("key=" for an empty value). Every
// candidate is checked, and the union of what they cover is masked, so
// rules that overlap (one matching the password, another the pair) leave
// nothing out: a match of the pair that reaches into the username masks
// it, and one that reaches into the password masks it. A match of a whole
// parameter that reaches into its key replaces the parameter entirely, as
// does one within its value that the value alone does not match: a '='
// may be part of a token, such as base64 padding in
// "#Bearer%20abcdefgh==". A parameter whose key or value
// is not validly percent-encoded cannot be checked, so it is replaced too:
// its value, or the whole parameter if the key is malformed. The path is
// kept as it is. URL returns "" if u is nil.
//
// Query parameters are decoded as in a query string, where '+' means a
// space; fragment parameters are decoded as in a path, where '+' is kept.
//
// The mask in the userinfo is percent-encoded, as URL syntax requires.
func (r *Redactor) URL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	if c.User != nil {
		orig := c.User.Username()
		name := orig
		nameHit := r.matched(orig)
		if pw, ok := c.User.Password(); ok {
			// Every candidate is checked, and the union of what they
			// cover is masked: the user name, the password, and the two
			// as a whole, "name:password", which a rule may match alone
			// or overlapping a match of one part (see [touched]).
			pwHit := r.matched(pw)
			inName, inPw := r.touched(orig, ":", pw)
			nameHit, pwHit = nameHit || inName, pwHit || inPw
			if nameHit {
				name = r.mask(orig)
			}
			if r.maskPasswords || pwHit {
				pw = r.mask(pw)
			}
			c.User = url.UserPassword(name, pw)
		} else {
			if nameHit {
				name = r.mask(orig)
			}
			c.User = url.User(name)
		}
	}
	c.RawQuery = r.params(c.RawQuery, url.QueryUnescape)
	fragment := c.EscapedFragment()
	c.Fragment, c.RawFragment = "", ""
	s := c.String()
	if fragment != "" {
		s += "#" + r.params(fragment, url.PathUnescape)
	}
	return s
}

// params redacts an encoded "k=v&k2=v2" parameter list whose components
// are decoded with unescape. A value that is sensitive (by its key or a
// pattern match) is masked on its own. A key with a pattern match, or a
// component that matches only as a whole, such as a token split at a
// padding '=', is masked as a whole. It fails closed: a component that
// cannot be decoded is masked.
func (r *Redactor) params(raw string, unescape func(string) (string, error)) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	changed := false
	for i, part := range parts {
		key, value, eq := strings.Cut(part, "=")
		k, kerr := unescape(key)
		v, verr := unescape(value)
		if kerr != nil {
			// The key cannot be checked: mask the whole parameter.
			parts[i] = r.mask(part)
			changed = true
			continue
		}
		// Every candidate is checked, and the union of what they cover
		// is masked: the key, the value, and the parameter as a whole,
		// "k=v" or "k=" for an empty value, which a rule may match alone
		// (such as one that needs the '=' after a key) or overlapping a
		// match of the key or the value. A value that cannot be decoded
		// is masked, and checked as a whole in its encoded form.
		if verr != nil {
			v = value
		}
		keyHit := r.matched(k)
		valHit := verr != nil || value != "" && (r.SensitiveKey(k) || r.matched(v))
		wholeHit := false
		if eq {
			inKey, inValue := r.touched(k, "=", v)
			keyHit = keyHit || inKey
			wholeHit = inKey || inValue
		}
		switch {
		case keyHit && eq:
			parts[i] = r.mask(k + "=" + v)
		case keyHit:
			parts[i] = r.mask(k)
		case valHit && verr != nil:
			parts[i] = key + "=" + r.mask(value) // mask the encoded text
		case valHit:
			parts[i] = key + "=" + r.mask(v)
		case wholeHit:
			// Only the whole matches, within the value: mask the whole,
			// as a '=' may be part of a token ("Bearer abcdefgh==").
			parts[i] = r.mask(k + "=" + v)
		default:
			continue
		}
		changed = true
	}
	if !changed {
		return raw
	}
	return strings.Join(parts, "&")
}

// touched reports which of a and b the rules mask in a+sep+b, the two
// parts as a whole, from the byte ranges they mask in that text (see
// [Redactor.coverage]), never from the rendered result, which may look
// like the input when the input holds mask text. A part is touched if a
// masked range intersects it or sep: a match that reaches into sep counts
// for both. If the whole is masked as one, both are.
func (r *Redactor) touched(a, sep, b string) (inA, inB bool) {
	covered, _, all := r.coverage(a + sep + b)
	if all {
		return true, true
	}
	aEnd, bStart := len(a)+len(sep), len(a)
	for _, c := range covered {
		inA = inA || c[0] < aEnd
		inB = inB || c[1] > bStart
	}
	return inA, inB
}
