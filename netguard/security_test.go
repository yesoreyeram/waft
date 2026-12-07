package netguard

// Tests pinning the net/http (Go 1.27) behavior the guard relies on. Each
// test names the net/http source it depends on; the PR's security review
// comment lists them together.

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/yesoreyeram/waft/faults"
)

// loopbackBoth opts both loopback ranges back in, so "localhost" works
// whichever address it resolves to first.
var loopbackBoth = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}

// recorder is a server handler that counts requests per Host and keeps
// every Proxy-Authorization value it receives.
type recorder struct {
	mu        sync.Mutex
	hosts     map[string]int
	proxyAuth []string
	protos    []string
	next      http.HandlerFunc
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec.mu.Lock()
	if rec.hosts == nil {
		rec.hosts = map[string]int{}
	}
	rec.hosts[r.Host]++
	rec.protos = append(rec.protos, r.Proto)
	if v := r.Header.Get("Proxy-Authorization"); v != "" {
		rec.proxyAuth = append(rec.proxyAuth, v)
	}
	rec.mu.Unlock()
	if rec.next != nil {
		rec.next(w, r)
		return
	}
	io.WriteString(w, r.Proto)
}

func (rec *recorder) count(host string) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.hosts[host]
}

func (rec *recorder) total() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, c := range rec.hosts {
		n += c
	}
	return n
}

func portOf(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
}

// failDial is a dial hook that must never run.
func failDial(calls *atomic.Int32) func(context.Context, string, string) (net.Conn, error) {
	return func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("unguarded dial")
	}
}

// TestHTTP2DialsOnlyThroughGuard pins that HTTP/2, over TLS and
// unencrypted, opens connections only with the guarded dialer.
//
// net/http: transport.go:dialConn dials with t.dial (DialContext) and hands
// the connection to http2.go:http2AddConn; internal/http2's pool is a
// noDialClientConnPool (internal/http2/transport.go:NewTransport,
// client_conn_pool.go:noDialClientConnPool.GetClientConn), so its own
// dialer (transport.go:dialClientConn, tls.Dialer) is unreachable.
func TestHTTP2DialsOnlyThroughGuard(t *testing.T) {
	ca := newTestCA(t, "h2")
	tlsRec := &recorder{}
	tlsSrv := httptest.NewUnstartedServer(tlsRec)
	quiet(tlsSrv)
	tlsSrv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
	tlsSrv.EnableHTTP2 = true
	tlsSrv.StartTLS()
	defer tlsSrv.Close()

	h2cRec := &recorder{}
	h2cSrv := httptest.NewUnstartedServer(h2cRec)
	quiet(h2cSrv)
	h2cSrv.Config.Protocols = new(http.Protocols)
	h2cSrv.Config.Protocols.SetUnencryptedHTTP2(true)
	h2cSrv.Start()
	defer h2cSrv.Close()

	h2Only := func() *http.Protocols {
		p := new(http.Protocols)
		p.SetHTTP2(true)
		return p
	}
	h2cOnly := func() *http.Protocols {
		p := new(http.Protocols)
		p.SetUnencryptedHTTP2(true)
		return p
	}
	tlsURL := "https://localhost:" + portOf(t, tlsSrv) + "/"
	h2cURL := "http://localhost:" + portOf(t, h2cSrv) + "/"
	for _, tt := range []struct {
		name string
		url  string
		rec  *recorder
		base func(dial func(context.Context, string, string) (net.Conn, error)) *http.Transport
	}{
		{"ForceAttemptHTTP2", tlsURL, tlsRec, func(d func(context.Context, string, string) (net.Conn, error)) *http.Transport {
			return &http.Transport{ForceAttemptHTTP2: true, DialContext: d}
		}},
		{"Protocols HTTP2 only", tlsURL, tlsRec, func(d func(context.Context, string, string) (net.Conn, error)) *http.Transport {
			return &http.Transport{Protocols: h2Only(), DialContext: d}
		}},
		{"Protocols UnencryptedHTTP2 only", h2cURL, h2cRec, func(d func(context.Context, string, string) (net.Conn, error)) *http.Transport {
			return &http.Transport{Protocols: h2cOnly(), DialContext: d}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var unguarded atomic.Int32
			rule := strings.TrimSuffix(tt.url, "/")
			before := tt.rec.total()

			// Without a loopback opt-in, the guarded dialer refuses
			// localhost; nothing reaches the server.
			blocked := mustNew(t, Policy{Allow: []string{rule}, TLS: TLSPolicy{RootCAs: poolOf(ca)}})
			_, err := get(t, client(t, blocked, tt.base(failDial(&unguarded))), tt.url)
			wantCode(t, err, CodeAddressBlocked)
			if tt.rec.total() != before {
				t.Fatal("a request reached the server")
			}

			// With it, the request succeeds over HTTP/2, twice (the second
			// on the pooled connection), and the base dialer never runs.
			open := mustNew(t, Policy{Allow: []string{rule}, AllowedPrefixes: loopbackBoth, TLS: TLSPolicy{RootCAs: poolOf(ca)}})
			c := client(t, open, tt.base(failDial(&unguarded)))
			for range 2 {
				proto, err := get(t, c, tt.url)
				if err != nil || proto != "HTTP/2.0" {
					t.Fatalf("got %q, %v", proto, err)
				}
			}
			if n := unguarded.Load(); n != 0 {
				t.Fatalf("base DialContext ran %d times", n)
			}
		})
	}
}

// fakeH3 is an HTTP/3 implementation as x/net/http3 registers it. It
// records every use.
type fakeH3 struct{ dials, roundTrips *atomic.Int32 }

func (f fakeH3) RoundTrip(*http.Request) (*http.Response, error) {
	f.roundTrips.Add(1)
	return nil, errors.New("fake h3 round trip")
}

func (f fakeH3) DialClientConn(context.Context, string, *url.URL, func()) (http.RoundTripper, error) {
	f.dials.Add(1)
	return nil, errors.New("fake h3 dial")
}

// setHTTP3 sets net/http's unexported HTTP/3 protocol bit, as x/net's
// HTTP/3 support does through a linkname (http.go:protocolSetHTTP3).
// It writes through unsafe only after checking the layout it assumes
// (Go 1.27: struct{ bits uint8 }, HTTP/1, HTTP/2, unencrypted HTTP/2 and
// HTTP/3 in bits 0 to 3), and skips the test otherwise, so a changed
// layout cannot corrupt memory.
func setHTTP3(t *testing.T, p *http.Protocols) {
	t.Helper()
	typ := reflect.TypeFor[http.Protocols]()
	if typ.Kind() != reflect.Struct || typ.NumField() != 1 || typ.Field(0).Name != "bits" ||
		typ.Field(0).Type.Kind() != reflect.Uint8 || typ.Size() != 1 {
		t.Skip("http.Protocols is no longer struct{ bits uint8 }; cannot set the HTTP/3 bit")
	}
	bits := func(q *http.Protocols) *uint8 { return &(*struct{ bits uint8 })(unsafe.Pointer(q)).bits }
	// The known bits must still be where the exported setters put them.
	var probe http.Protocols
	probe.SetHTTP1(true)
	probe.SetHTTP2(true)
	probe.SetUnencryptedHTTP2(true)
	if *bits(&probe) != 0b0111 {
		t.Skip("http.Protocols bit layout changed; cannot set the HTTP/3 bit")
	}
	*bits(p) |= 1 << 3
}

// TestRegisteredProtocolsNotCarriedOver pins that nothing registered on
// the base with RegisterProtocol (an "https" round tripper, an HTTP/3
// transport) is used by the guarded transport: transport.go:Clone copies
// neither altProto nor h2Config nor h3Transport. With the HTTP/3 bit set,
// transport.go:dialConn fails without dialing because h3Transport is nil.
func TestRegisteredProtocolsNotCarriedOver(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
	quiet(srv)
	srv.StartTLS()
	defer srv.Close()
	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopbackBoth})
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	t.Run("https round tripper", func(t *testing.T) {
		var dials, trips atomic.Int32
		base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
		base.RegisterProtocol("https", fakeH3{&dials, &trips})
		// Control: the base itself uses the registered round tripper.
		if _, err := base.RoundTrip(newRequest(t, mustParse(t, srv.URL))); err == nil || trips.Load() != 1 {
			t.Fatalf("control: registered round tripper not used: %v", err)
		}
		body, err := get(t, client(t, g, base), srv.URL)
		if err != nil || body != "hello" {
			t.Fatalf("got %q, %v", body, err)
		}
		if trips.Load() != 1 {
			t.Fatal("the guarded transport used the base's registered round tripper")
		}
	})
	t.Run("HTTP/3", func(t *testing.T) {
		var dials, trips atomic.Int32
		p := new(http.Protocols)
		setHTTP3(t, p)
		base := &http.Transport{Protocols: p, TLSClientConfig: &tls.Config{RootCAs: pool}}
		base.RegisterProtocol("http/3", fakeH3{&dials, &trips})
		// Control: the base itself dials with the HTTP/3 transport.
		if _, err := base.RoundTrip(newRequest(t, mustParse(t, srv.URL))); err == nil || dials.Load() != 1 {
			t.Fatalf("control: HTTP/3 transport not used: %v", err)
		}
		_, err := get(t, client(t, g, base), srv.URL)
		if err == nil || !strings.Contains(err.Error(), "does not support HTTP/3") {
			t.Fatalf("want net/http's HTTP/3 refusal, got %v", err)
		}
		if dials.Load() != 1 || trips.Load() != 0 {
			t.Fatal("the guarded transport used the base's HTTP/3 transport")
		}
	})
}

// TestNoConnectionCoalescing pins that a pooled connection to an allowed
// host is never used for a host the policy denies, even when the
// server's certificate covers both names and the connection is HTTP/2.
// The round tripper checks every request before the pool is consulted,
// and the pools are keyed by the URL authority only
// (internal/http2/client_conn_pool.go: "conns map[string][]*ClientConn //
// key is host:port", with a TODO to share by certificate names;
// transport.go:connectMethod.key for HTTP/1).
func TestNoConnectionCoalescing(t *testing.T) {
	ca := newTestCA(t, "coalesce") // leaf for localhost and 127.0.0.1
	rec := &recorder{}
	srv := httptest.NewUnstartedServer(rec)
	quiet(srv)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	port := portOf(t, srv)
	allowed := "https://localhost:" + port
	denied := "https://127.0.0.1:" + port
	rec.next = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, denied+"/", http.StatusFound)
			return
		}
		io.WriteString(w, r.Proto)
	}
	g := mustNew(t, Policy{Allow: []string{allowed}, AllowedPrefixes: loopbackBoth, TLS: TLSPolicy{RootCAs: poolOf(ca)}})
	rt, err := g.Transport(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.(*guardedTransport).CloseIdleConnections()
	withCheck := &http.Client{Transport: rt, CheckRedirect: g.CheckRedirect}
	without := &http.Client{Transport: rt} // the round tripper alone

	if proto, err := get(t, withCheck, allowed+"/"); err != nil || proto != "HTTP/2.0" {
		t.Fatalf("got %q, %v", proto, err)
	}
	deniedHost := "127.0.0.1:" + port

	// Same certificate, same server, pooled HTTP/2 connection: refused.
	_, err = get(t, withCheck, denied+"/")
	wantCode(t, err, CodeHostDenied)
	// A Host override naming the denied host on the allowed connection.
	req := newRequest(t, mustParse(t, allowed+"/"))
	req.Host = deniedHost
	_, err = rt.RoundTrip(req)
	wantCode(t, err, CodeHostDenied)
	// A redirect from the allowed host to the denied one, with and
	// without CheckRedirect.
	_, err = get(t, withCheck, allowed+"/redirect")
	wantCode(t, err, CodeRedirectDenied)
	_, err = get(t, without, allowed+"/redirect")
	wantCause(t, err, CodeRedirectDenied, CodeHostDenied)

	if n := rec.count(deniedHost); n != 0 {
		t.Fatalf("the denied host got %d requests", n)
	}
	if n := rec.count("localhost:" + port); n != 3 {
		t.Fatalf("the allowed host got %d requests, want 3", n)
	}
}

// TestPoolsNotSharedBetweenGuards pins that transports from one base do
// not share connections: transport.go:Clone returns a Transport with an
// empty idle pool and its own HTTP/2 transport. A connection pooled under
// a permissive guard is never used by a stricter one.
func TestPoolsNotSharedBetweenGuards(t *testing.T) {
	ca := newTestCA(t, "pool")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
	quiet(srv)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	pool := poolOf(ca)
	rule := "https://localhost:" + portOf(t, srv)
	base := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: pool}}

	permissive := client(t, mustNew(t, Policy{Allow: []string{rule}, AllowedPrefixes: loopbackBoth}), base)
	if body, err := get(t, permissive, rule+"/"); err != nil || body != "hello" {
		t.Fatalf("got %q, %v", body, err)
	}
	strict := client(t, mustNew(t, Policy{Allow: []string{rule}}), base)
	_, err := get(t, strict, rule+"/")
	wantCode(t, err, CodeAddressBlocked)
	// The base has no connections either: it never dialed.
	base.CloseIdleConnections()
}

// TestProxyRequiresEgressOptIn is the regression test for the proxy
// opt-in: a proxy resolves target names itself, so the guard cannot
// check their addresses, and New must not accept a Proxy silently.
func TestProxyRequiresEgressOptIn(t *testing.T) {
	p := Policy{Allow: []string{"http://proxy.example:3128"}, Proxy: "http://user:hunter2@proxy.example:3128"}
	_, err := New(p)
	wantCode(t, err, CodePolicyInvalid)
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "proxy.example") {
		t.Fatalf("error echoes the proxy URL: %v", err)
	}
	p.TrustProxyEgress = true
	if _, err := New(p); err != nil {
		t.Fatal(err)
	}
	// It has no effect without a proxy.
	if _, err := New(Policy{TrustProxyEgress: true}); err != nil {
		t.Fatal(err)
	}
}

// TestProxyBoundary pins the proxy properties:
//
//   - the target is checked before net/http asks the proxy for a CONNECT
//     tunnel (the round tripper runs first; transport.go:dialConn sends
//     CONNECT only after connectMethodForRequest);
//   - IP-literal targets are address-checked even through the proxy;
//   - the proxy address itself goes through the guarded dialer
//     (transport.go:dialConn calls t.dial(ctx, "tcp", cm.addr()), the
//     proxy's address);
//   - the base transport's Proxy (for example http.ProxyFromEnvironment
//     or http.ProxyURL) is never consulted;
//   - the Proxy-Authorization built from the proxy URL goes only to the
//     proxy: on the CONNECT request (transport.go:dialConn, "hdr.Set"),
//     or per request written to an http proxy through
//     persistConn.mutateHeaderFunc, never into Request.Header, so no
//     redirect hop inherits it; a Proxy-Authorization the caller set is
//     dropped on cross-host redirects by client.go:makeHeadersCopier.
func TestProxyBoundary(t *testing.T) {
	ca := newTestCA(t, "target")
	target := &recorder{}
	targetSrv := httptest.NewUnstartedServer(target)
	quiet(targetSrv)
	targetSrv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
	targetSrv.StartTLS()
	defer targetSrv.Close()
	port := portOf(t, targetSrv)
	targetURL := "https://localhost:" + port
	otherURL := "https://127.0.0.1:" + port // a second allowed host
	target.next = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/cross":
			http.Redirect(w, r, otherURL+"/final", http.StatusFound)
		default:
			io.WriteString(w, "hello")
		}
	}

	var connectAuth []string
	var mu sync.Mutex
	cp := &connectProxy{}
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		connectAuth = append(connectAuth, r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		cp.ServeHTTP(w, r)
	}))
	defer proxySrv.Close()
	proxyURL := strings.Replace(proxySrv.URL, "http://", "http://user:pw@", 1)

	g := mustNew(t, Policy{
		Allow:            []string{proxySrv.URL, targetURL, otherURL},
		AllowedPrefixes:  loopbackBoth,
		Proxy:            proxyURL,
		TrustProxyEgress: true,
		TLS:              TLSPolicy{RootCAs: poolOf(ca)},
	})

	t.Run("denied targets open no tunnel", func(t *testing.T) {
		c := client(t, g, nil)
		before := cp.tunnels.Load()
		_, err := get(t, c, "https://evil.example/")
		wantCode(t, err, CodeHostDenied)
		_, err = get(t, c, "https://10.0.0.1/")
		wantCode(t, err, CodeAddressBlocked)
		if cp.tunnels.Load() != before {
			t.Fatal("a denied target got a CONNECT tunnel")
		}
	})

	t.Run("credentials reach only the proxy", func(t *testing.T) {
		c := client(t, g, nil)
		for _, path := range []string{"/", "/same", "/cross"} {
			if body, err := get(t, c, targetURL+path); err != nil || body != "hello" {
				t.Fatalf("%s: got %q, %v", path, body, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(connectAuth) == 0 {
			t.Fatal("no CONNECT request")
		}
		for _, a := range connectAuth {
			if !strings.HasPrefix(a, "Basic ") {
				t.Fatalf("CONNECT without proxy credentials: %q", a)
			}
		}
		if len(target.proxyAuth) != 0 {
			t.Fatalf("the target received Proxy-Authorization: %q", target.proxyAuth)
		}
		if target.count("127.0.0.1:"+port) == 0 {
			t.Fatal("the cross-host redirect did not happen")
		}
	})

	t.Run("http proxy: redirect hops do not inherit the header", func(t *testing.T) {
		var seen []http.Header
		var hops []string
		var hmu sync.Mutex
		fwd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hmu.Lock()
			hops = append(hops, r.Header.Get("Proxy-Authorization"))
			hmu.Unlock()
			if r.URL.Path == "/a" {
				http.Redirect(w, r, "http://other.example/b", http.StatusFound)
				return
			}
			io.WriteString(w, "hello")
		}))
		defer fwd.Close()
		g := mustNew(t, Policy{
			Allow:            []string{fwd.URL, "http://target.example", "http://other.example"},
			AllowedPrefixes:  loopbackBoth,
			Proxy:            strings.Replace(fwd.URL, "http://", "http://user:pw@", 1),
			TrustProxyEgress: true,
		})
		rt, err := g.Transport(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rt.(*guardedTransport).CloseIdleConnections()
		c := &http.Client{Transport: rt, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			seen = append(seen, req.Header.Clone())
			for _, v := range via {
				seen = append(seen, v.Header.Clone())
			}
			return g.CheckRedirect(req, via)
		}}
		if body, err := get(t, c, "http://target.example/a"); err != nil || body != "hello" {
			t.Fatalf("got %q, %v", body, err)
		}
		if len(hops) != 2 || !strings.HasPrefix(hops[0], "Basic ") || !strings.HasPrefix(hops[1], "Basic ") {
			t.Fatalf("proxy credentials per hop: %q", hops)
		}
		if len(seen) == 0 {
			t.Fatal("no redirect")
		}
		for _, h := range seen {
			if h.Get("Proxy-Authorization") != "" {
				t.Fatal("the proxy credentials leaked into Request.Header")
			}
		}
	})

	t.Run("caller-set header dropped on cross-host redirect", func(t *testing.T) {
		direct := mustNew(t, Policy{Allow: []string{targetURL, otherURL}, AllowedPrefixes: loopbackBoth, TLS: TLSPolicy{RootCAs: poolOf(ca)}})
		c := client(t, direct, nil)
		before := len(target.proxyAuth)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL+"/cross", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// The first hop carries the caller's own header; the redirect
		// target must not.
		if got := len(target.proxyAuth) - before; got != 1 {
			t.Fatalf("Proxy-Authorization sent %d times, want only on the first hop", got)
		}
	})

	t.Run("base and environment proxies are ignored", func(t *testing.T) {
		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("HTTPS_PROXY", proxySrv.URL)
		t.Setenv("NO_PROXY", "")
		var consulted atomic.Int32
		decoy := &recorder{}
		decoySrv := httptest.NewServer(decoy)
		defer decoySrv.Close()
		decoyURL := mustParse(t, decoySrv.URL)
		for _, proxy := range []func(*http.Request) (*url.URL, error){
			http.ProxyFromEnvironment,
			func(*http.Request) (*url.URL, error) { consulted.Add(1); return decoyURL, nil },
		} {
			base := &http.Transport{Proxy: proxy}
			// No policy proxy: requests go direct.
			direct := mustNew(t, Policy{Allow: []string{targetURL}, AllowedPrefixes: loopbackBoth, TLS: TLSPolicy{RootCAs: poolOf(ca)}})
			tunnels := cp.tunnels.Load()
			if body, err := get(t, client(t, direct, base), targetURL+"/"); err != nil || body != "hello" {
				t.Fatalf("got %q, %v", body, err)
			}
			if cp.tunnels.Load() != tunnels {
				t.Fatal("an environment proxy was used")
			}
			// Policy proxy: only it is used.
			if body, err := get(t, client(t, g, base), targetURL+"/"); err != nil || body != "hello" {
				t.Fatalf("got %q, %v", body, err)
			}
		}
		if consulted.Load() != 0 || decoy.total() != 0 {
			t.Fatal("the base transport's Proxy was used")
		}
	})

	t.Run("proxy address is checked", func(t *testing.T) {
		byName := "http://localhost:" + portOf(t, proxySrv)
		strict := mustNew(t, Policy{Allow: []string{byName, targetURL}, Proxy: byName, TrustProxyEgress: true})
		tunnels := cp.tunnels.Load()
		_, err := get(t, client(t, strict, nil), targetURL+"/")
		wantCode(t, err, CodeAddressBlocked)
		if cp.tunnels.Load() != tunnels {
			t.Fatal("the blocked proxy was reached")
		}
	})
}

// TestTransportCloning pins that the guard cannot be dropped by cloning:
// the round tripper is not an *http.Transport and has no Clone or
// NewClientConn (Go 1.27, clientconn.go:Transport.NewClientConn) method,
// so the wrapped transport cannot be copied or used without the checks;
// changing the base afterwards changes nothing (transport.go:Clone copied
// it); and building one from http.DefaultTransport leaves the default's
// Proxy and DialContext as they were.
func TestTransportCloning(t *testing.T) {
	g := mustNew(t, Policy{})
	rt, err := g.Transport(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.(*http.Transport); ok {
		t.Fatal("the round tripper is an *http.Transport")
	}
	if _, ok := rt.(interface{ Clone() *http.Transport }); ok {
		t.Fatal("the round tripper has Clone")
	}
	if _, ok := rt.(interface {
		NewClientConn(context.Context, string, string) (*http.ClientConn, error)
	}); ok {
		t.Fatal("the round tripper has NewClientConn")
	}
	// Only RoundTrip and CloseIdleConnections are exported.
	if n := reflect.TypeOf(rt).NumMethod(); n != 2 {
		t.Fatalf("the round tripper has %d exported methods, want 2", n)
	}

	t.Run("DefaultTransport", func(t *testing.T) {
		def := http.DefaultTransport.(*http.Transport)
		fn := func(f any) uintptr { return reflect.ValueOf(f).Pointer() }
		proxy, dial := fn(def.Proxy), fn(def.DialContext)
		if _, err := g.Transport(def); err != nil {
			t.Fatal(err)
		}
		if fn(def.Proxy) != proxy || fn(def.Proxy) != fn(http.ProxyFromEnvironment) || fn(def.DialContext) != dial {
			t.Fatal("http.DefaultTransport was modified")
		}
	})

	t.Run("base changed afterwards", func(t *testing.T) {
		ca := newTestCA(t, "pool")
		srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
		quiet(srv)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()
		pool := poolOf(ca)
		rule := "https://localhost:" + portOf(t, srv)
		base := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: pool}}
		c := client(t, mustNew(t, Policy{Allow: []string{rule}}), base)
		var unguarded atomic.Int32
		base.DialContext = failDial(&unguarded)
		base.DialTLSContext = failDial(&unguarded)
		base.Proxy = func(*http.Request) (*url.URL, error) { unguarded.Add(1); return nil, nil }
		base.TLSClientConfig.InsecureSkipVerify = true
		base.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		_, err := get(t, c, rule+"/")
		wantCode(t, err, CodeAddressBlocked)
		if unguarded.Load() != 0 {
			t.Fatal("a hook set on the base afterwards ran")
		}
	})
}

// wantCause checks err's code and the code of its cause.
func wantCause(t testing.TB, err error, code, cause string) {
	t.Helper()
	wantCode(t, err, code)
	fe, ok := faults.As(err)
	if !ok || fe.Cause == nil {
		t.Fatalf("%s without a cause: %v", code, err)
	}
	if got := faults.CodeOf(fe.Cause); got != cause {
		t.Fatalf("cause = %s, want %s (%v)", got, cause, err)
	}
}

// TestRedirectErrorCodes pins the code of every refused redirect hop:
// netguard.redirect_denied with the underlying refusal as the cause,
// whether CheckRedirect, the round tripper's URL check or the dialer
// refuses it, and with or without CheckRedirect on the client. The dial
// case is a host name on the allow list that resolves to a blocked
// address, which CheckRedirect cannot see (it does no DNS lookup). A
// first request refused the same way keeps the underlying code.
func TestRedirectErrorCodes(t *testing.T) {
	// The first hop must be reachable while "localhost" (127.0.0.1, ::1)
	// is blocked, so the first server listens on 127.0.0.2.
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("cannot listen on 127.0.0.2: %v", err)
	}
	var blockedHits atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blockedHits.Add(1)
	}))
	defer blocked.Close()
	byName := "http://localhost:" + portOf(t, blocked)
	first := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targets := map[string]string{
			"/name":    byName + "/",
			"/literal": "http://10.0.0.1/",
			"/denied":  "http://evil.example/",
		}
		http.Redirect(w, r, targets[r.URL.Path], http.StatusFound)
	}))
	first.Listener.Close()
	first.Listener = ln
	first.Start()
	defer first.Close()

	g := mustNew(t, Policy{
		Allow:           []string{first.URL, byName},
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.2/32")},
	})
	rt, err := g.Transport(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.(*guardedTransport).CloseIdleConnections()
	withCheck := &http.Client{Transport: rt, CheckRedirect: g.CheckRedirect}
	without := &http.Client{Transport: rt}

	for _, tt := range []struct{ path, cause string }{
		{"/name", CodeAddressBlocked},    // refused by the dialer
		{"/literal", CodeAddressBlocked}, // refused before dialing
		{"/denied", CodeHostDenied},
	} {
		for _, c := range []*http.Client{withCheck, without} {
			_, err := get(t, c, first.URL+tt.path)
			wantCause(t, err, CodeRedirectDenied, tt.cause)
		}
	}
	// The same refusals for a first request keep their own code.
	_, err = get(t, withCheck, byName+"/")
	wantCode(t, err, CodeAddressBlocked)
	if fe, _ := faults.As(err); fe.Cause != nil {
		t.Fatalf("first request refusal has a cause: %v", err)
	}
	if blockedHits.Load() != 0 {
		t.Fatal("the blocked server was reached")
	}
}
