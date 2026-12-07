// Package netguard makes outbound network access safe for Waft: a
// deny-by-default egress allow list, protection against server-side
// request forgery (SSRF) at connection time, and a TLS policy.
//
// Build a [Guard] from a [Policy] with [New], then use it to build an HTTP
// client:
//
//	g, err := netguard.New(netguard.Policy{
//		Allow: []string{"https://api.example.com", "https://*.example.org"},
//	})
//	...
//	t, err := g.Transport(nil)
//	...
//	client := &http.Client{Transport: t, CheckRedirect: g.CheckRedirect}
//
// # What is checked
//
//   - Every request URL, including each redirect hop, must match an allow
//     rule by scheme, host and port ([Guard.CheckURL]). URLs with user
//     information, IPv6 zones, non-ASCII hosts or numeric hosts that are
//     not canonical IP addresses ("127.1", "2130706433", "0x7f.1") are
//     refused.
//   - Every connection, after DNS resolution, goes to an address that is
//     not loopback, private, link-local, cloud metadata or otherwise
//     internal ([Guard.CheckAddr]). The check runs in the dialer's Control
//     hook on the address actually connected to, so DNS rebinding cannot
//     slip past it. [Policy.AllowedPrefixes] opts specific ranges back in,
//     except cloud metadata, credentials and platform endpoints,
//     0.0.0.0/8 and ::,
//     which no policy can allow.
//   - Redirects are limited in number and may not downgrade from https to
//     http ([Guard.CheckRedirect]).
//   - TLS has a minimum version (TLS 1.2 by default), optional custom
//     roots, and certificate verification cannot be turned off outside
//     [InsecureSkipVerifyForTesting].
//
// # Errors
//
// Every refusal by the policy is a [*faults.Error] with one of the codes
// listed by [Codes]. Which errors a function can return:
//
//   - [New], [Guard.Transport], [Guard.CheckURL], [Guard.CheckAddr] and
//     [Guard.CheckRedirect] return only such errors, never wrapped.
//   - [Guard.DialContext] returns every refusal unwrapped, also one by
//     the dialer's Control hook after resolution, which package net
//     wraps in a [*net.OpError] and DialContext unwraps. Other failures,
//     such as DNS errors, refused connections, timeouts and context
//     cancellation, are package net's own errors.
//   - The round tripper from [Guard.Transport] returns every refusal
//     unwrapped, also a dial-time one that net/http wraps (for example
//     in a [*net.OpError] for a proxy connection); on a redirect hop
//     (Request.Response set, as http.Client does) it returns the refusal
//     as the cause of a [CodeRedirectDenied] error. It passes on every
//     other error of the wrapped [*http.Transport] (network, TLS,
//     protocol, context) unchanged.
//   - So every refusal of a redirect hop has code [CodeRedirectDenied],
//     whether [Guard.CheckRedirect], the round tripper's URL check or
//     the dialer (for an allowed host name that resolves to a blocked
//     address) refuses it; the cause holds the underlying refusal.
//   - [http.Client] wraps every error of its transport, refusals
//     included, in a [*url.Error]; that wrapper is outside this package
//     and remains. faults.As finds the refusal inside it.
//
// Read errors with faults.CodeOf and faults.As, which see through
// wrapping; a code of "internal.unknown" or "context.*" means the error
// is not a refusal. Error details name only the scheme, host, port or IP
// address, never user information, paths, queries or fragments. The text
// of a [*url.Error] includes the request URL (without its password); log
// the error code, or the error found with faults.As, when URLs may carry
// secrets.
package netguard
