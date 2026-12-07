package netguard

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"time"
)

// Transport returns an [http.RoundTripper] that enforces the policy. It
// wraps a clone of base, or a transport with defaults like
// [http.DefaultTransport]'s when base is nil, and does not modify base
// (but see the note on Clone below). The wrapped transport is not
// exposed, so its guarded settings cannot be changed afterwards. The
// returned value also has a CloseIdleConnections method, which
// [http.Client.CloseIdleConnections] calls.
//
// The returned round tripper:
//
//   - checks every request URL with [Guard.CheckURL] before handing it to
//     the wrapped transport, so each redirect hop is checked even by a
//     client without [Guard.CheckRedirect], and a reused HTTP/2
//     connection cannot skip the check; when the request sets Host to
//     something other than the URL's host, that authority must pass
//     [Guard.CheckURL] too (net/http sends it to a proxy as the target);
//   - uses [Policy.Proxy] or no proxy; the base Proxy (for example
//     [http.ProxyFromEnvironment]) is replaced;
//   - dials with [Guard.DialContext]; the base DialContext and Dial are
//     replaced, so dial settings come from the [Policy];
//   - uses a clone of the base TLS configuration with MinVersion raised to
//     the policy minimum and RootCAs set from [TLSPolicy.RootCAs]. The
//     clone shares no mutable state with the base that affects trust:
//     a base RootCAs pool is cloned, and a base ClientSessionCache is
//     replaced by a new, empty cache of the default size, so the guarded
//     transport resumes only TLS sessions it verified itself. Other fields (callbacks
//     such as GetClientCertificate, certificates, KeyLogWriter, and the
//     slices) are shared as they are; the guard never writes to them.
//
// Other base settings are kept and trusted as the caller's own
// configuration, because none of them can open a connection or change
// its destination: ProxyConnectHeader and GetProxyConnectHeader only add
// headers to CONNECT requests to the allowed proxy;
// OnProxyConnectResponse can only fail a request; GetClientCertificate,
// VerifyPeerCertificate and VerifyConnection in TLSClientConfig run in
// addition to certificate verification, never instead of it; HTTP2 and
// Protocols hold settings, and unencrypted HTTP/2 also dials through the
// guarded dialer. Protocols registered on base with RegisterProtocol are
// not carried over by Clone. Note that net/http's Clone itself
// initializes HTTP/2 support on base (its TLSNextProto and
// TLSClientConfig), as base's first request would.
//
// Transport returns an error with code [CodeTransportInvalid] when base
// has DialTLS or DialTLSContext set, or a non-empty TLSNextProto: they
// could open connections without the guarded dialer. Configure HTTP/2
// with ForceAttemptHTTP2, Protocols and HTTP2 instead; an empty, non-nil
// TLSNextProto (which turns HTTP/2 off) is accepted. It returns
// [CodeTLSPolicy] when its TLS configuration sets
// InsecureSkipVerify (without [InsecureSkipVerifyForTesting]), a
// MaxVersion below the policy minimum, or RootCAs while the policy also
// sets RootCAs.
func (g *Guard) Transport(base *http.Transport) (http.RoundTripper, error) {
	var t *http.Transport
	if base == nil {
		t = &http.Transport{
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	} else {
		//lint:ignore SA1019 a deprecated DialTLS would still bypass the guarded dialer, so it must be refused.
		if base.DialTLSContext != nil || base.DialTLS != nil {
			return nil, newError(CodeTransportInvalid, "base transport has a custom TLS dialer")
		}
		t = base.Clone()
		// Clone copies TLSNextProto only when the caller set it; an
		// entry's RoundTripper may open connections of its own.
		if len(t.TLSNextProto) > 0 {
			return nil, newError(CodeTransportInvalid, "base transport has custom TLSNextProto handlers")
		}
	}

	cfg := t.TLSClientConfig // Clone made a shallow copy of the base's config
	if cfg == nil {
		cfg = &tls.Config{}
	}
	if cfg.InsecureSkipVerify && !g.insecureTesting {
		return nil, newError(CodeTLSPolicy, "InsecureSkipVerify is not allowed")
	}
	if cfg.MaxVersion != 0 && cfg.MaxVersion < g.minTLS {
		return nil, newError(CodeTLSPolicy, "TLS MaxVersion is below the policy minimum")
	}
	if cfg.MinVersion < g.minTLS {
		cfg.MinVersion = g.minTLS
	}
	switch {
	case g.rootCAs != nil && cfg.RootCAs != nil:
		return nil, newError(CodeTLSPolicy, "both the base transport and the policy set RootCAs")
	case g.rootCAs != nil:
		// A clone per transport, so changing one transport's pool cannot
		// affect the guard or other transports.
		cfg.RootCAs = g.rootCAs.Clone()
	case cfg.RootCAs != nil:
		// tls.Config.Clone is shallow: without this, adding a
		// certificate to the caller's pool would change this
		// transport's trust.
		cfg.RootCAs = cfg.RootCAs.Clone()
	}
	if g.insecureTesting {
		cfg.InsecureSkipVerify = true
	}
	// tls.Config.Clone shares the session cache. crypto/tls re-checks a
	// cached session against the current RootCAs before resuming it, but
	// a shared cache still mixes sessions verified under different
	// trust: this transport would evict the base's sessions when that
	// check fails, and each side would resume from sessions the other
	// stored. Give the guarded config a cache of its own, so it only
	// ever resumes sessions it verified itself, whatever the toolchain's
	// resumption checks. The same config secures connections to an
	// https proxy.
	if cfg.ClientSessionCache != nil {
		cfg.ClientSessionCache = tls.NewLRUClientSessionCache(0)
	}
	t.TLSClientConfig = cfg
	t.Proxy = g.proxyFor
	t.DialContext = g.DialContext
	//lint:ignore SA1019 clear the deprecated Dial so only the guarded dialer remains.
	t.Dial = nil
	return &guardedTransport{g: g, t: t}, nil
}

// guardedTransport checks each request before the wrapped transport sees
// it. The check cannot live in the transport's Proxy hook: net/http sends
// a request over a cached HTTP/2 connection without calling Proxy. It is
// the only place a request is serialized and re-parsed for checking.
type guardedTransport struct {
	g *Guard
	t *http.Transport
}

// RoundTrip implements [http.RoundTripper]. Like any RoundTripper, it
// closes the request body, also when the request is refused. Every
// refusal, including one by the dialer after the request was handed to
// the wrapped [*http.Transport], is returned as a bare [*faults.Error]:
// the refusal itself, or, for a redirect hop (req.Response set, as
// http.Client does), a [CodeRedirectDenied] error with the refusal as its
// cause. Any other error comes from the wrapped transport unchanged.
func (gt *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, newError(CodeURLInvalid, "nil request")
	}
	if err := gt.g.checkRequest(req, true); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, redirectHop(req, err)
	}
	resp, err := gt.t.RoundTrip(req)
	if err != nil {
		// A dial-time refusal may come back wrapped by net/http, for
		// example in a *net.OpError for a proxy connection; return the
		// refusal itself, as documented.
		if fe, ok := asRefusal(err); ok {
			return nil, redirectHop(req, fe)
		}
		return nil, err
	}
	return resp, nil
}

// redirectHop returns a refusal of req as the round tripper reports it:
// unchanged for a first request, and as [CodeRedirectDenied] with the
// refusal as its cause for a redirect hop, like [Guard.CheckRedirect].
// http.Client sets Response on every request it sends to follow a
// redirect (and only then), and net/http delivers a dial error to the
// request whose dial failed, so a dial-time refusal is attributed to the
// right hop.
func redirectHop(req *http.Request, refusal error) error {
	if req.Response == nil {
		return refusal
	}
	return newError(CodeRedirectDenied, "redirect target is not allowed").WithCause(refusal)
}

// CloseIdleConnections closes the wrapped transport's idle connections.
func (gt *guardedTransport) CloseIdleConnections() { gt.t.CloseIdleConnections() }

// checkRequest checks the request URL and, when req.Host overrides the
// URL's host, that authority too: net/http sends req.Host as the Host
// header and, through a proxy, as the host of the absolute request URI the
// proxy connects to. Both must be allowed, so a Host override can neither
// steer a proxy nor name a host the policy denies.
func (g *Guard) checkRequest(req *http.Request, serialize bool) error {
	// Bound req.Host before comparing it, which is linear in its length.
	if len(req.Host) > maxAuthorityLen {
		return newError(CodeURLInvalid, "authority too long")
	}
	if req.URL == nil || req.Host == "" || req.Host == req.URL.Host {
		return g.checkURL(req.URL, serialize)
	}
	// net/http serializes the request with req.Host, so that form gets
	// the full check; the URL's own host, which is dialed directly, gets
	// every check but the serialization.
	if err := g.checkURL(req.URL, false); err != nil {
		return err
	}
	u := *req.URL // a shallow copy; the request is not modified
	u.Host = req.Host
	return g.checkURL(&u, serialize)
}

// proxyFor is the wrapped transport's Proxy hook. It returns the policy's
// proxy. It does not check the request again: the wrapped transport is
// never exposed, so every request reaching it has passed RoundTrip.
func (g *Guard) proxyFor(*http.Request) (*url.URL, error) {
	if g.proxy == nil {
		return nil, nil
	}
	p := *g.proxy // a copy: the transport must not share the guard's URL
	return &p, nil
}

// CheckRedirect is an [http.Client] CheckRedirect function. It refuses a
// redirect when it would exceed [Policy.MaxRedirects] (a limit of N
// follows exactly N redirects), when it would go from https to http (unless
// [Policy.AllowHTTPSDowngrade]), or when the target fails the
// [Guard.CheckURL] checks. Errors have code [CodeRedirectDenied]; for a
// denied target the cause holds the underlying error.
//
// The round tripper from [Guard.Transport] checks every request URL anyway;
// CheckRedirect adds the redirect limit and the downgrade rule, and fails
// before any connection is attempted. It does no DNS lookup: an allowed
// host name that resolves to a blocked address passes it and is refused
// by the dialer, which the round tripper also reports as
// [CodeRedirectDenied], with the [CodeAddressBlocked] refusal as the cause. To do no size-dependent work twice
// per hop, CheckRedirect bounds the request target's length from the raw
// URL fields but leaves serializing and re-parsing it, including the exact
// length after escaping, to the round tripper.
func (g *Guard) CheckRedirect(req *http.Request, via []*http.Request) error {
	if g.maxRedirects == NoRedirects {
		return newError(CodeRedirectDenied, "redirects are not allowed")
	}
	// via holds the original request and every earlier hop, so this is
	// redirect number len(via).
	if len(via) > g.maxRedirects {
		return errorf(CodeRedirectDenied, "stopped after %d redirects", g.maxRedirects)
	}
	if req == nil {
		return newError(CodeRedirectDenied, "nil request")
	}
	if !g.allowDowngrade && req.URL != nil {
		if scheme, err := checkScheme(req.URL.Scheme); err == nil && scheme == "http" {
			for _, prev := range via {
				if prev != nil && prev.URL != nil {
					if s, err := checkScheme(prev.URL.Scheme); err == nil && s == "https" {
						return newError(CodeRedirectDenied, "redirect from https to http")
					}
				}
			}
		}
	}
	// The round tripper serializes and re-parses the request target of
	// this hop once; CheckRedirect runs every other check.
	if err := g.checkRequest(req, false); err != nil {
		return newError(CodeRedirectDenied, "redirect target is not allowed").WithCause(err)
	}
	return nil
}
