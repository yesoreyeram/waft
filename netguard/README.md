# `netguard`

Makes outbound network access safe. A deny-by-default allow list decides which destinations a program may call. The address each connection really goes to is checked at dial time, which blocks server-side request forgery (SSRF), including cloud metadata endpoints such as `169.254.169.254`. It also sets the TLS policy.

## When to use

- A connector or workflow node calls URLs that come from a manifest or from user input.
- You need an HTTP client that refuses destinations outside an explicit list.
- You want redirects checked against the same list, not followed blindly.

## Example

```go
g, err := netguard.New(netguard.Policy{
	Allow: []string{"https://api.example.com", "https://*.example.org"},
})
if err != nil {
	return err
}

u, _ := url.Parse("https://169.254.169.254/latest/meta-data/")
if err := g.CheckURL(u); err != nil {
	fmt.Println(faults.CodeOf(err)) // netguard.address_blocked
}

transport, _ := g.Transport(nil)
client := &http.Client{Transport: transport, CheckRedirect: g.CheckRedirect}
resp, err := client.Get("https://api.example.com/v1/items")
```

To reach an on-premises service on a private range, list its range in `AllowedPrefixes` (for example `10.20.0.0/16`). Cloud metadata addresses stay blocked whatever the prefixes say.

**Behind a proxy the address checks change.** With `Policy.Proxy` set, the proxy connects to the target, so the address checks apply to the proxy's address, not the target's. The target URL is still checked against `Allow`. Only IP-literal targets are address-checked by this package, and the proxy must enforce its own egress rules. A proxy also needs `TrustProxyEgress`. Treat the proxy as part of your egress policy, not as a substitute for it.

## Learn more

- `go doc github.com/yesoreyeram/waft/netguard` for the rule syntax and every error code.

## Cloud metadata and address checks

```go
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
```

Output:

```text
netguard.address_blocked
netguard.address_blocked
netguard.address_blocked
netguard.address_blocked
netguard.address_blocked
netguard.address_blocked
netguard.policy_invalid
```

## Redirects

```go
g, err := netguard.New(netguard.Policy{
	Allow: []string{"http://api.example.com", "http://localhost:8080"},
})
if err != nil {
	panic(err)
}
transport, err := g.Transport(nil)
if err != nil {
	panic(err)
}
show := func(label string, err error) {
	if err == nil {
		fmt.Println(label, "passes")
		return
	}
	cause := "-"
	if fe, ok := faults.As(err); ok && fe.Cause != nil {
		cause = faults.CodeOf(fe.Cause)
	}
	fmt.Println(label, faults.CodeOf(err), cause)
}

// CheckRedirect, before any connection.
from, _ := http.NewRequest(http.MethodGet, "http://api.example.com/", nil)
for _, target := range []string{
	"http://evil.example/",   // not on the allow list
	"http://10.0.0.1/",       // IP literal in a blocked range
	"http://localhost:8080/", // allowed name: no DNS lookup here
} {
	to, _ := http.NewRequest(http.MethodGet, target, nil)
	show(target, g.CheckRedirect(to, []*http.Request{from}))
}

// localhost resolves to a loopback address, which the dialer refuses:
// as a first request, and as a redirect hop, which http.Client marks
// by setting Response.
for _, hop := range []bool{false, true} {
	req, _ := http.NewRequest(http.MethodGet, "http://localhost:8080/", nil)
	label := "first request:"
	if hop {
		req.Response = &http.Response{StatusCode: http.StatusFound}
		label = "redirect hop:"
	}
	_, err := transport.RoundTrip(req)
	show(label, err)
}
```

Output:

```text
http://evil.example/ netguard.redirect_denied netguard.host_denied
http://10.0.0.1/ netguard.redirect_denied netguard.address_blocked
http://localhost:8080/ passes
first request: netguard.address_blocked -
redirect hop: netguard.redirect_denied netguard.address_blocked
```
