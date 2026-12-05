# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: attribute and metric name constants (`waft.*`).
- `NewLogger` (JSON or text) and `NewContextHandler`, adding context attributes and trace and span ids to every log record.
- `WithAttrs`, `AttrsFrom`, `WithRunID`, `WithNodeID`, `WithTenant` and `WithCaller`.
- `Setup` building tracer and meter providers with a service resource, samplers and OTLP/HTTP exporters; `Providers` with `Tracer`, `Meter`, `ForceFlush`, `Shutdown` and an opt-in `SetGlobal`.
- `StartSpan`, `End`, `RecordError` and `SetResultStatus`.
- `DependencyMetrics` for request, error and duration metrics of outside dependencies.
- `FuzzOTLPURLs` fuzz test for the endpoint parser; `Setup` rejects endpoints with user info, a query (including an empty `?`) or a fragment.
