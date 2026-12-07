package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
// The zero SecretRef is empty, meaning no reference. [ParseSecretRef], YAML
// and text decoding, and [Env] are the only ways to set one, and they
// reject any other text, so a literal secret cannot be loaded by mistake.
// Resolving a reference is the job of a secrets store, not of this package.
//
// Formatting with any fmt verb, LogValue, and YAML, JSON and text encoding,
// including as a map key, show the reference itself, which is safe to log.
type SecretRef struct {
	ref string // empty or valid
}

// ParseSecretRef checks that s is a valid reference and returns it. The
// error never contains s.
func ParseSecretRef(s string) (SecretRef, error) {
	if !validSecretRef(s) {
		return SecretRef{}, ErrInvalidSecretRef
	}
	return SecretRef{s}, nil
}

// IsZero reports whether r is the empty reference.
func (r SecretRef) IsZero() bool { return r.ref == "" }

// Validate returns [ErrInvalidSecretRef] for the empty reference and nil
// otherwise. Use it for a required secret.
func (r SecretRef) Validate() error {
	if r.IsZero() {
		return ErrInvalidSecretRef
	}
	return nil
}

// Scheme returns "env", "file" or "vault", or "" for the empty reference.
func (r SecretRef) Scheme() string {
	scheme, _, _ := strings.Cut(r.ref, "://")
	return scheme
}

// String returns the reference, or "" for the empty reference.
func (r SecretRef) String() string { return r.ref }

// LogValue implements [slog.LogValuer] and logs the same text as String.
func (r SecretRef) LogValue() slog.Value { return slog.StringValue(r.ref) }

// Format implements [fmt.Formatter] so that every verb, including %#v and
// %d, prints the same text as String: %q quotes it, others print it as is.
func (r SecretRef) Format(f fmt.State, verb rune) { formatSafe(f, verb, r.ref) }

// MarshalText returns the same text as String. JSON and YAML encoding,
// including of map keys, use it.
func (r SecretRef) MarshalText() ([]byte, error) { return []byte(r.ref), nil }

// UnmarshalText parses a reference like [ParseSecretRef]; empty text gives
// the empty reference.
func (r *SecretRef) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*r = SecretRef{}
		return nil
	}
	ref, err := ParseSecretRef(string(text))
	if err != nil {
		return err
	}
	*r = ref
	return nil
}

// UnmarshalYAML decodes a reference from a YAML string and rejects anything
// that is not a valid reference, or not a string (such as a value tagged
// !!int), reporting the line but not the text.
func (r *SecretRef) UnmarshalYAML(node *yaml.Node) error {
	if !isString(node) {
		return lineError(node, errSecretNotString)
	}
	ref, err := ParseSecretRef(node.Value)
	if err != nil {
		return lineError(node, err.Error())
	}
	*r = ref
	return nil
}

// validSecretRef reports whether s has one of the three reference forms.
func validSecretRef(s string) bool {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return false
	}
	switch scheme {
	case "env":
		return validEnvName(rest)
	case "file":
		return strings.HasPrefix(rest, "/") && rest != "/" && path.Clean(rest) == rest && printable(rest)
	case "vault":
		p, key, ok := strings.Cut(rest, "#")
		return ok && validVaultPath(p) && validWord(key, "_.-")
	}
	return false
}

// Sensitive is a string that must never be printed, such as a user name or
// an internal host name. Formatting with any fmt verb, LogValue, and YAML,
// JSON and text encoding all give [Redacted]; call
// [Sensitive.Reveal] to use the value. Create one with [NewSensitive], YAML
// or text decoding, or [Env].
//
// The value is held behind a pointer, so that fmt and slog, which print the
// unexported fields of a struct without calling their methods, show only
// an address when a Sensitive is such a field. With a pointer, == would
// compare identities rather than values, so Sensitive is made not
// comparable: == does not compile and it cannot be a map key. Compare
// values with
// Reveal, or whole configurations with [reflect.DeepEqual], which follows
// the pointer. The zero value is empty.
//
// Secrets (passwords, tokens, keys) do not belong in configuration at all:
// use a [SecretRef] for them.
type Sensitive struct {
	value *string // nil when empty; never written through, so copies are safe
	_     [0]func()
}

// NewSensitive returns a Sensitive holding s.
func NewSensitive(s string) Sensitive {
	if s == "" {
		return Sensitive{}
	}
	return Sensitive{value: &s}
}

// Reveal returns the value. Do not log it.
func (s Sensitive) Reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// IsZero reports whether the value is empty.
func (s Sensitive) IsZero() bool { return s.Reveal() == "" }

// String returns [Redacted].
func (s Sensitive) String() string { return Redacted }

// GoString returns [Redacted], so %#v does not leak the value either.
func (s Sensitive) GoString() string { return Redacted }

// LogValue implements [slog.LogValuer] and returns [Redacted].
func (s Sensitive) LogValue() slog.Value { return slog.StringValue(Redacted) }

// Format implements [fmt.Formatter] so that every verb, including %d and
// %x, prints [Redacted]: %q quotes it, others print it as is.
func (s Sensitive) Format(f fmt.State, verb rune) { formatSafe(f, verb, Redacted) }

// MarshalText returns [Redacted]. JSON and YAML encoding use it, so
// [Describe] never shows the value.
func (s Sensitive) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// UnmarshalText sets the value to text.
func (s *Sensitive) UnmarshalText(text []byte) error {
	*s = NewSensitive(string(text))
	return nil
}

// UnmarshalYAML decodes the value from a YAML string. Other nodes,
// including numbers and booleans such as 1234 (write "1234") and values
// with other tags such as !!int, are rejected without repeating them.
// As for a string field, null keeps the current value.
func (s *Sensitive) UnmarshalYAML(node *yaml.Node) error {
	var v string
	if !isString(node) || node.Decode(&v) != nil {
		return lineError(node, errSensitiveNotString)
	}
	*s = NewSensitive(v)
	return nil
}

// isString reports whether node is a YAML string: a scalar that resolves
// to the !!str tag, whether quoted, plain or tagged !!str. yaml.v3 never
// passes null to UnmarshalYAML.
func isString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str"
}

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

// printable reports whether s is valid UTF-8 of printable characters
// without spaces: no C0 or C1 controls (such as U+009B, a terminal escape),
// no line or paragraph separators, no format characters such as
// bidirectional overrides, and no other non-printing characters, which
// String and Format would otherwise write verbatim into logs.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c == ' ' || !unicode.IsPrint(c) {
			return false
		}
	}
	return true
}
