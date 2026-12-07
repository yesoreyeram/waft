package netguard

import (
	"fmt"

	"github.com/yesoreyeram/waft/faults"
)

// Error codes of this package. Every refusal by the policy is a
// [*faults.Error] with one of these codes; read it with [faults.CodeOf].
// Errors that are not refusals, such as network or TLS failures, come
// unchanged from net, crypto/tls or net/http (see the package
// documentation). Codes are part of the public contract and never change
// meaning.
const (
	// CodePolicyInvalid: [New] was given an invalid [Policy]. Category
	// invalid.
	CodePolicyInvalid = "netguard.policy_invalid"
	// CodeTransportInvalid: [Guard.Transport] was given a base transport
	// it cannot guard: one with a custom TLS dialer or TLSNextProto
	// handlers. Category invalid.
	CodeTransportInvalid = "netguard.transport_invalid"
	// CodeURLInvalid: a URL or dial address is malformed or ambiguous, for
	// example it has no host, a zone identifier or a numeric host that is
	// not a canonical IP address. Category policy.
	CodeURLInvalid = "netguard.url_invalid"
	// CodeSchemeDenied: the URL scheme is not http or https, no allow
	// rule has it for the host, or a dial is not over TCP. Category
	// policy.
	CodeSchemeDenied = "netguard.scheme_denied"
	// CodeHostDenied: no allow rule matches the host. Category policy.
	CodeHostDenied = "netguard.host_denied"
	// CodePortDenied: an allow rule matches the scheme and host but not
	// the port. Category policy.
	CodePortDenied = "netguard.port_denied"
	// CodeUserinfoDenied: the URL carries user information
	// (user:password@). Category policy.
	CodeUserinfoDenied = "netguard.userinfo_denied"
	// CodeAddressBlocked: the IP address to connect to is in a blocked
	// range (loopback, private, link-local, cloud metadata, ...). Category
	// policy.
	CodeAddressBlocked = "netguard.address_blocked"
	// CodeRedirectDenied: a redirect was refused: too many redirects, an
	// https to http downgrade, or a target the policy denies, whether
	// [Guard.CheckRedirect], the round tripper or the dialer refused it
	// (the cause holds the underlying refusal). Category policy.
	CodeRedirectDenied = "netguard.redirect_denied"
	// CodeTLSPolicy: a TLS setting violates the policy, for example
	// InsecureSkipVerify or a maximum version below the policy minimum.
	// Category policy.
	CodeTLSPolicy = "netguard.tls_policy"
)

// Codes returns every error code this package can return, for
// documentation and tests.
func Codes() []string {
	return []string{
		CodePolicyInvalid,
		CodeTransportInvalid,
		CodeURLInvalid,
		CodeSchemeDenied,
		CodeHostDenied,
		CodePortDenied,
		CodeUserinfoDenied,
		CodeAddressBlocked,
		CodeRedirectDenied,
		CodeTLSPolicy,
	}
}

// isCode reports whether code is one of this package's codes.
func isCode(code string) bool {
	switch code {
	case CodePolicyInvalid, CodeTransportInvalid, CodeURLInvalid, CodeSchemeDenied,
		CodeHostDenied, CodePortDenied, CodeUserinfoDenied, CodeAddressBlocked,
		CodeRedirectDenied, CodeTLSPolicy:
		return true
	}
	return false
}

// asRefusal returns the refusal of this package in err's chain, if any, so
// that a refusal wrapped by package net or net/http (for example a Control
// hook error inside a *net.OpError) can be returned unwrapped.
func asRefusal(err error) (*faults.Error, bool) {
	fe, ok := faults.As(err)
	if !ok || !isCode(fe.Code) {
		return nil, false
	}
	return fe, true
}

// publicMessage returns the client-safe message for code. It says nothing
// about the destination.
func publicMessage(code string) string {
	switch code {
	case CodePolicyInvalid:
		return "The network policy is invalid."
	case CodeTransportInvalid:
		return "The HTTP transport cannot be guarded."
	case CodeURLInvalid:
		return "The destination address is invalid."
	case CodeSchemeDenied:
		return "The destination scheme is not allowed."
	case CodeHostDenied:
		return "The destination host is not allowed."
	case CodePortDenied:
		return "The destination port is not allowed."
	case CodeUserinfoDenied:
		return "Credentials in the destination URL are not allowed."
	case CodeAddressBlocked:
		return "The destination address is not allowed."
	case CodeRedirectDenied:
		return "The redirect is not allowed."
	default:
		return "The TLS settings are not allowed."
	}
}

// newError returns a classified error. reason is the internal detail; it
// must never contain URL userinfo, paths, queries or fragments. Callers
// only pass validated, normalized hosts, IP addresses, ports, scheme names
// and fixed text.
func newError(code, reason string) *faults.Error {
	category := faults.Policy
	if code == CodePolicyInvalid || code == CodeTransportInvalid {
		category = faults.Invalid
	}
	return faults.New(category, code, publicMessage(code)).WithDetail(reason)
}

func errorf(code, format string, args ...any) *faults.Error {
	return newError(code, fmt.Sprintf(format, args...))
}
