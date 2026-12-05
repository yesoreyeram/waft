# obs

`github.com/yesoreyeram/waft/obs` gives every Waft module one set of observability conventions: structured logs with `log/slog`, OpenTelemetry traces and metrics, and the attribute names they share.

Layer 0: it imports no other Waft module.

## Purpose

- **Logging.** `NewLogger` builds a JSON or text `*slog.Logger`. Its handler adds the attributes carried by the context (run id, node id, tenant, caller, and anything added with `WithAttrs`) and the `trace_id` and `span_id` of the active span to every record. `NewContextHandler` adds the same behaviour to any `slog.Handler`.
- **Telemetry setup.** `Setup` builds a tracer provider and a meter provider with a service resource, a sampler and, when an endpoint is configured, OTLP/HTTP exporters. `Providers.Shutdown` flushes within the context deadline.
- **Spans.** `StartSpan` and `End` create and finish spans the same way everywhere. `End` records the error without its text (spans leave the process, so the message is the error code or "error", plus the Go type), sets the status, and adds `waft.error.code` and `waft.error.category` when the error has `ErrorCode() string` or `ErrorCategory() string` methods, which `faults.Error` provides. `SetResultStatus` records a frame's status and row count.
- **RED metrics.** `NewDependencyMetrics` records request count, error count and duration for calls to an outside dependency.
- **Conventions.** Attribute and metric names are constants in [`attrs.go`](attrs.go).

## Non-goals

- **No global state.** Nothing is registered with `otel.SetTracerProvider`, `otel.SetMeterProvider`, `slog.SetDefault` or the global propagator unless the caller calls `Providers.SetGlobal` (in Waft, only `server` does). Libraries take a `trace.Tracer`, `metric.Meter` or `*slog.Logger` as an argument.
- No log export over OTLP; logs go to a writer and are correlated with traces through `trace_id` and `span_id`.
- No automatic instrumentation of HTTP clients or servers; that belongs to `httpx` and `server`.
- No configuration parsing from environment variables; the `config` module fills `obs.Config`.
- No dependency on `faults`: error codes and categories are read through small local interfaces.

## Conventions

| Constant | Name | Meaning |
| --- | --- | --- |
| `AttrRunID` | `waft.run.id` | One execution of a workflow or query |
| `AttrNodeID` | `waft.node.id` | A node inside a workflow run |
| `AttrConnectorUID` | `waft.connector.uid` | Unique identifier of a connector |
| `AttrConnectorVersion` | `waft.connector.version` | Version of a connector manifest |
| `AttrOperation` | `waft.operation` | Connector operation or action name |
| `AttrTenant` | `waft.tenant` | Tenant the request runs for |
| `AttrCaller` | `waft.caller` | Identity that started the request (never a credential) |
| `AttrWorkflowUID` | `waft.workflow.uid` | Unique identifier of a workflow |
| `AttrWorkflowVersion` | `waft.workflow.version` | Version of a workflow |
| `AttrFrameStatus` | `waft.frame.status` | Result status of a frame, for example `partial` |
| `AttrFrameRows` | `waft.frame.rows` | Number of rows in a frame |
| `AttrErrorCode` | `waft.error.code` | Stable error code |
| `AttrErrorCategory` | `waft.error.category` | Error category, for example `retryable` |
| `AttrDependency` | `waft.dependency.name` | Outside dependency in RED metrics |
| `AttrTraceID` | `trace_id` | Hex trace id, on log records |
| `AttrSpanID` | `span_id` | Hex span id, on log records |

| Metric | Type | Unit | Attributes |
| --- | --- | --- | --- |
| `waft.dependency.requests` | counter | `{request}` | `waft.dependency.name`, caller-supplied |
| `waft.dependency.errors` | counter | `{error}` | as above, plus `waft.error.code`, `waft.error.category` when known |
| `waft.dependency.duration` | histogram | `s` | as requests; buckets from 5 ms to 60 s |

Rules:

- Use the constants, never string literals.
- Never put secrets in attribute values, log messages, span names or error messages.
- Keep metric attribute values to a small, fixed set (operation names, error codes), never ids such as run ids.
- Spans that succeed keep the `Unset` status; failed spans get `Error` through `End`.

## Example

```go
ctx := context.Background()
providers, err := obs.Setup(ctx, obs.Config{
	ServiceName:    "waft-server",
	ServiceVersion: "0.1.0",
	Endpoint:       "http://otel-collector:4318", // empty: export nothing
	Sampler:        obs.SamplerParentRatio,
	SampleRatio:    0.1,
})
if err != nil {
	return err
}
defer func() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = providers.Shutdown(ctx)
}()

logger := obs.NewLogger(obs.Options{Format: obs.FormatJSON})
tracer := providers.Tracer("github.com/yesoreyeram/waft/engine")
deps, err := obs.NewDependencyMetrics(providers.Meter("github.com/yesoreyeram/waft/httpx"), "github")
if err != nil {
	return err
}

ctx = obs.WithRunID(ctx, runID)
ctx, span := obs.StartSpan(ctx, tracer, "connector.query",
	attribute.String(obs.AttrConnectorUID, "github"))
start := time.Now()
frame, err := query(ctx)
deps.Record(ctx, time.Since(start), err, attribute.String(obs.AttrOperation, "listIssues"))
if err == nil {
	obs.SetResultStatus(span, frame.Status, frame.Rows)
}
obs.End(span, err)
// The record carries waft.run.id, trace_id and span_id.
logger.InfoContext(ctx, "query finished")
```

See `example_test.go` for runnable examples.

## Dependencies

| Module | Why |
| --- | --- |
| `go.opentelemetry.io/otel`, `otel/trace`, `otel/metric` | API for spans, metrics, attributes and propagation |
| `go.opentelemetry.io/otel/sdk`, `otel/sdk/metric` | Tracer and meter providers, samplers, resource |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp` | OTLP/HTTP trace export |
| `go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp` | OTLP/HTTP metric export |

Only the HTTP exporters are used: OTLP/HTTP works with every OpenTelemetry Collector and most vendors, goes through ordinary HTTP proxies and load balancers, and avoids a second transport to configure. A gRPC exporter can be added later, in a submodule, if a deployment needs it. Note that the trace HTTP exporter still links `google.golang.org/grpc` through its generated protobuf packages, so the binary-size saving is smaller than the import list suggests.

The OTLP exporters read `OTEL_EXPORTER_OTLP_*` environment variables for settings `Config` does not set (for example timeouts and compression). `Config` values always win. The resource is built only from `Config`; `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SERVICE_NAME` are ignored.

## License

Apache-2.0. See [LICENSE](LICENSE).
