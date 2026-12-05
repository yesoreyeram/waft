# ADR 0001: Go workspace, one module per library, and layers

- Status: accepted
- Date: 2026-12-05

## Context

Waft starts as a set of small, independent Go libraries that are later composed into a connector runtime, a workflow engine and several interfaces. Each library should be usable on its own, keep its dependencies isolated, and be released on its own schedule.

## Decision

1. **Go workspace.** The repository root has a `go.work` file (Go 1.27) listing every module.
2. **One module per library.** Module path `github.com/yesoreyeram/waft/<name>`. Optional heavy dependencies get their own submodule (for example `extract/jq`).
3. **Layers.** Every module has a layer from 0 (foundation) to 5 (interfaces), declared in `layers.json`. A module may import only modules in lower layers, and a submodule may import its parent. `tools/layercheck` enforces the rule in CI using `go list -deps -test`.
4. **Independent versions.** Modules are tagged `<name>/vX.Y.Z`. Lower layers are released first; dependants then update their `require` lines.
5. **Development in workspace mode.** CI builds and tests in workspace mode, so unreleased changes across modules can land together.
6. **Local replace directives for siblings.** `go mod tidy` ignores `go.work`, so a module that imports a sibling module also declares `replace github.com/yesoreyeram/waft/<sibling> => ../<sibling>` (relative path) and requires the sibling's latest tag, or `v0.0.0-00010101000000-000000000000` before the sibling's first release. Replace directives only apply when the module is the main module, so consumers of a released module are unaffected; the release process updates the `require` versions to real tags.
7. **Licences per module.** Specifications, layer 0 to 2 libraries and `sdk-go` use Apache-2.0. Layer 3 to 5 modules (engine and server) use AGPL-3.0. Each module carries its own `LICENSE` file.

## Consequences

- Dependencies stay isolated: importing `frame` never pulls in jq, OpenTelemetry or a database driver.
- Cross-module changes need care at release time; the release order follows the layers.
- New modules must be added to both `go.work` and `layers.json`; CI fails otherwise.
