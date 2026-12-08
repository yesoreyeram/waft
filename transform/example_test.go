package transform_test

import (
	"context"
	"fmt"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

func Example() {
	ctx := context.Background()
	b, _ := frame.NewBuilder([]frame.FieldDef{
		{Name: "region", Type: frame.NullableOf(frame.String)},
		{Name: "amount", Type: frame.NullableOf(frame.Float64)},
	}, frame.WithName("orders"))
	_ = b.AppendRow("eu", 12.5)
	_ = b.AppendRow("us", 40.0)
	_ = b.AppendRow("eu", nil) // null amount
	_ = b.AppendRow(nil, 3.0)  // null region
	_ = b.AppendRow("eu", 7.5)
	f, _ := b.Build()

	// Nulls never match a comparison: the null region is dropped.
	f, _ = transform.Filter(ctx, f, transform.Ne("region", "us"))
	g, _ := transform.GroupBy(ctx, f, []string{"region"}, []transform.Agg{
		transform.Count("orders"),
		transform.Sum("amount", "total"),
		transform.Percentile("amount", 50, "median"),
	})
	g, _ = transform.Sort(ctx, g, []transform.SortKey{transform.Desc("total")})

	region, _ := g.Field("region")
	orders, _ := g.Field("orders")
	total, _ := g.Field("total")
	median, _ := g.Field("median")
	for r := range g.Len() {
		fmt.Println(region.Value(r), orders.Value(r), total.Value(r), median.Value(r))
	}
	fmt.Println(g.Status())
	// Output:
	// eu 3 20 10
	// complete
}

func ExampleFilter() {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "n", Type: frame.NullableOf(frame.Int64)}})
	for _, v := range []any{int64(1), nil, int64(3)} {
		_ = b.AppendRow(v)
	}
	f, _ := b.Build()

	// Not(Eq) does not match the null row: the comparison is unknown.
	notOne, _ := transform.Filter(context.Background(), f, transform.Not(transform.Eq("n", 1)))
	nulls, _ := transform.Filter(context.Background(), f, transform.IsNull("n"))
	fmt.Println(notOne.Len(), nulls.Len())
	// Output: 1 1
}

func ExampleToWide() {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	b, _ := frame.NewBuilder([]frame.FieldDef{
		{Name: "time", Type: frame.NonNull(frame.Time)},
		{Name: "host", Type: frame.NonNull(frame.String)},
		{Name: "cpu", Type: frame.NonNull(frame.Float64)},
	})
	_ = b.AppendRow(t0, "a", 0.5)
	_ = b.AppendRow(t0, "b", 0.7)
	_ = b.AppendRow(t0.Add(time.Minute), "a", 0.6)
	f, _ := b.Build()

	w, _ := transform.ToWide(context.Background(), f, transform.WideSpec{
		Time: "time", Labels: []string{"host"}, Values: []string{"cpu"},
	})
	for _, fd := range w.Fields() {
		fmt.Print(fd.Name(), " ")
	}
	fmt.Println(w.Len(), w.Meta().Shape)
	// Output: time cpu{host="a"} cpu{host="b"} 2 timeseries-wide
}

func ExampleCast() {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.String)}})
	_ = b.AppendRow("42")
	_ = b.AppendRow("n/a")
	f, _ := b.Build()

	// A nullable target turns what cannot be converted into nulls, with a reason.
	n, _ := transform.Cast(context.Background(), f, "v", frame.NullableOf(frame.Int64))
	v, _ := n.Field("v")
	fmt.Println(v.Value(0), v.Value(1), n.Meta().Reasons[0].Code)

	// A non-nullable target fails instead; the error never quotes the value.
	_, err := transform.Cast(context.Background(), f, "v", frame.NonNull(frame.Int64))
	fmt.Println(faults.CodeOf(err))
	// Output:
	// 42 <nil> cast_null
	// transform.cast_failed
}
