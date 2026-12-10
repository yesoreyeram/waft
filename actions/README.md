# `actions`

> **Status: planned.** Layer 4. Tracked in [#41](https://github.com/yesoreyeram/waft/issues/41).

Safe writes: actions that change external systems, with approval rules, dry runs, idempotency keys and compensating steps. Every state change is audited.

## When to use

- A workflow must send, create or change something in a source system.
- Writes need approval or a dry run before they happen.

## Example

No example yet: the API is not implemented. An example will be added with the first release of this package.
