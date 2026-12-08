#!/usr/bin/env bash
# Prints the per-function coverage summary of one module.
# Usage: scripts/cover.sh <module-dir>
set -euo pipefail
cd "$(dirname "$0")/.."

module="${1:?usage: scripts/cover.sh <module-dir>}"
[[ -f "$module/go.mod" ]] || { echo "not a module: $module"; exit 2; }

cd "$module"
profile="$(mktemp)"
trap 'rm -f "$profile"' EXIT
# Keep the test output: on a failure it is the only diagnostic. On success,
# go test prints one line per package, which is short.
go test -count=1 -coverprofile="$profile" ./...
go tool cover -func="$profile"
