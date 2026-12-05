package redact

import (
	"cmp"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// maxFormatLen is the length of text that one formatted value may reach;
// the rest of the value is replaced with [Mask].
const maxFormatLen = 1 << 20

var (
	errorType    = reflect.TypeFor[error]()
	stringerType = reflect.TypeFor[fmt.Stringer]()
)

// formatter writes values of kind [slog.KindAny], and the values of
// sensitive keys that are hashed, as text without handing them to fmt or
// to [slog.Value.String], whose recursion has no bound and no cycle
// check. The text is close to fmt's %+v:
//
//   - nil is "<nil>"; booleans, numbers and strings are written as %v
//     writes them;
//   - a value whose type implements error or [fmt.Stringer] is written as
//     the result of its Error or String method, in that order, called
//     through [text]; Format, MarshalText and MarshalJSON are never
//     called, and neither are the methods of unexported struct fields;
//   - a struct is "{Name:value Other:value}", a slice or array
//     "[a b c]", a map "map[k:v k2:v2]" with its keys sorted (numbers by
//     value, strings by bytes, other keys by kind and then by value), and
//     a non-nil pointer "&" followed by what it points to, at any depth
//     (fmt writes the address of a nested pointer instead);
//   - a slog.Value inside a group is written as [slog.Value.String] writes
//     it: a group is "[k=v k2=v2]".
//
// The formatter fails closed, one part at a time: a part of the value that
// it does not look into is written as [Mask], and cut is set. That part is
// a channel, function or unsafe pointer; a pointer, map or slice already
// being written further up the same path (a cycle); a value deeper than
// maxDepth or reached after budget b runs out (each value written, an
// Error or String call included, uses one visit, and so does each
// LogValue call); a map with more entries than the visits left, masked as
// a whole; and everything after the text reaches maxFormatLen.
//
// The formatter cannot bound user code: an Error, String or LogValue
// method that never returns, or that recurses without end, is not stopped.
// A panic in one is recovered and yields [Mask].
type formatter struct {
	b    *budget
	buf  []byte
	path []visit // the pointers, maps and slices being written
	cut  bool    // some part was written as the mask
}

// visit names a pointer, map or slice by its address and type.
type visit struct {
	ptr uintptr
	typ reflect.Type
}

// formatAny returns the text of x at the given depth, using up budget b,
// and whether some part of it was written as the mask.
func formatAny(x any, b *budget, depth int) (s string, cut bool) {
	f := formatter{b: b}
	f.any(x, depth)
	return string(f.buf), f.cut
}

// mask writes the mask for a part that is not looked into.
func (f *formatter) mask() {
	f.buf = append(f.buf, Mask...)
	f.cut = true
}

// spent reports whether nothing more may be written: the budget or the
// length is used up. Loops check it before each element and stop.
func (f *formatter) spent() bool {
	return f.b.left <= 0 || len(f.buf) >= maxFormatLen
}

// enter uses up one visit for a value at depth, or reports false, having
// written the mask, if the value may not be looked into.
func (f *formatter) enter(depth int) bool {
	if depth > maxDepth || len(f.buf) >= maxFormatLen || !f.b.take() {
		f.mask()
		return false
	}
	return true
}

// push records that the pointer, map or slice v is being written, or
// reports false, having written the mask, if it already is: a cycle.
func (f *formatter) push(v reflect.Value) bool {
	at := visit{v.Pointer(), v.Type()}
	if slices.Contains(f.path, at) {
		f.mask()
		return false
	}
	f.path = append(f.path, at)
	return true
}

func (f *formatter) pop() { f.path = f.path[:len(f.path)-1] }

// method writes the result of an Error or String method.
func (f *formatter) method(m func() string) {
	if s := text(m); s == Mask {
		f.mask()
	} else {
		f.buf = append(f.buf, s...)
	}
}

func (f *formatter) any(x any, depth int) {
	if x == nil {
		if f.enter(depth) {
			f.buf = append(f.buf, "<nil>"...)
		}
		return
	}
	f.value(reflect.ValueOf(x), depth)
}

func (f *formatter) value(v reflect.Value, depth int) {
	if !f.enter(depth) {
		return
	}
	if v.IsValid() && v.Kind() != reflect.Interface && v.CanInterface() {
		// Check the type first: Interface allocates. An interface is
		// looked into below, so that a nil one is not called.
		switch t := v.Type(); {
		case t.Implements(errorType):
			f.method(v.Interface().(error).Error)
			return
		case t.Implements(stringerType):
			f.method(v.Interface().(fmt.Stringer).String)
			return
		}
	}
	switch v.Kind() {
	case reflect.Invalid:
		f.buf = append(f.buf, "<nil>"...)
	case reflect.Bool:
		f.buf = strconv.AppendBool(f.buf, v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		f.buf = strconv.AppendInt(f.buf, v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		f.buf = strconv.AppendUint(f.buf, v.Uint(), 10)
	case reflect.Float32:
		f.buf = strconv.AppendFloat(f.buf, v.Float(), 'g', -1, 32)
	case reflect.Float64:
		f.buf = strconv.AppendFloat(f.buf, v.Float(), 'g', -1, 64)
	case reflect.Complex64:
		f.buf = append(f.buf, strconv.FormatComplex(v.Complex(), 'g', -1, 64)...)
	case reflect.Complex128:
		f.buf = append(f.buf, strconv.FormatComplex(v.Complex(), 'g', -1, 128)...)
	case reflect.String:
		f.buf = append(f.buf, v.String()...)
	case reflect.Pointer:
		if v.IsNil() {
			f.buf = append(f.buf, "<nil>"...)
			return
		}
		if !f.push(v) {
			return
		}
		f.buf = append(f.buf, '&')
		f.value(v.Elem(), depth+1)
		f.pop()
	case reflect.Interface:
		if v.IsNil() {
			f.buf = append(f.buf, "<nil>"...)
			return
		}
		f.value(v.Elem(), depth+1)
	case reflect.Slice:
		if v.Len() == 0 {
			f.buf = append(f.buf, "[]"...)
			return
		}
		if !f.push(v) {
			return
		}
		f.list(v, depth)
		f.pop()
	case reflect.Array:
		f.list(v, depth)
	case reflect.Map:
		f.mapValue(v, depth)
	case reflect.Struct:
		f.buf = append(f.buf, '{')
		t := v.Type()
		for i := range v.NumField() {
			if i > 0 {
				f.buf = append(f.buf, ' ')
			}
			if f.spent() {
				f.mask()
				break
			}
			f.buf = append(f.buf, t.Field(i).Name...)
			f.buf = append(f.buf, ':')
			f.value(v.Field(i), depth+1)
		}
		f.buf = append(f.buf, '}')
	default: // channels, functions and unsafe pointers
		f.mask()
	}
}

// list writes the elements of slice or array v.
func (f *formatter) list(v reflect.Value, depth int) {
	f.buf = append(f.buf, '[')
	for i := range v.Len() {
		if i > 0 {
			f.buf = append(f.buf, ' ')
		}
		if f.spent() {
			f.mask()
			break
		}
		f.value(v.Index(i), depth+1)
	}
	f.buf = append(f.buf, ']')
}

// mapValue writes map v with its keys sorted.
func (f *formatter) mapValue(v reflect.Value, depth int) {
	if v.Len() == 0 {
		f.buf = append(f.buf, "map[]"...)
		return
	}
	if v.Len() > f.b.left {
		f.mask() // too many entries to sort and write: mask it whole
		return
	}
	if !f.push(v) {
		return
	}
	type entry struct{ k, v reflect.Value }
	entries := make([]entry, 0, v.Len())
	for it := v.MapRange(); it.Next(); {
		entries = append(entries, entry{it.Key(), it.Value()})
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return compareKeys(a.k, b.k, 0) })
	f.buf = append(f.buf, "map["...)
	for i, e := range entries {
		if i > 0 {
			f.buf = append(f.buf, ' ')
		}
		if f.spent() {
			f.mask()
			break
		}
		f.value(e.k, depth+1)
		f.buf = append(f.buf, ':')
		f.value(e.v, depth+1)
	}
	f.buf = append(f.buf, ']')
	f.pop()
}

// compareKeys orders two map keys of the same static type: by kind, then
// by value. Pointers and channels are ordered by address. Keys nested
// deeper than maxDepth compare equal.
func compareKeys(a, b reflect.Value, depth int) int {
	if depth > maxDepth {
		return 0
	}
	if a.Kind() != b.Kind() {
		return cmp.Compare(a.Kind(), b.Kind())
	}
	switch a.Kind() {
	case reflect.Bool:
		switch {
		case a.Bool() == b.Bool():
			return 0
		case a.Bool():
			return 1
		}
		return -1
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return cmp.Compare(a.Int(), b.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return cmp.Compare(a.Uint(), b.Uint())
	case reflect.Float32, reflect.Float64:
		return cmp.Compare(a.Float(), b.Float())
	case reflect.Complex64, reflect.Complex128:
		ac, bc := a.Complex(), b.Complex()
		return cmp.Or(cmp.Compare(real(ac), real(bc)), cmp.Compare(imag(ac), imag(bc)))
	case reflect.String:
		return strings.Compare(a.String(), b.String())
	case reflect.Pointer, reflect.Chan, reflect.UnsafePointer:
		return cmp.Compare(a.Pointer(), b.Pointer())
	case reflect.Interface:
		switch {
		case a.IsNil() && b.IsNil():
			return 0
		case a.IsNil(): // nil first
			return -1
		case b.IsNil():
			return 1
		case a.Elem().Type() != b.Elem().Type():
			return strings.Compare(a.Elem().Type().String(), b.Elem().Type().String())
		}
		return compareKeys(a.Elem(), b.Elem(), depth+1)
	case reflect.Struct:
		for i := range a.NumField() {
			if c := compareKeys(a.Field(i), b.Field(i), depth+1); c != 0 {
				return c
			}
		}
	case reflect.Array:
		for i := range a.Len() {
			if c := compareKeys(a.Index(i), b.Index(i), depth+1); c != 0 {
				return c
			}
		}
	}
	return 0
}

// slogValue writes a slog.Value at depth: a string as it is, a group as
// "[k=v k2=v2]", a LogValuer as the value it resolves to, and a value of
// kind [slog.KindAny] as [formatter.any] does.
func (f *formatter) slogValue(v slog.Value, depth int) {
	v, depth, ok := resolve(v, f.b, depth)
	if !ok {
		f.mask()
		return
	}
	switch v.Kind() {
	case slog.KindGroup:
		if !f.enter(depth) {
			return
		}
		f.buf = append(f.buf, '[')
		for i, a := range v.Group() {
			if i > 0 {
				f.buf = append(f.buf, ' ')
			}
			if f.spent() {
				f.mask()
				break
			}
			f.buf = append(f.buf, a.Key...)
			f.buf = append(f.buf, '=')
			f.slogValue(a.Value, depth+1)
		}
		f.buf = append(f.buf, ']')
	case slog.KindAny:
		f.any(v.Any(), depth)
	default:
		// Strings, numbers, booleans, times and durations: no user code
		// and no recursion.
		if f.enter(depth) {
			f.buf = append(f.buf, v.String()...)
		}
	}
}
