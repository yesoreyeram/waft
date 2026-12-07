# netguard

Outbound network safety for every request Waft makes: a deny-by-default egress allow list, SSRF protection at connection time, and a TLS policy.

```sh
go get github.com/yesoreyeram/waft/netguard
```

Layer 1. Depends only on `faults` and the standard library.

## What it gives you

- `Policy` and `New(Policy, ...Option) (*Guard, error)`: the policy is validated once and the `Guard` is immutable and safe for concurrent use. The zero `Policy` denies everything.
- `Guard.Transport(base)`: an `http.RoundTripper` that wraps a clone of `base` (or a transport with the usual defaults when `base` is nil) and enforces the policy. `base` is never modified, and the wrapped transport is not exposed, so its guarded settings cannot be changed later.
- `Guard.CheckRedirect`: an `http.Client` `CheckRedirect` function.
- `Guard.CheckURL`, `Guard.CheckAddr` and `Guard.DialContext` for callers that are not HTTP clients.

### Allow list

Rules have the form `scheme://host[:port]`:

| Rule | Matches |
| --- | --- |
| `https://api.example.com` | `https://api.example.com:443`, also `API.Example.com.` |
| `http://api.example.com:8080` | only port 8080 over http |
| `https://*.example.org` | `https://a.example.org`, `https://a.b.example.org`, not `https://example.org` |
| `http://10.1.2.3:8080` | that IPv4 address (it must also be in `AllowedPrefixes`, being private) |
| `https://[2001:db8::1]` | that IPv6 address |

Only `http` and `https`. Ports default to 80 and 443. IP rules match that exact address: an IPv4 rule does not match the IPv4-mapped IPv6 form. Wildcards are a leading `*.` over a name of at least two labels. Rules have no user information, path, query or fragment.

Request URLs are refused when they are opaque (`http:host`), when their escaped path is not empty and does not start with `/` (a hand-built path such as `@169.254.169.254/` would otherwise move the authority of the absolute request target that `net/http` writes for a proxy), and when the request target `net/http` would write does not parse back to the checked scheme and host or is longer than `MaxRequestTargetLen` (64 KiB). The length is bounded from the raw URL fields, before anything is escaped or copied and before the host is matched; the round tripper then serializes and re-parses each request once. They are also refused when they carry user information (`https://user:pw@host`, or the confusing `https://allowed.com@evil.com`), have an IPv6 zone, a non-ASCII host (use the `xn--` form), or a numeric host that is not a canonical IP address (`127.1`, `2130706433`, `0x7f.1`, `1.2.3.4.`), which some resolvers would turn into an address.

The round tripper checks the URL of every request, including each redirect hop and requests sent over a reused HTTP/2 connection, before the wrapped transport sees it. When a request sets `Host` to something other than the URL's host, that authority must pass the same check: `net/http` sends it as the `Host` header and, through a proxy, as the host of the absolute request URI, so the proxy would connect to it. Checking it for direct requests too keeps one fail-closed rule, and allowed overrides (virtual hosts on the allow list) still work. `CheckRedirect` adds a redirect limit (`MaxRedirects`: a limit of N follows exactly N redirects; default 10, `NoRedirects` for none) and refuses https to http downgrades unless `AllowHTTPSDowngrade` is set.

### Address checks (SSRF)

Every connection is checked in the dialer's `ControlContext` hook, after DNS resolution and immediately before `connect(2)`, on the address actually connected to. A name that resolves, or rebinds, to an internal address is refused. When a name has several addresses, blocked ones fail and the others are tried.

Blocked: loopback, RFC 1918 and unique local private ranges, carrier-grade NAT `100.64.0.0/10`, link-local, unspecified `0.0.0.0/8` and `::`, multicast, broadcast and reserved, documentation and benchmarking ranges, IETF protocol assignments, Teredo, IPv4-compatible and IPv4-translated IPv6, local-use NAT64, IPv6 outside `2000::/3`, and the cloud and platform endpoints in the table below. IPv4-mapped IPv6 addresses are checked as their IPv4 address; NAT64 `64:ff9b::/96` and 6to4 `2002::/16` addresses are blocked when the IPv4 address they embed is.

These cloud and platform endpoints serve instance metadata, credentials or platform services to the machine they run on. They are fixed blocks:

| Address | Service | Why it is fixed |
| --- | --- | --- |
| `169.254.169.254` | Instance metadata (AWS, GCP, Azure, Oracle Cloud, DigitalOcean, OpenStack, Hetzner, Akamai/Linode, IBM Cloud, Huawei Cloud) | metadata and credentials |
| `fd00:ec2::254` | AWS instance metadata (IPv6) | metadata and credentials |
| `fd20:ce::254` | GCP metadata server (IPv6) | metadata and credentials |
| `fd00:c1::a9fe:a9fe` | Oracle Cloud instance metadata (IPv6) | metadata and credentials |
| `fd00:a9fe:a9fe::1` | Akamai/Linode metadata (IPv6) | metadata |
| `fe80::a9fe:a9fe` | OpenStack metadata (IPv6) | metadata |
| `169.254.169.252` | GKE metadata server (Workload Identity) | credentials |
| `169.254.170.2` | Amazon ECS task metadata and credentials | metadata and credentials |
| `169.254.170.23`, `fd00:ec2::23` | Amazon EKS Pod Identity agent | credentials |
| `169.254.169.253`, `fd00:ec2::253` | AmazonProvidedDNS | platform DNS, reveals internal names |
| `169.254.169.123`, `fd00:ec2::123` | Amazon Time Sync | platform service on the metadata interface |
| `100.100.100.200` | Alibaba Cloud metadata | metadata and credentials |
| `169.254.0.23` | Tencent Cloud metadata | metadata and credentials |
| `168.63.129.16` | Azure WireServer | platform agent channel, extension settings |
| `192.0.0.192` | Oracle Cloud metadata (legacy) | metadata |

Other link-local services, such as the Kubernetes NodeLocal DNSCache at `169.254.20.10`, hand out no credentials. The link-local block covers them, and `AllowedPrefixes` can lift it.

`AllowedPrefixes` opts specific ranges back in, for example `10.20.0.0/16` for an on-premises service or `127.0.0.0/8` in tests. A prefix lifts the block for the addresses it contains; an IPv4 prefix also covers the IPv4-mapped form (`::ffff:a.b.c.d`) of its addresses, but a NAT64 or 6to4 address that embeds a blocked IPv4 address is allowed only by a prefix containing the IPv6 address itself.

Fixed blocks cannot be lifted by any setting: the endpoints in the table below, `0.0.0.0/8` and `::`, also when one of these IPv4 addresses is embedded in an IPv6 address (IPv4-mapped, IPv4-compatible, IPv4-translated, NAT64 `64:ff9b::/96`, every RFC 6052 position in local-use `64:ff9b:1::/48`, 6to4, and Teredo server or de-obfuscated client addresses). An allow rule naming such an address makes `New` fail.

### Base transport

`Guard.Transport` replaces the base transport's `Proxy`, `DialContext` and `Dial`, and refuses a base with `DialTLSContext`, `DialTLS` or a non-empty `TLSNextProto` (`netguard.transport_invalid`), because those could open connections without the guarded dialer. Configure HTTP/2 with `ForceAttemptHTTP2`, `Protocols` and `HTTP2`; an empty `TLSNextProto` map, which turns HTTP/2 off, is accepted. Other settings are kept as the caller's own: `ProxyConnectHeader`, `GetProxyConnectHeader` and `OnProxyConnectResponse` only add headers to, or fail, CONNECT requests to the allowed proxy, and `GetClientCertificate`, `VerifyPeerCertificate` and `VerifyConnection` run in addition to certificate verification, never instead of it. `net/http`'s `Clone` initializes HTTP/2 support on the base transport, as its first request would.

### TLS

`TLS.MinVersion` is TLS 1.2 by default (1.3 allowed). `TLS.RootCAs` replaces the system roots. The guarded TLS configuration shares no trust-related state with the base: a base `RootCAs` pool is cloned, and a base `ClientSessionCache` is replaced by a fresh cache, so the guarded transport resumes only TLS sessions it verified itself and never reads, fills or evicts the base's sessions. (Go 1.27's `crypto/tls` also re-checks a cached session against the current `RootCAs` before resuming it; the separate cache does not rely on that.) This also applies to connections to an `https` proxy, which use the same configuration. A base transport with `InsecureSkipVerify` is refused; only the `InsecureSkipVerifyForTesting()` option, which no configuration file can set, turns verification off.

### Proxy

`Policy.Proxy` is an `http` or `https` proxy URL, optionally with credentials, of at most `MaxProxyLen` (2048) bytes. Allow rules are bounded too (`MaxRules`, `MaxRuleLen`), as are `AllowedPrefixes` (`MaxAllowedPrefixes`). Every input is length-checked before it is scanned or parsed: URL authorities, `Host` overrides and dial addresses longer than a maximal host (253 bytes, plus brackets or a trailing dot) and port are refused with `netguard.url_invalid` at once. The proxy must match an allow rule itself, and its address is checked when connecting. Environment variables such as `HTTPS_PROXY` are never read.

Through a proxy, the target URL is still checked against the allow list, but the proxy resolves and connects to the target: the dial-time address checks apply to the proxy's address, not the target's. IP-literal targets are still address-checked. An allowed host name whose DNS points at a blocked address (loopback, private, cloud metadata) is therefore reachable unless the proxy refuses it, so the proxy must enforce its own egress rules. Because a proxy weakens the address checks this way, it is an explicit opt-in: `New` refuses a `Proxy` without `TrustProxyEgress: true` (`netguard.policy_invalid`).

What the guard does guarantee through a proxy: the target URL (and any `Host` override) is checked before `net/http` sends the request or a `CONNECT`, so a denied target never gets a tunnel; the proxy's own address goes through the guarded dialer; the base transport's `Proxy` (including `http.ProxyFromEnvironment`) is never consulted; and the credentials in the proxy URL go only to the proxy, on the `CONNECT` request or on each request written to an `http` proxy, never into `Request.Header`, so no redirect hop or tunneled target receives them. Only `http` and `https` proxies are accepted, so `net/http`'s SOCKS dialer is never used.

## Errors

Every refusal by the policy is a `*faults.Error` with one of the codes below. Details name only the scheme, host, port or IP address (without any zone), never user information, paths, queries, fragments, rule text or the proxy URL.

- `New`, `Guard.Transport`, `Guard.CheckURL`, `Guard.CheckAddr` and `Guard.CheckRedirect` return only such errors, unwrapped.
- `Guard.DialContext` returns every refusal unwrapped, also one by the dialer's Control hook after resolution (`net` wraps it in a `*net.OpError`; `DialContext` unwraps it). Other failures, such as DNS errors, refused connections, timeouts and context cancellation, are `net`'s own errors.
- The round tripper returns every refusal unwrapped, also a dial-time one that `net/http` wraps (for example in a `*net.OpError` for a proxy connection); on a redirect hop it returns the refusal as the cause of a `netguard.redirect_denied` error. It passes on every other error of the wrapped `*http.Transport` (network, TLS, protocol, context) unchanged.
- `http.Client` wraps every error of its transport, refusals included, in a `*url.Error`. That wrapper is outside this package and remains; `faults.As` finds the refusal inside it.

Use `faults.CodeOf` and `faults.As`, which see through wrapping. A code of `internal.unknown` or `context.*` means the error is not a refusal.

| Code | Category | Meaning |
| --- | --- | --- |
| `netguard.policy_invalid` | `invalid` | from `New` only: an invalid policy, including a `Proxy` without `TrustProxyEgress` |
| `netguard.transport_invalid` | `invalid` | from `Guard.Transport` only: the base transport has a custom TLS dialer or `TLSNextProto` handlers |
| `netguard.url_invalid` | `policy` | malformed, ambiguous or oversized URL, `Host` override, request target or dial address |
| `netguard.scheme_denied` | `policy` | not http or https, not allowed for the host, or a dial that is not over TCP |
| `netguard.host_denied` | `policy` | no allow rule matches the host of the URL, `Host` override or dial address |
| `netguard.port_denied` | `policy` | a rule matches scheme and host but not the port |
| `netguard.userinfo_denied` | `policy` | the URL has user information |
| `netguard.address_blocked` | `policy` | the IP address is in a blocked range: an IP-literal URL (`CheckURL`, before any connection), or any address a dial resolves to, also for a proxy (at dial time); on a redirect hop it is the cause of `netguard.redirect_denied` |
| `netguard.redirect_denied` | `policy` | a redirect hop was refused: too many redirects or a downgrade (`CheckRedirect`), or a target refused by `CheckRedirect`, the round tripper or the dialer (the cause holds that refusal); see [Redirect error codes](#redirect-error-codes) |
| `netguard.tls_policy` | `policy` | from `Guard.Transport` only: the base TLS configuration violates the policy. Handshake failures (untrusted certificate, version below the minimum) are `crypto/tls` errors, passed on unchanged |

`http.Client` wraps transport errors in a `*url.Error`, whose text includes the request URL (without its password, but with its query). When URLs may carry secrets, log `faults.CodeOf(err)` or the error from `faults.As`, not `err.Error()`.

## Example

A client that can reach only `https://api.example.com`, and what happens when anything tries the cloud metadata endpoint. This is the body of `Example_metadataEndpoints` in [`example_test.go`](example_test.go); `go test` checks its output and that this copy matches.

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

An IP-literal URL is address-checked before the allow list, so a request to a blocked address gets `netguard.address_blocked` whether or not a rule names it, and a rule naming a fixed-block address such as `169.254.169.254` makes `New` fail with `netguard.policy_invalid`. A host name on the allow list that resolves to a blocked address is refused when dialing, also with `netguard.address_blocked`; as a redirect hop, the refusal is `netguard.redirect_denied` with that cause (see below).

### Redirect error codes

Every refusal of a redirect hop has code `netguard.redirect_denied`, with the underlying refusal (`netguard.host_denied`, `netguard.address_blocked`, ...) as its cause, whichever check makes it:

- `CheckRedirect` runs before any connection and does no DNS lookup. It refuses too many redirects and an https to http downgrade (no cause), and a target that fails `CheckURL`, which includes an IP-literal target in a blocked range.
- A target host name on the allow list passes `CheckRedirect`. If it resolves to a blocked address, the dialer refuses it, and the round tripper reports that refusal as `netguard.redirect_denied` too. It recognizes a redirect hop by `Request.Response`, which `http.Client` sets on every request it sends to follow a redirect and only then; `net/http` delivers a dial error to the request whose dial failed, so the refusal is attributed to the right hop.
- Without `CheckRedirect` on the client, the round tripper still checks every hop and reports its refusals the same way; only the redirect limit and the downgrade rule are lost.

The same refusals for a first request keep their own code, with no cause. This is the body of `Example_redirectCodes` in [`example_test.go`](example_test.go); `go test` checks its output and that this copy matches.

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

## Non-goals

- Not a firewall. It guards connections made through a `Guard`; code that dials on its own is not covered. Use network policy for defence in depth.
- No payload inspection: request and response bodies and headers are not examined. The `Host` header and TLS server name are the caller's.
- No DNS resolution of its own and no DNS caching; it checks whatever addresses the system resolver returns.
- No proxy auto-configuration and no reading of proxy environment variables.
- Not for UDP or other non-TCP protocols.
- No logging, metrics or audit events: decisions are returned as errors for the caller to log and audit.
