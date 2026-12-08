#!/usr/bin/env bash
# Runs every fuzz target of one module, each in its own go test invocation
# (go test accepts only one -fuzz target at a time).
# Usage: scripts/fuzz.sh <module-dir> [fuzztime, default 30s]
set -euo pipefail
cd "$(dirname "$0")/.."

module="${1:?usage: scripts/fuzz.sh <module-dir> [fuzztime]}"
fuzztime="${2:-30s}"
[[ -f "$module/go.mod" ]] || { echo "not a module: $module"; exit 2; }

cd "$module"
# Capture first so a failing go test (a build error, say) stops the script;
# process substitution would hide its exit status.
listing="$(go test -list '^Fuzz' ./...)"
mapfile -t targets < <(grep '^Fuzz' <<<"$listing" || true)
if [[ ${#targets[@]} -eq 0 ]]; then
  echo "no fuzz targets in $module"; exit 0
fi
for t in "${targets[@]}"; do
  pkg="$(grep -rl --include='*_test.go' "^func $t(" . | head -1 | xargs dirname)"
  echo "==> $module: $t ($fuzztime)"
  go test -run='^$' -fuzz="^$t\$" -fuzztime="$fuzztime" "$pkg"
done
