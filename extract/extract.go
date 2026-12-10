package extract

import (
	"context"
	"io"
	"regexp"
	"unicode/utf8"

	"github.com/yesoreyeram/waft/frame"
)

// Extractor turns a payload into a frame. Implementations are immutable
// and safe for concurrent use; each call reads r once, up to the limits of
// its [Spec].
type Extractor interface {
	// Extract reads r and returns a frame. A limit that stops the read is
	// not an error: the frame holds the rows read so far, has status
	// [frame.StatusTruncated] and a reason naming the limit. Errors are
	// [*faults.Error] values with the codes listed in [Codes], or the
	// context's error.
	Extract(ctx context.Context, r io.Reader) (*frame.Frame, error)
}

// Column maps a value in each record to a frame field.
type Column struct {
	// Name is the field name. It must be non-empty, valid UTF-8 and
	// unique in the spec.
	Name string
	// Path says where the value is. JSON and NDJSON: a JSON path relative
	// to the record (see the package documentation). CSV and TSV: the
	// header name, or "c1", "c2", ... without a header. Regex: the name of
	// a capture group. Logfmt: the key. Empty means Name.
	Path string
	// Type is the field kind. The zero value, [frame.KindInvalid], infers
	// the kind from the values (see the package documentation).
	Type frame.Kind
	// Nullable says whether the field may hold nulls. When Type is
	// inferred, nullability is inferred too, and Nullable forces it on.
	Nullable bool
}

// Mode says what an extractor does with bad data.
type Mode uint8

const (
	// Strict rejects the payload at the first malformed record, value
	// that does not convert, or null in a non-nullable column. It is the
	// zero value.
	Strict Mode = iota
	// Lenient skips malformed records (reason [ReasonRecordSkipped]),
	// stores values that do not convert as null (reason
	// [ReasonValueInvalid]) and widens non-nullable columns that receive
	// nulls ([frame.ReasonNullabilityWidened]). Skipped records and
	// invalid values mark the frame [frame.StatusPartial]. A malformed
	// JSON document or CSV quoting error still fails, because reading
	// cannot resume after it.
	Lenient
)

// Default limits, used for every [Limits] field left at zero.
const (
	DefaultMaxBytes      int64 = 64 << 20
	DefaultMaxFrameBytes int64 = 256 << 20
	DefaultMaxRows             = 1_000_000
	DefaultMaxColumns          = 1_000
	DefaultMaxDepth            = 64
	DefaultMaxLineBytes        = 1 << 20
)

// Limits bound what an extractor reads and builds. A zero field takes its
// default (DefaultMaxBytes, ...); a negative one is invalid. Every read is
// bounded: there is no "unlimited".
//
// Reaching MaxBytes, MaxRows, MaxDepth, MaxLineBytes or MaxFrameBytes
// stops the read; inferred columns beyond MaxColumns are dropped. Either
// way the frame keeps what was read, has status [frame.StatusTruncated]
// and a reason: [frame.ReasonByteCap], [frame.ReasonRowCap],
// [ReasonDepthCap], [ReasonLineCap] or [ReasonColumnCap].
type Limits struct {
	MaxBytes      int64 // payload bytes read
	MaxFrameBytes int64 // estimated frame size ([frame.Frame.Size]) and records held while reading, at 40 bytes a cell plus text
	MaxRows       int   // rows in the frame
	MaxColumns    int   // columns in the frame
	MaxDepth      int   // JSON nesting depth (JSON and NDJSON)
	MaxLineBytes  int   // bytes in one line (NDJSON, CSV, TSV, regex, logfmt)
}

func (l Limits) withDefaults() Limits {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&l.MaxRows, DefaultMaxRows)
	def(&l.MaxColumns, DefaultMaxColumns)
	def(&l.MaxDepth, DefaultMaxDepth)
	def(&l.MaxLineBytes, DefaultMaxLineBytes)
	if l.MaxBytes == 0 {
		l.MaxBytes = DefaultMaxBytes
	}
	if l.MaxFrameBytes == 0 {
		l.MaxFrameBytes = DefaultMaxFrameBytes
	}
	return l
}

// Spec says how to map records to a frame.
type Spec struct {
	// Name is the frame name.
	Name string
	// Columns are the fields to extract, in order. Empty infers them from
	// the payload (see the package documentation).
	Columns []Column
	// Mode is [Strict] (the zero value) or [Lenient].
	Mode Mode
	// Limits bound the read.
	Limits Limits
}

// CSVOptions configure [NewCSV] and [NewTSV].
type CSVOptions struct {
	// Comma is the field delimiter; zero means ','. [NewTSV] always uses
	// a tab.
	Comma rune
	// Comment, if not zero, starts comment lines, which are skipped.
	Comment rune
	// NoHeader says the first row is data. Columns are then named c1,
	// c2, ... in order.
	NoHeader bool
}

type format uint8

const (
	formatJSON format = iota
	formatNDJSON
	formatCSV
	formatRegex
	formatLogfmt
)

// column is a validated [Column].
type column struct {
	name     string
	path     string // as written in errors and FieldMeta.Origin
	kind     frame.Kind
	nullable bool
	segs     []segment // JSON formats
}

// extractor implements every format. It is immutable after construction.
type extractor struct {
	format format
	name   string
	mode   Mode
	limits Limits
	cols   []column // nil: infer
	root   []segment
	csv    CSVOptions
	re     *regexp.Regexp
	groups []string // named groups of re, in order
}

// NewJSON returns an extractor for one JSON document. root is a JSON path
// (see the package documentation) to the records: an array is a list of
// records, read one element at a time; any other value is one record. ""
// or "$" is the whole document.
func NewJSON(spec Spec, root string) (Extractor, error) {
	segs, err := parsePath(root)
	if err != nil {
		return nil, specError("root path: %v", err)
	}
	x, err := newExtractor(formatJSON, spec)
	if err != nil {
		return nil, err
	}
	x.root = segs
	return x, nil
}

// NewNDJSON returns an extractor for newline-delimited JSON: one JSON
// value per line, each a record. Empty lines are skipped.
func NewNDJSON(spec Spec) (Extractor, error) {
	return newExtractor(formatNDJSON, spec)
}

// NewCSV returns an extractor for comma-separated values (RFC 4180, as
// read by encoding/csv). Every row must have as many fields as the first.
func NewCSV(spec Spec, opts CSVOptions) (Extractor, error) {
	if opts.Comma == 0 {
		opts.Comma = ','
	}
	if !validDelim(opts.Comma) || opts.Comment != 0 && (!validDelim(opts.Comment) || opts.Comment == opts.Comma) {
		return nil, specError("invalid CSV delimiter or comment character")
	}
	x, err := newExtractor(formatCSV, spec)
	if err != nil {
		return nil, err
	}
	x.csv = opts
	return x, nil
}

// NewTSV returns an extractor for tab-separated values: [NewCSV] with a
// tab as the delimiter, whatever opts.Comma holds.
func NewTSV(spec Spec, opts CSVOptions) (Extractor, error) {
	opts.Comma = '\t'
	return NewCSV(spec, opts)
}

func validDelim(r rune) bool {
	return r != '"' && r != '\r' && r != '\n' && r != utf8.RuneError && utf8.ValidRune(r)
}

// NewRegex returns an extractor that matches re against each line. Each
// named capture group is a column; a group that did not take part in the
// match is missing. re need not match the whole line; anchor it with ^
// and $ to require that. A line re does not match is malformed. Empty
// lines are skipped.
func NewRegex(spec Spec, re *regexp.Regexp) (Extractor, error) {
	if re == nil {
		return nil, specError("nil pattern")
	}
	var groups []string
	seen := map[string]bool{}
	for _, n := range re.SubexpNames() {
		if n == "" {
			continue
		}
		if seen[n] {
			return nil, specError("pattern has duplicate group name %q", n)
		}
		seen[n] = true
		groups = append(groups, n)
	}
	if len(groups) == 0 {
		return nil, specError("pattern has no named groups")
	}
	x, err := newExtractor(formatRegex, spec)
	if err != nil {
		return nil, err
	}
	for _, c := range x.cols {
		if !seen[c.path] {
			return nil, specError("column %q: pattern has no group %q", c.name, c.path)
		}
	}
	// The extractor keeps its own copy, so the caller's later configuration
	// (such as Longest) cannot change its results or race with its matching.
	//lint:ignore SA1019 Copy is the only way to take a copy with the caller's Longest setting independent of ours.
	x.re = re.Copy()
	x.groups = groups
	return x, nil
}

// NewLogfmt returns an extractor for logfmt lines: space-separated
// key=value pairs. A value is bare (no spaces, quotes or "=") or a
// double-quoted Go string literal; a key without "=" has the value "true".
// A duplicate key makes the line malformed. Empty lines are skipped.
func NewLogfmt(spec Spec) (Extractor, error) {
	return newExtractor(formatLogfmt, spec)
}

func newExtractor(f format, spec Spec) (*extractor, error) {
	if spec.Mode != Strict && spec.Mode != Lenient {
		return nil, specError("unknown mode %d", spec.Mode)
	}
	l := spec.Limits
	if l.MaxBytes < 0 || l.MaxFrameBytes < 0 || l.MaxRows < 0 || l.MaxColumns < 0 || l.MaxDepth < 0 || l.MaxLineBytes < 0 {
		return nil, specError("negative limit")
	}
	l = l.withDefaults()
	if !utf8.ValidString(spec.Name) {
		return nil, specError("frame name is not valid UTF-8")
	}
	if len(spec.Columns) > l.MaxColumns {
		return nil, specError("%d columns, limit %d", len(spec.Columns), l.MaxColumns)
	}
	x := &extractor{format: f, name: spec.Name, mode: spec.Mode, limits: l}
	seen := map[string]bool{}
	for i, c := range spec.Columns {
		switch {
		case c.Name == "" || !utf8.ValidString(c.Name):
			return nil, specError("column %d: name is empty or not valid UTF-8", i+1)
		case seen[c.Name]:
			return nil, specError("column %q: duplicate name", c.Name)
		case c.Type != frame.KindInvalid && !c.Type.Valid():
			return nil, specError("column %q: invalid type", c.Name)
		case !utf8.ValidString(c.Path):
			return nil, specError("column %q: path is not valid UTF-8", c.Name)
		}
		seen[c.Name] = true
		col := column{name: c.Name, path: c.Path, kind: c.Type, nullable: c.Nullable}
		if col.path == "" {
			col.path = c.Name
		}
		if f == formatJSON || f == formatNDJSON {
			if c.Path == "" {
				col.segs = []segment{{key: c.Name, index: -1}}
			} else {
				segs, err := parsePath(c.Path)
				if err != nil {
					return nil, specError("column %q: %v", c.Name, err)
				}
				col.segs = segs
			}
		}
		x.cols = append(x.cols, col)
	}
	return x, nil
}
