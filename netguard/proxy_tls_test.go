package netguard

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testCA is a throwaway certificate authority with one leaf certificate
// for 127.0.0.1 and localhost.
type testCA struct {
	cert *x509.Certificate
	leaf tls.Certificate
}

func newTestCA(t *testing.T, name string) testCA {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	now := time.Now()
	caKey := key()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name + " test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey := key()
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     []string{"localhost"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert: caCert, leaf: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}
}

func poolOf(cas ...testCA) *x509.CertPool {
	p := x509.NewCertPool()
	for _, ca := range cas {
		p.AddCert(ca.cert)
	}
	return p
}

// tlsServer starts an httptest TLS server presenting ca's leaf, limited
// to maxVersion when it is not 0.
func tlsServer(t *testing.T, ca testCA, maxVersion uint16, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	quiet(srv)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}, MaxVersion: maxVersion}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// connectProxy handles CONNECT by splicing to the requested address and
// counts the tunnels it opened. It answers anything else with 405.
type connectProxy struct{ tunnels atomic.Int32 }

func (p *connectProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	upstream, err := net.Dial("tcp", r.Host)
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	p.tunnels.Add(1)
	io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() {
		io.Copy(upstream, buf) // buf holds anything already read from client
		upstream.(*net.TCPConn).CloseWrite()
	}()
	go func() {
		io.Copy(client, upstream)
		client.Close()
		upstream.Close()
	}()
}

func isUnknownAuthority(err error) bool {
	var ua x509.UnknownAuthorityError
	return errors.As(err, &ua)
}

// isProtocolVersion reports whether the server answered with a
// protocol_version alert, which crypto/tls returns as a "remote error".
func isProtocolVersion(err error) bool {
	// net/http may wrap it in another *net.OpError ("proxyconnect").
	for err != nil {
		var op *net.OpError
		if !errors.As(err, &op) {
			return false
		}
		if op.Op == "remote error" {
			return strings.Contains(op.Err.Error(), "protocol version not supported")
		}
		err = op.Err
	}
	return false
}

// TestProxyTLSPaths covers the TLS handshakes that only happen with a
// proxy: TLS to an https proxy itself, TLS to an https target through a
// CONNECT tunnel, and both at once. Each must use the policy's roots and
// minimum version. The proxy and the target have certificates from
// different CAs.
func TestProxyTLSPaths(t *testing.T) {
	proxyCA, targetCA := newTestCA(t, "proxy"), newTestCA(t, "target")
	target := tlsServer(t, targetCA, 0, http.HandlerFunc(hello))
	oldTarget := tlsServer(t, targetCA, tls.VersionTLS12, http.HandlerFunc(hello))

	type proxyKind struct {
		name       string
		https      bool
		maxVersion uint16
	}
	type tc struct {
		name   string
		proxy  proxyKind
		target *httptest.Server
		roots  *x509.CertPool
		minTLS uint16
		check  func(error) bool // nil: the request must succeed
		// tunnel: whether the target handshake ran through a tunnel,
		// so the proxy must have opened one.
		tunnel bool
	}
	plainProxy := proxyKind{name: "http proxy"}
	httpsProxy := proxyKind{name: "https proxy", https: true}
	oldProxy := proxyKind{name: "https proxy, TLS 1.2 only", https: true, maxVersion: tls.VersionTLS12}
	all := poolOf(proxyCA, targetCA)
	for _, tt := range []tc{
		// (1) TLS to an https proxy.
		{"https target via https proxy accepted", httpsProxy, target, all, 0, nil, true},
		{"https proxy cert not trusted", httpsProxy, target, poolOf(targetCA), 0, isUnknownAuthority, false},
		{"https proxy below MinVersion", oldProxy, target, all, tls.VersionTLS13, isProtocolVersion, false},
		// (2) An https target through a plain CONNECT proxy.
		{"target via http proxy accepted", plainProxy, target, all, 0, nil, true},
		{"target via http proxy cert not trusted", plainProxy, target, poolOf(proxyCA), 0, isUnknownAuthority, true},
		{"target via http proxy below MinVersion", plainProxy, oldTarget, all, tls.VersionTLS13, isProtocolVersion, true},
		// (3) An https target through an https proxy.
		{"target via https proxy cert not trusted", httpsProxy, target, poolOf(proxyCA), 0, isUnknownAuthority, true},
		{"target via https proxy below MinVersion", httpsProxy, oldTarget, all, tls.VersionTLS13, isProtocolVersion, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cp := &connectProxy{}
			var proxy *httptest.Server
			if tt.proxy.https {
				proxy = tlsServer(t, proxyCA, tt.proxy.maxVersion, cp)
			} else {
				proxy = httptest.NewServer(cp)
				t.Cleanup(proxy.Close)
			}
			g := mustNew(t, Policy{
				Allow:            []string{proxy.URL, tt.target.URL},
				AllowedPrefixes:  []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
				Proxy:            proxy.URL,
				TrustProxyEgress: true,
				TLS:              TLSPolicy{RootCAs: tt.roots, MinVersion: tt.minTLS},
			})
			body, err := get(t, client(t, g, nil), tt.target.URL)
			if tt.check == nil {
				if err != nil || body != "hello" {
					t.Fatalf("got %q, %v", body, err)
				}
			} else if err == nil || !tt.check(err) {
				t.Fatalf("want a TLS refusal, got %v", err)
			}
			if got := cp.tunnels.Load() > 0; got != tt.tunnel {
				t.Fatalf("tunnel opened = %v, want %v", got, tt.tunnel)
			}
		})
	}
}
