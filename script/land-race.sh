#!/usr/bin/env bash
# The land queue's "race" check (loom-land.json). It mirrors
# .github/workflows/race.yml: the whole suite under the race detector, which
# needs cgo and so a C compiler. A check's command carries no environment, so
# the script sets it, and falls back to clang where this host has no gcc.
# Runs from the check's checkout root.
set -euo pipefail

export CGO_ENABLED=1
if ! command -v gcc >/dev/null 2>&1 && command -v clang >/dev/null 2>&1; then
	export CC=clang
fi
exec go test -race -count=1 -timeout 30m ./...
