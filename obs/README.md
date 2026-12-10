# `obs`

Observability conventions for every Waft module: structured logs with `log/slog`, OpenTelemetry traces and metrics, and the attribute names they share. Log records pick up the run, node and tenant values from the context automatically, along with the trace and span ids of the active span.

## When to use

- You start a service or tool and want one logger that writes JSON and carries the run id on every line.
- You want a span around a connector call, with its result status recorded.
- You want per-dependency request and error metrics with the same names everywhere.

## Example

```go
logger := obs.NewLogger(obs.Options{
	Format: obs.FormatJSON,
	Level:  slog.LevelInfo,
})

ctx := obs.WithRunID(context.Background(), "run-42")
ctx = obs.WithTenant(ctx, "acme")
logger.InfoContext(ctx, "query started") // carries waft.run.id and waft.tenant

providers, err := obs.Setup(ctx, obs.Config{
	ServiceName: "waft-server",
	Endpoint:    "http://localhost:4318", // empty means no network export
})
if err != nil {
	return err
}

tracer := providers.Tracer("connectors")
ctx, span := obs.StartSpan(ctx, tracer, "connector.query")
rows, err := runQuery(ctx)
if err == nil {
	obs.SetResultStatus(span, "complete", rows) // only a successful run is complete
}
obs.End(span, err) // records the error on the span

// A short-lived tool must shut down before it exits, or batched spans are lost.
shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
_ = providers.Shutdown(shutdownCtx)
```

Run, tenant and other context values from `WithRunID`, `WithTenant` and the rest are added to **log records**. Spans carry only the attributes you pass to `StartSpan`, so add the run id to a span explicitly if you need it there.

## Learn more

- `go doc github.com/yesoreyeram/waft/obs` for the attribute names and metric names.
