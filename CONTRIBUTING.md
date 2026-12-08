# Contributing to Waft

Thank you for helping. This guide is short on purpose: read it fully before your first change.

## Design principles

### Code
1. **Readable and simple first.** Prefer the obvious solution. Standard library first; every outside dependency is justified in the pull request.
2. **Small interfaces, defined by the consumer.** Compose small pieces instead of building deep hierarchies.
3. **Explicit dependencies.** Pass them through constructors. No global state, no `init()` side effects, no reflection-based wiring.
4. **Immutable values** where possible (frames, plans, manifests). Share by passing values, not by locking.
5. **`context.Context`** on everything that does I/O. Every operation can be cancelled and has a deadline.
6. **Errors are values** with stable codes (the `faults` module). Wrap with `%w`. Never leak internals or secrets in errors.

### System
7. **Secure by default:** least privilege, deny-by-default egress, read-only data access, secrets never logged, defense in depth.
8. **Observable by default:** structured logs (`slog`), OpenTelemetry traces and metrics with the `obs` conventions.
9. **Auditable:** sensitive reads, policy decisions, approvals and writes produce append-only audit events.
10. **Reliable:** bounded resources everywhere (rows, bytes, pages, retries, concurrency, buffers), timeouts, retries with jitter and budgets, circuit breakers, backpressure. Partial results are flagged, never hidden.
11. **Idempotent and durable writes:** idempotency keys, checkpoints, compensating steps.
12. **Extensible through interfaces;** optional heavy dependencies live in their own modules.
13. **Testable:** pure functions where possible, injectable clocks, record/replay for HTTP, shared contract tests for interface implementations.
14. **Maintainable:** semantic versioning per module, ADRs for decisions, deprecation before removal.
15. **12-factor configuration:** typed config, environment overrides, validation at start-up, fail fast.

## Workspace rules

- One Go module per library, listed in `go.work`, module path `github.com/yesoreyeram/waft/<name>`, `go 1.27`.
- Declare the module's layer in `layers.json`. A module may import only lower layers (and a submodule its parent). `scripts/check.sh layers` enforces this.
- A module that imports a sibling module adds `replace github.com/yesoreyeram/waft/<sibling> => ../<sibling>` to its `go.mod`, so `go mod tidy` works before the sibling is released (ADR 0001).
- Each module has `README.md` (purpose, non-goals, example), `CHANGELOG.md` and `LICENSE`.

## Definition of done for a module change

- Godoc on every exported identifier and at least one runnable `Example`.
- Table-driven tests; `go test -race` passes; coverage at least 80% including error paths.
- Fuzz tests for every parser or decoder.
- `mise run check` passes (or, without mise, `scripts/check.sh all` plus `staticcheck` and `govulncheck`).
- No secrets in logs, spans, errors or fixtures.

## Pull requests

- One logical change per pull request, linked to its issue (`Closes #123`).
- Conventional commit titles: `frame: add nullable types`, `ci: run govulncheck`.
- Squash merge once CI passes and review comments are resolved.

## Releasing a module

Tag the module directory: `git tag frame/v0.1.0 && git push origin frame/v0.1.0`. Release lower layers first, then update the `require` lines of modules that depend on them.
