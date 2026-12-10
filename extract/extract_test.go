package extract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// secret is planted in bad values; no error may contain it.
const secret = "s3cr3t-v4lue"

// dump renders a frame's schema and rows for comparisons.
func dump(f *frame.Frame) string {
	var b strings.Builder
	for i, d := range f.Schema() {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(d.Name + ":" + d.Type.String())
	}
	for r := range f.Len() {
		b.WriteString("\n")
		for i, fl := range f.Fields() {
			if i > 0 {
				b.WriteByte('|')
			}
			switch v := fl.Value(r).(type) {
			case nil:
				if fl.IsMissing(r) {
					b.WriteString("<missing>")
				} else {
					b.WriteString("<null>")
				}
			case json.RawMessage:
				b.Write(v)
			case time.Time:
				b.WriteString(v.UTC().Format(time.RFC3339))
			default:
				fmt.Fprint(&b, v)
			}
		}
	}
	return b.String()
}

func mustExtract(t *testing.T, x Extractor, err error, payload string) *frame.Frame {
	t.Helper()
	if err != nil {
		t.Fatalf("constructor: %v", err)
	}
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("invalid frame: %v", err)
	}
	return f
}

func cols(cs ...Column) Spec { return Spec{Columns: cs} }

func TestExtract(t *testing.T) {
	re := regexp.MustCompile(`^(?P<lvl>\w+)(?: (?P<n>\d+))?$`)
	tests := []struct {
		name    string
		new     func() (Extractor, error)
		payload string
		want    string
	}{
		{"json infer array", func() (Extractor, error) { return NewJSON(Spec{}, "") },
			`[{"a":1,"b":"x","c":true,"d":{"k":[1,2]}},{"a":2,"e":null,"b":"2026-01-01T00:00:00Z"}]`,
			"a:int64 b:string c:bool? d:json? e:json?\n1|x|true|{\"k\":[1,2]}|<missing>\n2|2026-01-01T00:00:00Z|<missing>|<missing>|<null>"},
		{"json infer kinds", func() (Extractor, error) { return NewJSON(Spec{}, "$") },
			`[{"f":1.5,"t":"2026-01-01T00:00:00Z","m":1,"big":1e400},{"f":2,"t":"2026-01-02T00:00:00+01:00","m":"x","big":1}]`,
			"f:float64 t:time m:json big:json\n1.5|2026-01-01T00:00:00Z|1|1e400\n2|2026-01-01T23:00:00Z|\"x\"|1"},
		{"json single object root", func() (Extractor, error) { return NewJSON(Spec{}, "$.meta") },
			`{"skip":[1,{"x":2}],"meta":{"n":3},"after":{"deep":[1]}}`,
			"n:int64\n3"},
		{"json root index and quoted key", func() (Extractor, error) { return NewJSON(Spec{}, `$["a b"][1]`) },
			`{"a b":[[{"x":0}],[{"x":1},{"x":2}]]}`,
			"x:int64\n1\n2"},
		{"json duplicate root key uses first", func() (Extractor, error) { return NewJSON(Spec{}, "r") },
			`{"r":[{"x":1}],"r":[{"x":2}]}`,
			"x:int64\n1"},
		{"json declared columns", func() (Extractor, error) {
			return NewJSON(cols(
				Column{Name: "id", Type: frame.String},
				Column{Name: "first", Path: "$.tags[0]"},
				Column{Name: "d", Path: "dur", Type: frame.Duration},
				Column{Name: "d2", Path: "ns", Type: frame.Duration},
				Column{Name: "raw", Path: "$", Type: frame.JSON},
				Column{Name: "bin", Type: frame.Bytes, Nullable: true},
				Column{Name: "ok", Type: frame.Bool},
			), "items")
		},
			`{"items":[{"id":7,"tags":["a"],"dur":"1s","ns":5,"bin":"aGk=","ok":false}]}`,
			"id:string first:string d:duration d2:duration raw:json bin:bytes? ok:bool\n7|a|1s|5ns|{\"id\":7,\"tags\":[\"a\"],\"dur\":\"1s\",\"ns\":5,\"bin\":\"aGk=\",\"ok\":false}|[104 105]|false"},
		{"json path misses are missing", func() (Extractor, error) {
			return NewJSON(cols(Column{Name: "x", Path: "a[3].b", Nullable: true}, Column{Name: "y", Path: "a.b", Nullable: true}), "")
		},
			`[{"a":[1]},{"a":"s"},{}]`,
			"x:json? y:json?\n<missing>|<missing>\n<missing>|<missing>\n<missing>|<missing>"},
		{"json scalars with $ column", func() (Extractor, error) { return NewJSON(cols(Column{Name: "v", Path: "$"}), "") },
			`[1, 2, 3]`, "v:int64\n1\n2\n3"},
		{"json empty array", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[]`, ""},
		{"ndjson", func() (Extractor, error) { return NewNDJSON(Spec{}) },
			"{\"a\":1}\n\n  \r\n{\"a\":2.5,\"b\":\"x\"}\r\n{\"b\":null}",
			"a:float64? b:string?\n1|<missing>\n2.5|x\n<missing>|<null>"},
		{"csv infer", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) },
			"s,i,f,b,t,z,e\nx,1,1.5,true,2026-01-01T00:00:00Z,007,\n\"y,\"\"q\"\"\",-2,,FALSE,2026-01-01T00:00:00Z,1,\n",
			"s:string i:int64 f:float64? b:bool t:time z:string e:string\nx|1|1.5|true|2026-01-01T00:00:00Z|007|\ny,\"q\"|-2|<null>|false|2026-01-01T00:00:00Z|1|"},
		{"csv header only", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a,b\n", "a:string b:string"},
		{"csv empty", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "", ""},
		{"csv no header, comment, semicolon", func() (Extractor, error) {
			return NewCSV(Spec{}, CSVOptions{Comma: ';', Comment: '#', NoHeader: true})
		}, "# c\n1;NaN\n2;Inf\n", "c1:int64 c2:string\n1|NaN\n2|Inf"},
		{"csv declared", func() (Extractor, error) {
			return NewCSV(cols(Column{Name: "x", Path: "b", Type: frame.Float64}, Column{Name: "gone", Nullable: true}), CSVOptions{})
		}, "a,b\n1,NaN\n", "x:float64 gone:string?\nNaN|<missing>"},
		{"tsv", func() (Extractor, error) { return NewTSV(Spec{}, CSVOptions{Comma: ','}) }, "a\tb\n1,2\t3\n", "a:string b:int64\n1,2|3"},
		{"regex", func() (Extractor, error) { return NewRegex(Spec{}, re) }, "info 1\n\nwarn\n", "lvl:string n:int64?\ninfo|1\nwarn|<missing>"},
		{"regex declared", func() (Extractor, error) {
			return NewRegex(cols(Column{Name: "N", Path: "n", Type: frame.String, Nullable: true}), re)
		}, "info 01\n", "N:string?\n01"},
		{"logfmt", func() (Extractor, error) { return NewLogfmt(Spec{}) },
			"a=1 b=\"x y\" flag\n\n   \nb=\"\\\"q\\\"\" a=2 url=http://h/?p=1\n",
			"a:int64 b:string flag:bool? url:string?\n1|x y|true|<missing>\n2|\"q\"|<missing>|http://h/?p=1"},
		{"logfmt empty value", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "a= b=1\na=2 b=\n", "a:int64? b:int64?\n<null>|1\n2|<null>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, err := tt.new()
			f := mustExtract(t, x, err, tt.payload)
			if got := dump(f); got != tt.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tt.want)
			}
			if f.Status() != frame.StatusComplete {
				t.Fatalf("status %s, reasons %v", f.Status(), f.Meta().Reasons)
			}
		})
	}
}

func TestFieldOrigin(t *testing.T) {
	x, err := NewJSON(Spec{Name: "n"}, "")
	f := mustExtract(t, x, err, `[{"a":1,"a b":2}]`)
	var got []string
	for _, d := range f.Schema() {
		got = append(got, d.Meta.Origin)
	}
	if strings.Join(got, ",") != `$.a,$["a b"]` || f.Name() != "n" {
		t.Fatalf("origins %v, name %q", got, f.Name())
	}
}

// checkErr checks code, that detail names want, and that no payload text
// leaks.
func checkErr(t *testing.T, err error, code, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	if got := faults.CodeOf(err); got != code {
		t.Fatalf("code %s, want %s (%v)", got, code, err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err, want)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "s3cr") {
		t.Fatalf("error leaks payload: %v", err)
	}
}

func TestStrictErrors(t *testing.T) {
	re := regexp.MustCompile(`^(?P<a>\w+)$`)
	intCol := cols(Column{Name: "n", Type: frame.Int64})
	tests := []struct {
		name    string
		new     func() (Extractor, error)
		payload string
		code    string
		want    string
	}{
		{"json bad value", func() (Extractor, error) { return NewJSON(intCol, "") }, `[{"n":1},{"n":"` + secret + `"}]`, CodeValueInvalid, "row 2, path n: value does not convert to int64"},
		{"json null in non-nullable", func() (Extractor, error) { return NewJSON(intCol, "") }, `[{"n":null}]`, CodeValueInvalid, "row 1, path n: no value"},
		{"json missing in non-nullable", func() (Extractor, error) { return NewJSON(intCol, "") }, `[{}]`, CodeValueInvalid, "row 1, path n: no value"},
		{"json syntax", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[{"a":1},{"a":` + secret + `}]`, CodeSyntax, "malformed JSON at byte"},
		{"json syntax in skipped part", func() (Extractor, error) { return NewJSON(Spec{}, "r") }, `{"x":[` + secret + `],"r":[]}`, CodeSyntax, "malformed JSON"},
		{"json truncated", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[{"a":1}`, CodeSyntax, "malformed JSON at byte 8"},
		{"json empty", func() (Extractor, error) { return NewJSON(Spec{}, "") }, ``, CodeSyntax, "unexpected end of JSON"},
		{"json trailing data", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[] []`, CodeSyntax, "data after the JSON document"},
		{"json trailing garbage", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[] ` + secret, CodeSyntax, "malformed JSON"},
		{"json root not found", func() (Extractor, error) { return NewJSON(Spec{}, "a.b") }, `{"a":{"c":1}}`, CodeValueInvalid, "path $.a.b: root path not found"},
		{"json root through scalar", func() (Extractor, error) { return NewJSON(Spec{}, "a[0]") }, `{"a":"` + secret + `"}`, CodeValueInvalid, "root path not found"},
		{"json not an object", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[{"a":1},2]`, CodeSyntax, "row 2: record is not an object"},
		{"json duplicate key", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[{"a":1,"a":2}]`, CodeSyntax, "row 1: duplicate key"},
		{"json empty key", func() (Extractor, error) { return NewJSON(Spec{}, "") }, `[{"":1}]`, CodeSyntax, "key 1 is empty"},
		{"ndjson syntax", func() (Extractor, error) { return NewNDJSON(Spec{}) }, "{\"a\":1}\n{" + secret + "\n", CodeSyntax, "row 2: malformed JSON"},
		{"ndjson trailing", func() (Extractor, error) { return NewNDJSON(Spec{}) }, "1 2\n", CodeSyntax, "row 1: data after the JSON value"},
		{"ndjson value", func() (Extractor, error) { return NewNDJSON(intCol) }, "{\"n\":1.5}\n", CodeValueInvalid, "row 1, path n"},
		{"csv ragged", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a,b\n1,2\n" + secret + "\n", CodeSyntax, "row 2: row has 1 fields, want 2"},
		{"csv quote", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a\n\"x\"" + secret + "\n", CodeSyntax, "row 1: malformed CSV at line 2"},
		{"csv empty header", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a,\n1,2\n", CodeSyntax, "header: column 2 is empty"},
		{"csv duplicate header", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a,b,a\n", CodeSyntax, "header: column 3 repeats"},
		{"csv invalid utf8 string", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{}) }, "a\n\xff" + secret + "\n", CodeValueInvalid, "row 1, path a: value does not convert to string"},
		{"csv bad int", func() (Extractor, error) {
			return NewCSV(cols(Column{Name: "x", Path: "a", Type: frame.Int64}), CSVOptions{})
		}, "a\n" + secret + "\n", CodeValueInvalid, "row 1, path a"},
		{"regex no match", func() (Extractor, error) { return NewRegex(Spec{}, re) }, "ok\n" + secret + " x\n", CodeSyntax, "row 2: line does not match"},
		{"logfmt bad key", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "=" + secret, CodeSyntax, "row 1: invalid key at byte 0"},
		{"logfmt quote in key", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "a\"b=1", CodeSyntax, "invalid key at byte 1"},
		{"logfmt unterminated", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "a=\"" + secret, CodeSyntax, "unterminated quoted value at byte 2"},
		{"logfmt bad escape", func() (Extractor, error) { return NewLogfmt(Spec{}) }, `a="\q` + secret + `"`, CodeSyntax, "invalid quoted value"},
		{"logfmt junk after quote", func() (Extractor, error) { return NewLogfmt(Spec{}) }, `a="x"` + secret, CodeSyntax, "invalid character at byte 5"},
		{"logfmt quote in value", func() (Extractor, error) { return NewLogfmt(Spec{}) }, `a=x"` + secret, CodeSyntax, "invalid character at byte 3"},
		{"logfmt duplicate", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "a=1 a=2", CodeSyntax, "row 1: duplicate key"},
		{"logfmt invalid utf8 key", func() (Extractor, error) { return NewLogfmt(Spec{}) }, "\xff=1", CodeSyntax, "not valid UTF-8"},
		{"json text invalid", func() (Extractor, error) {
			return NewLogfmt(cols(Column{Name: "j", Type: frame.JSON}))
		}, "j=" + secret, CodeValueInvalid, "row 1, path j: value does not convert to json"},
		{"frame refuses surrogate", func() (Extractor, error) {
			return NewLogfmt(cols(Column{Name: "j", Type: frame.JSON}))
		}, `j="\"\\ud800\""`, CodeValueInvalid, "row 1: row does not fit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, err := tt.new()
			if err != nil {
				t.Fatal(err)
			}
			_, err = x.Extract(context.Background(), strings.NewReader(tt.payload))
			checkErr(t, err, tt.code, tt.want)
		})
	}
}

func TestLenient(t *testing.T) {
	lenient := func(cs ...Column) Spec { return Spec{Mode: Lenient, Columns: cs} }
	tests := []struct {
		name    string
		new     func() (Extractor, error)
		payload string
		want    string
		reasons string
	}{
		{"json bad values and nulls", func() (Extractor, error) {
			return NewJSON(lenient(Column{Name: "n", Type: frame.Int64}, Column{Name: "s", Type: frame.String}), "")
		}, `[{"n":1,"s":"a"},{"n":"x","s":{}},{"s":"c"}]`,
			"n:int64? s:string?\n1|a\n<null>|<null>\n<missing>|c",
			"partial nullability_widened:2 nullability_widened:1 value_invalid:1 value_invalid:1"},
		{"json widening alone is partial", func() (Extractor, error) {
			return NewJSON(lenient(Column{Name: "n", Type: frame.Int64}), "")
		}, `[{"n":1},{"n":null}]`, "n:int64?\n1\n<null>", "partial nullability_widened:1"},
		{"json skipped records", func() (Extractor, error) { return NewJSON(Spec{Mode: Lenient}, "") },
			`[{"a":1},2,{"a":2,"a":3},{"":1},{"a":4}]`, "a:int64\n1\n4", "partial record_skipped:3"},
		{"ndjson skipped", func() (Extractor, error) { return NewNDJSON(Spec{Mode: Lenient}) },
			"{\"a\":1}\n{bad\n1 2\n{\"a\":2}\n", "a:int64\n1\n2", "partial record_skipped:2"},
		{"csv ragged", func() (Extractor, error) { return NewCSV(Spec{Mode: Lenient}, CSVOptions{}) },
			"a,b\n1,2\n3\n4,5,6\n7,8\n", "a:int64 b:int64\n1|2\n7|8", "partial record_skipped:2"},
		{"regex and logfmt", func() (Extractor, error) { return NewLogfmt(lenient(Column{Name: "a", Type: frame.Int64})) },
			"a=1\na=x\n=\na=1 a=2\n", "a:int64?\n1\n<null>", "partial nullability_widened:1 value_invalid:1 record_skipped:2"},
		{"frame refuses surrogate", func() (Extractor, error) { return NewLogfmt(lenient(Column{Name: "j", Type: frame.JSON})) },
			"j=1\nj=\"\\\"\\\\ud800\\\"\"\n", "j:json\n1", "partial record_skipped:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, err := tt.new()
			f := mustExtract(t, x, err, tt.payload)
			if got := dump(f); got != tt.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tt.want)
			}
			if got := reasons(f); !sameWords(got, tt.reasons) {
				t.Fatalf("reasons %q, want %q", got, tt.reasons)
			}
		})
	}
}

func reasons(f *frame.Frame) string {
	s := f.Status().String()
	for _, r := range f.Meta().Reasons {
		s += fmt.Sprintf(" %s:%d", r.Code, r.Count)
	}
	return s
}

// sameWords compares space-separated words in any order.
func sameWords(a, b string) bool {
	count := map[string]int{}
	for _, w := range strings.Fields(a) {
		count[w]++
	}
	for _, w := range strings.Fields(b) {
		count[w]--
	}
	for _, n := range count {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestLimits(t *testing.T) {
	re := regexp.MustCompile(`(?P<a>\w+)`)
	lim := func(l Limits) Spec { return Spec{Limits: l} }
	scalar := func(l Limits) Spec {
		return Spec{Limits: l, Columns: []Column{{Name: "v", Path: "$", Type: frame.JSON}}}
	}
	tests := []struct {
		name    string
		new     func() (Extractor, error)
		payload string
		rows    int
		reason  string
	}{
		{"json rows", func() (Extractor, error) { return NewJSON(lim(Limits{MaxRows: 2}), "") }, `[{"a":1},{"a":2},{"a":3}]`, 2, frame.ReasonRowCap},
		{"json rows exact", func() (Extractor, error) { return NewJSON(lim(Limits{MaxRows: 2}), "") }, `[{"a":1},{"a":2}]`, 2, ""},
		{"json single record", func() (Extractor, error) { return NewJSON(lim(Limits{MaxRows: 1}), "") }, `{"a":1}`, 1, ""},
		{"json bytes", func() (Extractor, error) { return NewJSON(lim(Limits{MaxBytes: 20}), "") }, `[{"a":1},{"a":2},{"a":3},{"a":4}]`, 2, frame.ReasonByteCap},
		{"json bytes exact", func() (Extractor, error) { return NewJSON(lim(Limits{MaxBytes: 9}), "") }, `[{"a":1}]`, 1, ""},
		{"json bytes in tail", func() (Extractor, error) { return NewJSON(lim(Limits{MaxBytes: 16}), "r") }, `{"r":[{"a":1}],"x":[1,2,3,4]}`, 1, frame.ReasonByteCap},
		{"json depth", func() (Extractor, error) { return NewJSON(lim(Limits{MaxDepth: 3}), "") }, `[{"a":1},{"a":[[1]]},{"a":3}]`, 1, ReasonDepthCap},
		{"json depth ok", func() (Extractor, error) { return NewJSON(lim(Limits{MaxDepth: 3}), "") }, `[{"a":[1]}]`, 1, ""},
		{"json depth on path", func() (Extractor, error) { return NewJSON(lim(Limits{MaxDepth: 1}), "a.b") }, `{"a":{"b":1}}`, 0, ReasonDepthCap},
		{"json depth of root array", func() (Extractor, error) { return NewJSON(scalar(Limits{MaxDepth: 1}), "a") }, `{"a":1}`, 1, ""},
		{"json depth in array root", func() (Extractor, error) { return NewJSON(scalar(Limits{MaxDepth: 1}), "a") }, `{"a":[1]}`, 0, ReasonDepthCap},
		{"json depth in skipped", func() (Extractor, error) { return NewJSON(lim(Limits{MaxDepth: 2}), "r") }, `{"x":[[1]],"r":[]}`, 0, ReasonDepthCap},
		{"json columns", func() (Extractor, error) { return NewJSON(lim(Limits{MaxColumns: 1}), "") }, `[{"a":1,"b":2},{"c":3}]`, 2, ReasonColumnCap},
		{"json frame bytes", func() (Extractor, error) { return NewJSON(lim(Limits{MaxFrameBytes: 90}), "") }, `[{"a":1},{"a":2},{"a":3}]`, 2, frame.ReasonByteCap},
		{"ndjson rows", func() (Extractor, error) { return NewNDJSON(scalar(Limits{MaxRows: 1})) }, "1\n2\n", 1, frame.ReasonRowCap},
		{"ndjson line", func() (Extractor, error) { return NewNDJSON(lim(Limits{MaxLineBytes: 7})) }, "{\"a\":1}\r\n{\"a\":22}\n", 1, ReasonLineCap},
		{"ndjson line long chunk", func() (Extractor, error) { return NewNDJSON(scalar(Limits{MaxLineBytes: 70000})) }, "1\n" + strings.Repeat(" ", 80000) + "2\n", 1, ReasonLineCap},
		{"ndjson bytes", func() (Extractor, error) { return NewNDJSON(scalar(Limits{MaxBytes: 4})) }, "1\n2\n3\n", 2, frame.ReasonByteCap},
		{"ndjson depth", func() (Extractor, error) { return NewNDJSON(scalar(Limits{MaxDepth: 1})) }, "[1]\n[[1]]\n", 1, ReasonDepthCap},
		{"csv rows", func() (Extractor, error) { return NewCSV(lim(Limits{MaxRows: 1}), CSVOptions{}) }, "a\n1\n2\n", 1, frame.ReasonRowCap},
		{"csv bytes", func() (Extractor, error) { return NewCSV(lim(Limits{MaxBytes: 7}), CSVOptions{}) }, "a\n1\n2\n333\n", 2, frame.ReasonByteCap},
		{"csv line", func() (Extractor, error) { return NewCSV(lim(Limits{MaxLineBytes: 3}), CSVOptions{}) }, "a\n1\n2222\n", 1, ReasonLineCap},
		{"csv columns", func() (Extractor, error) { return NewTSV(lim(Limits{MaxColumns: 2}), CSVOptions{}) }, "a\tb\tc\n1\t2\t3\n", 1, ReasonColumnCap},
		{"regex rows", func() (Extractor, error) { return NewRegex(lim(Limits{MaxRows: 1}), re) }, "a\nb\n", 1, frame.ReasonRowCap},
		{"regex line", func() (Extractor, error) { return NewRegex(lim(Limits{MaxLineBytes: 2}), re) }, "a\nbbb\n", 1, ReasonLineCap},
		{"logfmt bytes", func() (Extractor, error) { return NewLogfmt(lim(Limits{MaxBytes: 6})) }, "a=1\na=2\n", 1, frame.ReasonByteCap},
		{"logfmt columns", func() (Extractor, error) { return NewLogfmt(lim(Limits{MaxColumns: 1})) }, "a=1 b=2\n", 1, ReasonColumnCap},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, err := tt.new()
			f := mustExtract(t, x, err, tt.payload)
			if f.Len() != tt.rows {
				t.Fatalf("rows %d, want %d (%s)", f.Len(), tt.rows, reasons(f))
			}
			if tt.reason == "" {
				if f.Status() != frame.StatusComplete {
					t.Fatalf("status %s", reasons(f))
				}
				return
			}
			m := f.Meta()
			if f.Status() != frame.StatusTruncated || len(m.Reasons) == 0 || m.Reasons[0].Code != tt.reason {
				t.Fatalf("got %s, want truncated %s", reasons(f), tt.reason)
			}
		})
	}
}

func TestSpecInvalid(t *testing.T) {
	tests := []struct {
		name string
		new  func() (Extractor, error)
	}{
		{"mode", func() (Extractor, error) { return NewNDJSON(Spec{Mode: 9}) }},
		{"negative limit", func() (Extractor, error) { return NewNDJSON(Spec{Limits: Limits{MaxRows: -1}}) }},
		{"frame name", func() (Extractor, error) { return NewNDJSON(Spec{Name: "\xff"}) }},
		{"too many columns", func() (Extractor, error) {
			return NewNDJSON(Spec{Columns: []Column{{Name: "a"}, {Name: "b"}}, Limits: Limits{MaxColumns: 1}})
		}},
		{"empty name", func() (Extractor, error) { return NewNDJSON(cols(Column{})) }},
		{"duplicate name", func() (Extractor, error) { return NewNDJSON(cols(Column{Name: "a"}, Column{Name: "a"})) }},
		{"bad type", func() (Extractor, error) { return NewNDJSON(cols(Column{Name: "a", Type: 99})) }},
		{"bad path utf8", func() (Extractor, error) { return NewLogfmt(cols(Column{Name: "a", Path: "\xff"})) }},
		{"bad path", func() (Extractor, error) { return NewNDJSON(cols(Column{Name: "a", Path: "a..b"})) }},
		{"bad root", func() (Extractor, error) { return NewJSON(Spec{}, "$[") }},
		{"json bad spec", func() (Extractor, error) { return NewJSON(Spec{Mode: 9}, "") }},
		{"csv comma", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{Comma: '"'}) }},
		{"csv comment equals comma", func() (Extractor, error) { return NewCSV(Spec{}, CSVOptions{Comment: ','}) }},
		{"csv bad spec", func() (Extractor, error) { return NewCSV(Spec{Mode: 9}, CSVOptions{}) }},
		{"regex nil", func() (Extractor, error) { return NewRegex(Spec{}, nil) }},
		{"regex no groups", func() (Extractor, error) { return NewRegex(Spec{}, regexp.MustCompile(`(a)`)) }},
		{"regex duplicate groups", func() (Extractor, error) { return NewRegex(Spec{}, regexp.MustCompile(`(?P<a>x)(?P<a>y)`)) }},
		{"regex unknown group", func() (Extractor, error) { return NewRegex(cols(Column{Name: "b"}), regexp.MustCompile(`(?P<a>x)`)) }},
		{"regex bad spec", func() (Extractor, error) { return NewRegex(Spec{Mode: 9}, regexp.MustCompile(`(?P<a>x)`)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.new()
			if faults.CodeOf(err) != CodeSpecInvalid || faults.CategoryOf(err) != faults.Invalid {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestParsePath(t *testing.T) {
	tests := []struct {
		in, want string // want "" means invalid
	}{
		{"", "$"},
		{"$", "$"},
		{"a", "$.a"},
		{"a.b-c_1.é", "$.a.b-c_1.é"},
		{"$.a[0][12].b", "$.a[0][12].b"},
		{`$["a b"]["x\"y"][3]`, `$["a b"]["x\"y"][3]`},
		{`["a"]`, "$.a"},
		{`[0]`, "$[0]"},
		{`$[""]`, `$[""]`},
		{".a", ""},
		{"$a", ""},
		{"a..b", ""},
		{"a.", ""},
		{"a[01]", ""},
		{"a[-1]", ""},
		{"a[x]", ""},
		{"a[]", ""},
		{"a[1", ""},
		{"a[99999999999999999999]", ""},
		{`a["x]`, ""},
		{`a["x"`, ""},
		{`a["\q"]`, ""},
		{`a["x"`, ""},
		{"a b", ""},
		{"a*", ""},
		{"\xff", ""},
		{strings.Repeat("a", maxPathLen+1), ""},
	}
	for _, tt := range tests {
		segs, err := parsePath(tt.in)
		if tt.want == "" {
			if err == nil {
				t.Errorf("parsePath(%q) = %v, want error", tt.in, segs)
			} else if len(tt.in) > 3 && strings.Contains(err.Error(), tt.in) {
				t.Errorf("error quotes the path: %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("parsePath(%q): %v", tt.in, err)
			continue
		}
		if got := formatPath(segs); got != tt.want {
			t.Errorf("parsePath(%q) formats as %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestConvert(t *testing.T) {
	text := func(s string) value { return value{kind: vText, s: s} }
	tests := []struct {
		kind frame.Kind
		v    value
		ok   bool
		want any
	}{
		{frame.Bool, text("t"), true, true},
		{frame.Bool, value{kind: vBool, s: "false"}, true, false},
		{frame.Bool, value{kind: vNumber, s: "1"}, false, nil},
		{frame.Int64, text("-3"), true, int64(-3)},
		{frame.Int64, value{kind: vNumber, s: "1e3"}, false, nil},
		{frame.Int64, value{kind: vString, s: "1"}, false, nil},
		{frame.Float64, value{kind: vNumber, s: "1e3"}, true, 1000.0},
		{frame.Float64, text("1e999"), false, nil},
		{frame.Float64, value{kind: vBool, s: "true"}, false, nil},
		{frame.String, value{kind: vNumber, s: "1.50"}, true, "1.50"},
		{frame.String, value{kind: vBool, s: "true"}, true, "true"},
		{frame.String, text(""), true, ""},
		{frame.String, value{kind: vComposite, c: []any{}}, false, nil},
		{frame.Time, text("2026-01-01"), false, nil},
		{frame.Time, value{kind: vNumber, s: "1"}, false, nil},
		{frame.Duration, text("1.5h"), true, 90 * time.Minute},
		{frame.Duration, text("x"), false, nil},
		{frame.Duration, value{kind: vNumber, s: "1.5"}, false, nil},
		{frame.Duration, value{kind: vBool, s: "true"}, false, nil},
		{frame.Bytes, text("!!"), false, nil},
		{frame.Bytes, value{kind: vNumber, s: "1"}, false, nil},
		{frame.JSON, text(`{"a":1}`), true, json.RawMessage(`{"a":1}`)},
		{frame.JSON, value{kind: vNull}, true, nil},
		{frame.JSON, value{kind: vString, s: "<"}, true, json.RawMessage(`"\u003c"`)},
		{frame.JSON, value{kind: vComposite, c: "bad"}, true, json.RawMessage(`null`)},
		{frame.Int64, text(""), true, nil},
		{frame.Int64, value{}, true, frame.Missing},
		{frame.KindInvalid, text("x"), false, nil},
	}
	for _, tt := range tests {
		got, ok := convert(tt.kind, tt.v)
		if ok != tt.ok {
			t.Errorf("convert(%s, %+v) ok = %v", tt.kind, tt.v, ok)
			continue
		}
		if ok && fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("convert(%s, %+v) = %v, want %v", tt.kind, tt.v, got, tt.want)
		}
	}
}

func TestInferText(t *testing.T) {
	tests := []struct {
		vals []string
		want string
	}{
		{[]string{"true", "False"}, "bool"},
		{[]string{"1", "t"}, "string"},
		{[]string{"1", "-2", "+3"}, "int64"},
		{[]string{"1", "0", "-0"}, "int64"},
		{[]string{"1", "007"}, "string"},
		{[]string{"1", "2.5", "-1e3"}, "float64"},
		{[]string{"1", "NaN"}, "string"},
		{[]string{"0x1p3"}, "string"},
		{[]string{".", "-"}, "string"},
		{[]string{"1e999"}, "string"},
		{[]string{"00.5"}, "string"},
		{[]string{"2026-01-01T00:00:00Z", ""}, "time?"},
		{[]string{"", ""}, "string"},
		{[]string{"x", ""}, "string"},
	}
	for _, tt := range tests {
		x, _ := NewLogfmt(Spec{})
		r := x.(*extractor).newRun(context.Background())
		for _, v := range tt.vals {
			r.recs = append(r.recs, record{vals: []value{{kind: vText, s: v}}})
		}
		if got := r.infer(0).String(); got != tt.want {
			t.Errorf("infer(%q) = %s, want %s", tt.vals, got, tt.want)
		}
	}
}

func TestParseLogfmt(t *testing.T) {
	tests := []struct {
		in   string
		want string // k=v pairs joined by "," or "!" + error
	}{
		{"", ""},
		{"a=1", "a=1"},
		{"\ta=1  b=x\t c", "a=1,b=x,c=true"},
		{`a="" b="x\ty"`, "a=,b=x\ty"},
		{"a=b=c", "a=b=c"},
		{"é=ü", "é=ü"},
		{`a="\\"`, `a=\`},
		{"a\x01=1", "!invalid key at byte 1"},
		{"a=x\x01", "!invalid character at byte 3"},
		{`a="x\"`, "!unterminated quoted value at byte 2"},
	}
	for _, tt := range tests {
		ms, msg := parseLogfmt(tt.in)
		got := "!" + msg
		if msg == "" {
			var parts []string
			for _, m := range ms {
				parts = append(parts, m.key+"="+m.v.s)
			}
			got = strings.Join(parts, ",")
		}
		if got != tt.want {
			t.Errorf("parseLogfmt(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// errReader returns its error after n bytes of data.
type errReader struct {
	data string
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func allExtractors(t *testing.T) map[string]Extractor {
	t.Helper()
	x := map[string]Extractor{}
	add := func(name string, e Extractor, err error) {
		if err != nil {
			t.Fatal(err)
		}
		x[name] = e
	}
	e, err := NewJSON(Spec{}, "")
	add("json", e, err)
	e, err = NewNDJSON(Spec{})
	add("ndjson", e, err)
	e, err = NewCSV(Spec{}, CSVOptions{})
	add("csv", e, err)
	e, err = NewRegex(Spec{}, regexp.MustCompile(`(?P<a>.*)`))
	add("regex", e, err)
	e, err = NewLogfmt(Spec{})
	add("logfmt", e, err)
	return x
}

func TestReadError(t *testing.T) {
	boom := errors.New("connection reset")
	for name, x := range allExtractors(t) {
		t.Run(name, func(t *testing.T) {
			_, err := x.Extract(context.Background(), &errReader{data: "[", err: boom})
			if faults.CodeOf(err) != CodeReadFailed || !errors.Is(err, boom) || !faults.IsRetryable(err) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// cancelReader cancels its context on the first read and then serves data.
type cancelReader struct {
	cancel context.CancelFunc
	r      io.Reader
}

func (c *cancelReader) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

func TestContext(t *testing.T) {
	for name, x := range allExtractors(t) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := x.Extract(ctx, strings.NewReader("a")); !errors.Is(err, context.Canceled) {
				t.Fatalf("before: %v", err)
			}
			ctx, cancel = context.WithCancel(context.Background())
			payload := strings.Repeat("a=1\n", 10000)
			if name == "json" {
				payload = "[" + strings.Repeat(`{"a":1},`, 10000) + "1]"
			}
			_, err := x.Extract(ctx, &cancelReader{cancel: cancel, r: strings.NewReader(payload)})
			if !errors.Is(err, context.Canceled) || faults.CodeOf(err) != faults.CodeCanceled {
				t.Fatalf("during: %v", err)
			}
		})
	}
}

// TestBuildChecksContext covers cancellation after the read, while rows are
// converted.
func TestBuildChecksContext(t *testing.T) {
	x, _ := NewNDJSON(Spec{})
	ctx, cancel := context.WithCancel(context.Background())
	r := x.(*extractor).newRun(ctx)
	r.index["a"], r.cols = 0, []column{{name: "a", path: "a"}}
	r.recs = []record{{row: 1}}
	cancel()
	if _, err := r.build(); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	x, err := NewJSON(Spec{}, "")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			f, err := x.Extract(context.Background(), strings.NewReader(fmt.Sprintf(`[{"k%d":%d}]`, i, i)))
			if err != nil || f.Len() != 1 || len(f.Fields()) != 1 {
				t.Errorf("got %v, %v", f, err)
			}
		})
	}
	wg.Wait()
}

func TestWideObject(t *testing.T) {
	var keys []string
	for i := range 20 {
		keys = append(keys, fmt.Sprintf(`"k%d":%d`, i, i))
	}
	obj := "{" + strings.Join(keys, ",") + "}"
	x, err := NewJSON(cols(Column{Name: "v", Path: "k17"}), "")
	if got := dump(mustExtract(t, x, err, "["+obj+"]")); got != "v:int64\n17" {
		t.Fatalf("got %s", got)
	}
	_, err = x.Extract(context.Background(), strings.NewReader(`[{`+strings.Join(keys, ",")+`,"k3":1}]`))
	checkErr(t, err, CodeSyntax, "row 1: duplicate key")
}

// TestReuseInfersAgain checks that inferring a declared column's type in
// one call does not change the extractor.
func TestReuseInfersAgain(t *testing.T) {
	x, err := NewNDJSON(cols(Column{Name: "v"}))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			payload, want := "{\"v\":1}\n", "v:int64\n1"
			if i%2 == 1 {
				payload, want = "{\"v\":\"x\"}\n", "v:string\nx"
			}
			f, err := x.Extract(context.Background(), strings.NewReader(payload))
			if err != nil || dump(f) != want {
				t.Errorf("got %v, %v", f, err)
			}
		})
	}
	wg.Wait()
}

func TestCodes(t *testing.T) {
	for _, c := range Codes() {
		if err := faults.ValidateCode(c); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []string{CodeSpecInvalid, CodeSyntax, CodeValueInvalid, CodeReadFailed} {
		if publicMessage(c) == "" || category(c) == "" {
			t.Errorf("code %s has no message or category", c)
		}
	}
}

func TestDefaults(t *testing.T) {
	l := Limits{}.withDefaults()
	if l != (Limits{DefaultMaxBytes, DefaultMaxFrameBytes, DefaultMaxRows, DefaultMaxColumns, DefaultMaxDepth, DefaultMaxLineBytes}) {
		t.Fatalf("defaults %+v", l)
	}
}
