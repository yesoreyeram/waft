package extract

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// fuzzLimits are small, so fuzzing reaches every limit.
var fuzzLimits = Limits{MaxBytes: 4096, MaxRows: 50, MaxColumns: 8, MaxDepth: 8, MaxLineBytes: 256, MaxFrameBytes: 8192}

func fuzzSpec(lenient bool) Spec {
	s := Spec{Limits: fuzzLimits}
	if lenient {
		s.Mode = Lenient
	}
	return s
}

// checkExtract runs x on data and checks what every result satisfies: a
// valid frame within the limits, or an error with one of this package's
// codes that does not quote the payload.
func checkExtract(t *testing.T, x Extractor, data string) {
	t.Helper()
	f, err := x.Extract(context.Background(), strings.NewReader(data))
	if err != nil {
		if f != nil {
			t.Fatal("frame and error")
		}
		if !slices.Contains(Codes(), faults.CodeOf(err)) || faults.CodeOf(err) == CodeReadFailed {
			t.Fatalf("unexpected error %v", err)
		}
		if len(data) >= 16 && strings.Contains(err.Error(), data) {
			t.Fatalf("error quotes the payload: %v", err)
		}
		return
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("invalid frame: %v", err)
	}
	if f.Len() > fuzzLimits.MaxRows || len(f.Fields()) > fuzzLimits.MaxColumns || f.Size() > fuzzLimits.MaxFrameBytes {
		t.Fatalf("frame beyond limits: %d rows, %d fields, %d bytes", f.Len(), len(f.Fields()), f.Size())
	}
	if f.Status() != frame.StatusComplete && len(f.Meta().Reasons) == 0 {
		t.Fatalf("status %s without reasons", f.Status())
	}
}

func FuzzParsePath(f *testing.F) {
	for _, s := range []string{"", "$", "a.b", "$.a[0]", `$["a\"b"][12].c-d_é`, "a..b", "[01]", `["\u00e9"]`, "$[", "a[99999999999999999999]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		segs, err := parsePath(s)
		if err != nil {
			if len(s) >= 8 && strings.Contains(err.Error(), s) {
				t.Fatalf("error quotes the path: %v", err)
			}
			return
		}
		canon := formatPath(segs)
		again, err := parsePath(canon)
		if err != nil {
			t.Fatalf("canonical form %q of %q does not parse: %v", canon, s, err)
		}
		if !reflect.DeepEqual(segs, again) && !(len(segs) == 0 && len(again) == 0) {
			t.Fatalf("%q -> %q: %v != %v", s, canon, segs, again)
		}
		if formatPath(again) != canon {
			t.Fatalf("formatPath is not idempotent for %q", s)
		}
	})
}

func FuzzJSON(f *testing.F) {
	for _, s := range []string{
		`[{"a":1,"b":"x"},{"a":2.5,"c":[1,{"d":null}]}]`, `{"r":[{"a":true}]}`, `[1,2]`, `[{"a":1,"a":2}]`,
		`{"r":{"x":"2026-01-01T00:00:00Z"}}`, `[[[[[[[[[1]]]]]]]]]`, `[{"":1}]`, `[] x`, `[{"a":"\ud800"}]`,
	} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, data string, lenient bool) {
		x, err := NewJSON(fuzzSpec(lenient), "")
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
		spec := fuzzSpec(lenient)
		spec.Columns = []Column{{Name: "a", Path: "$.a", Type: frame.Int64, Nullable: true}, {Name: "b", Path: "r[0].b"}}
		x, err = NewJSON(spec, "r")
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
	})
}

func FuzzNDJSON(f *testing.F) {
	for _, s := range []string{"{\"a\":1}\n{\"a\":\"x\"}\n", "1\n\n[2]\r\n", "{bad\n{\"b\":{}}", "{\"a\":1} 2\n", strings.Repeat("[", 10) + "\n"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, data string, lenient bool) {
		x, err := NewNDJSON(fuzzSpec(lenient))
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
	})
}

func fuzzCSV(f *testing.F, comma rune) {
	sep := string(comma)
	for _, s := range []string{"a" + sep + "b\n1" + sep + "x\n2" + sep + "\n", "a\n\"q\"\"\"\n", "a" + sep + "a\n", "a\n\"x\n", "a" + sep + "b\n1\n", "\n\n", "#c\na\n1\n"} {
		f.Add(s, false, false)
		f.Add(s, true, true)
	}
	f.Fuzz(func(t *testing.T, data string, lenient, noHeader bool) {
		x, err := NewCSV(fuzzSpec(lenient), CSVOptions{Comma: comma, Comment: '#', NoHeader: noHeader})
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
	})
}

func FuzzCSV(f *testing.F) { fuzzCSV(f, ',') }

func FuzzTSV(f *testing.F) { fuzzCSV(f, '\t') }

func FuzzRegex(f *testing.F) {
	re := regexp.MustCompile(`^(?P<level>\w+)(?: (?P<n>-?\d+))?(?: (?P<rest>.*))?$`)
	for _, s := range []string{"info 1 x\nwarn\n", "\n\n", "- x\n", "a 9999999999999999999999\n", "a\xff\n"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, data string, lenient bool) {
		x, err := NewRegex(fuzzSpec(lenient), re)
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
	})
}

func FuzzLogfmt(f *testing.F) {
	for _, s := range []string{"a=1 b=\"x y\" c\n", "a=1 a=2\n", "=\n", "a=\"\\u00e9\" b=\n", "a=\"x\nb", "a=x\"y\n", "\xff=1\n"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, data string, lenient bool) {
		x, err := NewLogfmt(fuzzSpec(lenient))
		if err != nil {
			t.Fatal(err)
		}
		checkExtract(t, x, data)
		// The line parser alone: an accepted line has non-empty keys
		// without spaces, "=" or quotes.
		for line := range strings.Lines(data) {
			ms, msg := parseLogfmt(strings.TrimRight(line, "\r\n"))
			if msg != "" {
				continue
			}
			for _, m := range ms {
				if m.key == "" || strings.ContainsAny(m.key, " \t=\"") {
					t.Fatalf("bad key %q", m.key)
				}
			}
		}
	})
}
