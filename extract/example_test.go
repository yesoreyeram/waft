package extract_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/yesoreyeram/waft/extract"
	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

func Example() {
	payload := `{"data": {"items": [
		{"id": 1, "user": {"name": "ada"}, "score": 9.5},
		{"id": 2, "user": {"name": "bob"}}
	]}}`
	x, err := extract.NewJSON(extract.Spec{
		Name: "users",
		Columns: []extract.Column{
			{Name: "id", Type: frame.Int64},
			{Name: "name", Path: "$.user.name", Type: frame.String},
			{Name: "score", Type: frame.Float64, Nullable: true},
		},
	}, "$.data.items")
	if err != nil {
		panic(err)
	}
	f, err := x.Extract(context.Background(), strings.NewReader(payload))
	if err != nil {
		panic(err)
	}
	for _, fd := range f.Schema() {
		fmt.Println(fd.Name, fd.Type)
	}
	name, _ := f.Field("name")
	score, _ := f.Field("score")
	for row := range f.Len() {
		fmt.Println(name.Value(row), score.Value(row))
	}
	fmt.Println(f.Status())
	// Output:
	// id int64
	// name string
	// score float64?
	// ada 9.5
	// bob <nil>
	// complete
}

func ExampleNewCSV() {
	x, _ := extract.NewCSV(extract.Spec{}, extract.CSVOptions{}) // columns and types inferred
	f, _ := x.Extract(context.Background(), strings.NewReader("host,cpu,up\na,0.5,true\nb,,false\n"))
	for _, fd := range f.Schema() {
		fmt.Println(fd.Name, fd.Type)
	}
	// Output:
	// host string
	// cpu float64?
	// up bool
}

func ExampleNewRegex() {
	re := regexp.MustCompile(`^(?P<level>\w+) (?P<ms>\d+)ms$`)
	x, _ := extract.NewRegex(extract.Spec{Mode: extract.Lenient}, re)
	f, _ := x.Extract(context.Background(), strings.NewReader("info 12ms\nnot a match\nwarn 250ms\n"))
	ms, _ := f.Field("ms")
	fmt.Println(f.Len(), ms.Type(), f.Status())
	for _, r := range f.Meta().Reasons {
		fmt.Println(r.Code, r.Count, r.Message)
	}
	// Output:
	// 2 int64 partial
	// record_skipped 1 malformed records skipped, the first at row 2
}

func ExampleNewLogfmt() {
	x, _ := extract.NewLogfmt(extract.Spec{Limits: extract.Limits{MaxRows: 2}})
	f, _ := x.Extract(context.Background(), strings.NewReader(
		"level=info msg=\"started\" took=1.5\nlevel=warn msg=slow took=20\nlevel=info msg=done took=3\n"))
	fmt.Println(f.Len(), f.Status(), f.Meta().Reasons[0].Code)
	// Output:
	// 2 truncated row_cap
}

func ExampleExtractor_errors() {
	x, _ := extract.NewNDJSON(extract.Spec{Columns: []extract.Column{{Name: "n", Type: frame.Int64}}})
	_, err := x.Extract(context.Background(), strings.NewReader("{\"n\": 1}\n{\"n\": \"secret-token\"}\n"))
	fmt.Println(faults.CodeOf(err))
	fmt.Println(err) // names the row and path, never the value
	// Output:
	// extract.value_invalid
	// extract.value_invalid: A value does not match its column.: row 2, path n: value does not convert to int64
}
