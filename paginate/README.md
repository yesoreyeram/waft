# paginate

`paginate` pages through API responses safely: every connector that reads a paged API goes through it, so limits, stop conditions and partial results behave the same everywhere.

- **Four strategies behind one interface.** `Cursor` (an opaque token per page), `Offset` (skip the items already seen), `PageNumber` (pages from 1) and `Link` (the `rel="next"` link of the Link header, RFC 8288).
- **Hard limits.** Pages requested, items kept, response bytes and total time. A limit cuts the run short and never silently drops data: the result says it is partial and why.
- **Safe stop conditions.** An empty page, a missing next link and a repeated request all end the run. A repeated request is detected before it is sent.
- **Partial results with a reason.** `Result` keeps the items fetched so far, the page and byte counts, the `Reason` the run stopped and `Partial`. A failed page returns those items with a `faults` error.
- **Errors without secrets.** Errors carry stable codes (`paginate.bad_link`, `paginate.cross_origin_link`, ...). The module's own errors never include a cursor value or a URL. An error from the fetch function keeps its text in the cause, so the fetch function must keep credentials out of its errors. A next link on another scheme, host or port is not followed, so credentials are not sent to another origin.
- **Context on every call.** The run is bounded by the caller's context and by `Limits.MaxDuration`.

Depends on `faults` only. Layer 2.

## Non-goals

- **No HTTP client.** The caller supplies a `Fetch` function, which sends the request and reads the cursor, the headers and the size of the response. Retries, timeouts per request and rate limits belong to `httpx` and `resilience`.
- **No streaming.** `Collect` returns the items fetched within the limits, so memory is bounded by `Limits.MaxItems` and `Limits.MaxBytes`. A streaming form can come later if a connector needs one.
- **No checkpoints.** A run that fails returns the items it has; resuming a run is the caller's job.

## Example

```go
// Page through an API that returns a cursor in each response body.
fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[Item], error) {
    body, size, next, err := getItems(ctx, req.Cursor) // your HTTP call
    if err != nil {
        return paginate.Page[Item]{}, err
    }
    return paginate.Page[Item]{Items: body, Bytes: size, Cursor: next}, nil
}

res, err := paginate.Collect(ctx, paginate.Cursor{}, fetch,
    paginate.WithLimits(paginate.Limits{MaxItems: 5000, MaxDuration: time.Minute}))
if err != nil {
    return err // the items fetched so far are in res
}
if res.Partial {
    log.Printf("stopped early: %s after %d items", res.Reason, len(res.Items))
}
```

For a Link header, use `paginate.NewLink("https://api.example.com/items")` as the strategy and return the response headers in `Page.Header`.

## Codes

| Code | Category | Meaning |
| --- | --- | --- |
| `paginate.invalid_config` | `invalid` | A nil strategy or fetch, a negative limit, or a `Link` not built with `NewLink`. |
| `paginate.fetch_failed` | from the cause | The fetch function failed; the category is the cause's. |
| `paginate.invalid_page` | `internal` | A page reported a negative size. |
| `paginate.bad_link` | `permanent` | A Link header that does not parse. |
| `paginate.cross_origin_link` | `policy` | A next link on another scheme, host or port. |
