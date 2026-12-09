package transform_test

import (
	"math"
	"testing"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

// castTargets are the kinds a String field can be cast to.
var castTargets = []frame.Kind{frame.Bool, frame.Int64, frame.Float64, frame.Time, frame.Duration, frame.Bytes, frame.JSON, frame.String}

// FuzzCastString checks the string parsers behind Cast: a nullable cast
// never fails, its result is a valid frame that survives a JSON round trip,
// a value that converts converts back to the same value, and a
// non-nullable cast fails exactly when the nullable one produced a null.
func FuzzCastString(f *testing.F) {
	for _, s := range []string{"", "1", "-9223372036854775808", "1.5e300", "NaN", "true", "1h2m3s",
		"2026-12-01T00:00:00Z", "9999-12-31T23:59:59-01:00", `{"a":[1,"<"]}`, `"\ud800"`, "null", " 1 "} {
		for k := range castTargets {
			f.Add(s, uint8(k))
		}
	}
	f.Fuzz(func(t *testing.T, s string, k uint8) {
		to := castTargets[int(k)%len(castTargets)]
		b, err := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.String)}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.AppendRow(s); err != nil {
			t.Skip() // not valid UTF-8: a frame cannot hold it
		}
		in, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		got, err := transform.Cast(ctx, in, "v", frame.NullableOf(to))
		if err != nil {
			t.Fatalf("nullable cast to %s: %v", to, err)
		}
		if err := got.Validate(); err != nil {
			t.Fatal(err)
		}
		data, err := got.MarshalJSON()
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var back frame.Frame
		if err := back.UnmarshalJSON(data); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		v, _ := got.Field("v")
		isNull := v.IsNull(0)
		if isNull != (len(got.Meta().Reasons) == 1) {
			t.Fatalf("null %v but reasons %v", isNull, got.Meta().Reasons)
		}
		_, err = transform.Cast(ctx, in, "v", frame.NonNull(to))
		if (err != nil) != isNull {
			t.Fatalf("non-nullable cast error %v, nullable cast null %v", err, isNull)
		}
		if isNull {
			return
		}
		// Converting back to a string and again to the kind is stable.
		str, err := transform.Cast(ctx, got, "v", frame.NonNull(frame.String))
		if err != nil {
			t.Fatalf("back to string: %v", err)
		}
		again, err := transform.Cast(ctx, str, "v", frame.NonNull(to))
		if err != nil {
			t.Fatalf("string to %s again: %v", to, err)
		}
		a, _ := again.Field("v")
		x, y := v.Value(0), a.Value(0)
		if to == frame.Float64 && math.IsNaN(x.(float64)) {
			if !math.IsNaN(y.(float64)) {
				t.Fatalf("NaN came back as %v", y)
			}
			return
		}
		eqRow, err := transform.Filter(ctx, again, transform.Eq("v", x))
		if err != nil || eqRow.Len() != 1 {
			t.Fatalf("round trip of %s changed the value (%v)", to, err)
		}
	})
}

// FuzzDedupeKeys checks the row keys of Dedupe and GroupBy: two rows are
// duplicates exactly when their values are equal, whatever bytes the
// strings hold.
func FuzzDedupeKeys(f *testing.F) {
	f.Add("ab", "c", "a", "bc", int64(1), int64(1), false, false)
	f.Add("", "", "", "", int64(0), int64(-1), true, false)
	f.Fuzz(func(t *testing.T, a1, b1, a2, b2 string, n1, n2 int64, null1, null2 bool) {
		null := func(isNull bool, v any) any {
			if isNull {
				return nil
			}
			return v
		}
		fr, err := frame.NewBuilder([]frame.FieldDef{
			{Name: "a", Type: frame.NonNull(frame.String)},
			{Name: "b", Type: frame.NonNull(frame.String)},
			{Name: "n", Type: frame.NullableOf(frame.Int64)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if fr.AppendRow(a1, b1, null(null1, n1)) != nil || fr.AppendRow(a2, b2, null(null2, n2)) != nil {
			t.Skip() // not valid UTF-8
		}
		in, err := fr.Build()
		if err != nil {
			t.Fatal(err)
		}
		got, err := transform.Dedupe(ctx, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := 2
		if a1 == a2 && b1 == b2 && null1 == null2 && (null1 || n1 == n2) {
			want = 1
		}
		if got.Len() != want {
			t.Fatalf("got %d rows, want %d", got.Len(), want)
		}
	})
}

// FuzzAvgPercentile checks that the mean and every percentile of finite
// values are finite and lie between the smallest and largest value, so
// neither a sum nor an interpolation overflows.
func FuzzAvgPercentile(f *testing.F) {
	f.Add(1e308, 1e308, -1e308, 50.0)
	f.Add(-1.7976931348623157e308, 1.7976931348623157e308, 0.0, 25.0)
	f.Add(1.0, 2.0, 3.0, 0.0)
	f.Add(0.1, 0.1, 0.1, 50.0)
	f.Fuzz(func(t *testing.T, a, b, c, p float64) {
		for _, x := range []float64{a, b, c} {
			if math.IsNaN(x) || math.IsInf(x, 0) {
				t.Skip()
			}
		}
		if !(p >= 0 && p <= 100) {
			t.Skip()
		}
		fr, err := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.Float64)}})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []float64{a, b, c} {
			if err := fr.AppendRow(x); err != nil {
				t.Fatal(err)
			}
		}
		in, _ := fr.Build()
		got, err := transform.GroupBy(ctx, in, nil, []transform.Agg{transform.Avg("v", "avg"), transform.Percentile("v", p, "p")})
		if err != nil {
			t.Fatal(err)
		}
		lo, hi := min(a, b, c), max(a, b, c)
		for _, name := range []string{"avg", "p"} {
			fd, _ := got.Field(name)
			v, _ := frame.At[float64](fd, 0)
			// Rounding can move a finite mean one ulp past the range.
			tol := 1e-12 * math.Max(math.Abs(lo), math.Abs(hi))
			if math.IsNaN(v) || math.IsInf(v, 0) || v < lo-tol || v > hi+tol {
				t.Fatalf("%s of %v %v %v = %v, outside [%v, %v]", name, a, b, c, v, lo, hi)
			}
		}
	})
}
