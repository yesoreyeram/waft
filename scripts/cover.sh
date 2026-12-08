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
go test -count=1 -coverprofile="$profile" ./... >/dev/null
go tool cover -func="$profile"
