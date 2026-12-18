package extract

import (
	"context"
	"strings"
	"testing"
)

// A lone surrogate escape must not reach the frame as U+FFFD in any mode,
// including Lenient, where the whole-document JSON path must refuse it.
func TestLenientWholeDocumentRefusesLoneSurrogate(t *testing.T) {
	x, err := NewJSON(Spec{Mode: Lenient})
	if err != nil {
		t.Fatal(err)
	}
	fr, err := x.Extract(context.Background(), strings.NewReader(`[{"a":"\ud800"}]`))
	if err == nil {
		t.Fatalf("lone surrogate accepted as %v", fr)
	}
	if strings.Contains(err.Error(), "\ufffd") {
		t.Fatalf("error text carries the replacement character: %q", err.Error())
	}
}
