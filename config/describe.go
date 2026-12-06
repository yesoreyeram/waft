package config

import (
	"bytes"
	"encoding"
	"fmt"
	"reflect"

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
// contain a value. Before encoding, Describe walks cfg without calling any
// of its methods and refuses a value that refers to itself (through a
// pointer, map or slice), is nested deeper than [maxDescribeDepth], or
// would expand to more than [maxDescribeNodes] values, counting a value
// reached twice twice: yaml.v3 follows references without a bound, and a
// stack overflow or exhausted memory cannot be recovered from. Values
// that encode themselves (MarshalYAML, MarshalText) count as one.
func Describe(cfg any) (out string, err error) {
	failed := fmt.Errorf("config: describe: value of type %T could not be encoded", cfg)
	if w := (describeWalk{left: maxDescribeNodes, onPath: map[describeRef]bool{}}); !w.ok(reflect.ValueOf(cfg), 0) {
		return "", fmt.Errorf("config: describe: value of type %T is cyclic, too deep or too large to encode", cfg)
	}
	// yaml.v3 panics on types it cannot encode, such as funcs and channels.
	defer func() {
		if recover() != nil {
			out, err = "", failed
		}
	}()
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if enc.Encode(cfg) != nil || enc.Close() != nil {
		return "", failed
	}
	return buf.String(), nil
}

const (
	// maxDescribeDepth bounds the nesting of a value [Describe] encodes.
	maxDescribeDepth = 100
	// maxDescribeNodes bounds the values [Describe] encodes, each value
	// reached through several references counted once per reference.
	maxDescribeNodes = 1 << 20
)

// describeRef identifies a pointer, map or slice on the current path.
type describeRef struct {
	ptr uintptr
	typ reflect.Type
	len int
}

// describeWalk checks a value before [Describe] encodes it (see there).
type describeWalk struct {
	left   int
	onPath map[describeRef]bool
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
	if t.Implements(yamlMarshalerType) || t.Implements(textMarshalerType) {
		return true // encodes itself; its method is not called here
	}
	switch v.Kind() {
	case reflect.Interface:
		return v.IsNil() || w.ok(v.Elem(), depth+1)
	case reflect.Pointer:
		if v.IsNil() {
			return true
		}
		return w.enter(describeRef{v.Pointer(), t, 0}, func() bool { return w.ok(v.Elem(), depth+1) })
	case reflect.Map:
		if v.IsNil() {
			return true
		}
		return w.enter(describeRef{v.Pointer(), t, 0}, func() bool {
			for it := v.MapRange(); it.Next(); {
				if !w.ok(it.Key(), depth+1) || !w.ok(it.Value(), depth+1) {
					return false
				}
			}
			return true
		})
	case reflect.Slice:
		if v.IsNil() {
			return true
		}
		return w.enter(describeRef{v.Pointer(), t, v.Len()}, func() bool { return w.elems(v, depth) })
	case reflect.Array:
		return w.elems(v, depth)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := t.Field(i); (f.IsExported() || f.Anonymous) && !w.ok(v.Field(i), depth+1) { // the fields yaml.v3 encodes
				return false
			}
		}
	}
	return true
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
