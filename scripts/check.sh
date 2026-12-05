#!/usr/bin/env bash
# Runs every CI check locally, across all modules in the workspace.
# Usage: scripts/check.sh [fmt|vet|staticcheck|test|vuln|layers|tidy|all]
set -euo pipefail
cd "$(dirname "$0")/.."

step="${1:-all}"
mapfile -t modules < <(scripts/modules.sh)

run_fmt() {
  local out
  out="$(gofmt -l "${modules[@]}")"
  if [[ -n "$out" ]]; then
    echo "gofmt needed:"; echo "$out"; return 1
  fi
}

each() {
  for m in "${modules[@]}"; do
    echo "==> $m: $*"
    (cd "$m" && "$@")
  done
}

run_tidy() {
  for m in "${modules[@]}"; do
    (cd "$m" && cp go.mod /tmp/go.mod.bak && { [[ -f go.sum ]] && cp go.sum /tmp/go.sum.bak || rm -f /tmp/go.sum.bak; }
     go mod tidy
     if ! cmp -s go.mod /tmp/go.mod.bak || { [[ -f /tmp/go.sum.bak ]] && ! cmp -s go.sum /tmp/go.sum.bak; }; then
       echo "go mod tidy changed $m; run it and commit"; exit 1
     fi)
  done
}

case "$step" in
  fmt) run_fmt ;;
  vet) each go vet ./... ;;
  staticcheck) each staticcheck ./... ;;
  test) each go test -race -count=1 -coverprofile=coverage.out ./... ;;
  vuln) each govulncheck ./... ;;
  layers) go run ./tools/layercheck ;;
  tidy) run_tidy ;;
  all) run_fmt; each go vet ./...; go run ./tools/layercheck; each go test -race -count=1 ./... ;;
  *) echo "unknown step: $step"; exit 2 ;;
esac
