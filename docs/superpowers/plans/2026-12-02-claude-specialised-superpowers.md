# Claude-Specialised Superpowers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship a Claude Code-specialised copy of superpowers 7.0.2 inside loom, loaded with flow, and apply the fourteen specialisations without changing what the skills do.

**Architecture:** Upstream comes in as a squashed git subtree at `flow/superpowers/`; `flow.Write` embeds its runtime parts and writes them into each flow launch's root, and `prepareHooks` adds a second `--plugin-dir` (Claude replaces an installed `superpowers` with it). Part 1 (Tasks 1–4) is the copy, behaving as upstream minus the other harnesses; part 2 (Tasks 5–7) is the specialisations. Tests live in `flow/superpowers_test.go` (Go), `flow/lib/test.sh` (upstream's script and companion tests) and `session/`.

**Tech Stack:** Go (embed, testify), bash, Markdown skills and agents, node for the companion's tests, GitHub Actions.

**Spec:** `docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md`

## Global Constraints

- Upstream: `https://github.com/obra/superpowers`, tag `v7.0.2`, commit `22f0b463e7a5e579904dd6211a520321035526f7`, at prefix `flow/superpowers`, squashed.
- No behaviour change: every gate, cap, stop condition, ledger line, review seat and menu stays; a rule that moves (into an agent, a `references/` file, a hook) moves whole. Upstream's wording stays everywhere a specialisation doesn't need to change it.
- The plugin's name stays `superpowers`; loom changes no plugin setting (spec §1.5).
- No SKILL.md over 20,000 characters (runes); `subagent-driven-development/SKILL.md` and `executing-plans/SKILL.md` at 16,000 or fewer by the end of Task 6.
- No skill that runs in the main session sets `model` or `effort`.
- Agent pins (owner, 2026-12-02): implementer sonnet/high; task-reviewer sonnet/high; re-reviewer sonnet/high; code-reviewer opus/high; builder-check sonnet/high; sdd-controller sonnet/high. Tools as spec §3's table; no agent but sdd-controller has `Agent`; none has `hooks:`, `mcpServers` or `permissionMode`.
- Model tiers by name: cheap = `haiku`, standard = `sonnet`, most capable = `opus`.
- Every specialisation is listed in `flow/superpowers/UPSTREAM.md` in the commit that makes it.
- Heavy commands (Go tests, vet) run through the work queue: `loom job run -d "<what>" -- env CGO_ENABLED=0 go test <pkgs>`. Never run loom itself.
- Commit by path (`git add <paths>`, `git commit -- <paths>`), conventional commits scoped `flow` (several scopes joined with commas), ending with the attribution line.
- After changing anything under `flow/`, `bash flow/lib/test.sh` passes; Go files gofmt-clean (`gofmt -l` on the changed files).

## Review Focus

1. The session-start hook run with no `git` on `PATH` (upstream's #43127 startup case): the bootstrap is still injected and no ledger line or error appears. Test in Task 6.
2. The session-start hook in a project directory that is not a git repository: no ledger lines, exit 0, bootstrap as usual. Test in Task 6.
3. A ledger whose first line doesn't name a plan (a stray or older-format file): it is still listed, with the plan given as unnamed, rather than skipped or crashing the hook. Test in Task 6.
4. A shipped file naming a removed or moved file in backticks or prose (not a Markdown link), which the link test can't see: no shipped file mentions any removed file's name. Test in Task 3, extended in Tasks 5 and 7.
5. A skill dispatching one of the new agents by its bare name, which another plugin also uses (`feature-dev:code-reviewer`, `pr-review-toolkit:code-reviewer`): every dispatch of a superpowers agent names it `superpowers:<name>`. Test in Task 5.

## Where the plan departs from the spec's means

- The agent checks are a Go test (`TestSuperpowers_AgentsCarryTheirPins`, Task 5), not an extension of `flow/lib/check-agents.sh`: that lint enforces flow-only rules (preloads named `flow:<name>`, a required `cacheTtl`, every unpreloaded skill disabling model invocation) that superpowers' agents and model-invoked skills would all fail.
- The real-Claude test (Task 3) runs against the default account and skips when it enables no `superpowers@*`, rather than building a temp account with an installed marketplace plugin, which would need a network install inside the test.
- `hooks/run-hook.cmd` (the Windows polyglot) is deleted and `hooks.json` runs `bash` on `session-start` directly, under spec §2's "the Windows workarounds go".

---

## Part 1 — the copy in loom

### Task 1: Bring upstream in and remove the other harnesses

**Files:**
- Create (subtree): `flow/superpowers/**`
- Delete under `flow/superpowers/`: `.codex-plugin/`, `.cursor-plugin/`, `.devin-plugin/`, `.kimi-plugin/`, `.muse-plugin/`, `.antigravity-plugin/`, `.hermes-plugin/`, `.opencode/`, `.pi/`, `.agents/`, `gemini-extension.json`, `GEMINI.md`, `index.js`, `package.json`, `.claude-plugin/marketplace.json`, `hooks/hooks-cursor.json`, `hooks/run-hook.cmd`, `skills/using-superpowers/references/{codex,gemini,pi,antigravity,hermes,muse}-tools.md`, `AGENTS.md`, `.github/`, `CODE_OF_CONDUCT.md`, `.pre-commit-config.yaml`, `assets/`, `scripts/`, `docs/`, and `tests/` except `tests/brainstorm-server/` (minus `windows-lifecycle.test.sh`), `tests/claude-code/test-sdd-workspace.sh`, `tests/claude-code/test-executing-plans-scripts.sh`
- Modify: `flow/superpowers/hooks/hooks.json`, `flow/superpowers/hooks/session-start`, `flow/superpowers/skills/using-superpowers/SKILL.md`, `flow/superpowers/skills/writing-skills/SKILL.md`, `flow/superpowers/skills/executing-plans/SKILL.md`
- Create: `flow/superpowers/UPSTREAM.md`
- Modify: `NOTICE.md`, `tools/claudemd/lint.go`
- Test: `tools/claudemd/lint_test.go`

**Interfaces:**
- Produces: the tree at `flow/superpowers/` that Task 2 embeds; `vendored` (a `[]string` of repo-relative dirs in `tools/claudemd/lint.go`, holding `"flow/superpowers"`) that `findDocs` skips.

- [ ] **Step 1: Import upstream**

Run: `git subtree add --prefix=flow/superpowers https://github.com/obra/superpowers v7.0.2 --squash`
Expected: a squash commit and a merge commit; `flow/superpowers/.claude-plugin/plugin.json` shows `"version": "7.0.2"`.

- [ ] **Step 2: Write the failing lint test**

`TestFindDocs_SkipsVendoredTrees` in `tools/claudemd/lint_test.go`: a `t.TempDir()` tree with `pkg/README.md`, `flow/superpowers/README.md` and `flow/superpowers/tests/README.md`; `findDocs(root)` returns `pkg/README.md` in `readmes` and neither superpowers file.

- [ ] **Step 3: Run it to see it fail**

Run: `loom job run -d "claudemd vendored skip, red" -- env CGO_ENABLED=0 go test ./tools/claudemd/ -run TestFindDocs_SkipsVendoredTrees`
Expected: FAIL (the superpowers READMEs are returned).

- [ ] **Step 4: Skip vendored trees in `findDocs`**

Add `var vendored = []string{"flow/superpowers"}` with a comment (third-party, linted upstream); `findDocs`' callback returns early for a `rel` equal to or under an entry. Update `ours`' comment to point at it.

- [ ] **Step 5: Run it to see it pass**

Run: `loom job run -d "claudemd vendored skip, green" -- env CGO_ENABLED=0 go test ./tools/claudemd/`
Expected: PASS, including `TestRepo_ClaudeMDStructure`'s package if it lives there (otherwise run it where `git grep -n 'func TestRepo_ClaudeMDStructure'` puts it).

- [ ] **Step 6: Delete the other harnesses and upstream's project files** (the Files list), with `git rm -r`.

- [ ] **Step 7: Make the hook Claude-only**

`hooks.json`: matcher unchanged (`startup|clear|compact`); one command `bash "${CLAUDE_PLUGIN_ROOT}/hooks/session-start"`, no `powershell`, keep `"async": false`. `session-start`: keep reading using-superpowers and the JSON escaping; emit only `{"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": "..."}}`; drop the Cursor, Copilot and Muse branches and the comments about Windows and fork costs.

- [ ] **Step 8: Fix the text that named removed files**

`using-superpowers/SKILL.md`: replace the "Platform Adaptation" section with one line: Claude Code notes are in `references/claude-code-tools.md`. `writing-skills/SKILL.md:12`: keep "`~/.claude/skills/`" and drop the codex/gemini links and the cross-runtime alias sentence. `executing-plans/SKILL.md`: the "When to Use" bullet's "(see the per-platform references in `../using-superpowers/references/`)" goes; the bullet otherwise stays (Task 6 removes the no-subagent branches).

- [ ] **Step 9: Verify the kept upstream pieces**

Run: `bash flow/superpowers/tests/claude-code/test-sdd-workspace.sh && bash flow/superpowers/tests/claude-code/test-executing-plans-scripts.sh`
Expected: both end with no `[FAIL]` and exit 0.
Run: `echo '{"source":"startup"}' | CLAUDE_PLUGIN_ROOT=$PWD/flow/superpowers bash flow/superpowers/hooks/session-start | python3 -I -c 'import json,sys; d=json.load(sys.stdin); print("You have superpowers" in d["hookSpecificOutput"]["additionalContext"])'`
Expected: `True`.

- [ ] **Step 10: Record it**

`flow/superpowers/UPSTREAM.md`: upstream URL, tag, commit, prefix, the pull command (`git subtree pull --prefix=flow/superpowers https://github.com/obra/superpowers <tag> --squash`), "keep each deleted file deleted", and a "Specialisations" list whose first entry is this task (spec §2). `NOTICE.md`: a "Vendored code: superpowers" section: obra/superpowers v7.0.2 at `22f0b463`, © Jesse Vincent, MIT (its `LICENSE` ships beside it), modified for Claude Code under loom (see `flow/superpowers/UPSTREAM.md`).

- [ ] **Step 11: Commit**

```bash
git add tools/claudemd/lint.go tools/claudemd/lint_test.go NOTICE.md flow/superpowers
git commit -m "feat(flow): vendor superpowers 7.0.2 for Claude Code only" -- tools/claudemd NOTICE.md flow/superpowers
```

### Task 2: Embed the copy and load it with flow

**Files:**
- Modify: `flow/embed.go`, `session/subagent_hooks.go` (`prepareHooks`)
- Test: `flow/embed_test.go`, `session/claude_flow_test.go`

**Interfaces:**
- Consumes: Task 1's `flow/superpowers/` tree.
- Produces: `const SuperpowersDir = "superpowers"` in package `flow` (the copy's directory in a flow root); `prepareHooks` passes `--plugin-dir '<flow root>/superpowers'`.

- [ ] **Step 1: Write the failing tests**

`flow/embed_test.go`: extend `TestWrite_WritesThePluginAndToolsButNoTests` with: `superpowers/.claude-plugin/plugin.json`, `superpowers/hooks/hooks.json`, `superpowers/skills/brainstorming/SKILL.md` and `superpowers/LICENSE` exist; `superpowers/tests`, `superpowers/README.md`, `superpowers/RELEASE-NOTES.md` and `superpowers/UPSTREAM.md` don't. New `TestWrite_KeepsScriptsRunnable`: every written file whose content starts with `#!` has `mode&0o100 != 0` (at least `superpowers/hooks/session-start` and `superpowers/skills/executing-plans/scripts/task-start` among them), and `superpowers/skills/brainstorming/SKILL.md` is `0o600`.
`session/claude_flow_test.go`: `TestLaunchProgram_GivesAClaudeLaunchFlowBesideTheMod` also asserts `--plugin-dir '<root>/superpowers'` and that `<root>/superpowers/.claude-plugin/plugin.json` exists; `TestLaunchProgram_NoFlowWhenLoomCantNameItsBinary` also asserts `got` lacks `flow/superpowers`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "superpowers embed, red" -- env CGO_ENABLED=0 go test ./flow/ ./session/ -run 'TestWrite_|TestLaunchProgram_GivesAClaudeLaunchFlowBesideTheMod|TestLaunchProgram_NoFlowWhenLoomCantNameItsBinary'`
Expected: FAIL on the missing superpowers files and plugin dir.

- [ ] **Step 3: Embed and write it**

`//go:embed all:plugin lib all:superpowers/.claude-plugin superpowers/hooks superpowers/skills superpowers/LICENSE` (Task 5 adds `superpowers/agents`), with the comment saying why each part and why not the rest. `writeTree` writes a file `0o700` when its bytes start with `#!`, else `0o600`. `RosterID` and `IsRoot` unchanged (the roster is flow's agents).

- [ ] **Step 4: Load it**

`prepareHooks`: where it adds flow's plugin dir, also `agent.ApplyClaudePluginDir(program, filepath.Join(flowDirOf(dir), flow.SuperpowersDir))`. Extend `prepareHooks`' doc comment.

- [ ] **Step 5: Run them to see them pass**

Run: `loom job run -d "superpowers embed, green" -- env CGO_ENABLED=0 go test ./flow/ ./session/`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add flow/embed.go flow/embed_test.go session/subagent_hooks.go session/claude_flow_test.go
git commit -m "feat(flow,session): load loom's superpowers beside flow's plugin" -- flow/embed.go flow/embed_test.go session/subagent_hooks.go session/claude_flow_test.go
```

### Task 3: Tests and CI for the copy

**Files:**
- Create: `flow/superpowers_test.go`, `session/claude_superpowers_realclaude_test.go`
- Modify: `flow/lib/test.sh`, `.github/workflows/flow.yml`, `session/mockup/realcompanion_test.go`

**Interfaces:**
- Consumes: Task 2's `flow.SuperpowersDir` and `flow.Write`.
- Produces: in `flow/superpowers_test.go`, `skillSizeCap = 20000` and `skillSizeTargets map[string]int` (empty now; Task 6 fills it), `substitutionAllowed map[string]int` (empty now; Task 7 adds one), `removedFiles []string` (Tasks 5 and 7 append), helpers `shippedFiles(t) []string` (every file under `superpowers/{.claude-plugin,agents,hooks,skills}` and `LICENSE`, by repo path) and `frontmatter(t, path) (map[string]string, string)`.

- [ ] **Step 1: Write the content tests** (`flow/superpowers_test.go`)

- `TestSuperpowers_SkillsFitTheCompactionCut`: each `superpowers/skills/*/SKILL.md` has `utf8.RuneCount <= skillSizeCap`, and `<= skillSizeTargets[name]` where set; `t.Logf` each skill's headroom.
- `TestSuperpowers_RelativeLinksResolve`: every Markdown link target in shipped `.md` files that isn't a URL, `mailto:` or a bare `#anchor` resolves (anchor stripped) relative to its file.
- `TestSuperpowers_NoUnintendedSubstitution`: in each SKILL.md, matches of `\$[0-9]|\$ARGUMENTS` number exactly `substitutionAllowed[path]` (0 when absent).
- `TestSuperpowers_NoMentionOfRemovedFiles`: no shipped file contains any name in `removedFiles`, which starts as the six `*-tools.md` names other than `claude-code-tools.md`, `run-hook.cmd`, `hooks-cursor.json`, `GEMINI.md`, `gemini-extension.json`.
- `TestSuperpowers_NamesLoomReliesOn`: `writing-plans/SKILL.md` contains `Subagent-driven`, `Native`, `**Spec:**`, `## Global Constraints`, `## Review Focus`, `docs/superpowers/plans/`; `brainstorming/SKILL.md` contains `A small change`, `A project`, `Builder check`, `docs/superpowers/specs/`.

- [ ] **Step 2: Run them**

Run: `loom job run -d "superpowers content tests" -- env CGO_ENABLED=0 go test ./flow/ -run TestSuperpowers_ -v`
Expected: PASS, with headroom lines (SDD's under 300). If a link or removed-file test fails, fix the skill text (it is a Task 1 leftover) and record it in `UPSTREAM.md`.

- [ ] **Step 3: Run upstream's tests from `flow/lib/test.sh`**

After the agent lint: run the two `tests/claude-code/test-*.sh` scripts; then, when `node` is on `PATH` and `flow/superpowers/tests/brainstorm-server/node_modules/ws` exists, `npm test` in that directory, else print `SKIPPED [companion] needs node and its ws dependency (npm ci in flow/superpowers/tests/brainstorm-server)`. Any failure sets the exit status. Update the script's header comment.

- [ ] **Step 4: Run it, with and without node modules**

Run: `bash flow/lib/test.sh` → passes with the SKIPPED line. Then `(cd flow/superpowers/tests/brainstorm-server && npm ci)` and `bash flow/lib/test.sh` → passes with the companion tests run. Confirm `git status --short flow/superpowers` shows no `node_modules` (upstream's `.gitignore` covers it).

- [ ] **Step 5: CI**

`.github/workflows/flow.yml`: add `actions/setup-node@v4` with `node-version: 22` and a step `npm ci` with `working-directory: flow/superpowers/tests/brainstorm-server` before `flow/lib/test.sh`; rename the job "Flow's tools, agent lint and superpowers".

- [ ] **Step 6: The companion test defaults to the in-repo scripts**

`TestRealCompanion_FindAndFetch`: when `LOOM_TEST_REAL_COMPANION` is unset, use `filepath.Join("..", "..", "flow", "superpowers", "skills", "brainstorming", "scripts")`; keep the node skip; update its doc comment.
Run: `loom job run -d "real companion" -- env CGO_ENABLED=0 go test ./session/mockup/ -run TestRealCompanion -count=1 -v`
Expected: PASS (node is installed here).

- [ ] **Step 7: The opt-in real-Claude test**

`TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne` (`LOOM_TEST_REAL_CLAUDE=1`, skips without `claude`): skips unless the default account's `settings.json` (`$CLAUDE_CONFIG_DIR`, else `~/.claude`) enables a `superpowers@*` key; `flow.Write` to a temp root; runs `claude -p "Reply with the single word ok." --model haiku --max-turns 1 --plugin-dir <root>/superpowers --output-format stream-json --verbose --include-hook-events` from a temp cwd, stdin closed, env scrubbed with `probeScrubbed`. Asserts from the `system`/`init` event: exactly one plugin named `superpowers`, source `superpowers@inline`; `skills` has no duplicates and contains `superpowers:brainstorming`; and across `hook_response` events, exactly one output containing `You have superpowers`.
Run it once: `loom job run -d "real-claude superpowers shadowing" -- env CGO_ENABLED=0 LOOM_TEST_REAL_CLAUDE=1 go test ./session/ -run TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne -count=1 -v`
Expected: PASS (or a skip naming the missing installed copy).

- [ ] **Step 8: Commit**

```bash
git add flow/superpowers_test.go flow/lib/test.sh .github/workflows/flow.yml session/mockup/realcompanion_test.go session/claude_superpowers_realclaude_test.go
git commit -m "test(flow,session): pin loom's superpowers copy and run its own tests" -- flow/superpowers_test.go flow/lib/test.sh .github/workflows/flow.yml session/mockup/realcompanion_test.go session/claude_superpowers_realclaude_test.go
```

### Task 4: Docs and rules for the copy

**Files:**
- Rename: `docs/claude/superpowers-coupling.md` → `docs/claude/updating-superpowers.md`
- Modify: `docs/claude/INDEX.md`, `flow/CLAUDE.md`, `flow/README.md`, `docs/ARCHITECTURE.md`

- [ ] **Step 1: The guide**

`git mv` it, then rewrite: symptoms (a release's change breaks a specialisation, the mockup tab, or the names loom's context uses); updating (the subtree pull, conflicts on deleted files resolved by keeping the delete, walk `UPSTREAM.md`'s list against upstream's diff and release notes, `bash flow/lib/test.sh` and `go test ./flow/ ./session/...`, the opt-in `TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne` and `TestRealCompanion_FindAndFetch`); the couplings table, keeping the companion and context rows and dropping the install-from-marketplace and "sessions run the installed copy" content; traps (the companion fails closed; the context fragment's cap; Claude's replacing of a same-named plugin is observed, not documented). INDEX.md's row points at the new name and says what it now covers.

- [ ] **Step 2: Rules and facts**

`flow/CLAUDE.md`: the opening paragraph names `superpowers/`; the superpowers rule becomes: change `flow/superpowers/` only mechanically, keep upstream's wording elsewhere, record each change in `flow/superpowers/UPSTREAM.md`, take releases with `git subtree pull --squash`, then walk `docs/claude/updating-superpowers.md`; **Convention** (a specialisation lost in a merge, or upstream wording drifting until releases stop merging), with `TestSuperpowers_NamesLoomReliesOn` enforcing the names. Agent pins for superpowers' agents follow the existing pin rule. `flow/README.md` (Layout, A launch's copy) and `docs/ARCHITECTURE.md` (the agent flow bullet): the copy at `<hooks folder>/flow/superpowers`, its `--plugin-dir`, and that Claude prefers it to an installed `superpowers`.

- [ ] **Step 3: Verify the docs**

Run: `go run ./tools/claudemd -v` → no problems, `flow/CLAUDE.md` within budget. `git grep -n 'superpowers-coupling'` → only dated specs and plans.

- [ ] **Step 4: Commit**

```bash
git add docs/claude flow/CLAUDE.md flow/README.md docs/ARCHITECTURE.md
git commit -m "docs(flow): loom ships superpowers; the update guide replaces the coupling guide" -- docs/claude flow/CLAUDE.md flow/README.md docs/ARCHITECTURE.md
```

---

## Part 2 — the specialisations

### Task 5: Pinned agents (spec §3)

**Files:**
- Create: `flow/superpowers/agents/{implementer,task-reviewer,re-reviewer,code-reviewer,builder-check,sdd-controller}.md`
- Delete: `skills/subagent-driven-development/{implementer-prompt,task-reviewer-prompt,re-review-prompt}.md`, `skills/requesting-code-review/code-reviewer.md`, `skills/brainstorming/builder-check-prompt.md` (all under `flow/superpowers/`)
- Modify: `skills/subagent-driven-development/SKILL.md`, its `references/fix-loop.md` and `references/final-review.md`, `skills/requesting-code-review/SKILL.md`, `skills/brainstorming/SKILL.md`, `skills/executing-plans/SKILL.md`; `flow/embed.go`; `flow/PROVENANCE.md`; `flow/superpowers/UPSTREAM.md`
- Test: `flow/superpowers_test.go`, `flow/embed_test.go`, `session/claude_superpowers_realclaude_test.go`

**Interfaces:**
- Consumes: Task 3's `frontmatter`, `shippedFiles`, `removedFiles`.
- Produces: agents dispatched as `superpowers:implementer`, `superpowers:task-reviewer`, `superpowers:re-reviewer`, `superpowers:code-reviewer`, `superpowers:builder-check`, `superpowers:sdd-controller` (Task 7's skill names the last).

- [ ] **Step 1: Write the failing tests**

- `TestSuperpowers_AgentsCarryTheirPins`: for each of the six, `model` and `effort` as the Global Constraints say; `tools` exactly: implementer `Bash, Read, Write, Edit, SendMessage, ToolSearch`; task-reviewer, re-reviewer, code-reviewer, builder-check `Bash, Read, SendMessage`; sdd-controller no `tools` line; no file under `superpowers/agents/` has `hooks:`, `mcpServers:` or `permissionMode:`; implementer's `skills` are `superpowers:test-driven-development` and `superpowers:verification-before-completion`, each an existing skill; no other agent file exists.
- `TestSuperpowers_DispatchesNameTheirAgents`: each of the five dispatched agents (all but sdd-controller) appears as `superpowers:<name>` in at least one SKILL.md or references file, and no shipped skill text says "general-purpose" next to an implementer, reviewer or builder-check dispatch (search `general-purpose` in the four skills' files; none remain).
- `removedFiles` gains the five template names; `TestWrite_WritesThePluginAndToolsButNoTests` asserts `superpowers/agents/implementer.md`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "superpowers agents, red" -- env CGO_ENABLED=0 go test ./flow/ -run 'TestSuperpowers_|TestWrite_'`
Expected: FAIL (no agents, templates still mentioned).

- [ ] **Step 3: Write the agents**

Each body is its template's prompt text (the part under `prompt: |`), unindented, with each `[PLACEHOLDER]` turned into "the dispatch gives you …"; the `Subagent (general-purpose):`/`description:`/`model:` wrapper goes. Frontmatter: `name`, `description` (what it does and when to dispatch it, one or two sentences), `model`, `effort`, `tools`, and the implementer's `skills`. `sdd-controller`'s body is `references/claude-code-tools.md`'s orchestrator instruction: run superpowers:subagent-driven-development end to end on the plan path it is given, dispatching per that skill's Model Selection, and end with the "Rulings I made" list verbatim. `flow/embed.go` adds `superpowers/agents`.

- [ ] **Step 4: Point the skills at the agents**

- SDD `SKILL.md`: the process graph's labels name `superpowers:implementer` and `superpowers:task-reviewer`; both "Template:" lines name the agent; the dispatch bullets keep their five contents and say the agent carries the rest; "The dispatch carries the no-subagents contract" becomes: the implementer agent has no `Agent` tool, and why its spawning a reviewer would duplicate one. Model Selection names the tiers (`haiku`, `sonnet`, `opus`), says the Agent tool's `model` and `effort` set each dispatch, that each agent's pin is what a dispatch naming no model gets, and keeps "always specify the model"; a complete-code brief goes to `superpowers:implementer` on `haiku` at `xhigh`, fix rounds 4–5 on `opus`.
- `references/fix-loop.md`, `references/final-review.md`: `superpowers:re-reviewer` and `superpowers:code-reviewer` (on `opus`).
- `requesting-code-review/SKILL.md`: dispatch `superpowers:code-reviewer`; the placeholders become what the dispatch passes; "See template at" goes.
- `brainstorming/SKILL.md`: dispatch `superpowers:builder-check` with the domain and the document's path; "Without a subagent tool, read the document as that builder yourself" goes.
- `executing-plans/SKILL.md`: the final review dispatches `superpowers:code-reviewer`; the "Without a subagent tool" paragraph and its ledger line go (spec §5.2; the file it read is gone).

- [ ] **Step 5: Pins and record**

`flow/PROVENANCE.md`: a heading "Superpowers' agents (flow/superpowers/agents), 2026-12-02" with a table of the six pins and "set by the owner in the design session (spec 2026-12-02 §3), each matching the flow agent tuned for the same job". `UPSTREAM.md`: this task's entry.

- [ ] **Step 6: Run them to see them pass**

Run: `loom job run -d "superpowers agents, green" -- env CGO_ENABLED=0 go test ./flow/ ./session/` and `bash flow/lib/test.sh`
Expected: PASS. Extend the real-Claude test's assertions with `superpowers:implementer` in the init's `agents`, and run it once as in Task 3 Step 7.

- [ ] **Step 7: Commit**

```bash
git add flow/superpowers flow/embed.go flow/embed_test.go flow/superpowers_test.go flow/PROVENANCE.md session/claude_superpowers_realclaude_test.go
git commit -m "feat(flow): superpowers' dispatch templates become pinned agents" -- flow/superpowers flow/embed.go flow/embed_test.go flow/superpowers_test.go flow/PROVENANCE.md session/claude_superpowers_realclaude_test.go
```

### Task 6: Compaction and Claude Code's vocabulary (spec §4, §5.1, §5.2)

**Files:**
- Modify: `flow/superpowers/hooks/hooks.json`, `flow/superpowers/hooks/session-start`; `skills/subagent-driven-development/SKILL.md` and its `references/`; `skills/executing-plans/SKILL.md`; any other SKILL.md naming a script, todos or harness branches (`git grep -n 'by its absolute path\|todo\|harness\|subagent tool' flow/superpowers/skills`); `flow/superpowers/UPSTREAM.md`
- Create: new `references/*.md` files the size work needs
- Test: `flow/superpowers_test.go`

**Interfaces:**
- Consumes: Task 3's `skillSizeTargets`.
- Produces: the hook's ledger line, exactly: `SDD in flight: plan <plan>, ledger <ledger>. If you are executing that plan, read the ledger and <plugin root>/skills/subagent-driven-development/references/resuming.md before your next dispatch or task.` (`<plan>` is the first line's text after `plan: `, or `(unnamed)`); an unreadable one: `SDD ledger unreadable: <ledger>.`

- [ ] **Step 1: Write the failing hook tests**

`TestSuperpowersSessionStart_…` in `flow/superpowers_test.go`, each running `bash superpowers/hooks/session-start` with the event JSON on stdin, `CLAUDE_PLUGIN_ROOT` the source tree's `superpowers` dir and `CLAUDE_PROJECT_DIR` a temp git repo (`git init`):
- `_StartupWithoutALedgerInjectsOnlyTheBootstrap`: `{"source":"startup"}` → `additionalContext` contains `You have superpowers`, not `SDD in flight`.
- `_CompactListsEachLedger`: two ledgers under `.superpowers/sdd/{a,b}/progress.md` (first lines `# SDD ledger — plan: docs/a.md`, `… plan: docs/b.md`), `{"source":"compact"}` → bootstrap plus both lines, each naming its plan and ledger path.
- `_ResumeListsLedgersWithoutTheBootstrap`: `{"source":"resume"}` with one ledger → its line, no `You have superpowers`; with none → no output.
- `_ALedgerThatNamesNoPlan`: first line `notes` → line with `plan (unnamed)`.
- `_UnreadableLedger` (skip as root): mode `0o000` → `SDD ledger unreadable: <path>.`
- `_NotARepo`: `CLAUDE_PROJECT_DIR` a plain temp dir, `compact` → bootstrap, no ledger line, exit 0.
- `_NoGitOnPath`: `PATH` holding only a dir with `bash`'s symlink, `compact` with a ledger → bootstrap, no ledger line, exit 0.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "session-start hook, red" -- env CGO_ENABLED=0 go test ./flow/ -run TestSuperpowersSessionStart_`
Expected: FAIL (no ledger lines; bootstrap on resume).

- [ ] **Step 3: The hook**

`hooks.json` matcher `startup|resume|clear|compact`. `session-start` reads stdin, takes `source` with a bash regex (no `jq`), finds the repo root with `git -C "${CLAUDE_PROJECT_DIR:-$PWD}" rev-parse --show-toplevel` (any failure: no ledger lines), globs `.superpowers/sdd/*/progress.md`, and builds the lines above; bootstrap on startup, clear, compact; ledger lines on compact and resume; nothing printed when there is nothing to inject.

- [ ] **Step 4: Run them to see them pass**

Run: `loom job run -d "session-start hook, green" -- env CGO_ENABLED=0 go test ./flow/ -run TestSuperpowersSessionStart_`
Expected: PASS.

- [ ] **Step 5: Script paths (§5.1)**

In SKILL.md bodies, each "run this skill's `bash scripts/<x>` … by its absolute path, from the working tree you're executing in" becomes `bash ${CLAUDE_SKILL_DIR}/scripts/<x>`, and executing-plans' SDD scripts `${CLAUDE_PLUGIN_ROOT}/skills/subagent-driven-development/scripts/<x>`; each such SKILL.md says once, near its first script, that its scripts run from the working tree being executed in. `references/*.md` name scripts by name ("SDD's `review-package` script") and send the reader to the directory SKILL.md names. `allowed-tools` is not added (spec §5.1 leaves it optional; unverifiable without a live session — ledger it as a ruling in `UPSTREAM.md`).

- [ ] **Step 6: Tool names and harness branches (§5.2)**

Todo instructions name TaskCreate/TaskUpdate or TodoWrite, whichever is present, and the ledger alone with neither. SDD: dispatch the implementer with `name: task-<N>-impl`, the ledger records it, fix rounds 1–3 resume it with SendMessage (`references/fix-loop.md` too, dropping "If your harness cannot send another message…"); "Waiting on dispatched subagents" becomes: results arrive as task notifications; never poll; keep working while there is local work; ListAgents only when a result seems lost. Remove the "no subagent tool" branches: SDD's When-to-Use node and the executing-plans description's "or no subagent tool is available" and When-to-Use bullet.

- [ ] **Step 7: Sizes (§4.1)**

Set `skillSizeTargets` to `subagent-driven-development: 16000, executing-plans: 16000`, run `TestSuperpowers_SkillsFitTheCompactionCut` (red), then move whole sections into `references/` until green, each with a pointer at the step it governs ("read `references/<x>.md` before …"). Candidates: SDD's "When to Use" graph and comparison, its process graph, executing-plans' "When to Use" and its final review's grading. Keep inline: the four stops, the rulings rule, Model Selection, the task loop's rules, the rationalisation tables. If 16,000 can't be met by moving whole sections, stop and ledger the remaining overage and the sections weighed (spec Risks).

- [ ] **Step 8: Verify**

Run: `loom job run -d "superpowers part 2 task 6" -- env CGO_ENABLED=0 go test ./flow/ -v -run TestSuperpowers` and `bash flow/lib/test.sh`
Expected: PASS; headroom logged for SDD and executing-plans at ≥ 0 against 16,000.

- [ ] **Step 9: Commit**

```bash
git add flow/superpowers flow/superpowers_test.go
git commit -m "feat(flow): superpowers survives compaction and speaks Claude Code's tools" -- flow/superpowers flow/superpowers_test.go
```

### Task 7: Asking, the delegated controller and the remaining skills (spec §6, §7)

**Files:**
- Create: `flow/superpowers/skills/delegated-subagent-driven-development/SKILL.md`
- Delete: `flow/superpowers/skills/using-superpowers/references/claude-code-tools.md`
- Modify (under `flow/superpowers/skills/`): `brainstorming/SKILL.md`, `writing-plans/SKILL.md`, `finishing-a-development-branch/SKILL.md`, `using-git-worktrees/SKILL.md`, `using-superpowers/SKILL.md`, `brainstorming/visual-companion.md`, `diagnosing-superpowers/references/session-discovery.md`, `writing-skills/SKILL.md`; `flow/superpowers/UPSTREAM.md`
- Test: `flow/superpowers_test.go`

**Interfaces:**
- Consumes: Task 5's `superpowers:sdd-controller`; Task 3's `substitutionAllowed`, `removedFiles`.
- Produces: the skill `superpowers:delegated-subagent-driven-development`.

- [ ] **Step 1: Write the failing tests**

- `TestSuperpowers_DelegatedControllerForks`: the new skill's frontmatter has `context: fork`, `agent: superpowers:sdd-controller`, no `model`/`effort`; its body contains `$ARGUMENTS` once and `Rulings I made`.
- `TestSuperpowers_MainSessionSkillsSetNoModel`: no SKILL.md frontmatter has `model:` or `effort:` except the delegated controller's (which has neither either).
- `TestSuperpowers_PickPointsUseAskUserQuestion`: `AskUserQuestion` appears in brainstorming, writing-plans, finishing-a-development-branch and using-git-worktrees.
- `substitutionAllowed["superpowers/skills/delegated-subagent-driven-development/SKILL.md"] = 1`; `removedFiles` gains `claude-code-tools.md`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "superpowers task 7, red" -- env CGO_ENABLED=0 go test ./flow/ -run TestSuperpowers_`
Expected: FAIL.

- [ ] **Step 3: AskUserQuestion at the four pick points (§6.1)**

brainstorming's "Lay out the approaches": after the approaches message, the pick is an AskUserQuestion call; the recommended option first, labelled "(Recommended)"; each option's description carries its trade-off; a preview for a code or layout comparison; open questions stay plain text. writing-plans' Execution Handoff: the choice is an AskUserQuestion with Subagent-driven and Native (recommended first) plus any option the session's instructions add, within the dialog's four; the option names and descriptions keep upstream's text. finishing: the menu is an AskUserQuestion with exactly its options; the typed `discard` confirmation and the worktree-removal choice stay text. using-git-worktrees: the consent question is an AskUserQuestion with two options.

- [ ] **Step 4: The delegated controller (§6.4)**

New skill: `name: delegated-subagent-driven-development`; `description`: use when your human partner asks to run a plan's subagent-driven development one layer down, or says the session model is too expensive to spend on coordination; `context: fork`; `agent: superpowers:sdd-controller`; `argument-hint: <plan path>`. Body: the plan is `$ARGUMENTS`; use superpowers:subagent-driven-development end to end on it; only for a whole plan; end with the "Rulings I made" list verbatim. `using-superpowers/SKILL.md`: the line pointing at `claude-code-tools.md` becomes a short paragraph: the delegated controller exists, when to use it, and that the main session relays its "Rulings I made" list verbatim, never summarised. Delete `claude-code-tools.md`.

- [ ] **Step 5: Worktrees, diagnosis, companion, skill writing (§7)**

using-git-worktrees 1a: the native tool is EnterWorktree (keep the git fallback and its rule). finishing Step 6 "Otherwise": a worktree entered with EnterWorktree is left with ExitWorktree. session-discovery.md: add where Claude Code keeps history (spec §7.2's paths, `${CLAUDE_SESSION_ID}` for the current session) before its general procedure, which stays. visual-companion.md: the launch section keeps only Claude Code's (default mode; the script backgrounds itself), the Codex, Gemini, Copilot, Windows and "other environments" text goes; after pushing a screen that asks for a click, watch `$STATE_DIR/events` with Monitor so a browser click wakes the session, the terminal reply staying primary. writing-skills: Claude Code's frontmatter fields (spec §7.4's list), the 1,536-character listing cap for `description` plus `when_to_use` in place of 1,024, the compaction limit as a size rule, the `$` substitution hazard.

- [ ] **Step 6: Run them to see them pass**

Run: `loom job run -d "superpowers task 7, green" -- env CGO_ENABLED=0 go test ./flow/ ./session/ ./session/mockup/` and `bash flow/lib/test.sh`
Expected: PASS. Run the real-Claude test once more; its init's `skills` now contain `superpowers:delegated-subagent-driven-development`.

- [ ] **Step 7: Record and commit**

`UPSTREAM.md`: this task's entries.

```bash
git add flow/superpowers flow/superpowers_test.go
git commit -m "feat(flow): superpowers asks with AskUserQuestion and names Claude Code's tools" -- flow/superpowers flow/superpowers_test.go
```

### Final gates

- [ ] `loom job run -d "full suite" -- env CGO_ENABLED=0 go test ./...` → PASS
- [ ] `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...` → clean (golangci-lint skipped: the dev shell's v2 rejects the repo's config)
- [ ] `gofmt -l` on the changed Go files → empty; `bash flow/lib/test.sh` → PASS; `go run ./tools/claudemd -v` → no problems
