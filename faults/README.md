# `faults`

The shared error model for Waft. Every module reports failures as a `*faults.Error` with a stable code (such as `connector.rate_limited`), a category that tells callers how to react, a message that is safe to show to clients, and an internal detail for logs only.

## When to use

- You return an error from a Waft module and want callers to know whether to retry, fix the request, or give up.
- You want an HTTP status or RFC 9457 problem document for an error without writing the mapping yourself.
- You want logs to show the code and category, while clients see only the public message.

## Example

```go
var ErrNotFound = faults.New(faults.NotFound, "store.not_found", "The resource was not found.")

func load(id string) error {
	err := db.Get(id) // returns sql.ErrNoRows on a genuine miss
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound.WithDetail("dashboard " + id).WithCause(err)
	}
	return err // other failures keep their own code
}

err := fmt.Errorf("load dashboard: %w", load("abc"))

errors.Is(err, ErrNotFound)     // true
faults.HTTPStatus(err)          // 404
faults.PublicMessage(err)       // "The resource was not found."
faults.CodeOf(err)              // "store.not_found"
```

## Learn more

- `go doc github.com/yesoreyeram/waft/faults` for the full reference.
