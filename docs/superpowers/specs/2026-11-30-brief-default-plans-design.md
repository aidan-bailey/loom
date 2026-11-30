# Brief by default: plans without implementation code

Approved in a design session with the owner, 2026-11-30 (session "cheaper").

## Goal

Make flow's planning cheaper without making what ships worse. A story's plan text describes behaviour,
contracts and tests; the developer writes the code in the run, against the real tree. Risky logic gets a
sketch the risk reviewer can attack before anything is built. The drafting machinery that exists only to
check code written into plans goes.

## Evidence

- **Drafting costs more than the run:** 1.4 to 1.7 times on the late rosters (retro 2026-11-20), 2.5 times on
  weaver's central store ($148 drafting, $59 run).
- **All-in cost per code line is the same as inline and subagent-driven work** (about $20 per 1,000 non-test
  lines in loom; $52 against SDD's $46 in weaver, same repo and month). Flow's extra spend buys tests, reviews
  and records, not cheaper code.
- **Plan code lands as written** (`loom flow conformance`, remote job workers part 1): Story 1 23 of 26 blocks,
  Story 3 24 of 33, Story 4 26 of 30, whole files byte for byte. The drafter is the real author; the run's
  developer transcribes. The drafter writes against a snapshot with no compiler or tests, which is why the
  premises, seams and wave machinery exist.
- **Brief stories cost less all-in:** drafting plus run $7.14 a story against full's $10.71, at 0.24 Critical +
  Important first-review findings against 0.13 (late rosters; brief went to routine stories, so the gap on hard
  stories is unmeasured).
- **Brief isn't brief today:** remote job workers' one brief story (S15) drafted to 959 lines with 98 fenced
  blocks, $8.78. `check-plan` caps fenced code for mechanical stories only.
- **The risk review finds behaviour bugs cheaply:** 22 for $69, about $3 each (retro 2026-11-20), against $6.84
  a behaviour bug at the run's first review. Those bugs are about logic (ordering, races, bounds, stale
  owners), which a sketch carries without compilable code.

## Decisions

1. **Forms keep their names; the default moves.** `brief` is the default for new behaviour, risky logic
   included. `mechanical` is unchanged. `full` is kept for code whose exact bytes are the spec (a wire frame
   layout, a file format) and for code that must hold a landmine marker. The design session proposes each
   story's form and the owner edits it, as now.
2. **Brief is enforced** by `check-plan` and `plan-review --select`, below.
3. **Cross-story behaviour lives in the names contract** and is checked by the skeleton reviewer before
   drafting and by the developer against the landed code during the run. The seams packet, its recon and
   its re-check are removed. The fix wave stays: it also carries the findings fixers left, which the manager
   sends to it, and the drafts its `FIX:` amendments make wrong.
4. **One drafting path.** `/flow:draft` only starts `loom flow draft`; the changes land in the engine, the
   shared drafter prompt, `dispatch.md` and the skill's wording.
5. **Success is cheaper at the same quality** (the owner's choice A), measured over the next two to three
   plans, with the Wrong-if bars below.

## A brief story

Each task of a brief story holds:

- **Files** to create or modify, and its **Reading** ranges (the entry's, narrowed where useful).
- **Behaviour:** what changes, in prose, naming each contract item it uses or exposes.
- **Tests:** each test by name, what it asserts, and its `Fails without:` line.
- **Sketch,** for a task its story's risk file lists:
  - the steps, numbered, in order;
  - **Invariants:** what holds whatever happens (for example, "the old setting is back on disk when
    `saveRemote` fails");
  - **Failure paths:** each error and the state it leaves;
  - for each invariant and failure path, the test that pins it.

A brief story holds no fenced block. An exact string a test matches goes inline in backticks. Doc changes
are one line each ("README: the new `--remote` flag"); the per-story doc pass writes them.

## The contract carries behaviour

- Each item of the names contract that one story exposes to another gains a **Behaviour:** sentence: what
  callers may rely on (the result and error envelope, ordering, ownership and side effects, bounds). For
  example: "`fetch` leaves a part owned by the job user, mode 0400; `startJob` never changes it."
- The design session writes them with the skeleton; the question round settles the items drafters discover,
  each with its Behaviour sentence.
- The contract stays free-form markdown, so no lint can tell a cross-story item from a story's own; the
  skeleton reviewer checks the sentences instead (below).

## Changes

### Drafting engine (`internal/flowdraft`)

- `reviewStep` no longer takes the seams packet or dispatches the seams recon; the risk reviewers run alone.
- `fixRound` drops `seamsRecheck`: `fixStage`, `checkStep`, `fixWave`, `checkStep`, `riskRecheck`, `askOpen`.
- The Summary's `SeamsFull` and `SeamsNames` and their text go; `WaveJobs` stays. The leftover question no
  longer says the wave runs after the seams re-check.
- Kept: the question round, the premises check (it finds next to nothing in a brief story and dispatches
  premise-check only on a flag), the risk review, its re-check and the `reviewing/` and `rechecking/`
  snapshots it diffs, `Drafts after` (the guidance says brief stories don't need it).
- `SourcePremises` keeps its name: `record()` files join and check-plan failures under it too.
- A draft started on the old build resumes on the new one: its memoized seams steps go unused.

### Tools (`flow/lib`)

- `plan_packet.py` and `loom flow packet` are removed: the seams recon is the packet's only consumer.
- `check_plan.py`:
  - a brief story warns on any fenced block, and over `[brief] line_cap` lines (`estimates.toml`, 250 to
    start). Warnings, not failures: `loom flow run` re-checks a parked run's plan, so a FAIL would park runs
    of plans drafted before this change for good, and the draft engine already sends each warning to its
    story's fix job;
  - in the `Fails without:` lint, a name the story's own Tests list declares counts as held.
- `plan_review.py --select` reviews a brief story whose risk file isn't `none`, and fails it when a task the
  file lists has no Sketch or its Sketch lacks Invariants or Failure paths. Mechanical stories are never
  selected; full stories are selected as now.
- `estimates.toml`: `[brief] line_cap = 250` and `since`, set to the date of the commit that adds it; `plan_estimate.py`'s pooled
  brief figures count only brief stories from records dated on or after `since`, since today's brief stories
  ran to about 959 lines. The priors (`draft = 0.25`, `run = 1.3`) stay until three new brief stories have run.

### Agents and skills (`flow/plugin`)

- `drafter.md`: the brief shape above; doc changes as one-line pointers; a Behaviour sentence for each name it
  defines in the question round; the `D/premises/S<id>.md` duty goes.
- `risk-reviewer.md`: for a brief story, it reviews each listed task's Sketch: whether the steps' order holds,
  whether each invariant survives each failure path, and whether a test pins each. Cross-story checks are the
  skeleton review's. `plan:<n>` citations are unchanged.
- `skeleton-reviewer.md`: brief is the default it expects; a new check: every item one story exposes to another
  has a Behaviour sentence, no two stories claim the same responsibility, and no story expects behaviour the
  exposing story's entry contradicts.
- `habits`: a brief story's developer writes the tests first from the story's list and watches them fail, then
  the code. Before writing, it checks each contract item its story uses against the landed code: drift that
  keeps the Behaviour sentence is the smallest fix and a deviation; behaviour that doesn't match is a
  `NEEDS_CONTEXT` whose text starts `CONTRACT <item>:`.
- `manager.md`: a `CONTRACT` question is answered by amending the contract and sending a fix to the story that
  exposed the item, or by adapting the asking story; the answer names which.
- `/flow:draft` skill: wording only.

### Run engine (`internal/flowrun`)

- The brief `formNote` carries the habits' brief rule to the developer and tells the first review to check that
  the story's exposed items honour their Behaviour sentences and that a test pins each.
- The record counts the run's `NEEDS_CONTEXT` questions whose text starts `CONTRACT ` (a line in the record).
  No new question kind: the web API, the UI and the answer forms don't change.
- Brief stories go to `intermediate-dev`; `junior-dev` keeps fully specified mechanical work (guidance, not
  code: the entry names the developer).

### Guidance and docs

- `flow/plugin/docs/dispatch.md`: the Story forms table, the brief shape and the sketch; the seams sections and
  the wave fix steps go.
- `session/loom_context_flow.md`: the design session proposes brief by default.
- `flow/README.md`, `flow/PROVENANCE.md` (the entry and its Wrong-if), `flow/plugin/docs/records.md`, the
  retro skill (the `CONTRACT` count), `internal/flowdraft/README.md` and `CLAUDE.md` (rules naming the wave and
  seams tests), `docs/claude/flow-agent-jobs.md`, `USAGE.md` (`loom flow packet`).

## Measurement and Wrong-if

The next two to three plans are drafted with brief as the default. `flow/PROVENANCE.md` carries the entry:

- **Wrong if** drafting plus run averages over $8 a story across the trial plans (baseline $12.52, retro
  2026-11-20; $15.20 remote job workers part 1, $13.80 flow pipeline part 2).
- **Wrong if** the trial's final reviews find more than one behaviour bug in total (baseline 0.18 a run).
- **Wrong if** `CONTRACT` questions average over one a run; then a cross-story check returns, on the contract
  text only.
- Reported, not barred: first-review Critical + Important findings a story (expected to rise toward brief's
  0.24).

A failed bar is answered in guidance: the design session proposes `full` again for the story classes that
failed. `/flow:retro` reads every figure from the records.

## Testing

- `bash flow/lib/test.sh`:
  - `check_plan`: a brief story's fenced block warns; a brief story over the cap warns; a test name declared in
    a brief story's Tests list counts as held for `Fails without:`; a full story's fences still pass.
  - `plan_review`: a brief story with a risk file is selected; one whose listed task lacks a Sketch, Invariants
    or Failure paths fails; a brief story whose risk file is `none` is not selected; a mechanical one never.
  - `plan_estimate`: brief stories dated before `since` don't count toward the pooled figures.
  - `plan_packet`'s tests go with it; the agent lint passes on the edited prompts.
- Go:
  - `internal/flowdraft`: the review step dispatches no seams recon; the fix round runs no seams re-check and
    still runs the wave; a draft state from the old build, with seams steps memoized, resumes and commits.
  - `internal/flowrun`: the brief review golden; the record's `CONTRACT` count, both sides (a `CONTRACT`
    question counted, another `NEEDS_CONTEXT` not).
- Gates: `CGO_ENABLED=0 go test ./...`, the race detector, `go run ./tools/claudemd`, and
  `go test -tags e2e ./e2e/...`.

## Rollout

- One plan, built inline. The engine changes ship in the binary: the daemon needs a rebuild before the first
  trial plan drafts.
- No draft is in flight. Flow pipeline part 3 stays paused until the trial reports.

## Out of scope

- Removing `full` or `mechanical`, `loom flow premises`, premise-check, `conformance` or `Drafts after`: each
  still serves full or mechanical stories, and none costs a brief story anything.
- Removing the fix wave: it serves leftover findings and the manager's amendments, not only the seams.
- A new question kind for contract mismatches.
- Measuring defects that escape to main (fix commits on flow-built features after merge): worth doing, its own
  change.
