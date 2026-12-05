package frame

import (
	"encoding/json"
	"testing"
)

// FuzzCanonicalLen checks that canonicalLen measures canonicalJSON exactly,
// so the builder's byte limit sees the size the frame will store.
func FuzzCanonicalLen(f *testing.F) {
	for _, s := range []string{
		`1`, ` [ 1 , 2 ] `, `{"a" : "<b> & c"}`, `"\u003c"`, `"\\"`, `"\""`,
		"\"  \"", `{"k":"v\" <"}`, "\t{\n\"a\":\r[true, null]\n}",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if !json.Valid(raw) {
			return
		}
		if got, want := canonicalLen(raw), len(canonicalJSON(raw)); got != want {
			t.Fatalf("canonicalLen(%q) = %d, want %d", raw, got, want)
		}
	})
}
