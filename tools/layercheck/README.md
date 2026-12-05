# layercheck

Enforces the Waft layer rule (see [ADR 0001](../../docs/adr/0001-workspace-modules-and-layers.md)): a module may import only modules in lower layers, and a submodule may import its parent.

```sh
go run ./tools/layercheck   # from the repository root
```
