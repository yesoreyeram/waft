package redact

import (
	"maps"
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
// name one more, charged before it is read. Names are taken in sorted
// order, so which values the budget reaches does not depend on map
// iteration order. A value the budget does not reach, or every value of a
// name it cannot afford to check, is replaced with the plain [Mask]
// without being read, hashed or copied. The result always has the same
// names, and the same number of values for each, as h; its slices are a
// copy, one entry per entry of h.
func (r *Redactor) Header(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	b := budget{left: maxVisits}
	out := make(http.Header, len(h))
	for _, name := range slices.Sorted(maps.Keys(h)) {
		values := h[name]
		checked := b.takeN(textCost(len(name)))
		sensitive := checked && r.SensitiveKey(name)
		redacted := make([]string, len(values))
		for i, v := range values {
			switch {
			case !checked || !b.take() || !b.takeN(textCost(len(v))):
				redacted[i] = Mask
			case sensitive:
				redacted[i] = r.mask(v)
			default:
				redacted[i] = r.String(v)
			}
		}
		out[name] = redacted
	}
	return out
}

// URL returns u as a string with secrets removed; u itself is not changed.
// It replaces the userinfo password (if the Redactor has [ClassSecret]
// rules, or if the password contains a pattern match), the username if it
// contains a pattern match (both, if "username:password" as a whole does),
// and the value of every query or fragment parameter whose key is
// sensitive or whose value contains a pattern match. A parameter value is
// replaced as a whole. A parameter whose decoded key, or whose decoded
// "key=value" text as a whole, contains a pattern match is replaced
// entirely: a '=' may be part of a token, such as base64 padding in
// "#Bearer%20abcdefgh==". That includes a parameter with an empty value,
// checked as "key=", so a rule that needs the '=' after a key matches it
// in a URL as in [Redactor.String]. A parameter whose key or value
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
		if r.String(name) != name {
			name = r.mask(name)
		}
		if pw, ok := c.User.Password(); ok {
			pwHit := r.String(pw) != pw
			// A rule may match only the user name and password as a
			// whole, "name:password": then both are masked.
			if whole := orig + ":" + pw; name == orig && !pwHit && r.String(whole) != whole {
				name = r.mask(orig)
				pwHit = true
			}
			if r.maskPasswords || pwHit {
				pw = r.mask(pw)
			}
			c.User = url.UserPassword(name, pw)
		} else {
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
		// The decoded parameter as a whole: "k=v", "k=" for an empty
		// value, or "k" with no '='. A rule may match only that, such as
		// one that needs the '=' after a key.
		whole := k
		if eq {
			whole = k + "=" + v
		}
		switch {
		case kerr != nil:
			// The key cannot be checked: mask the whole parameter.
			parts[i] = r.mask(part)
		case r.String(k) != k:
			parts[i] = r.mask(k)
		case verr != nil:
			parts[i] = key + "=" + r.mask(value) // mask the encoded text
		case value != "" && (r.SensitiveKey(k) || r.String(v) != v):
			parts[i] = key + "=" + r.mask(v)
		case whole != k && r.String(whole) != whole:
			parts[i] = r.mask(whole)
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
