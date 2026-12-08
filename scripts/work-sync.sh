#!/usr/bin/env bash
# Keeps go.work listing every module in the repository, sorted.
#   scripts/work-sync.sh          rewrite go.work (after adding or removing a module)
#   scripts/work-sync.sh --check  read-only: fail if go.work is out of date
set -euo pipefail
cd "$(dirname "$0")/.."

want="$(
  printf 'go 1.27\n\nuse (\n'
  find . -name go.mod -not -path './.git/*' -not -path './.claude/*' \
    -exec dirname {} \; | LC_ALL=C sort | sed 's|^|\t|'
  printf ')\n'
)"

case "${1:-}" in
  --check)
    if ! diff -u go.work <(printf '%s\n' "$want"); then
      echo "go.work is out of date: run 'mise run work:sync' (or scripts/work-sync.sh) and commit it"
      exit 1
    fi
    ;;
  "")
    printf '%s\n' "$want" > go.work
    echo "go.work: $(grep -c $'^\t' go.work) modules"
    ;;
  *) echo "usage: scripts/work-sync.sh [--check]"; exit 2 ;;
esac
