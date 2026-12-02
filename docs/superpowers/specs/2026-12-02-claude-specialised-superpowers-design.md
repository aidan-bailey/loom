# Superpowers specialised for Claude Code, shipped by loom

Approved in a design session with the owner, 2026-12-02 (session "claude-specialised-brainstorming").

## Intent

Superpowers (upstream `obra/superpowers`) is written to run on any agent harness: its skills name actions
("dispatch a subagent", "create a todo") and a per-harness reference translates them. The owner runs it only
in Claude Code, inside loom. Loom will ship its own copy of superpowers, specialised for Claude Code: the
same skills doing the same things, but built on what Claude Code offers (pinned plugin agents, hooks, skill
substitutions, AskUserQuestion, task notifications) instead of prose a model has to remember and translate.

Why: the translation layer costs room and reliability. Room matters twice over: Claude Code re-attaches only
the first ~5,000 tokens of each skill after a compaction, and the flow-specific changes the owner plans next
(the "context injections", a later design) go into this copy's skill text. Today loom steers an upstream copy
it doesn't ship by naming what it does (`session/loom_context_flow.md`, the dispatch guide), and every
upstream rename breaks that silently (`docs/claude/superpowers-coupling.md`).

This reverses the decision recorded on 2026-11-30 ("steer from loom's side, never fork superpowers",
`docs/superpowers/specs/2026-11-30-superpowers-v7-flow-design.md` §Decisions 1) and the rule in
`flow/CLAUDE.md` and `docs/claude/superpowers-coupling.md` against patching superpowers. Both are rewritten
here (§9).

## Goals

- A copy of superpowers in loom's repo, embedded in the binary and loaded into every Claude launch that has
  flow on, in place of any installed superpowers.
- The fourteen specialisations below (§4–§8), each keeping the skill's behaviour.
- After compaction, the skills that run a plan keep every rule they had: no SKILL.md over 20,000 characters,
  and subagent-driven-development and executing-plans at 16,000 or fewer, so the later flow injections have
  room.
- Upstream releases stay mergeable with ordinary git.

## Non-goals

- Flow-specific text in superpowers. Flow keeps steering through `session/loom_context_flow.md` and the
  dispatch guide exactly as today; moving that steering into the skills is the next design.
- The specialised copy outside loom. Plain `claude` keeps whatever superpowers the owner installed.
- Changes to flow's headless agent jobs (`loom flow agent`, `internal/cli/flow_agent_exec.go`): they turn every
  account plugin off and load only flow's plugin, and keep doing so.
- Relaying taps in loom's phone mockup tab back to the companion (§7.3).

## Anti-goals

- **A behaviour change.** Every gate, cap, stop condition, ledger line, review seat and menu stays. Where a
  rule moves (into an agent's definition, a references file, a hook), it moves whole.
- **A fork too far from upstream to merge.** Changes are mechanical (deletions, extraction into agents, tool
  names, substitutions) and upstream's wording is kept everywhere else.
- **Overriding the owner's session model or effort.** No skill that runs in the main session sets `model` or
  `effort` (§6.3).
- **Two superpowers in one session.** A launch never loads loom's copy beside an enabled installed one.

## Approaches

How loom's copy stays mergeable with upstream:

1. **Git subtree, squashed: picked.** `git subtree add --squash` brings upstream 7.0.2 in under
   `flow/superpowers/`; loom's changes are ordinary commits; a release comes in with `git subtree pull --squash`,
   a real three-way merge. Costs a squash commit per update, and an upstream change to a file loom deleted
   conflicts again on each pull (resolved by keeping the delete).
2. A plain copy with the upstream commit recorded, updated by `git apply -3` of upstream's diff between
   versions. Loom's history has no upstream blobs, so every clash lands as a `.rej` file to merge by hand.
3. A pristine upstream copy plus a patch series applied at build time. The shipped files would be generated,
   edits would be edits to patches, and tests would read build output.

Dropped: overlaying whole replacement files on upstream, which loses upstream's changes to any overridden
file without a word.

Where it lives was settled first: in loom, not a separate fork repo with its own marketplace, because a
separate fork can drift from loom again (today's silent-coupling problem), while a copy that ships with each
loom build always matches flow, and loom's tests can check its real text.

## Decisions

### §1 The copy and how a launch gets it

1. **Source:** upstream `https://github.com/obra/superpowers` at v7.0.2, commit
   `22f0b463e7a5e579904dd6211a520321035526f7` (the installed copy's `gitCommitSha`), added with
   `git subtree add --prefix=flow/superpowers <url> 22f0b463e7a5e579904dd6211a520321035526f7 --squash`.
2. **`flow/superpowers/UPSTREAM.md`** records the upstream URL, version and commit, the update procedure (§9),
   and every specialisation as a list: what changed, which files, which item of this spec. It is updated with
   each specialisation and each upstream pull.
3. **Embedding:** `flow/embed.go` embeds only the plugin's runtime parts: `.claude-plugin/plugin.json`,
   `agents/`, `hooks/`, `skills/`, `LICENSE`. Upstream's tests, docs and scripts never ship
   (`TestWrite_WritesThePluginAndToolsButNoTests` extends to them). `flow.Write` writes them to
   `<flow root>/superpowers`.
4. **When it loads:** exactly when flow's plugin loads: flow on for the session's config dir and the guard
   hook nameable (`flowGuardCommand`). `prepareHooks` adds `--plugin-dir '<flow root>/superpowers'` beside
   flow's own plugin dir. With flow off, loom touches no plugin.
5. **The plugin keeps the name `superpowers`**, so every `superpowers:<skill>` reference keeps working (loom's
   context, flow's dispatch guide, plan headers, the owner's habits). **Claude replaces an installed plugin of
   the same name with the `--plugin-dir` one,** so loom changes no plugin setting. Probed in this design
   session on Claude Code 2.1.334, with `superpowers@superpowers-marketplace` installed and enabled in the
   account's settings: the session's init listed one `superpowers` plugin, source `superpowers@inline` (the
   plugin-dir copy), every skill once, a marker skill and agent added to the plugin-dir copy, and exactly one
   superpowers bootstrap, carrying a marker added to that copy's using-superpowers. The same held with
   `enabledPlugins` turning the installed copy off.
6. **If a later Claude loads both copies** (the opt-in real-Claude test, Testing, catches it), the fallback is
   the launch's settings file (`hooks.SettingsPath`, the `--settings` loom already passes) setting
   `enabledPlugins` false for every `superpowers@<marketplace>` the account's or project's settings enable, as
   `pluginsOff` (`internal/cli/flow_agent_exec.go`) reads them, failing closed (no loom copy) on a settings file
   it can't read. Not built now.
7. **Licence:** upstream's `LICENSE` (MIT) stays in the tree and ships; `NOTICE.md` gains superpowers'
   attribution.

### §2 Removing the other harnesses (item 10)

Delete everything that serves only another harness or upstream's own project:

- manifests: `.codex-plugin/`, `.cursor-plugin/`, `.devin-plugin/`, `.kimi-plugin/`, `.muse-plugin/`,
  `.antigravity-plugin/`, `.hermes-plugin/`, `.opencode/`, `.pi/`, `.agents/`, `gemini-extension.json`,
  `GEMINI.md`, `index.js`, `package.json`, `.claude-plugin/marketplace.json`, `hooks/hooks-cursor.json`;
- the tool references `skills/using-superpowers/references/{codex,gemini,pi,antigravity,hermes,muse}-tools.md`,
  and the "Platform Adaptation" list in `using-superpowers/SKILL.md` (injected every session);
  `claude-code-tools.md`'s content folds into the skills it concerns (the delegated controller, §6.4);
- upstream's project files: `AGENTS.md` (its contributor rules would load as instructions in a loom session
  working in that directory), `.github/`, `CODE_OF_CONDUCT.md`, `.pre-commit-config.yaml`, `assets/`,
  `scripts/` (version bumping, Codex sync), `docs/` (upstream's porting guide, harness READMEs, design
  history), and the tests for removed harnesses or that drive real sessions (all of `tests/` except the
  upstream tests the Testing section keeps).

Keep `README.md` and `RELEASE-NOTES.md` unedited (they merge cleanly and the notes are what an update reads);
loom's docs lint skips `flow/superpowers/` as third-party, by path, the way it skips `vendor/` by name.

`hooks/session-start` keeps only Claude Code's output (`hookSpecificOutput.additionalContext`): the Cursor,
Copilot and Muse branches and the Windows-speed workarounds go (loom's hooks don't run on Windows:
`prepareHooks` returns early there). `hooks.json` drops `powershell`.

Every link to a deleted file is fixed (`writing-skills/SKILL.md` links `codex-tools.md` and
`gemini-tools.md`; `executing-plans` points at "the per-platform references"); a test checks every relative
link in the plugin resolves (§10).

### §3 Pinned agents (items 1 and 7)

Each dispatch template becomes a plugin agent in `flow/superpowers/agents/`, dispatched as
`superpowers:<name>`. The template's text becomes the agent's body; the placeholders it filled become what
the dispatch passes (brief path, report path, diff path, constraints). Defaults approved by the owner,
2026-12-02, each matching the flow agent tuned for the same job; recorded in `flow/PROVENANCE.md` under a new
heading:

| Agent | Replaces | Model | Effort | Tools |
|---|---|---|---|---|
| `implementer` | `subagent-driven-development/implementer-prompt.md` | sonnet | high | Bash, Read, Write, Edit, SendMessage, ToolSearch; `skills:` preloads `superpowers:test-driven-development` and `superpowers:verification-before-completion` |
| `task-reviewer` | `subagent-driven-development/task-reviewer-prompt.md` | sonnet | high | Bash, Read, SendMessage |
| `re-reviewer` | `subagent-driven-development/re-review-prompt.md` | sonnet | high | Bash, Read, SendMessage |
| `code-reviewer` | `requesting-code-review/code-reviewer.md` (final whole-branch review and requesting-code-review) | opus | high | Bash, Read, SendMessage |
| `builder-check` | `brainstorming/builder-check-prompt.md` | sonnet | high | Bash, Read, SendMessage |
| `sdd-controller` | the "controller one layer down" option (§6.4) | sonnet | high | all (no `tools:` line), so it can dispatch |

- No agent but `sdd-controller` has `Agent`: "you do not dispatch subagents" becomes something the tool list
  enforces. The prose stays in the bodies (it explains why), but the dispatch no longer carries it.
- No agent has `hooks:`, `mcpServers` or `permissionMode` (Claude ignores them in plugin agents), and none is
  added to `flow/lib/guarded-agents.txt`: superpowers' implementers commit their own work.
- **Model Selection stays per dispatch.** SDD's Model Selection and fix loop keep choosing each dispatch's model
  and effort through the Agent tool's `model` and `effort` parameters; their tiers get names: cheap = `haiku`,
  standard = `sonnet`, most capable = `opus`. A brief carrying its complete code goes to `implementer` on
  haiku at xhigh (like `flow:junior-dev`); fix rounds 4–5 on opus (like `flow:senior-dev`). The pin is what a
  dispatch that names no model gets, instead of the session's model; "always specify the model" stays as the
  rule for every dispatch the skill sizes.
- The dispatch prompts shrink to what only the controller knows. SDD's dispatch-contents list (one line of
  context, the brief path, interfaces from earlier tasks, ambiguity resolutions, the report path and contract)
  is unchanged; the template boilerplate around it goes.
- Templates whose text moved are deleted, and every reference to them points at the agent.
- Whether `${CLAUDE_PLUGIN_ROOT}` is substituted in an agent's body is unconfirmed; an agent body that needs a
  plugin path gets it from the dispatch instead, unless the builder verifies the substitution.

### §4 Compaction (items 2 and 3)

1. **Size.** A test fails any `skills/*/SKILL.md` over 20,000 characters (where compaction cuts a re-attached
   skill), and `subagent-driven-development/SKILL.md` or `executing-plans/SKILL.md` over 16,000 (today 19,740
   and 18,364). It logs each skill's headroom. The room comes from §2's deletions, §3's extraction, §5's
   shorter tool and path wording, and moving whole sections into the skill's `references/`, each read at the
   step it governs (the pattern upstream already uses for the fix loop and final review). A rule is never
   dropped or reworded away to fit.
2. **Resume after compaction.** `hooks.json`'s SessionStart matcher becomes `startup|resume|clear|compact`.
   The hook reads the event's `source` from its input. On `startup`, `clear` and `compact` it injects
   using-superpowers as today; on `resume` it doesn't (the resumed transcript already holds it). On `compact`
   and `resume` it also finds every `.superpowers/sdd/<plan>/progress.md` under the project's repository root
   (a plan's workspace is deleted when it finishes, so one that exists is in flight) and adds, per ledger, one
   line: the plan path from the ledger's first line, the ledger path, and that a session executing that plan
   reads the ledger and `subagent-driven-development/references/resuming.md` before its next dispatch or
   task. No ledger, no line. An unreadable ledger is named as unreadable, not skipped.

### §5 Claude Code's own vocabulary (items 4, 5 and 14)

1. **Script paths (item 4).** Claude Code substitutes `${CLAUDE_SKILL_DIR}` and `${CLAUDE_PLUGIN_ROOT}` in a
   SKILL.md body when the skill loads (observed in this design session: the brainstorming skill's arguments
   came back with `${CLAUDE_SKILL_DIR}` resolved). Each SKILL.md names its scripts as
   `${CLAUDE_SKILL_DIR}/scripts/<name>`, and another skill's as
   `${CLAUDE_PLUGIN_ROOT}/skills/<skill>/scripts/<name>`; the twelve "run this skill's `bash scripts/x` by its
   absolute path, from the working tree you're executing in" become those. Files read later with Read
   (`references/*.md`, agent bodies) are not substituted: they name a script by its name and the SKILL.md that
   sends the reader there states the resolved directory once. Pre-approving the helper scripts with
   `allowed-tools` is done only if Claude accepts a pattern built on the substituted path; otherwise skipped.
2. **Tool names (item 5).** Where a skill says to create or update todos, it names TaskCreate/TaskUpdate, or
   TodoWrite where that is the tool present (the present one depends on Claude's version and model, so the
   text keeps the either-or and no test pins it), and says that with neither the ledger alone is the record.
   SDD's implementer is dispatched with `name: task-<N>-impl`, the ledger records that name, and fix rounds
   1–3 resume it with SendMessage. SDD's "Waiting on dispatched subagents" paragraph becomes: results arrive
   as task notifications on their own; never poll; keep working while there is local work; ListAgents only
   when a result seems lost. The "if your harness cannot…" and "without a subagent tool" branches go
   (executing-plans keeps its no-subagent fallback for the final review only if a pinned agent can't be
   dispatched; my call: remove it, since every loom launch with this copy has the Agent tool).
3. **`$` substitution (item 14).** Claude Code replaces `$ARGUMENTS`, `$ARGUMENTS[N]`, `$0`–`$9` and any name
   declared in `arguments:` in a SKILL.md body, and the same substitution reaches a skill's arguments
   (observed above). A test fails a SKILL.md containing `$` followed by a digit, or `$ARGUMENTS`, outside an
   allowlist of intended uses (the delegated controller's plan argument, §6.4). Today's bodies hold only
   `$path` and `$BRANCH_NAME` (`using-git-worktrees`), which no `arguments:` may declare.

### §6 Asking, models and the delegated controller (items 6 and 8)

1. **AskUserQuestion at four pick points (item 6)**, with the recommended option first and labelled
   "(Recommended)" where the skill recommends one:
   - brainstorming's approach pick (after the approaches message, which stays a message of its own);
   - writing-plans' execution choice: the skill names Subagent-driven and Native; the dialog carries those plus
     any option the session's instructions add (in a flow-profile repo loom's context adds Supervised and sets
     the recommendation by size, as today), up to the dialog's four;
   - finishing-a-development-branch's menu (its exact options);
   - using-git-worktrees' consent question.
   The dialog can hide the message before it, so each option's description carries its own trade-off, and a
   preview carries a code or layout comparison. Open questions (brainstorming's "why", its describing
   questions) stay plain text, as do the typed `discard` confirmation and the worktree-removal choice. Loom's
   phone already answers AskUserQuestion, previews included (`core/asks.go`), so these four become answerable
   from it.
2. **Concrete tiers (item 7):** §3.
3. **No `model` or `effort` on main-session skills (item 8, narrowed by the owner).** A skill's `model` or
   `effort` overrides the session's setting while it runs and can lower it. Only the agents (§3) and the
   delegated controller carry them; executing-plans keeps "runs well on a mid-tier session model" as advice.
4. **The delegated controller (item 8).** Upstream's opt-in "controller one layer down"
   (`using-superpowers/references/claude-code-tools.md`) becomes a skill,
   `superpowers:delegated-subagent-driven-development`, with `context: fork`, `agent: sdd-controller` and the
   plan path as its argument. Its body is the opt-in's instruction: run superpowers:subagent-driven-development
   end to end on that plan, and end with the "Rulings I made" list verbatim. It keeps the opt-in's trigger: the
   owner asks for it, or says the session model is too expensive to spend on coordination; writing-plans'
   handoff doesn't offer it. The main session relays the rulings list verbatim, never summarised (stated in
   using-superpowers, where `claude-code-tools.md`'s text lands). Only for a whole plan, as upstream says.

### §7 Worktrees, the companion, diagnosis and skill writing (items 9, 11, 12, 13)

1. **Worktrees (item 11).** using-git-worktrees names EnterWorktree as the native tool instead of "a tool with a
   name like…", keeping the git fallback. finishing-a-development-branch's "if your platform provides a
   workspace-exit tool" becomes: a worktree entered with EnterWorktree is left with ExitWorktree.
2. **diagnosing-superpowers (item 12).** Session discovery states where Claude Code keeps history:
   `$CLAUDE_CONFIG_DIR` (else `~/.claude`) `/projects/<cwd, each non-alphanumeric character as ->/<session-id>.jsonl`,
   subagent transcripts in `<session-id>/subagents/`, and `${CLAUDE_SESSION_ID}` names the current session. The rest of
   its discovery procedure (confirming identity, recording sources) stays. Loom's chat archive is a later
   injection, not this.
3. **The companion (item 9).** visual-companion.md keeps only the Claude Code launch, and adds: after pushing a
   screen that asks for a click, watch `$STATE_DIR/events` with Monitor so a click in the browser wakes the
   session; the terminal reply stays the primary feedback, and the existing "read events on your next turn"
   still applies. Loom's phone mockup tab is a read-only fetched copy (`session/mockup`), so taps there don't
   reach the companion; that relay is out of scope.
4. **writing-skills (item 13)** gains Claude Code's frontmatter fields (`when_to_use`, `argument-hint`,
   `arguments`, `allowed-tools`, `model`, `effort`, `context: fork`, `agent`, `paths`, `hooks`,
   `disable-model-invocation`, `user-invocable`), the 1,536-character listing cap on `description` plus
   `when_to_use` (it cites 1,024 from the agentskills spec), the compaction limit as a size rule, and the `$`
   substitution hazard; personal skills' path is `~/.claude/skills/`.

### §8 What doesn't change

The skills' process: brainstorming's gate, sizing and builder check; writing-plans' plan format, header blocks
(`**Spec:**`, `## Global Constraints`, `## Review Focus`) and handoff; SDD's and executing-plans' ledger,
workspace layout (`.superpowers/sdd/<plan>/`), helper scripts, review seats, five-round cap, breaker, rulings
and stops; the companion's files and key (`session/mockup` reads them unchanged); the spec and plan paths
(`docs/superpowers/specs/`, `docs/superpowers/plans/`). A plan mid-run when a launch switches copies resumes
from its ledger.

Loom's context (`session/loom_context_flow.md`) and flow's dispatch guide are unchanged. In a flow-profile repo
the context still sends brainstorming's builder check to `flow:builder-check` (its instruction is explicit and
conditional, and the session's instructions outrank a skill); elsewhere brainstorming dispatches
`superpowers:builder-check`. Folding one into the other belongs to the injection design.

### §9 Docs and rules

- `docs/claude/superpowers-coupling.md` becomes `docs/claude/updating-superpowers.md` (INDEX.md updated): how to
  pull an upstream release (`git subtree pull --prefix=flow/superpowers <url> <tag> --squash`, keep each
  deleted file deleted, re-check every specialisation in `UPSTREAM.md` against what upstream changed, re-run
  §10's tests), and the couplings that remain (the companion's files and key, the names loom's context uses).
- `flow/CLAUDE.md`'s superpowers rule is replaced: change `flow/superpowers/` only mechanically, keep
  upstream's wording elsewhere, record each change in `UPSTREAM.md`, pull releases with subtree; new agents'
  pins follow the existing pin rule (`flow/PROVENANCE.md`).
- `docs/ARCHITECTURE.md` and `flow/README.md` say flow ships superpowers.

## Testing

All in loom's suites (`go test ./...` and `bash flow/lib/test.sh`, which CI's flow workflow runs):

- each SKILL.md's size (§4.1), with headroom logged;
- every relative link inside the plugin resolves;
- no unintended `$` substitution target (§5.3);
- the names loom's context and flow rely on exist in the real text: writing-plans' "Subagent-driven" and
  "Native" and its three header blocks, brainstorming's "a small change", "a project" and builder check, the
  spec and plan paths (`TestLoomContext_TheFlowFragmentNamesTheApproaches` checks only loom's own fragment);
- the agent definitions: the §3 pins, no `Agent` in any tool list but `sdd-controller`'s, no `hooks:`
  (extend `flow/lib/check-agents.sh` to `flow/superpowers/agents/`);
- the session-start hook: using-superpowers injected on startup/clear/compact and not on resume, one line per
  in-flight ledger on compact and resume, none without a ledger, an unreadable ledger named;
- the launch: with flow on, `--plugin-dir` names `<flow root>/superpowers` beside flow's plugin dir; with flow
  off (or no nameable guard), neither;
- upstream's tests for code that still ships: the companion server (`tests/brainstorm-server/`, node with its
  `ws` dependency) and the SDD and executing-plans helper scripts (`tests/claude-code/test-sdd-workspace.sh`,
  `test-executing-plans-scripts.sh`, and `test-helpers.sh` if they need it; anything needing a real session
  goes). `flow/lib/test.sh` runs them, printing SKIPPED with the reason when node or the installed `ws` is
  missing; CI's flow workflow (`.github/workflows/flow.yml`) adds a node setup and `npm ci` in
  `tests/brainstorm-server/` so they always run there (my call). `TestRealCompanion_FindAndFetch` defaults to
  the in-repo companion scripts and still skips without node;
- an opt-in real-Claude test, like the existing `TestRealClaude_…` ones: with a `superpowers@<marketplace>`
  installed and enabled in a temp account's settings, a `claude -p` launch with loom's plugin dir reports in its
  stream-json init one `superpowers` plugin, source `superpowers@inline`, each skill once, and
  `superpowers:implementer` among its agents, and its hook events carry exactly one superpowers bootstrap
  (§1.5's probe, made repeatable).

## Delivery

Two parts (my call: part 1 is checkable as "no behaviour change" before any specialisation lands):

- **Part 1, the copy in loom:** §1, §2, §9, and the tests for embedding, the launch, links, sizes (cap only)
  and the context names. Loom's copy behaves as upstream 7.0.2 minus the other harnesses.
- **Part 2, the specialisations:** §3–§7 and their tests, including the 16,000-character targets.

## Rollout

Merge, then rebuild the daemon (launches are built in the daemon). New Claude launches with flow on get loom's
copy; running sessions keep the copy they loaded. The installed `superpowers@superpowers-marketplace` stays
installed for plain `claude`.

## Left to the builder

The exact Go embed patterns; how the hook parses its input;
the wording that replaces boilerplate and which sections move to `references/` to meet §4.1; agent body
wording beyond the moved template text; test file placement.

## Risks

- Claude's replacing of a same-named installed plugin (§1.5) is observed behaviour, not documented; a Claude
  update could change it. The opt-in real-Claude test catches it, and §1.6 is the fallback.
- The 16,000-character targets may not be reachable by moving whole sections; if not, the builder reports the
  remaining overage with the sections considered rather than trimming rules.
