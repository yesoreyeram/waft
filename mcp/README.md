# `mcp`

> **Status: planned, not implemented yet.** Layer 5 (State and interfaces). Tracked in [#45](https://github.com/yesoreyeram/waft/issues/45). This placeholder is replaced by the module's own README when it is implemented.

MCP server for agents.

## Scope

- Tools: search catalog, describe connector, run query-mode workflow, propose action (never executes without approval)
- Resources for manifests and workflows; stdio and streamable HTTP
- Same authorization and audit as the API

## Facts

- **Module path:** `github.com/yesoreyeram/waft/mcp`
- **Depends on:** `engine`, `registry`, `policy`, `actions`, `github.com/modelcontextprotocol/go-sdk`
- **License:** AGPL-3.0
