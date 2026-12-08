#!/usr/bin/env bash
# Runs every fuzz target of one module, each in its own go test invocation
# (go test accepts only one -fuzz target at a time). Targets are discovered
# per package, so two packages may define fuzz targets with the same name.
# Usage: scripts/fuzz.sh <module-dir> [fuzztime, default 30s]
set -euo pipefail
cd "$(dirname "$0")/.."

module="${1:?usage: scripts/fuzz.sh <module-dir> [fuzztime]}"
fuzztime="${2:-30s}"
[[ -f "$module/go.mod" ]] || { echo "not a module: $module"; exit 2; }

cd "$module"
# Capture each listing first so a failing go command (a build error, say)
# stops the script; process substitution would hide its exit status.
pkgs="$(go list ./...)"
count=0
while IFS= read -r pkg; do
  [[ -n "$pkg" ]] || continue
  listing="$(go test -list '^Fuzz' "$pkg" </dev/null)"
  while IFS= read -r t; do
    echo "==> $pkg: $t ($fuzztime)"
    go test -run='^$' -fuzz="^$t\$" -fuzztime="$fuzztime" "$pkg" </dev/null
    count=$((count + 1))
  done < <(grep '^Fuzz' <<<"$listing" || true)
done <<<"$pkgs"
[[ $count -gt 0 ]] || echo "no fuzz targets in $module"
