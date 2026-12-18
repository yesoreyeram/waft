package extract

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// Regression tests for the third review of the payload-to-frame path (PR #72).

// Records that leave trailing columns absent still hold a cell for each one.
func TestMissingCellsCharged(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 50}})
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"a":1}` + "\n" + strings.Repeat("{}\n", 10) + "{bad\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("a malformed line after the byte cap was reported: %v", err)
	}
	if f.Len() >= 11 {
		t.Fatalf("rows = %d, want the byte cap to stop the frame", f.Len())
	}
}

// A JSON column charges a string by its JSON encoding, not its text: the
// first record's value is refused by the byte cap, so the bad line after it is
// never read, and the frame is empty and truncated.
func TestDeclaredJSONChargedEncoded(t *testing.T) {
	x, err := NewNDJSON(Spec{Columns: []Column{{Name: "j", Type: frame.JSON}}, Limits: Limits{MaxFrameBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"j":"` + strings.Repeat("<", 30) + `"}` + "\n" + `{bad` + "\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("err = %v, want a truncated frame (encoded size not charged?)", err)
	}
	if f.Len() != 0 || f.Status() != frame.StatusTruncated {
		t.Fatalf("rows = %d, status = %v; want 0 rows, truncated", f.Len(), f.Status())
	}
}

// Whitespace that JSON does not allow is not trimmed away around null.
func TestJSONNullTrimsOnlyJSONWhitespace(t *testing.T) {
	x, err := NewLogfmt(Spec{Columns: []Column{{Name: "j", Type: frame.JSON, Nullable: true}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("j=\"\\vnull\"\n"))
	if faults.CodeOf(err) != CodeValueInvalid {
		t.Fatalf("vertical-tab-wrapped null accepted: err %v", err)
	}
}

// A lenient record that is skipped leaves no invalid-value count behind.
func TestSkippedRecordLeavesNoInvalidCount(t *testing.T) {
	spec := Spec{Columns: []Column{{Name: "i", Type: frame.Int64, Nullable: true}, {Name: "j", Type: frame.JSON, Nullable: true}}, Mode: Lenient}
	x, err := NewCSV(spec, CSVOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The second field is the JSON text "\ud800", a lone surrogate the frame refuses.
	f, err := x.Extract(context.Background(), strings.NewReader("i,j\nx,\"\"\"\\ud800\"\"\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 0 {
		t.Fatalf("rows = %d, want the record skipped", f.Len())
	}
	for _, r := range f.Meta().Reasons {
		if r.Code == ReasonValueInvalid {
			t.Fatalf("a value of the skipped record was counted as stored null: %+v", r)
		}
	}
}

// The extractor is not affected by the caller changing the pattern afterwards.
func TestRegexPatternCopied(t *testing.T) {
	re := regexp.MustCompile(`(?P<v>a|aa)`)
	x, err := NewRegex(Spec{Columns: []Column{{Name: "v", Type: frame.String}}}, re)
	if err != nil {
		t.Fatal(err)
	}
	re.Longest() // after construction: must not change the extractor
	f, err := x.Extract(context.Background(), strings.NewReader("aa\n"))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := frame.At[string](mustField(t, f, "v"), 0)
	if v != "a" {
		t.Fatalf("captured %q, want the leftmost-first match %q", v, "a")
	}
}

func mustField(t *testing.T, f *frame.Frame, name string) *frame.Field {
	t.Helper()
	fd, ok := f.Field(name)
	if !ok {
		t.Fatalf("no field %q", name)
	}
	return fd
}

// Text JSON is charged for its canonical form: whitespace dropped, and <
// written as a six-byte escape. {"a":"\u003c"} is 14 bytes.
func TestCanonicalJSONLen(t *testing.T) {
	const want = 14
	if got := canonicalJSONLen(`{ "a" : "<" }`); got != want {
		t.Fatalf("canonical length %d, want %d", got, want)
	}
}

// Padding in text JSON is charged: the original text is retained too.
func TestPaddedTextJSONCharged(t *testing.T) {
	x, err := NewCSV(Spec{Columns: []Column{{Name: "j", Type: frame.JSON}}, Limits: Limits{MaxFrameBytes: 100}}, CSVOptions{})
	if err != nil {
		t.Fatal(err)
	}
	payload := "j\n\"{" + strings.Repeat(" ", 4096) + "\"\"a\"\":1}\"\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 0 {
		t.Fatalf("rows = %d, want the padded record refused by the byte budget", f.Len())
	}
}

// A string in an inferred column is charged its JSON encoding, since the
// column may later become JSON and then retain that form.
func TestInferredStringChargedEncoded(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 200}})
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"v":{}}` + "\n" + `{"v":"` + strings.Repeat("<", 30) + `"}` + "\n" + "{bad\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("malformed line after the byte cap was reported: %v", err)
	}
	if f.Len() > 1 {
		t.Fatalf("rows = %d, want the string row refused by the byte budget", f.Len())
	}
}

// Decoded objects are charged for their memory, not only their encoding.
func TestDecodedCompositesCharged(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 10000}})
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"v":[` + strings.TrimSuffix(strings.Repeat("{},", 1000), ",") + `]}`
	payload := rec + "\n" + rec + "\n" + rec + "\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 0 {
		t.Fatalf("rows = %d, want the composites refused by the byte budget", f.Len())
	}
}

// The CSV line limit counts the same content with LF and with CRLF endings.
func TestCSVLineLimitCRLFSameAsLF(t *testing.T) {
	x, err := NewCSV(Spec{Limits: Limits{MaxLineBytes: 10}}, CSVOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"a\n1234567890\n", "a\r\n1234567890\r\n"} {
		f, err := x.Extract(context.Background(), strings.NewReader(in))
		if err != nil || f.Len() != 1 {
			t.Fatalf("%q: err %v rows %d, want the 10-byte line kept", in, err, f.Len())
		}
	}
}

// An NDJSON string with a lone surrogate escape is malformed, not silently
// replaced.
func TestNDJSONLoneSurrogateRejected(t *testing.T) {
	x, err := NewNDJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader(`{"a":"\ud800"}`+"\n"))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// NDJSON input that is not valid UTF-8 is malformed, not silently replaced.
func TestNDJSONInvalidUTF8Rejected(t *testing.T) {
	x, err := NewNDJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("{\"a\":\"\xff\"}\n"))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// A line of Unicode whitespace is not JSON: it is refused, not skipped as blank.
func TestNDJSONUnicodeSpaceLineRejected(t *testing.T) {
	x, err := NewNDJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("{\"a\":1}\n \n{\"a\":2}\n"))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// Strict JSON documents reach the decoder unchanged: invalid UTF-8 and unpaired
// surrogate escapes are refused, not replaced with U+FFFD.
func TestJSONRawTextRefused(t *testing.T) {
	bad := map[string]string{
		"lone high surrogate": `[{"a":"\ud800"}]`,
		"lone low surrogate":  `[{"a":"\udc00"}]`,
		"high then text":      `[{"a":"\ud800x"}]`,
		"high then high":      `[{"a":"\ud800\ud800"}]`,
		"raw 0xff":            "[{\"a\":\"\xff\"}]",
		"raw overlong":        "[{\"a\":\"\xc0\xaf\"}]",
		"raw surrogate bytes": "[{\"a\":\"\xed\xa0\x80\"}]",
		"bad hex escape":      `[{"a":"\u00zz"}]`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			x, err := NewJSON(Spec{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = x.Extract(context.Background(), strings.NewReader(doc))
			if faults.CodeOf(err) != CodeSyntax {
				t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
			}
		})
	}
}

// Valid text, including a surrogate pair and multi-byte UTF-8, is accepted.
func TestJSONRawTextAccepted(t *testing.T) {
	for _, doc := range []string{
		`[{"a":"\ud83d\ude00"}]`,
		"[{\"a\":\"\\ud83d\\ude00\"}]",
		`[{"a":"\\ud800"}]`,
	} {
		x, err := NewJSON(Spec{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.Extract(context.Background(), strings.NewReader(doc)); err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
	}
}

// The checker keeps its state across reads: one byte at a time must not change
// the outcome.
func TestJSONRawTextAcrossReads(t *testing.T) {
	x, err := NewJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Extract(context.Background(), iotest.OneByteReader(strings.NewReader(`[{"a":"\ud83d\ude00é"}]`))); err != nil {
		t.Fatalf("valid text: %v", err)
	}
	_, err = x.Extract(context.Background(), iotest.OneByteReader(strings.NewReader("[{\"a\":\"\xff\"}]")))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// A record whose nested values exceed MaxFrameBytes stops while decoding with
// byte_cap, rather than being fully decoded first.
func TestJSONRecordBudgetWhileDecoding(t *testing.T) {
	x, err := NewJSON(Spec{Limits: Limits{MaxFrameBytes: 1024}})
	payload := `[{"a":[` + strings.Repeat("{},", 5000) + `{}]}]`
	f := mustExtract(t, x, err, payload)
	if f.Len() != 0 {
		t.Fatalf("rows %d, want 0 (%s)", f.Len(), reasons(f))
	}
	if !strings.Contains(reasons(f), frame.ReasonByteCap) {
		t.Fatalf("want %s, got %s", frame.ReasonByteCap, reasons(f))
	}
}

// Non-ASCII text between a high surrogate and its low pair is refused.
func TestJSONSurrogateGapRefused(t *testing.T) {
	x, err := NewJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader(`[{"a":"\ud800é\udc00"}]`))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// Lenient JSON refuses invalid UTF-8 instead of replacing it.
func TestJSONLenientInvalidUTF8Refused(t *testing.T) {
	x, err := NewJSON(Spec{Mode: Lenient})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("[{\"a\":\"\xff\"}]"))
	if faults.CodeOf(err) != CodeSyntax {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeSyntax, err)
	}
}

// A long string inside a record counts toward the record budget while decoding.
func TestJSONStringCountsWhileDecoding(t *testing.T) {
	x, err := NewJSON(Spec{Limits: Limits{MaxFrameBytes: 1024}})
	payload := `[{"a":"` + strings.Repeat("x", 4096) + `"}]`
	f := mustExtract(t, x, err, payload)
	if f.Len() != 0 || !strings.Contains(reasons(f), frame.ReasonByteCap) {
		t.Fatalf("rows %d, want byte_cap with 0 rows (%s)", f.Len(), reasons(f))
	}
}

// An NDJSON record whose nested values exceed MaxFrameBytes stops while
// decoding with byte_cap.
func TestNDJSONRecordBudgetWhileDecoding(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 1024}})
	payload := `{"a":[` + strings.Repeat("{},", 5000) + `{}]}` + "\n"
	f := mustExtract(t, x, err, payload)
	if f.Len() != 0 || !strings.Contains(reasons(f), frame.ReasonByteCap) {
		t.Fatalf("rows %d, want byte_cap with 0 rows (%s)", f.Len(), reasons(f))
	}
}

// A syntax error before the first record is reported at row 1, not row 0.
func TestPreRecordSyntaxErrorReportsRowOne(t *testing.T) {
	x, err := NewJSON(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("}"))
	if err == nil {
		t.Fatal("want a syntax error")
	}
	if !strings.Contains(err.Error(), "row 1") {
		t.Fatalf("error = %v, want row 1", err)
	}
}

// Dropped column names are charged to the frame budget: distinct long names
// past MaxColumns stop the frame with a byte cap.
func TestDroppedKeysChargedToFrameBudget(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxColumns: 1, MaxFrameBytes: 100000}})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"a":1}` + "\n")
	// The cells for 501 rows fit the budget; the 500 dropped names do not.
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, `{"%s%d":1}`+"\n", strings.Repeat("k", 300), i)
	}
	f, err := x.Extract(context.Background(), strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if !hasReason(f, frame.ReasonByteCap) {
		t.Fatalf("status %v, reasons %v: want a byte cap from the dropped names", f.Status(), f.Meta().Reasons)
	}
}

func hasReason(f *frame.Frame, code string) bool {
	for _, r := range f.Meta().Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}
