# The Flow Pipeline, Part 3: The Pipeline and the Gates Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: this plan is written for the supervised option. Run `/flow:draft <this plan>` from a fresh session, then `/flow:run <this plan>`.

**Goal:** Carry a plan from one approval of its skeleton to the second gate, and from one tap there to a finished run: the design session submits, the owner approves on the board, the daemon pauses the session and starts the draft engine, and starts the run engine when the owner taps start; `/flow:draft` and `/flow:run` are removed.

**Architecture:** A pipeline is a record in the worktree's flow state (`<state>/pipelines/<id>.json`), in a new package `internal/flowpipe`, that only the daemon writes. `internal/flowview` reads it with the engine states, so the gates reach every client as cards on the existing flow summaries. The daemon moves the record from what the engine states say, runs each engine with the record's environment (a pipeline launch id the daemon resolves to the design session, and a flow copy in the worktree's git dir), and takes the gates' words through `AnswerFlow`. One new `Core` method, `SubmitFlow`; no `rpc.Protocol` bump.

**Tech Stack:** Go (testify), Python 3 and bash (`flow/lib`), TypeScript, React 19, Vite, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`

**Part:** 3 of 3

**Budget:** draft $15; run $43 (estimate 2026-11-30)

## File structure

- `internal/flowdraft/review.go`, `handle.go`, `flow/lib/plan_estimate.py`, `internal/flowview/stages.go`: part 2's Minors (Story 1).
- `internal/flowpipe/` (new): `record.go` (the record, its load, save and list, ids, keys, launch), `move.go` (the moves), with `README.md`, `CLAUDE.md` and `testmain_test.go` (Story 2). `tools/claudemd/lint.go` and `docs/ARCHITECTURE.md` learn the package.
- `internal/flowcore/state.go`, `internal/cli/flow_draft.go`, `internal/cli/flow_run.go`, `internal/flowdraft/summary.go` (new), `internal/flowview/find.go`, `internal/flowview/pipeline.go` (new): the engines' `--pipeline` and the summary's pipeline (Story 3).
- `internal/cli/flow_submit.go` (new), `core/flow_pipeline.go` (new), `core/iface.go`, `core/loop_core.go`, `core/rpc/methods_gen.go` (generated), `docs/specs/protocol.md` (generated): submit and the record list (Story 4).
- `core/flow_pipeline.go`, `core/flow_cards.go`, `core/flows.go`, `core/mod.go`, `core/view.go`: the pipeline's launch, environment, moves and cards (Story 5).
- `core/flow_gates.go` (new), `internal/cli/flow_gate.go` (new): the gates' words and the CLI's gate commands (Story 6).
- `internal/web/flow.go`, `unions.go`, `triggers.go`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `app/state_flow_card.go`, `ui/overlay/flowCardOverlay.go`: the cards on the phone and in the TUI (Story 7).
- `flow/plugin/skills/`, `flow/plugin/docs/dispatch.md`, `session/loom_context_flow.md`, `USAGE.md` and the other texts of spec T8: the removal (Story 8).
- `e2e/flow_pipeline_test.go` (new): the pipeline end to end (Story 9).

## Names contract

**The record (Story 2)**, package `flowpipe` in `internal/flowpipe`:

- `const Schema = 1` (Story 2).
- The states (Story 2): `const StateSubmitted = "submitted"`, `const StateDrafting = "drafting"`, `const StateDrafted = "drafted"`, `const StateRunning = "running"`, `const StateEnded = "ended"`, `const StateCancelled = "cancelled"`.
- The gates' words (Story 2): `const WordApprove = "approve"`, `const WordStart = "start"`, `const WordCancel = "cancel"`, `const WordDone = "done"`.
- The bounds (Story 2): `const MaxRecord = 256 << 10`, `const MaxEstimate = 16 << 10`, `const MaxNote = 48 << 10`.
- `type Entry struct { ID string; Title string; Tier string; Form string }` (Story 2), json keys `id`, `title`, `tier`, `form`: a story of the skeleton as the first gate shows it.
- `type Record struct` (Story 2), every time an RFC 3339 UTC string:
  - `Schema int` (json `schema`), `ID string` (`id`), `State string` (`state`)
  - `Plan string` (`plan`), `Spec string` (`spec`): repo-relative and clean
  - `Part string` (`part,omitempty`): `3 of 3`, or ""
  - `Budget string` (`budget`): the skeleton's `**Budget:**` line's value
  - `Session uint64` (`session`): the design session's `InstanceID`; `Title string` (`title`); `Account string` (`account,omitempty`)
  - `Launch string` (`launch,omitempty`): `LaunchOf(ID)`, set at the first approve
  - `Draft string` (`draft,omitempty`), `Run string` (`run,omitempty`): the engines' ids
  - `Submitted string` (`submitted`), `Approved string` (`approved,omitempty`), `DraftedAt string` (`drafted_at,omitempty`), `Started string` (`started,omitempty`), `EndedAt string` (`ended_at,omitempty`)
  - `Outcome string` (`outcome,omitempty`): `draft <status>` or `run <status>`, or `cancelled`
  - `Dismissed bool` (`dismissed,omitempty`)
  - `Failure string` (`failure,omitempty`): the last gate action's failure, cleared by the next move
  - `Stories []Entry` (`stories`), `Estimate string` (`estimate`): what the first gate shows
- `func (r *Record) Live() bool` (Story 2): its state is neither `ended` nor `cancelled`.
- `func (r *Record) Newer() bool` (Story 2): `r.Schema > Schema`.
- `func Dir(stateDir string) string` (Story 2): `<stateDir>/pipelines`.
- `func Path(stateDir string, id string) string` (Story 2): `<Dir>/<id>.json`.
- `func Load(path string) (*Record, error)` (Story 2): refuses a file over `MaxRecord`, bad JSON, an empty `ID`, and, unless `Newer`, a `State` outside the six.
- `func Save(path string, r *Record) error` (Story 2): refuses a `Newer` record, an `Estimate` over `MaxEstimate` and an encoding over `MaxRecord`; writes a temporary file in the same directory and renames it.
- `type File struct { Path string; Rec *Record; Err error }` (Story 2).
- `func List(stateDir string) ([]File, error)` (Story 2): every `*.json` in `Dir`, by name; a missing directory is no files and no error.
- `func NextID(stateDir string, stem string) (string, error)` (Story 2): `stem`, then `stem-2` and on, the first no file of `Dir` holds.
- `const LaunchPrefix = "pipeline:"` (Story 2); `func LaunchOf(id string) string` and `func IDOfLaunch(launch string) (string, bool)` (Story 2).
- `func CopyDir(gitDir string, id string) string` (Story 2): `<gitDir>/loom-flow/<id>`, the pipeline's flow copy.
- The card keys (Story 2): `func GateKey(id string, state string) string` is `gate:<id>:<state>`, `func EndedKey(id string) string` is `ended:<id>`, `func UnreadableKey(path string) string` is `pipeline:<path>`, and `func ParseKey(key string) (kind string, id string, state string, ok bool)` reads the first two, `kind` being `gate` or `ended`.
- `type Seen struct { ID string; Status string }` (Story 2): an engine state that names the pipeline, its status `flowcore`'s.
- `var ErrEngineGone error` (Story 2).
- `func Move(r *Record, draft *Seen, run *Seen, now time.Time) (bool, error)` (Story 2): the moves of spec T5, applied in order until none applies, true when `r` changed; `submitted` with a `draft` sets `Draft`; a `drafting` record whose `draft` is nil, and a `running` one whose `run` is nil, is `ErrEngineGone`, wrapped with the id, and changes nothing.

**The engines and the summary (Story 3):**

- `flowcore.Common` gains `Pipeline string` (json `pipeline,omitempty`) (Story 3).
- `loom flow draft start PLAN --pipeline ID` and `loom flow run start PLAN --pipeline ID` (Story 3): store `ID` in the state; refuse, exit 2, a record that is missing, unreadable, `Newer`, names another plan, or is not `submitted` (draft) or `drafted` (run), with `loom flow <draft|run> start: pipeline <ID> is <state>, not <wanted>; nothing was started` for the last. `show` prints a `pipeline: <ID>` line when it is set.
- `func SummaryText(st *State) string` in `flowdraft` (Story 3): what `loom flow draft show` prints for an ended draft's summary, moved out of `internal/cli` so the daemon's card shows the same lines.
- `flowview.Summary` gains (Story 3):
  - `Pipeline *flowpipe.Record`: the plan's live record, else its newest by `Submitted`, nil for none
  - `PipelinePath string`: that record's path from the top level
  - `PipelineDraft *flowpipe.Seen`, `PipelineRun *flowpipe.Seen`: the newest draft and run state whose `Pipeline` is the record's id, nil for none
  - `PipelineErr string`: why the record can't be read, or `ErrEngineGone`'s text, "" otherwise
  - `GateText string`: the body of the record's gate card, "" when it shows none (spec T6): for `submitted` the stories, the estimate and the Budget line; for `drafted` `SummaryText` of the draft and its cost against the budget's draft figure
- A record that fails `Load` is a `Summary` of its own (Story 3): `Plan` its path from the top level, `Title` `pipeline <file stem>`, `PipelinePath` and `PipelineErr` set, nothing else.

**Submit (Story 4):**

- `type FlowSubmit struct { Launch string; Worktree string; Plan string; Spec string; Part string; Budget string; Stories []flowpipe.Entry; Estimate string }` (Story 4), in `core`.
- `SubmitFlow(submit FlowSubmit, req ReqID)` (Story 4): a request in `core.Core`; its `Reply.ID` is the design session's. Refusals, each matching `ErrRefused`: `no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)`, `the launch is no served session's`, `<worktree> is not <title>'s worktree`, `<worktree> has a live pipeline, <id> (<state>)`.
- `loom flow submit PLAN` (Story 4): its checks of spec T2 in that order, each failing with exit 2 and the check's own lines; on success prints `submitted <plan>: the first gate is on the board; end your turn here`.
- `loom flow pipelines` (Story 4): one line a record of the worktree's state dir, `<id>  <state>  <plan>`, and `<file>  unreadable: <why>` for one that fails `Load`; no daemon call.

**The daemon's side (Stories 5 and 6)**, in `core`:

- The card kinds (Story 5): `const FlowCardGateDraft = "gate-draft"`, `const FlowCardGateRun = "gate-run"`, `const FlowCardPipelineEnded = "pipeline-ended"`, `const FlowCardPipelineUnreadable = "pipeline-unreadable"`; a pipeline card's `FlowCard.Run` is the pipeline's id, and its `Key`, `Words` and `FreeText` are spec T6's.
- `func (m *Model) pipelineEnv(inst *session.Instance, rec *flowpipe.Record) ([]string, error)` (Story 5, private; Story 6 calls it): `LOOM_FLOW_ROOT=<CopyDir>`, `LOOM_LAUNCH=<rec.Launch>` and the record account's environment; refuses a record with no `Launch`.
- `func (m *Model) savePipeline(inst *session.Instance, path string, rec flowpipe.Record, removeCopy bool)` (Story 5, private; Story 6 calls it): saves the record from a job, removing the flow copy first when `removeCopy`, then asks for a flow look of the session.
- `const pipelineStartTimeout = 5 * time.Minute` (Story 6, private).
- The note a send-back delivers (Story 6): `From the owner, sending the skeleton back at the pipeline's first gate:` and the note on the next line.
- The refusals of a gate word (Story 6), each through `AnswerFlow`'s reply: `<id>'s gate is <key now>, not <key>; nothing was done`, `<word> is not a word of <kind>`, `the session is paused: resume it before sending the skeleton back`.

**The CLI's gate commands (Story 6):**

- `loom flow approve PLAN`, `loom flow send-back PLAN --note TEXT`, `loom flow start PLAN`, `loom flow cancel PLAN` (Story 6): resolve the session whose worktree is the current one and its summary of `PLAN`, then call `AnswerFlow` with the record's current key; `cancel` works in any live state.
- `func launchedByLoom() (string, bool)` (Story 6, private): the first of `LOOM_LAUNCH`, `LOOM_FLOW_AGENT`, `LOOM_FLOW_RUN`, `LOOM_JOB`, `LOOM_DAEMON_CHILD` that is set. Each gate command refuses, exit 2, with `loom flow <cmd>: refused inside a process loom launched ($<NAME> is set); pass the gate from the board, the TUI, or a shell outside loom`.

**The clients (Story 7):**

- `flowQuestionKind` gains `gate-draft`, `gate-run`, `pipeline-ended` and `pipeline-unreadable` (Story 7); `flowSummaryJSON` gains `pipeline`, `{"id": string, "state": string}` or null (Story 7).
- The pushes (Story 7): once per card key, `<title>: approve the skeleton` for `gate-draft`, `<title>: drafted, start the run?` for `gate-run`, `<title>: <outcome>` for `pipeline-ended`; a summary with a pipeline gets neither `<title>: drafted` nor the run-ended push.

**For every story:** each test's `Fails without:` line names a change to the code that the test, as written, really catches when run. A guard is pinned on both sides: the case it spares and the case it must still act on. Fixtures are built through the production path: records through `flowpipe.Save`, engine states through their `Save` and start paths, sessions through `NewForTest` and `SetWorkspacesForTest`.

## Stories

- **Story 1** — Part 2's Minors: an owner's `continue`, the estimate's overhead, an ended draft's stage.

  Fixes the three findings the final review of part 2 left (spec T9). An owner's `continue` on a draft's `design-finding` or `premise-design` reaches the fixer as an instruction to go on as the draft stands, never the line `Decision: continue`, in both places that append the decision. `plan_estimate` adds the draft overhead for every draft-run record, not only one with per-form draft figures. `draftUnfinished` holds only for a draft that runs or is parked, so the board shows a stopped, cancelled or failed draft as ended with its status.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowdraft/review.go`, `internal/flowdraft/handle.go`, `internal/flowdraft/review_test.go`, `internal/flowdraft/engine_test.go`, `flow/lib/plan_estimate.py`, `flow/lib/plan_estimate_test.py`, `internal/flowview/stages.go`, `internal/flowview/find_test.go`
  - **Interfaces:** none
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./internal/flowdraft/ ./internal/flowview/'`
  - **Review:** light
  - **Form:** brief
  - **Reading:** spec T9; `internal/flowdraft/review.go:180-220`; `internal/flowdraft/handle.go:70-110`; `internal/flowdraft/decide.go:215-240`; `internal/flowcore/answers.go:100-120`; `flow/lib/plan_estimate.py:90-130`; `flow/lib/plan_measures.py:200-230`; `internal/flowview/stages.go:90-155`

- **Story 2** — `internal/flowpipe`: the pipeline's record and its moves.

  Adds the package that owns the record (spec T1, T5, T12): its type, its load and its atomic save with the bounds, the list of a state dir's records, the next free id, the launch id, the flow copy's path, the card keys, and `Move`, the pure rule that moves a record from the engine states that name it. Nothing calls it yet. A newer record loads and refuses to save. The package gets its `README.md`, its `CLAUDE.md` (only the daemon writes a record; moves only through `Move`), a `TestMain` that isolates loom's dirs, a row in `docs/ARCHITECTURE.md`, and the lint's package list.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowpipe/record.go`, `internal/flowpipe/record_test.go`, `internal/flowpipe/move.go`, `internal/flowpipe/move_test.go`, `internal/flowpipe/testmain_test.go`, `internal/flowpipe/README.md`, `internal/flowpipe/CLAUDE.md`, `tools/claudemd/lint.go`, `docs/ARCHITECTURE.md`
  - **Interfaces:** exposes every name under "The record"; uses `flowcore`'s statuses and `flowcore.Ended`
  - **Verify:** `CGO_ENABLED=0 go test ./internal/flowpipe/ ./tools/claudemd/`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec §1, §15, T1, T5, T12; `internal/flowcore/state.go`; `internal/flowcore/CLAUDE.md`; `internal/flowdraft/state.go:1-120`; `internal/flowdraft/testmain_test.go`; `core/web_store.go:1-80`; `tools/claudemd/lint.go:40-80`

- **Story 3** — The engines name their pipeline, and the summary carries it.

  `loom flow draft start` and `loom flow run start` take `--pipeline` and store it in the engine's state, refusing a record that is not in the state that start belongs to (spec T5); `show` prints it. `flowview.Find` reads the worktree's records beside the engine states (T1): each plan's summary gets its record, the engine states that name it, the reason it can't be read or names an engine that is gone, and the gate card's body; a record that fails to load is a summary of its own. The draft summary's printer moves from `internal/cli` to `flowdraft.SummaryText` so the card and `draft show` print the same lines.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowcore/state.go`, `internal/flowcore/state_test.go`, `internal/flowdraft/summary.go`, `internal/flowdraft/summary_test.go`, `internal/cli/flow_draft.go`, `internal/cli/flow_draft_test.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_engine.go`, `internal/flowview/find.go`, `internal/flowview/pipeline.go`, `internal/flowview/pipeline_test.go`, `internal/flowview/README.md`, `internal/flowview/CLAUDE.md`
  - **Interfaces:** exposes `Common.Pipeline`, the start commands' `--pipeline` and its refusal, `flowdraft.SummaryText`, and the `Summary` fields; uses Story 2's `Record`, `Load`, `List`, `Path`, `Seen`, `Move`'s `ErrEngineGone` and the states
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowcore/ ./internal/flowdraft/ ./internal/flowrun/ ./internal/flowview/ ./internal/cli/`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec T1, T5, T6; `internal/flowview/CLAUDE.md`; `internal/flowview/find.go:25-160`, `:180-470`; `internal/flowview/paths.go:30-135`; `internal/cli/flow_draft.go:160-320`, `:620-790`; `internal/cli/flow_run.go:40-330`; `internal/cli/flow_engine.go:120-200`
  - **Drafts after:** Story 2

- **Story 4** — `loom flow submit`: the design session hands the skeleton to the daemon.

  Adds `Core.SubmitFlow` by the checklist for a new `Core` method (spec T2): the model resolves the launch to a live served session, checks the worktree is that session's and has no live pipeline, takes a free id, and writes the record as `submitted` with the session's id, title and account, from a job. `loom flow submit` makes spec T2's checks first, so a refusal costs nothing, then sends the skeleton's stories and the estimate's text with the request, and prints that the gate is on the board. `loom flow pipelines` lists the worktree's records from the files. No rule is added to `core/CLAUDE.md` or `internal/cli/CLAUDE.md`, which have no room; the supporting text goes to `docs/claude/flow-agent-jobs.md`.

  - **Developer:** intermediate-dev
  - **Files:** `core/flow_pipeline.go`, `core/flow_pipeline_test.go`, `core/iface.go`, `core/loop_core.go`, `core/requests.go`, `core/requests_test.go`, `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `internal/cli/flow_submit.go`, `internal/cli/flow_submit_test.go`, `internal/cli/flow.go`, `internal/cli/README.md`, `docs/claude/flow-agent-jobs.md`, `USAGE.md`
  - **Interfaces:** exposes `FlowSubmit`, `SubmitFlow`, its refusals, `loom flow submit` and `loom flow pipelines`; uses Story 2's `Record`, `Entry`, `NextID`, `Save`, `List`, `Path` and `MaxEstimate`
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./core/... && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec §16, T2, T7; `docs/claude/adding-a-core-method.md`; `core/CLAUDE.md`; `internal/cli/CLAUDE.md`; `core/feedback.go:20-40`; `core/feedback_requests.go:20-80`; `core/iface.go:110-125`, `:250-270`; `internal/cli/feedback.go:100-160`; `internal/cli/flow_engine.go:120-200`; `internal/cli/flow_draft.go:170-260`; `internal/cli/flow.go:30-130`
  - **Drafts after:** Story 2

- **Story 5** — The daemon follows a pipeline: its launch, its environment, its moves and its cards.

  Makes a pipeline the design session's across restarts (spec T3, T5, T6). `instByLaunch` resolves a `pipeline:` launch through the served flow summaries to the record's session, whatever its status, so the engines' and agents' jobs are owned by it and a kill cancels them. Every command the daemon runs for a summary with a launched pipeline (answer, resume, the automatic resume, pricing) takes `pipelineEnv` rather than the instance's launch and flow root. After each flow look the model runs `flowpipe.Move` on each live record and saves a changed one through `savePipeline`, removing the flow copy on a move to `ended`. `cardOf` shows the pipeline's cards ahead of the engine's: `pipeline-unreadable` when `PipelineErr` is set, `gate-draft` at `submitted`, `gate-run` at `drafted`, `pipeline-ended` at `ended` until dismissed, with `GateText` as their body, the ended card's cost from the board's pricing and its next-part line from `Part`; every pipeline card counts as `NeedsYou`.

  - **Developer:** intermediate-dev
  - **Files:** `core/flow_pipeline.go`, `core/flow_pipeline_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/flows.go`, `core/flows_test.go`, `core/mod.go`, `core/queue_ops.go`, `core/queue_ops_test.go`, `core/view.go`, `core/README.md`, `core/CLAUDE.md`, `docs/claude/flow-agent-jobs.md`
  - **Interfaces:** exposes the four card kinds, `pipelineEnv` and `savePipeline`; uses Story 2's `Move`, `Save`, `CopyDir`, `IDOfLaunch` and keys, and Story 3's `Summary` fields
  - **Verify:** `CGO_ENABLED=0 go test ./core/... ./internal/flowview/`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec §18, T3, T5, T6; `core/CLAUDE.md`; `core/flows.go:60-260`, `:520-570`; `core/flow_cards.go`; `core/view.go:100-235`; `core/mod.go:440-480`; `core/queue_ops.go:20-40`, `:420-450`
  - **Drafts after:** Story 3

- **Story 6** — The gates' words: approve, send back, start, cancel and done.

  `AnswerFlow` routes a `gate:` or `ended:` key to the pipeline and every other key to the engine as today (spec T5, T6, T7). `approve` writes the flow copy from the daemon's build, saves the launch, pauses the design session and waits for the pause, then runs `loom flow draft start --pipeline` under `pipelineStartTimeout` with `pipelineEnv`; a failed pause starts nothing, a refused start leaves the record `submitted` with its text. A note sends the skeleton back to a live session as a message and removes the record. `start` runs `loom flow run start --pipeline`; `cancel` runs the live engine's cancel, then marks the record `cancelled` and removes the copy; `done` dismisses an ended record. A key that is not the record's current one is refused. `loom flow approve`, `send-back`, `start` and `cancel` call it from a shell outside loom and refuse inside any process loom launched.

  - **Developer:** intermediate-dev
  - **Files:** `core/flow_gates.go`, `core/flow_gates_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/requests.go`, `internal/cli/flow_gate.go`, `internal/cli/flow_gate_test.go`, `internal/cli/flow.go`, `internal/cli/README.md`, `docs/claude/flow-agent-jobs.md`, `USAGE.md`
  - **Interfaces:** exposes the gate words' handling through `AnswerFlow`, the send-back note, the refusals, the four CLI commands and `launchedByLoom`; uses Story 2's keys, words, `CopyDir`, `LaunchOf` and `MaxNote`, Story 3's `--pipeline`, and Story 5's `pipelineEnv`, `savePipeline` and card kinds
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./core/... && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec §17, §19, T4 to T7; `core/CLAUDE.md`; `core/flow_cards.go:300-500`; `core/requests.go:240-290`, `:360-390`; `core/ops.go:200-230`; `core/mod.go:440-500`; `core/watch_actions.go:560-590`; `flow/embed.go:25-60`; `internal/cli/flow_run.go:440-520`
  - **Drafts after:** Story 5

- **Story 7** — The phone and the TUI show the pipeline's cards.

  The web layer passes the summary's pipeline on and lists the four new card kinds; the flow panel shows a gate card's body preformatted, its words as buttons and the send-back note as its text field, and the board's phase line names the pipeline's state (spec T6). The phone pushes once per pipeline card and drops the draft-ended and run-ended pushes for a pipeline's engines. The TUI's card overlay labels the new kinds and the send-back field. `internal/web/CLAUDE.md` has 125 bytes of room.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/flow.go`, `internal/web/flow_test.go`, `internal/web/unions.go`, `internal/web/unions_test.go`, `internal/web/triggers.go`, `internal/web/triggers_test.go`, `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/panels/flow/flow.test.tsx`, `internal/web/dist`, `app/state_flow_card.go`, `app/state_flow_card_test.go`, `ui/overlay/flowCardOverlay.go`, `ui/overlay/flowCardOverlay_test.go`
  - **Interfaces:** exposes the `pipeline` field, the card kinds in the union and the pushes; uses Story 5's card kinds and Story 3's `Summary.Pipeline`
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./internal/web/ ./app/ ./ui/... && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'`
  - **Review:** light
  - **Form:** brief
  - **Reading:** spec T6; `internal/web/CLAUDE.md`; `internal/web/ui/CLAUDE.md`; `internal/web/flow.go:100-230`, `:440-475`; `internal/web/unions.go:120-135`; `internal/web/triggers.go:290-380`; `internal/web/fleet.go:230-245`; `internal/web/ui/src/panels/flow/FlowBody.tsx:140-240`; `app/state_flow_card.go`; `ui/overlay/flowCardOverlay.go`
  - **Drafts after:** Story 5, Story 6

- **Story 8** — `/flow:draft` and `/flow:run` are removed, and the supervised option ends in `loom flow submit`.

  Deletes the two skills and rewords every text that names them or the two `/clear` steps (spec §20, T8): the plugin's manifest, the flow README and CLAUDE.md, a removal row in PROVENANCE, the embed test's skill check, the session context's supervised option and skill list, the dispatch guide's option, fresh-session passage, handover step and engine headings, `/flow:init`'s output, USAGE, the architecture table, the flow-agent-jobs guide, two READMEs, two agent descriptions, `records.md`, and the user-visible strings of the Python tools and the CLI. The readers of the older Design stage shape and of `STATE.md`, and every text that describes what an older draft did, stay.

  - **Developer:** intermediate-dev
  - **Files:** `flow/plugin/skills/draft/SKILL.md`, `flow/plugin/skills/run/SKILL.md`, `flow/plugin/skills/init/SKILL.md`, `flow/plugin/.claude-plugin/plugin.json`, `flow/embed_test.go`, `flow/README.md`, `flow/CLAUDE.md`, `flow/PROVENANCE.md`, `flow/plugin/docs/dispatch.md`, `flow/plugin/docs/records.md`, `flow/plugin/agents/risk-reviewer.md`, `flow/plugin/agents/skeleton-reviewer.md`, `flow/lib/check_plan.py`, `flow/lib/plan_skeleton.py`, `flow/lib/plan_review.py`, `flow/lib/flowconf.py`, `flow/lib/doctor.py`, `flow/lib/plan_join.py`, `flow/lib/plan_measures.py`, `flow/lib/agent_costs.py`, `session/loom_context_flow.md`, `internal/cli/flow.go`, `internal/cli/flow_draft.go`, `internal/flowrun/README.md`, `internal/flowdraft/README.md`, `docs/ARCHITECTURE.md`, `docs/claude/flow-agent-jobs.md`, `USAGE.md`
  - **Interfaces:** none; uses the names of Stories 4 and 6's commands
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ ./session/ ./internal/flowview/ ./tools/claudemd/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
  - **Review:** light
  - **Form:** brief
  - **Reading:** spec §20, T8; `docs/superpowers/specs/2026-11-11-flow-supervise-removal-design.md`; the hits of `git grep -n -E 'flow:draft|flow:run|/clear|clear twice|skills/(draft|run)'` outside `docs/superpowers`, `docs/plans` and `CHANGELOG.md`; `session/loom_context_flow.md`; `flow/plugin/docs/dispatch.md:10-135`, `:900-1030`
  - **Drafts after:** Story 4, Story 6

- **Story 9** — The pipeline end to end.

  An `e2e` test (spec Tests, T11) on a private tmux server with a stub Claude program set as the global config's program: a design session submits a committed skeleton, `loom flow approve` from the test's plain shell pauses the session and starts the draft engine, the stub's drafters and manager carry the draft to `drafted`, `loom flow start` starts the run, the stub's developers and reviewers carry it to `ended`, and the record, the cards and the paused session are checked at each step. A second case restarts the daemon while the draft runs and checks the engine is resumed with the pipeline's environment and its jobs keep their owner.

  - **Developer:** intermediate-dev
  - **Files:** `e2e/flow_pipeline_test.go`, `e2e/testdata/flowstub/claude`, `e2e/testdata/flowstub/plan.md`, `e2e/testdata/flowstub/spec.md`, `e2e/CLAUDE.md`
  - **Interfaces:** none; uses Story 4's `loom flow submit`, Story 6's `loom flow approve` and `loom flow start`, and Story 4's `loom flow pipelines`
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test -tags e2e -timeout 30m -run TestE2E_FlowPipeline ./e2e/'`
  - **Review:** light
  - **Form:** brief
  - **Reading:** spec Tests, T11; `e2e/CLAUDE.md`; `e2e/reexec_test.go`; `e2e/mod_test.go`; `e2e/testmain_test.go`; `internal/cli/flow_agent_exec.go:255-265`
  - **Drafts after:** Story 4, Story 6

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
