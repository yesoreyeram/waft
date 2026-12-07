package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

func mustParse(t testing.TB, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newRequest(t testing.TB, u *url.URL) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://placeholder.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL, req.Host = u, ""
	return req
}

// loopback opts the loopback range back in, for tests against local
// servers.
var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func client(t testing.TB, g *Guard, base *http.Transport) *http.Client {
	t.Helper()
	tr, err := g.Transport(base)
	if err != nil {
		t.Fatalf("Transport: %v", err)
	}
	c := &http.Client{Transport: tr, CheckRedirect: g.CheckRedirect}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func get(t testing.TB, c *http.Client, raw string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return string(b), err
}

// quiet discards a test server's log of expected handshake failures.
func quiet(srv *httptest.Server) { srv.Config.ErrorLog = log.New(io.Discard, "", 0) }

func hello(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello") }

func TestTransportLoopbackOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(hello))
	defer srv.Close()

	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback})
	body, err := get(t, client(t, g, nil), srv.URL+"/x?y=1")
	if err != nil || body != "hello" {
		t.Fatalf("got %q, %v", body, err)
	}
}

// TestTransportBlocksResolvedAddress allows the name "localhost" but not
// its loopback addresses: the dial-time check must refuse the connection,
// as it would for a public name that rebinds to an internal address.
func TestTransportBlocksResolvedAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(hello))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	target := "http://localhost:" + strconv.Itoa(port)

	g := mustNew(t, Policy{Allow: []string{target}})
	_, err := get(t, client(t, g, nil), target+"/")
	wantCode(t, err, CodeAddressBlocked)

	// The same with loopback opted in succeeds.
	g = mustNew(t, Policy{Allow: []string{target}, AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}})
	if _, err := get(t, client(t, g, nil), target+"/"); err != nil {
		t.Fatal(err)
	}
}

func TestTransportDeniesHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(hello))
	defer srv.Close()
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com"}, AllowedPrefixes: loopback})
	_, err := get(t, client(t, g, nil), srv.URL)
	wantCode(t, err, CodeHostDenied)
}

func TestRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(hello))
	defer other.Close()
	otherPort := other.Listener.Addr().(*net.TCPAddr).Port

	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hello", http.StatusFound)
	})
	mux.HandleFunc("/hello", hello)
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		// localhost is not on the allow list.
		http.Redirect(w, r, "http://localhost:"+strconv.Itoa(otherPort)+"/?token=hunter2", http.StatusFound)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	policy := Policy{Allow: []string{srv.URL, other.URL}, AllowedPrefixes: loopback}

	t.Run("allowed", func(t *testing.T) {
		g := mustNew(t, policy)
		if body, err := get(t, client(t, g, nil), srv.URL+"/ok"); err != nil || body != "hello" {
			t.Fatalf("got %q, %v", body, err)
		}
	})
	t.Run("target denied", func(t *testing.T) {
		g := mustNew(t, policy)
		_, err := get(t, client(t, g, nil), srv.URL+"/away")
		wantCode(t, err, CodeRedirectDenied)
		if c := faults.CodeOf(errorsUnwrapFaults(err)); c != CodeHostDenied {
			t.Fatalf("cause code = %s", c)
		}
	})
	t.Run("target denied by transport alone", func(t *testing.T) {
		// A client without CheckRedirect still cannot leave the allow
		// list: the transport checks every request.
		g := mustNew(t, policy)
		tr, err := g.Transport(nil)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Client{Transport: tr}
		defer c.CloseIdleConnections()
		_, err = get(t, c, srv.URL+"/away")
		wantCause(t, err, CodeRedirectDenied, CodeHostDenied)
	})
	t.Run("too many", func(t *testing.T) {
		p := policy
		p.MaxRedirects = 3
		g := mustNew(t, p)
		_, err := get(t, client(t, g, nil), srv.URL+"/loop")
		wantCode(t, err, CodeRedirectDenied)
	})
	t.Run("none", func(t *testing.T) {
		p := policy
		p.MaxRedirects = NoRedirects
		g := mustNew(t, p)
		_, err := get(t, client(t, g, nil), srv.URL+"/ok")
		wantCode(t, err, CodeRedirectDenied)
	})
}

// errorsUnwrapFaults returns the cause of the outermost faults error.
func errorsUnwrapFaults(err error) error {
	if fe, ok := faults.As(err); ok {
		return fe.Cause
	}
	return nil
}

func TestRedirectDowngrade(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(hello))
	defer plain.Close()
	secure := httptest.NewUnstartedServer(http.RedirectHandler(plain.URL+"/", http.StatusFound))
	quiet(secure)
	secure.StartTLS()
	defer secure.Close()

	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	p := Policy{
		Allow:           []string{plain.URL, secure.URL},
		AllowedPrefixes: loopback,
		TLS:             TLSPolicy{RootCAs: roots},
	}
	g := mustNew(t, p)
	_, err := get(t, client(t, g, nil), secure.URL)
	wantCode(t, err, CodeRedirectDenied)

	p.AllowHTTPSDowngrade = true
	g = mustNew(t, p)
	if body, err := get(t, client(t, g, nil), secure.URL); err != nil || body != "hello" {
		t.Fatalf("got %q, %v", body, err)
	}
}

func TestCheckRedirectEdges(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://a.example", "http://a.example"}})
	prev := newRequest(t, mustParse(t, "http://a.example/"))
	wantCode(t, g.CheckRedirect(nil, []*http.Request{prev}), CodeRedirectDenied)
	wantCode(t, g.CheckRedirect(newRequest(t, mustParse(t, "https://a.example/")), []*http.Request{nil, prev}), "")
	wantCode(t, g.CheckRedirect(newRequest(t, mustParse(t, "http://a.example/")), []*http.Request{prev}), "")
	via := []*http.Request{newRequest(t, mustParse(t, "https://a.example/")), prev}
	wantCode(t, g.CheckRedirect(newRequest(t, mustParse(t, "http://a.example/")), via), CodeRedirectDenied)
}

func TestTLS(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
	quiet(srv)
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	allow := []string{srv.URL}

	t.Run("custom roots", func(t *testing.T) {
		g := mustNew(t, Policy{Allow: allow, AllowedPrefixes: loopback, TLS: TLSPolicy{RootCAs: roots}})
		if body, err := get(t, client(t, g, nil), srv.URL); err != nil || body != "hello" {
			t.Fatalf("got %q, %v", body, err)
		}
	})
	t.Run("unknown authority", func(t *testing.T) {
		g := mustNew(t, Policy{Allow: allow, AllowedPrefixes: loopback})
		if _, err := get(t, client(t, g, nil), srv.URL); err == nil {
			t.Fatal("want a certificate error")
		}
	})
	t.Run("insecure for testing", func(t *testing.T) {
		g := mustNew(t, Policy{Allow: allow, AllowedPrefixes: loopback}, InsecureSkipVerifyForTesting())
		base := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
		if body, err := get(t, client(t, g, base), srv.URL); err != nil || body != "hello" {
			t.Fatalf("got %q, %v", body, err)
		}
	})
	t.Run("min version", func(t *testing.T) {
		old := httptest.NewUnstartedServer(http.HandlerFunc(hello))
		old.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
		quiet(old)
		old.StartTLS()
		defer old.Close()
		r := x509.NewCertPool()
		r.AddCert(old.Certificate())
		g := mustNew(t, Policy{Allow: []string{old.URL}, AllowedPrefixes: loopback,
			TLS: TLSPolicy{RootCAs: r, MinVersion: tls.VersionTLS13}})
		if _, err := get(t, client(t, g, nil), old.URL); err == nil {
			t.Fatal("want a protocol version error")
		}
	})
}

func TestTransportBase(t *testing.T) {
	roots := x509.NewCertPool()
	g := mustNew(t, Policy{TLS: TLSPolicy{RootCAs: roots}})
	plain := mustNew(t, Policy{})

	t.Run("does not modify base", func(t *testing.T) {
		baseTLS := &tls.Config{MinVersion: tls.VersionTLS10, ServerName: "x"}
		base := &http.Transport{TLSClientConfig: baseTLS, Proxy: http.ProxyFromEnvironment, MaxIdleConns: 7}
		rt, err := g.Transport(base)
		if err != nil {
			t.Fatal(err)
		}
		tr := rt.(*guardedTransport).t
		if base.TLSClientConfig != baseTLS || baseTLS.MinVersion != tls.VersionTLS10 || baseTLS.RootCAs != nil {
			t.Fatal("base TLS config was modified")
		}
		if base.DialContext != nil || base.Proxy == nil {
			t.Fatal("base transport was modified")
		}
		if tr.TLSClientConfig == baseTLS || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 ||
			tr.TLSClientConfig.ServerName != "x" || tr.TLSClientConfig.RootCAs == nil || tr.MaxIdleConns != 7 {
			t.Fatalf("unexpected transport config")
		}
		if tr.TLSClientConfig.RootCAs == g.rootCAs {
			t.Fatal("transport shares the guard's root pool")
		}
	})
	for _, tt := range []struct {
		name string
		g    *Guard
		base *http.Transport
		code string
	}{
		{"insecure", plain, &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, CodeTLSPolicy},
		{"max version", plain, &http.Transport{TLSClientConfig: &tls.Config{MaxVersion: tls.VersionTLS11}}, CodeTLSPolicy},
		{"two root pools", g, &http.Transport{TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}}, CodeTLSPolicy},
		{"dial tls", plain, &http.Transport{DialTLSContext: func(context.Context, string, string) (net.Conn, error) { return nil, nil }}, CodeTransportInvalid},
		{"base ok", plain, &http.Transport{TLSClientConfig: &tls.Config{MaxVersion: tls.VersionTLS13}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.g.Transport(tt.base)
			wantCode(t, err, tt.code)
		})
	}
}

func TestProxy(t *testing.T) {
	var gotAuth, gotURL string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotURL = r.Header.Get("Proxy-Authorization"), r.URL.String()
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	proxyURL := strings.Replace(proxy.URL, "http://", "http://user:pw@", 1)

	g := mustNew(t, Policy{
		Allow:            []string{proxy.URL, "http://target.example"},
		AllowedPrefixes:  loopback,
		Proxy:            proxyURL,
		TrustProxyEgress: true,
	})
	c := client(t, g, nil)
	body, err := get(t, c, "http://target.example/path")
	if err != nil || body != "via proxy" {
		t.Fatalf("got %q, %v", body, err)
	}
	if gotURL != "http://target.example/path" || !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatalf("proxy saw url=%q auth=%q", gotURL, gotAuth)
	}
	_, err = get(t, c, "http://other.example/")
	wantCode(t, err, CodeHostDenied)
	if gotURL != "http://target.example/path" {
		t.Fatal("denied request reached the proxy")
	}

	// The returned proxy URL is a copy.
	u, err := g.proxyFor(newRequest(t, mustParse(t, "http://target.example/")))
	if err != nil {
		t.Fatal(err)
	}
	u.Host = "changed"
	if g.proxy.Host == "changed" {
		t.Fatal("proxyFor returned the guard's URL")
	}
}

func TestDialContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := ln.Addr().String()
	g := mustNew(t, Policy{Allow: []string{"http://" + addr}, AllowedPrefixes: loopback})
	ctx := t.Context()

	conn, err := g.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()

	for _, tt := range []struct {
		network, address, code string
	}{
		{"udp", addr, CodeSchemeDenied},
		{"tcp", "no-port", CodeURLInvalid},
		{"tcp", "127.0.0.1:x", CodeURLInvalid},
		{"tcp", "127.1:80", CodeURLInvalid},
		{"tcp", "127.0.0.1:1", CodeHostDenied},
		{"tcp", "10.0.0.1:80", CodeAddressBlocked},
		{"tcp", "[::1]:80", CodeAddressBlocked},
		{"tcp", "8.8.8.8:80", CodeHostDenied},
		{"tcp6", "[fe80::1%eth0]:80", CodeURLInvalid},
	} {
		t.Run(tt.network+" "+tt.address, func(t *testing.T) {
			_, err := g.DialContext(ctx, tt.network, tt.address)
			wantCode(t, err, tt.code)
		})
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.DialContext(canceled, "tcp", addr); err == nil {
		t.Fatal("dial with a canceled context succeeded")
	}

	wantCode(t, g.control(ctx, "udp4", "127.0.0.1:53", nil), CodeSchemeDenied)
	wantCode(t, g.control(ctx, "tcp4", "garbage", nil), CodeAddressBlocked)
	wantCode(t, g.control(ctx, "tcp4", "10.0.0.1:80", nil), CodeAddressBlocked)
	wantCode(t, g.control(ctx, "tcp4", "127.0.0.1:80", nil), "")
}

// TestHTTP2ReusedConnection checks that a request sent over a cached
// HTTP/2 connection is still checked: net/http skips the Proxy hook then.
func TestHTTP2ReusedConnection(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Proto)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback, TLS: TLSPolicy{RootCAs: roots}})
	c := client(t, g, nil)
	if proto, err := get(t, c, srv.URL); err != nil || proto != "HTTP/2.0" {
		t.Fatalf("got %q, %v", proto, err)
	}
	_, err := get(t, c, strings.Replace(srv.URL, "https://", "https://user:hunter2@", 1))
	wantCode(t, err, CodeUserinfoDenied)
}

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

func TestRoundTripRefusalClosesBody(t *testing.T) {
	g := mustNew(t, Policy{})
	rt, err := g.Transport(nil)
	if err != nil {
		t.Fatal(err)
	}
	body := &trackedBody{Reader: strings.NewReader("x")}
	req := newRequest(t, mustParse(t, "https://denied.example/"))
	req.Body = body
	_, err = rt.RoundTrip(req)
	wantCode(t, err, CodeHostDenied)
	if !body.closed {
		t.Fatal("request body not closed")
	}
	_, err = rt.RoundTrip(nil)
	wantCode(t, err, CodeURLInvalid)
}

// TestBaseRootCAsNotShared checks that the guarded transport does not
// share a root pool with the base transport: tls.Config.Clone is shallow.
func TestBaseRootCAsNotShared(t *testing.T) {
	g := mustNew(t, Policy{})
	pool := x509.NewCertPool()
	base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	rt, err := g.Transport(base)
	if err != nil {
		t.Fatal(err)
	}
	got := rt.(*guardedTransport).t.TLSClientConfig.RootCAs
	if got == nil || got == pool {
		t.Fatal("root pool shared with the base transport")
	}
}

// TestHostOverride checks that a Host different from the URL's host must
// pass the policy too: through a proxy, net/http sends it as the target.
func TestHostOverride(t *testing.T) {
	var gotURL string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Host)
	}))
	defer direct.Close()

	g := mustNew(t, Policy{
		Allow:            []string{proxy.URL, direct.URL, "http://target.example", "http://alias.example"},
		AllowedPrefixes:  loopback,
		Proxy:            proxy.URL,
		TrustProxyEgress: true,
	})
	c := client(t, g, nil)
	do := func(raw, host string) (string, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := c.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}

	for _, tt := range []struct {
		host, code string
	}{
		{"169.254.169.254", CodeAddressBlocked},
		{"10.0.0.1:80", CodeAddressBlocked},
		{"evil.example", CodeHostDenied},
		{"target.example:8080", CodePortDenied},
		{"target.example/x", CodeURLInvalid},
		{"user@target.example", CodeURLInvalid},
	} {
		gotURL = ""
		_, err := do("http://target.example/path", tt.host)
		wantCode(t, err, tt.code)
		if gotURL != "" {
			t.Fatalf("Host %q reached the proxy as %q", tt.host, gotURL)
		}
	}
	if _, err := do("http://target.example/path", "alias.example"); err != nil || gotURL != "http://alias.example/path" {
		t.Fatalf("allowed Host override: %q, %v", gotURL, err)
	}
	if _, err := do("http://target.example/path", "TARGET.example"); err != nil {
		t.Fatal(err)
	}

	// The rule applies to direct requests as well, which must still
	// accept an allowed override.
	gd := mustNew(t, Policy{Allow: []string{direct.URL, "http://alias.example"}, AllowedPrefixes: loopback})
	c = client(t, gd, nil)
	if body, err := do(direct.URL, "alias.example"); err != nil || body != "alias.example" {
		t.Fatalf("got %q, %v", body, err)
	}
	_, err := do(direct.URL, "169.254.169.254")
	wantCode(t, err, CodeAddressBlocked)
}

// TestRedirectLimitExact checks that MaxRedirects N follows exactly N
// redirects and refuses redirect N+1.
func TestRedirectLimitExact(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r/"))
		if err != nil || n <= 0 {
			io.WriteString(w, "done")
			return
		}
		http.Redirect(w, r, "/r/"+strconv.Itoa(n-1), http.StatusFound)
	}))
	defer srv.Close()
	for _, limit := range []int{1, 3, DefaultMaxRedirects} {
		p := Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback}
		if limit != DefaultMaxRedirects {
			p.MaxRedirects = limit
		}
		c := client(t, mustNew(t, p), nil)
		if body, err := get(t, c, srv.URL+"/r/"+strconv.Itoa(limit)); err != nil || body != "done" {
			t.Fatalf("limit %d: %d redirects: %q, %v", limit, limit, body, err)
		}
		_, err := get(t, c, srv.URL+"/r/"+strconv.Itoa(limit+1))
		wantCode(t, err, CodeRedirectDenied)
	}
}

// TestRequestTargetCannotChangeAuthority checks that a hand-built URL
// whose path or query would move the authority of the absolute request
// target a proxy reads is refused before it reaches the proxy.
func TestRequestTargetCannotChangeAuthority(t *testing.T) {
	var got []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.RequestURI)
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	g := mustNew(t, Policy{
		Allow:            []string{proxy.URL, "http://allowed.example"},
		AllowedPrefixes:  loopback,
		Proxy:            proxy.URL,
		TrustProxyEgress: true,
	})
	c := client(t, g, nil)
	send := func(u *url.URL) error {
		req := newRequest(t, u)
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	for _, u := range []*url.URL{
		{Scheme: "http", Host: "allowed.example", Path: "@169.254.169.254/"},
		{Scheme: "http", Host: "allowed.example", Path: "@169.254.169.254/", RawPath: "@169.254.169.254/"},
		{Scheme: "http", Host: "allowed.example", Path: ":80@169.254.169.254/"},
		{Scheme: "http", Host: "allowed.example", Path: ".evil.example/"},
		{Scheme: "http", Host: "allowed.example", Path: "*"},
		{Scheme: "http", Host: "allowed.example", Opaque: "//169.254.169.254/"},
	} {
		err := send(u)
		wantCode(t, err, CodeURLInvalid)
	}
	if len(got) != 0 {
		t.Fatalf("refused requests reached the proxy: %q", got)
	}
	// Ordinary paths and queries, including "@" after the first "/",
	// still work and keep the authority.
	for _, u := range []*url.URL{
		{Scheme: "http", Host: "allowed.example"},
		{Scheme: "http", Host: "allowed.example", Path: "/a@b/c", RawQuery: "x=@169.254.169.254"},
		{Scheme: "http", Host: "allowed.example", Path: "//169.254.169.254/"},
	} {
		if err := send(u); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	want := []string{"http://allowed.example/", "http://allowed.example/a@b/c?x=@169.254.169.254", "http://allowed.example//169.254.169.254/"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("proxy saw %q, want %q", got, want)
	}
}

func TestTransportRejectsTLSNextProto(t *testing.T) {
	g := mustNew(t, Policy{})
	custom := &http.Transport{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{
		"h2": func(string, *tls.Conn) http.RoundTripper { return http.DefaultTransport },
	}}
	_, err := g.Transport(custom)
	wantCode(t, err, CodeTransportInvalid)

	// An empty map only turns HTTP/2 off.
	off := &http.Transport{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	if _, err := g.Transport(off); err != nil {
		t.Fatal(err)
	}
	// A transport whose HTTP/2 support net/http set up itself is fine.
	used := &http.Transport{ForceAttemptHTTP2: true}
	used.Clone() // initializes used.TLSNextProto with net/http's own h2
	if _, err := g.Transport(used); err != nil {
		t.Fatal(err)
	}
	//lint:ignore SA1019 the deprecated DialTLS must be refused too.
	_, err = g.Transport(&http.Transport{DialTLS: func(string, string) (net.Conn, error) { return nil, nil }})
	wantCode(t, err, CodeTransportInvalid)
}

func TestRoundTripRequestTargetLimit(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback})
	c := client(t, g, nil)
	_, err := get(t, c, srv.URL+"/"+strings.Repeat("a", MaxRequestTargetLen))
	wantCode(t, err, CodeURLInvalid)
	// Under the limit before escaping, over it after.
	_, err = get(t, c, srv.URL+"/"+strings.Repeat("%20", MaxRequestTargetLen/3))
	wantCode(t, err, CodeURLInvalid)
	if hits != 0 {
		t.Fatal("oversized request reached the server")
	}
}

// TestRoundTripErrorTypes checks the round tripper's documented errors:
// refusals are unwrapped *faults.Error values, other failures come from
// the wrapped transport unchanged.
func TestRoundTripErrorTypes(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
	quiet(srv)
	srv.StartTLS()
	defer srv.Close()
	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback})
	rt, err := g.Transport(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.(*guardedTransport).CloseIdleConnections()

	_, err = rt.RoundTrip(newRequest(t, mustParse(t, "https://evil.example/")))
	directFault(t, err)

	// Dial-time refusals by the Control hook, direct and for a proxy
	// connection, which net/http wraps, are returned unwrapped too.
	plain := httptest.NewServer(http.HandlerFunc(hello))
	defer plain.Close()
	port := strconv.Itoa(plain.Listener.Addr().(*net.TCPAddr).Port)
	byName := "http://localhost:" + port
	for _, p := range []Policy{
		{Allow: []string{byName}},
		{Allow: []string{byName, "http://target.example"}, Proxy: byName, TrustProxyEgress: true},
	} {
		target := byName + "/"
		if p.Proxy != "" {
			target = "http://target.example/"
		}
		g := mustNew(t, p)
		rt, err := g.Transport(nil)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Client{Transport: rt}
		_, err = rt.RoundTrip(newRequest(t, mustParse(t, target)))
		directFault(t, err)
		wantCode(t, err, CodeAddressBlocked)

		// http.Client adds its *url.Error around it, and only that.
		_, err = get(t, c, target)
		var ue *url.Error
		if !errors.As(err, &ue) {
			t.Fatalf("client error %T", err)
		}
		directFault(t, ue.Err)
		c.CloseIdleConnections()
	}
	// No roots for the test certificate: a TLS failure, not a refusal.
	_, err = rt.RoundTrip(newRequest(t, mustParse(t, srv.URL)))
	if err == nil {
		t.Fatal("want a certificate error")
	}
	if _, ok := faults.As(err); ok {
		t.Fatalf("TLS failure classified as a refusal: %v", err)
	}
}

// TestSessionCacheNotShared checks that the guarded transport keeps its
// own TLS session cache. crypto/tls (Go 1.27) re-checks a resumed session
// against the current RootCAs and evicts it from the cache when that
// fails, so a shared cache would let the guarded transport evict the
// base's sessions, and let each side fill the other's cache.
func TestSessionCacheNotShared(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(hello))
	quiet(srv)
	srv.StartTLS()
	defer srv.Close()
	trusted := x509.NewCertPool()
	trusted.AddCert(srv.Certificate())
	cache := tls.NewLRUClientSessionCache(8)

	// fetch makes a request on a new connection and reports whether the
	// TLS session was resumed.
	fetch := func(rt http.RoundTripper) (bool, error) {
		req := newRequest(t, mustParse(t, srv.URL))
		req.Close = true
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return false, err
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.TLS.DidResume, nil
	}
	trustedBase := func() *http.Transport {
		return &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trusted, ClientSessionCache: cache}}
	}

	// A client that trusts the server fills the shared cache.
	for range 2 {
		if _, err := fetch(trustedBase()); err != nil {
			t.Fatal(err)
		}
	}
	if resumed, err := fetch(trustedBase()); err != nil || !resumed {
		t.Fatalf("test setup: the shared cache did not resume a session (%v)", err)
	}

	// A guarded transport built on a base sharing that cache, whose
	// policy's root pool does not trust the server (every httptest server
	// uses the same certificate, so an empty pool stands in for an
	// unrelated root), must not resume, and must not touch the cache.
	g := mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback, TLS: TLSPolicy{RootCAs: x509.NewCertPool()}})
	base := &http.Transport{TLSClientConfig: &tls.Config{ClientSessionCache: cache}}
	rt, err := g.Transport(base)
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.(*guardedTransport).t.TLSClientConfig.ClientSessionCache; got == nil || got == cache {
		t.Fatal("guarded transport shares the base's session cache, or has none")
	}
	if _, err := fetch(rt); err == nil {
		t.Fatal("handshake succeeded without a root the policy trusts")
	}
	if resumed, err := fetch(trustedBase()); err != nil || !resumed {
		t.Fatalf("the guarded transport evicted the base's cached session (resumed=%v, %v)", resumed, err)
	}

	// With a trusted policy root, the guarded transport resumes the
	// sessions it verified itself, from its own cache.
	g = mustNew(t, Policy{Allow: []string{srv.URL}, AllowedPrefixes: loopback, TLS: TLSPolicy{RootCAs: trusted}})
	rt, err = g.Transport(base)
	if err != nil {
		t.Fatal(err)
	}
	if resumed, err := fetch(rt); err != nil || resumed {
		t.Fatalf("first guarded connection: resumed=%v, %v", resumed, err)
	}
	if resumed, err := fetch(rt); err != nil || !resumed {
		t.Fatalf("second guarded connection: resumed=%v, %v", resumed, err)
	}
}
