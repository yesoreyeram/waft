#!/usr/bin/env bash
# Prints the directory of every module in go.work, one per line.
set -euo pipefail
go work edit -json | python3 -c 'import json,sys; [print(u["DiskPath"]) for u in json.load(sys.stdin).get("Use") or []]'
