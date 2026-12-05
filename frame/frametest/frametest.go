// Package frametest provides assertions for tests that produce frames.
package frametest

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
)

// Equal fails the test if got and want differ in name, schema, values
// (including missing versus null), status or reason codes. Stats, lineage and reason messages are ignored;
// check them directly when they matter. json values compare by their bytes:
// frames store them in one canonical form, so values that differ only in
// whitespace or escaping are equal.
func Equal(t testing.TB, got, want *frame.Frame) {
	t.Helper()
	if err := Diff(got, want); err != nil {
		t.Fatal(err)
	}
}

// Diff returns an error describing the first difference between got and want,
// or nil when they are equal by the rules of [Equal].
func Diff(got, want *frame.Frame) error {
	switch {
	case got == nil || want == nil:
		if got != want {
			return fmt.Errorf("frame: got %v, want %v", got, want)
		}
		return nil
	case got.Name() != want.Name():
		return fmt.Errorf("name: got %q, want %q", got.Name(), want.Name())
	case got.Status() != want.Status():
		return fmt.Errorf("status: got %s, want %s", got.Status(), want.Status())
	}
	if g, w := reasonCodes(got), reasonCodes(want); !slices.Equal(g, w) {
		return fmt.Errorf("reason codes: got %v, want %v", g, w)
	}
	gs, ws := got.Schema(), want.Schema()
	if !reflect.DeepEqual(gs, ws) {
		return fmt.Errorf("schema:\n got  %s\n want %s", schemaString(gs), schemaString(ws))
	}
	if got.Len() != want.Len() {
		return fmt.Errorf("rows: got %d, want %d", got.Len(), want.Len())
	}
	wantFields := want.Fields() // Fields copies the slice: call it once
	for i, gf := range got.Fields() {
		wf := wantFields[i]
		for r := range got.Len() {
			if g, w := gf.Value(r), wf.Value(r); !valueEqual(g, w) {
				return fmt.Errorf("field %q row %d: got %v, want %v", gf.Name(), r, g, w)
			}
			if g, w := gf.IsMissing(r), wf.IsMissing(r); g != w {
				return fmt.Errorf("field %q row %d: missing is %v, want %v", gf.Name(), r, g, w)
			}
		}
	}
	return nil
}

func reasonCodes(f *frame.Frame) []string {
	var codes []string
	for _, r := range f.Meta().Reasons {
		codes = append(codes, r.Code)
	}
	return codes
}

func schemaString(defs []frame.FieldDef) string {
	var b bytes.Buffer
	for i, d := range defs {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s %s", d.Name, d.Type)
		if d.Meta != (frame.FieldMeta{}) {
			fmt.Fprintf(&b, " %+v", d.Meta)
		}
	}
	return b.String()
}

func valueEqual(a, b any) bool {
	switch x := a.(type) {
	case []byte:
		// nil and empty are the same non-null value: JSON decodes nil as empty.
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	case time.Time:
		y, ok := b.(time.Time)
		return ok && x.Equal(y)
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || (math.IsNaN(x) && math.IsNaN(y)))
	}
	return reflect.DeepEqual(a, b)
}
