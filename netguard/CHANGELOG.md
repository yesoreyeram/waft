# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Policy`, `TLSPolicy` and `New`, returning an immutable `Guard`.
- Deny-by-default allow list of `scheme://host[:port]` rules with `*.` wildcards, checked on every request and redirect by `Guard.Transport` and `Guard.CheckURL`.
- Dial-time address checks after DNS resolution (`Guard.DialContext`, `Guard.CheckAddr`): loopback, private, link-local, CGNAT, multicast, reserved, cloud metadata and IPv6 forms embedding blocked IPv4 addresses; `AllowedPrefixes` opt-in.
- `Guard.CheckRedirect` with a redirect limit and no https to http downgrade by default.
- TLS policy: minimum version, custom roots, no `InsecureSkipVerify` outside `InsecureSkipVerifyForTesting`.
- Fixed proxy support; the proxy must pass the policy.
- Error codes `netguard.*`, listed by `Codes`.
- Fuzz tests for the rule, URL, address and dial address parsers.

### Fixed (review of the initial version)

- Fixed blocks (cloud metadata, `0.0.0.0/8`, `::`) now win over every `AllowedPrefixes` entry, also for IPv4 addresses embedded in IPv6 (mapped, compatible, translated, NAT64 including local-use, 6to4, Teredo server and client).
- A `Host` that differs from the URL's host must pass the policy too; through a proxy it would otherwise choose the proxied target.
- `MaxRedirects` N now follows exactly N redirects (it followed N-1).
- A root pool from the base transport is cloned, not shared with the guarded transport.
- Address errors no longer echo the caller-supplied IPv6 zone.
- URLs that are opaque, or whose escaped path is not empty and does not start with `/`, are refused, and the request target `net/http` writes must parse back to the checked scheme and host: a hand-built path such as `@169.254.169.254/` could otherwise move the authority a proxy reads.
- `Guard.Transport` refuses a base transport with non-empty `TLSNextProto`, whose handlers could open connections without the guarded dialer.
- `Policy.Proxy` is limited to `MaxProxyLen` (2048) bytes, checked before parsing.
- Request targets are limited to `MaxRequestTargetLen` (64 KiB), bounded from the raw path, query and host lengths before any escaping or copying, also for denied hosts. Each request is serialized and re-parsed once, by the round tripper; the Proxy hook no longer repeats the check, and `CheckRedirect` skips the serialization.
- Every entry point compares its input's length before scanning, splitting or parsing it: URL authorities and `Host` overrides (`CheckURL`, the round tripper, `CheckRedirect`), dial addresses (`DialContext`) and resolved addresses (the dialer's Control hook) longer than a maximal host and port are refused at once, as rules and the proxy URL already were. Rejection work no longer depends on input size.
- `New` no longer suggests `AllowedPrefixes` for an allow rule whose address is in a fixed block (cloud metadata and platform endpoints, `0.0.0.0/8`, `::`, or an IPv6 address embedding one); it says no policy can allow it.
- Documentation states exactly which blocks `AllowedPrefixes` can lift (an IPv4 prefix covers IPv4-mapped addresses, but not NAT64 or 6to4 ones) and which errors are `*faults.Error`: every refusal, unwrapped from `New`, `Transport`, `CheckURL`, `CheckAddr` and `CheckRedirect`; network, TLS and context failures pass through unchanged.
- Dial-time refusals are returned unwrapped: `DialContext` unwraps a Control hook refusal from package net's `*net.OpError`, and the round tripper unwraps one that `net/http` wraps (for example for a proxy connection). Only `http.Client`'s own `*url.Error` remains around refusals.
- The fixed blocks now cover every well-known cloud metadata, credentials and platform endpoint, with a README table giving the service and the reason for each. Added: EKS Pod Identity `169.254.170.23`, GKE metadata server `169.254.169.252`, Amazon Time Sync `169.254.169.123` and `fd00:ec2::123`, AmazonProvidedDNS `fd00:ec2::253`, Tencent Cloud `169.254.0.23`, Oracle Cloud `192.0.0.192` and `fd00:c1::a9fe:a9fe`, GCP `fd20:ce::254`, Akamai/Linode `fd00:a9fe:a9fe::1` and OpenStack `fe80::a9fe:a9fe`. Their IPv4-mapped, NAT64 and 6to4 forms are covered too.
- The guarded TLS configuration gets its own client session cache when the base has one. `tls.Config.Clone` shared it, so sessions verified under different trust were mixed: the guarded transport evicted the base's sessions, and each side could resume sessions the other stored.
- The README example claimed a request to `http://169.254.169.254/` fails with `netguard.host_denied` and would get `netguard.address_blocked` "if it were allowed". In fact IP-literal URLs are address-checked first, so it fails with `netguard.address_blocked`, and an allow rule naming a metadata endpoint makes `New` fail with `netguard.policy_invalid`. The README example is now the body of the executable `Example_metadataEndpoints`, and a test keeps the two identical.
- `Policy.Proxy` now requires `Policy.TrustProxyEgress`; `New` refuses a proxy without it with `netguard.policy_invalid`. A proxy resolves target host names itself, so the dial-time address checks cannot apply to them; this was documented but accepted silently. Setting `TrustProxyEgress` records the decision to rely on the proxy's egress rules.
- Tests pin the `net/http` (Go 1.27) behavior the guarded transport relies on: HTTP/2 over TLS and unencrypted HTTP/2 dial only through the guarded dialer; protocols registered on the base (including HTTP/3) are not carried over; pooled HTTP/2 connections are never coalesced across hosts, also after a redirect; transports from one base share no pool; a denied target gets no `CONNECT` tunnel; proxy credentials reach only the proxy; base and environment proxies are ignored; and neither `Clone` nor later changes to the base, nor `http.DefaultTransport`, can drop the guard.
- Every refusal of a redirect hop now has code `netguard.redirect_denied`, with the underlying refusal as its cause. Before, only `CheckRedirect`'s refusals did: a redirect to an allowed host name that resolves to a blocked address passed `CheckRedirect` (which does no DNS lookup) and failed with a bare `netguard.address_blocked` from the dialer, and a client without `CheckRedirect` got bare codes for every hop, while the README said such redirects fail with `netguard.redirect_denied`. The round tripper recognizes a hop by `Request.Response`, which `http.Client` sets on every redirect request. `Example_redirectCodes` shows each case, and the README copy of it is tested. The README error table now says where each code comes from: `netguard.tls_policy` only from `Transport` (handshake failures are `crypto/tls` errors), `netguard.scheme_denied` also for non-TCP dials, and `netguard.url_invalid` also for oversized inputs.
