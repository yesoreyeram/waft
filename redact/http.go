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
	slices.SortFunc(names, func(a, b string) int {
		meter(1 + min(len(a), len(b)))
		return strings.Compare(a, b)
	})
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
// URL redacts what the text of u means, not its fields as they are set:
// it parses u's own String again first. A URL built by hand can hold, in
// Opaque, Host or Path, text that String writes where a parser, or a
// reader, finds a userinfo or a query: {Scheme: "https", Opaque:
// "//u:pw@host/"} is written "https://u:pw@host/". Parsed again, that
// userinfo and that query are redacted as any other. If the text does not
// parse, the result is [Mask]. A URL whose opaque part (after "scheme:",
// with no "//") holds an '@', which may be a userinfo that no parser
// would split off, such as "https:u:pw@host", is written as its scheme
// and the mask, "https:[redacted]".
//
// Query parameters are decoded as in a query string, where '+' means a
// space; fragment parameters are decoded as in a path, where '+' is kept.
//
// The mask in the userinfo is percent-encoded, as URL syntax requires.
//
// The result is a fixed point: URL of the result, parsed, gives it again.
// A mask put in place of a part can make a new match, of the mask with
// its neighbour: with the rules "open" and `q=\[redacted\]`, masking the
// value of "q=x-open-y" gives "q=[redacted]", which the second rule
// matches whole. So each part redacted (the userinfo, and each query and
// fragment parameter) is checked again as it is emitted, with the same
// rules. If that would mask more, more is masked, from the original text
// so that hashes still correlate: in the userinfo, the user name or the
// password that the check would mask; in a parameter, the parameter as a
// whole. The masked form is then checked once more, and if it were still
// not a fixed point, which no rule set is known to cause, URL returns
// [Mask] for the whole URL rather than a result that would change. Each
// part is checked at most three times, so the work stays linear in the
// length of the URL. The path is never changed, so it needs no check.
func (r *Redactor) URL(u *url.URL) string {
	if u == nil {
		return ""
	}
	p, ok := canonicalURL(u)
	switch {
	case !ok:
		return Mask
	case strings.Contains(p.Opaque, "@"):
		return p.Scheme + ":" + Mask
	}
	c := *p
	if c.User != nil {
		pw, hasPw := c.User.Password()
		name, pw, ok := r.userinfo(c.User.Username(), pw, hasPw)
		switch {
		case !ok:
			return Mask
		case hasPw:
			c.User = url.UserPassword(name, pw)
		default:
			c.User = url.User(name)
		}
	}
	query, ok := r.params(c.RawQuery, url.QueryUnescape)
	if !ok {
		return Mask
	}
	c.RawQuery = query
	fragment := c.EscapedFragment()
	c.Fragment, c.RawFragment = "", ""
	s := c.String()
	if fragment != "" {
		fragment, ok = r.params(fragment, url.PathUnescape)
		if !ok {
			return Mask
		}
		s += "#" + fragment
	}
	return s
}

// canonicalURL returns the URL that the text of u stands for: u's String,
// parsed again, so that text set by hand in Opaque, Host or Path is read
// as what it is written as. It reports false if the text does not parse.
func canonicalURL(u *url.URL) (*url.URL, bool) {
	p, err := url.Parse(u.String())
	return p, err == nil
}

// userinfo returns the redacted user name and password (if hasPw), and
// false if they do not reach a fixed point (see [Redactor.URL]). A part
// is masked if [Redactor.userHits] finds it sensitive in the original, or
// in the pair as emitted after masking; a masked part is always the mask
// of its original text. Each round masks at least one more of the two
// parts, so two rounds are enough; the third confirms.
func (r *Redactor) userinfo(name, pw string, hasPw bool) (string, string, bool) {
	maskName, maskPw := r.userHits(name, pw, hasPw)
	for range 3 {
		n, p := name, pw
		if maskName {
			n = r.mask(name)
		}
		if maskPw {
			p = r.mask(pw)
		}
		// A hit on a part already masked changes nothing: the mask of a
		// mask is itself.
		inName, inPw := r.userHits(n, p, hasPw)
		if (!inName || maskName) && (!inPw || maskPw) {
			return n, p, true
		}
		maskName, maskPw = maskName || inName, maskPw || inPw
	}
	return "", "", false
}

// userHits reports which of the user name and the password URL masks:
// a part with a pattern match, a part that a match of "name:password"
// reaches into (see [Redactor.touched]), and the password if the
// Redactor masks every password. Every candidate is checked, and the union
// of what they cover is masked.
func (r *Redactor) userHits(name, pw string, hasPw bool) (inName, inPw bool) {
	inName = r.matched(name)
	if !hasPw {
		return inName, false
	}
	pairName, pairPw := r.touched(name, ":", pw)
	return inName || pairName, r.maskPasswords || pairPw || r.matched(pw)
}

// params redacts an encoded "k=v&k2=v2" parameter list whose components
// are decoded with unescape, one parameter at a time (see
// [Redactor.param]). It reports false if some parameter has no fixed
// point.
func (r *Redactor) params(raw string, unescape func(string) (string, error)) (string, bool) {
	if raw == "" {
		return raw, true
	}
	parts := strings.Split(raw, "&")
	changed := false
	for i, part := range parts {
		out, ok := r.param(part, unescape)
		if !ok {
			return "", false
		}
		if out != part {
			parts[i], changed = out, true
		}
	}
	if !changed {
		return raw, true
	}
	return strings.Join(parts, "&"), true
}

// param redacts one encoded parameter (see [Redactor.paramOnce]), then
// checks what it emits again: a mask in place of the value can make a new
// match with the key. If redacting the result would change it, the
// parameter is masked whole, from its original text; if even that would
// change, which no rule set is known to cause, param reports false. A
// mask holds no '&', '=' or '#', so the emitted text is read back as the
// same one parameter.
func (r *Redactor) param(part string, unescape func(string) (string, error)) (string, bool) {
	out, whole := r.paramOnce(part, unescape)
	if out == part {
		return part, true // nothing masked: stable as it is
	}
	if again, _ := r.paramOnce(out, unescape); again == out {
		return out, true
	}
	if again, _ := r.paramOnce(whole, unescape); again == whole {
		return whole, true
	}
	return "", false
}

// paramOnce redacts one encoded parameter whose components are decoded
// with unescape, and returns the parameter masked whole as well. A value
// that is sensitive (by its key or a pattern match) is masked on its own.
// A key with a pattern match, or a component that matches only as a
// whole, such as a token split at a padding '=', is masked as a whole. It
// fails closed: a component that cannot be decoded is masked.
func (r *Redactor) paramOnce(part string, unescape func(string) (string, error)) (out, whole string) {
	key, value, eq := strings.Cut(part, "=")
	k, kerr := unescape(key)
	v, verr := unescape(value)
	if kerr != nil {
		// The key cannot be checked: mask the whole parameter.
		m := r.mask(part)
		return m, m
	}
	// Every candidate is checked, and the union of what they cover is
	// masked: the key, the value, and the parameter as a whole, "k=v" or
	// "k=" for an empty value, which a rule may match alone (such as one
	// that needs the '=' after a key) or overlapping a match of the key
	// or the value. A value that cannot be decoded is masked, and checked
	// as a whole in its encoded form.
	if verr != nil {
		v = value
	}
	if !eq {
		whole = r.mask(k)
	} else {
		whole = r.mask(k + "=" + v)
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
	case keyHit:
		return whole, whole
	case valHit && verr != nil:
		return key + "=" + r.mask(value), whole // mask the encoded text
	case valHit:
		return key + "=" + r.mask(v), whole
	case wholeHit:
		// Only the whole matches, within the value: mask the whole, as a
		// '=' may be part of a token ("Bearer abcdefgh==").
		return whole, whole
	}
	return part, whole
}

// touched reports which of a and b the rules mask in a+sep+b, the two
// parts as a whole, from the byte ranges they mask in that text (see
// [Redactor.coverage]), never from the rendered result, which may look
// like the input when the input holds mask text. A part is touched if a
// masked range intersects it or sep: a match that reaches into sep counts
// for both. If the whole is masked as one, both are.
func (r *Redactor) touched(a, sep, b string) (inA, inB bool) {
	covered, _, all := r.coverage(a+sep+b, false)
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
