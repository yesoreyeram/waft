# faults

Shared error model for Waft, so retries, the API, alerts and audit all read errors the same way.

```sh
go get github.com/yesoreyeram/waft/faults
```

Standard library only. Layer 0.

## What it gives you

- `faults.Error`: a stable `Code`, a `Category`, a client-safe `Message`, an internal `Detail`, a wrapped `Cause` and a few `slog` `Attrs`.
- `New`, `Wrap` and the copy-returning `WithDetail`, `WithCause`, `WithAttrs`.
- `CategoryOf`, `CodeOf`, `IsRetryable`, `PublicMessage`, `HTTPStatus` and `As`, which walk wrapped chains (`%w`, `errors.Join`) and use the outermost `*Error`.
- `errors.Is(err, template)` matches any `*Error` with the same code.
- `NewProblem`: RFC 9457 problem details, ready for `encoding/json` under `application/problem+json`.
- `ErrorCode()` and `ErrorCategory()` accessor methods, so packages that must not import `faults` (such as `obs`, also layer 0) can read a classification through a two-method interface.
- `slog.LogValuer`, so `slog.Any("err", err)` logs code, category, detail, cause and attributes as a group.

## Categories

| Category | Meaning | HTTP |
| --- | --- | --- |
| `internal` | Unexpected failure, usually a bug. Unknown errors. | 500 |
| `retryable` | Transient; the same operation may succeed later. | 503 |
| `permanent` | Retrying will not help; no better category applies. | 500 |
| `auth` | Credentials missing, invalid or expired. | 401 |
| `limit` | Rate limit, quota or resource bound reached. | 429 |
| `policy` | Authenticated, but a policy denies the operation. | 403 |
| `invalid` | Malformed input or failed validation. | 400 |
| `not_found` | Resource does not exist. | 404 |
| `conflict` | Conflicts with current state (duplicate, stale version). | 409 |

Errors without a `*Error` in their chain: `context.DeadlineExceeded` is `retryable` (`context.deadline_exceeded`), `context.Canceled` is `permanent` (`context.canceled`), anything else is `internal` (`internal.unknown`). `IsRetryable` is true only for `retryable`; `limit` errors are retried only after the limit resets, which the caller decides.

## Codes

Codes are part of the public contract: once released, a code never changes meaning. Format: lowercase, dot-separated, at least two segments, `<namespace>.<reason>`, each segment `[a-z][a-z0-9_]*`, at most 128 bytes. The namespace is usually the module name: `connector.rate_limited`, `auth.token_expired`, `store.sql.deadlock`.

There is no global registry. Each module declares its codes as exported values, lists them in its README, and checks them in a test with `faults.ValidateCode`.

Codes defined by this module: `internal.unknown`, `context.canceled`, `context.deadline_exceeded`, `faults.invalid_code`.

## Public and internal text

Only `Message` reaches clients, through `PublicMessage` and `NewProblem`; when it is empty a generic message for the category is used. `Detail`, `Attrs`, the cause and `Error()` are for logs only. Never put secrets in any field; use `redact` before building an error from untrusted or sensitive values.

## Example

```go
var ErrRateLimited = faults.New(faults.Limit, "connector.rate_limited", "The upstream rate limit was reached.")

func fetch(ctx context.Context) error {
	resp, err := client.Do(req)
	if err != nil {
		return faults.Wrap(err, faults.Retryable, "connector.unavailable", "The upstream service is unavailable.")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited.WithAttrs(slog.String("connector", "github"))
	}
	// ...
}

// In the API layer:
if err != nil {
	logger.Error("run failed", "err", err) // full detail, logs only
	p := faults.NewProblem(err)            // client-safe
	w.Header().Set("Content-Type", faults.ProblemContentType)
	w.WriteHeader(p.Status)
	json.NewEncoder(w).Encode(p)
}
```

## Non-goals

- Stack traces. Use the code, detail and attributes; traces belong to `obs`.
- A global, mutable code registry.
- Retry policy (`resilience`), redaction (`redact`) or HTTP handlers (`api`).
- Localised messages.
