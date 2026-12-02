# Upstream

Loom's copy of superpowers, specialised for Claude Code. Design:
[`docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md`](../../docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md).

- Upstream: https://github.com/obra/superpowers
- Version: v7.0.2, commit `22f0b463e7a5e579904dd6211a520321035526f7`
- Prefix: `flow/superpowers`, a squashed `git subtree`

## Taking a release

```
git subtree pull --prefix=flow/superpowers https://github.com/obra/superpowers <tag> --squash
```

Keep each file deleted below deleted (a conflict on one is upstream changing it: `git rm` it again), then
check every specialisation below against what upstream changed, update the version above, and follow
`docs/claude/updating-superpowers.md`.

## Specialisations

Each change loom made to upstream, with the spec section that asks for it.

1. **The other harnesses are gone (spec §2).** Deleted: the `.codex-plugin`, `.cursor-plugin`,
   `.devin-plugin`, `.kimi-plugin`, `.muse-plugin`, `.antigravity-plugin`, `.hermes-plugin`, `.opencode`, `.pi`
   and `.agents` dirs; `gemini-extension.json`, `GEMINI.md`, `index.js`, `package.json`, `.version-bump.json`,
   `.claude-plugin/marketplace.json`, `hooks/hooks-cursor.json`, `hooks/run-hook.cmd`; the six non-Claude
   `skills/using-superpowers/references/*-tools.md`; upstream's project files (`AGENTS.md`, `.github/`,
   `CODE_OF_CONDUCT.md`, `.pre-commit-config.yaml`, `assets/`, `scripts/`, `docs/`); every test but
   `tests/brainstorm-server/` (less `windows-lifecycle.test.sh`) and `tests/claude-code/test-sdd-workspace.sh`
   and `test-executing-plans-scripts.sh`. `hooks/hooks.json` runs `bash` on `session-start`, which emits
   Claude Code's output only. `using-superpowers`' platform list became a pointer to `claude-code-tools.md`;
   `writing-skills` and `executing-plans` lost their links to the removed references. The companion
   (`server.cjs`) reads its version from `.claude-plugin/plugin.json` instead of the Codex manifest, and
   `branding.test.js` follows.
2. **The companion's stop tests run on Nix (loom's tests).** `tests/brainstorm-server/stop-server.test.sh`'s
   three impostor processes sleep in node instead of a renamed `sleep(1)`, which a multicall coreutils runs as
   the program its argv[0] names and so exits at once.
