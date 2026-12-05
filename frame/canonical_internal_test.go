package frame

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// FuzzCanonicalLen checks canonicalJSON against encoding/json (Compact, then
// HTMLEscape), and that canonicalLen measures it exactly, so the builder's
// byte limit sees the size the frame will store.
func FuzzCanonicalLen(f *testing.F) {
	for _, s := range []string{
		`1`, ` [ 1 , 2 ] `, `{"a" : "<b> & c"}`, `"\u003c"`, `"\\"`, `"\""`,
		"\"  \"", `{"k":"v\" <"}`, "\t{\n\"a\":\r[true, null]\n}", "\"\xe2\x80\xa8 \xe2\x80\xa9\"",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if !json.Valid(raw) {
			return
		}
		want := referenceCanonical(raw)
		if got := canonicalLen(raw); got != len(want) {
			t.Fatalf("canonicalLen(%q) = %d, want %d", raw, got, len(want))
		}
		if got := canonicalJSON(raw, len(want)); !bytes.Equal(got, want) {
			t.Fatalf("canonicalJSON(%q) = %q, want %q", raw, got, want)
		}
	})
}

// referenceCanonical is the canonical form as encoding/json writes it.
func referenceCanonical(raw []byte) []byte {
	var compact, out bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		panic(err)
	}
	json.HTMLEscape(&out, compact.Bytes())
	return out.Bytes()
}

// TestCanonicalJSONAllocatesOnlyTheResult checks that whitespace-heavy input
// costs no temporary buffer of its own size: one allocation, of the
// canonical length.
func TestCanonicalJSONAllocatesOnlyTheResult(t *testing.T) {
	raw := []byte("[" + strings.Repeat(" ", 1<<20) + "1]")
	size := canonicalLen(raw)
	allocs := testing.AllocsPerRun(10, func() {
		if out := canonicalJSON(raw, size); string(out) != "[1]" || cap(out) != 3 {
			t.Fatalf("canonicalJSON = %q (cap %d)", out, cap(out))
		}
	})
	if allocs != 1 {
		t.Errorf("allocations = %v, want 1", allocs)
	}
}
