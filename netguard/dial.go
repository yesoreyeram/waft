package netguard

import (
	"context"
	"net"
	"net/netip"
	"syscall"
)

// DialContext connects to address ("host:port") over TCP, enforcing the
// policy. It has the signature of [net.Dialer.DialContext] and is what
// [Guard.Transport] installs.
//
// The host and port must match an allow rule of any scheme (the proxy
// always does). Host names are resolved normally; the address of every connection
// attempt, after resolution, is checked with [Guard.CheckAddr] in the
// dialer's Control hook, immediately before the socket connects. The
// address checked is therefore the address connected to, which defeats DNS
// rebinding. When a name resolves to several addresses, blocked ones fail
// and the others are tried in turn.
//
// network must be "tcp", "tcp4" or "tcp6".
//
// Refusals before dialing are returned as a [*faults.Error]. A refusal by
// the Control hook is wrapped by package net in a [*net.OpError]; read it
// with faults.CodeOf or faults.As. Other failures are package net's own
// errors.
func (g *Guard) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, newError(CodeSchemeDenied, "only TCP connections are allowed")
	}
	parsed, port, err := parseDialAddress(address)
	if err != nil {
		return nil, err
	}
	if err := g.checkDialTarget(parsed, port); err != nil {
		return nil, err
	}
	return g.dialer.DialContext(ctx, network, address)
}

// parseDialAddress parses a "host:port" dial address, where an IPv6 host
// may appear with or without brackets.
func parseDialAddress(address string) (host, uint16, error) {
	if len(address) > maxAuthorityLen {
		return host{}, 0, newError(CodeURLInvalid, "dial address too long")
	}
	h, p, err := net.SplitHostPort(address)
	if err != nil {
		return host{}, 0, newError(CodeURLInvalid, "malformed dial address")
	}
	parsed, reason := parseHost(h, false)
	if reason != "" {
		return host{}, 0, newError(CodeURLInvalid, reason)
	}
	port, ok := parsePort(p)
	if !ok {
		return host{}, 0, newError(CodeURLInvalid, "invalid port")
	}
	return parsed, port, nil
}

// checkDialTarget reports whether host:port matches an allow rule of any
// scheme. The proxy, if any, always matches one: New requires it.
func (g *Guard) checkDialTarget(h host, port uint16) error {
	if h.addr.IsValid() {
		if err := g.CheckAddr(h.addr); err != nil {
			return err
		}
	}
	for _, r := range g.rules {
		if r.port == port && r.matchesHost(h) {
			return nil
		}
	}
	return errorf(CodeHostDenied, "no allow rule matches %s:%d", hostForDetail(h), port)
}

// control is the net.Dialer ControlContext hook. It runs after name
// resolution, for each address the dialer tries, before connect(2).
func (g *Guard) control(_ context.Context, network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp4", "tcp6":
	default:
		return newError(CodeSchemeDenied, "only TCP connections are allowed")
	}
	if len(address) > maxAuthorityLen {
		return newError(CodeAddressBlocked, "resolved address too long")
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		// Fail closed: the dialer always passes a literal IP:port.
		return newError(CodeAddressBlocked, "unparsable resolved address")
	}
	return g.CheckAddr(ap.Addr())
}
