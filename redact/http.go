package redact

import (
	"net/http"
	"net/url"
	"strings"
)

// Header returns a redacted copy of h; h itself is not changed. Values of
// headers whose name is a sensitive key are replaced as a whole; other
// values are redacted with [Redactor.String]. Header returns nil if h is nil.
func (r *Redactor) Header(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for name, values := range h {
		sensitive := r.SensitiveKey(name)
		redacted := make([]string, len(values))
		for i, v := range values {
			if sensitive {
				redacted[i] = r.mask(v)
			} else {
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
// contains a pattern match, and the value of every query or fragment
// parameter whose key is sensitive or whose value contains a pattern match.
// A parameter value is replaced as a whole. A parameter whose decoded key,
// or whose decoded "key=value" text as a whole, contains a pattern match is
// replaced entirely: a '=' may be part of a token, such as base64 padding
// in "#Bearer%20abcdefgh==". A parameter whose key or value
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
		name := c.User.Username()
		if r.String(name) != name {
			name = r.mask(name)
		}
		if pw, ok := c.User.Password(); ok {
			if r.maskPasswords || r.String(pw) != pw {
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
		key, value, _ := strings.Cut(part, "=")
		k, kerr := unescape(key)
		v, verr := unescape(value)
		switch {
		case kerr != nil:
			// The key cannot be checked: mask the whole parameter.
			parts[i] = r.mask(part)
		case r.String(k) != k:
			parts[i] = r.mask(k)
		case value == "":
			continue
		case verr != nil:
			parts[i] = key + "=" + r.mask(value) // mask the encoded text
		case r.SensitiveKey(k) || r.String(v) != v:
			parts[i] = key + "=" + r.mask(v)
		case r.String(k+"="+v) != k+"="+v:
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
