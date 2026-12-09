package transform_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

var ctx = context.Background()

// col declares a field and its values, for build.
type col struct {
	name string
	typ  frame.Type
	vals []any
}

func c(name string, typ frame.Type, vals ...any) col { return col{name, typ, vals} }

// build returns a frame with the given columns, which must have the same
// length.
func build(t testing.TB, cols ...col) *frame.Frame {
	t.Helper()
	return buildMeta(t, frame.Meta{}, cols...)
}

func buildMeta(t testing.TB, meta frame.Meta, cols ...col) *frame.Frame {
	t.Helper()
	defs := make([]frame.FieldDef, len(cols))
	for i, cl := range cols {
		defs[i] = frame.FieldDef{Name: cl.name, Type: cl.typ}
	}
	b, err := frame.NewBuilder(defs, frame.WithName("test"))
	if err != nil {
		t.Fatal(err)
	}
	b.Meta = meta
	n := 0
	if len(cols) > 0 {
		n = len(cols[0].vals)
	}
	for r := range n {
		row := make([]any, len(cols))
		for i, cl := range cols {
			row[i] = cl.vals[r]
		}
		if err := b.AppendRow(row...); err != nil {
			t.Fatalf("row %d: %v", r, err)
		}
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// values returns the values of a field as any, nil for null and "missing"
// for a missing value, so tests can compare them with reflect.DeepEqual.
func values(t testing.TB, f *frame.Frame, name string) []any {
	t.Helper()
	fd, ok := f.Field(name)
	if !ok {
		t.Fatalf("no field %q in %v", name, names(f))
	}
	out := make([]any, fd.Len())
	for i := range out {
		switch {
		case fd.IsMissing(i):
			out[i] = "missing"
		default:
			out[i] = fd.Value(i)
		}
		if raw, ok := out[i].(json.RawMessage); ok {
			out[i] = string(raw)
		}
	}
	return out
}

func names(f *frame.Frame) []string {
	var out []string
	for _, fd := range f.Fields() {
		out = append(out, fd.Name())
	}
	return out
}

func eq(t testing.TB, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

// wantCode checks that err is a *faults.Error with the given code and that
// its text holds none of the secret strings.
func wantCode(t testing.TB, err error, code string, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want %s", code)
	}
	if got := faults.CodeOf(err); got != code {
		t.Fatalf("code = %s, want %s (%v)", got, code, err)
	}
	var fe *faults.Error
	if !errors.As(err, &fe) {
		t.Fatalf("%v is not a *faults.Error", err)
	}
	for _, s := range secrets {
		if s != "" && containsText(err, s) {
			t.Fatalf("error %q leaks %q", err, s)
		}
	}
}

func containsText(err error, s string) bool {
	return strings.Contains(err.Error(), s) || strings.Contains(faults.PublicMessage(err), s)
}

func ts(sec int) time.Time { return time.Date(2026, 12, 1, 0, 0, sec, 0, time.UTC) }
