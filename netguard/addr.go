package netguard

import (
	"net/netip"
)

// blockedRange is one entry of the table of blocked address ranges.
type blockedRange struct {
	prefix netip.Prefix
	reason string
	// fixed ranges stay blocked even when Policy.AllowedPrefixes covers
	// them: cloud metadata, credentials and platform endpoints,
	// 0.0.0.0/8 and ::.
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
	// Cloud and platform endpoints that serve instance metadata,
	// credentials or platform services (DNS, time) to the machine they
	// run on. They are fixed: no AllowedPrefixes entry lifts them. Keep
	// this list in step with the README table.
	block("169.254.169.254/32", "cloud metadata and credentials endpoint", true),          // AWS, GCP, Azure, Oracle, DigitalOcean, OpenStack, Hetzner, Akamai, IBM, Huawei
	block("169.254.169.252/32", "cloud credentials endpoint (GKE metadata server)", true), // GKE Workload Identity
	block("169.254.169.253/32", "cloud platform DNS endpoint (AWS)", true),                // AmazonProvidedDNS
	block("169.254.169.123/32", "cloud platform time endpoint (AWS)", true),               // Amazon Time Sync
	block("169.254.170.2/32", "cloud credentials endpoint (ECS task metadata)", true),
	block("169.254.170.23/32", "cloud credentials endpoint (EKS Pod Identity)", true),
	block("169.254.0.23/32", "cloud metadata endpoint (Tencent Cloud)", true),
	block("100.100.100.200/32", "cloud metadata and credentials endpoint (Alibaba Cloud)", true),
	block("168.63.129.16/32", "cloud platform endpoint (Azure WireServer)", true),
	block("192.0.0.192/32", "cloud metadata endpoint (Oracle Cloud, legacy)", true),
	block("fd00:ec2::254/128", "cloud metadata and credentials endpoint (AWS IMDS)", true),
	block("fd00:ec2::253/128", "cloud platform DNS endpoint (AWS)", true),
	block("fd00:ec2::123/128", "cloud platform time endpoint (AWS)", true),
	block("fd00:ec2::23/128", "cloud credentials endpoint (EKS Pod Identity)", true),
	block("fd20:ce::254/128", "cloud metadata and credentials endpoint (GCP)", true),
	block("fd00:c1::a9fe:a9fe/128", "cloud metadata and credentials endpoint (Oracle Cloud)", true),
	block("fd00:a9fe:a9fe::1/128", "cloud metadata endpoint (Akamai/Linode)", true),
	block("fe80::a9fe:a9fe/128", "cloud metadata endpoint (OpenStack)", true),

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
// address they embed is blocked.
//
// [Policy.AllowedPrefixes] lifts the block for addresses a prefix
// contains; for an IPv4-mapped address, an IPv4 prefix that contains the
// mapped IPv4 address also counts. For NAT64 and 6to4 addresses only a
// prefix containing the IPv6 address counts. Fixed blocks are never
// lifted: the cloud metadata, credentials and platform endpoints
// 169.254.169.254, 169.254.169.252, 169.254.169.253, 169.254.169.123,
// 169.254.170.2, 169.254.170.23, 169.254.0.23, 100.100.100.200,
// 168.63.129.16, 192.0.0.192, fd00:ec2::254, fd00:ec2::253,
// fd00:ec2::123, fd00:ec2::23, fd20:ce::254, fd00:c1::a9fe:a9fe,
// fd00:a9fe:a9fe::1 and fe80::a9fe:a9fe (the README says which service
// each one is), the range 0.0.0.0/8 and the address ::, including when one of these IPv4 addresses is embedded in an IPv6
// address (IPv4-mapped, IPv4-compatible, IPv4-translated, NAT64 including
// every RFC 6052 position in local-use 64:ff9b:1::/48, 6to4, or a Teredo
// server or client address).
//
// CheckAddr returns only nil or a [*faults.Error], never a wrapped error.
//
// The error detail names the address without its zone, which is
// caller-supplied text.
func (g *Guard) CheckAddr(addr netip.Addr) error {
	if reason := g.classify(addr); reason != "" {
		return errorf(CodeAddressBlocked, "address %s: %s", addr.WithZone(""), reason)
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
	// Fixed ranges win over every AllowedPrefixes entry, for the address
	// itself and for any IPv4 address embedded in it.
	if reason := fixedReason(addr); reason != "" {
		return reason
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

// fixedReason returns the reason when addr, or an IPv4 address embedded in
// it, is in a fixed range (one AllowedPrefixes cannot lift).
func fixedReason(addr netip.Addr) string {
	if r, ok := fixedMatch(addr); ok {
		return r.reason
	}
	for _, v4 := range embeddedIPv4(addr) {
		if r, ok := fixedMatch(v4); ok {
			return "IPv6 address embedding a " + r.reason
		}
	}
	return ""
}

// fixedMatch returns the fixed blocked range that contains addr.
func fixedMatch(addr netip.Addr) (blockedRange, bool) {
	for _, r := range blockedRanges {
		if r.fixed && r.prefix.Contains(addr) {
			return r, true
		}
	}
	return blockedRange{}, false
}

var (
	ipv4Compatible  = netip.MustParsePrefix("::/96")
	ipv4Translated  = netip.MustParsePrefix("::ffff:0:0:0/96")
	nat64LocalUse   = netip.MustParsePrefix("64:ff9b:1::/48")
	teredoPrefix    = netip.MustParsePrefix("2001::/32")
	ipv6Loopback    = netip.IPv6Loopback()
	rfc6052Prefixes = [][4]int{
		{6, 7, 9, 10},    // /48 (byte 8 is the reserved u octet)
		{7, 9, 10, 11},   // /56
		{9, 10, 11, 12},  // /64
		{12, 13, 14, 15}, // /96
	}
)

// embeddedIPv4 returns the IPv4 addresses an IPv6 address carries in a
// well-known form, at most five. Where a form allows several positions
// (local-use NAT64, whose prefix length the operator chooses), every
// position is returned, so a check over them fails closed.
func embeddedIPv4(addr netip.Addr) []netip.Addr {
	if !addr.Is6() {
		return nil
	}
	if addr.Is4In6() {
		return []netip.Addr{addr.Unmap()}
	}
	b := addr.As16()
	at := func(i ...int) netip.Addr {
		return netip.AddrFrom4([4]byte{b[i[0]], b[i[1]], b[i[2]], b[i[3]]})
	}
	switch {
	case ipv4Compatible.Contains(addr):
		// ::1 is the IPv6 loopback, not IPv4-compatible 0.0.0.1.
		if addr != ipv6Loopback {
			return []netip.Addr{at(12, 13, 14, 15)}
		}
	case ipv4Translated.Contains(addr), nat64Prefix.Contains(addr):
		return []netip.Addr{at(12, 13, 14, 15)}
	case nat64LocalUse.Contains(addr):
		out := make([]netip.Addr, 0, len(rfc6052Prefixes))
		for _, p := range rfc6052Prefixes {
			out = append(out, at(p[0], p[1], p[2], p[3]))
		}
		return out
	case sixToFour.Contains(addr):
		return []netip.Addr{at(2, 3, 4, 5)}
	case teredoPrefix.Contains(addr):
		client := [4]byte{^b[12], ^b[13], ^b[14], ^b[15]} // obfuscated by XOR
		return []netip.Addr{at(4, 5, 6, 7), netip.AddrFrom4(client)}
	}
	return nil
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
