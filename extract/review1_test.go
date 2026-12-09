package extract

import (
	"context"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/frame"
)

// Regression tests for the first review of the module.

func TestMaxBytesMaxInt64(t *testing.T) {
	spec := Spec{Limits: Limits{MaxBytes: math.MaxInt64}}
	x, err := NewLogfmt(spec)
	if got := dump(mustExtract(t, x, err, "a=1\n")); got != "a:int64\n1" {
		t.Fatalf("got %s", got)
	}
}

// TestFrameBytesWhileReading checks that MaxFrameBytes bounds the records
// held while reading, not only the frame built from them.
func TestFrameBytesWhileReading(t *testing.T) {
	var cs []Column
	for i := range 1000 {
		cs = append(cs, Column{Name: "c" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), Type: frame.Int64, Nullable: true})
	}
	spec := Spec{Columns: cs, Limits: Limits{MaxFrameBytes: 100_000}}
	x, err := NewNDJSON(spec)
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("{}\n", 1000)
	r := x.(*extractor).newRun(context.Background())
	if err := r.readNDJSON(strings.NewReader(payload)); err != errFrameLimit {
		t.Fatalf("read returned %v", err)
	}
	if len(r.recs) > 3 {
		t.Fatalf("held %d records of 1000 cells within a 100000-byte budget", len(r.recs))
	}
	f := mustExtract(t, x, nil, payload)
	if f.Status() != frame.StatusTruncated || f.Meta().Reasons[0].Code != frame.ReasonByteCap || f.Size() > 100_000 {
		t.Fatalf("got %d rows, %d bytes, %s", f.Len(), f.Size(), reasons(f))
	}
}

// TestColumnCapWithoutRecords checks that columns dropped from a header or
// pattern are reported when no record follows.
func TestColumnCapWithoutRecords(t *testing.T) {
	csvX, err1 := NewCSV(Spec{Limits: Limits{MaxColumns: 1}}, CSVOptions{})
	reX, err2 := NewRegex(Spec{Limits: Limits{MaxColumns: 2}}, regexp.MustCompile(`(?P<a>x)(?P<b>y)(?P<c>z)`))
	for name, tc := range map[string]struct {
		x       Extractor
		err     error
		payload string
		want    string
	}{
		"csv header only": {csvX, err1, "a,b\n", "a:string"},
		"regex empty":     {reX, err2, "", "a:string b:string"},
	} {
		t.Run(name, func(t *testing.T) {
			f := mustExtract(t, tc.x, tc.err, tc.payload)
			if got := dump(f); got != tc.want {
				t.Fatalf("got %s", got)
			}
			if got := reasons(f); got != "truncated column_cap:1" {
				t.Fatalf("reasons %s", got)
			}
		})
	}
}

// TestDeclaredValuesCheckedPerRecord checks that a bad declared value is
// reported at its row, before a later malformed record.
func TestDeclaredValuesCheckedPerRecord(t *testing.T) {
	payload := "{\"n\":1}\n{\"n\":\"" + secret + "\"}\n{bad\n"
	x, _ := NewNDJSON(cols(Column{Name: "n", Type: frame.Int64}))
	_, err := x.Extract(context.Background(), strings.NewReader(payload))
	checkErr(t, err, CodeValueInvalid, "row 2, path n: value does not convert to int64")

	x, _ = NewNDJSON(cols(Column{Name: "n", Type: frame.Int64}))
	_, err = x.Extract(context.Background(), strings.NewReader("{}\n{bad\n"))
	checkErr(t, err, CodeValueInvalid, "row 1, path n: no value")

	x, _ = NewCSV(Spec{}, CSVOptions{})
	_, err = x.Extract(context.Background(), strings.NewReader("a\n\xff\n\"x\"y\n"))
	checkErr(t, err, CodeValueInvalid, "row 1, path a: value does not convert to string")

	x, _ = NewNDJSON(Spec{Mode: Lenient, Columns: []Column{{Name: "n", Type: frame.Int64}}})
	f := mustExtract(t, x, nil, payload)
	if got := dump(f); got != "n:int64?\n1\n<null>" {
		t.Fatalf("got %s", got)
	}
	if got := reasons(f); !sameWords(got, "partial value_invalid:1 record_skipped:1 nullability_widened:1") {
		t.Fatalf("reasons %s", got)
	}

	x, _ = NewCSV(Spec{Mode: Lenient}, CSVOptions{})
	f = mustExtract(t, x, nil, "a\nok\n\xff\n")
	if got := dump(f); got != "a:string?\nok\n<null>" || !sameWords(reasons(f), "partial value_invalid:1") {
		t.Fatalf("got %s, %s", got, reasons(f))
	}
}

// TestRowCapBeforeParseError checks that a full frame is returned as
// truncated when the next row is malformed.
func TestRowCapBeforeParseError(t *testing.T) {
	x, err := NewCSV(Spec{Limits: Limits{MaxRows: 1}}, CSVOptions{})
	f := mustExtract(t, x, err, "a\n1\n\"unterminated\n")
	if got := dump(f); got != "a:int64\n1" || reasons(f) != "truncated row_cap:0" {
		t.Fatalf("got %s, %s", got, reasons(f))
	}
}

// TestFrameBytesLeavesNoColumn checks that an inferred record over the
// frame byte budget adds no column.
func TestFrameBytesLeavesNoColumn(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 50}})
	f := mustExtract(t, x, err, "{\"a\":1}\n{\"a\":2,\"b\":3}\n")
	if got := dump(f); got != "a:int64\n1" || reasons(f) != "truncated byte_cap:0" {
		t.Fatalf("got %s, %s", got, reasons(f))
	}
}
