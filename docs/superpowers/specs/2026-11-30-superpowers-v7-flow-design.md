# Superpowers v7 under flow

Approved in a design session with the owner, 2026-11-30 (session "changes-to-brainstorm").

## Goal

Move the installed superpowers from v5.1.0 to upstream's current release (v7.0.2, 2026-11-03) and adapt
flow so it keeps working with the new brainstorming and writing-plans and gains from what they now do.
Superpowers stays exactly as upstream ships it; every adaptation lives on loom's side.

## Background

- Flow was built from 2026-10-16 on superpowers 5.1.0 (`e4a2375c` in `installed_plugins.json`; its
  brainstorming `SKILL.md` is byte-identical to upstream's v5.1.0, `f2cbfbe`). It was never updated: the
  official marketplace (`claude-plugins-official`) still pins `f2cbfbe`. Upstream's own marketplace,
  `obra/superpowers-marketplace`, ships 7.0.2.
- Brainstorming was rebuilt in v7.0.0 (2026-10-09) and retuned in v7.0.1 and v7.0.2. What matters to flow:
  it sizes the work (a small change gets a short design doc, a project the full design), it replaces the
  spec self-review with a **builder check** (a fresh general-purpose subagent reads the design as its builder
  and lists what it would still need to ask; the session sorts the questions into answered, minor and the
  owner's, and asks the owner's in one round), it marks the decisions it made itself, and it can offer a
  throwaway spike. The spec path (`docs/superpowers/specs/YYYY-MM-DD-<topic>-design.md`), the approval gate
  and "after approval, invoke writing-plans and no other skill" are unchanged.
- Writing-plans since v6.4.1 offers two execution approaches, **Subagent-driven** and **Native**, unnumbered,
  with a recommendation, after the plan is written (or only "does it capture what you want?" when the method
  was supplied earlier). Its plans carry a `**Spec:**` line, a `## Global Constraints` block, a
  `## Review Focus` block and per-task Interfaces blocks, and since v6.4.2 they record decisions (signatures,
  tests, values), not code bodies.
- Since v6.0.0 the visual companion refuses every request without its per-session key (HTTP 403).

## Decisions

1. **Approach: steer from loom's side.** No fork, no flow-owned design skill: the adaptations go in
   `session/loom_context_flow.md`, the dispatch guide, a new agent, `loom flow check-plan` and the run
   engine's briefs, and in `session/mockup`. A future superpowers update is a plain update plus a re-check of
   the coupling guide (§5).
2. **The builder check goes to a new pinned agent, `flow:builder-check`, Sonnet at high** (owner's pin,
   2026-11-30). It complements `flow:skeleton-reviewer`: gaps at design time, flaws at draft time.
3. **Brainstorming's size sets the execution recommendation:** Native for a small change, Supervised for a
   project. All three approaches are always offered.
4. **The skeleton carries `## Global Constraints` and `## Review Focus`**, each Review Focus line owned by the
   story whose test pins it.
5. **No flow change for the decisions brainstorming marks as its own.** It hands the owner the list of its
   calls with the spec, so the owner's approval adopts them; after that they bind `flow:manager` like any
   other decision. Reversing one mid-run would undo stories already landed.

## §1 Updating superpowers and keeping the companion working

**The mockup reader (`session/mockup`).** `Fetch` today GETs `http://127.0.0.1:<port>/` with no credentials;
a v6+ companion answers 403. The reader takes the key from the `url` field of `state/server-info` (the
`key` query parameter of `http://<host>:<port>/?key=<key>`), which it already reads for the port, and sends
it as the cookie `brainstorm-key-<port>=<key>`. The cookie, not `?key=`, because `GET /?key=` returns the
companion's bootstrap page, while a request authorised by cookie returns the newest screen. When the `url`
carries no key (the v5.1.0 companion), it sends no cookie, so the reader works before and after the switch.
A garbled `url` or a 403 is "no companion", as every other doubt is now; the reader never retries without
the key. The markers the reader relies on are unchanged in v7.0.2: `window.brainstorm` in the helper,
`waiting*.html` screens, the "Continuing in terminal..." page, `state/server-info`, `state/server.pid`,
`state/server-stopped`. `server-info` is now owner-only (mode 0600), which the daemon, running as the same
user, can read.

**The switch** is the owner's, after the loom changes land and the daemon is rebuilt:

```
claude plugin marketplace add obra/superpowers-marketplace
claude plugin uninstall superpowers@claude-plugins-official
claude plugin install superpowers@superpowers-marketplace
```

Account config dirs link the main config dir's `plugins` entry (`account/link.go`), so one install covers
every account. Running sessions keep the copy they loaded; new launches get v7.

## §2 The execution choice

`session/loom_context_flow.md` and the dispatch guide's "Offering the execution choice" say:

- writing-plans asks for the execution approach **before** it writes anything (Supervised writes a skeleton,
  not a plan), and offers three, by name and unnumbered: **Subagent-driven**, **Native** and **Supervised**
  (today's text says "Subagent-Driven", "Inline Execution" and "3. Supervised").
- It recommends one, with a one-sentence reason: **Native for a small change, Supervised for a project**, by
  brainstorming's size. The owner may pick any.
- **Supervised for a small change** first steps the design up to the full written design, with its builder
  check (§3), before the skeleton: `flow:manager` answers mid-run questions only from the spec, so a short
  design doc would turn most of them into `OWNER:` cards.
- Everything after a Supervised pick is unchanged: the skeleton, `loom flow check-plan --skeleton`, the Forms,
  `loom flow estimate` and the Budget line, epics, then `/flow:draft` and `/flow:run`.

The context is loaded by every session: the new sentences replace the old option names and numbering rather
than adding to them, and the whole stays within a few lines of today's length. The flow fragment also reaches
every subagent, whose context Claude passes inline only under 10,000 characters
(`TestSubagentContext_FitsClaudesInlineCap`; about 2,500 bytes of headroom today): §2, §3 and §5's additions
to the fragment together stay under 1,000 bytes net.

## §3 `flow:builder-check`

**The agent:** `flow/plugin/agents/builder-check.md`, `model: sonnet`, `effort: high`,
`tools: Bash, Read, SendMessage`, `experimental.cacheTtl: 5m` (it never waits on a gate). Read-only, so not
in `flow/lib/guarded-agents.txt`. Its description says what it does and ends with the roster's "Pins set by
the owner; change only on their instruction.", within the lint's 400 characters.

**Its prompt** adapts upstream's `builder-check-prompt.md`:

- It is a talented builder handed the spec, with no way to talk to its author.
- It reads the spec whole, the code the spec names, and, with the Read tool, the `CLAUDE.md` of each package
  the work would touch (Claude Code loads a directory's rules only when a file under it is Read).
- It reports only the places where a builder would have to guess and a wrong guess would change the plan,
  ranked by importance, and skips what the spec explicitly leaves to the builder, what a builder could
  reasonably decide, and wording.
- It knows that a gap it misses becomes an `OWNER:` card mid-run, so a gap `flow:manager` could not settle
  from the spec is important even when it looks small.

**Its report:** one line per question, ranked,
`QUESTION: <the question> — CHANGES: <what the answer changes>`, or the single line
`NOTHING IMPORTANT LEFT`.

**Dispatch:** `session/loom_context_flow.md` gains one sentence: in a repo with a flow profile, brainstorming's
builder check goes to `flow:builder-check` with the spec's path, never to a general-purpose subagent. The rest
is upstream's: the design session sorts the questions into three piles, asks the owner's in one round, and
hands the spec over with its list of calls. Upstream runs the check for a project only; a small change gets
it only when Supervised steps its design up (§2).

**Cost:** `loom flow costs design` (`flow/lib/agent_costs.py design`) reports the builder check as its own
figure, so a retro can price it against the `OWNER:` cards it saves.

**Records of the pin:** a `## builder-check` entry in `flow/PROVENANCE.md` (the owner's instruction, this
date, why Sonnet at high: a miss costs an interruption, not a defect, and high is the drafters' effort for
judging a spec); the agent in `flow/README.md`'s roster and in the dispatch guide's agent table.

## §4 Global Constraints and Review Focus in the skeleton

**Format.** Two headings in the skeleton's head, after the file structure and before `## Names contract`:

```
## Global Constraints
- <a project-wide rule of the spec: version floors, dependency limits, naming and copy rules, platform
  requirements; exact values copied verbatim>

## Review Focus
- <an input or condition the spec implies but no test would exercise> → <the behaviour a reasonable user
  expects> (Story <id>)
```

Both headings are required in a skeleton; either body may be the single line `None.`. Review Focus holds at
most five lines, most likely first, and each names exactly one listed story, the one that owns the code and
pins the line with a test. The join already keeps the skeleton's head, so the plan carries both blocks. A
plan written by hand for `/flow:run` needs neither; the engine uses them when present.

**Checks** (`flow/lib/plan_skeleton.py`, through `loom flow check-plan --skeleton`): FAIL when either heading
is missing, or sits below `## Names contract`; when a Review Focus line names no listed story or more than
one; when Review Focus has more than five lines. `check_plan.py --json` gains `constraints` (`true` when the plan
has a Global Constraints block whose body isn't `None.`) and, on each story object, `focus` (the text of the
Review Focus lines it owns). The briefs name the sections by heading, so a mid-run plan edit moves nothing but
the stories' `focus`, which `State.Restory` carries with `Interfaces` (a refinement made in the plan).

**Who reads them:**

| Reader | Change |
|---|---|
| `flow:drafter` | Already reads the head. Its prompt adds: a story that owns a Review Focus line writes the test that pins it, in the story's own step style. |
| `flow:skeleton-reviewer` | A new check: a Review Focus line owned by a story that doesn't own its code is an `ENTRY` finding, and an input the spec clearly implies that the block misses a `SPEC` finding. |
| developers | `DeveloperBrief` names the Global Constraints section, by its heading, as binding every story. Review Focus reaches them through their own story's test step. |
| per-story review | `ReviewBrief` names the Global Constraints section by its heading, and lists the Review Focus lines the story owns, each to be pinned by a test that exercises it. |
| final review | `AntiSeamBrief` asks that every Review Focus line is pinned by a passing test and that the constraints hold across story boundaries. |

The run engine's `State` stores `constraints` and each story's `focus` from `check-plan --json`; a run saved
before this change has neither, and its briefs read as today.

## §5 Spikes, the brainstorm guide and the docs

**Spikes.** In a flow repo, a spike brainstorming offers is built by the main session itself, in its
scratchpad outside the worktree, and never committed; no developer agent is dispatched for one (developers
commit, and share the session's index). What it teaches goes into the spec. The context's sentence "A plan is
drafted from its spec, never generated from a prototype of the code" names spikes too.

**Dispatch guide** (`flow/plugin/docs/dispatch.md`): "Dispatching during a brainstorm" adds
`flow:builder-check`, for the builder check once the spec is written, and the spike rule. The agent table's row
"The plan gives the code, and fitting it into the codebase spans several files — the usual output of
brainstorming then writing-plans" is stale (writing-plans v6.4.2+ gives signatures and tests, not bodies):
a writing-plans plan goes to `flow:intermediate-dev`, which writes the bodies.

**The coupling guide.** A new `docs/claude/superpowers-coupling.md`, listed in `docs/claude/INDEX.md`, names
every place loom depends on superpowers, each with its file and the test that pins it:

- the companion: `.superpowers/brainstorm/<session>/state/` files, the key in `server-info`'s `url`, the
  cookie name, the `window.brainstorm` marker, the waiting and "Continuing in terminal" screens
  (`session/mockup`, `TestRealCompanion_FindAndFetch`);
- writing-plans' approach names and when it asks (`session/loom_context_flow.md`, the dispatch guide);
- the builder check's dispatch (`session/loom_context_flow.md`, `flow:builder-check`);
- the spec and plan paths (`docs/superpowers/specs/`, `docs/superpowers/plans/`);
- the plan header blocks the skeleton mirrors (`**Spec:**`, `## Global Constraints`, `## Review Focus`);
- how to update: the install commands of §1, then the guide's checks.

**Other docs:** `session/README.md` (the mockup reader's paragraph) and `USAGE.md` (the companion line) say the
reader sends the companion's key. `session/CLAUDE.md` is at its budget and gains nothing.

## Testing

- `session/mockup/mockup_test.go`: the fake companion gains the key gate; the reader with a keyed `url` gets
  the screen, a keyless request gets 403 and reads as no companion, a keyless `url` (v5.1.0) sends no cookie and
  still reads the screen from an ungated fake, and a garbled `url` is no companion.
- `TestRealCompanion_FindAndFetch`, run once by hand against v7.0.2's scripts
  (`LOOM_TEST_REAL_COMPANION=<scripts dir>`).
- A context test (beside `TestLoomContext_TheFlowFragmentFollowsTheSetting`) pins the three approach names,
  the size rule and the builder-check sentence in the flow fragment; `TestSubagentContext_FitsClaudesInlineCap`
  bounds its size.
- `flow/lib/check-agents.sh` lints the new agent's frontmatter and description.
- `flow/lib/plan_skeleton_test.py`: each new FAIL, both bodies as `None.`, and a passing skeleton with both
  blocks; `flow/lib/check_plan_test.py`: `constraints` and `focus` in `--json`, absent without the blocks.
- `internal/flowrun` brief tests: the new lines in `DeveloperBrief`, `ReviewBrief` and `AntiSeamBrief`, and
  unchanged briefs for a plan without the blocks and for a state saved before the change.
- `flow/lib/agent_costs_test.py`: the builder check's figure in `design`.
- The repo gates: `CGO_ENABLED=0 go test ./...`, `flow/lib/test.sh`, `go vet`, gofmt, the CLAUDE.md lint.

## Measurement and Wrong-if

- **Builder check.** Over the next five Supervised runs, compare `OWNER:` cards per story with the five before.
  Wrong if they don't fall; then fold the check into the skeleton review or drop it.
- **Review Focus.** Wrong if, over the next five runs, final reviews never find a Review Focus line unpinned and
  the first reviews' findings on implied inputs don't fall; then drop the block from the skeleton.
- **Size steer.** Wrong if the owner overrides the recommendation in most of the next ten design sessions.

## Rollout

1. Before the daemon is rebuilt, add `## Global Constraints` and `## Review Focus`, each `None.` or filled, above
   `## Names contract` in every skeleton not yet drafted and every draft parked in its question round, in every
   flow repo: the rebuilt check requires both (the owner kept them required, 2026-11-30), and a parked draft's
   manager verdicts fail it until they're there. The FAIL line names what to add.
2. Land the loom changes; rebuild the daemon (it serves the mockups and writes the context).
3. The owner switches superpowers (§1) and runs `TestRealCompanion_FindAndFetch` against v7.0.2's scripts.
4. The next design session in a flow repo is the live check: approach names, the size recommendation, the
   builder check through `flow:builder-check`, and a skeleton with both blocks passing `check-plan --skeleton`.

## Out of scope

- Flow adopting writing-plans' Native or subagent-driven helpers (`sdd-workspace`, `task-brief`), or
  `diagnosing-superpowers`.
- A headless design stage (the flow pipeline epic's part 3).
- Any change to superpowers itself.
