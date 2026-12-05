// Package obs gives every Waft module one set of observability conventions:
// structured logs with log/slog, OpenTelemetry traces and metrics, and the
// attribute names they share.
//
// # Logging
//
// [NewLogger] builds a JSON or text logger whose handler adds the attributes
// carried by the context ([WithAttrs], [WithRunID], [WithNodeID],
// [WithTenant], [WithCaller]) and the trace and span ids of the active span
// to every record. [NewContextHandler] adds the same behaviour to any
// slog.Handler.
//
// # Tracing and metrics
//
// [Setup] builds tracer and meter providers with a service resource, a
// sampler and, when an endpoint is configured, OTLP/HTTP exporters. Nothing
// is registered globally unless the caller calls [Providers.SetGlobal].
// [StartSpan], [End] and [SetResultStatus] create and finish spans
// consistently; [DependencyMetrics] records request, error and duration
// metrics for calls to outside dependencies.
//
// # Conventions
//
// Attribute names are constants such as [AttrRunID] and [AttrErrorCode].
// Use them in logs, spans and metrics instead of string literals. Never
// put secrets in attribute values, log messages or span names.
package obs
