package paginate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/yesoreyeram/waft/paginate"
)

func Example() {
	// A fake API that serves two pages through a cursor. A real fetch function
	// would send the cursor as a query parameter and read the next one from the
	// response body.
	api := func(_ context.Context, req paginate.Request) (paginate.Page[string], error) {
		switch req.Cursor {
		case "":
			return paginate.Page[string]{Items: []string{"a", "b"}, Bytes: 20, Cursor: "p2"}, nil
		case "p2":
			return paginate.Page[string]{Items: []string{"c"}, Bytes: 10}, nil
		}
		return paginate.Page[string]{}, errors.New("unknown cursor")
	}

	res, err := paginate.Collect(context.Background(), paginate.Cursor{}, api)
	fmt.Println(res.Items, res.Pages, res.Bytes, res.Reason, res.Partial, err)
	// Output:
	// [a b c] 2 30 no_next false <nil>
}

func ExampleNewLink() {
	// The first page links to the next one with a relative Link header. The
	// next link must stay on the origin of the start URL.
	link, err := paginate.NewLink("https://api.example.com/items")
	if err != nil {
		panic(err)
	}
	api := func(_ context.Context, req paginate.Request) (paginate.Page[string], error) {
		if req.URL == "https://api.example.com/items" {
			h := http.Header{}
			h.Set("Link", `</items?page=2>; rel="next", </items?page=9>; rel="last"`)
			return paginate.Page[string]{Items: []string{"first"}, Header: h}, nil
		}
		return paginate.Page[string]{Items: []string{"second"}}, nil
	}

	res, err := paginate.Collect(context.Background(), link, api)
	fmt.Println(res.Items, res.Reason, err)
	// Output:
	// [first second] no_next <nil>
}

func ExampleWithLimits() {
	// An endless API. The run keeps three items and reports why it stopped, so
	// the caller knows the result is partial.
	api := func(_ context.Context, req paginate.Request) (paginate.Page[string], error) {
		return paginate.Page[string]{Items: []string{
			fmt.Sprintf("%d.1", req.Page), fmt.Sprintf("%d.2", req.Page),
		}}, nil
	}

	res, err := paginate.Collect(context.Background(), paginate.PageNumber{}, api,
		paginate.WithLimits(paginate.Limits{MaxItems: 3}))
	fmt.Println(res.Items, res.Partial, res.Reason, err)
	// Output:
	// [1.1 1.2 2.1] true max_items <nil>
}
