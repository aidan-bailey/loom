# Superpowers v7 under flow Implementation Plan

> **For agentic workers:** executed inline (owner's choice, 2026-11-30): one work package, one commit. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Keep flow working with superpowers v7.0.2's brainstorming and writing-plans, and use their builder check, sizing and plan blocks.

**Architecture:** Superpowers stays as upstream ships it. Loom adapts on its side: the mockup reader sends the companion's key, the flow context names the new approaches and routes the builder check to a new pinned agent, the skeleton gains Global Constraints and Review Focus (checked by `check-plan`, read by the drafters and the run engine's briefs), and a coupling guide lists every dependency for the next update.

**Tech Stack:** Go (`session/mockup`, `core`, `internal/flowrun`, `internal/cli`), Python (`flow/lib`), Markdown prompts and guides (`flow/plugin`, `session/loom_context_flow.md`, `docs/claude`).

**Spec:** `docs/superpowers/specs/2026-11-30-superpowers-v7-flow-design.md`

## Global Constraints

- Commit by pathspec (`git commit -- <paths>`), never `-a`, `git add -A` or `.`; scratch files stay out of the worktree.
- Builds and tests go through `loom job run`/`loom job submit`, not bare `go test`; Go tests run with `CGO_ENABLED=0`.
- The subagent context (`subagentContextFile(head, true)`) stays under 10,000 bytes (`TestSubagentContext_FitsClaudesInlineCap`); the flow fragment grows by under 1,000 bytes net.
- `session/CLAUDE.md` gains nothing (at its budget). Package `CLAUDE.md` edits keep `go run ./tools/claudemd` passing.
- Agent descriptions stay under 400 characters (`flow/lib/check-agents.sh`); no word from `flow/lib/banned-tokens.txt` in any agent, skill or doc.
- A run state saved before this change (no `constraints`, no story `focus`) produces exactly today's briefs.

## Review Focus

- A v5.1.0 companion (`server-info` with no `url`, or a `url` without `key`) → the mockup reader still fetches its screen, with no cookie.
- A `server-info` whose `url` doesn't parse → no companion, never a keyless fetch of a v7 companion.
- A plan joined from an old skeleton (neither block) → `check-plan --json` omits `constraints` and story `focus`; the run's briefs are unchanged.
- A Review Focus bullet wrapped onto an indented continuation line → its `(Story <id>)` owner is still found.
- A mid-run plan edit that changes a story's Review Focus lines → `State.Restory` moves them, like Interfaces.

## Refinement of the spec

§4 said `check_plan.py --json` gives `constraints` as a line range and `focus` as `{line, story}` objects. Briefs that cite line ranges would need `Restory` to move them on every mid-run plan edit. Instead the briefs name the section by its heading, `--json` gives `constraints` as `true` when the plan has a Global Constraints section whose body isn't `None.`, and each story object carries `focus`, the text of the Review Focus lines it owns, which `Restory` moves with `Interfaces`. WP4 updates the spec's sentence.

---

### WP1: The companion's session key in the mockup reader

**Files:**
- Modify: `session/mockup/mockup.go` (`Companion`, `Find`, `Fetch`)
- Modify: `core/mockup.go:103` (the `Fetch` call)
- Test: `session/mockup/mockup_test.go`, `session/mockup/realcompanion_test.go`
- Docs: `session/README.md` (the mockup reader's paragraph), `USAGE.md:728` (the companion line)

**Interfaces:**
- Produces: `Companion.Key string`; `func Fetch(ctx context.Context, port int, key string) (string, error)`; `const cookiePrefix = "brainstorm-key-"`.

- [ ] **Step 1: Failing tests.** In `mockup_test.go`:
  - `brainstormDir` gains a `key string` parameter: with a key, `server-info` carries `"url":"http://localhost:<port>/?key=<key>"`; with `""`, no `url` field (the v5.1.0 shape). Update every caller (pass `""`).
  - `TestFind_ReadsTheCompanionsKey`: a `server-info` with a keyed `url` → `c.Key == "k123"`; without `url` → `c.Key == ""`; with `"url":"::not a url"` → `ok == false`.
  - `gated(key string, page string) http.HandlerFunc`: answers 403 unless the request has cookie `brainstorm-key-<port>` (port from `r.Host`) equal to `key`, else `text/html` with `page`.
  - `TestFetch_SendsTheKeyAsTheCookie`: `Fetch(ctx, port, "k123")` against `gated("k123", companionPage)` returns `companionPage`.
  - `TestFetch_WithoutTheKeyIsRefused`: `Fetch(ctx, port, "")` against `gated("k123", …)` errors, the error names `403`, and `errors.Is(err, ErrNotRunning)` is false.
  - `TestFetch_NoKeyNoCookie`: against an ungated handler that asserts `r.Header.Get("Cookie") == ""`, `Fetch(ctx, port, "")` returns the page.
  - Existing `Fetch(ctx, port)` calls become `Fetch(ctx, port, "")`.
- [ ] **Step 2: Run, expect compile failure.** `loom job run -d "mockup tests" -- sh -c 'CGO_ENABLED=0 go test ./session/mockup/'`
- [ ] **Step 3: Implement.**
  - `Find` decodes `{"port": int, "url": string}`. When `url != ""`: `url.Parse`; on error → `Companion{}, false, nil`; else `Key = u.Query().Get("key")`.
  - `Fetch(ctx, port, key)`: when `key != ""`, `req.AddCookie(&http.Cookie{Name: cookiePrefix + strconv.Itoa(port), Value: key})`. The rest is unchanged: a 403 is the existing "answered %d" error.
  - Doc comments: `Find` says it reads the key from `server-info`'s `url` (companion v6+); `Fetch` says why a cookie and not `?key=` (the query returns the companion's bootstrap page, not the screen).
  - `core/mockup.go:103`: `mockup.Fetch(context.Background(), look.c.Port, look.c.Key)`.
  - `realcompanion_test.go`: `Fetch(ctx, c.Port, c.Key)`; the last call `Fetch(ctx, started.Port, "")`. Add `assert.NotEmpty(t, c.Key, "a v6+ companion's server-info carries its key")` only when the started JSON has a `url` with `key=` (so the test still passes against v5.1.0's scripts).
- [ ] **Step 4: Run, expect PASS.** Same command, plus `loom job run -d "core mockup tests" -- sh -c 'CGO_ENABLED=0 go test ./core/ -run Mockup'`.
- [ ] **Step 5: Docs.** `session/README.md`: `Find` returns the key from `server-info`'s `url`; `Fetch(ctx, port, key)` sends it as cookie `brainstorm-key-<port>`, and a companion that names no key gets none. `USAGE.md:728`: one clause that loom sends the companion's session key.
- [ ] **Step 6: Commit.** `fix(session): send the brainstorm companion's session key`, with the files above.

### WP2: The flow context and the execution choice

**Files:**
- Modify: `session/loom_context_flow.md`
- Modify: `flow/plugin/docs/dispatch.md` ("Offering the execution choice", lines 10–25; "Dispatching during a brainstorm", lines 633–664; the developer table row at line 556)
- Test: `session/loom_context_test.go`

- [ ] **Step 1: Failing test.** `TestLoomContext_TheFlowFragmentNamesTheApproaches` in `session/loom_context_test.go`: `string(loomContextFlow)` contains `Subagent-driven`, `Native`, `**Supervised**`, `flow:builder-check`, `small change`, `spike`; doesn't contain `3. Supervised`, `Inline Execution`, `option 3`.
- [ ] **Step 2: Run, expect FAIL.** `loom job run -d "context tests" -- sh -c 'CGO_ENABLED=0 go test ./session/ -run LoomContext'`
- [ ] **Step 3: Rewrite the fragment.** In `session/loom_context_flow.md`, replace from "In a repo where" up to "For option 3 the design session" with:

  > In a repo where `loom flow conf status` names a profile and whose own CLAUDE.md defines no supervised option, brainstorming's builder check goes to `flow:builder-check` with the spec's path, never to a general-purpose subagent, and `superpowers:writing-plans` asks for the execution approach before it writes anything, offering **Supervised** beside Subagent-driven and Native: "a skeleton now; `/clear`, then `/flow:draft <plan>`; `/clear`, then `/flow:run <plan>`: drafters write the stories, then loom's run engine runs them story by story with the pinned roster, and asks the manager what the spec doesn't settle." It recommends Native for work brainstorming sized as a small change and Supervised for a project, with the reason in one sentence; Supervised for a small change first writes the full design, with its builder check. For Supervised the design session

  and replace "A plan is drafted from its spec, never generated from a prototype of the code." with "A plan is drafted from its spec, never from a brainstorm's spike or a prototype of the code; a spike stays in the scratchpad, uncommitted." The rest is unchanged.
- [ ] **Step 4: Run, expect PASS**, including `TestSubagentContext_FitsClaudesInlineCap`: `loom job run -d "session tests" -- sh -c 'CGO_ENABLED=0 go test ./session/'`. Check the growth: `wc -c session/loom_context_flow.md`, under 2,939.
- [ ] **Step 5: Dispatch guide.**
  - "Offering the execution choice": writing-plans now offers **Subagent-driven** (a fresh subagent per task, reviewed between tasks) and **Native** (the session implements every task, then one whole-branch review), unnumbered, with a recommendation. In a flow repo it asks before writing anything and offers **Supervised** beside them. It recommends Native for a small change and Supervised for a project, by brainstorming's size. Supervised for a small change first writes the full design, with the builder check, because `flow:manager` answers only from the spec. Drop "3." from the Supervised paragraph.
  - "Dispatching during a brainstorm": add `flow:builder-check` to "Safe to reach for mid-design" (once the spec is written: the builder check, see [the builder check](#the-builder-check)), and a paragraph: a spike brainstorming offers is built by the session itself in its scratchpad, never committed, never by a developer; what it teaches goes into the spec; a plan is never drafted from it.
  - Line 556: "The plan gives the code, and fitting it into the codebase spans several files — the usual output of brainstorming then writing-plans" → "The plan gives the code, or a writing-plans plan gives signatures and tests for the developer to fit, and fitting it spans several files".
- [ ] **Step 6: Commit.** `feat(session,flow): the flow context offers Subagent-driven, Native and Supervised by size`, with the three files.

### WP3: `flow:builder-check`

**Files:**
- Create: `flow/plugin/agents/builder-check.md`
- Modify: `flow/PROVENANCE.md` (a `## builder-check` section, alphabetical, before `## code-quality-reviewer`), `flow/README.md:12` and `flow/CLAUDE.md:3` (the roster: 16 agents), `flow/plugin/docs/dispatch.md` (a `### The builder check` subsection under "Dispatching during a brainstorm", and a row in the work-shape table at line 599: "Brainstorming's builder check, once the full design is written | `flow:builder-check`", above the skeleton-reviewer row)
- Modify: `flow/lib/agent_costs.py` (`design_json`, the `design` report), `flow/lib/agent_costs_test.py`

**Interfaces:**
- Produces: agent type `flow:builder-check`; report lines `QUESTION: <q> — CHANGES: <what the answer changes>` or `NOTHING IMPORTANT LEFT`; `design_json(...)["builder_check"]` (usd cells, `usd_cells(Usage())` when none).

- [ ] **Step 1: The agent.** `flow/plugin/agents/builder-check.md`:

  ```markdown
  ---
  name: builder-check
  description: Reads a design session's finished spec as the builder who must plan from it, with no way to ask its author, and lists the places a builder would have to guess and a wrong guess would change the plan, ranked. Brainstorming's builder check in a flow repo. Read-only. Sonnet at high by the owner's instruction (2026-11-30). Pins set by the owner; change only on their instruction.
  model: sonnet
  effort: high
  tools: Bash, Read, SendMessage
  experimental:
    cacheTtl: 5m
  ---
  ```

  Body, in the roster's voice:
  - **Role.** You are a talented builder in the spec's domain, handed a design document to plan from. You will not be able to talk to the person who wrote it. You work in the repository the session is in; its CLAUDE.md files are your rules.
  - **Read.** The dispatch gives the spec's path. Read the spec whole. Read the code it names, by grep and line range. With the Read tool, open the `CLAUDE.md` of each package the work would touch: Claude Code loads a directory's rules only when a file under it is Read.
  - **Report only gaps that matter.** Places where you would have to guess and a wrong guess changes the plan. Rank them by importance. Skip what the spec explicitly leaves to the builder, what you could reasonably decide yourself, and wording.
  - **Why it matters here.** In a flow repo the plan's stories are drafted and built by agents that answer open questions from the spec alone; a question the spec doesn't settle stops the run and goes to the owner. So a gap the spec leaves that only the owner could settle is important even when it looks small.
  - **Report.** One line each, ranked: `QUESTION: <the question> — CHANGES: <what the answer changes about the plan>`. With nothing important left, the single line `NOTHING IMPORTANT LEFT`.
  - **Read-only.** You report and never edit a file. `Bash` is for inspection: no `git add`/`commit`/`checkout`/`restore`/`stash`/`reset`/`clean`.
- [ ] **Step 2: Lint.** `loom job run -d "flow agent lint" -- bash flow/lib/check-agents.sh`. Expected: PASS.
- [ ] **Step 3: Records.**
  - `PROVENANCE.md` `## builder-check`: "2026-11-30, a new agent at `model: sonnet`, `effort: high`, `cacheTtl: 5m`, on the owner's instruction in the superpowers v7 design (`docs/superpowers/specs/2026-11-30-superpowers-v7-flow-design.md` §3). It takes brainstorming v7's builder check, which upstream sends to a general-purpose subagent at the session's model. Not Opus: a gap it misses surfaces as a `flow:manager` `OWNER:` card mid-run, an interruption rather than a defect. High: the drafters' effort for judging a spec. **Wrong if:** `OWNER:` cards per story don't fall over the next five Supervised runs."
  - `flow/README.md:12`: "the 16 pinned agents", `builder-check` added to the list; `flow/CLAUDE.md:3`: "16 pinned agents".
  - `dispatch.md` work-shape table: the builder-check row.
  - `dispatch.md` `### The builder check`: brainstorming v7 dispatches a builder check once the full design is written; in a flow repo it goes to `flow:builder-check` with the spec's path. The session sorts its questions as upstream says (answered, minor, the owner's) and asks the owner's in one round. It finds gaps; `flow:skeleton-reviewer` later finds flaws. `loom flow costs design` prices it.
- [ ] **Step 4: Failing cost test.** `agent_costs_test.py`, `test_design_prices_the_builder_check`: a fixture project with a main transcript that wrote the spec and, beside it, `<session>/subagents/agent-1.jsonl` with `agent-1.meta.json` `{"agentType": "flow:builder-check"}` and one priced request inside the window, plus `agent-2` of type `flow:recon` → `design_json(spec, None)["builder_check"]["usd"]` equals agent-1's price alone, and `["total"]` is unchanged from before (main transcripts only). Follow the fixture helpers of the existing `design` tests.
- [ ] **Step 5: Run, expect FAIL.** `loom job run -d "agent_costs tests" -- sh -c 'cd flow/lib && python3 -m unittest -q agent_costs_test.py'`
- [ ] **Step 6: Implement.** In `design_json`, for each priced session `path`, walk `subagent_entries(path)`, keep entries whose type is `flow:builder-check`, `transcript_usage(entry_path, since, until)`, add to a `builder` `Usage`. Return `"builder_check": usd_cells(builder)`. The text report of `design` prints a `builder check` line after the sessions. Update the module docstring's `design` paragraph.
- [ ] **Step 7: Run, expect PASS.** Same command.
- [ ] **Step 8: Commit.** `feat(flow): flow:builder-check takes brainstorming's builder check`, with the files above.

### WP4: Global Constraints and Review Focus in the skeleton

**Files:**
- Modify: `flow/lib/check_plan.py` (constants, `head_blocks`, `story_json`, the `--json` output, the module docstring)
- Modify: `flow/lib/plan_skeleton.py` (`lint`, `focus_problems`, the module docstring)
- Test: `flow/lib/plan_skeleton_test.py` (the `skeleton()` helper's default head gains both blocks), `flow/lib/check_plan_test.py` (`SKELETON_TEXT` gains both blocks; new `--json` cases)
- Modify: `flow/plugin/agents/drafter.md`, `flow/plugin/agents/skeleton-reviewer.md`, `flow/PROVENANCE.md` (drafter and skeleton-reviewer entries, no pin changed)
- Modify: `flow/plugin/docs/dispatch.md` ("The skeleton": the list and the check-plan paragraph)
- Modify: `docs/superpowers/specs/2026-11-30-superpowers-v7-flow-design.md` (§4's JSON sentence, per the refinement above)

**Interfaces:**
- Produces (check_plan.py): `CONSTRAINTS_HEADING = "## Global Constraints"`, `FOCUS_HEADING = "## Review Focus"`, `FOCUS_MAX = 5`, `OWNED_RE = re.compile(r"\(Story ([^\s)]+)\)")`; `def head_lines(text: str) -> list[tuple[int, str]]` (unfenced numbered lines above the marker, or above the first `## Story` heading); `def block(head: list[tuple[int, str]], heading: str) -> list[tuple[int, str]] | None` (lines under the heading to the next `##`); `def items(lines: list[tuple[int, str]]) -> list[tuple[int, str]]` (each `- ` bullet at column 0 joined with its indented continuation lines, as (first line number, text)); `def is_none(lines: list[tuple[int, str]]) -> bool` (the non-blank body is exactly `None.`); `def head_blocks(text: str) -> tuple[bool, dict[str, list[str]]]` (constraints present and not `None.`; Review Focus texts by owning story id, each text with its `(Story <id>)` removed and stripped).
- `story_json` gains `"focus": [...]` when the story owns any line; the `--json` object gains `"constraints": true` when present.
- Produces (plan_skeleton.py): `def focus_problems(head: list[tuple[int, str]], ids: set[str]) -> list[str]`.

- [ ] **Step 1: Fixtures first.** `plan_skeleton_test.skeleton()`'s default `head` becomes `("# Plan", "", "**Spec:** `docs/spec.md`", "", "## Global Constraints", "", "None.", "", "## Review Focus", "", "None.", "")`; `check_plan_test.SKELETON_TEXT` gains the same two blocks above `## Names contract`. Run both suites: still PASS (`loom job run -d "skeleton tests" -- sh -c 'cd flow/lib && python3 -m unittest -q plan_skeleton_test.py check_plan_test.py'`).
- [ ] **Step 2: Failing lint tests** (`plan_skeleton_test.py`), each asserting the exact problem text:
  - no `## Global Constraints` → `"no ## Global Constraints heading: the spec's project-wide rules sit under it, above ## Names contract (None. when it has none)"`;
  - no `## Review Focus` → `"no ## Review Focus heading: the inputs the spec implies sit under it, above ## Names contract (None. when it has none)"`;
  - either heading below `## Names contract` → `"the ## Review Focus section must sit above ## Names contract"` (and the Global Constraints twin);
  - six Review Focus bullets → `"## Review Focus has 6 lines, at most 5"`;
  - a bullet with no owner → `"line <n>: a Review Focus line names no listed story: end it with (Story <id>)"`;
  - a bullet owned by `(Story 9)` when 9 isn't listed → the same text;
  - a bullet naming `(Story 1)` and `(Story 2)` → `"line <n>: a Review Focus line names 2 stories; one story owns and pins it"`;
  - a prose line under `## Review Focus` that is neither a bullet, a continuation nor `None.` → `"line <n>: ## Review Focus holds - lines, or None."`;
  - passes: both `None.`; three owned bullets; a bullet wrapped onto an indented continuation line with its owner on the second line.
- [ ] **Step 3: Failing `--json` tests** (`check_plan_test.py`), on a joined plan (head + `## Story` sections):
  - with a Global Constraints bullet → top-level `"constraints": true`; with `None.` or no section → no `constraints` key;
  - Review Focus `- an empty name → refused (Story 1)` → story 1's object has `"focus": ["an empty name → refused"]`, story 2's has no `focus` key;
  - a plan with neither block → output identical to today's (no new keys).
- [ ] **Step 4: Run, expect FAIL.** Same command as Step 1.
- [ ] **Step 5: Implement** the helpers in `check_plan.py` and `focus_problems` in `plan_skeleton.py`; `lint` calls a presence-and-order check for both headings (positions from the head, like the contract/stories order check) and `focus_problems(head, ids)` when `listed`. In the `--json` branch: `present, focus = head_blocks(text)`; `out["constraints"] = True` when present; `story_json(..., focus=focus.get(s.sid, []))` writes `focus` only when non-empty. Docstrings: plan_skeleton's bullet list gains the two blocks' rules; check_plan's `--json` paragraph names `constraints` and `focus`.
- [ ] **Step 6: Run, expect PASS**, then the whole tool suite: `loom job run -d "flow tools" -- bash flow/lib/test.sh`.
- [ ] **Step 7: Prompts.**
  - `drafter.md`, after "The design is already made." paragraph: "The skeleton's `## Global Constraints` bind every story you write; copy their values exactly. A `## Review Focus` line that names your story is an input the spec implies but no test exercises: write the test that pins it in the story's own step style, and name it in the story's tests."
  - `skeleton-reviewer.md`, a check 10: "**Review Focus.** Each line names the story that pins it with a test. Report a line owned by a story that doesn't own the code it exercises (`ENTRY`, on the owner's entry), and an input or condition the spec clearly implies that a reasonable user would hit, no story's tests exercise, and the block leaves out (`SPEC`, at the section that implies it)."
  - `PROVENANCE.md`: a drafter entry and a skeleton-reviewer entry, 2026-11-30, no pin changed, the owner's instruction in the superpowers v7 design §4.
- [ ] **Step 8: Dispatch guide.** "The skeleton"'s list gains, after the file structure: "`## Global Constraints`: the spec's project-wide rules, values copied verbatim, or `None.`; `## Review Focus`: at most five inputs or conditions the spec implies but no test would exercise, each `- <input> → <expected behaviour> (Story <id>)`, owned by the story that pins it with a test, or `None.`". The check-plan paragraph adds the new FAILs; a line on how the run reads them (WP5).
- [ ] **Step 9: Spec.** §4's sentence on `--json` becomes: "`check_plan.py --json` gains `constraints` (`true` when the plan has a Global Constraints section whose body isn't `None.`) and, on each story object, `focus` (the text of the Review Focus lines it owns); the briefs name the section by its heading, so a mid-run plan edit moves nothing but the stories' `focus`, which `State.Restory` carries."
- [ ] **Step 10: Commit.** `feat(flow): Global Constraints and Review Focus in the skeleton`, with the files above.

### WP5: The run engine reads the blocks

**Files:**
- Modify: `internal/flowrun/state.go` (`State.Constraints`, `Story.Focus`, `Restory`)
- Modify: `internal/flowrun/briefs.go` (`DeveloperBrief`, `ReviewBrief`, `AntiSeamBrief`)
- Modify: `internal/cli/flow_run.go:147-198` (decode `constraints`, set `State.Constraints`)
- Modify: `internal/flowrun/CLAUDE.md` (the Restory rule's field list gains `Focus`), `internal/flowrun/README.md` (State and briefs)
- Test: `internal/flowrun/briefs_test.go`, `internal/flowrun/restory_test.go`, `internal/cli/flow_run_test.go` (or the start test that decodes check-plan's JSON)

**Interfaces:**
- Produces: `State.Constraints bool` (`json:"constraints,omitempty"`); `Story.Focus []string` (`json:"focus,omitempty"`).

- [ ] **Step 1: Failing tests.**
  - `TestDeveloperBrief_NamesTheGlobalConstraints`: `st.Constraints = true` → the brief contains "The plan's `## Global Constraints` section binds every story: read it."; false → it doesn't.
  - `TestReviewBrief_ChecksConstraintsAndFocus`: `st.Constraints = true`, story `Focus = ["an empty name → refused"]` → the brief contains the constraints line, "Review Focus lines this story owns, each pinned by a test that exercises it:" and "- an empty name → refused"; neither set → the brief equals today's (compare against a brief built with both zero values).
  - `TestAntiSeamBrief_ChecksEveryFocusLine`: one story with `Focus` → the brief contains "Check that every line of the plan's `## Review Focus` section is pinned by a test that exercises it and passes" and, with `Constraints`, "and that the `## Global Constraints` hold across story boundaries"; neither → today's brief.
  - `TestRestory` gains a case: a fresh story with different `Focus` → `st.Stories[i].Focus` updated, nothing kept.
  - The start test that feeds check-plan JSON: `{"spec":…, "constraints": true, "stories":[{"id":"1",…,"focus":["x"]}]}` → `State.Constraints` true, `Stories[0].Focus == ["x"]`; JSON without them → both zero.
- [ ] **Step 2: Run, expect FAIL.** `loom job run -d "flowrun tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/flowrun/ ./internal/cli/ -run "Brief|Restory|FlowRun"'`
- [ ] **Step 3: Implement.**
  - `state.go`: the two fields; `Restory` assigns `s.Focus = f.Focus` with the other moved fields.
  - `briefs.go`: a `constraintsNote(st) string` used by `DeveloperBrief` (after the spec line) and `ReviewBrief`; a `focusNote(s) string` in `ReviewBrief` after `formNote`; `AntiSeamBrief` adds its sentence when any story has `Focus` or `st.Constraints`. Every addition is empty for zero values, so old states read as today.
  - `flow_run.go`: `checked` gains `Constraints bool \`json:"constraints"\``; `State{… Constraints: checked.Constraints …}`. `checkedStories` already decodes `Story.Focus` through the struct tag.
  - `CLAUDE.md`: the Restory rule's list becomes "the ranges, `Verify`, `Interfaces`, `Landmines`, `Files`, `Focus`"; `README.md`: the two fields and the brief notes.
- [ ] **Step 4: Run, expect PASS.** Same command, then `loom job run -d "go vet" -- sh -c 'CGO_ENABLED=0 go vet ./internal/flowrun/ ./internal/cli/'` and `go run ./tools/claudemd`.
- [ ] **Step 5: Commit.** `feat(flowrun): briefs read the plan's Global Constraints and Review Focus`, with the files above.

### WP6: The coupling guide

**Files:**
- Create: `docs/claude/superpowers-coupling.md`
- Modify: `docs/claude/INDEX.md` (a row)

- [ ] **Step 1: Write the guide.** Sections, each entry naming its file and the test that pins it:
  - **How to update superpowers:** the three `claude plugin` commands (marketplace `obra/superpowers-marketplace`); accounts share `plugins` (`account/link.go`); running sessions keep their copy; then walk this list.
  - **The visual companion:** `.superpowers/brainstorm/<session>/state/{server-info,server.pid,server-stopped}`, `content/*.html`, `waiting*.html` and "Continuing in terminal..."; the key in `server-info`'s `url`, sent as cookie `brainstorm-key-<port>`; the `window.brainstorm` marker (`session/mockup`, `TestRealCompanion_FindAndFetch` with `LOOM_TEST_REAL_COMPANION=<skills/brainstorming/scripts>`).
  - **writing-plans' handoff:** the names Subagent-driven and Native, asked after the plan unless a method was supplied (`session/loom_context_flow.md`, `TestLoomContext_TheFlowFragmentNamesTheApproaches`, the dispatch guide's "Offering the execution choice").
  - **brainstorming's builder check and sizing:** "a small change" / "a project", `builder-check-prompt.md` → `flow:builder-check` (the context, `flow/plugin/agents/builder-check.md`).
  - **Paths:** `docs/superpowers/specs/YYYY-MM-DD-<topic>-design.md`, `docs/superpowers/plans/YYYY-MM-DD-<feature>.md`.
  - **Plan header blocks the skeleton mirrors:** `**Spec:**`, `## Global Constraints`, `## Review Focus` (`flow/lib/plan_skeleton.py`, `plan_skeleton_test.py`).
  - **Traps:** the official marketplace lags upstream by months; a companion change fails closed (no mockup), not loudly; the context fragment is capped by `TestSubagentContext_FitsClaudesInlineCap`.
- [ ] **Step 2: INDEX row.** `| [superpowers-coupling.md](superpowers-coupling.md) | Updating superpowers, or a brainstorming/writing-plans change breaks flow or the mockup tab — every place loom depends on superpowers, with the file and test that pin it; traps: the official marketplace lags upstream, a companion change fails closed, the context fragment's byte cap |`
- [ ] **Step 3: Lint.** `loom job run -d "claudemd lint" -- go run ./tools/claudemd`. Expected: PASS.
- [ ] **Step 4: Commit.** `docs(claude): the superpowers coupling guide`, with the two files.

### Final gates and review

- [ ] `loom job submit -d "full test suite" -- sh -c 'CGO_ENABLED=0 go test ./...'`
- [ ] `loom job run -d "flow tools" -- bash flow/lib/test.sh`
- [ ] `loom job run -d "vet" -- sh -c 'CGO_ENABLED=0 go vet ./...'`; `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` prints nothing; golangci-lint skipped (local v2 rejects the repo's v1 config).
- [ ] One whole-branch review (`flow:code-quality-reviewer`, `BASE=a5da4289`), fix what it finds, one commit per fix.
- [ ] Hand off: the owner rebuilds the daemon, switches superpowers (spec §1), and runs `TestRealCompanion_FindAndFetch` against v7.0.2's scripts.
