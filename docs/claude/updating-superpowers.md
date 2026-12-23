# Updating loom's superpowers

**Symptoms when an upstream release breaks something:** a specialisation listed in `flow/superpowers/UPSTREAM.md` is gone after a pull; the phone's mockup tab stays empty while the brainstorming companion runs; a design session in a flow-profile repo doesn't offer Supervised, or offers it only after writing a plan; brainstorming's builder check runs as a general-purpose subagent; a skeleton writing-plans shaped fails `loom flow check-plan --skeleton`.

**Cause.** Loom ships its own copy of superpowers, specialised for Claude Code, at `flow/superpowers/`: a squashed `git subtree` of [obra/superpowers](https://github.com/obra/superpowers) with loom's changes as ordinary commits on top (design: `docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md`). Every Claude launch with flow on loads it with `--plugin-dir <hooks folder>/flow/superpowers`, and Claude loads it in place of any installed `superpowers@<marketplace>`. An upstream release changes the text loom specialised, the companion loom reads, or the names loom's context uses, and none of them fails loudly.

**Rule:** take a release only with the subtree pull below, keep each deleted file deleted, and re-check every specialisation and coupling before merging.

## Taking a release

1. Read upstream's `flow/superpowers/RELEASE-NOTES.md` (after the pull) or its GitHub copy from the version `flow/superpowers/UPSTREAM.md` names to the new tag.
2. Pull it:
   ```
   git subtree pull --prefix=flow/superpowers https://github.com/obra/superpowers <tag> --squash
   ```
   A conflict on a file loom deleted (another harness's manifest, upstream's docs or tests) is upstream changing it: `git rm` it again. When the deleted file is a dispatch template or upstream's reference of Claude Code's tools, read upstream's diff of it first and make the same change in the agent or skill that holds its text (`flow/superpowers/UPSTREAM.md`, specialisations 3 and 9). A conflict in a skill is upstream changing text loom specialised: keep loom's change and take upstream's.
3. Walk `flow/superpowers/UPSTREAM.md`'s specialisations against upstream's diff (`git diff <old squash>..<new squash> -- flow/superpowers`): each must still hold, and a new upstream section may need the same treatment (another harness's branch, a dispatch template, a script path). Update the version and commit there.
4. Run `bash flow/lib/test.sh` (upstream's helper-script and companion tests among flow's), `go test ./flow/ ./session/...` (sizes, links, substitution targets, removed files, the names below), and, once, the opt-in `TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne` (`LOOM_TEST_REAL_CLAUDE=1`).
5. A running session keeps the copy its launch wrote; new launches get the update once the daemon is rebuilt.

## The couplings

| What loom relies on | Where loom reads it | What pins it |
|---|---|---|
| Claude loads a `--plugin-dir` plugin named `superpowers` in place of an installed one | `prepareHooks` (`session/subagent_hooks.go`) | `TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne` (opt-in) |
| The visual companion's session dir in the worktree: .superpowers/brainstorm/&lt;session&gt;/, its state/ files server-info, server.pid and server-stopped, and its content/ screens | `session/mockup` (`Find`) | `TestFind_PicksTheNewestLiveCompanion`, `TestFind_NoMockup`; `TestRealCompanion_FindAndFetch` |
| The companion's session key: the `key` query of `server-info`'s `url`, sent as the cookie `brainstorm-key-<port>` (keyless requests get 403) | `session/mockup` (`Find`, `Fetch`) | `TestFind_ReadsTheCompanionsKey`, `TestFetch_SendsTheKeyAsTheCookie`; `TestRealCompanion_FindAndFetch` |
| The companion's page marker `window.brainstorm`, its waiting screens (named waiting*.html) and "Continuing in terminal..." page | `session/mockup` | `TestRealCompanion_FindAndFetch` |
| writing-plans' approach names, Subagent-driven and Native, and its header blocks `**Spec:**`, `## Global Constraints`, `## Review Focus` | writing-plans' own "In a Repo with a Flow Profile" section; `flow/plugin/docs/design-session.md`, "Offering the execution choice"; `flow/lib/plan_skeleton.py`, `flow/lib/check_plan.py` | `TestSuperpowers_NamesLoomReliesOn`; `TestSuperpowers_WritingPlansCarriesTheFlowBranch`; `flow/lib/check_plan_test.py` |
| brainstorming's sizing ("A small change", "A project") and its builder check | writing-plans' flow section (its recommendation); `flow/superpowers/agents/builder-check.md`; `flow/plugin/docs/design-session.md`, "The builder check"; `loom flow costs design` (by agent type) | `TestSuperpowers_NamesLoomReliesOn`; `TestSuperpowers_AgentsCarryTheirPins` |
| brainstorming's spike offer (a throwaway build) and its recon | brainstorming's own lines (scratchpad; `flow:glance`, `flow:recon`); `flow/plugin/docs/design-session.md`, "Dispatching during a brainstorm" | `TestSuperpowers_BrainstormingRoutesItsLookups` |
| The spec and plan paths, docs/superpowers/specs/YYYY-MM-DD-&lt;topic&gt;-design.md and docs/superpowers/plans/YYYY-MM-DD-&lt;feature&gt;.md | the design sessions, `loom flow costs design` (by the spec's path) | `TestSuperpowers_NamesLoomReliesOn` (the dirs) |

`TestRealCompanion_FindAndFetch` runs loom's copy of the companion by default (it needs node); point `LOOM_TEST_REAL_COMPANION` at another release's skills/brainstorming/scripts to check that one.

## Traps

- **The companion fails closed.** A changed file layout, key scheme or marker makes `Find` or `Fetch` say "no companion", which the phone shows as no mockup tab: no error, no log line a user sees.
- **The companion's default-branding tests read telemetry from the environment.** A loom session sets `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, which turns the companion's remote logo off; `flow/lib/test.sh` unsets it for the companion's tests. Run them by hand the same way.
- **The skills' tests check names, not meaning.** `TestSuperpowers_WritingPlansCarriesTheFlowBranch` pins that writing-plans names `loom flow conf status`, Supervised and the design-session guide; it can't tell whether the question still comes before the plan. After an upstream rewrite of writing-plans' opening or its "Execution Handoff", read both: the flow section must still run first and hand a Supervised session to the guide.
- **The fragment is capped.** It also reaches every subagent, whose context Claude passes inline only under 10,000 characters (`TestSubagentContext_FitsClaudesInlineCap`). Reword rather than add.
- **A skill past ~5,000 tokens loses its tail after a compaction.** `TestSuperpowers_SkillsFitTheCompactionCut` caps every SKILL.md at 20,000 characters, and subagent-driven-development and executing-plans at 16,000 (`skillSizeTargets` in `flow/superpowers_test.go`); an upstream release that grows one past it needs a section moved into its `references/`. Upstream keeps those two just under its own 20,000 bytes, so most releases that touch them do.
- **Claude Code moves under the specialisations too.** They name its tools and fields (AskUserQuestion, EnterWorktree, the to-do tools, skill frontmatter), and a Claude Code release that drops one fails only in a live session: 2.1.339 removed option previews from the terminal's question dialog while brainstorming still asked for one. `flow/superpowers/UPSTREAM.md` names the Claude Code version last checked; read Claude Code's changelog from there, and compare each tool the skills name with its schema in a current session.
- **Claude's replacing of a same-named plugin is observed, not documented.** A Claude update could load both copies; the opt-in real-Claude test catches it, and the spec's §1.6 is the fallback (the launch's settings turning the installed copy off).
- **A required skeleton block breaks pending drafts.** `loom flow check-plan --skeleton` requires `## Global Constraints` and `## Review Focus` (each may be `None.`). When writing-plans' header blocks change, add the new headings to pending skeletons before rebuilding the daemon.
