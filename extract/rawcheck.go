package extract

import (
	"io"
)

// errRawText is returned by rawChecker when the JSON text holds a string that
// encoding/json would silently change: raw bytes that are not valid UTF-8, or
// a surrogate escape that is not part of a valid pair.
type errRawText struct{ msg string }

func (e errRawText) Error() string { return e.msg }

// rawChecker validates the raw bytes of a JSON document as they stream past,
// before json.Decoder replaces invalid input with U+FFFD. It tracks just enough
// state to know whether a byte is inside a string, and checks UTF-8 and
// surrogate pairing there. Structural errors are left to the decoder.
type rawChecker struct {
	r io.Reader
	// surrogates says whether unpaired surrogate escapes are refused. Lenient
	// mode leaves them to the per-cell handling, but still refuses invalid
	// UTF-8, which the decoder would otherwise replace.
	surrogates bool

	inStr   bool
	esc     bool // a backslash was read inside a string
	hexLeft int  // hex digits still to read in a \u escape
	hexVal  rune
	high    bool // a high surrogate escape was read; a low one must follow

	need   int  // UTF-8 continuation bytes still expected
	lo, hi byte // allowed range of the next continuation byte
}

func (c *rawChecker) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	for i := 0; i < n; i++ {
		if msg := c.step(p[i]); msg != "" {
			return i, errRawText{msg}
		}
	}
	return n, err
}

const (
	msgUTF8   = "a string is not valid UTF-8"
	msgSurrog = "a string holds an unpaired surrogate escape"
	msgEscape = "a string holds an invalid \\u escape"
)

// step checks one byte and returns a message when it is invalid.
func (c *rawChecker) step(b byte) string {
	if c.need > 0 {
		if b < c.lo || b > c.hi {
			return msgUTF8
		}
		c.lo, c.hi = 0x80, 0xBF
		c.need--
		return ""
	}
	if c.high && c.hexLeft == 0 {
		// After a high surrogate only the next \u escape may follow: a
		// backslash, then u. Anything else, including non-ASCII bytes, means
		// the pair is broken. Checked before the UTF-8 path, so no non-ASCII
		// byte gets past it. Hex digits of the escape are checked below.
		if c.esc && b != 'u' || !c.esc && b != '\\' {
			return msgSurrog
		}
	}
	if c.inStr && b >= 0x80 {
		return c.startUTF8(b)
	}
	if !c.inStr {
		if b == '"' {
			c.inStr = true
		}
		return ""
	}
	// Inside a string, ASCII.
	if c.hexLeft > 0 {
		d, ok := hexDigit(b)
		if !ok {
			return msgEscape
		}
		c.hexVal = c.hexVal<<4 | rune(d)
		c.hexLeft--
		if c.hexLeft == 0 {
			return c.endEscape()
		}
		return ""
	}
	if c.esc {
		c.esc = false
		if b == 'u' {
			c.hexLeft, c.hexVal = 4, 0
			return ""
		}
		if c.high {
			return msgSurrog
		}
		return ""
	}
	switch b {
	case '\\':
		c.esc = true
	case '"':
		c.inStr = false
	}
	return ""
}

// endEscape checks a completed \uXXXX escape for pairing.
func (c *rawChecker) endEscape() string {
	if !c.surrogates {
		return ""
	}
	v := c.hexVal
	switch {
	case v >= 0xD800 && v <= 0xDBFF:
		if c.high {
			return msgSurrog
		}
		c.high = true
	case v >= 0xDC00 && v <= 0xDFFF:
		if !c.high {
			return msgSurrog
		}
		c.high = false
	default:
		if c.high {
			return msgSurrog
		}
	}
	return ""
}

// startUTF8 handles a lead byte at or above 0x80 inside a string.
func (c *rawChecker) startUTF8(b byte) string {
	c.lo, c.hi = 0x80, 0xBF
	switch {
	case b >= 0xC2 && b <= 0xDF:
		c.need = 1
	case b == 0xE0:
		c.need, c.lo = 2, 0xA0
	case b == 0xED:
		c.need, c.hi = 2, 0x9F
	case b >= 0xE1 && b <= 0xEF:
		c.need = 2
	case b == 0xF0:
		c.need, c.lo = 3, 0x90
	case b == 0xF4:
		c.need, c.hi = 3, 0x8F
	case b >= 0xF1 && b <= 0xF3:
		c.need = 3
	default:
		return msgUTF8
	}
	return ""
}

func hexDigit(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}
