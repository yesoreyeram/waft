# `paginate`

Pages through API responses safely. The package does not send requests: you supply a fetch function for one page and a strategy that says how to find the next page. `Collect` runs them together under hard limits on pages, items, bytes and time, so a misbehaving API cannot loop forever.

Strategies: `Cursor` (an opaque token), `Link` (RFC 8288 `Link` headers, kept on the start URL's origin), `Offset` and `PageNumber`.

## When to use

- An API returns results in pages and you need all of them, or as many as your limits allow.
- You want the result to say whether it is partial, and why.
- You want to avoid hand-written loops that can repeat a request or run forever.

## Example

```go
fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[string], error) {
	switch req.Cursor {
	case "":
		return paginate.Page[string]{Items: []string{"a", "b"}, Cursor: "p2"}, nil
	default:
		return paginate.Page[string]{Items: []string{"c"}}, nil
	}
}

res, err := paginate.Collect(ctx, paginate.Cursor{}, fetch,
	paginate.WithLimits(paginate.Limits{MaxItems: 1000}))
fmt.Println(res.Items, res.Pages, res.Partial, res.Reason) // [a b c] 2 false no_next
```

`MaxBytes` counts the `Bytes` each page reports, so the fetch function must set `Bytes` to the size of the response it read. A page that reports no size adds nothing to the byte limit.

If a limit stops the run, `res.Partial` is true and `res.Reason` names the limit (for example `max_items`), so callers can report the result as partial.

## Learn more

- `go doc github.com/yesoreyeram/waft/paginate` for the strategies and limits.
