package netguard

import (
	"net/netip"
)

// blockedRange is one entry of the table of blocked address ranges.
type blockedRange struct {
	prefix netip.Prefix
	reason string
	// fixed ranges stay blocked even when Policy.AllowedPrefixes covers
	// them: cloud metadata endpoints, 0.0.0.0/8 and ::.
	fixed bool
}

// blockedRanges is the table of blocked address ranges, most specific
// first: the first entry that contains an address gives the reason. It is
// unexported and never modified after initialization.
//
// Three IPv6 ranges are not in the table because they embed an IPv4
// address that decides the outcome (see [Guard.CheckAddr]):
// IPv4-mapped ::ffff:0:0/96, NAT64 64:ff9b::/96 and 6to4 2002::/16. IPv6
// addresses outside 2000::/3 that no entry names are blocked as not
// global unicast.
var blockedRanges = []blockedRange{
	// Cloud metadata and platform endpoints.
	block("169.254.169.254/32", "cloud metadata endpoint", true),
	block("169.254.170.2/32", "cloud metadata endpoint (ECS)", true),
	block("169.254.169.253/32", "cloud platform DNS endpoint", true),
	block("100.100.100.200/32", "cloud metadata endpoint (Alibaba)", true),
	block("168.63.129.16/32", "cloud platform endpoint (Azure)", true),
	block("fd00:ec2::254/128", "cloud metadata endpoint (AWS IPv6)", true),
	block("fd00:ec2::23/128", "cloud platform endpoint (AWS IPv6)", true),

	// IPv4.
	block("0.0.0.0/8", "unspecified or this-network address", true),
	block("10.0.0.0/8", "private address", false),
	block("100.64.0.0/10", "carrier-grade NAT address", false),
	block("127.0.0.0/8", "loopback address", false),
	block("169.254.0.0/16", "link-local address", false),
	block("172.16.0.0/12", "private address", false),
	block("192.0.0.0/24", "IETF protocol assignment", false),
	block("192.0.2.0/24", "documentation address", false),
	block("192.88.99.0/24", "6to4 relay anycast address", false),
	block("192.168.0.0/16", "private address", false),
	block("198.18.0.0/15", "benchmarking address", false),
	block("198.51.100.0/24", "documentation address", false),
	block("203.0.113.0/24", "documentation address", false),
	block("224.0.0.0/4", "multicast address", false),
	block("240.0.0.0/4", "reserved or broadcast address", false),

	// IPv6.
	block("::/128", "unspecified address", true),
	block("::1/128", "loopback address", false),
	block("::/96", "IPv4-compatible IPv6 address", false),
	block("::ffff:0:0:0/96", "IPv4-translated IPv6 address", false),
	block("64:ff9b:1::/48", "local-use NAT64 address", false),
	block("100::/64", "discard-only address", false),
	block("2001::/32", "Teredo address", false),
	block("2001:2::/48", "benchmarking address", false),
	block("2001:db8::/32", "documentation address", false),
	block("3fff::/20", "documentation address", false),
	block("fc00::/7", "unique local (private) address", false),
	block("fe80::/10", "link-local address", false),
	block("fec0::/10", "site-local address", false),
	block("ff00::/8", "multicast address", false),
}

func block(prefix, reason string, fixed bool) blockedRange {
	return blockedRange{prefix: netip.MustParsePrefix(prefix), reason: reason, fixed: fixed}
}

var (
	nat64Prefix  = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	globalPrefix = netip.MustParsePrefix("2000::/3")
)

// CheckAddr reports whether a connection to addr is allowed. It returns
// nil, or an error with code [CodeAddressBlocked] that names the reason.
//
// An address is blocked when it is invalid, carries a zone, or falls in a
// blocked range: loopback, private (RFC 1918, unique local), carrier-grade
// NAT, link-local, unspecified, multicast, documentation, benchmarking,
// reserved, Teredo, IPv4-compatible and IPv4-translated IPv6, cloud
// metadata endpoints, and IPv6 outside 2000::/3. IPv4-mapped IPv6
// addresses are checked as the IPv4 address they map to; NAT64
// (64:ff9b::/96) and 6to4 (2002::/16) addresses are blocked when the IPv4
// address they embed is blocked. [Policy.AllowedPrefixes] lifts the block
// for addresses it covers, except for cloud metadata endpoints, 0.0.0.0/8
// and ::, which stay blocked.
func (g *Guard) CheckAddr(addr netip.Addr) error {
	if reason := g.classify(addr); reason != "" {
		return errorf(CodeAddressBlocked, "address %s: %s", addr, reason)
	}
	return nil
}

// classify returns why addr is blocked, or "" if it is allowed.
func (g *Guard) classify(addr netip.Addr) string {
	if !addr.IsValid() {
		return "invalid address"
	}
	if addr.Zone() != "" {
		// netip.Prefix.Contains is false for zoned addresses, so a zone
		// would otherwise slip past every range below.
		return "zoned address"
	}
	if addr.Is4In6() {
		if reason := g.classify(addr.Unmap()); reason != "" {
			return "IPv4-mapped " + reason
		}
		return ""
	}
	if addr.Is6() {
		var embedded netip.Addr
		var kind string
		b := addr.As16()
		switch {
		case nat64Prefix.Contains(addr):
			embedded, kind = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), "NAT64"
		case sixToFour.Contains(addr):
			embedded, kind = netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), "6to4"
		}
		if embedded.IsValid() {
			// The embedded IPv4 address is judged without
			// AllowedPrefixes: an allowed IPv4 range says nothing about
			// where a translator or relay sends the packets. The IPv6
			// address itself may still be allowed.
			if r, ok := g.match(embedded); ok && !g.allowed(addr) {
				return kind + " address embedding a " + r.reason
			}
			return ""
		}
	}
	if r, ok := g.match(addr); ok {
		if r.fixed || !g.allowed(addr) {
			return r.reason
		}
		return ""
	}
	if addr.Is6() && !globalPrefix.Contains(addr) && !g.allowed(addr) {
		return "IPv6 address outside global unicast 2000::/3"
	}
	return ""
}

// match returns the first blocked range that contains addr.
func (g *Guard) match(addr netip.Addr) (blockedRange, bool) {
	for _, r := range blockedRanges {
		if r.prefix.Contains(addr) {
			return r, true
		}
	}
	return blockedRange{}, false
}

// allowed reports whether Policy.AllowedPrefixes covers addr.
func (g *Guard) allowed(addr netip.Addr) bool {
	for _, p := range g.allowedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
