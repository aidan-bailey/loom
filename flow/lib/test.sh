#!/usr/bin/env bash
# lib/test.sh — loom's gate for flow's tools: every unit test in lib/, the
# agent lint, then the upstream tests of loom's superpowers copy that still
# apply (its SDD and executing-plans helper scripts, the shell snippets its
# worktree and finishing skills give an agent, and its companion server,
# which needs node and its ws dependency: SKIPPED without them). CI runs it
# (.github/workflows/flow.yml), with the companion's dependency installed; run
# it after changing flow/.

set -uo pipefail
# No __pycache__ in the worktree: loom's diff probe would give it index entries.
export PYTHONDONTWRITEBYTECODE=1

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$here" || exit 2
shopt -s nullglob
tests=(*_test.py)
if (( ${#tests[@]} == 0 )); then
  echo "FAIL [tests] no *_test.py in $here" >&2
  exit 1
fi
status=0
python3 -m unittest -q "${tests[@]}" || status=1
bash "$here/check-agents.sh" || status=1

# Each upstream test's output is kept and its tail shown when it fails, so a
# CI failure says why without a rerun.
sp="$here/../superpowers/tests"
out="$(mktemp)"
trap 'rm -f "$out"' EXIT
failed() {
  echo "FAIL [superpowers] $1" >&2
  tail -n 40 "$out" | sed 's/^/  | /' >&2
  status=1
}
for script in "$sp"/claude-code/test-sdd-workspace.sh "$sp"/claude-code/test-executing-plans-scripts.sh \
  "$sp"/claude-code/test-worktree-finishing-mechanics.sh; do
  bash "$script" >"$out" 2>&1 || failed "$script"
done
companion="$sp/brainstorm-server"
if command -v node >/dev/null && [[ -d "$companion/node_modules/ws" ]]; then
  # The default-branding tests expect telemetry on; a loom session sets
  # CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC, which turns it off.
  (cd "$companion" && env -u CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC -u DISABLE_TELEMETRY -u SUPERPOWERS_DISABLE_TELEMETRY npm test) >"$out" 2>&1 \
    || failed "companion tests (cd $companion && npm test)"
else
  echo "SKIPPED [companion] needs node and its ws dependency (npm ci in flow/superpowers/tests/brainstorm-server)"
fi
exit "$status"
