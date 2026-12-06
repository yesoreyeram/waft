package netguard

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"time"
)

// Transport returns an [http.RoundTripper] that enforces the policy. It
// wraps a clone of base, or a transport with defaults like
// [http.DefaultTransport]'s when base is nil, and never modifies base. The
// wrapped transport is not exposed, so its guarded settings cannot be
// changed afterwards. The returned value also has a CloseIdleConnections
// method, which [http.Client.CloseIdleConnections] calls.
//
// The returned round tripper:
//
//   - checks every request URL with [Guard.CheckURL] before handing it to
//     the wrapped transport, so each redirect hop is checked even by a
//     client without [Guard.CheckRedirect], and a reused HTTP/2
//     connection cannot skip the check;
//   - uses [Policy.Proxy] or no proxy; the base Proxy (for example
//     [http.ProxyFromEnvironment]) is replaced;
//   - dials with [Guard.DialContext]; the base DialContext and Dial are
//     replaced, so dial settings come from the [Policy];
//   - uses a clone of the base TLS configuration with MinVersion raised to
//     the policy minimum and RootCAs set from [TLSPolicy.RootCAs].
//
// Transport returns an error with code [CodeTransportInvalid] when base
// has DialTLS or DialTLSContext set (they would bypass the guarded
// dialer), and [CodeTLSPolicy] when its TLS configuration sets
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
	}

	cfg := t.TLSClientConfig // Clone already deep-copied the base's config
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
	if g.rootCAs != nil {
		if cfg.RootCAs != nil {
			return nil, newError(CodeTLSPolicy, "both the base transport and the policy set RootCAs")
		}
		// A clone per transport, so changing one transport's pool cannot
		// affect the guard or other transports.
		cfg.RootCAs = g.rootCAs.Clone()
	}
	if g.insecureTesting {
		cfg.InsecureSkipVerify = true
	}
	t.TLSClientConfig = cfg
	t.Proxy = g.proxyFor
	t.DialContext = g.DialContext
	//lint:ignore SA1019 clear the deprecated Dial so only the guarded dialer remains.
	t.Dial = nil
	return &guardedTransport{g: g, t: t}, nil
}

// guardedTransport checks each request before the wrapped transport sees
// it. The check cannot live only in the transport's Proxy hook: net/http
// sends a request over a cached HTTP/2 connection without calling Proxy.
type guardedTransport struct {
	g *Guard
	t *http.Transport
}

// RoundTrip implements [http.RoundTripper]. Like any RoundTripper, it
// closes the request body, also when the request is refused.
func (gt *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, newError(CodeURLInvalid, "nil request")
	}
	if err := gt.g.CheckURL(req.URL); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	return gt.t.RoundTrip(req)
}

// CloseIdleConnections closes the wrapped transport's idle connections.
func (gt *guardedTransport) CloseIdleConnections() { gt.t.CloseIdleConnections() }

// proxyFor is the wrapped transport's Proxy hook. net/http calls it before
// opening a new connection; it checks the URL again, as defence in depth,
// and returns the policy's proxy.
func (g *Guard) proxyFor(req *http.Request) (*url.URL, error) {
	if err := g.CheckURL(req.URL); err != nil {
		return nil, err
	}
	if g.proxy == nil {
		return nil, nil
	}
	p := *g.proxy // a copy: the transport must not share the guard's URL
	return &p, nil
}

// CheckRedirect is an [http.Client] CheckRedirect function. It refuses a
// redirect when the chain already holds the maximum number of redirects,
// when it would go from https to http (unless
// [Policy.AllowHTTPSDowngrade]), or when [Guard.CheckURL] denies the
// target. Errors have code [CodeRedirectDenied]; for a denied target the
// cause holds the [Guard.CheckURL] error.
//
// The round tripper from [Guard.Transport] checks every request URL anyway;
// CheckRedirect adds the redirect limit and the downgrade rule, and fails
// before any connection is attempted.
func (g *Guard) CheckRedirect(req *http.Request, via []*http.Request) error {
	if g.maxRedirects == NoRedirects {
		return newError(CodeRedirectDenied, "redirects are not allowed")
	}
	if len(via) >= g.maxRedirects {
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
	if err := g.CheckURL(req.URL); err != nil {
		return newError(CodeRedirectDenied, "redirect target is not allowed").WithCause(err)
	}
	return nil
}
