package extract

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPathLen bounds the length of a JSON path in bytes.
const maxPathLen = 4096

// segment is one step of a JSON path: an object key or an array index.
type segment struct {
	key   string
	index int // -1 for a key
}

// errPath is returned by parsePath; its text never quotes the path.
var errPath = errors.New("invalid JSON path")

// parsePath parses a JSON path (see the package documentation):
//
//	path    = [ "$" ] [ name ] { "." name | "[" index "]" | "[" string "]" }
//	name    = 1*( letter | digit | "_" | "-" )
//	index   = "0" | nonzero-digit *digit
//	string  = a JSON string literal
//
// "$" alone (or "") is the record itself. Errors name the byte offset,
// never the path text.
func parsePath(s string) ([]segment, error) {
	if len(s) > maxPathLen {
		return nil, errPath
	}
	if !utf8.ValidString(s) {
		return nil, errPath
	}
	i := 0
	if strings.HasPrefix(s, "$") {
		i = 1
	} else if s != "" && s[0] != '[' {
		// A leading name without "$" or ".".
		n := nameLen(s)
		if n == 0 {
			return nil, offsetError(0)
		}
		i = n
	}
	var segs []segment
	if i > 0 && s[0] != '$' {
		segs = append(segs, segment{key: s[:i], index: -1})
	}
	for i < len(s) {
		switch s[i] {
		case '.':
			n := nameLen(s[i+1:])
			if n == 0 {
				return nil, offsetError(i + 1)
			}
			segs = append(segs, segment{key: s[i+1 : i+1+n], index: -1})
			i += 1 + n
		case '[':
			seg, n, ok := bracket(s[i:])
			if !ok {
				return nil, offsetError(i)
			}
			segs = append(segs, seg)
			i += n
		default:
			return nil, offsetError(i)
		}
	}
	return segs, nil
}

func offsetError(i int) error {
	return errors.New(errPath.Error() + " at byte " + strconv.Itoa(i))
}

// nameLen returns the length of the name at the start of s.
func nameLen(s string) int {
	n := 0
	for n < len(s) {
		r, size := utf8.DecodeRuneInString(s[n:])
		if r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			break
		}
		n += size
	}
	return n
}

// bracket parses "[index]" or "[\"key\"]" at the start of s and returns the
// segment and the number of bytes used.
func bracket(s string) (segment, int, bool) {
	if len(s) < 3 {
		return segment{}, 0, false
	}
	if s[1] == '"' {
		end := 2
		for end < len(s) && s[end] != '"' {
			if s[end] == '\\' {
				end++
			}
			end++
		}
		if end+1 >= len(s) || s[end+1] != ']' {
			return segment{}, 0, false
		}
		var key string
		if err := json.Unmarshal([]byte(s[1:end+1]), &key); err != nil {
			return segment{}, 0, false
		}
		return segment{key: key, index: -1}, end + 2, true
	}
	end := strings.IndexByte(s, ']')
	if end < 2 {
		return segment{}, 0, false
	}
	digits := s[1:end]
	if len(digits) > 1 && digits[0] == '0' {
		return segment{}, 0, false
	}
	for _, c := range []byte(digits) {
		if c < '0' || c > '9' {
			return segment{}, 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return segment{}, 0, false
	}
	return segment{index: n}, end + 1, true
}

// formatPath writes segs in canonical form: "$", then ".name" for keys that
// are names and ["key"] for other keys, and [n] for indexes.
func formatPath(segs []segment) string {
	var b strings.Builder
	b.WriteByte('$')
	for _, s := range segs {
		switch {
		case s.index >= 0:
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
		case s.key != "" && nameLen(s.key) == len(s.key):
			b.WriteString("." + s.key)
		default:
			q, _ := json.Marshal(s.key)
			b.WriteString("[" + string(q) + "]")
		}
	}
	return b.String()
}
