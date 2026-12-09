package extract

import (
	"context"
	"strings"
	"testing"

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

// A JSON column charges a string by its JSON encoding, not its text.
func TestDeclaredJSONChargedEncoded(t *testing.T) {
	x, err := NewNDJSON(Spec{Columns: []Column{{Name: "j", Type: frame.JSON}}, Limits: Limits{MaxFrameBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	payload := `"` + strings.Repeat("<", 30) + `"` + "\n" + `{bad` + "\n"
	_, err = x.Extract(context.Background(), strings.NewReader(payload))
	if faults.CodeOf(err) == CodeSyntax {
		t.Fatalf("encoded size not charged: a later syntax error was reported")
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
