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
// FIFOs and devices are rejected. Load stops when ctx is done, and never
// reports success once it is: it returns ctx.Err(), with dst unchanged if
// ctx was done before decoding into dst began, and possibly updated if it
// was done while or after dst was decoded.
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
	if err := decode(ctx, data, dst); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			return fmt.Errorf("config: %w", err)
		}
		return fmt.Errorf("config: %s: %w", path, err)
	}
	return nil
}

// Decode decodes the YAML document in data into dst strictly: keys that do
// not match a field, duplicate keys, values of the wrong type (including
// floats such as 8080.0 or 1e3 for integer fields: integers must be
// written as integers), arrays of the wrong length and more than one
// document are errors, as are documents too large to decode quickly once
// aliases are expanded.
//
// Decode accepts the subset of YAML that configuration files need: every
// mapping key must be an untagged string, plain or quoted (or the merge
// key <<), so keys such as 1, true, ~, !!binary cG9ydA== or [a] are
// errors, and every map that yaml.v3 decodes into dst must have keys of
// type string. A destination type holding any other map, or a pointer to
// a yaml.Node (yaml.v3 decodes it as a struct; use a yaml.Node), is an
// error before decoding.
//
// Decode first checks the document against the type of dst without
// running any custom unmarshaler, and reports every problem it finds with
// its line, leaving dst unchanged. Values of types that decode themselves
// (with UnmarshalYAML, or UnmarshalText for scalars), other than this
// package's [SecretRef] and [Sensitive], of interface types other than
// any, and yaml.Node values are not checked then. Only if the check finds
// nothing does yaml.v3 decode into dst, running each custom unmarshaler
// once. If one of them fails or panics, Decode reports a single problem
// without a line or the unmarshaler's message, and dst may be partly
// updated. The same holds for yaml.v3's limit on the share of aliases,
// which depends on what yaml.v3 decodes and so is found only while
// decoding: Decode then reports "document contains excessive aliasing",
// and dst may be partly updated.
//
// Errors are a [*DecodeError] that never gives the offending values, which
// might be sensitive. Empty input leaves dst unchanged.
func Decode(data []byte, dst any) error {
	return decode(context.Background(), data, dst)
}

// decode is [Decode], checking ctx between its stages. Whenever ctx is
// done by the time it returns, it returns ctx.Err(), whatever the stages
// found; it stops before dst is touched when it can.
func decode(ctx context.Context, data []byte, dst any) error {
	err := decodeStages(ctx, data, dst)
	if ctxErr := ctx.Err(); ctxErr != nil {
		// Whatever the stages returned, success, a problem or an error from
		// an unmarshaler that saw the cancellation: a done context wins.
		return ctxErr
	}
	return err
}

func decodeStages(ctx context.Context, data []byte, dst any) error {
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return errors.New("config: Decode needs a non-nil pointer")
	}
	if err := checkType(v.Type().Elem(), map[reflect.Type]bool{}); err != nil {
		return err
	}
	// Parse first, so syntax errors are reported before dst is touched and
	// the node tree can be checked against the destination type.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return syntaxProblem(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &DecodeError{Problems: []string{"only one YAML document is allowed"}}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := preflight(&root); err != nil {
		return err
	}
	c := checker{budget: maxVisits}
	c.check(&root, v.Type().Elem(), nil)
	if len(c.problems) > 0 {
		return &DecodeError{Problems: c.problems}
	}
	if err := ctx.Err(); err != nil { // the last point where dst is unchanged
		return err
	}
	return decodeOnce(data, dst)
}

// errRejected is the problem reported when decoding fails after the check
// found nothing: a custom unmarshaler rejected a value or panicked. Its
// message and panic value may quote the input, so neither is shown.
const errRejected = "a value was rejected by its type's unmarshaler"

// decodeOnce decodes data into dst with yaml.v3, the only place where
// custom unmarshalers run.
func decodeOnce(data []byte, dst any) (err error) {
	defer func() {
		if recover() != nil {
			err = &DecodeError{Problems: []string{errRejected}}
		}
	}()
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	if err := strict.Decode(dst); err != nil {
		// yaml.v3 also limits the share of aliases in what it decodes, by
		// a measure that depends on dst; its message quotes nothing.
		if err.Error() == "yaml: "+errAliasing {
			return &DecodeError{Problems: []string{errAliasing}}
		}
		return &DecodeError{Problems: []string{errRejected}}
	}
	return nil
}

const errAliasing = "document contains excessive aliasing"

// DecodeError lists every problem found while decoding a YAML document,
// each prefixed with its line number when known, for example
// "line 3: field adress not found in type main.HTTP".
//
// The problems are written by this package from the parsed document and
// the destination type, never copied from the messages of yaml.v3 or of
// custom unmarshalers, so they do not contain values from the input. Line
// numbers are those of the document's nodes, and mapping keys are shown
// only when they look like identifiers.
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

var lineRE = regexp.MustCompile(`^(?:yaml: )?line ([0-9]+): `)

// syntaxProblem describes an error of the YAML parser. No custom code runs
// while parsing, so a line number in the message is the parser's own.
func syntaxProblem(err error) error {
	msg, description := err.Error(), "invalid YAML syntax"
	if strings.Contains(msg, "unknown anchor") {
		description = "unknown anchor referenced"
	}
	if m := lineRE.FindStringSubmatch(msg); m != nil {
		description = "line " + m[1] + ": " + description
	}
	return &DecodeError{Problems: []string{description}}
}

// safeKey reports whether a mapping key looks like an identifier, which is
// shown in errors to help find the mistake. Other keys are withheld.
func safeKey(s string) bool {
	return len(s) <= 64 && validWord(s, "_-.")
}

var (
	durationType        = reflect.TypeFor[time.Duration]()
	stringType          = reflect.TypeFor[string]()
	nodeType            = reflect.TypeFor[yaml.Node]()
	unmarshalerType     = reflect.TypeFor[yaml.Unmarshaler]()
	obsoleteType        = reflect.TypeFor[interface{ UnmarshalYAML(func(any) error) error }]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// hasHook reports whether yaml.v3 passes values of type t, unless null, to
// their own UnmarshalYAML method.
func hasHook(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return pt.Implements(unmarshalerType) || pt.Implements(obsoleteType)
}

// checkType rejects a destination type t holding a map, where yaml.v3
// decodes into it, whose keys are not of type string. Merged keys then
// compare as yaml.v3 compares them, by their text: keys of other types
// compare by identity (pointers), by decoded value (1 and 1.0) or by type
// (a named string type never matches a mapping's own keys).
//
// It also rejects pointer types that point to themselves, such as
// type P *P, whose pointers never end (see [deref]), and pointers to
// yaml.Node, which yaml.v3 decodes as a struct
// rather than as the raw subtree it stores in a yaml.Node.
func checkType(t reflect.Type, done map[reflect.Type]bool) error {
	if done[t] || t == nodeType || hasHook(t) {
		return nil
	}
	done[t] = true
	switch t.Kind() {
	case reflect.Pointer:
		if t.Elem() == nodeType {
			return fmt.Errorf("config: %s is not supported: use yaml.Node", t)
		}
		if _, ok := deref(t); !ok {
			return fmt.Errorf("config: %s is not supported: it is a pointer to itself", t)
		}
		return checkType(t.Elem(), done)
	case reflect.Slice, reflect.Array:
		return checkType(t.Elem(), done)
	case reflect.Map:
		if t.Key() != stringType {
			return fmt.Errorf("config: %s is not supported: map keys must be of type string", t)
		}
		return checkType(t.Elem(), done)
	case reflect.Struct:
		if inlineRepeats(t, map[reflect.Type]bool{}) {
			return fmt.Errorf("config: %s is not supported: it inlines itself, a pointer to itself, or the same struct more than once", t)
		}
		return checkFields(t, done)
	}
	return nil
}

// checkFields checks the fields of struct t that yaml.v3 decodes into, as
// its getStructInfo flattens them. yaml.v3 decodes an inline map's values
// itself and flattens an inlined struct into t unless the struct has a
// (new-style) UnmarshalYAML method, whatever other methods the map or
// struct type has: a legacy UnmarshalYAML or one on an inline map type is
// never called. Their contents are checked here even where [hasHook]
// would exempt the type as an ordinary field. [inlineRepeats] has passed
// for t, so the inline tree is finite.
func checkFields(t reflect.Type, done map[reflect.Type]bool) error {
	for i := range t.NumField() {
		f := t.Field(i)
		_, inline, ok := fieldKey(f)
		switch {
		case !ok:
			continue
		case !inline:
			if err := checkType(f.Type, done); err != nil {
				return err
			}
			continue
		case f.Type.Kind() == reflect.Map:
			if f.Type.Key() != stringType {
				return fmt.Errorf("config: %s is not supported: map keys must be of type string", f.Type)
			}
			if err := checkType(f.Type.Elem(), done); err != nil {
				return err
			}
			continue
		}
		ft, ok := deref(f.Type)
		if !ok {
			return fmt.Errorf("config: %s is not supported: it is a pointer to itself", f.Type)
		}
		if ft.Kind() != reflect.Struct || reflect.PointerTo(ft).Implements(unmarshalerType) {
			continue // yaml.v3 rejects the field, or the struct decodes itself
		}
		if err := checkFields(ft, done); err != nil {
			return err
		}
	}
	return nil
}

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
	// maxScalarBytes bounds the scalar text of the document, so that an
	// alias of a large scalar cannot make yaml.v3 decode it many times.
	maxScalarBytes = 16 * MaxFileBytes
	// maxVisits bounds the visits of the check, which visits each node
	// once for each type it decodes into, and the keys of merged mappings
	// once more.
	maxVisits = 2 * maxNodes
)

// errTooComplex is reported when a document exceeds the limits.
const errTooComplex = "document is too complex to check"

// errSelfAlias is reported for an alias inside its own anchor, even where
// yaml.v3 would store it in a yaml.Node without expanding it.
const errSelfAlias = "anchor value contains itself"

// size is the size of a node and its children, aliases expanded.
type size struct{ nodes, pairs, bytes int64 }

// over reports whether s exceeds a limit.
func (s size) over() bool {
	return s.nodes > maxNodes || s.pairs > maxKeyPairs || s.bytes > maxScalarBytes
}

// preflight checks the parsed document in time linear in its size, so
// that yaml.v3 decodes only documents it can decode quickly: within the
// limits and without duplicate mapping keys, for which yaml.v3 records an
// error per pair of copies. It also rejects keys that are not untagged
// strings.
func preflight(root *yaml.Node) error {
	_, err := measure(root, map[*yaml.Node]size{})
	return err
}

// measure returns the size of n, or an error for a bad or duplicate key or
// a document over the limits. sizes holds the sizes of the anchors
// measured so far: an alias always follows its anchor in the document.
func measure(n *yaml.Node, sizes map[*yaml.Node]size) (size, error) {
	if n.Kind == yaml.AliasNode {
		s, ok := sizes[n.Alias]
		if !ok {
			// The parser accepts only known anchors, so this one
			// encloses the alias.
			return size{}, &DecodeError{Problems: []string{errSelfAlias}}
		}
		return s, nil
	}
	s := size{nodes: 1, bytes: int64(len(n.Value))}
	if n.Kind == yaml.MappingNode {
		if err := checkKeys(n); err != nil {
			return size{}, err
		}
		k := int64(len(n.Content) / 2)
		s.pairs = k * (k - 1) / 2
	}
	for _, child := range n.Content {
		if s.over() {
			break
		}
		cs, err := measure(child, sizes)
		if err != nil {
			return size{}, err
		}
		s.nodes += cs.nodes
		s.pairs += cs.pairs
		s.bytes += cs.bytes
	}
	if s.over() {
		return size{}, &DecodeError{Problems: []string{errTooComplex}}
	}
	if n.Anchor != "" {
		sizes[n] = s
	}
	return s, nil
}

// checkKeys reports the first key of mapping n that is not an untagged
// string, plain or quoted, or the merge key, or that repeats an earlier
// key. Such keys decode to their text, so they are compared by text.
func checkKeys(n *yaml.Node) error {
	first := make(map[string]int, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode || k.Style&yaml.TaggedStyle != 0 || (k.ShortTag() != "!!str" && !isMerge(k)) {
			return &DecodeError{Problems: []string{fmt.Sprintf("line %d: mapping key must be an untagged string", k.Line)}}
		}
		line, ok := first[k.Value]
		if !ok {
			first[k.Value] = k.Line
			continue
		}
		msg := fmt.Sprintf("line %d: duplicate mapping key, first defined at line %d", k.Line, line)
		if safeKey(k.Value) {
			msg = fmt.Sprintf("line %d: mapping key %q already defined at line %d", k.Line, k.Value, line)
		}
		return &DecodeError{Problems: []string{msg}}
	}
	return nil
}

// checker walks the node tree alongside the destination type as yaml.v3
// decodes it and reports the problems yaml.v3 would find, with their
// lines, without running custom unmarshalers. It also reports every float,
// such as 8080.0 or 1e3, bound for an integer field: yaml.v3 converts
// those through float64, which truncates fractions and rounds large
// values, so 9007199254740993.0 becomes 9007199254740992.
type checker struct {
	problems []string
	reported map[report]bool
	budget   int            // visits left
	done     map[visit]bool // node and type pairs checked, outside merges
}

type visit struct {
	n *yaml.Node
	t reflect.Type
}

// report identifies a problem by the node it is about and its text, so
// separate values on one line stay separate problems while a node checked
// again, as merges can, is reported once.
type report struct {
	n *yaml.Node
	p string
}

// add records problem p about node n, unless it was already reported.
func (c *checker) add(n *yaml.Node, p string) {
	if len(c.problems) > maxProblems {
		return // full: nothing more is kept
	}
	r := report{n, p}
	if c.reported[r] {
		return
	}
	if c.reported == nil {
		c.reported = map[report]bool{}
	}
	c.reported[r] = true
	switch {
	case len(c.problems) < maxProblems:
		c.problems = append(c.problems, p)
	default:
		// Full: the walk stops, and the reports are no longer needed.
		c.problems = append(c.problems, errMoreProblems)
		c.reported = nil
	}
}

// maxProblems bounds the problems a DecodeError lists; past it, the list
// ends with errMoreProblems and the check stops, keeping nothing more.
const maxProblems = 100

const errMoreProblems = "more problems not shown"

// spend uses a visit, reporting false once there are none left.
func (c *checker) spend() bool {
	if c.budget == 0 || len(c.problems) > maxProblems {
		return false
	}
	if c.budget--; c.budget == 0 {
		c.add(nil, errTooComplex)
		return false
	}
	return true
}

// ownTypes are this package's types whose UnmarshalYAML methods have no
// side effects and report problems without quoting the input, so the
// check runs them too.
var ownTypes = map[reflect.Type]bool{
	reflect.TypeFor[SecretRef](): true,
	reflect.TypeFor[Sensitive](): true,
}

// check walks the node tree n alongside the destination type t, maps keys
// to fields as yaml.v3 does, and skips values that custom code decodes.
// seen is nil, or the keys already set when n is merged into another
// mapping.
func (c *checker) check(n *yaml.Node, t reflect.Type, seen map[string]bool) {
	n = resolve(n)
	if t == nodeType || !c.spend() {
		return // a yaml.Node holds the raw subtree
	}
	if n.Kind == yaml.DocumentNode {
		for _, child := range n.Content {
			c.check(child, t, nil)
		}
		return
	}
	t, _ = deref(t) // checkType rejected pointer cycles
	// An alias decodes as its anchor does, so each node is checked once
	// for each type, however many aliases repeat it. Merged mappings
	// depend on the keys already seen. Preflight rejected cycles.
	if v := (visit{n, t}); seen == nil {
		if c.done[v] {
			return
		}
		if c.done == nil {
			c.done = map[visit]bool{}
		}
		c.done[v] = true
	}

	line, k, scalar := fmt.Sprintf("line %d: ", n.Line), t.Kind(), n.Kind == yaml.ScalarNode
	switch {
	case scalar && n.ShortTag() == "!!null":
		c.decode(n, t) // yaml.v3 runs no custom code for null
	case ownTypes[t]:
		var te *yaml.TypeError
		if err := reflect.New(t).Interface().(yaml.Unmarshaler).UnmarshalYAML(n); errors.As(err, &te) {
			for _, p := range te.Errors {
				c.add(n, p)
			}
		}
	case hasHook(t), k == reflect.Interface && t.NumMethod() > 0,
		scalar && reflect.PointerTo(t).Implements(textUnmarshalerType):
		// Custom code decodes these values, once, after the check.
	case scalar && isInteger(t) && n.ShortTag() == "!!float":
		c.add(n, line+"cannot unmarshal !!float into "+t.String())
	case n.Kind == yaml.SequenceNode && (k == reflect.Slice || k == reflect.Array || k == reflect.Interface):
		if k == reflect.Array && t.Len() != len(n.Content) {
			c.add(n, fmt.Sprintf("%sinvalid array: want %d elements but got %d", line, t.Len(), len(n.Content)))
		}
		for _, child := range n.Content {
			c.check(child, elemType(t), nil)
		}
	case n.Kind == yaml.MappingNode && (k == reflect.Struct || k == reflect.Map || k == reflect.Interface):
		c.mapping(n, t, seen)
	default:
		c.decode(n, t)
	}
}

// decode reports n if yaml.v3 does not decode it into a value of type t.
// It is called only for a single node that yaml.v3 decodes without custom
// code and without looking at its children: a scalar, or a node of the
// wrong kind for t. Only the line and the type are reported.
func (c *checker) decode(n *yaml.Node, t reflect.Type) {
	if n.Decode(reflect.New(t).Interface()) != nil {
		c.add(n, fmt.Sprintf("line %d: invalid value for %s", n.Line, t))
	}
}

// mapping checks the entries of mapping n that yaml.v3 assigns to a value
// of type t. As in yaml.v3, keys written in a mapping win over merged ones,
// and earlier mappings of a merge sequence win over later ones, so values
// that a key in seen shadows are skipped. Every key scanned costs a visit,
// skipped ones included. Keys are untagged strings, compared by text.
func (c *checker) mapping(n *yaml.Node, t reflect.Type, seen map[string]bool) {
	var merge *yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !c.spend() {
			return
		}
		k, v := n.Content[i], n.Content[i+1]
		if isMerge(k) {
			merge = v
			continue
		}
		if seen != nil {
			if seen[k.Value] {
				continue // yaml.v3 skips it
			}
			seen[k.Value] = true
		}
		if t.Kind() != reflect.Struct {
			c.check(v, elemType(t), nil)
		} else if ft := fieldType(t, k.Value, true); ft != nil {
			c.check(v, ft, nil)
		} else {
			name := k.Value
			if !safeKey(name) {
				name = "(name withheld)"
			}
			c.add(k, fmt.Sprintf("line %d: field %s not found in type %s", k.Line, name, t))
		}
	}
	if merge == nil {
		return
	}
	if seen == nil {
		seen = make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			seen[n.Content[i].Value] = true
		}
	}
	// yaml.v3 merges a mapping, an alias of one, or a sequence of those.
	items := []*yaml.Node{merge}
	if merge.Kind == yaml.SequenceNode {
		items = merge.Content
	}
	for _, m := range items {
		if resolve(m).Kind != yaml.MappingNode {
			c.add(m, fmt.Sprintf("line %d: merge needs a mapping or a sequence of mappings", m.Line))
			continue
		}
		c.check(m, t, seen)
	}
}

// isMerge reports whether key n is the merge key <<, untagged and plain.
func isMerge(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "<<" && n.ShortTag() == "!!merge"
}

// resolve follows an alias to the node it refers to, which is never an
// alias itself.
func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// elemType returns the type of the elements of a slice, array or map type
// t, or t itself for an empty interface, into which yaml.v3 decodes
// elements as it decodes the whole.
func elemType(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Interface {
		return t
	}
	return t.Elem()
}

func isInteger(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return t != durationType // yaml.v3 already rejects numbers for durations
	}
	return false
}

// fieldKey returns the key yaml.v3 decodes into struct field f and whether
// f is inlined, or false if yaml.v3 ignores f.
func fieldKey(f reflect.StructField) (key string, inline, ok bool) {
	if !f.IsExported() && !f.Anonymous {
		return "", false, false
	}
	tag := f.Tag.Get("yaml")
	if tag == "" && !strings.Contains(string(f.Tag), ":") {
		tag = string(f.Tag)
	}
	if tag == "-" {
		return "", false, false
	}
	key, flags, _ := strings.Cut(tag, ",")
	if key == "" {
		key = strings.ToLower(f.Name)
	}
	return key, slices.Contains(strings.Split(flags, ","), "inline"), true
}

// fieldType returns the type that yaml.v3 decodes key into in struct t, or
// nil, as its getStructInfo builds the fields: the fields of t and of the
// structs inlined in it, except those that decode themselves, and failing
// those, with withMap, the values of t's own inline map. Inline maps of
// inlined structs take nothing.
// inlineRepeats reports whether a struct appears more than once in the
// tree of fields tagged ,inline (directly or through pointers) below t,
// t included: through a cycle, which [fieldType] and yaml.v3 would follow
// forever, or through sharing, where a struct that inlines the same struct
// twice at each of n levels holds 2^n copies to walk for every key. With
// each struct at most once, the tree has no more nodes than distinct types.
func inlineRepeats(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return true
	}
	seen[t] = true
	for i := range t.NumField() {
		_, inline, ok := fieldKey(t.Field(i))
		if !ok || !inline {
			continue
		}
		ft, ok := deref(t.Field(i).Type)
		if !ok {
			return true // a pointer to itself: following it never ends either
		}
		if ft.Kind() == reflect.Struct && !reflect.PointerTo(ft).Implements(unmarshalerType) && inlineRepeats(ft, seen) {
			return true
		}
	}
	return false
}

// deref returns the type t points to through any number of pointers, and
// false if the pointers never end: Go allows pointer types that point to
// themselves, directly (type P *P) or through others (type A *B; type
// B *A), and t.Elem() of such a type is a pointer again forever.
func deref(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() == reflect.Pointer && t.Elem().Kind() != reflect.Pointer {
		return t.Elem(), true // the common case, without allocating
	}
	var seen map[reflect.Type]bool
	for t.Kind() == reflect.Pointer {
		if seen[t] {
			return nil, false
		}
		if seen == nil {
			seen = map[reflect.Type]bool{}
		}
		seen[t] = true
		t = t.Elem()
	}
	return t, true
}

func fieldType(t reflect.Type, key string, withMap bool) reflect.Type {
	var rest reflect.Type
	for i := range t.NumField() {
		f := t.Field(i)
		name, inline, ok := fieldKey(f)
		ft := f.Type
		if inline {
			ft, _ = deref(ft) // checkType rejected pointer cycles
		}
		switch {
		case !ok:
		case !inline:
			if name == key {
				return f.Type
			}
		case f.Type.Kind() == reflect.Map:
			if withMap {
				rest = f.Type.Elem()
			}
		case ft.Kind() == reflect.Struct && !reflect.PointerTo(ft).Implements(unmarshalerType):
			if got := fieldType(ft, key, false); got != nil {
				return got
			}
		}
	}
	return rest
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
