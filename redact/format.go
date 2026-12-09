package redact

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"math/bits"
	"net"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxFormatLen is the length of text that one formatted value may reach. A
// write that would take the text past it is replaced with [Mask], and so is
// the rest of the value.
const maxFormatLen = 1 << 20

var (
	errorType     = reflect.TypeFor[error]()
	stringerType  = reflect.TypeFor[fmt.Stringer]()
	slogValueType = reflect.TypeFor[slog.Value]()
	slogAttrType  = reflect.TypeFor[slog.Attr]()
	logValuerType = reflect.TypeFor[slog.LogValuer]()
	bigIntType    = reflect.TypeFor[*big.Int]()
	bigRatType    = reflect.TypeFor[*big.Rat]()
	netIPType     = reflect.TypeFor[net.IP]()
	timeType      = reflect.TypeFor[time.Time]()
	// URLs and their userinfo, whose String methods write the password
	// (see [formatter.url]).
	urlType         = reflect.TypeFor[url.URL]()
	urlPtrType      = reflect.TypeFor[*url.URL]()
	userinfoType    = reflect.TypeFor[url.Userinfo]()
	userinfoPtrType = reflect.TypeFor[*url.Userinfo]()
	timePtrType     = reflect.TypeFor[*time.Time]()
	// joinErrorType is the type of the errors made by [errors.Join], whose
	// Error method calls Error on every error it holds.
	joinErrorType = reflect.TypeOf(errors.Join(errors.New("")))
	// The standard library's error types that wrap one error and write
	// its message after fields of their own. The formatter writes them
	// itself (see [formatter.wrapper]).
	pathErrorType    = reflect.TypeFor[*fs.PathError]()
	linkErrorType    = reflect.TypeFor[*os.LinkError]()
	syscallErrorType = reflect.TypeFor[*os.SyscallError]()
	urlErrorType     = reflect.TypeFor[*url.Error]()
	opErrorType      = reflect.TypeFor[*net.OpError]()
	// The types of the errors made by fmt.Errorf with %w. Their message
	// is made when the error is, so their Error method only returns it.
	fmtWrapErrorType  = reflect.TypeOf(fmt.Errorf("%w", errors.New("")))
	fmtWrapErrorsType = reflect.TypeOf(fmt.Errorf("%w %w", errors.New(""), errors.New("")))
	unwrapType        = reflect.TypeFor[interface{ Unwrap() error }]()
	unwrapAllType     = reflect.TypeFor[interface{ Unwrap() []error }]()
)

// formatter writes values of kind [slog.KindAny], and the values of
// sensitive keys that are hashed, as text without handing them to fmt or
// to [slog.Value.String], whose recursion has no bound and no cycle
// check. The text is close to fmt's %+v:
//
//   - nil is "<nil>"; booleans, numbers and strings are written as %v
//     writes them;
//   - a [slog.Value] or [slog.Attr], or a pointer to one, is written as its
//     String method writes it ("k=v", a group as "[k=v k2=v2]"), but by the
//     formatter itself, under its budget, resolving LogValuers as
//     [Redactor.Attr] does;
//   - an error made by [errors.Join] is written as its Error method writes
//     it, the messages of the errors it holds one per line, but by the
//     formatter itself, under its budget; so is a *fs.PathError,
//     *os.LinkError, *os.SyscallError, *url.Error or *net.OpError: its
//     own fields, then ": " and the error it wraps;
//   - any other value whose type implements error or [fmt.Stringer] is
//     written as the result of its Error or String method, in that order,
//     called through [guard]; the result is checked against the text
//     limit and the budget before it is read, then masked if it holds a
//     recovered panic (see [panicked]). Format, MarshalText and
//     MarshalJSON are never called, and neither are the methods of
//     unexported struct fields.
//     An Error method cannot be bounded once called, so that of any other
//     error that wraps errors (an Unwrap method), which may write their
//     messages, is called only once the errors it wraps, counted once for
//     each path to them, have been charged and fit in the budget and the
//     text (see [formatter.wraps]); otherwise the error is masked. The
//     errors made by fmt.Errorf with %w are not counted: their message is
//     made with them;
//   - a struct is "{Name:value Other:value}", a slice or array
//     "[a b c]", a map "map[k:v k2:v2]" with its keys sorted (numbers by
//     value, strings by bytes, other keys by kind and then by value), and
//     a non-nil pointer "&" followed by what it points to, at any depth
//     (fmt writes the address of a nested pointer instead).
//
// All of its work is charged to budget b, and the formatter fails closed,
// one part at a time: a part of the value that it does not look into is
// written as [Mask], and cut is set. That part is
//
//   - a channel, function or unsafe pointer;
//   - a pointer, map or slice already being written further up the same
//     path (a cycle);
//   - a value deeper than maxDepth, or reached after budget b runs out.
//     Each value reached uses one visit, a masked one too, and so does
//     each Error, String and LogValue call. A method called on a value
//     larger than 1 KiB, which copies it, uses one more visit for each
//     KiB, and so does each KiB of text written;
//   - a map whose entries cost more to copy, sort and check for equal
//     keys than the visits left, masked as a whole, the budget spent.
//     Copying an entry costs one visit, and one more per KiB of its key
//     and value. Sorting n keys and checking neighbours is charged
//     ⌈log2(n+1)⌉+1 rounds of comparisons, each costing every key once:
//     one visit for each value that comparing it may look at, one for
//     each KiB of each string it holds, since comparing strings that share
//     a long prefix reads it, and one for each KiB of the type name of
//     each value an interface holds, since keys of different types are
//     ordered by type name. So a map of 700 int keys fits in the
//     budget, and a map[[1000000]byte]T does not. The cost of a key type
//     is found once per type, in time linear in the types it is made of;
//   - a write that would take the text past maxFormatLen (a long string,
//     map key or Error or String result), or cost more visits than are
//     left, and everything after it. The write is masked before it is
//     copied. A *big.Int or *big.Rat, or a net.IP, whose text would not
//     fit is masked without calling String.
//
// The formatter cannot bound user code: an Error, String or LogValue
// method that never returns, that recurses without end, or that builds a
// huge string before returning, is not stopped; such a string is only
// masked once returned. A panic in one is recovered and yields [Mask].
type formatter struct {
	b    *budget
	buf  []byte
	path []visit // the pointers, maps and slices being written
	cut  bool    // some part was written as the mask
	full bool    // a write did not fit: the rest of the text is masked
	// methods holds the [start, end) ranges of buf written by Error and
	// String methods (see [formatter.method]), and of the error messages
	// the formatter writes itself (see [formatter.message]).
	methods [][2]int
}

// visit names a pointer, map or slice by its address and type.
type visit struct {
	ptr uintptr
	typ reflect.Type
}

// formatAny returns the text of x at the given depth, using up budget b,
// and whether some part of it was written as the mask.
func formatAny(x any, b *budget, depth int) (s string, cut bool) {
	s, _, cut = formatText(x, b, depth)
	return s, cut
}

// formatText is [formatAny], and also returns the ranges of s written by
// Error and String methods, sorted and disjoint, ranges that touch joined
// (see [formatter.method]).
func formatText(x any, b *budget, depth int) (s string, methods [][2]int, cut bool) {
	f := formatter{b: b}
	f.any(x, depth)
	return string(f.buf), merge(f.methods), f.cut
}

// takeN uses up n visits, or reports false if fewer are left. A charge
// that fails spends the budget: the work it was for is not done, and
// nothing after it is looked into either, so everything past the budget
// fails closed. A later part that would cost less is not reached, so the
// result does not depend on which parts happen to be cheap, and redacting
// a result again, which never costs more for any part, reaches every part
// the first call did.
func (b *budget) takeN(n int) bool {
	if n > b.left {
		b.left = 0
		return false
	}
	b.left -= n
	return true
}

// mask writes the mask for a part that is not looked into.
func (f *formatter) mask() {
	f.buf = append(f.buf, Mask...)
	f.cut = true
}

// fits reports whether n more bytes of text fit in maxFormatLen, and
// whether the budget has the visits that copying them costs (see
// [textCost]). If not, it writes the mask, and every later write is masked
// too. It is checked before text whose length is known is made, so that
// text which would not fit is not made at all.
func (f *formatter) fits(n int) bool {
	if !f.full && n <= maxFormatLen-len(f.buf) && textCost(n) <= f.b.left {
		return true
	}
	if textCost(n) > f.b.left {
		f.b.left = 0 // a failed charge spends the budget (see [budget.takeN])
	}
	f.full = true
	f.mask()
	return false
}

// textCost is the number of visits that copying n bytes of text costs on
// top of the visit of the value that holds them: one for each whole KiB.
// So text shared by many values, such as a long string that a thousand
// fields hold, is charged each time it is copied, not only once for each
// value.
func textCost(n int) int { return n >> 10 }

// write appends s, or the mask if s does not fit in the text or the
// budget, and uses up the visits that copying it costs. Every write of
// text whose length depends on the value (strings, keys, names, numbers
// and method results) goes through it or writeBytes; only fixed
// punctuation does not.
func (f *formatter) write(s string) {
	if f.fits(len(s)) {
		f.b.left -= textCost(len(s))
		f.buf = append(f.buf, s...)
	}
}

// writeBytes is write for a byte slice.
func (f *formatter) writeBytes(p []byte) {
	if f.fits(len(p)) {
		f.b.left -= textCost(len(p))
		f.buf = append(f.buf, p...)
	}
}

// spent reports whether nothing more may be written: the budget or the
// length is used up. Loops check it before each element and stop.
func (f *formatter) spent() bool {
	return f.full || f.b.left <= 0 || len(f.buf) >= maxFormatLen
}

// enter uses up one visit for a value at depth, or reports false, having
// written the mask, if the value may not be looked into. A value too deep
// to look into uses up its visit too, so that a wide value below the
// depth limit costs as much as it writes.
func (f *formatter) enter(depth int) bool {
	if f.spent() || !f.b.take() || depth > maxDepth {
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

// method writes the result of an Error or String method, or the mask if it
// panics or does not fit. The result is checked against the text limit
// and the budget before it is read at all: a method may return the same
// long string each time it is called, at no cost to itself.
//
// The result is written as it is, and its range in the text recorded: the
// method is user code that may write a URL itself (an error that wraps a
// *url.Error and writes its message, or a Stringer that writes a URL), so
// the caller finds the password of a URL in it (see [urlPasswordSpans])
// and masks it together with what the rules match in the same text. Text
// masked here first would hide from the rules what they match, such as
// the opening quote of a JSON value taken for part of a password.
func (f *formatter) method(m func() string) {
	s := guard(m, Mask)
	switch {
	case s == Mask:
		f.mask()
	case !f.fits(len(s)):
	case panicked(s):
		f.b.left -= textCost(len(s)) // it was read
		f.mask()
	default:
		start := len(f.buf)
		f.write(s)
		f.methods = append(f.methods, [2]int{start, len(f.buf)})
	}
}

// message records the text written since start, the message of an error
// that the formatter writes itself instead of calling its Error method (a
// join, or a standard library error that wraps another), as text an Error
// method wrote: it is looked at for URL passwords as a method's result is
// (see [formatter.method]). A path or a syscall name may hold a URL, and
// the url-credentials rule finds only those with a scheme.
func (f *formatter) message(start int) {
	if len(f.buf) > start {
		f.methods = append(f.methods, [2]int{start, len(f.buf)})
	}
}

// urlPasswordSpans returns the [start, end) ranges of s that hold the
// password of a userinfo, in whatever form a URL is written:
// "scheme://u:p@h", "//u:p@h" (no scheme) and "scheme:u:p@h" (opaque)
// alike, in order. It does not look for "://": s is cut into runs at the
// characters that end a URL's authority, '/', '?' and '#', and at white
// space, none of which a userinfo holds unescaped; in each run that holds
// an '@', the text between the first ':' (not that of a hashed mask) and
// the last '@' is the password (with the scheme of an opaque URL before
// it, it takes the user name too). Any other character, quotes and '@'
// included, may be part of a password, so none of it is left. An empty
// password, and one that lies within a run of masks (see [maskSpans]),
// are left out, so text with every range masked gives none again. It
// reads s once.
func urlPasswordSpans(s string) [][2]int {
	meter(len(s))
	var spans, masks [][2]int
	masksFound := false
	for start := 0; start < len(s); {
		end := start + strings.IndexFunc(s[start:], isAuthorityEnd)
		if end < start {
			end = len(s)
		}
		run := s[start:end]
		if at := strings.LastIndexByte(run, '@'); at >= 0 {
			if colon := userColon(run[:at]); colon >= 0 && colon+1 < at {
				if !masksFound {
					masks, masksFound = maskSpans(s), true
				}
				p0, p1 := start+colon+1, start+at
				if i := maskAt(masks, p0); i < 0 || p1 > masks[i][1] {
					spans = append(spans, [2]int{p0, p1})
				}
			}
		}
		start = end + 1
	}
	return spans
}

// userColon returns the index of the first ':' in the userinfo u that is
// not the ':' of a hashed mask, "[redacted:0123abcd]", or -1: a mask
// written in place of a user name is not where a password starts, and
// redacting the text again must not take it for one.
func userColon(u string) int {
	for i := 0; i < len(u); i++ {
		if u[i] != ':' {
			continue
		}
		if start := i - len(maskPrefix); start >= 0 && start+len(maskPrefix)+10 <= len(u) &&
			isMask(u[start:start+len(maskPrefix)+10]) {
			i = start + len(maskPrefix) + 9 // past the mask
			continue
		}
		return i
	}
	return -1
}

// isAuthorityEnd reports whether c ends the authority of a URL, or is
// white space (see [urlPasswordSpans]).
func isAuthorityEnd(c rune) bool {
	switch c {
	case '/', '?', '#', ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

// copyCost is the number of extra visits that calling a method of
// interface iface on a value of type t costs: one for each KiB that the
// call copies. That is the value itself, or, for a pointer whose target
// type has the method (a value receiver), what it points to.
func copyCost(t, iface reflect.Type) int {
	switch {
	case t.Kind() != reflect.Pointer:
		return valueCopyCost(t)
	case t.Elem().Implements(iface):
		return valueCopyCost(t.Elem())
	}
	return 0
}

// valueCopyCost is the number of extra visits that copying a value of type
// t costs: one for each KiB.
func valueCopyCost(t reflect.Type) int {
	return int(min(t.Size()>>10, maxVisits+1))
}

func (f *formatter) any(x any, depth int) {
	if x == nil {
		if f.enter(depth) {
			f.write("<nil>")
		}
		return
	}
	f.value(reflect.ValueOf(x), depth)
}

func (f *formatter) value(v reflect.Value, depth int) {
	if !f.enter(depth) {
		return
	}
	if v.IsValid() && f.urlValue(v) {
		return
	}
	if v.IsValid() && v.Kind() != reflect.Interface && v.CanInterface() {
		// Check the type first: Interface allocates. An interface is
		// looked into below, so that a nil one is not called.
		if f.special(v, depth) {
			return
		}
		t := v.Type()
		iface := errorType
		isErr := t.Implements(errorType)
		if !isErr {
			iface = stringerType
		}
		if isErr || t.Implements(stringerType) {
			// Calling the method copies its receiver (see [copyCost]),
			// and so does Interface, once, for a value reached through
			// a pointer, a field or an element (an addressable one):
			// charge both before either is made. The value is taken
			// out once, and only its interface is passed on.
			cost := copyCost(t, iface)
			if v.CanAddr() {
				cost += valueCopyCost(t)
			}
			if !f.b.takeN(cost) {
				f.mask()
				return
			}
			x := v.Interface()
			// An error that wraps others may write their messages too,
			// and a wrapped error may be shared many times over: call
			// its Error method only if the errors it wraps, counted
			// once per path, fit in the budget (see [formatter.wraps]).
			if isErr && isWrapper(t) && !f.wraps(x.(error), depth) {
				f.mask()
				return
			}
			if isErr {
				f.method(x.(error).Error)
			} else {
				f.method(x.(fmt.Stringer).String)
			}
			return
		}
	}
	var num [64]byte
	switch v.Kind() {
	case reflect.Invalid:
		f.write("<nil>")
	case reflect.Bool:
		f.writeBytes(strconv.AppendBool(num[:0], v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		f.writeBytes(strconv.AppendInt(num[:0], v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		f.writeBytes(strconv.AppendUint(num[:0], v.Uint(), 10))
	case reflect.Float32:
		f.writeBytes(strconv.AppendFloat(num[:0], v.Float(), 'g', -1, 32))
	case reflect.Float64:
		f.writeBytes(strconv.AppendFloat(num[:0], v.Float(), 'g', -1, 64))
	case reflect.Complex64:
		f.write(strconv.FormatComplex(v.Complex(), 'g', -1, 64))
	case reflect.Complex128:
		f.write(strconv.FormatComplex(v.Complex(), 'g', -1, 128))
	case reflect.String:
		f.write(v.String()) // not copied unless it fits
	case reflect.Pointer:
		if v.IsNil() {
			f.write("<nil>")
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
			f.write("<nil>")
			return
		}
		f.value(v.Elem(), depth+1)
	case reflect.Slice:
		if v.Len() == 0 {
			f.write("[]")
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
			f.write(t.Field(i).Name)
			f.buf = append(f.buf, ':')
			f.value(v.Field(i), depth+1)
		}
		f.buf = append(f.buf, '}')
	default: // channels, functions and unsafe pointers
		f.mask()
	}
}

// special writes v, which has been entered at depth, if its type is one of
// the standard library's whose String or Error method does unbounded work
// (recursion through slog groups and LogValuers, or through errors.Join),
// or does work proportional to the value before it can be bounded. It
// reports false, having written nothing, for any other type.
func (f *formatter) special(v reflect.Value, depth int) bool {
	t := v.Type()
	switch t {
	case slogValueType:
		f.slogValue(v.Interface().(slog.Value), depth+1)
	case slogAttrType:
		f.slogAttr(v.Interface().(slog.Attr), depth+1)
	case joinErrorType:
		if v.IsNil() {
			f.mask() // its Error method would panic
			return true
		}
		// The text is what its Error method would write: look at it
		// for URL passwords as at a method's (see [formatter.message]).
		defer f.message(len(f.buf))
		if !f.push(v) {
			return true
		}
		errs := v.Interface().(interface{ Unwrap() []error }).Unwrap()
		for i, err := range errs {
			if i > 0 {
				f.buf = append(f.buf, '\n')
			}
			if f.spent() {
				f.mask()
				break
			}
			f.any(err, depth+1)
		}
		f.pop()
	case pathErrorType, linkErrorType, syscallErrorType, urlErrorType, opErrorType:
		defer f.message(len(f.buf)) // as for a join
		f.wrapper(v, depth)
	case bigIntType, bigRatType:
		if v.IsNil() {
			f.write("<nil>")
			return true
		}
		// A decimal digit holds less than 10/3 bits.
		bits := 0
		if x, ok := v.Interface().(*big.Int); ok {
			bits = x.BitLen()
		} else {
			x := v.Interface().(*big.Rat)
			bits = x.Num().BitLen() + x.Denom().BitLen()
		}
		if f.fits(bits * 3 / 10) {
			f.method(v.Interface().(fmt.Stringer).String)
		}
	case timeType:
		f.time(v.Interface().(time.Time))
	case timePtrType:
		// Written as the time, by the pointer's String method.
		if v.IsNil() {
			f.write("<nil>")
			return true
		}
		f.time(*v.Interface().(*time.Time))
	case netIPType:
		// An IP of unusual length is written as "?" and its bytes in hex.
		if v.Len() <= net.IPv6len || f.fits(2*v.Len()+1) {
			f.method(v.Interface().(fmt.Stringer).String)
		}
	default:
		if t.Kind() != reflect.Pointer || (t.Elem() != slogValueType && t.Elem() != slogAttrType) {
			return false
		}
		// A pointer to a slog.Value or slog.Attr is written as its String
		// method writes it: as the value it points to.
		if v.IsNil() {
			f.write("<nil>")
			return true
		}
		if !f.push(v) {
			return true
		}
		f.special(v.Elem(), depth)
		f.pop()
	}
	return true
}

// wrapper writes v, a standard library error that wraps one error, as
// its Error method writes it: its own fields, then ": " and the wrapped
// error, written by the formatter under the budget and the cycle check,
// never by the Error method, which would write the wrapped error without
// a bound. A nil v, or a nil wrapped error, whose Error method would
// panic, is masked (a nil *net.OpError is written "<nil>", as its method
// writes it).
func (f *formatter) wrapper(v reflect.Value, depth int) {
	if v.IsNil() {
		if v.Type() == opErrorType {
			f.write("<nil>")
		} else {
			f.mask()
		}
		return
	}
	if !f.push(v) {
		return
	}
	defer f.pop()
	var wrapped error
	switch e := v.Interface().(type) {
	case *fs.PathError:
		f.write(e.Op)
		f.buf = append(f.buf, ' ')
		f.write(e.Path)
		wrapped = e.Err
	case *os.LinkError:
		f.write(e.Op)
		f.buf = append(f.buf, ' ')
		f.write(e.Old)
		f.buf = append(f.buf, ' ')
		f.write(e.New)
		wrapped = e.Err
	case *os.SyscallError:
		f.write(e.Syscall)
		wrapped = e.Err
	case *url.Error:
		// As fmt.Sprintf("%s %q: %s", e.Op, e.URL, e.Err), with the
		// password in the URL masked (see [urlText]).
		f.write(e.Op)
		f.buf = append(f.buf, ' ')
		// A quoted byte takes at most 4 bytes, and the URL, written
		// again with its password masked, at most 3 per byte.
		if f.fits(4*(3*len(e.URL)+len(Mask)+16) + 2) {
			f.write(strconv.Quote(urlText(e.URL)))
		}
		wrapped = e.Err
	case *net.OpError:
		f.write(e.Op)
		if e.Net != "" {
			f.buf = append(f.buf, ' ')
			f.write(e.Net)
		}
		if e.Source != nil {
			f.buf = append(f.buf, ' ')
			f.any(e.Source, depth+1) // through its String method
		}
		if e.Addr != nil {
			if e.Source != nil {
				f.buf = append(f.buf, "->"...)
			} else {
				f.buf = append(f.buf, ' ')
			}
			f.any(e.Addr, depth+1)
		}
		wrapped = e.Err
	}
	f.buf = append(f.buf, ": "...)
	if wrapped == nil {
		f.mask() // its Error method would panic
		return
	}
	f.any(wrapped, depth+1)
}

// isWrapper reports whether errors of type t wrap other errors, whose
// messages their Error method may write. The errors made by fmt.Errorf
// with %w are not counted: their message is made with them, and their
// Error method only returns it.
func isWrapper(t reflect.Type) bool {
	if t == fmtWrapErrorType || t == fmtWrapErrorsType {
		return false
	}
	return t.Implements(unwrapType) || t.Implements(unwrapAllType)
}

// isStd reports whether t, or the type t points to, is defined in the
// standard library: in a package whose import path has no dot in its
// first element.
func isStd(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer && t.Name() == "" {
		t = t.Elem()
	}
	pkg := t.PkgPath()
	if pkg == "" {
		return false
	}
	first, _, _ := strings.Cut(pkg, "/")
	return !strings.Contains(first, ".")
}

// ownText returns a bound on the length of the text that the Error method
// of e, a standard library error that wraps others, writes besides the
// messages of the errors it wraps (which are counted on their own): a
// bound on the text of every field of e that is not an error, whatever
// the type of e. Fields are not listed by hand, so none is missed: the
// net.Addr of a *net.OpError, the Name and Server of a *net.DNSError,
// the Num of a *strconv.NumError are all counted. The Error method of a
// wrapper from outside the standard library is user code, whose text is
// not known before it returns: its own text counts as none. It reports
// false if the bound does not fit in the text limit or the budget, or if
// a String or Error method it calls panics.
func (f *formatter) ownText(e error) (int, bool) {
	v := reflect.ValueOf(e)
	if !isStd(v.Type()) {
		return 0, true
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			// Its Error or Unwrap method panics: Unwrap, called
			// next, finds out.
			return len("<nil>"), true
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return f.textBound(v, 0)
	}
	n := 0
	for i := range v.NumField() {
		m, ok := f.textBound(v.Field(i), 1)
		n += m
		if !ok || n > maxFormatLen {
			return n, false
		}
	}
	return n, true
}

// textBound returns a bound on the length of the text of v, a field of a
// standard library error or a value it holds, as any verb of fmt, or the
// error's own Error method, may write it, found at depth below the error.
// Each value looked at costs a visit. A value that has an Error or String
// method is written by it: that method is user code (a net.Addr), so it
// is called here, guarded and charged as the formatter charges its own
// calls (see [copyCost]), and its result counted. An error held in an
// interface is a wrapped error, counted on its own. A string or a byte is
// bounded by its quoted length; a number by 64 bytes. It reports false
// past maxDepth, past the text limit or the budget, or on a panic.
func (f *formatter) textBound(v reflect.Value, depth int) (int, bool) {
	if depth > maxDepth || !f.b.take() {
		return 0, false
	}
	const scalar = 64 // the longest number, pointer or bool, with room
	if !v.IsValid() {
		return len("<nil>"), true
	}
	t := v.Type()
	if v.Kind() == reflect.Interface {
		switch {
		case v.IsNil():
			return len("<nil>"), true
		case t.Implements(errorType):
			return 0, true // a wrapped error, counted on its own
		}
		return f.textBound(v.Elem(), depth+1)
	}
	if v.CanInterface() {
		var m func() string
		iface := errorType
		switch {
		case t == bigIntType || t == bigRatType:
			// Written in decimal by String, at a cost that grows
			// faster than its length: bounded without the call, as
			// [formatter.special] does.
			if v.IsNil() {
				return len("<nil>"), true
			}
			bits := 0
			if x, ok := v.Interface().(*big.Int); ok {
				bits = x.BitLen()
			} else {
				x := v.Interface().(*big.Rat)
				bits = x.Num().BitLen() + x.Denom().BitLen()
			}
			n := bits*3/10 + scalar
			return n, n <= maxFormatLen && f.b.takeN(textCost(n))
		case t == timeType:
			n := 4*timeLen(v.Interface().(time.Time)) + 2
			return n, n <= maxFormatLen && f.b.takeN(textCost(n))
		case t == timePtrType:
			if v.IsNil() {
				return len("<nil>"), true
			}
			n := 4*timeLen(*v.Interface().(*time.Time)) + 2
			return n, n <= maxFormatLen && f.b.takeN(textCost(n))
		case t.Implements(errorType):
			if t.Kind() == reflect.Pointer && v.IsNil() && !t.Elem().Implements(errorType) {
				return len("<nil>"), true // fmt writes a nil receiver so
			}
		case t.Implements(stringerType):
			iface = stringerType
			if t.Kind() == reflect.Pointer && v.IsNil() && !t.Elem().Implements(stringerType) {
				return len("<nil>"), true
			}
		default:
			iface = nil
		}
		if iface != nil {
			cost := copyCost(t, iface)
			if v.CanAddr() {
				cost += valueCopyCost(t)
			}
			if !f.b.takeN(cost) {
				return 0, false
			}
			if x, ok := v.Interface().(error); ok && iface == errorType {
				m = x.Error
			} else {
				m = v.Interface().(fmt.Stringer).String
			}
			s := guard(m, Mask)
			if s == Mask {
				return 0, false
			}
			n := 4*len(s) + 2 // quoted, by %q
			return n, n <= maxFormatLen && f.b.takeN(textCost(len(s)))
		}
	}
	bytes := func(n int) (int, bool) {
		n = 4*n + 2
		return n, n <= maxFormatLen && f.b.takeN(textCost(n))
	}
	switch v.Kind() {
	case reflect.String:
		return bytes(v.Len())
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return bytes(v.Len())
		}
		n := len("[]")
		for i := range v.Len() {
			m, ok := f.textBound(v.Index(i), depth+1)
			n += m + 1
			if !ok || n > maxFormatLen {
				return n, false
			}
		}
		return n, true
	case reflect.Map:
		n := len("map[]")
		for it := v.MapRange(); it.Next(); {
			k, ok := f.textBound(it.Key(), depth+1)
			if !ok {
				return n, false
			}
			e, ok := f.textBound(it.Value(), depth+1)
			n += k + e + 2
			if !ok || n > maxFormatLen {
				return n, false
			}
		}
		return n, true
	case reflect.Struct:
		n := len("{}")
		for i := range v.NumField() {
			m, ok := f.textBound(v.Field(i), depth+1)
			n += len(t.Field(i).Name) + 2 + m
			if !ok || n > maxFormatLen {
				return n, false
			}
		}
		return n, true
	case reflect.Pointer:
		if v.IsNil() {
			return len("<nil>"), true
		}
		// &{...} at the top, an address below it.
		n, ok := f.textBound(v.Elem(), depth+1)
		return n + scalar, ok
	}
	return scalar, true // booleans, numbers, channels, functions
}

// wraps reports whether the Error method of err, found at depth, an error
// of a type that the formatter does not write itself and that wraps other
// errors, may be called. Its Error method cannot be bounded once called,
// so the errors it wraps are counted first, once for each path to them,
// as an Error method that writes the message of each wrapped error would
// write them: there must be no more than maxDepth levels of them, no
// more than the budget left, and no more of their known text than
// maxFormatLen. Each error counted uses one visit, and each KiB of its
// text one more, whether the whole fits or not. The text of an error that
// wraps none is that of its Error method, called here; the text of a
// standard library wrapper is bounded by that of all its fields that are
// not errors (see [formatter.ownText]), String methods included; the
// text of any other wrapper is user code, not known before its Error
// method returns. A panic in an Unwrap, Error or String method counts as
// not fitting.
func (f *formatter) wraps(err error, depth int) bool {
	total := 0
	var walk func(e error, d int) bool
	walk = func(e error, d int) bool {
		if d > maxDepth || !f.b.take() {
			return false
		}
		t := reflect.TypeOf(e)
		if !isWrapper(t) {
			if !f.b.takeN(copyCost(t, errorType)) {
				return false
			}
			s := guard(e.Error, Mask)
			if s == Mask {
				return false
			}
			// Checked against the text limit and the budget before it
			// is read (see [panicked]).
			total += len(s)
			return total <= maxFormatLen && f.b.takeN(textCost(len(s))) && !panicked(s)
		}
		n, ok := f.ownText(e)
		total += n
		if !ok || total > maxFormatLen {
			return false
		}
		type wrapped struct {
			errs []error
			ok   bool // false if Unwrap panicked
		}
		// Unwrap, like Error, copies a value receiver: a large error
		// value reached on many paths is copied once per path. Charge
		// it before the call.
		unwrapIface := unwrapType
		if t.Implements(unwrapAllType) {
			unwrapIface = unwrapAllType
		}
		if !f.b.takeN(copyCost(t, unwrapIface)) {
			return false
		}
		w := guard(func() wrapped {
			switch u := e.(type) {
			case interface{ Unwrap() []error }:
				return wrapped{u.Unwrap(), true}
			case interface{ Unwrap() error }:
				return wrapped{[]error{u.Unwrap()}, true}
			}
			return wrapped{nil, true}
		}, wrapped{})
		if !w.ok {
			return false
		}
		for _, child := range w.errs {
			if child != nil && !walk(child, d+1) {
				return false
			}
		}
		return true
	}
	return walk(err, depth)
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

// mapValue writes map v with its keys sorted. Copying the entries,
// sorting them and checking them for equal keys looks into every key
// several times, so all of it is charged to the budget before any entry is
// copied, from quantities that do not depend on the order map iteration
// gives the entries: one visit per entry copied, and one more per KiB of
// its key and value; and, for each of the ⌈log2(n+1)⌉+1 rounds of
// comparisons that sorting n keys and then checking neighbours for
// equality is charged, the cost of every key (see [keyCost]). A map that
// costs more than the visits left is masked whole, and the budget is
// spent.
func (f *formatter) mapValue(v reflect.Value, depth int) {
	n := v.Len()
	if n == 0 {
		f.write("map[]")
		return
	}
	kt, et := v.Type().Key(), v.Type().Elem()
	perEntry := 1 + int(min((kt.Size()+et.Size())>>10, maxVisits+1))
	if !f.b.takeN(min(n, f.b.left+1) * perEntry) {
		f.mask() // too many entries, or too large, to copy
		return
	}
	// The keys' cost: the same for every key of a type without
	// interfaces or strings, found from the type; otherwise counted key
	// by key, in full before any is charged, so that the decision does
	// not depend on iteration order. The count stops once it passes the
	// visits left: the map is masked then.
	keys, limit := 0, f.b.left
	if static := typeCost(kt, limit+1); static >= 0 {
		keys = n * static // n, static <= maxVisits+2: no overflow
	} else {
		for it := v.MapRange(); it.Next() && keys <= limit; {
			keys += keyCost(it.Key(), limit+1)
		}
	}
	rounds := bits.Len(uint(n)) + 1
	if !f.b.takeN(min(rounds*keys, limit+1)) {
		f.mask()
		return
	}
	if !f.push(v) {
		return
	}
	defer f.pop()
	type entry struct{ k, v reflect.Value }
	entries := make([]entry, 0, n)
	for it := v.MapRange(); it.Next(); {
		entries = append(entries, entry{it.Key(), it.Value()})
	}
	slices.SortFunc(entries, func(a, b entry) int { return compareKeys(a.k, b.k, 0) })
	// Distinct keys that compare equal (NaNs, or keys holding them) keep
	// the map's random iteration order, so the text, and a hash of it,
	// would change from call to call. Fail closed instead.
	for i := 1; i < len(entries); i++ {
		if compareKeys(entries[i-1].k, entries[i].k, 0) == 0 {
			f.mask()
			return
		}
	}
	f.write("map[")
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
}

// typeCost returns the number of values that [compareKeys] may look at to
// compare two keys of type t: one for a key of a basic kind, a pointer or
// a channel, and the sum over the elements or fields of an array or
// struct, at least one.
// Past limit, which must be at most maxVisits+1, it returns limit+1. It
// returns -1 if t holds an interface or a string, whose cost depends on
// the value (see [keyCost]), and the rest of t costs no more than limit.
//
// It takes time linear in the distinct types that t is made of, not in
// its values: the cost of each type is found once and kept (see
// [staticCost]), so a key type of 60 levels of two-field structs, which
// has 2^60 leaves, costs 60 steps.
func typeCost(t reflect.Type, limit int) int {
	c := staticCost(t)
	switch {
	case c.cost > limit:
		return limit + 1
	case c.dynamic:
		return -1
	}
	return c.cost
}

// typeInfo is what [staticCost] finds for a type.
type typeInfo struct {
	// cost is the number of values that comparing two values of the type
	// may look at, counting an interface or a string as one, and at most
	// maxCost.
	cost int
	// dynamic reports whether the type holds an interface or a string,
	// whose cost depends on the value. It may be false when cost is
	// maxCost: the walk stops there.
	dynamic bool
}

// maxCost is where [staticCost] stops counting: more than any limit that
// [typeCost] is given.
const maxCost = maxVisits + 2

// typeInfos holds the typeInfo of every type that [staticCost] has seen.
// It grows with the distinct types logged, as reflect's own caches do.
var typeInfos sync.Map // reflect.Type -> typeInfo

// staticCost returns the typeInfo of t. It is found once per type, from
// the typeInfo of the types t is made of, and the walk over the fields of
// a struct stops once the sum reaches maxCost.
func staticCost(t reflect.Type) typeInfo {
	if c, ok := typeInfos.Load(t); ok {
		return c.(typeInfo)
	}
	meter(1)
	c := typeInfo{cost: 1}
	switch t.Kind() {
	case reflect.Interface, reflect.String:
		c.dynamic = true
	case reflect.Array:
		if t.Len() > 0 {
			e := staticCost(t.Elem())
			c = typeInfo{min(e.cost*min(t.Len(), maxCost), maxCost), e.dynamic}
		}
	case reflect.Struct:
		sum := 0
		for i := 0; i < t.NumField() && sum < maxCost; i++ {
			e := staticCost(t.Field(i).Type)
			sum = min(sum+e.cost, maxCost)
			c.dynamic = c.dynamic || e.dynamic
		}
		c.cost = max(sum, 1)
	}
	typeInfos.Store(t, c)
	return c
}

// keyCost is [typeCost] for the key k, whose type may hold interfaces and
// strings: it looks at the values interfaces hold, and counts a string as
// one value and one more per KiB, since comparing two strings that share
// a long prefix reads it, and the value an interface holds one more per
// KiB of the name of its type, which comparing keys of different types
// reads, stopping past limit and, as [compareKeys] does,
// below maxDepth levels of nesting, so a key that holds a long chain of
// interfaces costs no more than the levels compared. It takes time linear
// in the values it counts, not in the bytes of their strings.
func keyCost(k reflect.Value, limit int) int {
	return keyCostAt(k, limit, 0)
}

func keyCostAt(k reflect.Value, limit, depth int) int {
	meter(1)
	if depth > maxDepth {
		return 1
	}
	if c := typeCost(k.Type(), limit); c >= 0 {
		return c
	}
	switch k.Kind() {
	case reflect.Interface:
		if k.IsNil() {
			return 1
		}
		// Keys of different dynamic types are ordered by the names of
		// their types, which a comparison reads: one more visit per KiB.
		name := textCost(len(k.Elem().Type().String()))
		return min(name+keyCostAt(k.Elem(), limit, depth+1), limit+1)
	case reflect.String:
		return min(1+textCost(k.Len()), limit+1)
	case reflect.Array:
		sum := 0
		for i := 0; i < k.Len() && sum <= limit; i++ {
			sum += keyCostAt(k.Index(i), limit, depth+1)
		}
		return min(max(sum, 1), limit+1)
	case reflect.Struct:
		sum := 0
		for i := 0; i < k.NumField() && sum <= limit; i++ {
			sum += keyCostAt(k.Field(i), limit, depth+1)
		}
		return min(max(sum, 1), limit+1)
	}
	return 1
}

// compareKeys orders two map keys of the same static type: by kind, then
// by value. Pointers and channels are ordered by address. Keys nested
// deeper than maxDepth compare equal. Its cost is charged before sorting:
// see [keyCost].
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
		meter(1 + min(a.Len(), b.Len()))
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
			an, bn := a.Elem().Type().String(), b.Elem().Type().String()
			meter(1 + min(len(an), len(bn)))
			return strings.Compare(an, bn)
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

// slogAttr writes a slog.Attr at depth as "k=v", with the value written by
// [formatter.slogValue].
func (f *formatter) slogAttr(a slog.Attr, depth int) {
	f.write(a.Key)
	f.buf = append(f.buf, '=')
	f.slogValue(a.Value, depth)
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
			f.slogAttr(a, depth+1)
		}
		f.buf = append(f.buf, ']')
	case slog.KindAny:
		f.any(v.Any(), depth)
	case slog.KindString:
		if f.enter(depth) {
			f.write(v.String()) // not copied unless it fits
		}
	case slog.KindTime:
		if f.enter(depth) {
			f.time(v.Time())
		}
	default:
		// Numbers, booleans and durations: no user code, no recursion,
		// and short text.
		if f.enter(depth) {
			f.write(v.String())
		}
	}
}

// urlValue writes v if it is a url.URL or url.Userinfo, or a pointer to
// one, and reports whether it was. Their String methods, and their fields
// written as fields, hold the password: they are written by
// [formatter.url] and [formatter.userinfo] instead, whether v was reached
// through exported fields or not. The values are read field by field, as
// reflect allows for unexported ones, and anything not as expected is
// masked.
func (f *formatter) urlValue(v reflect.Value) bool {
	switch v.Type() {
	case urlPtrType, userinfoPtrType:
		if v.IsNil() {
			if v.Type() == urlPtrType {
				f.write("<nil>")
			} // a nil *url.Userinfo is written as ""
			return true
		}
		v = v.Elem()
	case urlType, userinfoType:
	default:
		return false
	}
	if v.Type() == userinfoType {
		u, ok := userinfoOf(v)
		if !ok {
			f.mask()
			return true
		}
		f.userinfo(u)
		return true
	}
	var u url.URL
	for _, name := range []string{"Scheme", "Opaque", "Host", "Path", "RawPath", "RawQuery", "Fragment", "RawFragment"} {
		fv := v.FieldByName(name)
		if fv.Kind() != reflect.String {
			f.mask()
			return true
		}
		reflect.ValueOf(&u).Elem().FieldByName(name).SetString(fv.String())
	}
	for _, name := range []string{"ForceQuery", "OmitHost"} {
		fv := v.FieldByName(name)
		if fv.Kind() != reflect.Bool {
			f.mask()
			return true
		}
		reflect.ValueOf(&u).Elem().FieldByName(name).SetBool(fv.Bool())
	}
	if user := v.FieldByName("User"); user.Type() != userinfoPtrType {
		f.mask()
		return true
	} else if !user.IsNil() {
		ui, ok := userinfoOf(user.Elem())
		if !ok {
			f.mask()
			return true
		}
		u.User = ui
	}
	f.url(&u)
	return true
}

// userinfoOf returns a copy of v, a url.Userinfo, read field by field;
// false if its fields are not as expected.
func userinfoOf(v reflect.Value) (*url.Userinfo, bool) {
	name, pw, set := v.FieldByName("username"), v.FieldByName("password"), v.FieldByName("passwordSet")
	if name.Kind() != reflect.String || pw.Kind() != reflect.String || set.Kind() != reflect.Bool {
		return nil, false
	}
	if set.Bool() {
		return url.UserPassword(name.String(), pw.String()), true
	}
	return url.User(name.String()), true
}

// url writes u as [Redactor.URL] reads it: its String, parsed again (see
// [canonicalURL]), with the password of its userinfo replaced by the mask
// whatever the rules, and an opaque part that holds an '@' replaced by the
// mask; if the text does not parse, the mask. The formatter has no rules
// to check a password with, and the text it writes is checked as a whole
// after. The length of the text is bounded from u's fields, and checked
// against the text limit and the budget, before any of it is made.
func (f *formatter) url(u *url.URL) {
	n := len(u.Scheme) + len(u.Opaque) + len(u.Host) + len(u.Path) + len(u.RawPath) +
		len(u.RawQuery) + len(u.Fragment) + len(u.RawFragment)
	if u.User != nil {
		pw, _ := u.User.Password()
		n += len(u.User.Username()) + len(pw)
	}
	// Each byte is escaped in at most 3, and a canonical form adds
	// fewer than 16 bytes of punctuation.
	if !f.fits(3*n + 16 + len(Mask)) {
		return
	}
	p, ok := canonicalURL(u)
	if !ok {
		f.mask()
		return
	}
	f.write(maskedURL(p))
}

// maskedURL returns the text of p, a parsed URL, with the password of its
// userinfo replaced by the mask, or its scheme and the mask if its opaque
// part holds an '@' (see [Redactor.URL]).
func maskedURL(p *url.URL) string {
	if strings.Contains(p.Opaque, "@") {
		return p.Scheme + ":" + Mask
	}
	if p.User != nil {
		if _, hasPw := p.User.Password(); hasPw {
			c := *p
			c.User = url.UserPassword(p.User.Username(), Mask)
			return c.String()
		}
	}
	return p.String()
}

// urlText returns s, the text of a URL held as a string (the URL of a
// *url.Error), with the password of its userinfo replaced by the mask, as
// [formatter.url] writes it. Text that holds no password is returned as
// it is. Text that does not parse is the mask if it holds an '@', which
// may end a userinfo, and as it is otherwise. The result is at most
// 3*len(s)+len(Mask)+16 bytes: a byte is escaped in at most 3.
func urlText(s string) string {
	p, err := url.Parse(s)
	switch {
	case err != nil:
		if strings.Contains(s, "@") {
			return Mask
		}
		return s
	case strings.Contains(p.Opaque, "@"):
		return maskedURL(p)
	case p.User == nil:
		return s
	}
	if _, hasPw := p.User.Password(); !hasPw {
		return s
	}
	return maskedURL(p)
}

// userinfo writes u as its String method does, "name:password", but with
// the password replaced by the mask.
func (f *formatter) userinfo(u *url.Userinfo) {
	if u == nil {
		return // as String writes a nil *url.Userinfo
	}
	name := u.Username()
	if !f.fits(3*len(name) + 1 + 3*len(Mask)) {
		return
	}
	if _, hasPw := u.Password(); hasPw {
		f.write(url.UserPassword(name, Mask).String())
		return
	}
	f.write(url.User(name).String())
}

// maxTimeLen bounds the text of a time.Time besides its zone name: the
// date, with a year of up to 12 digits and a sign, the clock to the
// nanosecond, the offset and a monotonic clock reading.
const maxTimeLen = 96

// timeLen returns a bound on the length of t.String(), found without
// making it: the zone name, which time.FixedZone takes from the caller,
// may be of any length.
func timeLen(t time.Time) int {
	name, _ := t.Zone() // not copied
	return len(name) + maxTimeLen
}

// time writes t as its String method does, checked against the text
// limit and charged before that text is made.
func (f *formatter) time(t time.Time) {
	if f.fits(timeLen(t)) {
		f.write(t.String())
	}
}
