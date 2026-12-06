package netguard_test

import (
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
