# `discover`

> **Status: planned, not implemented yet.** Layer 3 (Connector runtime). Tracked in [#34](https://github.com/yesoreyeram/waft/issues/34). This placeholder is replaced by the module's own README when it is implemented.

Draft manifests from specs and well-known endpoints.

## Scope

- OpenAPI 3.x and GraphQL introspection to a draft manifest
- Well-known probes (RFC 9727 api-catalog, RFC 9728 protected resource, MCP server card, llms.txt, common OpenAPI paths), each response checked against its schema
- HAR import
- Every claim carries its basis (detected, discovered, declared), evidence and `verifiedAt`; probes only downgrade claims; all fetching through `httpx`

## Facts

- **Module path:** `github.com/yesoreyeram/waft/discover`
- **Depends on:** `manifest`, `httpx`, `github.com/getkin/kin-openapi`
- **License:** AGPL-3.0
