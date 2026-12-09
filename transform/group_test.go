package transform_test

import (
	"math"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

func sales(t testing.TB) *frame.Frame {
	return buildMeta(t, frame.Meta{Status: frame.StatusStale, Lineage: []frame.Source{{Connector: "shop"}}},
		c("region", strn, "eu", "us", "eu", nil, "us", nil, "eu"),
		c("qty", i64n, int64(1), int64(5), int64(3), int64(7), nil, nil, int64(2)),
		c("price", f64n, 10.0, 20.0, nil, 5.0, 1.0, nil, 4.0),
		c("lat", frame.NullableOf(frame.Duration), time.Second, 3*time.Second, 2*time.Second, nil, time.Second, nil, 4*time.Second),
		c("name", strn, "b", "x", "a", "z", nil, nil, "c"),
	)
}

func TestGroupBy(t *testing.T) {
	f := sales(t)
	got, err := transform.GroupBy(ctx, f, []string{"region"}, []transform.Agg{
		transform.Count("rows"),
		transform.CountOf("qty", "qty_n"),
		transform.Sum("qty", "qty_sum"),
		transform.Sum("price", "price_sum"),
		transform.Sum("lat", "lat_sum"),
		transform.Avg("qty", "qty_avg"),
		transform.Avg("lat", "lat_avg"),
		transform.Min("name", "name_min"),
		transform.Max("name", "name_max"),
		transform.Min("price", "price_min"),
		transform.Percentile("qty", 50, "qty_p50"),
		transform.Percentile("price", 100, "price_p100"),
		transform.Percentile("lat", 25, "lat_p25"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Groups in order of first row: eu, us, null.
	eq(t, values(t, got, "region"), []any{"eu", "us", nil})
	eq(t, values(t, got, "rows"), []any{int64(3), int64(2), int64(2)})
	eq(t, values(t, got, "qty_n"), []any{int64(3), int64(1), int64(1)})
	eq(t, values(t, got, "qty_sum"), []any{int64(6), int64(5), int64(7)})
	eq(t, values(t, got, "price_sum"), []any{14.0, 21.0, 5.0})
	eq(t, values(t, got, "lat_sum"), []any{7 * time.Second, 4 * time.Second, nil})
	eq(t, values(t, got, "qty_avg"), []any{2.0, 5.0, 7.0})
	eq(t, values(t, got, "lat_avg"), []any{7 * time.Second / 3, 2 * time.Second, nil})
	eq(t, values(t, got, "name_min"), []any{"a", "x", "z"})
	eq(t, values(t, got, "name_max"), []any{"c", "x", "z"})
	eq(t, values(t, got, "price_min"), []any{4.0, 1.0, 5.0})
	eq(t, values(t, got, "qty_p50"), []any{2.0, 5.0, 7.0})
	eq(t, values(t, got, "price_p100"), []any{10.0, 20.0, 5.0})
	eq(t, values(t, got, "lat_p25"), []any{1500 * time.Millisecond, 1500 * time.Millisecond, nil})

	m := got.Meta()
	eq(t, m.Status, frame.StatusStale)
	eq(t, m.Lineage, f.Meta().Lineage)
	eq(t, m.Shape, frame.ShapeTable)
	for _, fd := range got.Fields()[1:] {
		eq(t, fd.Meta().Role, frame.RoleMetric)
	}
	rows, _ := got.Field("rows")
	eq(t, rows.Type(), frame.NonNull(frame.Int64))
	avg, _ := got.Field("qty_avg")
	eq(t, avg.Type(), f64n)
}

func TestGroupByNoKeys(t *testing.T) {
	f := sales(t)
	got, err := transform.GroupBy(ctx, f, nil, []transform.Agg{transform.Count("n"), transform.Max("qty", "max")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), []any{int64(7)})
	eq(t, values(t, got, "max"), []any{int64(7)})

	empty, err := transform.Filter(ctx, f, transform.Eq("region", "nowhere"))
	if err != nil {
		t.Fatal(err)
	}
	got, err = transform.GroupBy(ctx, empty, nil, []transform.Agg{transform.Count("n"), transform.CountOf("qty", "q"), transform.Sum("qty", "s"), transform.Avg("qty", "a"), transform.Min("qty", "m"), transform.Percentile("qty", 90, "p")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), []any{int64(0)})
	eq(t, values(t, got, "q"), []any{int64(0)})
	eq(t, values(t, got, "s"), []any{nil})
	eq(t, values(t, got, "a"), []any{nil})
	eq(t, values(t, got, "m"), []any{nil})
	eq(t, values(t, got, "p"), []any{nil})

	got, err = transform.GroupBy(ctx, empty, []string{"region"}, []transform.Agg{transform.Count("n")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got.Len(), 0)
}

func TestGroupByKeys(t *testing.T) {
	f := build(t,
		c("x", f64n, 0.0, math.Copysign(0, -1), math.NaN(), math.NaN(), nil),
		c("k", frame.NullableOf(frame.Int64), int64(1), int64(1), int64(1), int64(1), frame.Missing),
	)
	got, err := transform.GroupBy(ctx, f, []string{"x", "k"}, []transform.Agg{transform.Count("n")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "n"), []any{int64(2), int64(2), int64(1)})
	eq(t, values(t, got, "k"), []any{int64(1), int64(1), "missing"})
}

func TestPercentile(t *testing.T) {
	vals := []any{int64(15), int64(20), int64(35), int64(40), int64(50)}
	f := build(t, c("v", i64, vals...))
	for _, tt := range []struct {
		p    float64
		want float64
	}{{0, 15}, {25, 20}, {40, 29}, {50, 35}, {100, 50}} {
		got, err := transform.GroupBy(ctx, f, nil, []transform.Agg{transform.Percentile("v", tt.p, "p")})
		if err != nil {
			t.Fatal(err)
		}
		v := values(t, got, "p")[0].(float64)
		if math.Abs(v-tt.want) > 1e-9 {
			t.Errorf("p%v = %v, want %v", tt.p, v, tt.want)
		}
	}
}

func TestGroupByErrors(t *testing.T) {
	f := sales(t)
	big := build(t, c("v", i64, int64(math.MaxInt64), int64(1)), c("d", frame.NonNull(frame.Duration), time.Duration(math.MinInt64), time.Duration(-1)))
	tests := []struct {
		name string
		f    *frame.Frame
		keys []string
		aggs []transform.Agg
		code string
	}{
		{"nil frame", nil, nil, nil, transform.CodeInvalidArgument},
		{"unknown key", f, []string{"nope"}, nil, transform.CodeFieldNotFound},
		{"key twice", f, []string{"region", "region"}, nil, transform.CodeInvalidArgument},
		{"no name", f, nil, []transform.Agg{transform.Count("")}, transform.CodeInvalidArgument},
		{"count with field", f, nil, []transform.Agg{{Op: transform.OpCount, Field: "qty", Name: "n"}}, transform.CodeInvalidArgument},
		{"bad op", f, nil, []transform.Agg{{Op: 99, Field: "qty", Name: "n"}}, transform.CodeInvalidArgument},
		{"zero op", f, nil, []transform.Agg{{Field: "qty", Name: "n"}}, transform.CodeInvalidArgument},
		{"unknown field", f, nil, []transform.Agg{transform.Sum("nope", "n")}, transform.CodeFieldNotFound},
		{"sum string", f, nil, []transform.Agg{transform.Sum("name", "n")}, transform.CodeTypeMismatch},
		{"avg string", f, nil, []transform.Agg{transform.Avg("name", "n")}, transform.CodeTypeMismatch},
		{"percentile string", f, nil, []transform.Agg{transform.Percentile("name", 5, "n")}, transform.CodeTypeMismatch},
		{"percentile range", f, nil, []transform.Agg{transform.Percentile("qty", 101, "n")}, transform.CodeInvalidArgument},
		{"percentile NaN", f, nil, []transform.Agg{transform.Percentile("qty", math.NaN(), "n")}, transform.CodeInvalidArgument},
		{"min json", build(t, c("j", frame.NonNull(frame.JSON), []byte("1"))), nil, []transform.Agg{transform.Min("j", "n")}, transform.CodeTypeMismatch},
		{"name collision", f, []string{"region"}, []transform.Agg{transform.Count("region")}, transform.CodeInvalidArgument},
		{"overflow", big, nil, []transform.Agg{transform.Sum("v", "s")}, transform.CodeOverflow},
		{"duration overflow", big, nil, []transform.Agg{transform.Sum("d", "s")}, transform.CodeOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := transform.GroupBy(ctx, tt.f, tt.keys, tt.aggs)
			wantCode(t, err, tt.code)
		})
	}
	_, err := transform.GroupBy(ctx, f, []string{"name"}, nil, transform.WithLimits(transform.Limits{MaxGroups: 3}))
	wantCode(t, err, transform.CodeGroupLimit)
}

func TestAggOpString(t *testing.T) {
	eq(t, transform.OpPercentile.String(), "percentile")
	eq(t, transform.OpCountField.String(), "count")
	eq(t, transform.AggOp(0).String(), "invalid")
	eq(t, transform.AggOp(200).String(), "invalid")
}

func TestDurationMeanClamped(t *testing.T) {
	f := build(t, c("d", frame.NonNull(frame.Duration), time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)),
		c("e", frame.NonNull(frame.Duration), time.Duration(math.MinInt64), time.Duration(math.MinInt64)))
	got, err := transform.GroupBy(ctx, f, nil, []transform.Agg{transform.Avg("d", "a"), transform.Avg("e", "b")})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, values(t, got, "a"), []any{time.Duration(math.MaxInt64)})
	eq(t, values(t, got, "b"), []any{time.Duration(math.MinInt64)})
}
