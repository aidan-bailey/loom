# Brief by Default Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make `brief` flow's default story form, enforced and reviewable, and remove the seams machinery that only checked code written into plans.

**Architecture:** Four packages: the Python tools (`flow/lib`), the draft engine (`internal/flowdraft` and its CLI adapter), the run engine (`internal/flowrun`), then the agent prompts and guidance (`flow/plugin`, docs). Spec: `docs/superpowers/specs/2026-11-30-brief-default-plans-design.md`.

**Tech Stack:** Python 3 (`flow/lib`, unittest via `bash flow/lib/test.sh`), Go (testify), markdown agent prompts.

**Form of this plan:** brief, as the spec defines it. The owner chose inline execution, and code written here would only be typed twice. Each package gives its files, its behaviour, its tests by name with what each asserts and what it fails without, and a sketch where the change is risky.

**Rules that apply throughout** (from the repo's CLAUDE.md files):
- Commit by explicit path (`git commit -m … -- <paths>`), never `-a`, `git add -A` or `.`.
- Builds, tests and lints go through `loom job submit` / `loom job run`. Never run loom itself in a pane.
- Format Go with `gofmt -w` on the changed files only. Never edit `core/rpc/methods_gen.go`, `docs/specs/protocol.md` or `CHANGELOG.md` by hand.
- Run Go tests with `CGO_ENABLED=0`.
- A package `CLAUDE.md` names the tests that enforce its rules: a rule whose test is renamed or removed is rewritten in the same commit, and `go run ./tools/claudemd` stays green.

---

### Task 1: The tools — brief lints, risky brief stories reviewed, estimates

**Files:**
- Modify: `flow/lib/check_plan.py` (`unheld_test_names`, `lint_warnings`, a new `brief_cap` and `brief_warnings` beside `mechanical_cap` and `cap_warnings`)
- Modify: `flow/lib/plan_review.py` (`selection`, module docstring)
- Modify: `flow/lib/estimates.toml` (`[brief]`)
- Modify: `flow/lib/plan_estimate.py` (`pooled_form`, module docstring)
- Test: `flow/lib/check_plan_test.py`, `flow/lib/plan_review_test.py`, `flow/lib/plan_estimate_test.py`

**Behaviour:**
- `check_plan.brief_warnings(stories, estimates=ESTIMATES)` returns, for each brief story, one warning per fenced block (`Story <id>: line <n>: a brief story holds no fenced code: give the behaviour and name the tests`) and one warning when the story's lines (`story.end - story.line + 1`) pass `[brief] line_cap` (`Story <id> has <n> lines, over the brief cap of <cap>`). `brief_cap` reads the cap the way `mechanical_cap` reads `code_cap`. An unreadable cap is a single warning naming the file, as for the mechanical cap. `lint_warnings` adds these warnings. They are warnings, never failures, so `loom flow run`'s re-check of older plans doesn't park.
- `unheld_test_names`: in a brief story, a `Fails without:` name counts as held when another prose line of the same story holds it in backticks, i.e. its Tests list declares it. A full or mechanical story is judged as today.
- `plan_review.selection`:
  - **Brief story:** a missing or malformed risk file selects it, as for a full story. A risk file listing tasks selects it (`risk: Task x.y, …`), and each listed task must carry `**Sketch:**`, `**Invariants:**` and `**Failure paths:**` within its text, from its `### Task` heading to the next. Otherwise `ReviewError` names the story, the task and the missing label: `Story <id> is brief and lists Task <x.y> (risky logic) with no <label>: give it a Sketch with its Invariants and Failure paths, or make the story full`. A risk file of `none` skips it (`skip (brief)`).
  - **Mechanical story:** unchanged; a listed task its Form reason doesn't name is the existing error.
  - **Full story:** unchanged.
- `estimates.toml`'s `[brief]` gains `line_cap = 250` and `since = "<this commit's date, YYYY-MM-DD>"`, each with a comment saying why (spec §Changes, Tools). `draft` and `run` stay.
- `plan_estimate.pooled_form` counts brief stories only from runs whose record name (`RunMeasures.name`, which starts `YYYY-MM-DD`) is on or after `[brief] since`. With no `since`, every run counts.

**Tests:**
- `check_plan_test.py`:
  - `test_a_brief_story_with_a_fenced_block_warns`: one fenced block in a brief story gives one warning naming its line. Fails without: `brief_warnings`.
  - `test_a_brief_story_over_the_line_cap_warns_and_one_at_it_does_not`: a brief story at the cap gives no warning; one line over gives one. Fails without: the cap comparison.
  - `test_a_full_storys_fences_draw_no_brief_warning`: a full story with fences gives none. Fails without: the `form == "brief"` filter.
  - `test_an_unreadable_brief_cap_warns`: a missing `line_cap` gives one warning naming the estimates file. Fails without: `brief_cap`'s validation.
  - `test_a_brief_storys_tests_list_holds_its_fails_without_names`: a brief story whose `Fails without:` names `TestFoo`, declared as `` `TestFoo` `` on a Tests line, gives no warning. Fails without: the brief branch in `unheld_test_names`.
  - `test_a_full_storys_prose_does_not_hold_a_fails_without_name`: the same text with Form full still warns. Fails without: the branch being scoped to brief.
  - The existing `test_the_lint_runs_with_the_others` extends to assert a brief warning appears in `lint_warnings`.
- `plan_review_test.py`:
  - `test_select_reviews_a_brief_story_whose_listed_task_is_sketched`: selected with `risk: Task 1.1`.
  - `test_select_fails_a_brief_story_whose_listed_task_has_no_sketch`: `ReviewError` names the story, the task and `**Sketch:**`.
  - `test_select_fails_a_brief_story_whose_sketch_lacks_invariants` and `test_select_fails_a_brief_story_whose_sketch_lacks_failure_paths`: each names its missing label.
  - `test_select_finds_a_tasks_sketch_only_within_that_task`: a Sketch under Task 1.2 doesn't count for a listed Task 1.1. Fails without: bounding the search to the task.
  - `test_select_skips_a_brief_story_whose_risk_file_says_none`, and `test_select_reviews_a_brief_story_with_no_risk_file`.
  - Existing tests that expected a brief story with listed tasks to be the hidden-logic error now expect selection. The mechanical case keeps its test.
- `plan_estimate_test.py`:
  - `test_brief_figures_count_only_records_on_or_after_since`: two records with brief stories, one before and one after `since`; the pooled brief figure is the later one's alone. Fails without: the date filter.
  - `test_without_since_every_brief_record_counts`.

- [ ] **Step 1:** Write the tests above; run `bash flow/lib/test.sh` through `loom job run`; see the new ones fail.
- [ ] **Step 2:** Implement the behaviour; update the docstrings (check_plan's form paragraph, plan_review's exit-code paragraph, plan_estimate's pooling paragraph).
- [ ] **Step 3:** `bash flow/lib/test.sh` passes.
- [ ] **Step 4:** Commit `feat(flow): brief stories hold no code, and their risky tasks carry a reviewed sketch`.

---

### Task 2: The draft engine — no seams recon, no seams re-check, no packet

**Files:**
- Modify: `internal/flowdraft/review.go` (`reviewStep`: drop the `chk:packet` memo, the `pairs(t, "review")` call if only the recon used it, the fork's recon slot and `seamsFindings`; drop `seamsFile`, `reconShape`, `seamsFindings`)
- Modify: `internal/flowdraft/recheck.go` (delete `seamsRecheck`, `seamsChangedFile`, `seamsRerunFile`; keep `recheckingDir` and the risk re-check)
- Modify: `internal/flowdraft/engine.go` (`fixRound`'s step list and its doc comments; `finish`'s comment)
- Modify: `internal/flowdraft/fix.go` (`leftover`'s question text: the wave runs once after the fixers; `fixWave`'s comment)
- Modify: `internal/flowdraft/briefs.go` (delete `reconBrief`, `reconChangedBrief`)
- Modify: `internal/flowdraft/parse.go` (delete `parseSeams`)
- Modify: `internal/flowdraft/steps.go` (delete `SeamsPrefix`)
- Modify: `internal/flowdraft/state.go` (`Summary`: delete `SeamsNames`, `SeamsFull`; keep `WaveJobs`; `SourceSeams` stays only if a non-seams caller or old findings need it)
- Modify: `internal/flowdraft/doc.go` (summary text: `Fix wave: <n> wave jobs.` in place of the two Seams re-check lines)
- Modify: `internal/flowdraft/effects.go` (delete `Packet` and `packetMemo`)
- Modify: `internal/cli/flow_draft_fx.go` (delete `Packet`), `internal/cli/flow_conf.go` (delete `Packet` from the tools interface and `scriptTools`), `internal/cli/flow.go` (unregister `packet`)
- Delete: `flow/lib/plan_packet.py`, `flow/lib/plan_packet_test.py`
- Modify: `internal/flowdraft/CLAUDE.md`, `internal/flowdraft/README.md`
- Test: `internal/flowdraft/review_test.go`, `recheck`/`fix`/`engine`/`fake_test.go` as they reference seams; `internal/cli/flow_draft_fx_test.go`, `flow_conf_test.go`

**Behaviour:**
- The review step forks the risk reviewers alone. The fix round runs `fixStage`, `checkStep`, `fixWave`, `checkStep`, `riskRecheck`, `askOpen`, in that order, once.
- `leftover` still offers `WAVE:`; its text no longer mentions the seams re-check.
- Nothing builds or reads a seams packet. `loom flow packet` no longer exists.

**Sketch (replay safety; the package's rules make it the risk):**
1. Before deleting a field, read `Load` (`state.go`). If it decodes strictly (`DisallowUnknownFields` or a schema check of keys), keep `SeamsNames` and `SeamsFull` as unused fields with a comment, rather than delete them.
2. Every memo key and step name the old build wrote for the seams (`chk:packet`, `fix:contract`, `fix:packet:changed`, `fix:packet:full`, the `seams` prefix's steps, `pairs` keys `review`/`rerun`) is simply never asked for again.
3. `nextPass` is untouched: both `checkStep`s stay, so `check:<pass>:…` and `premise:<pass>:…` keys keep their numbers.
4. Per-prefix step counters for `risk-*`, fixers and the wave don't move, because the seams prefix was its own.
- **Invariants:** a draft saved by the old build at any point resumes on the new one and commits, submitting no step twice. An old state still loads.
- **Failure paths:**
  - A state saved mid-`seamsRecheck` (its recon submitted, unsettled) resumes at `fixWave`, and the submitted recon is left unread. The engine must not wait on it: confirm nothing in `flowcore` waits for every submitted step.
  - A state whose findings include `Source: seams` ones still loads, and those findings keep their states.
- Pinned by `TestRun_AStateFromBeforeTheSeamsRemovalResumesAndCommits` and `TestLoad_ReadsAStateWithTheOldSeamsSummary`.

**Tests:**
- `TestReviewStep_RunsTheRiskReviewersAloneWithNoSeamsRecon`: the fake sees no `recon` agent and no `Packet` call; the risk reviewers' findings are recorded as before. Fails without: removing the recon slot.
- `TestRun_FixesAndCommitsTheDraft` (existing): its expected step sequence loses the seams steps and keeps the wave.
- `TestRun_AFixAndCommitRestartAtEverySave` and `TestRun_ARestartAtEverySaveSubmitsNothingTwice` (existing): still pass with the new sequence.
- `TestRun_AStateFromBeforeTheSeamsRemovalResumesAndCommits`: a state whose memo holds the old seams keys, a submitted `seams` step and findings with `Source: seams` resumes and commits. No step is submitted twice and no recon is dispatched.
- `TestLoad_ReadsAStateWithTheOldSeamsSummary`: a state file with `seams_full` and `seams_names` loads.
- `TestFixWave_RunsOnceOneFixerAStoryWithFindingsLeftToIt` (existing): unchanged, still passes.
- `TestLeftover_TheQuestionNamesNoSeamsRecheck`: the leftover question's text has no "seams". Fails without: the text change.
- Tests of `reconBrief`, `reconChangedBrief`, `parseSeams`, `seamsRecheck` and `Packet` are deleted with their code.

- [ ] **Step 1:** Read `state.go`'s `Load` and `flowcore`'s step settling (Sketch steps 1 and the first failure path); note what they decide.
- [ ] **Step 2:** Write the new tests; run `CGO_ENABLED=0 go test ./internal/flowdraft/ ./internal/cli/` through `loom job run`; see the new ones fail.
- [ ] **Step 3:** Remove the code. Update the existing tests' expected sequences, and `CLAUDE.md`'s rules:
  - "Run the fix round once and in its order": drop the seams re-check.
  - "Give each draft with findings one fix job…": "every review finding".
  - "Settle a finding…": "the wave takes only what the leftover left to it".
  - Every rule's named tests still exist.
- [ ] **Step 4:** `gofmt -l` clean, `CGO_ENABLED=0 go vet ./...`, `CGO_ENABLED=0 go test ./internal/flowdraft/ ./internal/cli/ ./internal/flowcore/ ./tools/claudemd/` and `bash flow/lib/test.sh` pass.
- [ ] **Step 5:** Commit `refactor(flowdraft,cli): drop the seams recon, its re-check and loom flow packet`.

---

### Task 3: The run engine — the brief review note and the contract count

**Files:**
- Modify: `internal/flowrun/briefs.go` (`formNote`'s brief case)
- Modify: `internal/flowrun/record.go` (the questions lines)
- Modify: `internal/flowrun/testdata/review-brief.golden`, `internal/flowrun/testdata/record.golden`
- Modify: `internal/flowrun/README.md` (the record's lines)
- Test: `internal/flowrun/briefs_test.go`, `internal/flowrun/record_test.go`

**Behaviour:**
- **The brief `formNote`** adds: check that each item the story exposes to a later story honours its Behaviour sentence in the names contract, and that a test pins it. A developer whose story's behaviour departs from the contract has to have asked a `CONTRACT` question; a departure without one is a finding.
- **The record** writes `- Contract questions: <n>.` after the Questions line. It counts the run's answers whose kind is needs-context and whose text starts `CONTRACT `, and it writes the line on every record, 0 included, so a retro can tell new records from old.

**Tests:**
- `TestFormNote_ABriefStorysReviewChecksTheContractsBehaviour`: the brief note names the Behaviour sentence and the pinning test. Covered by the golden too; the golden is updated with the package's `-update` flag, then read.
- `TestRecord_CountsContractQuestions`: a needs-context answer starting `CONTRACT ` is counted, a needs-context answer without it is not, and a blocked answer starting `CONTRACT ` is not; the line reads `- Contract questions: 1.`. Fails without: the kind check or the prefix check, each separately.
- `TestRecord_WritesTheContractLineWithNoQuestions`: a run with no answers still writes `- Contract questions: 0.`.

- [ ] **Step 1:** Write the tests; see them fail (`CGO_ENABLED=0 go test ./internal/flowrun/`).
- [ ] **Step 2:** Implement; regenerate the two goldens and read their diffs.
- [ ] **Step 3:** `CGO_ENABLED=0 go test ./internal/flowrun/ ./internal/cli/` passes.
- [ ] **Step 4:** Commit `feat(flowrun): a brief story's review checks the contract, and the record counts CONTRACT questions`.

---

### Task 4: Prompts and guidance

**Files:**
- Modify: `flow/plugin/agents/drafter.md`:
  - "The story's form" (125-152): the brief shape. Per task: Files, Reading, Behaviour, Tests (name, what it asserts, `Fails without:`), and for a task its risk file lists, `**Sketch:**` (numbered steps) with `**Invariants:**` and `**Failure paths:**` and the test pinning each, in exactly those bold labels. No fenced blocks; exact strings inline; doc changes as one-line pointers; under `[brief] line_cap`.
  - The question round's "Names defined": a Behaviour sentence for each.
  - "Before you report": drop the `D/premises/S<id>.md` paragraph (251-262) and its report line (296-299), and keep the `loom flow premises` run on full and mechanical drafts.
- Modify: `flow/plugin/agents/risk-reviewer.md`:
  - Inputs (18-27): a brief story's listed tasks have a Sketch, not code.
  - The checks (31-41): for a sketch, whether the steps' order holds, whether each invariant survives each failure path, and whether a test pins each.
  - Exclusions (43-47): cross-story is the skeleton review's.
  - `plan:<n>` stays.
- Modify: `flow/plugin/agents/skeleton-reviewer.md`:
  - Check 8 (48-54): brief is the default; full needs exact bytes or a landmine.
  - A new check: every item one story exposes to another has a Behaviour sentence, no two stories claim one responsibility, and no story expects behaviour the exposing entry contradicts.
- Modify: `flow/plugin/skills/habits/SKILL.md`: a brief-story rule beside the deviation rules (the developer writes tests first from the list, checks each contract item its story uses against the landed code, and raises `NEEDS_CONTEXT` with `CONTRACT <item>:` on a behaviour mismatch), and the copy-the-plan-block rule scoped to stories that give code.
- Modify: `flow/plugin/agents/manager.md`: answering a `CONTRACT` question means amending the contract and sending a fix to the exposing story, or adapting the asking story; the answer names which.
- Modify: `flow/plugin/agents/recon.md`: drop the "A seams review" section (56 on).
- Modify: `flow/plugin/docs/dispatch.md`:
  - The Story forms table (237-258): brief is the default; full is exact bytes or a landmine; brief's plan text is the shape above; a brief story's plan review happens when its risk file lists tasks.
  - The seams check (357-386) and the seams re-check step of the fix round (462-486) go; the wave stays.
  - The routing table rows and the references (110, 1010-1013).
  - Developer choice: a brief story goes to `intermediate-dev`; `junior-dev` keeps fully specified mechanical work.
- Modify: `flow/plugin/skills/draft/SKILL.md`: wording that names the seams.
- Modify: `flow/plugin/docs/records.md`: the `Contract questions` line.
- Modify: `flow/plugin/skills/retro/SKILL.md`: read the `Contract questions` line, judge the trial's three bars from PROVENANCE, and tell new-brief stories (records from `[brief] since` on) from old.
- Modify: `session/loom_context_flow.md`: the design session proposes brief by default.
- Modify: `flow/PROVENANCE.md`: an entry for the brief default with the spec's three Wrong-if bars, in the file's entry shape; the seams entries (49-52, 78-80, 84-97) marked removed with the date.
- Modify: `flow/README.md` (35, 40-41: packet, seams), `docs/claude/flow-agent-jobs.md:20`, `USAGE.md` (1200, 1446-1447: `loom flow packet`).

**Behaviour:** the prompts and guides say what Tasks 1–3 built. Nothing mentions the seams packet, recon or re-check except PROVENANCE's history.

**Tests:**
- `bash flow/lib/test.sh` (it runs the agent lint, `check-agents.sh`) passes on the edited prompts.
- `CGO_ENABLED=0 go test ./tools/claudemd/ ./session/ ./internal/cli/` passes: the CLAUDE.md lint, the session context's embedding, and the flow plugin copy tests.
- A grep for `seams`, `packet --seams`, `seams-rerun`, `seams-changed` and `D/premises` over `flow/plugin`, `flow/README.md`, `USAGE.md`, `docs/claude` and `session/` finds nothing but PROVENANCE history.

- [ ] **Step 1:** Edit each file.
- [ ] **Step 2:** Run the grep, `bash flow/lib/test.sh` and the Go tests above.
- [ ] **Step 3:** Commit `docs(flow): brief by default in the prompts, guides and provenance`.

---

### Final verification

- [ ] `gofmt -l` on the tracked Go files: empty. `CGO_ENABLED=0 go vet ./...`: clean (golangci-lint skipped: the dev shell's v2 rejects the repo's config).
- [ ] `CGO_ENABLED=0 go test ./...` and `CC=clang CGO_ENABLED=1 go test -race ./...`, submitted as two jobs, the second `--after` the first.
- [ ] `go test -tags e2e ./e2e/...` (the draft engine changed).
- [ ] `bash flow/lib/test.sh` and `go run ./tools/claudemd -v`.
- [ ] Report: commits, gates, the spec's settlements, and that the daemon needs a rebuild before the first trial plan drafts.
