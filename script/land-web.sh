#!/usr/bin/env bash
# The land queue's "web" check (loom-land.json). It mirrors
# .github/workflows/web.yml: pnpm's frozen install, the app's checks, a bundle
# that matches its source, and every route rendered at the phone and both
# desktop sizes. Needs pnpm, node, go and a Chrome on PATH. Runs from the
# check's checkout root.
set -euo pipefail

pnpm -C internal/web/ui install --frozen-lockfile
pnpm -C internal/web/ui run check
pnpm -C internal/web/ui run dist:check
for device in iphone15 desktop desktop-narrow; do
	CGO_ENABLED=0 go run ./tools/webshot -app next -device "$device" -out "$(mktemp -d)"
done
