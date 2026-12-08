# `tools`

Repository tooling written in Go. Tools are modules like any other but are not published as libraries, and are listed under `tools` in [`layers.json`](../layers.json).

- [`layercheck/`](layercheck) enforces the layer rules. A module may import only modules in lower layers, and a submodule may import its parent. Every module in `go.work` must be declared in `layers.json`. CI runs it through `scripts/check.sh layers`.
