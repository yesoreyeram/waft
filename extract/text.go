package extract

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yesoreyeram/waft/faults"
)

// headerError reports a CSV header that cannot name columns.
func headerError(format string, args ...any) error {
	return faults.New(faults.Invalid, CodeSyntax, publicMessage(CodeSyntax)).
		WithDetail("header: " + fmt.Sprintf(format, args...))
}

// csvError turns an encoding/csv error into an extraction error. Its text
// names lines and columns, never field content.
func (r *run) csvError(err error) error {
	var pe *csv.ParseError
	switch {
	case errors.Is(err, errByteLimit), errors.Is(err, errLineLimit), errors.Is(err, errRowLimit):
		return err
	case errors.As(err, &pe):
		return rowError(CodeSyntax, r.row+1, "", fmt.Sprintf("malformed CSV at line %d, column %d", pe.Line, pe.Column))
	}
	return readError(err)
}

// readCSV reads CSV or TSV rows.
func (r *run) readCSV(rd io.Reader) error {
	cr := csv.NewReader(&lineLimitReader{r: rd, max: r.x.limits.MaxLineBytes})
	cr.Comma = r.x.csv.Comma
	cr.Comment = r.x.csv.Comment

	first, err := cr.Read()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return r.csvError(err)
	}
	keys := first
	if r.x.csv.NoHeader {
		keys = make([]string, len(first))
		for i := range keys {
			keys[i] = "c" + strconv.Itoa(i+1)
		}
	}
	index := make(map[string]int, len(keys))
	for i, k := range keys {
		if k == "" || !utf8.ValidString(k) {
			return headerError("column %d is empty or not valid UTF-8", i+1)
		}
		if _, dup := index[k]; dup {
			return headerError("column %d repeats a name", i+1)
		}
		index[k] = i
	}
	r.declare(keys, keyPath)
	row := first
	if !r.x.csv.NoHeader {
		row = nil
	}
	for {
		if row == nil {
			row, err = cr.Read()
			if err == io.EOF {
				return nil
			}
			var perr *csv.ParseError
			if err != nil && !errors.Is(err, csv.ErrFieldCount) {
				// Only a parse error after the row cap proves another record
				// exists; a failing reader must still be reported as such.
				if r.full() && errors.As(err, &perr) {
					return errRowLimit
				}
				return r.csvError(err)
			}
		}
		if err := r.begin(); err != nil {
			return err
		}
		if len(row) != len(keys) {
			if err := r.malformed(fmt.Sprintf("row has %d fields, want %d", len(row), len(keys))); err != nil {
				return err
			}
			row = nil
			continue
		}
		vals := make([]value, len(row))
		for i, s := range row {
			vals[i] = value{kind: vText, s: strings.Clone(s)}
		}
		if err := r.add(kvSource{keys: keys, vals: vals, index: index}); err != nil {
			return err
		}
		row = nil
	}
}

// readRegex matches the pattern against each line.
func (r *run) readRegex(rd io.Reader) error {
	idx := make([]int, len(r.x.groups))
	index := make(map[string]int, len(r.x.groups))
	for i, g := range r.x.groups {
		idx[i] = r.x.re.SubexpIndex(g)
		index[g] = i
	}
	r.declare(r.x.groups, keyPath)
	lines := newLineReader(rd, r.x.limits.MaxLineBytes)
	for {
		b, err := lines.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return lineError(err)
		}
		if len(b) == 0 {
			continue
		}
		if err := r.begin(); err != nil {
			return err
		}
		line := string(b)
		m := r.x.re.FindStringSubmatchIndex(line)
		if m == nil {
			if err := r.malformed("line does not match the pattern"); err != nil {
				return err
			}
			continue
		}
		vals := make([]value, len(idx))
		for i, g := range idx {
			if m[2*g] >= 0 {
				vals[i] = value{kind: vText, s: strings.Clone(line[m[2*g]:m[2*g+1]])}
			}
		}
		if err := r.add(kvSource{keys: r.x.groups, vals: vals, index: index}); err != nil {
			return err
		}
	}
}

// readLogfmt reads logfmt lines.
func (r *run) readLogfmt(rd io.Reader) error {
	lines := newLineReader(rd, r.x.limits.MaxLineBytes)
	for {
		b, err := lines.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return lineError(err)
		}
		ms, msg := parseLogfmt(string(b))
		// Clone the keys and values so none keeps the whole line alive, since
		// only their own length is charged to the budget.
		for i := range ms {
			ms[i].key = strings.Clone(ms[i].key)
			ms[i].v.s = strings.Clone(ms[i].v.s)
		}
		if msg == "" && len(ms) == 0 {
			continue // empty line
		}
		if err := r.begin(); err != nil {
			return err
		}
		if msg != "" {
			if err := r.malformed(msg); err != nil {
				return err
			}
			continue
		}
		src := kvSource{keys: make([]string, len(ms)), vals: make([]value, len(ms)), index: make(map[string]int, len(ms))}
		dup := false
		for i, m := range ms {
			if _, ok := src.index[m.key]; ok {
				dup = true
				break
			}
			src.keys[i], src.vals[i], src.index[m.key] = m.key, m.v, i
		}
		if dup {
			err = r.malformed("duplicate key")
		} else {
			err = r.add(src)
		}
		if err != nil {
			return err
		}
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' }

// parseLogfmt parses one logfmt line. It returns an error message naming a
// byte offset, never line content.
func parseLogfmt(line string) ([]member, string) {
	var ms []member
	i := 0
	for {
		for i < len(line) && isSpace(line[i]) {
			i++
		}
		if i == len(line) {
			return ms, ""
		}
		start := i
		for i < len(line) && line[i] > ' ' && line[i] != '=' && line[i] != '"' {
			i++
		}
		if i == start {
			return nil, fmt.Sprintf("invalid key at byte %d", i)
		}
		key := line[start:i]
		if i == len(line) || isSpace(line[i]) {
			ms = append(ms, member{key, value{kind: vText, s: "true"}})
			continue
		}
		if line[i] != '=' {
			return nil, fmt.Sprintf("invalid key at byte %d", i)
		}
		i++
		var val string
		if i < len(line) && line[i] == '"' {
			j := i + 1
			for j < len(line) && line[j] != '"' {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(line) {
				return nil, fmt.Sprintf("unterminated quoted value at byte %d", i)
			}
			v, err := strconv.Unquote(line[i : j+1])
			if err != nil {
				return nil, fmt.Sprintf("invalid quoted value at byte %d", i)
			}
			val, i = v, j+1
		} else {
			start := i
			for i < len(line) && line[i] > ' ' && line[i] != '"' {
				i++
			}
			val = line[start:i]
		}
		if i < len(line) && !isSpace(line[i]) {
			return nil, fmt.Sprintf("invalid character at byte %d", i)
		}
		ms = append(ms, member{key, value{kind: vText, s: val}})
	}
}
