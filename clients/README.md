# `clients`

> **Status: planned.** Layer 5 (State and interfaces).

Clients that put Waft inside other products. Each client is its own module and talks to Waft only through [`sdk-go`](../sdk-go) and the public API, never through engine internals.

## Planned

- [`grafana/`](grafana): Grafana data source plugin, the first and best client ([#49](https://github.com/yesoreyeram/waft/issues/49)).
