# `licenses`

Full texts of the two licenses used in this repository.

- [`Apache-2.0.txt`](Apache-2.0.txt) covers the specifications under `spec/`, the layer 0 to 2 libraries and `sdk-go`. These are the parts other projects are expected to embed.
- [`AGPL-3.0.txt`](AGPL-3.0.txt) covers the engine, server and other layer 3 to 5 modules.

Each module states its license in its own `LICENSE` file. The split and its reasons are recorded in [ADR 0001](../docs/adr/0001-workspace-modules-and-layers.md).
