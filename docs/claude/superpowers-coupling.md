# Where loom depends on superpowers

**Symptoms when an update breaks a coupling:** the phone's mockup tab stays empty while the brainstorming companion runs; a design session offers execution options the context doesn't name, or numbers them; brainstorming's builder check runs as a general-purpose subagent at the session's model; a skeleton writing-plans shaped fails `loom flow check-plan --skeleton`.

**Cause.** Superpowers is a user-level Claude plugin loom doesn't ship or pin. Loom reads the brainstorming companion's files and serves its page, and loom's flow context (`session/loom_context_flow.md`) and dispatch guide (`flow/plugin/docs/dispatch.md`) steer brainstorming and writing-plans by naming what they do. When upstream renames or reshapes one of those, nothing in loom fails loudly: the mockup reader fails closed (no mockup), and the context's prose goes quietly wrong.

**Rule:** after updating superpowers, walk the list below against the new release, and fix loom's side; never patch the installed plugin.

## Updating

1. The official marketplace (`claude-plugins-official`) pins superpowers by commit and lagged upstream by six months in 2026 (v5.1.0 while upstream shipped v7.0.2). Install from upstream's own marketplace:
   ```
   claude plugin marketplace add obra/superpowers-marketplace
   claude plugin uninstall superpowers@claude-plugins-official
   claude plugin install superpowers@superpowers-marketplace
   ```
   Later updates: `claude plugin update superpowers@superpowers-marketplace`.
2. Account config dirs link the main config dir's `plugins` entry (`account/link.go`), so one install covers every account. Running sessions keep the copy they loaded; new launches get the update.
3. Read upstream's release notes (RELEASE-NOTES.md at its root) since the last version, then walk the couplings.

## The couplings

| What loom relies on | Where loom reads it | What pins it |
|---|---|---|
| The visual companion's session dir in the worktree: .superpowers/brainstorm/&lt;session&gt;/, its state/ files server-info, server.pid and server-stopped, and its content/ screens | `session/mockup` (`Find`) | `TestFind_PicksTheNewestLiveCompanion`, `TestFind_NoMockup`; `TestRealCompanion_FindAndFetch` |
| The companion's session key (v6+): the `key` query of `server-info`'s `url`, sent as the cookie `brainstorm-key-<port>` (the companion answers `?key=` with a bootstrap page, and anything keyless with 403) | `session/mockup` (`Find`, `Fetch`) | `TestFind_ReadsTheCompanionsKey`, `TestFetch_SendsTheKeyAsTheCookie`; `TestRealCompanion_FindAndFetch` |
| The companion's page marker `window.brainstorm`, its waiting screens (named waiting*.html) and "Continuing in terminal..." page | `session/mockup` | `TestRealCompanion_FindAndFetch` |
| writing-plans' approach names, Subagent-driven and Native, unnumbered, asked after the plan unless a method was already supplied | `session/loom_context_flow.md`; dispatch guide, "Offering the execution choice" | `TestLoomContext_TheFlowFragmentNamesTheApproaches` (names only) |
| brainstorming's sizing ("a small change", "a project") and its builder check (upstream's builder-check prompt, sent to a general-purpose subagent) | `session/loom_context_flow.md`; `flow/plugin/agents/builder-check.md`; dispatch guide, "The builder check" | `TestLoomContext_TheFlowFragmentNamesTheApproaches` (names only) |
| brainstorming's spike offer (a throwaway build) | `session/loom_context_flow.md`; dispatch guide, "Dispatching during a brainstorm" | none: prose |
| The spec and plan paths, docs/superpowers/specs/YYYY-MM-DD-&lt;topic&gt;-design.md and docs/superpowers/plans/YYYY-MM-DD-&lt;feature&gt;.md | the design sessions, `loom flow costs design` (by the spec's path) | none: convention |
| writing-plans' header blocks the skeleton mirrors: `**Spec:**`, `## Global Constraints`, `## Review Focus` | `flow/lib/plan_skeleton.py`, `flow/lib/check_plan.py`, the run engine's briefs | `flow/lib/plan_skeleton_test.py`, `flow/lib/check_plan_test.py` |

To run the real-companion test against a release's scripts: set `LOOM_TEST_REAL_COMPANION` to the plugin's brainstorming scripts directory (skills/brainstorming/scripts in the installed copy or a clone) and run `CGO_ENABLED=0 go test ./session/mockup/ -run TestRealCompanion -count=1` (needs node).

## Traps

- **The companion fails closed.** A changed file layout, key scheme or marker makes `Find` or `Fetch` say "no companion", which the phone shows as no mockup tab: no error, no log line a user sees. Only `TestRealCompanion_FindAndFetch`, which is opt-in, runs the real scripts.
- **The context's tests check names, not meaning.** They pin that the fragment says Subagent-driven, Native and Supervised; they can't tell whether writing-plans still asks at the moment the fragment says it does. Read the "Execution Handoff" section of the release's writing-plans skill.
- **The fragment is capped.** It also reaches every subagent, whose context Claude passes inline only under 10,000 characters (`TestSubagentContext_FitsClaudesInlineCap`). Reword rather than add.
- **A required skeleton block breaks pending drafts.** `loom flow check-plan --skeleton` requires `## Global Constraints` and `## Review Focus` (each may be `None.`). A skeleton written before a daemon that requires them fails `loom flow draft`, and a draft parked in its question round fails every manager verdict, until both headings are added above `## Names contract`. When the skeleton's shape changes again, add the headings to pending skeletons before rebuilding the daemon.
- **Skills load from the installed copy, not the repo.** The copy under the config dir's plugins/cache/&lt;marketplace&gt;/superpowers/&lt;version&gt;/ is what sessions run; a clone of upstream is only for reading and for the real-companion test.
