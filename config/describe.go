package config

import (
	"bytes"
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"go.yaml.in/yaml/v3"
)

// Describe renders cfg, the effective configuration, as YAML for start-up
// logs and debugging. [SecretRef] fields show the reference, [Sensitive]
// fields show [Redacted], and durations are written like "30s".
//
// Describe redacts by type: a secret held in a plain string field is
// printed. Keep secrets in SecretRef fields and other sensitive values in
// Sensitive fields.
//
// If cfg cannot be encoded, the error names only the Go type of cfg: the
// encoder's error, or the panic of a custom MarshalYAML method, might
// contain a value. Before encoding, Describe walks cfg, calling no
// methods but MarshalYAML (whose result yaml.v3 encodes, so it is walked
// too) and MarshalText (whose length counts as string bytes), each of
// which must return the same result each time, and refuses a value that refers to itself (through a
// pointer, map or slice), is nested deeper than [maxDescribeDepth], or
// would expand to more than [maxDescribeNodes] values, counting a value
// reached twice twice, or would hold more than [maxDescribeBytes] of
// strings, again counted once per reference. It also
// refuses a struct type that inlines itself (see [inlineRepeats]), which
// yaml.v3 expands from the type alone, and output past
// [maxDescribeBytes]: yaml.v3 follows references without a bound, and a
// stack overflow or exhausted memory cannot be recovered from. Values
// that encode as text (MarshalText) count as one value, and fields yaml.v3 skips (unexported, or tagged "-") are not walked.
func Describe(cfg any) (out string, err error) {
	failed := fmt.Errorf("config: describe: value of type %T could not be encoded", cfg)
	tooLarge := fmt.Errorf("config: describe: value of type %T is cyclic, too deep or too large to encode", cfg)
	// yaml.v3 panics on types it cannot encode, such as funcs and
	// channels, and on values it cannot read, such as an unexported
	// embedded yaml.Node; the walk below reads values the same way, so
	// recovery covers it too.
	defer func() {
		if recover() != nil {
			out, err = "", failed
		}
	}()
	w := describeWalk{left: maxDescribeNodes, bytes: maxDescribeBytes, onPath: map[describeRef]bool{}, structs: map[reflect.Type]bool{}}
	if !w.ok(reflect.ValueOf(cfg), 0) {
		return "", tooLarge
	}
	buf := cappedBuffer{left: maxDescribeBytes}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if enc.Encode(cfg) != nil || enc.Close() != nil {
		if buf.full {
			return "", tooLarge
		}
		return "", failed
	}
	return buf.b.String(), nil
}

const (
	// maxDescribeDepth bounds the nesting of a value [Describe] encodes.
	maxDescribeDepth = 100
	// maxDescribeNodes bounds the values [Describe] encodes, each value
	// reached through several references counted once per reference.
	maxDescribeNodes = 1 << 20
	// maxDescribeBytes bounds the strings [Describe]
	// encodes, counted once per reference, and the YAML it returns.
	maxDescribeBytes = 16 << 20
)

// cappedBuffer is a bytes.Buffer that refuses writes past left bytes.
type cappedBuffer struct {
	b    bytes.Buffer
	left int
	full bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > c.left {
		c.full = true
		return 0, errDescribeTooLarge
	}
	c.left -= len(p)
	return c.b.Write(p)
}

var errDescribeTooLarge = errors.New("output too large")

// describeRef identifies a pointer, map or slice on the current path.
type describeRef struct {
	ptr uintptr
	typ reflect.Type
	len int
}

// describeWalk checks a value before [Describe] encodes it (see there).
type describeWalk struct {
	left    int // values left
	bytes   int // string bytes left
	onPath  map[describeRef]bool
	structs map[reflect.Type]bool // struct types checked, and whether they passed
}

var (
	yamlMarshalerType = reflect.TypeFor[yaml.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

func (w *describeWalk) ok(v reflect.Value, depth int) bool {
	if !v.IsValid() {
		return true
	}
	w.left--
	if w.left < 0 || depth > maxDescribeDepth {
		return false
	}
	t := v.Type()
	switch {
	case t == nodeType:
		n := v.Interface().(yaml.Node)
		return w.node(&n, depth)
	case t == nodePtrType && !v.IsNil():
		return w.enter(describeRef{v.Pointer(), t, 0}, func() bool { return w.node(v.Interface().(*yaml.Node), depth) })
	}
	if t.Implements(yamlMarshalerType) && (v.Kind() != reflect.Pointer || !v.IsNil()) {
		// yaml.v3 encodes what MarshalYAML returns, recursively, so the
		// result is checked like any other value. MarshalYAML is called
		// here once more than yaml.v3 calls it: it must return the same
		// value each time. A method that fails or panics makes the
		// encoding fail too, which Describe reports.
		r, ok := marshalYAML(v)
		if !ok || r == nil {
			return true
		}
		return w.ok(reflect.ValueOf(r), depth+1)
	}
	if t.Implements(textMarshalerType) {
		if v.Kind() == reflect.Pointer && v.IsNil() {
			return true // null, without calling the method
		}
		// yaml.v3 encodes the text MarshalText returns, holding all of it
		// in memory before writing any, so its length counts toward the
		// byte budget. Like MarshalYAML, MarshalText must return the
		// same text each time. A method that fails or panics makes the
		// encoding fail too, which Describe reports.
		n, ok := marshalTextLen(v)
		if !ok {
			return true
		}
		w.bytes -= n
		return w.bytes >= 0
	}
	switch v.Kind() {
	case reflect.String:
		w.bytes -= v.Len()
		return w.bytes >= 0
	case reflect.Interface:
		return v.IsNil() || w.ok(v.Elem(), depth+1)
	case reflect.Pointer:
		if v.IsNil() {
			return true
		}
		return w.enter(describeRef{v.Pointer(), t, 0}, func() bool { return w.ok(v.Elem(), depth+1) })
	case reflect.Map:
		return w.entries(v, depth)
	case reflect.Slice:
		if v.IsNil() {
			return true
		}
		return w.enter(describeRef{v.Pointer(), t, v.Len()}, func() bool { return w.elems(v, depth) })
	case reflect.Array:
		return w.elems(v, depth)
	case reflect.Struct:
		passed, checked := w.structs[t]
		if !checked {
			// yaml.v3 expands the inline fields of t from the type, nil
			// pointers or not, and recursively: a struct that inlines
			// itself overflows the stack.
			passed = !inlineRepeats(t, map[reflect.Type]bool{})
			w.structs[t] = passed
		}
		if !passed {
			return false
		}
		return w.fields(v, depth, true)
	}
	return true
}

// fields walks the fields of struct v that yaml.v3 encodes, as its
// getStructInfo and structv select them: the fields of an inlined struct
// are encoded in place, without calling the struct's own MarshalYAML or
// MarshalText, so they are walked here whatever methods it has; an inlined
// struct that decodes itself (UnmarshalYAML) is not encoded at all; and
// only the outermost struct's inline map is. [inlineRepeats] has passed
// for v's type, so the inline tree is finite.
func (w *describeWalk) fields(v reflect.Value, depth int, outer bool) bool {
	t := v.Type()
	for i := range v.NumField() {
		f := t.Field(i)
		_, inline, encoded := fieldKey(f)
		switch {
		case !encoded:
			continue
		case !inline:
			if omitEmpty(f) {
				zero := w.yamlZero(v.Field(i), depth+1)
				if w.left < 0 {
					return false // the emptiness check ran out of budget
				}
				if zero {
					continue // yaml.v3 omits it
				}
			}
			if !w.ok(v.Field(i), depth+1) {
				return false
			}
			continue
		case f.Type.Kind() == reflect.Map:
			// yaml.v3 encodes an inline map's entries itself, without
			// calling the map type's MarshalYAML or MarshalText.
			if outer {
				w.left--
				if w.left < 0 || depth+1 > maxDescribeDepth || !w.entries(v.Field(i), depth+1) {
					return false
				}
			}
			continue
		}
		ft, ok := deref(f.Type)
		if !ok || ft.Kind() != reflect.Struct || reflect.PointerTo(ft).Implements(unmarshalerType) {
			continue // not encoded: yaml.v3 refuses the type or skips the field
		}
		fv := v.Field(i)
		for fv.Kind() == reflect.Pointer && !fv.IsNil() {
			fv = fv.Elem()
		}
		if fv.Kind() != reflect.Struct {
			continue // a nil pointer: yaml.v3 skips its fields
		}
		w.left--
		if w.left < 0 || depth+1 > maxDescribeDepth || !w.fields(fv, depth+1, false) {
			return false
		}
	}
	return true
}

// marshalYAML calls v's MarshalYAML method, reporting false if it fails
// or panics.
func marshalYAML(v reflect.Value) (r any, ok bool) {
	defer func() {
		if recover() != nil {
			r, ok = nil, false
		}
	}()
	r, err := v.Interface().(yaml.Marshaler).MarshalYAML()
	return r, err == nil
}

// marshalTextLen returns the length of v's MarshalText result, and false
// if the method fails or panics.
func marshalTextLen(v reflect.Value) (n int, ok bool) {
	defer func() {
		if recover() != nil {
			n, ok = 0, false
		}
	}()
	b, err := v.Interface().(encoding.TextMarshaler).MarshalText()
	return len(b), err == nil
}

var nodePtrType = reflect.PointerTo(nodeType)

// node walks a yaml.Node as yaml.v3 encodes one: its text and its
// children, but not the target of an alias, of which only the name is
// written.
func (w *describeWalk) node(n *yaml.Node, depth int) bool {
	w.left--
	w.bytes -= len(n.Value) + len(n.Tag) + len(n.Anchor) + len(n.HeadComment) + len(n.LineComment) + len(n.FootComment)
	if w.left < 0 || w.bytes < 0 || depth > maxDescribeDepth {
		return false
	}
	if n.Kind == yaml.AliasNode {
		return true
	}
	if len(n.Content) > w.left {
		return false
	}
	for _, c := range n.Content {
		if c == nil {
			continue // yaml.v3 fails on it, which Describe reports
		}
		if !w.enter(describeRef{uintptr(unsafe.Pointer(c)), nodePtrType, 0}, func() bool { return w.node(c, depth+1) }) {
			return false
		}
	}
	return true
}

// omitEmpty reports whether field f is tagged ,omitempty.
func omitEmpty(f reflect.StructField) bool {
	tag := f.Tag.Get("yaml")
	if tag == "" && !strings.Contains(string(f.Tag), ":") {
		tag = string(f.Tag)
	}
	_, flags, _ := strings.Cut(tag, ",")
	return slices.Contains(strings.Split(flags, ","), "omitempty")
}

// yamlZero reports whether yaml.v3 counts v as empty for ,omitempty, as
// its isZero does, calling IsZero where v has one. A panic counts as not
// empty: the field is then walked, and the encoder fails on the same
// panic, which Describe reports. Each value it looks at counts against
// the walk's value budget and depth limit, as yaml.v3 repeats the same
// work when encoding: a struct of empty structs can take exponentially
// many checks for its size. When the budget runs out, w.left is negative
// and the result is meaningless.
func (w *describeWalk) yamlZero(v reflect.Value, depth int) (zero bool) {
	defer func() {
		if recover() != nil {
			zero = false
		}
	}()
	return w.isZeroYAML(v, depth)
}

type isZeroer interface{ IsZero() bool }

func (w *describeWalk) isZeroYAML(v reflect.Value, depth int) bool {
	w.left--
	if w.left < 0 || depth > maxDescribeDepth {
		w.left = -1
		return false
	}
	kind := v.Kind()
	if z, ok := v.Interface().(isZeroer); ok {
		if (kind == reflect.Pointer || kind == reflect.Interface) && v.IsNil() {
			return true
		}
		return z.IsZero()
	}
	switch kind {
	case reflect.String:
		return v.Len() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Struct:
		t := v.Type()
		for i := v.NumField() - 1; i >= 0; i-- {
			if t.Field(i).PkgPath != "" {
				continue // unexported, as yaml.v3 skips it
			}
			if !w.isZeroYAML(v.Field(i), depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

// entries walks the keys and values of map v, which must not be on the
// current path already.
func (w *describeWalk) entries(v reflect.Value, depth int) bool {
	if v.IsNil() {
		return true
	}
	return w.enter(describeRef{v.Pointer(), v.Type(), 0}, func() bool {
		for it := v.MapRange(); it.Next(); {
			if !w.ok(it.Key(), depth+1) || !w.ok(it.Value(), depth+1) {
				return false
			}
		}
		return true
	})
}

func (w *describeWalk) elems(v reflect.Value, depth int) bool {
	if v.Len() > w.left {
		return false
	}
	for i := range v.Len() {
		if !w.ok(v.Index(i), depth+1) {
			return false
		}
	}
	return true
}

// enter runs f with r marked as on the current path, failing if it
// already is: the value refers to itself.
func (w *describeWalk) enter(r describeRef, f func() bool) bool {
	if w.onPath[r] {
		return false
	}
	w.onPath[r] = true
	defer delete(w.onPath, r)
	return f()
}
