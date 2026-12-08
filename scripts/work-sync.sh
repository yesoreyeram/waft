#!/usr/bin/env bash
# Regenerates go.work so it lists every module in the repository, sorted.
# Run it after adding or removing a module, or after a merge that touched
# go.work, then commit the result.
set -euo pipefail
cd "$(dirname "$0")/.."

{
  printf 'go 1.27\n\nuse (\n'
  find . -name go.mod -not -path './.git/*' -not -path './.claude/*' \
    -exec dirname {} \; | LC_ALL=C sort | sed 's|^|\t|'
  printf ')\n'
} > go.work
echo "go.work: $(grep -c $'^\t' go.work) modules"
