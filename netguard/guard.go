package netguard

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/netip"
	"net/url"
	"time"
)

// Redirect limits.
const (
	// DefaultMaxRedirects is the number of redirects followed when
	// [Policy.MaxRedirects] is 0.
	DefaultMaxRedirects = 10
	// MaxRedirectsLimit is the largest accepted [Policy.MaxRedirects].
	MaxRedirectsLimit = 100
	// NoRedirects, as [Policy.MaxRedirects], refuses every redirect.
	NoRedirects = -1
)

// DefaultDialTimeout is the dial timeout used when [Policy.DialTimeout] is
// 0.
const DefaultDialTimeout = 30 * time.Second

// Policy describes what outbound connections are allowed. The zero value
// denies everything. Pass it to [New], which validates it and returns an
// immutable [Guard]; changing a Policy after New has no effect on the
// Guard.
type Policy struct {
	// Allow lists the allowed destinations, each "scheme://host[:port]":
	//
	//   - scheme is http or https;
	//   - host is a DNS name ("api.example.com"), a wildcard
	//     ("*.example.com", which matches one or more labels in front of
	//     example.com but not example.com itself, and needs at least two
	//     labels after "*."), an IPv4 address ("10.1.2.3") or a bracketed
	//     IPv6 address ("[2001:db8::1]");
	//   - port defaults to 80 for http and 443 for https.
	//
	// Matching ignores case and a trailing dot. A rule has no path, query,
	// fragment or user information; a single trailing "/" is accepted.
	// At most [MaxRules] rules of at most [MaxRuleLen] bytes.
	//
	// An allowed host does not make its addresses allowed: the address
	// each connection goes to is still checked (see [Guard.CheckAddr]).
	Allow []string

	// AllowedPrefixes lifts the address block for addresses these ranges
	// contain, for example "10.20.0.0/16" for an on-premises service.
	// Prefixes must be in canonical form (no host bits set) and not /0.
	// At most [MaxAllowedPrefixes].
	//
	// Some blocks cannot be lifted by any prefix: the cloud metadata,
	// credentials and platform endpoints listed in [Guard.CheckAddr], 0.0.0.0/8 and ::,
	// also when embedded in an IPv6 address. An IPv4 prefix also covers
	// the IPv4-mapped form (::ffff:a.b.c.d) of its addresses, but not
	// other IPv6 forms: a NAT64 or 6to4 address whose embedded IPv4
	// address is blocked is allowed only by a prefix that contains the
	// IPv6 address itself.
	AllowedPrefixes []netip.Prefix

	// MaxRedirects is the maximum number of redirects
	// [Guard.CheckRedirect] follows: 0 means [DefaultMaxRedirects],
	// [NoRedirects] refuses every redirect, and the maximum is
	// [MaxRedirectsLimit].
	MaxRedirects int

	// AllowHTTPSDowngrade lets a redirect chain that has used https
	// continue over plain http. It is false by default.
	AllowHTTPSDowngrade bool

	// Proxy is an optional HTTP proxy URL, "http://host:port" or
	// "https://host:port", optionally with user information for proxy
	// authentication. The proxy must itself match an Allow rule, and its
	// addresses are checked like any other. Environment variables such as
	// HTTPS_PROXY are never read. At most [MaxProxyLen] bytes.
	//
	// Through a proxy, the target URL is still checked against Allow, but
	// the proxy resolves and connects to the target, so the address checks
	// apply to the proxy's address, not the target's. Only IP-literal
	// targets are address-checked by this package; the proxy must enforce
	// its own egress rules. Because of that, a Proxy also needs
	// TrustProxyEgress.
	Proxy string

	// TrustProxyEgress acknowledges that, through Proxy, the proxy and
	// not this package resolves target host names and connects to their
	// addresses: an allowed host name whose DNS points at a blocked
	// address (loopback, private, cloud metadata) is reachable unless the
	// proxy refuses it. [New] refuses a Proxy without TrustProxyEgress
	// with [CodePolicyInvalid], so a proxy never silently weakens the
	// address checks. It has no effect without Proxy.
	TrustProxyEgress bool

	// DialTimeout bounds each connection attempt; 0 means
	// [DefaultDialTimeout]. The request context still applies.
	DialTimeout time.Duration

	// TLS is the TLS policy applied by [Guard.Transport].
	TLS TLSPolicy
}

// TLSPolicy is the TLS part of a [Policy].
type TLSPolicy struct {
	// MinVersion is the minimum TLS version, tls.VersionTLS12 or
	// tls.VersionTLS13. 0 means tls.VersionTLS12.
	MinVersion uint16
	// RootCAs, if set, replaces the system roots for verifying servers.
	// [New] clones it, so later changes to the pool have no effect.
	RootCAs *x509.CertPool
}

// Option changes how [New] builds a [Guard]. Options are for settings that
// must not come from configuration files.
type Option func(*options)

type options struct {
	insecureSkipVerify bool
}

// InsecureSkipVerifyForTesting makes transports from [Guard.Transport]
// skip TLS certificate verification. It exists only for tests against
// servers with throwaway certificates; never use it in production. Prefer
// [TLSPolicy.RootCAs] with the test server's certificate.
func InsecureSkipVerifyForTesting() Option {
	return func(o *options) { o.insecureSkipVerify = true }
}

// Guard enforces a [Policy]. It is immutable and safe for concurrent use.
type Guard struct {
	rules           []rule
	allowedPrefixes []netip.Prefix
	proxy           *url.URL // nil when no proxy is configured
	maxRedirects    int      // NoRedirects or 1..MaxRedirectsLimit
	allowDowngrade  bool
	dialer          *net.Dialer
	minTLS          uint16
	rootCAs         *x509.CertPool
	insecureTesting bool
}

// New validates p and returns a [Guard] that enforces it. Errors have code
// [CodePolicyInvalid] and never echo rule text or the proxy URL, which may
// hold credentials.
func New(p Policy, opts ...Option) (*Guard, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	g := &Guard{allowDowngrade: p.AllowHTTPSDowngrade, insecureTesting: o.insecureSkipVerify}

	if len(p.AllowedPrefixes) > MaxAllowedPrefixes {
		return nil, errorf(CodePolicyInvalid, "more than %d allowed prefixes", MaxAllowedPrefixes)
	}
	for i, pfx := range p.AllowedPrefixes {
		switch {
		case !pfx.IsValid():
			return nil, errorf(CodePolicyInvalid, "allowed prefix %d: invalid", i)
		case pfx.Addr().Is4In6():
			return nil, errorf(CodePolicyInvalid, "allowed prefix %d: IPv4-mapped; use the IPv4 form", i)
		case pfx != pfx.Masked():
			return nil, errorf(CodePolicyInvalid, "allowed prefix %d: host bits set; use %s", i, pfx.Masked())
		case pfx.Bits() == 0:
			return nil, errorf(CodePolicyInvalid, "allowed prefix %d: /0 would allow every address", i)
		}
		g.allowedPrefixes = append(g.allowedPrefixes, pfx)
	}

	if len(p.Allow) > MaxRules {
		return nil, errorf(CodePolicyInvalid, "more than %d allow rules", MaxRules)
	}
	for i, s := range p.Allow {
		r, reason := parseRule(s)
		if reason != "" {
			return nil, errorf(CodePolicyInvalid, "allow rule %d: %s", i, reason)
		}
		if r.host.addr.IsValid() {
			if reason := g.classify(r.host.addr); reason != "" {
				if fixedReason(r.host.addr) != "" {
					return nil, errorf(CodePolicyInvalid,
						"allow rule %d: address is always blocked (%s); no policy can allow it", i, reason)
				}
				return nil, errorf(CodePolicyInvalid,
					"allow rule %d: address is blocked (%s); add it to AllowedPrefixes if it must be reachable", i, reason)
			}
		}
		g.rules = append(g.rules, r)
	}

	switch {
	case p.MaxRedirects == 0:
		g.maxRedirects = DefaultMaxRedirects
	case p.MaxRedirects == NoRedirects || (p.MaxRedirects > 0 && p.MaxRedirects <= MaxRedirectsLimit):
		g.maxRedirects = p.MaxRedirects
	default:
		return nil, errorf(CodePolicyInvalid, "MaxRedirects must be %d (none), 0 (default) or 1 to %d", NoRedirects, MaxRedirectsLimit)
	}

	timeout := p.DialTimeout
	switch {
	case timeout == 0:
		timeout = DefaultDialTimeout
	case timeout < 0:
		return nil, errorf(CodePolicyInvalid, "DialTimeout is negative")
	}
	g.dialer = &net.Dialer{
		Timeout:        timeout,
		KeepAlive:      30 * time.Second,
		ControlContext: g.control,
	}

	switch p.TLS.MinVersion {
	case 0:
		g.minTLS = tls.VersionTLS12
	case tls.VersionTLS12, tls.VersionTLS13:
		g.minTLS = p.TLS.MinVersion
	default:
		return nil, errorf(CodePolicyInvalid, "TLS.MinVersion must be tls.VersionTLS12 or tls.VersionTLS13")
	}
	if p.TLS.RootCAs != nil {
		g.rootCAs = p.TLS.RootCAs.Clone()
	}

	if p.Proxy != "" {
		proxy, err := g.parseProxy(p.Proxy)
		if err != nil {
			return nil, err
		}
		if !p.TrustProxyEgress {
			// The proxy resolves target names, so the dial-time address
			// checks cannot apply to them: require an explicit opt-in.
			return nil, newError(CodePolicyInvalid, "proxy: TrustProxyEgress must be set, because the proxy resolves target host names and this package cannot check their addresses")
		}
		g.proxy = proxy
	}
	return g, nil
}

// parseProxy validates the proxy URL. Errors never echo it.
func (g *Guard) parseProxy(s string) (*url.URL, error) {
	invalid := func(reason string) error {
		return errorf(CodePolicyInvalid, "proxy: %s", reason)
	}
	if len(s) > MaxProxyLen {
		return nil, invalid("longer than MaxProxyLen")
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, invalid("not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, invalid("scheme must be http or https")
	}
	if u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, invalid("only scheme, user information, host and port are allowed")
	}
	// The proxy must pass the policy like any destination. Check a copy
	// without user information, which CheckURL would refuse.
	bare := *u
	bare.User = nil
	if err := g.CheckURL(&bare); err != nil {
		return nil, newError(CodePolicyInvalid, "proxy: not allowed by the policy").WithCause(err)
	}
	return u, nil
}

// CheckURL reports whether a request to u is allowed by the allow list. It
// returns nil or a classified error ([CodeURLInvalid],
// [CodeSchemeDenied], [CodeUserinfoDenied], [CodeHostDenied],
// [CodePortDenied], or [CodeAddressBlocked] for IP-literal hosts).
//
// CheckURL also refuses opaque URLs, paths that do not start with "/",
// which could change the authority a proxy reads from the request target,
// and URLs whose request target is longer than [MaxRequestTargetLen]. The
// length is bounded before anything is serialized.
//
// CheckURL does not resolve host names: for DNS names, the addresses are
// checked when connecting (see [Guard.DialContext]). Error details name
// the scheme, host and port only, never user information, path, query or
// fragment.
func (g *Guard) CheckURL(u *url.URL) error {
	return g.checkURL(u, true)
}

// checkURL is [Guard.CheckURL]. With serialize false it skips the final
// re-parse of the serialized request target (see checkRequestTarget), the
// only step whose cost grows with the path and query; every other check,
// including the size bound, still runs. Each request is serialized and
// re-parsed once, by the round tripper.
func (g *Guard) checkURL(u *url.URL, serialize bool) error {
	if u == nil {
		return newError(CodeURLInvalid, "nil URL")
	}
	scheme, err := checkScheme(u.Scheme)
	if err != nil {
		return err
	}
	if u.Opaque != "" {
		return newError(CodeURLInvalid, "opaque URL")
	}
	if u.User != nil {
		return newError(CodeUserinfoDenied, "URL has user information")
	}
	if len(u.Host) > maxAuthorityLen {
		return newError(CodeURLInvalid, "authority too long")
	}
	h, p, ok := splitHostPort(u.Host)
	if !ok {
		return newError(CodeURLInvalid, "malformed host")
	}
	parsed, reason := parseHost(h, true)
	if reason != "" {
		return newError(CodeURLInvalid, reason)
	}
	port := defaultPort(scheme)
	if p != "" {
		if port, ok = parsePort(p); !ok {
			return newError(CodeURLInvalid, "invalid port")
		}
	}
	if err := checkTargetShape(u, scheme); err != nil {
		return err
	}
	if err := g.checkDestination(scheme, parsed, port); err != nil {
		return err
	}
	if serialize {
		return checkRequestTarget(u, scheme)
	}
	return nil
}

// checkTargetShape runs the request-target checks that need no
// allocation: the path must be empty or start with "/", in both Path and
// RawPath, and a lower bound of the serialized target's length must not
// exceed [MaxRequestTargetLen]. Escaping never shortens a path, and
// RawPath is used only when it decodes to Path, so the escaped path is at
// least len(Path) bytes. RawPath is bounded on its own because net/http
// scans it to decide whether to use it.
func checkTargetShape(u *url.URL, scheme string) error {
	if (u.Path != "" && u.Path[0] != '/') || (u.RawPath != "" && u.RawPath[0] != '/') {
		return newError(CodeURLInvalid, "path must be empty or start with /")
	}
	if len(u.Path) > MaxRequestTargetLen || len(u.RawPath) > MaxRequestTargetLen ||
		len(u.RawQuery) > MaxRequestTargetLen ||
		targetLen(scheme, u.Host, len(u.Path), u) > MaxRequestTargetLen {
		return newError(CodeURLInvalid, "request target longer than MaxRequestTargetLen")
	}
	return nil
}

// targetLen returns the length of scheme://host + RequestURI for an
// escaped path of pathLen bytes.
func targetLen(scheme, host string, pathLen int, u *url.URL) int {
	n := len(scheme) + len("://") + len(host) + max(pathLen, 1)
	if u.ForceQuery || u.RawQuery != "" {
		n += 1 + len(u.RawQuery)
	}
	return n
}

// checkRequestTarget makes sure the request target net/http writes for u
// cannot name another authority and is at most [MaxRequestTargetLen]
// bytes. Through a proxy, net/http writes scheme + "://" + host +
// u.RequestURI(); a path such as "@169.254.169.254/" would turn that into
// a URL whose host is the metadata address. The absolute form, re-parsed,
// must have the same scheme and host and no user information. The same
// form is checked for direct requests, whose origin-form target is its
// suffix. Callers run checkTargetShape first, which bounds the work here.
func checkRequestTarget(u *url.URL, scheme string) error {
	ep := u.EscapedPath() // at most 3*len(Path) bytes, already bounded
	if ep != "" && ep[0] != '/' {
		return newError(CodeURLInvalid, "path must be empty or start with /")
	}
	if targetLen(scheme, u.Host, len(ep), u) > MaxRequestTargetLen {
		return newError(CodeURLInvalid, "request target longer than MaxRequestTargetLen")
	}
	// The same string u.RequestURI() returns, without escaping twice.
	ruri := ep
	if ruri == "" {
		ruri = "/"
	}
	if u.ForceQuery || u.RawQuery != "" {
		ruri += "?" + u.RawQuery
	}
	v, err := url.Parse(scheme + "://" + u.Host + ruri)
	if err != nil || v.Scheme != scheme || v.Host != u.Host || v.User != nil || v.Opaque != "" {
		return newError(CodeURLInvalid, "request target would change the destination")
	}
	return nil
}

func checkScheme(s string) (string, error) {
	// Compare ASCII-case-insensitively; strings.EqualFold would also fold
	// non-ASCII letters such as U+017F into "s".
	if len(s) <= len("https") {
		var b [5]byte
		n := copy(b[:], s)
		for i := range n {
			if c := b[i]; c >= 'A' && c <= 'Z' {
				b[i] = c + 'a' - 'A'
			}
		}
		if lower := string(b[:n]); lower == "http" || lower == "https" {
			return lower, nil
		}
	}
	// The scheme is not echoed: it is arbitrary input.
	return "", newError(CodeSchemeDenied, "scheme is not http or https")
}

// checkDestination matches a normalized destination against the rules.
func (g *Guard) checkDestination(scheme string, h host, port uint16) error {
	if h.addr.IsValid() {
		if err := g.CheckAddr(h.addr); err != nil {
			return err
		}
	}
	hostMatched, schemeMatched := false, false
	for _, r := range g.rules {
		if !r.matchesHost(h) {
			continue
		}
		hostMatched = true
		if r.scheme != scheme {
			continue
		}
		schemeMatched = true
		if r.port == port {
			return nil
		}
	}
	switch {
	case schemeMatched:
		return errorf(CodePortDenied, "port %d is not allowed for %s://%s", port, scheme, hostForDetail(h))
	case hostMatched:
		return errorf(CodeSchemeDenied, "scheme %s is not allowed for host %s", scheme, hostForDetail(h))
	default:
		return errorf(CodeHostDenied, "no allow rule matches %s://%s:%d", scheme, hostForDetail(h), port)
	}
}

// hostForDetail formats h for an error detail, bracketing IPv6.
func hostForDetail(h host) string {
	if h.addr.IsValid() && h.addr.Is6() {
		return "[" + h.String() + "]"
	}
	return h.String()
}
