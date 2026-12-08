# `httpx`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#22](https://github.com/yesoreyeram/waft/issues/22). This placeholder is replaced by the module's own README when it is implemented.

HTTP client with safety, reliability and observability built in.

## Scope

- Transport from `netguard`; per-host retry, circuit breaker, rate limit and bulkhead from `resilience`
- Honours `Retry-After` and rate-limit headers; separate connect, TLS, header and overall timeouts; response body size cap
- One span and one structured, redacted log line per request; request fingerprint for audit
- Record/replay hook for tests

## Facts

- **Module path:** `github.com/yesoreyeram/waft/httpx`
- **Depends on:** `faults`, `obs`, `redact`, `netguard`, `resilience`
- **License:** Apache-2.0
