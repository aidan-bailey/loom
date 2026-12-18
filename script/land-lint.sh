#!/usr/bin/env bash
# The land queue's "lint" check (loom-land.json). It mirrors the formatting
# step of .github/workflows/lint.yml, plus go vet. golangci-lint, which that
# workflow pins at v1, is left to CI: the dev shell's v2 rejects the repo's
# .golangci.yml, so no version of it runs on loom's host (.claude/flow.toml's
# final gates are gofmt and go vet for the same reason).
# Runs from the check's checkout root.
set -euo pipefail

unformatted=$(git ls-files '*.go' | grep -v '^vendor/' | xargs gofmt -l || true)
if [ -n "$unformatted" ]; then
	echo "The following files are not formatted correctly:"
	echo "$unformatted"
	exit 1
fi
CGO_ENABLED=0 go vet ./...
