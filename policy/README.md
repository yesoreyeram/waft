# `policy`

> **Status: planned, not implemented yet.** Layer 4 (Workflow engine). Tracked in [#40](https://github.com/yesoreyeram/waft/issues/40). This placeholder is replaced by the module's own README when it is implemented.

Authorization and data policy.

## Scope

- Caller identity model: user, service, agent acting for a user
- Results limited to the intersection of the caller's permissions across sources
- RBAC plus attribute rules in CEL; classification rules (block or mask fields per destination); quotas per tenant
- Approval requirements for actions; every decision explained and sent to `audit`

## Facts

- **Module path:** `github.com/yesoreyeram/waft/policy`
- **Depends on:** `frame`, `audit`, `faults`, `github.com/google/cel-go`
- **License:** AGPL-3.0
