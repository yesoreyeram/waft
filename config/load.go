package config

import (
	"bytes"
	"context"
	"encoding"
	"errors"
	"fmt"
	"io"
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
// floats such as 8080.0 or 1e3 for integer fields: integers must be
// written as integers) and more than one document are errors, as are
// documents too large to decode quickly once aliases are expanded. Errors
// are a [*DecodeError] that gives line numbers but never the offending
// values, which might be sensitive. Empty input leaves dst unchanged.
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
	if err := preflight(&root); err != nil {
		return err
	}

	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	c := checker{budget: maxVisits}
	if err := strict.Decode(dst); err != nil {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return problem(err, "invalid value")
		}
		names := newTrusted(&root, reflect.TypeOf(dst))
		for _, msg := range te.Errors {
			c.add(names.safeProblem(msg))
		}
	}
	c.check(&root, reflect.TypeOf(dst), nil)
	if len(c.problems) > 0 {
		return &DecodeError{Problems: c.problems}
	}
	return nil
}

// DecodeError lists every problem found while decoding a YAML document,
// each prefixed with its line number when known, for example
// "line 3: field adress not found in type main.HTTP".
//
// The problems are rebuilt from the parts of the decoder's messages, never
// copied from them, so they do not contain values from the input. Go types
// are shown only when they are reachable from the destination type, and
// mapping keys only when they are keys of the document on that line and
// look like identifiers.
type DecodeError struct {
	Problems []string
}

// Error returns the problems, one per line.
func (e *DecodeError) Error() string {
	return strings.Join(e.Problems, "\n")
}

// Problems reported by the UnmarshalYAML methods of this package.
const (
	errSecretNotString    = "secret reference must be a string"
	errSensitiveNotString = "sensitive value must be a string"
)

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

// trusted holds the names a problem may show: the Go types reachable from
// the destination type, and the mapping keys of the document, each with
// its line. yaml.v3 messages and those of custom unmarshalers look alike,
// so a name in a message is shown only if it is one of these.
type trusted struct {
	types map[string]bool
	keys  map[string]bool // "line:key"
}

func newTrusted(root *yaml.Node, t reflect.Type) trusted {
	tr := trusted{types: map[string]bool{}, keys: map[string]bool{}}
	tr.addType(t)
	tr.addKeys(root)
	return tr
}

func (tr trusted) addType(t reflect.Type) {
	if tr.types[t.String()] {
		return
	}
	tr.types[t.String()] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		tr.addType(t.Elem())
	case reflect.Map:
		tr.addType(t.Key())
		tr.addType(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			tr.addType(t.Field(i).Type)
		}
	}
}

// addKeys records the scalar keys of every mapping under n. It does not
// follow aliases, so it visits each node once.
func (tr trusted) addKeys(n *yaml.Node) {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Kind == yaml.ScalarNode {
			tr.keys[strconv.Itoa(c.Line)+":"+c.Value] = true
		}
		tr.addKeys(c)
	}
}

// safeProblem rebuilds one yaml.v3 type error message, such as
// "line 2: cannot unmarshal !!str `hunter2` into int", from its parts. It
// keeps the line number, standard tags, and trusted types and keys, but
// no value.
func (tr trusted) safeProblem(msg string) string {
	m := lineRE.FindStringSubmatch(msg)
	if m == nil {
		return "invalid value"
	}
	num, rest := m[1], msg[len(m[0]):]
	line := "line " + num + ": "
	switch {
	case rest == ErrInvalidSecretRef.Error() || rest == errSecretNotString || rest == errSensitiveNotString:
		return line + rest // written by this package
	case strings.HasPrefix(rest, "cannot unmarshal "):
		tag, _, _ := strings.Cut(strings.TrimPrefix(rest, "cannot unmarshal "), " ")
		if !slices.Contains(knownTags, tag) {
			tag = "value"
		}
		// The Go type follows the last " into ": the value comes before it.
		if i := strings.LastIndex(rest, " into "); i >= 0 && tr.types[rest[i+len(" into "):]] {
			return line + "cannot unmarshal " + tag + " into " + rest[i+len(" into "):]
		}
		return line + "cannot unmarshal " + tag
	case strings.HasPrefix(rest, "field "):
		for _, suffix := range []string{" not found in type ", " already set in type "} {
			i := strings.LastIndex(rest, suffix)
			if i < 0 {
				continue
			}
			name := rest[len("field "):i]
			if !tr.keys[num+":"+name] {
				return line + "invalid value"
			}
			if !safeKey(name) {
				name = "(name withheld)"
			}
			problem := line + "field " + name + strings.TrimSuffix(suffix, " in type ")
			if typ := rest[i+len(suffix):]; tr.types[typ] {
				problem += " in type " + typ
			}
			return problem
		}
	case strings.HasPrefix(rest, "mapping key "):
		if at := definedAtRE.FindStringSubmatchIndex(rest); at != nil {
			first := rest[at[2]:at[3]]
			key, err := strconv.Unquote(rest[len("mapping key "):at[0]])
			if err != nil || !tr.keys[num+":"+key] || !safeKey(key) {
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
	stringType          = reflect.TypeFor[string]()
	anyType             = reflect.TypeFor[any]()
	unmarshalerType     = reflect.TypeFor[yaml.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// Limits on the work of decoding, checked by [preflight] before yaml.v3
// decodes anything. Both count an alias as a copy of its anchor, as
// yaml.v3 decodes it.
const (
	// maxNodes bounds the nodes of the document.
	maxNodes = 1 << 22
	// maxKeyPairs bounds the pairs of keys yaml.v3 compares to find
	// duplicates: it compares every key of a mapping with every other.
	// A single mapping may hold about 8,000 keys.
	maxKeyPairs = 1 << 25
	// maxVisits bounds the visits of the float check, which visits each
	// node once, and the keys of merged mappings once more.
	maxVisits = 2 * maxNodes
)

// errTooComplex is reported when a document exceeds the limits.
const errTooComplex = "document is too complex to check"

// size is the size of a node and its children, aliases expanded.
type size struct{ nodes, pairs int64 }

// preflight checks the parsed document in time linear in its size, so
// that yaml.v3 decodes only documents it can decode quickly: within the
// limits and without duplicate mapping keys, for which yaml.v3 records an
// error per pair of copies.
func preflight(root *yaml.Node) error {
	_, err := measure(root, map[*yaml.Node]size{})
	return err
}

// measure returns the size of n, or an error for a duplicate key or a
// document over the limits. sizes holds the sizes of the anchors measured
// so far: an alias always follows its anchor in the document.
func measure(n *yaml.Node, sizes map[*yaml.Node]size) (size, error) {
	if n.Kind == yaml.AliasNode {
		s, ok := sizes[n.Alias]
		if !ok {
			// The parser accepts only known anchors, so this one
			// encloses the alias.
			return size{}, &DecodeError{Problems: []string{"anchor value contains itself"}}
		}
		return s, nil
	}
	s := size{nodes: 1}
	if n.Kind == yaml.MappingNode {
		if err := duplicateKeys(n); err != nil {
			return size{}, err
		}
		k := int64(len(n.Content) / 2)
		s.pairs = k * (k - 1) / 2
	}
	for _, child := range n.Content {
		if s.nodes > maxNodes || s.pairs > maxKeyPairs {
			break
		}
		cs, err := measure(child, sizes)
		if err != nil {
			return size{}, err
		}
		s.nodes += cs.nodes
		s.pairs += cs.pairs
	}
	if s.nodes > maxNodes || s.pairs > maxKeyPairs {
		return size{}, &DecodeError{Problems: []string{errTooComplex}}
	}
	if n.Anchor != "" {
		sizes[n] = s
	}
	return s, nil
}

// duplicateKeys reports the first key of mapping n that repeats an earlier
// one. Keys are compared as yaml.v3 compares them, by kind and text, but
// with a map instead of every pair.
func duplicateKeys(n *yaml.Node) error {
	type key struct {
		kind  yaml.Kind
		value string
	}
	first := make(map[key]int, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		line, ok := first[key{k.Kind, k.Value}]
		if !ok {
			first[key{k.Kind, k.Value}] = k.Line
			continue
		}
		msg := fmt.Sprintf("line %d: duplicate mapping key, first defined at line %d", k.Line, line)
		if k.Kind == yaml.ScalarNode && safeKey(k.Value) {
			msg = fmt.Sprintf("line %d: mapping key %q already defined at line %d", k.Line, k.Value, line)
		}
		return &DecodeError{Problems: []string{msg}}
	}
	return nil
}

// checker reports every float, such as 8080.0 or 1e3, bound for an integer
// field. yaml.v3 converts those through float64, which truncates fractions
// and rounds large values: 9007199254740993.0 becomes 9007199254740992.
type checker struct {
	problems []string
	reported map[string]bool
	budget   int                // visits left
	active   map[visit]bool     // node and type pairs being checked, to stop at cycles
	keys     map[visit]mergeKey // merge keys decoded so far
}

type visit struct {
	n *yaml.Node
	t reflect.Type
}

type mergeKey struct {
	id any
	ok bool
}

// add records problem p, unless it was already reported, as it is when
// yaml.v3 also rejects the value.
func (c *checker) add(p string) {
	if c.reported[p] {
		return
	}
	if c.reported == nil {
		c.reported = map[string]bool{}
	}
	c.reported[p] = true
	c.problems = append(c.problems, p)
}

// spend uses a visit, reporting false once there are none left.
func (c *checker) spend() bool {
	if c.budget == 0 {
		return false
	}
	if c.budget--; c.budget == 0 {
		c.add(errTooComplex)
		return false
	}
	return true
}

// check walks the node tree n alongside the destination type t, maps keys
// to fields as yaml.v3 does, and skips types that decode themselves. seen
// is nil, or the keys already set when n is merged into another mapping.
func (c *checker) check(n *yaml.Node, t reflect.Type, seen map[any]bool) {
	n = resolve(n)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(unmarshalerType) || (n.Kind == yaml.ScalarNode && pt.Implements(textUnmarshalerType)) {
		return
	}
	if !c.spend() {
		return
	}
	v := visit{n, t}
	if c.active[v] {
		return // a merge that includes itself; yaml.v3 reports it
	}
	if c.active == nil {
		c.active = map[visit]bool{}
	}
	c.active[v] = true
	defer delete(c.active, v)

	switch n.Kind {
	case yaml.DocumentNode:
		for _, child := range n.Content {
			c.check(child, t, nil)
		}
	case yaml.ScalarNode:
		if isInteger(t) && n.ShortTag() == "!!float" {
			c.add(fmt.Sprintf("line %d: cannot unmarshal !!float into %s", n.Line, t))
		}
	case yaml.SequenceNode:
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			for _, child := range n.Content {
				c.check(child, t.Elem(), nil)
			}
		}
	case yaml.MappingNode:
		c.mapping(n, t, seen)
	}
}

// mapping checks the entries of mapping n that yaml.v3 assigns to a value
// of type t. As in yaml.v3, keys written in a mapping win over merged ones,
// and earlier mappings of a merge sequence win over later ones, so values
// that a key in seen shadows are skipped. Every key scanned costs a visit,
// skipped ones included.
//
// Keys are compared as yaml.v3 compares them: the mapping's own keys
// decoded as any, so "1" and 1 differ, and merged keys decoded into the
// key type of the destination (string for a struct).
func (c *checker) mapping(n *yaml.Node, t reflect.Type, seen map[any]bool) {
	keyType := stringType
	if t.Kind() == reflect.Map {
		keyType = t.Key()
	}
	var merge *yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !c.spend() {
			return
		}
		if isMerge(n.Content[i]) {
			merge = n.Content[i+1] // yaml.v3 uses the last one
			continue
		}
		k, v := resolve(n.Content[i]), n.Content[i+1]
		if seen != nil {
			id, ok := c.decodeKey(k, keyType)
			if !ok || seen[id] {
				continue // yaml.v3 skips both
			}
			seen[id] = true
		}
		switch t.Kind() {
		case reflect.Map:
			c.check(k, t.Key(), nil)
			c.check(v, t.Elem(), nil)
		case reflect.Struct:
			if ft, ok := fieldType(t, k.Value); ok {
				c.check(v, ft, nil)
			}
		}
	}
	if merge == nil {
		return
	}
	if seen == nil {
		seen = map[any]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			if !c.spend() {
				return
			}
			if id, ok := c.decodeKey(resolve(n.Content[i]), anyType); ok {
				seen[id] = true
			}
		}
	}
	merge = resolve(merge)
	items := []*yaml.Node{merge}
	if merge.Kind == yaml.SequenceNode {
		items = merge.Content
	}
	for _, m := range items {
		c.check(m, t, seen)
	}
}

// isMerge reports whether key n is a merge key "<<", as yaml.v3 decides.
func isMerge(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "<<" && (n.Tag == "" || n.Tag == "!" || n.ShortTag() == "!!merge")
}

// decodeKey decodes key k into a value of type t, the identity yaml.v3
// gives the key when it applies merges. Keys of any kind count, mappings
// included when t is a struct. It fails for keys that yaml.v3 cannot use
// as merge keys either: those that do not decode into t, and those that
// decode into values that are not comparable, such as maps and slices.
func (c *checker) decodeKey(k *yaml.Node, t reflect.Type) (any, bool) {
	v := visit{k, t}
	if got, ok := c.keys[v]; ok {
		return got.id, got.ok
	}
	if c.keys == nil {
		c.keys = map[visit]mergeKey{}
	}
	var got mergeKey
	p := reflect.New(t)
	if k.Decode(p.Interface()) == nil && p.Elem().Comparable() {
		got = mergeKey{p.Elem().Interface(), true}
	}
	c.keys[v] = got
	return got.id, got.ok
}

// resolve follows an alias to the node it refers to, which is never an
// alias itself.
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
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(ctxReader{ctx, f}, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// checkRegular returns f if it is a regular file, and closes it otherwise.
// It checks the open file, not the path, which may have been replaced.
func checkRegular(f *os.File, path string) (*os.File, error) {
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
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
