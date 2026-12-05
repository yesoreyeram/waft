package config

import (
	"bytes"
	"context"
	"encoding"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// MaxFileBytes is the largest configuration file [Load] reads.
const MaxFileBytes = 4 << 20

// Load reads the YAML file at path into dst, which must be a non-nil
// pointer, usually to a struct holding defaults. Fields missing from the
// file keep their current values. See [Decode] for the decoding rules.
//
// path must name a regular file of at most [MaxFileBytes]; directories,
// FIFOs and devices are rejected. Load stops when ctx is done.
func Load(ctx context.Context, path string, dst any) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	data, err := readFile(ctx, path, MaxFileBytes)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := Decode(data, dst); err != nil {
		return fmt.Errorf("config: %s: %w", path, err)
	}
	return nil
}

// Decode decodes the YAML document in data into dst strictly: keys that do
// not match a field, duplicate keys, values of the wrong type (including
// fractions such as 8080.5 for integer fields) and more than one document
// are errors. Errors are a [*DecodeError] that gives line numbers but never
// the offending values, which might be sensitive. Empty input leaves dst
// unchanged.
func Decode(data []byte, dst any) error {
	if v := reflect.ValueOf(dst); v.Kind() != reflect.Pointer || v.IsNil() {
		return errors.New("config: Decode needs a non-nil pointer")
	}
	// Parse first, so syntax errors are reported before dst is touched and
	// the node tree can be checked against the destination type.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return problem(err, "invalid YAML syntax")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &DecodeError{Problems: []string{"only one YAML document is allowed"}}
	}

	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	var problems []string
	if err := strict.Decode(dst); err != nil {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return problem(err, "invalid value")
		}
		for _, msg := range te.Errors {
			problems = append(problems, safeProblem(msg))
		}
	}
	problems = fractions(&root, reflect.TypeOf(dst), problems)
	if len(problems) > 0 {
		return &DecodeError{Problems: problems}
	}
	return nil
}

// DecodeError lists every problem found while decoding a YAML document,
// each prefixed with its line number when known, for example
// "line 3: field adress not found in type main.HTTP".
//
// The problems are rebuilt from the parts of the decoder's messages, never
// copied from them, so they do not contain values from the input. Mapping
// keys are shown only when they look like identifiers.
type DecodeError struct {
	Problems []string
}

// Error returns the problems, one per line.
func (e *DecodeError) Error() string {
	return strings.Join(e.Problems, "\n")
}

// errSecretNotString is the problem reported for a non-scalar secret
// reference.
const errSecretNotString = "secret reference must be a string"

// knownTags are the YAML tags that may appear in an error. Any other tag
// was written in the input and is not repeated.
var knownTags = []string{"!!str", "!!int", "!!float", "!!bool", "!!null", "!!map", "!!seq", "!!binary", "!!timestamp", "!!merge"}

var (
	lineRE      = regexp.MustCompile(`^(?:yaml: )?line ([0-9]+): `)
	definedAtRE = regexp.MustCompile(` already defined at line ([0-9]+)$`)
)

// problem turns an error that is not a list of type errors (a syntax
// error, an unknown anchor, the error of a custom unmarshaler) into a
// DecodeError holding a fixed description and the line number, if known.
func problem(err error, description string) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unknown anchor"):
		description = "unknown anchor referenced"
	case strings.Contains(msg, "excessive aliasing"):
		description = "document contains excessive aliasing"
	case strings.Contains(msg, "value contains itself"):
		description = "anchor value contains itself"
	}
	if m := lineRE.FindStringSubmatch(msg); m != nil {
		description = "line " + m[1] + ": " + description
	}
	return &DecodeError{Problems: []string{description}}
}

// safeProblem rebuilds one yaml.v3 type error message, such as
// "line 2: cannot unmarshal !!str `hunter2` into int", from its parts. It
// keeps the line number, standard tags, the Go type and identifier-like
// keys, but no value.
func safeProblem(msg string) string {
	m := lineRE.FindStringSubmatch(msg)
	if m == nil {
		return "invalid value"
	}
	line, rest := "line "+m[1]+": ", msg[len(m[0]):]
	switch {
	case rest == ErrInvalidSecretRef.Error() || rest == errSecretNotString:
		return line + rest // written by this package
	case strings.HasPrefix(rest, "cannot unmarshal "):
		tag, _, _ := strings.Cut(strings.TrimPrefix(rest, "cannot unmarshal "), " ")
		if !slices.Contains(knownTags, tag) {
			tag = "value"
		}
		// The Go type follows the last " into ": the value comes before it.
		if i := strings.LastIndex(rest, " into "); i >= 0 {
			return line + "cannot unmarshal " + tag + " into " + rest[i+len(" into "):]
		}
	case strings.HasPrefix(rest, "field "):
		for _, suffix := range []string{" not found in type ", " already set in type "} {
			if i := strings.LastIndex(rest, suffix); i >= 0 {
				name := rest[len("field "):i]
				if !safeKey(name) {
					name = "(name withheld)"
				}
				return line + "field " + name + suffix + rest[i+len(suffix):]
			}
		}
	case strings.HasPrefix(rest, "mapping key "):
		if at := definedAtRE.FindStringSubmatchIndex(rest); at != nil {
			first := rest[at[2]:at[3]]
			key, err := strconv.Unquote(rest[len("mapping key "):at[0]])
			if err != nil || !safeKey(key) {
				return line + "duplicate mapping key, first defined at line " + first
			}
			return line + "mapping key " + strconv.Quote(key) + " already defined at line " + first
		}
	}
	return line + "invalid value"
}

// safeKey reports whether a mapping key looks like an identifier, which is
// shown in errors to help find the mistake. Other keys are withheld.
func safeKey(s string) bool {
	return len(s) <= 64 && validWord(s, "_-.")
}

var (
	durationType        = reflect.TypeFor[time.Duration]()
	unmarshalerType     = reflect.TypeFor[yaml.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// fractions appends a problem for every number with a fractional part,
// such as 8080.9, bound for an integer field: yaml.v3 silently truncates
// those. It walks the node tree n alongside the destination type t, maps
// keys to fields as yaml.v3 does, and skips types that decode themselves.
func fractions(n *yaml.Node, t reflect.Type, problems []string) []string {
	n = resolve(n)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(unmarshalerType) || (n.Kind == yaml.ScalarNode && pt.Implements(textUnmarshalerType)) {
		return problems
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			problems = fractions(c, t, problems)
		}
	case yaml.ScalarNode:
		if isInteger(t) && n.ShortTag() == "!!float" {
			var f float64
			if n.Decode(&f) == nil && !math.IsInf(f, 0) && !math.IsNaN(f) && f != math.Trunc(f) {
				problems = append(problems, fmt.Sprintf("line %d: cannot unmarshal !!float with a fractional part into %s", n.Line, t))
			}
		}
	case yaml.SequenceNode:
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			for _, c := range n.Content {
				problems = fractions(c, t.Elem(), problems)
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := resolve(n.Content[i]), n.Content[i+1]
			switch {
			case k.ShortTag() == "!!merge":
				problems = merged(v, t, problems)
			case t.Kind() == reflect.Map:
				problems = fractions(k, t.Key(), problems)
				problems = fractions(v, t.Elem(), problems)
			case t.Kind() == reflect.Struct:
				if ft, ok := fieldType(t, k.Value); ok {
					problems = fractions(v, ft, problems)
				}
			}
		}
	}
	return problems
}

// merged checks the value of a "<<" merge key, a mapping or a sequence of
// mappings, merged into a value of type t.
func merged(v *yaml.Node, t reflect.Type, problems []string) []string {
	v = resolve(v)
	if v.Kind != yaml.SequenceNode {
		return fractions(v, t, problems)
	}
	for _, c := range v.Content {
		problems = fractions(c, t, problems)
	}
	return problems
}

// resolve follows aliases to the node they refer to. It is only called
// after yaml.v3 decoded the document, which rejects cyclic aliases.
func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func isInteger(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return t != durationType // yaml.v3 already rejects numbers for durations
	}
	return false
}

// fieldType returns the type of the field of struct t that yaml.v3 decodes
// key into, following yaml tags and ",inline" fields.
func fieldType(t reflect.Type, key string) (reflect.Type, bool) {
	var inlineMap reflect.Type
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "" && !strings.Contains(string(f.Tag), ":") {
			tag = string(f.Tag)
		}
		if tag == "-" {
			continue
		}
		name, flags, _ := strings.Cut(tag, ",")
		if slices.Contains(strings.Split(flags, ","), "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			switch ft.Kind() {
			case reflect.Struct:
				if got, ok := fieldType(ft, key); ok {
					return got, true
				}
			case reflect.Map:
				inlineMap = ft.Elem()
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if name == key {
			return f.Type, true
		}
	}
	return inlineMap, inlineMap != nil
}

// readFile reads the regular file at path, failing if it is larger than
// limit or when ctx is done.
func readFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	// Check before opening: opening a FIFO blocks until a writer appears.
	before, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Check again: the path may have been replaced in between.
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(ctxReader{ctx, f}, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// ctxReader stops reading once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
