# ADR 0004: JSONata library for `extract/jsonata`

- Status: proposed
- Date: 2026-12-13

## Context

`extract/jsonata` (#27) runs a JSONata expression on a payload and turns the result into a frame. Manifests use it as the default for nested JSON, since JSONata can select, filter and reshape without a path syntax of our own. Dropping the built-in path syntax in `extract` (see the `extract` README, "Nested values") left this module as the only way to read nested fields.

Two Go implementations exist on the module proxy:

- **`github.com/blues/jsonata-go` v1.5.4** (MIT, 2021). No dependencies beyond the standard library. Documented as feature parity with jsonata-js 1.5.4.
- **`github.com/xiatechs/jsonata-go` v1.8.4** (2023, a fork). Depends on `goccy/go-json`, `shopspring/decimal` and `testify`. Newer feature set; not evaluated further here.

Constraints from this repository: each module carries its own dependencies, so a small graph matters (ADR 0001); `extract` promises immutable extractors that are safe for concurrent use; a limit must bound the work, not just the output.

Evaluation of blues v1.5.4 found three properties that shape this decision:

1. **Shared state during evaluation.** `evalFunctionCall` sets the name on built-in callables in place (`callable.go`). Two evaluations at the same time race, even on different compiled expressions. Reproduced under `go test -race`.
2. **No cancellation.** `Expr.Eval` takes no context and has no step or time limit.
3. **Package-level registry.** Custom functions are registered globally, so a per-expression sandbox is not possible.

The fork was not tested for the first property, so it is not known whether it avoids it.

## Decision

1. Use `github.com/blues/jsonata-go` v1.5.4, pinned.
2. Serialize evaluations in the process with a one-slot semaphore. The timeout covers the wait for the slot.
3. Enforce the time limit by abandoning the evaluation, not stopping it. The slot is held until the library returns.
4. Pass results to `extract.NewNDJSON`, so typing, Strict/Lenient handling and frame limits are the same as for every other extractor.
5. Before switching to the fork, or any other library, test it for concurrent evaluation under `-race` and for a way to stop a runaway evaluation. A switch needs a new ADR.

## Consequences

- Easier: a small dependency graph; conformance is documented; all extractors share one record stage.
- Harder: extraction throughput is one expression at a time per process. A runaway expression delays other JSONata extraction in the process until it returns, and the process needs a CPU limit when expressions are untrusted.
- Must do: run JSONata-heavy jobs in their own process if throughput matters; track `jsonata-go` releases and the JSONata changelog for conformance gaps; add a stopping mechanism if the library gains one or the fork proves better.
