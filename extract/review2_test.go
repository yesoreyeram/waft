package extract

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

// Regression tests for the review of the payload-to-frame path.

// A record that adds a column must pay for that column in every record already
// held, or it is rejected without changing the schema.
func TestColumnWidthOfEarlierRowsCharged(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 90}})
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("{}\n", 20) + `{"a":1}` + "\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.Fields()); n != 0 {
		t.Fatalf("schema expanded to %d fields past the byte budget", n)
	}
	if f.Len() != 20 {
		t.Fatalf("rows = %d, want the 20 accepted rows", f.Len())
	}
}

// A composite JSON value is charged for its contents, not for its zero-length text.
func TestCompositeJSONChargedForContents(t *testing.T) {
	x, err := NewNDJSON(Spec{Limits: Limits{MaxFrameBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 3000)
	payload := `{"o":{"s":"` + big + `"}}` + "\n" + `{"o":{"s":"` + big + `"}}` + "\n"
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 0 {
		t.Fatalf("rows = %d, want 0: composite contents were not charged", f.Len())
	}
}

// JSON null text is a null value, so a non-nullable JSON column rejects it at its row.
func TestJSONNullTextIsNull(t *testing.T) {
	x, err := NewLogfmt(Spec{Columns: []Column{{Name: "j", Type: frame.JSON}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), strings.NewReader("j=null\n=\n"))
	if faults.CodeOf(err) != CodeValueInvalid {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeValueInvalid, err)
	}
}

// A fault returned by the caller's reader keeps its text but is reported as a read failure.
func TestJSONReaderFaultReportedAsReadFailure(t *testing.T) {
	x, err := NewJSON(Spec{}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), faultReader{})
	if faults.CodeOf(err) != CodeReadFailed {
		t.Fatalf("code = %q, want %q", faults.CodeOf(err), CodeReadFailed)
	}
}

// After the row cap, a failing reader is not mistaken for another record.
func TestCSVReaderFailureAfterRowCapIsReadFailure(t *testing.T) {
	x, err := NewCSV(Spec{Limits: Limits{MaxRows: 1}}, CSVOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), &errReader{data: "a\n1\n", err: errors.New("connection reset")})
	if faults.CodeOf(err) != CodeReadFailed {
		t.Fatalf("code = %q, want %q (err %v)", faults.CodeOf(err), CodeReadFailed, err)
	}
}

type faultReader struct{}

func (faultReader) Read([]byte) (int, error) {
	return 0, faults.New(faults.Retryable, "source.failed", "source failed")
}
