package extract

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
)

// Sentinel errors that stop a read at a limit. They never leave the
// package: the extractor turns them into a truncated frame.
var (
	errByteLimit  = errors.New("extract: byte limit")
	errLineLimit  = errors.New("extract: line limit")
	errDepthLimit = errors.New("extract: depth limit")
	errRowLimit   = errors.New("extract: row limit")
	errFrameLimit = errors.New("extract: frame byte limit")
)

// limitedReader reads at most n bytes from r and returns errByteLimit once
// more are available. It checks ctx before every read.
type limitedReader struct {
	ctx context.Context
	r   io.Reader
	n   int64 // bytes still allowed
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if err := l.ctx.Err(); err != nil {
		return 0, err
	}
	if l.n < 0 {
		return 0, errByteLimit
	}
	if int64(len(p))-1 > l.n { // not len(p) > l.n+1, which overflows for math.MaxInt64
		p = p[:l.n+1] // one byte more than allowed tells a limit from the end
	}
	n, err := l.r.Read(p)
	if int64(n) > l.n {
		n = int(l.n)
		l.n = -1
		return n, errByteLimit
	}
	l.n -= int64(n)
	return n, err
}

// lineLimitReader returns errLineLimit once a physical line (bytes between
// newlines) is longer than max bytes. Bytes up to the limit pass through.
type lineLimitReader struct {
	r    io.Reader
	max  int
	line int  // bytes since the last newline, not counting a CR before it
	cr   bool // the last byte was a CR, which counts only if no LF follows
}

// Read counts line bytes and stops at the limit. A CR is part of a CRLF line
// ending when an LF follows it, so it is not counted as content; the line
// limit applies to the same content with LF or CRLF endings.
func (l *lineLimitReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	for i, c := range p[:n] {
		if c == '\n' {
			l.line, l.cr = 0, false
			continue
		}
		if l.cr { // the held CR was content after all
			l.cr = false
			l.line++
			if l.line > l.max {
				return i, errLineLimit
			}
		}
		if c == '\r' {
			l.cr = true
			continue
		}
		l.line++
		if l.line > l.max {
			return i, errLineLimit
		}
	}
	return n, err
}

// lineReader reads lines of at most max bytes, without the line ending.
type lineReader struct {
	r   *bufio.Reader
	max int
	buf []byte
}

func newLineReader(r io.Reader, max int) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, min(max+2, 64<<10)), max: max}
}

// next returns the next line, or io.EOF, errLineLimit or the reader's
// error. A final line without a newline is returned. The returned slice is
// valid until the next call.
func (l *lineReader) next() ([]byte, error) {
	l.buf = l.buf[:0]
	for {
		chunk, err := l.r.ReadSlice('\n')
		l.buf = append(l.buf, chunk...)
		if len(bytes.TrimSuffix(bytes.TrimSuffix(l.buf, []byte("\n")), []byte("\r"))) > l.max {
			return nil, errLineLimit
		}
		switch {
		case err == nil:
			return trimEOL(l.buf), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(l.buf) > 0:
			return trimEOL(l.buf), nil
		default:
			return nil, err
		}
	}
}

func trimEOL(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	return bytes.TrimSuffix(b, []byte("\r"))
}
