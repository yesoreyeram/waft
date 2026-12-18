package jsonata_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/yesoreyeram/waft/extract"
	"github.com/yesoreyeram/waft/extract/jsonata"
	"github.com/yesoreyeram/waft/frame"
)

func Example() {
	payload := `{"orders":[
		{"id":1,"total":12.5,"status":"paid"},
		{"id":2,"total":3,"status":"void"},
		{"id":3,"total":40,"status":"paid"}]}`

	x, err := jsonata.New(`orders[status = "paid"].{"id": id, "total": total}`, extract.Spec{
		Name: "paid_orders",
		Columns: []extract.Column{
			{Name: "id", Type: frame.Int64},
			{Name: "total", Type: frame.Float64},
		},
	}, jsonata.Options{})
	if err != nil {
		fmt.Println(err)
		return
	}
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		fmt.Println(err)
		return
	}
	total, _ := f.Field("total")
	fmt.Println(f.Name(), f.Len(), total.Value(0), total.Value(1))
	// Output: paid_orders 2 12.5 40
}
