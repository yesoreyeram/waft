package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Redacted is shown instead of the value of a [Sensitive] field.
const Redacted = "[redacted]"

// ErrInvalidSecretRef is returned for text that is not a valid [SecretRef].
// It never includes the rejected text, which may be a literal secret pasted
// by mistake.
var ErrInvalidSecretRef = errors.New("invalid secret reference: want env://NAME, file:///absolute/path or vault://path#key")

// SecretRef is a reference to a secret, never the secret itself. It has one
// of three forms:
//
//	env://NAME             an environment variable, NAME like [A-Za-z_][A-Za-z0-9_]*
//	file:///path/to/file   an absolute, clean file path
//	vault://path/to#key    a key in a Vault secret
//
// [ParseSecretRef], YAML decoding and [Env] reject any other text, so a
// literal secret cannot be loaded by mistake. Resolving a reference is the
// job of a secrets store, not of this package.
//
// Formatting with any fmt verb, LogValue, and YAML, JSON and text encoding
// show the reference itself, which is safe to log. A SecretRef created by
// conversion from an invalid string shows as "[invalid secret reference]"
// so that it cannot leak.
type SecretRef string

// ParseSecretRef checks that s is a valid reference and returns it. The
// error never contains s.
func ParseSecretRef(s string) (SecretRef, error) {
	r := SecretRef(s)
	if err := r.Validate(); err != nil {
		return "", err
	}
	return r, nil
}

// Validate reports whether r is a valid reference. The empty reference is
// invalid; check for "" first if the secret is optional.
func (r SecretRef) Validate() error {
	scheme, rest, ok := strings.Cut(string(r), "://")
	if !ok {
		return ErrInvalidSecretRef
	}
	switch scheme {
	case "env":
		if validEnvName(rest) {
			return nil
		}
	case "file":
		if strings.HasPrefix(rest, "/") && rest != "/" && path.Clean(rest) == rest && printable(rest) {
			return nil
		}
	case "vault":
		p, key, ok := strings.Cut(rest, "#")
		if ok && validVaultPath(p) && validWord(key, "_.-") {
			return nil
		}
	}
	return ErrInvalidSecretRef
}

// Scheme returns "env", "file" or "vault", or "" if r is invalid.
func (r SecretRef) Scheme() string {
	if r.Validate() != nil {
		return ""
	}
	scheme, _, _ := strings.Cut(string(r), "://")
	return scheme
}

// String returns the reference, or "[invalid secret reference]".
func (r SecretRef) String() string {
	if r == "" {
		return ""
	}
	if r.Validate() != nil {
		return "[invalid secret reference]"
	}
	return string(r)
}

// LogValue implements [slog.LogValuer] and logs the same text as String.
func (r SecretRef) LogValue() slog.Value { return slog.StringValue(r.String()) }

// Format implements [fmt.Formatter] so that every verb, including %#v and
// %d, prints the same text as String: %q quotes it, others print it as is.
func (r SecretRef) Format(f fmt.State, verb rune) { formatSafe(f, verb, r.String()) }

// MarshalYAML encodes the same text as String.
func (r SecretRef) MarshalYAML() (any, error) { return r.String(), nil }

// MarshalJSON encodes the same text as String as a JSON string.
func (r SecretRef) MarshalJSON() ([]byte, error) { return json.Marshal(r.String()) }

// MarshalText returns the same text as String.
func (r SecretRef) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalYAML decodes a reference from a YAML string and rejects anything
// that is not a valid reference, reporting the line but not the text.
func (r *SecretRef) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return lineError(node, errSecretNotString)
	}
	ref, err := ParseSecretRef(node.Value)
	if err != nil {
		return lineError(node, err.Error())
	}
	*r = ref
	return nil
}

// Sensitive is a string that must never be printed, such as a user name or
// an internal host name. Formatting with any fmt verb, LogValue, and YAML,
// JSON and text encoding all give [Redacted]; call [Sensitive.Reveal] to
// use the value.
//
// Secrets (passwords, tokens, keys) do not belong in configuration at all:
// use a [SecretRef] for them.
type Sensitive string

// Reveal returns the value. Do not log it.
func (s Sensitive) Reveal() string { return string(s) }

// String returns [Redacted].
func (s Sensitive) String() string { return Redacted }

// GoString returns [Redacted], so %#v does not leak the value either.
func (s Sensitive) GoString() string { return Redacted }

// LogValue implements [slog.LogValuer] and returns [Redacted].
func (s Sensitive) LogValue() slog.Value { return slog.StringValue(Redacted) }

// MarshalYAML encodes [Redacted], so [Describe] never shows the value.
func (s Sensitive) MarshalYAML() (any, error) { return Redacted, nil }

// Format implements [fmt.Formatter] so that every verb, including %d and
// %x, prints [Redacted]: %q quotes it, others print it as is.
func (s Sensitive) Format(f fmt.State, verb rune) { formatSafe(f, verb, Redacted) }

// MarshalJSON encodes [Redacted] as a JSON string.
func (s Sensitive) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }

// MarshalText returns [Redacted].
func (s Sensitive) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// formatSafe writes text for any verb, quoted for %q. It ignores width and
// flags so that no other formatting path can reach the underlying value.
func formatSafe(f fmt.State, verb rune, text string) {
	if verb == 'q' {
		text = strconv.Quote(text)
	}
	_, _ = io.WriteString(f, text)
}

// lineError returns an error that yaml.v3 collects with the other decoding
// problems instead of stopping at the first one.
func lineError(node *yaml.Node, msg string) error {
	return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: %s", node.Line, msg)}}
}

func validEnvName(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	return validWord(s, "_")
}

// validVaultPath accepts slash-separated segments of letters, digits and
// "_.-", without empty, "." or ".." segments.
func validVaultPath(p string) bool {
	if p == "" {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." || !validWord(seg, "_.-") {
			return false
		}
	}
	return true
}

// validWord reports whether s is non-empty and holds only ASCII letters,
// digits and the bytes in extra.
func validWord(s, extra string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte(extra, c) >= 0 {
			continue
		}
		return false
	}
	return true
}

// printable reports whether s has no control characters or spaces.
func printable(s string) bool {
	for _, c := range s {
		if c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}
