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
