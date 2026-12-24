# Upstream

Loom's copy of superpowers, specialised for Claude Code. Design:
[`docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md`](../../docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md).

- Upstream: https://github.com/obra/superpowers
- Version: v7.1.0, commit `522986dabe61efd8bee711a6ffe30df679cf6195`
- Claude Code: the specialisations were last checked against 2.1.355 (2026-12-23); the next check reads its
  changelog from there for the tools and fields the skills name
- Prefix: `flow/superpowers`, a squashed `git subtree`

## Taking a release

```
git subtree pull --prefix=flow/superpowers https://github.com/obra/superpowers <tag> --squash
```

Keep each file deleted below deleted (a conflict on one is upstream changing it: `git rm` it again, and when it
is a dispatch template or `claude-code-tools.md`, make upstream's change in the agent or skill that holds its
text, as specialisations 3 and 9 name them), then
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
   `tests/brainstorm-server/` (less `windows-lifecycle.test.sh`) and `tests/claude-code/test-sdd-workspace.sh`,
   `test-executing-plans-scripts.sh` and `test-worktree-finishing-mechanics.sh`. `hooks/hooks.json` runs `session-start` with `"$BASH"` under `"shell": "bash"` (no PATH lookup,
   as upstream's `run-hook.cmd` did), and the script emits Claude Code's output only. `using-superpowers`' platform list became a pointer to `claude-code-tools.md`;
   `writing-skills` and `executing-plans` lost their links to the removed references. The companion
   (`server.cjs`) reads its version from `.claude-plugin/plugin.json` instead of the Codex manifest, and
   `branding.test.js` follows.
2. **The companion's stop tests run on Nix (loom's tests).** `tests/brainstorm-server/stop-server.test.sh`'s
   three impostor processes sleep in node instead of a renamed `sleep(1)`, which a multicall coreutils runs as
   the program its argv[0] names and so exits at once.
3. **The dispatch templates are pinned agents (spec §3).** `agents/implementer.md`, `task-reviewer.md`,
   `re-reviewer.md`, `code-reviewer.md` and `builder-check.md` hold the prompt text of
   `subagent-driven-development/{implementer,task-reviewer,re-review}-prompt.md`,
   `requesting-code-review/code-reviewer.md` and `brainstorming/builder-check-prompt.md` (deleted), with each
   controller-filled placeholder turned into "your dispatch names/gives"; `agents/sdd-controller.md` holds
   `claude-code-tools.md`'s orchestrator instruction. Models and tools as `flow/PROVENANCE.md` records. SDD
   (process graph, template lines, the no-subagents contract, Model Selection's named tiers and pin
   fallback), its `fix-loop.md` and `final-review.md`, requesting-code-review (which gained the old template's
   example output as "What comes back"), brainstorming's builder check and executing-plans' final review
   dispatch the agents by `superpowers:<name>`. Brainstorming's and executing-plans' "without a subagent tool"
   fallbacks went with the templates they read (spec §5.2).
4. **The SessionStart hook re-orients a compacted or resumed session (spec §4.2).** `hooks.json` matches
   `startup|resume|clear|compact`; `session-start` reads the event's `source`, skips the bootstrap on resume,
   and on compact and resume adds one line per `.superpowers/sdd/*/progress.md` in the project's repository:
   the plan its first line names, the ledger, and `references/resuming.md` to read first.
5. **Scripts are named by substituted paths (spec §5.1).** SDD's and executing-plans' SKILL.md name their
   scripts as `${CLAUDE_SKILL_DIR}/scripts/<name>` and SDD's from executing-plans as
   `${CLAUDE_PLUGIN_ROOT}/skills/subagent-driven-development/scripts/<name>`, saying once that they run from the
   working tree being executed in; `fix-loop.md` and `final-review.md` (read later, unsubstituted) name
   `<scripts>`, the directory SKILL.md names; brainstorming names `visual-companion.md` and its `scripts/`
   through `${CLAUDE_SKILL_DIR}`. `allowed-tools` is not added: whether it accepts a substituted path can't be
   checked without a live session.
6. **Claude Code's tools by name, no other-harness branches (spec §5.2).** Todos name TaskCreate/TaskUpdate or
   TodoWrite (the ledger alone with neither); SDD's waiting paragraph says results arrive as task
   notifications (ListAgents when one seems lost) instead of bounded waits; the "no subagent tool" branches
   (SDD's When-to-Use node, executing-plans' description and When-to-Use bullet and graph label, SDD's
   "without bash" fallback) are gone. SDD gives no dispatch a name: with agent teams on, a named agent loses
   its preloaded skills and wakes only the main session, and a name doesn't resume an agent after a restart
   (until 2026-12-23 loom named its implementer `task-<N>-impl`). As upstream does, it records the
   implementer's agent identity from the dispatch result and resumes that agent: here its ID, ledgered as
   `Task <N>: implementer <ID>`, with SendMessage. `fix-loop.md` resumes the last ID the ledger records for the
   task, and falls back to a fresh implementer, ledgered with its round
   (`Task <N>: implementer <ID> (round <R>)`), where that ID can't be resumed (the ledger is from another
   session), where upstream's fallback is for a harness that can't message a live subagent. `resuming.md` has a task whose last line is that ID checked before it is dispatched again, and
   where that line ends in a round it goes on with the fix loop instead. `handling-reports.md` holds that an
   implementer which only waits for a work-queue job has not reported, and that a job's message which comes to
   the controller, or an implementer silent after its job's end, has the controller send it the result. SDD
   opens that file for a report with no status too (`Any other status, or none`), since such a report gives
   none: the file has the controller ask for the status, but for a report that says only that nothing has
   changed, after which the last report stands.
7. **SDD and executing-plans fit the compaction cut with room (spec §4.1).** SDD's "When to Use" and "The
   Process" moved whole into `references/when-to-use.md` and `references/process.md`, and executing-plans'
   "The Process" into `references/process.md`, each with a pointer where it stood; both skills are under 16,000
   characters (`TestSuperpowers_SkillsFitTheCompactionCut`).
8. **AskUserQuestion at the four pick points; Claude Code's worktree tools (spec §6.1, §7.1).** Brainstorming's
   approach pick, writing-plans' execution choice (plus options the session's instructions add), finishing's
   menu and using-git-worktrees' consent question are AskUserQuestion dialogs; open questions, the typed
   `discard` and the worktree-removal choice stay text. using-git-worktrees names `EnterWorktree` as the
   native tool; finishing leaves an entered worktree with `ExitWorktree`.
9. **The delegated controller is a skill (spec §6.4).** `skills/delegated-subagent-driven-development/` is a
   forked skill (`context: fork`, `agent: superpowers:sdd-controller`, the plan as its argument) carrying
   `claude-code-tools.md`'s "controller one layer down" option, which using-superpowers now names in place of
   the pointer to that file (deleted), with the rule to relay the rulings list verbatim.
   `agents/sdd-controller.md` also says to give no dispatch a name (2026-12-23): the controller is itself a
   subagent, so with agent teams on a named agent's end never reaches it and it sleeps until someone messages
   it; the agent says it too because a compaction may cut SDD's rule.
10. **The companion, diagnosis and skill writing speak Claude Code (spec §7.2–§7.4).** visual-companion.md keeps
    only Claude Code's launch and adds a Monitor on `$STATE_DIR/events` so a browser click wakes the session;
    diagnosing-superpowers names Claude Code's history paths (`session-discovery.md`) and the current session's
    id (`${CLAUDE_SESSION_ID}`, in its SKILL.md); writing-skills names Claude Code's frontmatter fields, its
    1,536-character listing cap, the compaction cut and the argument-substitution trap.
11. **The final review's polish (2026-12-02 review minors).** `final-review.md`'s fix wave dispatches a
    `superpowers:implementer`; SDD says "the reviewer agent" where it said template; writing-plans' recommended
    option's description ends with the one-sentence reason, since the dialog can hide the message.
12. **Flow's design steering (2026-12-02, `docs/superpowers/specs/2026-12-02-flow-injections-into-superpowers-design.md`).**
    writing-plans opens with "In a Repo with a Flow Profile": where `loom flow conf status` names a profile and the
    repo's CLAUDE.md has no supervised option, and no method was chosen yet, it asks for the approach before writing,
    offering **Supervised** beside Subagent-driven and Native, and on Supervised follows flow's
    `docs/design-session.md` instead of writing a plan; Supervised's description ends at `loom flow submit <plan>`,
    the flow pipeline's handover to the owner's gates (`docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`).
    Brainstorming's "Do recon" sends lookups to `flow:glance` and
    premises to `flow:recon`, never Explore or a developer, and its spike stays in the scratchpad. `builder-check`
    carries `experimental.cacheTtl: 5m`, the owner's pin from flow's retired builder check. This steering lived in loom's
    context fragment (`session/loom_context_flow.md`) before.
13. **The builder check reads the repo and weighs owner-only gaps (2026-12-02, the owner's instruction after the
    flow injections' final review).** `agents/builder-check.md` gains flow's retired builder check's two paragraphs:
    for a software design in the repo it also reads the code the design names and each touched package's CLAUDE.md,
    and it weighs a gap only the partner could close as important, since a plan's agents settle open questions from
    the design alone; plus a read-only line for its Bash. Unproven: `flow/PROVENANCE.md` holds the measurement that
    keeps or drops it.
14. **v7.1.0's additions get the same treatment (2026-12-23).** The pull's conflicts were the files of 1, re-deleted
    (with upstream's new `docs/releasing.md`), and text 3, 5, 6, 8 and 10 had changed. Its new
    `tests/claude-code/test-worktree-finishing-mechanics.sh` is kept and runs in `flow/lib/test.sh`: it runs the
    snippets of the two skills 8 changed, read from loom's copy. `hooks/session-start` stays a
    bash script, since `hooks.json` starts it with `"$BASH"` (upstream's became POSIX `sh` for hosts without bash),
    and takes upstream's escape functions (bash 4+'s substitutions, `replace_all` on 3.x), whose result its ledger
    lines read from `using_superpowers_escaped` too. The implementer template's new opening (the brief starts with
    the plan header) is in `agents/implementer.md`, and `claude-code-tools.md`'s second list to relay, "Deferred
    minors", is in `agents/sdd-controller.md`, the delegated skill and using-superpowers. Executing-plans runs its
    scripts with upstream's `bash` prefix on the substituted paths, and requesting-code-review's "Executing a plan?"
    paragraph names the agent where upstream names the template. To stay under their 16,000 characters,
    executing-plans' "Branch before your first edit" paragraph and its excuse row moved whole into its
    `references/branch-guard.md` (as upstream moved SDD's), and SDD's "recovery map" ledger bullet into
    `references/resuming.md`. Merged with the no-names rule of 6, SDD was 31 characters past the cap again, so its
    brief bullet lost the aside "as the old template did" and its agent line reads "the rest of its
    instructions" (2026-12-24); no rule went. using-git-worktrees' new base-commit check names `EnterWorktree`, which takes no
    base ref and starts from the remote default branch unless the `worktree.baseRef` setting is `head`;
    visual-companion.md drops upstream's new Cursor launch with the others. Two changes follow Claude Code rather
    than upstream: brainstorming's approach pick asks for no preview (2.1.339 removed option previews from the
    terminal's question dialog, whose schema now refuses the field), and using-superpowers' checklist line says
    what to do with neither to-do tool (2.1.268 offers them on older models only).
