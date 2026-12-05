package frame_test

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/yesoreyeram/waft/frame"
)

func Example() {
	b, _ := frame.NewBuilder([]frame.FieldDef{
		{Name: "ts", Type: frame.NonNull(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
		{Name: "amount", Type: frame.NullableOf(frame.Float64), Meta: frame.FieldMeta{Unit: "currency:USD"}},
	}, frame.WithName("invoices"), frame.WithLimits(frame.Limits{MaxRows: 1000}))

	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	_ = b.AppendRow(ts, 12.5)
	_ = b.AppendRow(ts.Add(time.Hour), nil) // null amount

	f, _ := b.Build()
	amount, _ := f.Field("amount")
	for row, v := range frame.All[float64](amount) {
		if v.Valid {
			fmt.Printf("row %d: %.2f\n", row, v.V)
		} else {
			fmt.Printf("row %d: null\n", row)
		}
	}
	fmt.Println(f.Len(), f.Status(), amount.NullCount())
	// Output:
	// row 0: 12.50
	// row 1: null
	// 2 complete 1
}

func ExampleWithLimits() {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "n", Type: frame.NonNull(frame.Int64)}},
		frame.WithLimits(frame.Limits{MaxRows: 2}))
	for i := range 5 {
		if err := b.AppendRow(int64(i)); err != nil {
			fmt.Println("stopped:", err)
			break
		}
	}
	f, _ := b.Build()
	fmt.Println(f.Len(), f.Status(), f.Meta().Reasons[0].Code)
	// Output:
	// stopped: frame: limit reached, frame truncated
	// 2 truncated row_cap
}

func ExampleLenient() {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "id", Type: frame.NonNull(frame.String)}}, frame.Lenient())
	_ = b.AppendRow("a")
	_ = b.AppendRow(nil)
	f, _ := b.Build()
	id, _ := f.Field("id")
	fmt.Println(id.Type(), f.Meta().Reasons[0].Code)
	// Output: string? nullability_widened
}

func ExampleConcat() {
	defs := []frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.Int64)}}
	b1, _ := frame.NewBuilder(defs)
	_ = b1.AppendRow(int64(1))
	f1, _ := b1.Build()

	b2, _ := frame.NewBuilder([]frame.FieldDef{{Name: "v", Type: frame.NonNull(frame.Float64)}})
	_ = b2.AppendRow(2.5)
	f2, _ := b2.Build()

	f, _ := frame.Concat(f1, f2)
	v, _ := f.Field("v")
	fmt.Println(v.Type(), frame.Values[float64](v))
	// Output: float64 [1 2.5]
}

func ExampleFrame_MarshalJSON() {
	b, _ := frame.NewBuilder([]frame.FieldDef{{Name: "n", Type: frame.NullableOf(frame.Int64)}}, frame.WithName("demo"))
	_ = b.AppendRow(int64(7))
	_ = b.AppendRow(nil)
	f, _ := b.Build()
	data, _ := json.Marshal(f)
	fmt.Println(string(data))
	// Output: {"frameVersion":1,"name":"demo","fields":[{"name":"n","type":"int64","nullable":true,"values":[7,null]}],"meta":{"status":"complete","stats":{"rows":2,"bytes":18}}}
}
