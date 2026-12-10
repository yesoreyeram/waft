# `tools/layercheck`

A command that enforces the layer rules of the workspace. A module may import only modules in lower layers, plus its own parent module (for example `extract/jq` may import `extract`). Layers are declared in `layers.json` at the repository root, and CI runs the check.

## When to use

- You add a module or an import and want to confirm it does not break the layer order.
- CI reports a layer violation and you need to see which import caused it.

## Example

From the repository root:

```sh
go run ./tools/layercheck
```

Every module in `go.work` must be listed in `layers.json`, unless it is listed under `tools`. Run the check before you push a change that adds an import between modules.

## Learn more

- [ADR 0001](../../docs/adr/0001-workspace-modules-and-layers.md) explains the layer model.
