# Flow's Steering in Loom's Superpowers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move flow's steering of brainstorming and writing-plans out of the always-loaded loom context and the dispatch guide into loom's superpowers copy and a design-session guide of flow's own.

**Architecture:** Flow's dispatch guide splits: the design session's sections move to `flow/plugin/docs/design-session.md`. brainstorming and writing-plans in `flow/superpowers/` gain the steering at the step it applies to, pointing at that guide through `loom flow path`. One builder check agent remains (`superpowers:builder-check`), and the loom fragment keeps only what is general to flow.

**Tech Stack:** Markdown (skills, guides, context fragment), Go tests (`flow`, `session`), Python (`flow/lib/agent_costs.py` and its unittest).

**Spec:** `docs/superpowers/specs/2026-12-02-flow-injections-into-superpowers-design.md`

## Global Constraints

- Every `flow/superpowers/skills/*/SKILL.md` stays within 20,000 characters (`TestSuperpowers_SkillsFitTheCompactionCut`); brainstorming is at 15,474 and writing-plans at 10,634 before this plan.
- `flow/superpowers/` changes only mechanically; upstream's wording stays outside the lines added; each change is listed in `flow/superpowers/UPSTREAM.md`.
- Nothing in `flow/plugin/` may depend on a file in `flow/superpowers/` (`loom flow` outside a session writes the plugin without superpowers).
- Agent pins are the owner's: `cacheTtl: 5m` on `superpowers:builder-check` is the owner's instruction of 2026-12-02, recorded with that date in `flow/PROVENANCE.md`.
- The subagent cut of the loom context stays under 10,000 characters (`TestSubagentContext_FitsClaudesInlineCap`).
- Commit by path (`git add <paths>`, `git commit -- <paths>`); conventional commits scoped by package; heavy runs through `loom job run`.

## Review Focus

- A link in `dispatch.md` or `design-session.md` to a moved section (`#the-skeleton`, `#story-forms`, `#epics`, `#the-builder-check`) → it lands on that heading in the other file (Task 1: `TestFlowDocs_LinksAndAnchorsResolve`).
- A repo with no flow profile, or whose CLAUDE.md defines its own supervised option → writing-plans offers only Subagent-driven and Native, as before (Task 3: the branch's condition names `loom flow conf status` and the CLAUDE.md clause; pinned by `TestSuperpowers_WritingPlansCarriesTheFlowBranch`).
- An owner who has already chosen an execution method → writing-plans doesn't ask again (Task 3: the branch says so; same test pins the phrase "already chose").
- A past design session whose transcript holds `flow:builder-check` → `loom flow costs design` still prices it apart (Task 2: the existing case stays beside the new name's).
- A launch's flow copy and `loom flow` outside a session → both ship `docs/design-session.md`, so `loom flow path docs/design-session.md` resolves (Task 1: `TestWrite_WritesThePluginAndToolsButNoTests`).

---

### Task 1: Split flow's guide

**Files:**
- Create: `flow/plugin/docs/design-session.md`
- Create: `flow/docs_test.go`
- Modify: `flow/plugin/docs/dispatch.md` (sections at lines 10–141, 142–260, 261–293, 508–542, 658–713 and the links into them)
- Modify: `flow/embed_test.go` (`TestWrite_WritesThePluginAndToolsButNoTests`)
- Modify: `internal/cli/flow.go:204` (the `path` command's Short names `docs/design-session.md` beside `docs/dispatch.md`)

**Interfaces:**
- Produces: `flow/plugin/docs/design-session.md` with `##` headings whose slugs are `offering-the-execution-choice`, `the-skeleton`, `story-forms`, `epics`, `dispatching-during-a-brainstorm`, `the-builder-check` (Task 2 edits the last; Task 3's skills point at the file by `loom flow path docs/design-session.md`).

- [ ] **Step 1: Write the link test.** `TestFlowDocs_LinksAndAnchorsResolve` in `flow/docs_test.go`: for every `plugin/docs/*.md`, outside code fences, every relative Markdown link (reuse `mdLink` from `superpowers_test.go`) resolves to an existing file, and its `#anchor` (or a bare `#anchor`, against the same file) equals the GitHub slug of a heading in the target: lowercase, drop every rune that isn't a letter, digit, space or `-`, spaces to `-`. Helper `headingSlugs(text string) map[string]bool`.
- [ ] **Step 2: Run it on today's tree.** `CGO_ENABLED=0 go test ./flow -run TestFlowDocs_LinksAndAnchorsResolve` → PASS (every anchor resolves today). Mutation check: point one link at `#the-skeletonx`, run → FAIL naming the file and line; revert.
- [ ] **Step 3: Add `assert.FileExists(t, filepath.Join(dir, "plugin", "docs", "design-session.md"))` to `TestWrite_WritesThePluginAndToolsButNoTests`;** run it → FAIL (no such file).
- [ ] **Step 4: Move the sections.** `design-session.md` opens with a short paragraph: the design session's side of the supervised option, read by the session that ran brainstorming and writing-plans in a repo with a flow profile (writing-plans sends it here), and by the skeleton review for the formats. It takes, as `##` sections in this order: the execution offer (dispatch.md's opening paragraph of "Offering the execution choice", the **Supervised** paragraph, "The design stage and the run each start from a fresh session" and the four numbered steps), "The skeleton", "Story forms", "Epics", "Dispatching during a brainstorm" and "The builder check" (as `##`). `dispatch.md` keeps, under a renamed `## The supervised option` with one line pointing at `design-session.md` for the design session's side: the plan shape (the `**Spec:**`/`## Story` paragraph, the opening-lines block and `check-plan`/`premises` paragraphs), the tiers paragraph, the `/flow:draft` paragraph, the draft-state paragraph and the `/flow:run` paragraph. Drop "(loom's context says so in every session)": writing-plans says it now. Links into a moved section from the file that no longer holds it become `design-session.md#…` or `dispatch.md#…`.
- [ ] **Step 5: Run.** `CGO_ENABLED=0 go test ./flow -run 'TestFlowDocs_LinksAndAnchorsResolve|TestWrite_'` → PASS; `grep -c '' flow/plugin/docs/dispatch.md` is about 300 lines fewer than 1,233.
- [ ] **Step 6: Commit** `docs(flow): the design session's sections get a guide of their own` with the five files.

### Task 2: One builder check

**Files:**
- Modify: `flow/superpowers/agents/builder-check.md` (front matter)
- Delete: `flow/plugin/agents/builder-check.md`
- Modify: `flow/superpowers_test.go` (`agentPin`, `agentPins`, `TestSuperpowers_AgentsCarryTheirPins`)
- Modify: `flow/lib/agent_costs.py:666-667` and its `design_json` match; `flow/lib/agent_costs_test.py` (`test_prices_the_builder_check_apart_from_the_sessions`)
- Modify: `flow/PROVENANCE.md` (`## builder-check` section; the superpowers agents' table), `flow/README.md:12`, `flow/CLAUDE.md:3`
- Modify: `flow/plugin/docs/dispatch.md` (routing-table row), `flow/plugin/docs/design-session.md` ("The builder check", the builder check bullet under "Dispatching during a brainstorm")

**Interfaces:**
- Consumes: Task 1's `design-session.md` sections.
- Produces: `BUILDER_CHECKS = ("superpowers:builder-check", "flow:builder-check")` in `agent_costs.py`.

- [ ] **Step 1: Write the failing tests.** `agentPin` gains `cacheTTL string`; `builder-check`'s pin is `"5m"`, the others `""`. In `TestSuperpowers_AgentsCarryTheirPins`, from the agent's raw front matter text: `cacheTTL != ""` → it contains `"experimental:\n  cacheTtl: " + pin.cacheTTL`; `""` → it holds no `cacheTtl`. In the Python test, loop over both kinds: one fixture per name (`superpowers:builder-check`, `flow:builder-check`), each asserting `builder_check.usd > 0` and equal to `total.usd`, as the test does today.
- [ ] **Step 2: Run.** `CGO_ENABLED=0 go test ./flow -run TestSuperpowers_AgentsCarryTheirPins` → FAIL (no cacheTtl); `cd flow/lib && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q agent_costs_test.DesignTest` → FAIL on the superpowers name.
- [ ] **Step 3: Implement.** Add `experimental:\n  cacheTtl: 5m` to the superpowers agent's front matter. `BUILDER_CHECKS` tuple and `kind in BUILDER_CHECKS`; the comment and docstring say both names, the flow one for design sessions before 2026-12-02. Delete flow's agent. PROVENANCE: flow's `## builder-check` section gets a 2026-12-02 line (retired; brainstorming dispatches `superpowers:builder-check`, which takes its pins and its `cacheTtl: 5m` on the owner's instruction); the superpowers table gains a Cache column (`5m` for builder-check, `default` elsewhere) with a dated note. README and CLAUDE.md: 15 pinned agents, `builder-check` out of the list. dispatch.md: drop the routing row. design-session.md: the builder check is `superpowers:builder-check` (Sonnet @ high, 5-minute cache), dispatched with the domain and the document's path.
- [ ] **Step 4: Run.** The two commands above → PASS; `bash flow/lib/test.sh` → PASS (agent lint sees 15 flow agents).
- [ ] **Step 5: Commit** `refactor(flow): one builder check, superpowers', with flow's cache pin`.

### Task 3: The skills carry flow's steering

**Files:**
- Modify: `flow/superpowers/skills/writing-plans/SKILL.md` (a new `## In a repo with a flow profile` section after "Save plans to", before `## Scope Check`)
- Modify: `flow/superpowers/skills/brainstorming/SKILL.md` ("Do recon" paragraph, line 152; "Spike to feel things out" paragraph, line 185)
- Modify: `flow/superpowers_test.go` (new tests)
- Modify: `flow/superpowers/UPSTREAM.md` (specialisation 12)

**Interfaces:**
- Consumes: `loom flow path docs/design-session.md` (Task 1).

- [ ] **Step 1: Write the failing tests.** `TestSuperpowers_WritingPlansCarriesTheFlowBranch`: writing-plans contains `loom flow conf status`, `**Supervised**`, `/flow:draft <plan>`, `/flow:run <plan>`, `loom flow path docs/design-session.md`, `already chose`, `small change` and `CLAUDE.md`. `TestSuperpowers_BrainstormingRoutesItsLookups`: brainstorming contains `flow:recon`, `flow:glance`, `never Explore` and `scratchpad`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test ./flow -run 'TestSuperpowers_(WritingPlansCarriesTheFlowBranch|BrainstormingRoutesItsLookups)'` → FAIL.
- [ ] **Step 3: writing-plans' section.** First thing, unless your human partner already chose an execution method: run `loom flow conf status`; when it names a profile and the repo's CLAUDE.md defines no supervised option of its own, ask for the approach now, before writing anything (Supervised writes a skeleton, not a plan), as an AskUserQuestion: Subagent-driven and Native as Execution Handoff words them, and **Supervised**, described as "a skeleton now; `/clear`, then `/flow:draft <plan>`; `/clear`, then `/flow:run <plan>`: drafters write the stories, then loom's run engine runs them story by story with the pinned roster, and asks the manager what the spec doesn't settle." Recommend Native for work brainstorming sized as a small change and Supervised for a project, the reason in one sentence. Subagent-driven or Native: write the plan below, the method supplied. Supervised: run `loom flow path docs/design-session.md`, read the guide and follow it instead of the rest of this skill; a small change first gets the full design and its builder check. Elsewhere this section changes nothing.
- [ ] **Step 4: brainstorming's lines.** Append to "Do recon": in loom, a lookup goes to `flow:glance` and a premise the design rests on, or a sweep, to `flow:recon`; never Explore, which runs at the session's model, and never a developer agent, which commits. Append to "Spike to feel things out": build it in your scratchpad, outside the repo, and never commit it; a plan is drafted from the spec, never from the spike.
- [ ] **Step 5: UPSTREAM.md** item 12: flow's steering (2026-12-02 design), naming both skills' additions and the builder check's cache pin.
- [ ] **Step 6: Run** the Step 2 command and `CGO_ENABLED=0 go test ./flow` → PASS; the size test's log shows brainstorming and writing-plans under 20,000.
- [ ] **Step 7: Commit** `feat(flow): loom's superpowers carries flow's design steering`.

### Task 4: The fragment keeps only what is general to flow

**Files:**
- Modify: `session/loom_context_flow.md`
- Modify: `session/loom_context_test.go` (`TestLoomContext_TheFlowFragmentNamesTheApproaches` replaced)
- Modify: `docs/claude/updating-superpowers.md` (the couplings table rows naming `session/loom_context_flow.md` or `flow/plugin/agents/builder-check.md`; the Traps "context's tests" and "fragment is capped" bullets)
- Modify: `flow/superpowers_test.go:188-189` (the comment above `TestSuperpowers_NamesLoomReliesOn`)

**Interfaces:**
- Consumes: Tasks 1–3 (what the fragment no longer says is said there).

- [ ] **Step 1: Replace the test** with `TestLoomContext_TheFlowFragmentKeepsOnlyWhatIsGeneralToFlow`: contains `/flow:draft`, `/flow:run`, `the owner's to type`, `loom flow check-plan`, `loom flow path docs/dispatch.md`; contains none of `**Supervised**`, `Subagent-driven`, `builder-check`, `skeleton`, `spike`, `loom flow estimate`, `## Delivery`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test ./session -run 'TestLoomContext_|TestSubagentContext_'` → FAIL on the new test.
- [ ] **Step 3: Rewrite the fragment** to: the flow plugin, its skills and pinned agents (the current first sentence); loom's own superpowers loads beside it and carries flow's design steps where they apply; `/flow:run` also runs a hand-written plan `loom flow check-plan` passes; the owner-typed sentence; the guides sentence with `loom flow path docs/dispatch.md`.
- [ ] **Step 4: Update the docs.** Couplings rows: writing-plans' approach names are read by writing-plans' own flow branch and `design-session.md`; brainstorming's sizing and builder check by writing-plans' flow branch, `flow/superpowers/agents/builder-check.md` and `design-session.md`; the spike by brainstorming itself. Traps: the context's-tests bullet now speaks of the skills' tests (`TestSuperpowers_WritingPlansCarriesTheFlowBranch`) and says an upstream rewrite of writing-plans' opening or handoff must keep the flow section ahead of the plan; the cap bullet stays.
- [ ] **Step 5: Run** the Step 2 command → PASS; `go run ./tools/claudemd` → clean.
- [ ] **Step 6: Commit** `refactor(session,flow): the flow fragment leaves design steps to superpowers`.

### Final gates

`CGO_ENABLED=0 go test ./...` (through `loom job run`), `CGO_ENABLED=0 go vet ./...`, `gofmt -l` on the changed Go files, `bash flow/lib/test.sh`, `go run ./tools/claudemd`; then the whole-branch review of `3dbd4744..HEAD` (this branch already holds the specialisation; `3dbd4744` is the design doc's commit, which this plan's work starts after).
