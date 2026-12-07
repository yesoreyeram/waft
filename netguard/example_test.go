package netguard_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/netguard"
)

func Example() {
	g, err := netguard.New(netguard.Policy{
		Allow: []string{"https://api.example.com", "https://*.example.org"},
	})
	if err != nil {
		panic(err)
	}
	for _, raw := range []string{
		"https://api.example.com/v1/items",
		"https://eu.example.org/",
		"https://example.org/",
		"http://api.example.com/",
		"https://api.example.com:8443/",
		"https://169.254.169.254/latest/meta-data/",
		"https://user:secret@api.example.com/",
		"https://2130706433/",
	} {
		u, _ := url.Parse(raw)
		if err := g.CheckURL(u); err != nil {
			fmt.Println(faults.CodeOf(err))
			continue
		}
		fmt.Println("allowed")
	}
	// Output:
	// allowed
	// allowed
	// netguard.host_denied
	// netguard.scheme_denied
	// netguard.port_denied
	// netguard.address_blocked
	// netguard.userinfo_denied
	// netguard.url_invalid
}

// An HTTP client that can reach only the allowed origin. The test server
// listens on loopback, which is blocked unless opted in explicitly.
func ExampleGuard_Transport() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "hello")
	}))
	defer srv.Close()

	g, err := netguard.New(netguard.Policy{
		Allow:           []string{srv.URL},
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
	})
	if err != nil {
		panic(err)
	}
	transport, err := g.Transport(nil)
	if err != nil {
		panic(err)
	}
	client := &http.Client{Transport: transport, CheckRedirect: g.CheckRedirect}
	defer client.CloseIdleConnections()

	resp, err := client.Get(srv.URL)
	if err != nil {
		panic(err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	fmt.Println(string(body))

	_, err = client.Get("http://localhost:1/")
	fmt.Println(faults.CodeOf(err))
	// Output:
	// hello
	// netguard.host_denied
}

// Cloud metadata endpoints are refused with netguard.address_blocked
// whatever the allow list says, in IPv4 and IPv6 form, when checking a
// URL, when sending a request and when dialing. An allow rule naming one
// is rejected by New: no AllowedPrefixes entry can lift the block. (A
// host name that resolves to one is refused at dial time with the same
// code.) The README shows this example; a test keeps the two in step.
func Example_metadataEndpoints() {
	// readme:begin
	g, err := netguard.New(netguard.Policy{
		Allow: []string{"https://api.example.com"},
	})
	if err != nil {
		panic(err)
	}
	transport, err := g.Transport(nil)
	if err != nil {
		panic(err)
	}
	client := &http.Client{Transport: transport, CheckRedirect: g.CheckRedirect}

	_, err = client.Get("http://169.254.169.254/latest/meta-data/")
	fmt.Println(faults.CodeOf(err))

	for _, raw := range []string{
		"http://169.254.169.254/",
		"http://[fd00:ec2::254]/",
		"http://[::ffff:169.254.169.254]/",
		"http://[64:ff9b::a9fe:a9fe]/",
	} {
		u, _ := url.Parse(raw)
		fmt.Println(faults.CodeOf(g.CheckURL(u)))
	}

	_, err = g.DialContext(context.Background(), "tcp", "169.254.169.254:80")
	fmt.Println(faults.CodeOf(err))

	// Even an explicit rule with a prefix covering it cannot allow it.
	_, err = netguard.New(netguard.Policy{
		Allow:           []string{"http://169.254.169.254"},
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")},
	})
	fmt.Println(faults.CodeOf(err))
	// readme:end

	// Output:
	// netguard.address_blocked
	// netguard.address_blocked
	// netguard.address_blocked
	// netguard.address_blocked
	// netguard.address_blocked
	// netguard.address_blocked
	// netguard.policy_invalid
}
