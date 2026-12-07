package netguard

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

// checkHostInvariants checks what every accepted host satisfies.
func checkHostInvariants(t *testing.T, h host) {
	t.Helper()
	if h.addr.IsValid() {
		if h.name != "" || h.addr.Zone() != "" {
			t.Fatalf("bad IP host %+v", h)
		}
		return
	}
	if h.name == "" || len(h.name) > maxHostLen || strings.HasSuffix(h.name, ".") {
		t.Fatalf("bad host name %q", h.name)
	}
	for _, label := range strings.Split(h.name, ".") {
		if label == "" || len(label) > maxLabelLen || label[0] == '-' || label[len(label)-1] == '-' {
			t.Fatalf("bad label in %q", h.name)
		}
		for _, c := range []byte(label) {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				t.Fatalf("bad character in %q", h.name)
			}
		}
	}
	last := h.name[strings.LastIndexByte(h.name, '.')+1:]
	if last[0] < 'a' || last[0] > 'z' {
		t.Fatalf("numeric last label in %q", h.name)
	}
}

// FuzzParseRule checks the allow rule parser: it never panics, never
// echoes its input in the reason, and an accepted rule round-trips.
func FuzzParseRule(f *testing.F) {
	for _, s := range []string{
		"https://api.example.com", "http://*.example.com:8080/", "https://[2001:db8::1]:443",
		"http://10.0.0.1", "HTTPS://A.B.", "https://*.com", "https://127.1", "https://user@x.y",
		"https://[fe80::1%en0]", "https://x.y:0", "ftp://x.y", "https://bücher.de", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, reason := parseRule(s)
		if reason != "" {
			if len(s) >= 12 && strings.Contains(reason, s) {
				t.Fatalf("reason echoes input: %q", reason)
			}
			return
		}
		if r.scheme != "http" && r.scheme != "https" || r.port == 0 {
			t.Fatalf("bad rule %+v", r)
		}
		checkHostInvariants(t, r.host)
		if r.wildcard && (r.host.addr.IsValid() || !strings.Contains(r.host.name, ".")) {
			t.Fatalf("bad wildcard %+v", r)
		}
		formatted := r.scheme + "://"
		if r.wildcard {
			formatted += "*."
		}
		formatted += hostForDetail(r.host) + ":" + itoaPort(r.port)
		again, reason := parseRule(formatted)
		if reason != "" || again != r {
			t.Fatalf("round trip %q -> %q: %+v %q", s, formatted, again, reason)
		}
	})
}

func itoaPort(p uint16) string { return strconv.FormatUint(uint64(p), 10) }

// FuzzCheckURL checks URL checking: it never panics, errors are classified
// and never contain user information, path, query or fragment, and an
// accepted URL matches an allow rule.
func FuzzCheckURL(f *testing.F) {
	g, err := New(Policy{
		Allow:           []string{"https://api.example.com", "http://*.example.org:8080", "https://[2606:4700::1]", "http://10.1.2.3"},
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
	})
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		"https://api.example.com/", "http://a.example.org:8080", "https://[2606:4700::1]/", "http://10.1.2.3/",
		"https://127.0.0.1/", "https://[::ffff:127.0.0.1]/", "https://0x7f.1/", "http://2130706433/",
		"https://api.example.com@evil/", "https://API.EXAMPLE.COM./", "https://[fe80::1%25en0]/", "//x", "x:y",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		// Add marked secrets wherever a URL can carry them.
		u.User = nil
		u.Path, u.RawPath = "/SECRETPATH", ""
		u.RawQuery, u.Fragment = "q=SECRETQUERY", "SECRETFRAG"
		check := func(u *url.URL) error {
			err := g.CheckURL(u)
			if err == nil {
				return nil
			}
			fe, ok := faults.As(err)
			if !ok || !strings.HasPrefix(fe.Code, "netguard.") {
				t.Fatalf("unclassified error %v", err)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("error leaks a secret: %v", err)
			}
			return err
		}
		if err := check(u); err == nil {
			h, p, _ := splitHostPort(u.Host)
			parsed, reason := parseHost(h, true)
			if reason != "" {
				t.Fatalf("accepted invalid host %q", u.Host)
			}
			checkHostInvariants(t, parsed)
			if parsed.addr.IsValid() && g.CheckAddr(parsed.addr) != nil {
				t.Fatalf("accepted blocked address %s", parsed.addr)
			}
			matched := false
			for _, r := range g.rules {
				matched = matched || r.matchesHost(parsed)
			}
			if !matched {
				t.Fatalf("accepted unlisted host %q (port %q)", u.Host, p)
			}
		}
		u.User = url.UserPassword("SECRETUSER", "SECRETPASS")
		if check(u) == nil {
			t.Fatal("accepted a URL with user information")
		}
	})
}

// FuzzCheckAddr checks address classification for consistency across
// IPv4, IPv4-mapped, NAT64 and 6to4 forms.
func FuzzCheckAddr(f *testing.F) {
	g, err := New(Policy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte{127, 0, 0, 1})
	f.Add([]byte{169, 254, 169, 254})
	f.Add([]byte{8, 8, 8, 8})
	f.Add([]byte{10, 0, 0, 1})
	f.Add(netip.MustParseAddr("fd00:ec2::254").AsSlice())
	f.Add(netip.MustParseAddr("2606:4700::1").AsSlice())
	f.Fuzz(func(t *testing.T, b []byte) {
		addr, ok := netip.AddrFromSlice(b)
		if !ok {
			return
		}
		err := g.CheckAddr(addr)
		if err != nil && faults.CodeOf(err) != CodeAddressBlocked {
			t.Fatalf("unexpected code %v", err)
		}
		if !addr.Is4() {
			if err == nil && !addr.Is4In6() && !globalPrefix.Contains(addr) && !nat64Prefix.Contains(addr) && !g.allowed(addr) {
				t.Fatalf("allowed IPv6 outside 2000::/3: %s", addr)
			}
			return
		}
		blocked := err != nil
		mapped := netip.AddrFrom16(addr.As16())
		if (g.CheckAddr(mapped) != nil) != blocked {
			t.Fatalf("%s and %s classified differently", addr, mapped)
		}
		_, inTable := g.match(addr)
		v4 := addr.As4()
		nat64 := netip.MustParseAddr("64:ff9b::").As16()
		copy(nat64[12:], v4[:])
		if (g.CheckAddr(netip.AddrFrom16(nat64)) != nil) != inTable {
			t.Fatalf("NAT64 of %s classified wrongly", addr)
		}
		var six [16]byte
		six[0], six[1] = 0x20, 0x02
		copy(six[2:6], v4[:])
		if (g.CheckAddr(netip.AddrFrom16(six)) != nil) != inTable {
			t.Fatalf("6to4 of %s classified wrongly", addr)
		}
		if zoned := netip.AddrFrom16(addr.As16()).WithZone("eth0"); g.CheckAddr(zoned) == nil {
			t.Fatalf("allowed zoned %s", zoned)
		}
	})
}

// FuzzParseDialAddress checks the dial address parser: it never panics,
// errors are classified, and accepted hosts are normalized.
func FuzzParseDialAddress(f *testing.F) {
	for _, s := range []string{"example.com:443", "127.0.0.1:80", "[::1]:80", "::1:80", "[fe80::1%eth0]:80", "127.1:80", "x:0", ":80", "x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, port, err := parseDialAddress(s)
		if err != nil {
			if faults.CodeOf(err) != CodeURLInvalid {
				t.Fatalf("unexpected code %v", err)
			}
			return
		}
		if port == 0 {
			t.Fatal("accepted port 0")
		}
		checkHostInvariants(t, h)
	})
}

// FuzzRequestTarget checks that for every accepted URL the absolute
// request target net/http writes for a proxy names the checked host.
func FuzzRequestTarget(f *testing.F) {
	g, err := New(Policy{Allow: []string{"http://allowed.example", "http://*.example.org"}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add("allowed.example", "@169.254.169.254/", "", "")
	f.Add("allowed.example", "/a", "", "q=1")
	f.Add("a.example.org", "*", "", "")
	f.Add("allowed.example", "@x/", "%40x/", "")
	f.Fuzz(func(t *testing.T, host, path, rawPath, query string) {
		u := &url.URL{Scheme: "http", Host: host, Path: path, RawPath: rawPath, RawQuery: query}
		if g.CheckURL(u) != nil {
			return
		}
		v, err := url.Parse("http://" + u.Host + u.RequestURI())
		if err != nil || v.Host != u.Host || v.User != nil {
			t.Fatalf("accepted %#v, but the request target parses as %#v (%v)", u, v, err)
		}
	})
}
