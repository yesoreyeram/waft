# `redact`

Removes secrets and personal data from text, log attributes, HTTP headers, URLs and error messages before they leave the process. Rules name sensitive keys (`password`, `token`, `authorization`) and patterns that match sensitive values inside free text.

## When to use

- You log requests, errors or configuration and must not leak credentials or personal data.
- You send an error or a header to a client or to a log sink.
- You want the same masking rules applied to every output in a service.

## Example

```go
r, err := redact.New(redact.DefaultRules())
if err != nil {
	return err
}

fmt.Println(r.String("login failed for alice@example.com: password=hunter2"))
// login failed for [redacted]: password=[redacted]

h := http.Header{"Authorization": {"Basic dXNlcjpwYXNz"}}
fmt.Println(r.Header(h).Get("Authorization")) // [redacted]

logger := slog.New(redact.NewHandler(slog.NewJSONHandler(os.Stdout, nil), r))
logger.Info("calling api", "api_key", "k-123") // api_key is masked
```

Add your own rules by appending a `redact.KeyRule` or `redact.PatternRule` to `redact.DefaultRules()` before calling `redact.New`.

## Learn more

- `go doc github.com/yesoreyeram/waft/redact` for the rule types and classes.
