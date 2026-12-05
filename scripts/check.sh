#!/usr/bin/env bash
# Runs every CI check locally, across all modules in the workspace.
# Usage: scripts/check.sh [fmt|vet|staticcheck|test|vuln|layers|tidy|all]
set -euo pipefail
cd "$(dirname "$0")/.."

step="${1:-all}"
# Capture the list first so a failure in modules.sh stops the script
# (process substitution would hide it).
module_list="$(scripts/modules.sh)"
mapfile -t modules <<<"$module_list"
if [[ ${#modules[@]} -eq 0 || -z "${modules[0]}" ]]; then
  echo "no modules found in go.work"; exit 1
fi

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
  # go mod tidy ignores go.work; sibling modules resolve through the local
  # replace directives that ADR 0001 requires.
  for m in "${modules[@]}"; do
    echo "==> $m: go mod tidy -diff"
    (cd "$m" && go mod tidy -diff)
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
