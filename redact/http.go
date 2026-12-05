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
// It replaces the userinfo password, the username if it contains a pattern
// match, and the value of every query or fragment parameter whose key is
// sensitive or whose value contains a pattern match. A parameter value is
// replaced as a whole. The path is kept as it is. URL returns "" if u is nil.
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
			c.User = url.UserPassword(name, r.mask(pw))
		} else {
			c.User = url.User(name)
		}
	}
	c.RawQuery = r.params(c.RawQuery)
	fragment := c.EscapedFragment()
	c.Fragment, c.RawFragment = "", ""
	s := c.String()
	if fragment != "" {
		s += "#" + r.params(fragment)
	}
	return s
}

// params redacts an encoded "k=v&k2=v2" parameter list.
func (r *Redactor) params(raw string) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	changed := false
	for i, part := range parts {
		key, value, hasValue := strings.Cut(part, "=")
		if !hasValue {
			if v := unescape(part); r.String(v) != v {
				parts[i] = r.mask(v)
				changed = true
			}
			continue
		}
		if value == "" {
			continue
		}
		v := unescape(value)
		if r.SensitiveKey(unescape(key)) || r.String(v) != v {
			parts[i] = key + "=" + r.mask(v)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return strings.Join(parts, "&")
}

// unescape decodes a query component, or returns it unchanged if it is not
// validly encoded.
func unescape(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	return s
}
