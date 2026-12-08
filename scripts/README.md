# `scripts`

Developer and CI scripts. CI runs the same scripts. To reproduce every CI job locally, run `check.sh all` plus the `staticcheck`, `tidy` and `vuln` steps: `all` leaves those three out.

## Scripts

- **`check.sh <step>`** runs one step across every module in `go.work`:
  - `fmt`: gofmt
  - `vet`
  - `staticcheck`
  - `test`: `-race`, with coverage
  - `vuln`: govulncheck
  - `layers`: [`tools/layercheck`](../tools/layercheck)
  - `tidy`
  - `all`: fmt, vet, layers and tests (not staticcheck, tidy or vuln)
- **`modules.sh`** prints the directory of every module listed in `go.work`, one per line. The other scripts use it.

## Usage

```sh
scripts/check.sh all
scripts/check.sh staticcheck   # needs staticcheck on PATH
```

Use Go 1.27 (`GOTOOLCHAIN=go1.27.4`).
