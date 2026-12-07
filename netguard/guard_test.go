package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

func mustNew(t testing.TB, p Policy, opts ...Option) *Guard {
	t.Helper()
	g, err := New(p, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

func wantCode(t testing.TB, err error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("got nil error, want %s", code)
	}
	if got := faults.CodeOf(err); got != code {
		t.Fatalf("code = %s, want %s (%v)", got, code, err)
	}
}

func TestCodes(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Codes() {
		if err := faults.ValidateCode(c); err != nil {
			t.Errorf("%s: %v", c, err)
		}
		if !strings.HasPrefix(c, "netguard.") {
			t.Errorf("%s: wrong namespace", c)
		}
		if seen[c] {
			t.Errorf("%s: duplicate", c)
		}
		seen[c] = true
		err := newError(c, "x")
		want := faults.Policy
		if c == CodePolicyInvalid || c == CodeTransportInvalid {
			want = faults.Invalid
		}
		if faults.CategoryOf(err) != want {
			t.Errorf("%s: category %s, want %s", c, faults.CategoryOf(err), want)
		}
		if faults.PublicMessage(err) == "" || strings.Contains(faults.PublicMessage(err), "x") {
			t.Errorf("%s: bad public message %q", c, faults.PublicMessage(err))
		}
	}
}

func TestParseRule(t *testing.T) {
	tests := []struct {
		in       string
		ok       bool
		scheme   string
		host     string
		wildcard bool
		port     uint16
	}{
		{"https://api.example.com", true, "https", "api.example.com", false, 443},
		{"http://api.example.com", true, "http", "api.example.com", false, 80},
		{"HTTPS://API.Example.COM./", true, "https", "api.example.com", false, 443},
		{"https://api.example.com:8443", true, "https", "api.example.com", false, 8443},
		{"https://*.example.com", true, "https", "example.com", true, 443},
		{"http://10.1.2.3:8080", true, "http", "10.1.2.3", false, 8080},
		{"https://[2001:db8::1]:443", true, "https", "2001:db8::1", false, 443},
		{"http://localhost", true, "http", "localhost", false, 80},
		{"https://xn--bcher-kva.example", true, "https", "xn--bcher-kva.example", false, 443},

		{"", false, "", "", false, 0},
		{"api.example.com", false, "", "", false, 0},
		{"ftp://example.com", false, "", "", false, 0},
		{"https://", false, "", "", false, 0},
		{"https://example.com/path", false, "", "", false, 0},
		{"https://example.com?q", false, "", "", false, 0},
		{"https://example.com#f", false, "", "", false, 0},
		{"https://user:pw@example.com", false, "", "", false, 0},
		{"https://ex%61mple.com", false, "", "", false, 0},
		{"https://example.com:", false, "", "", false, 0},
		{"https://example.com:0", false, "", "", false, 0},
		{"https://example.com:65536", false, "", "", false, 0},
		{"https://example.com:+1", false, "", "", false, 0},
		{"https://*.com", false, "", "", false, 0},
		{"https://*", false, "", "", false, 0},
		{"https://a.*.example.com", false, "", "", false, 0},
		{"https://*.10.0.0.1", false, "", "", false, 0},
		{"https://*.[::1]", false, "", "", false, 0},
		{"https://bücher.example", false, "", "", false, 0},
		{"https://ex_ample.com", false, "", "", false, 0},
		{"https://-example.com", false, "", "", false, 0},
		{"https://example-.com", false, "", "", false, 0},
		{"https://example..com", false, "", "", false, 0},
		{"https://example.com..", false, "", "", false, 0},
		{"https://127.1", false, "", "", false, 0},
		{"https://2130706433", false, "", "", false, 0},
		{"https://0x7f.1", false, "", "", false, 0},
		{"https://1.2.3.4.", false, "", "", false, 0},
		{"https://[fe80::1%25en0]", false, "", "", false, 0},
		{"https://[::ffff:10.0.0.1]", false, "", "", false, 0},
		{"https://[1.2.3.4]", false, "", "", false, 0},
		{"https://[::1", false, "", "", false, 0},
		{"https://[::1]x", false, "", "", false, 0},
		{"https://::1", false, "", "", false, 0},
		{"https://" + strings.Repeat("a", 64) + ".com", false, "", "", false, 0},
		{"https://" + strings.Repeat("a.", 150) + "com", false, "", "", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			r, reason := parseRule(tt.in)
			if (reason == "") != tt.ok {
				t.Fatalf("parseRule(%q) reason=%q, want ok=%v", tt.in, reason, tt.ok)
			}
			if !tt.ok {
				return
			}
			if r.scheme != tt.scheme || r.host.String() != tt.host || r.wildcard != tt.wildcard || r.port != tt.port {
				t.Fatalf("parseRule(%q) = %+v", tt.in, r)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	pool := x509.NewCertPool()
	tests := []struct {
		name string
		p    Policy
	}{
		{"bad rule", Policy{Allow: []string{"ftp://x.example"}}},
		{"blocked IP rule", Policy{Allow: []string{"http://10.0.0.1"}}},
		{"metadata IP rule", Policy{Allow: []string{"http://169.254.169.254"}, AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")}}},
		{"too many rules", Policy{Allow: make([]string, MaxRules+1)}},
		{"too many prefixes", Policy{AllowedPrefixes: make([]netip.Prefix, MaxAllowedPrefixes+1)}},
		{"invalid prefix", Policy{AllowedPrefixes: []netip.Prefix{{}}}},
		{"host bits", Policy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/8")}}},
		{"zero bits", Policy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}},
		{"mapped prefix", Policy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("::ffff:10.0.0.0/104")}}},
		{"redirects negative", Policy{MaxRedirects: -2}},
		{"redirects large", Policy{MaxRedirects: MaxRedirectsLimit + 1}},
		{"dial timeout", Policy{DialTimeout: -1}},
		{"tls version", Policy{TLS: TLSPolicy{MinVersion: tls.VersionTLS11}}},
		{"proxy unparsable", Policy{Proxy: "http://%zz", TrustProxyEgress: true}},
		{"proxy scheme", Policy{Proxy: "socks5://proxy.example:1080", TrustProxyEgress: true, Allow: []string{"http://proxy.example:1080"}}},
		{"proxy path", Policy{Proxy: "http://proxy.example:3128/x", TrustProxyEgress: true, Allow: []string{"http://proxy.example:3128"}}},
		{"proxy query", Policy{Proxy: "http://proxy.example:3128?secret=1", TrustProxyEgress: true, Allow: []string{"http://proxy.example:3128"}}},
		{"proxy not allowed", Policy{Proxy: "http://user:hunter2@proxy.example:3128", TrustProxyEgress: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.p)
			wantCode(t, err, CodePolicyInvalid)
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaks secret: %v", err)
			}
		})
	}

	// Valid policies.
	for _, p := range []Policy{
		{},
		{MaxRedirects: NoRedirects},
		{MaxRedirects: MaxRedirectsLimit},
		{TLS: TLSPolicy{MinVersion: tls.VersionTLS13, RootCAs: pool}},
		{Allow: []string{"http://10.0.0.1"}, AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}},
		{Allow: []string{"http://proxy.example:3128"}, Proxy: "http://user:pw@proxy.example:3128/", TrustProxyEgress: true},
	} {
		if _, err := New(p, nil); err != nil {
			t.Errorf("New(%+v): %v", p, err)
		}
	}
}

func TestCheckAddr(t *testing.T) {
	g := mustNew(t, Policy{})
	onPrem := mustNew(t, Policy{AllowedPrefixes: []netip.Prefix{
		netip.MustParsePrefix("10.20.0.0/16"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fd00::/8"),
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("2002:a14::/32"),
	}})
	tests := []struct {
		addr    string
		blocked bool
		onPrem  bool // blocked with onPrem
	}{
		{"8.8.8.8", false, false},
		{"1.1.1.1", false, false},
		{"2606:4700:4700::1111", false, false},
		{"0.0.0.0", true, true},
		{"0.1.2.3", true, true},
		{"10.0.0.1", true, true},
		{"10.20.1.1", true, false},
		{"100.64.0.1", true, true},
		{"100.127.255.255", true, true},
		{"100.128.0.0", false, false},
		{"127.0.0.1", true, false},
		{"127.255.255.254", true, false},
		{"169.254.1.1", true, false},
		{"169.254.169.254", true, true},
		{"169.254.170.2", true, true},
		{"100.100.100.200", true, true},
		{"168.63.129.16", true, true},
		{"172.16.0.1", true, true},
		{"172.31.255.255", true, true},
		{"172.32.0.0", false, false},
		{"192.168.1.1", true, true},
		{"192.0.0.192", true, true},
		{"192.0.2.1", true, true},
		{"198.18.0.1", true, true},
		{"224.0.0.1", true, true},
		{"239.255.255.255", true, true},
		{"255.255.255.255", true, true},
		{"240.0.0.1", true, true},
		{"::", true, true},
		{"::1", true, true},
		{"::ffff:127.0.0.1", true, false},
		{"::ffff:10.0.0.1", true, true},
		{"::ffff:169.254.169.254", true, true},
		{"::ffff:8.8.8.8", false, false},
		{"::127.0.0.1", true, true},
		{"::8.8.8.8", true, true},
		{"::ffff:0:7f00:1", true, true},
		{"64:ff9b::8.8.8.8", false, false},
		{"64:ff9b::127.0.0.1", true, true},
		{"64:ff9b::169.254.169.254", true, true},
		{"64:ff9b:1::1", true, true},
		{"2002:808:808::1", false, false},
		{"2002:7f00:1::1", true, true},
		{"2002:a14:101::1", true, false},  // 6to4 of 10.20.1.1, the IPv6 range is allowed
		{"::ffff:10.20.1.1", true, false}, // IPv4-mapped: the IPv4 prefix counts
		{"64:ff9b::a14:101", true, true},  // NAT64 of 10.20.1.1: the IPv4 prefix does not count
		{"2002:a15:101::1", true, true},   // 6to4 of 10.21.1.1, outside both prefixes
		{"2002:a9fe:a9fe::1", true, true},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", true, true},
		{"2001:db8::1", true, true},
		{"3fff::1", true, true},
		{"100::1", true, true},
		{"fc00::1", true, true},
		{"fd00::1", true, false},
		{"fd00:ec2::254", true, true},
		{"fd00:ec2::23", true, true},
		{"fe80::1", true, true},
		{"fec0::1", true, true},
		{"ff02::1", true, true},
		{"4000::1", true, true},
		{"fe80::1%eth0", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			a := netip.MustParseAddr(tt.addr)
			check := func(g *Guard, blocked bool) {
				t.Helper()
				err := g.CheckAddr(a)
				if blocked {
					wantCode(t, err, CodeAddressBlocked)
				} else {
					wantCode(t, err, "")
				}
			}
			check(g, tt.blocked)
			check(onPrem, tt.onPrem)
		})
	}
	wantCode(t, g.CheckAddr(netip.Addr{}), CodeAddressBlocked)
}

func TestCheckURL(t *testing.T) {
	g := mustNew(t, Policy{
		Allow: []string{
			"https://api.example.com",
			"http://api.example.com:8080",
			"https://*.example.org",
			"https://[2606:4700:4700::1111]",
			"https://1.1.1.1:8443",
			"http://10.20.0.5",
		},
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")},
	})
	tests := []struct {
		url  string
		code string
	}{
		{"https://api.example.com/v1?x=1", ""},
		{"https://API.EXAMPLE.COM./", ""},
		{"https://api.example.com:443/", ""},
		{"https://api.example.com:0443/", ""},
		{"https://api.example.com:/", ""},
		{"HTTPS://api.example.com/", ""},
		{"http://api.example.com:8080/", ""},
		{"https://a.example.org/", ""},
		{"https://a.b.example.org/", ""},
		{"https://[2606:4700:4700::1111]/", ""},
		{"https://1.1.1.1:8443/", ""},
		{"http://10.20.0.5/", ""},

		{"https://example.org/", CodeHostDenied},
		{"https://evil.com/", CodeHostDenied},
		{"https://api.example.com.evil.com/", CodeHostDenied},
		{"https://xexample.org/", CodeHostDenied},
		{"https://api.example.com@evil.com/", CodeUserinfoDenied},
		{"https://user:secret@api.example.com/", CodeUserinfoDenied},
		{"http://api.example.com/", CodePortDenied},
		{"https://api.example.com:8080/", CodePortDenied},
		{"https://1.1.1.1/", CodePortDenied},
		{"http://1.1.1.1:8443/", CodeSchemeDenied},
		{"ftp://api.example.com/", CodeSchemeDenied},
		{"file:///etc/passwd", CodeSchemeDenied},
		{"gopher://x/", CodeSchemeDenied},
		{"//api.example.com/", CodeSchemeDenied},
		{"https:api.example.com", CodeURLInvalid},
		{"https:///path", CodeURLInvalid},
		{"https://127.1/", CodeURLInvalid},
		{"https://2130706433/", CodeURLInvalid},
		{"https://0x7f.1/", CodeURLInvalid},
		{"https://1.2.3.4./", CodeURLInvalid},
		{"https://。example.org/", CodeURLInvalid},
		{"https://ex_ample.org/", CodeURLInvalid},
		{"https://[fe80::1%25en0]/", CodeURLInvalid},
		{"https://127.0.0.1/", CodeAddressBlocked},
		{"https://[::1]/", CodeAddressBlocked},
		{"https://[::ffff:127.0.0.1]/", CodeAddressBlocked},
		{"https://169.254.169.254/", CodeAddressBlocked},
		{"https://[fd00:ec2::254]/", CodeAddressBlocked},
		{"http://10.20.0.6/", CodeHostDenied},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			u, err := url.Parse(tt.url)
			if err != nil {
				t.Fatal(err)
			}
			wantCode(t, g.CheckURL(u), tt.code)
		})
	}

	// Hand-built URLs that url.Parse would not produce.
	for _, tt := range []struct {
		name string
		u    *url.URL
		code string
	}{
		{"nil", nil, CodeURLInvalid},
		{"bad port", &url.URL{Scheme: "https", Host: "api.example.com:x"}, CodeURLInvalid},
		{"port zero", &url.URL{Scheme: "https", Host: "api.example.com:0"}, CodeURLInvalid},
		{"unbracketed v6", &url.URL{Scheme: "https", Host: "::1"}, CodeURLInvalid},
		{"unclosed bracket", &url.URL{Scheme: "https", Host: "[::1"}, CodeURLInvalid},
		{"junk after bracket", &url.URL{Scheme: "https", Host: "[::1]x"}, CodeURLInvalid},
		{"space", &url.URL{Scheme: "https", Host: "api.example.com "}, CodeURLInvalid},
		{"long scheme", &url.URL{Scheme: strings.Repeat("x", 40), Host: "a.example"}, CodeSchemeDenied},
		{"odd scheme", &url.URL{Scheme: "a b", Host: "a.example"}, CodeSchemeDenied},
		{"empty scheme", &url.URL{Host: "a.example"}, CodeSchemeDenied},
		{"non-ASCII fold", &url.URL{Scheme: "httpſ", Host: "api.example.com"}, CodeSchemeDenied},
		{"long host", &url.URL{Scheme: "https", Host: strings.Repeat("a", 300)}, CodeURLInvalid},
		{"path without slash", &url.URL{Scheme: "https", Host: "api.example.com", Path: "@169.254.169.254/"}, CodeURLInvalid},
		{"asterisk path", &url.URL{Scheme: "https", Host: "api.example.com", Path: "*"}, CodeURLInvalid},
		{"raw path without slash", &url.URL{Scheme: "https", Host: "api.example.com", Path: "@x/", RawPath: "%40x/"}, CodeURLInvalid},
		{"slash path", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/@169.254.169.254/"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wantCode(t, g.CheckURL(tt.u), tt.code)
		})
	}
}

// TestNoSecretsInErrors checks that no error from CheckURL or
// CheckRedirect contains user information, paths, queries or fragments.
func TestNoSecretsInErrors(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com"}})
	for _, raw := range []string{
		"https://user:hunter2@api.example.com/p4th?token=hunter2#hunter2",
		"https://evil.example/p4th?token=hunter2#hunter2",
		"http://api.example.com/p4th?token=hunter2",
		"https://api.example.com:8443/p4th?token=hunter2",
		"https://127.0.0.1/p4th?token=hunter2",
		"https://127.1/p4th?token=hunter2",
		"ftp://hunter2@x/p4th",
		"hunter2://x/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		errs := []error{g.CheckURL(u)}
		req := newRequest(t, u)
		prev := newRequest(t, mustParse(t, "https://api.example.com/"))
		errs = append(errs, g.CheckRedirect(req, []*http.Request{prev}))
		for _, err := range errs {
			if err == nil {
				t.Fatalf("%s: want an error", raw)
			}
			text := err.Error()
			var fe *faults.Error
			if errors.As(err, &fe) {
				text += fe.Detail + faults.PublicMessage(err)
			}
			for _, secret := range []string{"hunter2", "p4th", "token"} {
				if strings.Contains(text, secret) {
					t.Errorf("%s: error contains %q: %s", raw, secret, text)
				}
			}
		}
	}
}

// TestFixedBlocksWinOverEmbeddings checks that no AllowedPrefixes entry
// lifts a fixed block (cloud metadata, 0.0.0.0/8) on an IPv4 address
// embedded in an IPv6 address, whatever the embedding.
func TestFixedBlocksWinOverEmbeddings(t *testing.T) {
	g := mustNew(t, Policy{AllowedPrefixes: []netip.Prefix{
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("168.63.0.0/16"),
		netip.MustParsePrefix("100.100.0.0/16"),
		netip.MustParsePrefix("fd00::/8"),
		netip.MustParsePrefix("::1/128"),
	}})
	for _, v4 := range []string{"169.254.169.254", "169.254.170.2", "168.63.129.16", "100.100.100.200", "0.0.0.0", "0.1.2.3"} {
		a := netip.MustParseAddr(v4).As4()
		embed := func(prefix string, at ...int) netip.Addr {
			b := netip.MustParseAddr(prefix).As16()
			for i, j := range at {
				b[j] = a[i]
			}
			return netip.AddrFrom16(b)
		}
		teredo := netip.MustParseAddr("2001:0:4136:e378:8000:63bf::").As16()
		for i := range 4 {
			teredo[12+i] = ^a[i]
		}
		teredoServer := netip.MustParseAddr("2001::8000:63bf:3fff:fdd2").As16()
		copy(teredoServer[4:8], a[:])
		for _, addr := range []netip.Addr{
			netip.AddrFrom16(netip.AddrFrom4(a).As16()), // IPv4-mapped
			embed("::", 12, 13, 14, 15),                 // IPv4-compatible
			embed("::ffff:0:0:0", 12, 13, 14, 15),       // IPv4-translated
			embed("64:ff9b::", 12, 13, 14, 15),          // NAT64
			embed("64:ff9b:1::", 6, 7, 9, 10),           // local-use NAT64 /48
			embed("64:ff9b:1::", 7, 9, 10, 11),          // /56
			embed("64:ff9b:1::", 9, 10, 11, 12),         // /64
			embed("64:ff9b:1::", 12, 13, 14, 15),        // /96
			embed("2002::", 2, 3, 4, 5),                 // 6to4
			netip.AddrFrom16(teredo),                    // Teredo client
			netip.AddrFrom16(teredoServer),              // Teredo server
		} {
			if err := g.CheckAddr(addr); faults.CodeOf(err) != CodeAddressBlocked {
				t.Errorf("%s (embedding %s) not blocked: %v", addr, v4, err)
			}
		}
	}
	// The allowances still work for addresses that embed nothing fixed.
	for _, s := range []string{"::1", "fd00::1", "64:ff9b::a00:1", "2002:a00:1::1", "169.254.1.1"} {
		if err := g.CheckAddr(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// TestCheckAddrOmitsZone checks that the caller-supplied zone of a
// rejected address never reaches the error.
func TestCheckAddrOmitsZone(t *testing.T) {
	g := mustNew(t, Policy{})
	addr := netip.MustParseAddr("2606:4700::1").WithZone("hunter2\nsecret")
	err := g.CheckAddr(addr)
	wantCode(t, err, CodeAddressBlocked)
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "\n") {
		t.Fatalf("error echoes the zone: %q", err)
	}
}

func TestProxyLengthLimit(t *testing.T) {
	long := "http://user:" + strings.Repeat("s", MaxProxyLen) + "@proxy.example:3128"
	_, err := New(Policy{Allow: []string{"http://proxy.example:3128"}, Proxy: long, TrustProxyEgress: true})
	wantCode(t, err, CodePolicyInvalid)
	if strings.Contains(err.Error(), "sss") {
		t.Fatal("error echoes the proxy URL")
	}
	ok := "http://user:" + strings.Repeat("s", MaxProxyLen-len("http://user:@proxy.example:3128")) + "@proxy.example:3128"
	if _, err := New(Policy{Allow: []string{"http://proxy.example:3128"}, Proxy: ok, TrustProxyEgress: true}); err != nil {
		t.Fatalf("proxy of exactly MaxProxyLen bytes: %v", err)
	}
}

func TestRequestTargetLimit(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com"}})
	const origin = "https://api.example.com"
	at := MaxRequestTargetLen - len(origin)
	for _, tt := range []struct {
		name string
		u    *url.URL
		code string
	}{
		{"path at limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/" + strings.Repeat("a", at-1)}, ""},
		{"path and query at limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/p", RawQuery: strings.Repeat("q", at-3)}, ""},
		{"path over limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/" + strings.Repeat("a", at)}, CodeURLInvalid},
		{"query over limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/p", RawQuery: strings.Repeat("q", at-2)}, CodeURLInvalid},
		// Only the serialized form is too long: CheckURL and the round
		// tripper refuse it, CheckRedirect leaves it to the round tripper.
		{"escaped path over limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/" + strings.Repeat(" ", at/3+1)}, CodeURLInvalid},
		{"raw path over limit", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/a", RawPath: "/" + strings.Repeat("a", MaxRequestTargetLen)}, CodeURLInvalid},
		{"huge path, allowed host", &url.URL{Scheme: "https", Host: "api.example.com", Path: "/" + strings.Repeat("a", 1<<20)}, CodeURLInvalid},
		{"huge path, denied host", &url.URL{Scheme: "https", Host: "evil.example", Path: "/" + strings.Repeat("a", 1<<20)}, CodeURLInvalid},
		{"huge query, denied host", &url.URL{Scheme: "https", Host: "evil.example", RawQuery: strings.Repeat("a", 1<<20)}, CodeURLInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := g.CheckURL(tt.u)
			wantCode(t, err, tt.code)
			if err != nil && strings.Contains(err.Error(), "aaaa") {
				t.Fatal("error echoes the path")
			}
			req := newRequest(t, tt.u)
			prev := newRequest(t, mustParse(t, origin+"/"))
			err = g.CheckRedirect(req, []*http.Request{prev})
			if tt.code == "" || strings.HasPrefix(tt.name, "escaped") {
				wantCode(t, err, "")
			} else {
				wantCode(t, err, CodeRedirectDenied)
			}
		})
	}
}

// TestRequestTargetLimitAllocations checks that refusing an oversized URL
// does work independent of its size: nothing is escaped or copied.
func TestRequestTargetLimitAllocations(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com"}})
	huge := "/" + strings.Repeat("a", 4<<20)
	for _, host := range []string{"api.example.com", "evil.example"} {
		u := &url.URL{Scheme: "https", Host: host, Path: huge, RawQuery: huge[1:]}
		req := newRequest(t, u)
		prev := newRequest(t, mustParse(t, "https://api.example.com/"))
		const runs = 20
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range runs {
			if g.CheckURL(u) == nil || g.CheckRedirect(req, []*http.Request{prev}) == nil {
				t.Fatal("oversized URL accepted")
			}
		}
		runtime.ReadMemStats(&after)
		if perCall := (after.TotalAlloc - before.TotalAlloc) / (2 * runs); perCall > 16<<10 {
			t.Fatalf("host %s: %d bytes allocated per check of a %d-byte URL", host, perCall, 2*len(huge))
		}
	}
}

// wantDetail checks the internal detail of a netguard error: it tells
// which check refused the input.
func wantDetail(t testing.TB, err error, code, detail string) {
	t.Helper()
	wantCode(t, err, code)
	if fe, _ := faults.As(err); fe == nil || fe.Detail != detail {
		t.Fatalf("detail = %v, want %q", err, detail)
	}
}

// TestOversizedAuthorityRejectedFirst checks that an over-long authority
// or dial address is refused by a length comparison before it is split,
// scanned or parsed, so the work does not depend on its size.
func TestOversizedAuthorityRejectedFirst(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com"}})
	huge := strings.Repeat("a", 1<<20)
	hosts := []string{
		huge,
		huge + ":443",
		"[" + huge + "]:443",
		"api.example.com:" + huge,
		strings.Repeat("a.", 1<<19) + "com",
		strings.Repeat(":", 1<<20),
	}
	for _, h := range hosts {
		u := &url.URL{Scheme: "https", Host: h, Path: "/"}
		wantDetail(t, g.CheckURL(u), CodeURLInvalid, "authority too long")
		req := newRequest(t, mustParse(t, "https://api.example.com/"))
		req.Host = h
		prev := newRequest(t, mustParse(t, "https://api.example.com/"))
		err := g.CheckRedirect(req, []*http.Request{prev})
		wantCode(t, err, CodeRedirectDenied)
		wantDetail(t, errorsUnwrapFaults(err), CodeURLInvalid, "authority too long")
		_, err = g.DialContext(t.Context(), "tcp", h)
		wantDetail(t, err, CodeURLInvalid, "dial address too long")
		wantDetail(t, g.control(t.Context(), "tcp4", h, nil), CodeAddressBlocked, "resolved address too long")
	}

	// Exactly at the bound is still parsed normally.
	name := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61) + "."
	at := name + ":00443"
	if len(at) != maxAuthorityLen-2 {
		t.Fatalf("test authority is %d bytes", len(at))
	}
	wantCode(t, g.CheckURL(&url.URL{Scheme: "https", Host: at}), CodeHostDenied)

	// Refusing is cheap whatever the size.
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const runs = 20
	for range runs {
		_ = g.CheckURL(&url.URL{Scheme: "https", Host: hosts[1]})
		_, _ = g.DialContext(t.Context(), "tcp", hosts[1])
	}
	runtime.ReadMemStats(&after)
	if perCall := (after.TotalAlloc - before.TotalAlloc) / (2 * runs); perCall > 4<<10 {
		t.Fatalf("%d bytes allocated per refusal", perCall)
	}
}

// TestNewAdviceForBlockedRules checks that New suggests AllowedPrefixes
// only for blocks that a prefix can lift.
func TestNewAdviceForBlockedRules(t *testing.T) {
	everything := []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("168.63.0.0/16"), netip.MustParsePrefix("fd00::/8"),
		netip.MustParsePrefix("64:ff9b::/96"),
	}
	for _, rule := range []string{
		"http://169.254.169.254", "http://0.0.0.1", "http://168.63.129.16",
		"http://[fd00:ec2::254]", "http://[64:ff9b::a9fe:a9fe]",
	} {
		for _, prefixes := range [][]netip.Prefix{nil, everything} {
			_, err := New(Policy{Allow: []string{rule}, AllowedPrefixes: prefixes})
			wantCode(t, err, CodePolicyInvalid)
			if fe, _ := faults.As(err); strings.Contains(fe.Detail, "AllowedPrefixes") || !strings.Contains(fe.Detail, "no policy can allow it") {
				t.Errorf("%s: misleading advice: %s", rule, fe.Detail)
			}
		}
	}
	_, err := New(Policy{Allow: []string{"http://10.0.0.1"}})
	if fe, _ := faults.As(err); fe == nil || !strings.Contains(fe.Detail, "add it to AllowedPrefixes") {
		t.Fatalf("liftable block: %v", err)
	}
	// Following that advice works.
	if _, err := New(Policy{Allow: []string{"http://10.0.0.1"}, AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}); err != nil {
		t.Fatal(err)
	}
}

// directFault checks that err is a *faults.Error itself, not wrapped, with
// a code of this package and the category the README lists.
func directFault(t testing.TB, err error) {
	t.Helper()
	fe, ok := err.(*faults.Error)
	if !ok {
		t.Fatalf("%T is not a *faults.Error: %v", err, err)
	}
	want := faults.Policy
	if fe.Code == CodePolicyInvalid || fe.Code == CodeTransportInvalid {
		want = faults.Invalid
	}
	if !slices.Contains(Codes(), fe.Code) || fe.Category != want {
		t.Fatalf("unexpected code or category: %v (%s)", fe, fe.Category)
	}
}

// TestDocumentedErrorTypes checks the error guarantees in the package
// documentation on every path a test can reach.
func TestDocumentedErrorTypes(t *testing.T) {
	g := mustNew(t, Policy{Allow: []string{"https://api.example.com", "http://localhost:1"}})
	ctx := t.Context()

	// New, Transport, CheckURL, CheckAddr and CheckRedirect: unwrapped.
	for _, p := range []Policy{
		{Allow: []string{"ftp://x"}}, {Allow: []string{"http://10.0.0.1"}}, {MaxRedirects: -5},
		{Proxy: "http://%zz"}, {Proxy: "http://proxy.example"}, {DialTimeout: -1},
		{AllowedPrefixes: []netip.Prefix{{}}}, {TLS: TLSPolicy{MinVersion: 1}},
	} {
		_, err := New(p)
		directFault(t, err)
	}
	for _, base := range []*http.Transport{
		{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		{DialTLSContext: func(context.Context, string, string) (net.Conn, error) { return nil, nil }},
		{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{"x": nil}},
	} {
		_, err := g.Transport(base)
		directFault(t, err)
	}
	for _, raw := range []string{
		"ftp://api.example.com/", "https://evil.example/", "http://api.example.com/", "https://api.example.com:1/",
		"https://u@api.example.com/", "https://127.0.0.1/", "https://127.1/", "https:opaque",
	} {
		directFault(t, g.CheckURL(mustParse(t, raw)))
	}
	directFault(t, g.CheckURL(nil))
	directFault(t, g.CheckAddr(netip.MustParseAddr("169.254.169.254")))
	directFault(t, g.CheckAddr(netip.Addr{}))
	prev := newRequest(t, mustParse(t, "https://api.example.com/"))
	directFault(t, g.CheckRedirect(newRequest(t, mustParse(t, "https://evil.example/")), []*http.Request{prev}))
	directFault(t, g.CheckRedirect(nil, []*http.Request{prev}))
	directFault(t, g.CheckRedirect(prev, make([]*http.Request, DefaultMaxRedirects+1)))

	// DialContext: refusals before dialing are unwrapped.
	for _, tt := range [][2]string{{"udp", "x:1"}, {"tcp", "nope"}, {"tcp", "evil.example:443"}, {"tcp", "10.0.0.1:443"}} {
		_, err := g.DialContext(ctx, tt[0], tt[1])
		directFault(t, err)
	}
	// A refusal by the Control hook, after resolution, is unwrapped too.
	_, err := g.DialContext(ctx, "tcp", "localhost:1")
	directFault(t, err)
	wantCode(t, err, CodeAddressBlocked)
	// Other dial failures are net's own errors, not refusals.
	open := mustNew(t, Policy{Allow: []string{"http://127.0.0.1:1"}, AllowedPrefixes: loopback})
	_, err = open.DialContext(ctx, "tcp", "127.0.0.1:1")
	if err == nil {
		t.Skip("something listens on 127.0.0.1:1")
	}
	if _, ok := faults.As(err); ok || faults.CodeOf(err) != faults.CodeUnknown {
		t.Fatalf("connection failure classified as a refusal: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = open.DialContext(canceled, "tcp", "127.0.0.1:1")
	if _, ok := faults.As(err); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled dial: %v", err)
	}
}

// TestFixedEndpoints checks that every cloud metadata, credentials and
// platform endpoint in the README table stays blocked with broad
// AllowedPrefixes covering it, in every IPv6 form that embeds it, and
// that New refuses a rule naming it with the right advice.
func TestFixedEndpoints(t *testing.T) {
	broad := []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("168.63.0.0/16"), netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("fd00::/8"), netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("2002::/16"),
	}
	g := mustNew(t, Policy{AllowedPrefixes: broad})
	endpoints := []string{
		"169.254.169.254", "169.254.169.252", "169.254.169.253", "169.254.169.123",
		"169.254.170.2", "169.254.170.23", "169.254.0.23", "100.100.100.200",
		"168.63.129.16", "192.0.0.192",
		"fd00:ec2::254", "fd00:ec2::253", "fd00:ec2::123", "fd00:ec2::23",
		"fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:a9fe:a9fe::1", "fe80::a9fe:a9fe",
	}
	for _, s := range endpoints {
		addr := netip.MustParseAddr(s)
		forms := []netip.Addr{addr}
		if addr.Is4() {
			a := addr.As4()
			nat64 := netip.MustParseAddr("64:ff9b::").As16()
			copy(nat64[12:], a[:])
			six := netip.MustParseAddr("2002::").As16()
			copy(six[2:6], a[:])
			forms = append(forms, netip.AddrFrom16(addr.As16()), netip.AddrFrom16(nat64), netip.AddrFrom16(six))
		}
		for _, f := range forms {
			if err := g.CheckAddr(f); faults.CodeOf(err) != CodeAddressBlocked {
				t.Errorf("%s (form of %s) not blocked with broad prefixes: %v", f, s, err)
			}
		}
		host := s
		if addr.Is6() {
			host = "[" + s + "]"
		}
		_, err := New(Policy{Allow: []string{"http://" + host}, AllowedPrefixes: broad})
		if fe, _ := faults.As(err); fe == nil || !strings.Contains(fe.Detail, "no policy can allow it") {
			t.Errorf("%s: New = %v", s, err)
		}
	}
	// Neighbours the broad prefixes cover stay reachable.
	for _, s := range []string{"169.254.20.10", "169.254.170.24", "fd00:ec2::252", "100.100.100.201", "192.0.0.193"} {
		if err := g.CheckAddr(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// TestREADMEExample checks that each code block in the README's examples
// is the body of an example function, whose output go test verifies, and
// that the README lists the same output.
func TestREADMEExample(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Example_metadataEndpoints", "Example_redirectCodes"} {
		t.Run(name, func(t *testing.T) {
			s := string(src)
			start := strings.Index(s, "\nfunc "+name+"() {\n")
			if start < 0 {
				t.Fatal("example not found")
			}
			s = s[start:]
			s = s[:strings.Index(s, "\n}\n")+2]
			begin, end := strings.Index(s, "// readme:begin\n"), strings.Index(s, "\t// readme:end")
			if begin < 0 || end < begin {
				t.Fatal("example markers not found")
			}
			var want []string
			for _, line := range strings.Split(strings.TrimRight(s[begin+len("// readme:begin\n"):end], "\n"), "\n") {
				want = append(want, strings.TrimPrefix(line, "\t"))
			}
			code := "```go\n" + strings.Join(want, "\n") + "\n```"
			if !strings.Contains(string(readme), code) {
				t.Errorf("README example differs from %s; copy it again:\n%s", name, code)
			}
			// "// Output:" must start its own comment group, or go test
			// compiles the example without running it.
			if !strings.Contains(s, "\t// readme:end\n\n\t// Output:\n") {
				t.Fatalf("%s: put a blank line between // readme:end and // Output:", name)
			}
			out := s[strings.Index(s, "\t// readme:end"):]
			out = out[strings.Index(out, "// Output:\n")+len("// Output:\n"):]
			out = out[:strings.Index(out, "\n}")]
			var lines []string
			for _, line := range strings.Split(out, "\n") {
				lines = append(lines, strings.TrimPrefix(strings.TrimSpace(line), "// "))
			}
			if text := "```text\n" + strings.Join(lines, "\n") + "\n```"; !strings.Contains(string(readme), text) {
				t.Errorf("README output of %s differs:\n%s", name, text)
			}
		})
	}
}
