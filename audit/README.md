# `audit`

> **Status: planned, not implemented yet.** Layer 1 (Platform services). Tracked in [#21](https://github.com/yesoreyeram/waft/issues/21). This placeholder is replaced by the module's own README when it is implemented.

Append-only, tamper-evident audit trail.

## Scope

- Event schema: id, time, actor (user, service, agent on behalf of a user), action, resource, outcome, reason, policy decision, trace id, run id, request fingerprint
- Hash chain over events, plus a verifier tool that detects gaps or edits
- `Sink` interface: JSONL file with rotation, stdout, OTLP logs; bounded buffer with fail-closed option (audit is never silently dropped)
- Redaction applied before write

## Facts

- **Module path:** `github.com/yesoreyeram/waft/audit`
- **Depends on:** `faults`, `obs`, `redact`
- **License:** Apache-2.0
