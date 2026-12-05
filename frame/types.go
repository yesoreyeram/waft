package frame

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Kind is the kind of values a field holds.
type Kind uint8

// The kinds a field can hold. Adding a kind requires an ADR, because every
// adapter must support it.
const (
	KindInvalid Kind = iota
	Bool             // bool
	Int64            // int64
	Float64          // float64
	String           // string
	Time             // time.Time
	Duration         // time.Duration
	Bytes            // []byte
	JSON             // json.RawMessage, for nested values that cannot be flattened
)

var kindNames = [...]string{
	KindInvalid: "invalid",
	Bool:        "bool",
	Int64:       "int64",
	Float64:     "float64",
	String:      "string",
	Time:        "time",
	Duration:    "duration",
	Bytes:       "bytes",
	JSON:        "json",
}

// String returns the lower-case name of the kind, as used in the wire format.
func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", k)
}

// Valid reports whether k is one of the declared kinds.
func (k Kind) Valid() bool { return k > KindInvalid && k <= JSON }

// ParseKind returns the kind with the given name. Its error does not quote
// name, which may be untrusted input.
func ParseKind(name string) (Kind, error) {
	for k, n := range kindNames {
		if n == name && Kind(k) != KindInvalid {
			return Kind(k), nil
		}
	}
	return KindInvalid, fmt.Errorf("%w: unknown kind", ErrInvalid) // name may be untrusted input
}

// Type is the type of a field: its kind and whether it may hold nulls.
type Type struct {
	Kind     Kind
	Nullable bool
}

// NonNull returns the non-nullable type of kind k.
func NonNull(k Kind) Type { return Type{Kind: k} }

// NullableOf returns the nullable type of kind k.
func NullableOf(k Kind) Type { return Type{Kind: k, Nullable: true} }

// String returns the type name, with a trailing "?" when nullable
// (for example "int64?").
func (t Type) String() string {
	if t.Nullable {
		return t.Kind.String() + "?"
	}
	return t.Kind.String()
}

// ParseType parses a type name such as "float64" or "float64?".
func ParseType(s string) (Type, error) {
	name, nullable := strings.CutSuffix(s, "?")
	k, err := ParseKind(name)
	if err != nil {
		return Type{}, err
	}
	return Type{Kind: k, Nullable: nullable}, nil
}

// Value is the set of Go types that field values can have. Each kind maps to
// exactly one Go type: Bool to bool, Int64 to int64, Float64 to float64,
// String to string, Time to time.Time, Duration to time.Duration, Bytes to
// []byte and JSON to json.RawMessage.
type Value interface {
	bool | int64 | float64 | string | time.Time | time.Duration | []byte | json.RawMessage
}

// Null is a value that may be null. It has the same shape as sql.Null.
type Null[T any] struct {
	V     T
	Valid bool
}
