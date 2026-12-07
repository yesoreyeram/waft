package netguard

import (
	"net/netip"
	"strconv"
	"strings"
)

// Limits on input sizes, so every parser does bounded work.
const (
	maxHostLen  = 253 // longest DNS name, without the trailing dot
	maxLabelLen = 63
	// maxAuthorityLen bounds a host[:port] authority or dial address: the
	// longest host parseHost accepts (a name with a trailing dot, or a
	// bracketed address), a colon and a five-digit port. Every entry
	// point compares against it before scanning its input.
	maxAuthorityLen = maxHostLen + 3 + 1 + 5
	// MaxRuleLen is the maximum length of an allow rule in bytes.
	MaxRuleLen = 300
	// MaxRules is the maximum number of allow rules in a [Policy].
	MaxRules = 1024
	// MaxAllowedPrefixes is the maximum number of prefixes in
	// [Policy.AllowedPrefixes].
	MaxAllowedPrefixes = 256
	// MaxProxyLen is the maximum length of [Policy.Proxy] in bytes,
	// credentials included.
	MaxProxyLen = 2048
	// MaxRequestTargetLen is the maximum length in bytes of the request
	// target net/http writes for a URL through a proxy:
	// scheme://host followed by the escaped path and query. Longer URLs
	// are refused with [CodeURLInvalid].
	MaxRequestTargetLen = 64 << 10
)

// host is a validated, normalized host: either a DNS name (lowercase ASCII,
// no trailing dot) or an IP address without a zone.
type host struct {
	name string     // set for DNS names
	addr netip.Addr // valid for IP literals
}

func (h host) String() string {
	if h.addr.IsValid() {
		return h.addr.WithZone("").String() // parseHost rejects zones; never echo one
	}
	return h.name
}

// parseHost validates and normalizes a host as it appears in a URL
// authority: a DNS name, a dotted-decimal IPv4 address or, when bracketed
// is true, an IPv6 address in brackets. With bracketed false, an
// unbracketed IPv6 address is accepted instead (the form net.SplitHostPort
// returns). The returned reason never echoes the input.
func parseHost(s string, bracketed bool) (host, string) {
	if s == "" {
		return host{}, "empty host"
	}
	if len(s) > maxHostLen+3 { // room for brackets or a trailing dot
		return host{}, "host too long"
	}
	if strings.HasPrefix(s, "[") {
		if !bracketed || !strings.HasSuffix(s, "]") {
			return host{}, "malformed IPv6 literal"
		}
		return parseIPv6(s[1 : len(s)-1])
	}
	if strings.Contains(s, ":") {
		if bracketed {
			return host{}, "IPv6 literal must be in brackets"
		}
		return parseIPv6(s)
	}
	if a, err := netip.ParseAddr(s); err == nil {
		// Only canonical dotted-decimal IPv4 reaches here: no colons.
		return host{addr: a}, ""
	}
	name := strings.TrimSuffix(s, ".")
	if name == "" || len(name) > maxHostLen {
		return host{}, "invalid host name length"
	}
	var b strings.Builder
	b.Grow(len(name))
	labelLen := 0
	labelStart := 0
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-':
			if labelLen == 0 || i+1 == len(name) || name[i+1] == '.' {
				return host{}, "host label starts or ends with a hyphen"
			}
		case c == '.':
			if labelLen == 0 {
				return host{}, "empty host label"
			}
			labelLen = 0
			labelStart = i + 1
			b.WriteByte(c)
			continue
		case c >= 0x80:
			return host{}, "non-ASCII host; use the punycode (xn--) form"
		default:
			return host{}, "invalid character in host"
		}
		labelLen++
		if labelLen > maxLabelLen {
			return host{}, "host label longer than 63 bytes"
		}
		b.WriteByte(c)
	}
	if labelLen == 0 {
		return host{}, "empty host label"
	}
	// The last label of a DNS name starts with a letter (no top-level
	// domain starts with a digit). Anything else, such as "127.1",
	// "2130706433", "0x7f.1" or "1.2.3.4." is an alternate IP notation
	// that some resolvers accept; refuse it rather than guess.
	if c := name[labelStart]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
		return host{}, "numeric host that is not a canonical IP address"
	}
	return host{name: b.String()}, ""
}

func parseIPv6(s string) (host, string) {
	if strings.Contains(s, "%") {
		return host{}, "IPv6 zone identifiers are not allowed"
	}
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is6() {
		return host{}, "malformed IPv6 literal"
	}
	return host{addr: a}, ""
}

// parsePort parses a decimal port in 1..65535. Leading zeros are accepted
// because net/http and the resolver accept them too ("0080" is 80).
func parsePort(s string) (uint16, bool) {
	if s == "" || len(s) > 5 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, false
	}
	return uint16(n), true
}

// defaultPort returns the port used for scheme when the URL has none.
func defaultPort(scheme string) uint16 {
	if scheme == "https" {
		return 443
	}
	return 80
}

// splitHostPort splits an authority (host[:port]) where an IPv6 host is in
// brackets. port is "" when absent or empty ("host:").
func splitHostPort(authority string) (h, port string, ok bool) {
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end < 0 {
			return "", "", false
		}
		h, rest := authority[:end+1], authority[end+1:]
		if rest == "" {
			return h, "", true
		}
		if rest[0] != ':' {
			return "", "", false
		}
		return h, rest[1:], true
	}
	i := strings.LastIndexByte(authority, ':')
	if i < 0 {
		return authority, "", true
	}
	return authority[:i], authority[i+1:], true
}

// rule is one parsed allow rule.
type rule struct {
	scheme string
	// For a wildcard rule, name is the suffix after "*." and matches
	// one or more labels in front of it, never the suffix itself.
	host     host
	wildcard bool
	port     uint16
}

// parseRule parses an allow rule of the form scheme://host[:port], where
// scheme is http or https, host is a DNS name, a "*." wildcard over a DNS
// name of at least two labels, an IPv4 address or a bracketed IPv6
// address, and port defaults to the scheme's default. A single trailing
// "/" is allowed. The returned reason never echoes the input.
func parseRule(s string) (rule, string) {
	if len(s) > MaxRuleLen {
		return rule{}, "longer than MaxRuleLen"
	}
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return rule{}, `want "scheme://host[:port]"`
	}
	scheme = strings.ToLower(scheme)
	if scheme != "http" && scheme != "https" {
		return rule{}, "scheme must be http or https"
	}
	rest = strings.TrimSuffix(rest, "/")
	if strings.ContainsAny(rest, "/?#@%\\") {
		return rule{}, "only scheme, host and port are allowed"
	}
	h, p, ok := splitHostPort(rest)
	if !ok {
		return rule{}, "malformed host"
	}
	r := rule{scheme: scheme, port: defaultPort(scheme)}
	if p != "" || strings.HasSuffix(rest, ":") {
		port, ok := parsePort(p)
		if !ok {
			return rule{}, "invalid port"
		}
		r.port = port
	}
	if after, found := strings.CutPrefix(h, "*."); found {
		r.wildcard = true
		h = after
	}
	if strings.Contains(h, "*") {
		return rule{}, `a wildcard is only allowed as a leading "*."`
	}
	parsed, reason := parseHost(h, true)
	if reason != "" {
		return rule{}, reason
	}
	if parsed.addr.IsValid() && parsed.addr.Is4In6() {
		return rule{}, "IPv4-mapped IPv6 address; use the IPv4 form"
	}
	if r.wildcard {
		if parsed.addr.IsValid() {
			return rule{}, "a wildcard needs a DNS name"
		}
		if !strings.Contains(parsed.name, ".") {
			return rule{}, "a wildcard needs a name of at least two labels"
		}
	}
	r.host = parsed
	return r, ""
}

// matchesHost reports whether the rule's host matches h.
func (r rule) matchesHost(h host) bool {
	if r.host.addr.IsValid() || h.addr.IsValid() {
		return r.host.addr.IsValid() && h.addr == r.host.addr
	}
	if !r.wildcard {
		return h.name == r.host.name
	}
	suffix := r.host.name
	return len(h.name) > len(suffix)+1 &&
		strings.HasSuffix(h.name, suffix) &&
		h.name[len(h.name)-len(suffix)-1] == '.'
}
