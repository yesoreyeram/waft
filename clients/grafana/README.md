# `clients/grafana`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#49](https://github.com/yesoreyeram/waft/issues/49). This placeholder is replaced by the module's own README when it is implemented.

Grafana data source plugin: the first and best client.

## Scope

- Backend plugin and query editor; frame to Grafana `data.Frame` with nullable mapping
- Maps Grafana users to Waft callers; health check; alerting treats `partial` as an error
- Importers for Infinity queries and dashboard transformations

## Facts

- **Module path:** `github.com/yesoreyeram/waft/clients/grafana`
- **Depends on:** `sdk-go`, `frame`, `github.com/grafana/grafana-plugin-sdk-go`
- **License:** AGPL-3.0
