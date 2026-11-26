# The Flow Pipeline, Part 2: The Draft Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: this plan is written for the supervised option. Run `/flow:draft <this plan>` from a fresh session, then `/flow:run <this plan>`.

**Goal:** Make a plan's drafting need no session after its start: a Go engine does what `/flow:draft`'s manager session did by hand, asks the headless `flow:manager` each judgement, and shows what only the owner can answer as a card.

**Architecture:** The run engine's generic half (the state both engines save, the memo and replay, parking, tracks, the usage-limit and API-error retries) moves to a new package, `internal/flowcore`, behind hooks, and the judge follows it; `internal/flowrun` keeps an alias for every name that moves. A second engine, `internal/flowdraft`, drives the drafters, the reviewers and flow's plan tools through an `Effects` interface that `internal/cli` implements, with one forked track per agent that runs at once and the manager asked only between them. `loom flow draft` mirrors `loom flow run`. `internal/flowview` reads a draft's state beside the runs', and the daemon answers, resumes and prices a draft by the summary's kind, so a draft's question is the card a run's is. No `rpc.Protocol` bump: every wire change is an addition.

**Tech Stack:** Go (testify), Python 3 and bash (`flow/lib`), TypeScript, React 19, Vite, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`

**Part:** 2 of 3

**Budget:** draft $43; run $27 (estimate 2026-11-26)

## File structure

- `internal/flowcore/` (new): `state.go` (`Common`, `Question`, `Answer`), `answers.go` (the kinds' table), `records.go`, `parse.go`, `engine.go` (`Engine`, `Track`, `Hooks`, `Effects`), `judge.go` (Story 2), with `README.md`, `CLAUDE.md` and `testmain_test.go`. `internal/flowrun/`: the same files shrink to aliases and the run's own procedure. `tools/claudemd/lint.go` and `docs/ARCHITECTURE.md` learn the new packages.
- `flow/plugin/agents/drafter.md`, `recon.md`, `manager.md`, `flow/lib/check_plan.py`, `flow/lib/plan_skeleton.py`, `internal/cli/flow_agent.go`, `flow_agent_exec.go`: the agents' headless report lines, the resume of a finished run, the skeleton's JSON.
- `internal/flowdraft/` (new): `state.go`, `steps.go`, `briefs.go`, `parse.go`, `engine.go` (the start to the drafting), `check.go`, `review.go`, `fix.go`, `commit.go` (the join to the commit), `doc.go` (the state as a document), with `README.md`, `CLAUDE.md` and `testmain_test.go`.
- `internal/cli/flow_draft.go`, `flow_draft_fx.go` (new), `flow_conf.go`, `flow.go`: the commands, the effects, the tools. `flow/plugin/skills/draft/SKILL.md`: the skill starts the draft and stops.
- `flow/lib/agent_costs.py`, `flow/lib/plan_measures.py`, `internal/flowview/costs.go`: `costs draft` and both shapes of the Design stage line.
- `internal/flowview/find.go`, `stages.go`, `docs.go`, `detail.go`, `core/flows.go`, `core/flow_cards.go`: a draft's summary, its card, its resume and its price.
- `internal/web/flow.go`, `unions.go`, `triggers.go`, `internal/web/ui/src/panels/flow/FlowBody.tsx`: the kind, the new question kinds, the push, the hint.

## Names contract

**The shared core (Story 1)**, package `flowcore` in `internal/flowcore`. `internal/flowrun` keeps a type alias, a constant or a forwarding function under its old name for every name below that it exported, so `flowrun.Question`, `flowrun.AnswerForm` and the rest still compile.

- Moved with their fields, methods and JSON tags as they are (Story 1): `Report`, `Limit`, `AgentRecord`, `AgentRecordJob`, `AgentPath`, `ReadAgent`, `LoadAgent`, `SaveAgent`, `AgentSchema`, the agent statuses (`AgentRunning`, `AgentFailed`, `AgentCancelled`, `AgentUsageLimit`, `AgentAPIError`), the run statuses (`Running`, `Parked`, `Done`, `Stopped`, `Cancelled`) and `Ended`, `Question`, `Answer`, `FromSpec`, `FromOwner`, `FromManager`, the question kinds and answer words of `answers.go`, `CheckAnswer`, `Takes`, `AnswerForm`, `Managed`, `Verdict`, `ParseVerdict`, `Committed`, `Scope`, `TagLine`, `ScrubbedVar`, `PremiseGroups`, `PremiseVerdicts`, `LimitWaitWithin`, `APIRetries`. The gate records, `Story`, `Row`, `Finding`, `Blocks`, the step names and the briefs stay in `flowrun`.
- `func (r Report) Done() bool` (Story 1): true at DONE and DONE_WITH_CONCERNS.
- `type Common struct` (Story 1), embedded first in `flowrun.State` and in `flowdraft.State`, its JSON keys those `flowrun.State` has today:
  - `Schema int` (json `schema`), `ID string` (`id`), `Status string` (`status`), `Plan string` (`plan`), `Spec string` (`spec`), `Base string` (`base`), `Start string` (`start`), `End string` (`end,omitempty`), `Roster string` (`roster`), `Profile string` (`profile`)
  - `Managers []string` (`managers`), `Engine int64` (`engine,omitempty`), `Agents []string` (`agents`), `Memo map[string]json.RawMessage` (`memo`), `Question *Question` (`question,omitempty`), `Answers []Answer` (`answers,omitempty`), `Why string` (`why,omitempty`), `AutoResumed bool` (`auto_resumed,omitempty`), `Phase string` (`phase,omitempty`), `Notes []string` (`notes,omitempty`)
- `func (c *Common) Answer(text string, session string, from string, head string) error` (Story 1): `State.Answer` as it is today.
- `type Effects interface` (Story 1), which `flowrun.Effects` and `flowdraft.Effects` embed:
  - `AgentStarted(name string) (bool, error)`
  - `Agent(dir string, name string, role string, effort string, brief string, sc Scope) (Report, error)`
  - `Resume(name string, text string) (Report, error)`
  - `Head(dir string) (string, error)`
  - `Manager(name string, brief string) (Report, error)`
  - `Answers() (string, error)`
  - `AmendSpec(entry string) error`
  - `Dirty() ([]string, error)`
  - `Commit(path string, subject string) (Committed, error)`
- `type Hooks struct` (Story 1), each field a function the engine calls under its lock; a nil field does nothing:
  - `Save func() error`: writes the host's state; never nil.
  - `Asked func(t *Track, q *Question, counted bool)`: sets `q.Story` and counts the question.
  - `Note func(t *Track, line string)`: where a track's note goes; nil appends to `Common.Notes`.
  - `QuestionAt func(t *Track) string`: the head a parked question records; nil is `t.Head`.
  - `CheckTree func(t *Track, name string) error`: the tree check before a fresh dispatch of `name`, and the head it took again on a replay.
  - `Judge func(t *Track, q *Question) (string, error)`: the manager's answer to `q`, or "" with `q`'s `Ask`, `Reading`, `Recommend` and `Paths` filled for the owner; nil parks every question. Never called on a forked track.
  - `Replayed func(t *Track, q Question, a string) error`: called when a question's answer comes from the memo, on a track that is not forked.
  - `Stepped func()`: called when a waited step ends without error (the run clears `AutoResumed` there, and so does the draft).
- `func New(st *Common, fx Effects, h Hooks) *Engine` (Story 1); `type Engine struct` is (opaque).
- `func (e *Engine) Run(main func(t *Track) error) error` (Story 1): runs `main` on the main track under the lock and returns the run's first outcome: nil when `main` returned nil, `ErrParked`, `ErrStopped`, or the error.
- `func (e *Engine) Recall(key string, v any) bool`, `func (e *Engine) Remember(key string, v any) error`, `func (e *Engine) Next(prefix string) string`, `func (e *Engine) Wait(fn func() error) error`, `func (e *Engine) Finish(err error)`, `func (e *Engine) Go(fn func() error)` (all Story 1): `Go` runs `fn` on a goroutine of its own under the lock, and a non-nil error closes the run with it (the run engine's lane track).
- `var ErrParked error`, `var ErrStopped error`, `var ErrClosed error` (Story 1).
- `type Track struct` (Story 1) embeds `*Engine` and has the exported fields `Head string` (the head last recorded), `Dir string` (the worktree it runs agents in, "" for the session's) and `Cur string` (the story in hand, "" outside one); its other fields are private.
- `func (e *Engine) NewTrack(dir string, head string) *Track` (Story 1); `func (t *Track) Forked() bool` (Story 1): true on a track `Each` made.
- `Track`'s methods (Story 1), each the run engine's of the same lower-case name as it is today: `Ask(q Question) (string, error)`, `AskNested(q Question) (string, error)`, `Policy(q Question, word string) (string, error)`, `Agent(name string, role string, effort string, brief string, sc Scope) (Report, error)`, `Resume(name string, text string) (Report, error)`, `Settle(name string, r Report) (Report, error)`, `Failed(name string, r Report) (string, error)`, `HeadAt(key string) (string, error)`, `Note(line string)`.
- `func (t *Track) Each(n int, fn func(i int, t *Track) error) error` (Story 1): runs `fn` once for each i from 0 to n-1, each on a forked track of its own, all at once, each under the engine's lock while it runs engine code, and returns when all have ended with the first non-nil error in index order; a forked track's notes are appended in index order then; with the run closed it is `ErrClosed`. A forked track's `Ask` never calls `Hooks.Judge`.
- `func StoryPrefix(id string) string` (Story 1): `s` and the id with every character outside `[A-Za-z0-9._-]` made `-`.

**The judge (Story 2)**, in `internal/flowcore/judge.go`:

- `Verdict` gains `Lines []string` (Story 2): the report's lines, in order, whose tag is one of the host's, each as `<TAG>: <value>`.
- `func ParseVerdict(report string, tags []string) (Verdict, error)` (Story 2 changes it); `flowrun.ParseVerdict(report string) (Verdict, error)` forwards with no tags.
- `const ManagerAttempts = 2`, `const ManagerContinues = 2` (Story 2): a manager step that ends at TURN_CAP is resumed with `Continue from where you stopped, and end with your report.` up to `ManagerContinues` times, each memoized as a resume is.
- `func MgrStep(id string, scope string, key string, n int) string` (Story 2): `<id>-<scope>mgr-<the first 8 hex digits of the key's SHA-256>-<n>`.
- `type Judge struct` (Story 2), the host's side of a manager step:
  - `Plan string`: the repo-relative file the manager may edit.
  - `Spec string`: the repo-relative spec; "" makes `Ask` return "" at once.
  - `Open bool`: the plan file is uncommitted throughout (the draft), so a rejected edit is always dropped and an accepted one is never judged by whether `Dirty` gained the plan.
  - `Tags []string`: the tags `Verdict.Lines` keeps.
  - `Scope func(t *Track) string`: the scope of a step's name (`s3-`, `final-` or "").
  - `Brief func(q Question, answers string, earlier string) string`
  - `Before func(t *Track, name string) error`: called before each attempt's step is started, and not again on a replay that finds the step's verdict memoized.
  - `Check func(t *Track, q Question, v Verdict) (problem string, kept []string, err error)`: what the host makes of the plan after a step whose only change is the plan: "" when it holds.
  - `Land func(t *Track, q Question) (head string, err error)`: lands an accepted edit; the head after a commit, or "".
  - `Drop func(first string, last string) (saved string, err error)`: saves and drops the rejected edit; `first` and `last` are the names of the question's first and last manager steps.
- `func (j *Judge) Ask(t *Track, q *Question) (string, error)` and `func (j *Judge) Replayed(t *Track, q Question, a string) error` (Story 2): the values of `Hooks.Judge` and `Hooks.Replayed`.
- `func (j *Judge) Commit(t *Track, key string, what string, path string, subject string) (string, error)` (Story 2): the run engine's `commit`, asking `commit-failed` as `commit:<what>:<key>:<n>`.
- `func (j *Judge) AmendSpec(t *Track, q Question, who string, text string) error` (Story 2): the run engine's `amendSpec`.
- The memo keys of a manager attempt stay those part 1 fixed (`mgrdirty:`, `mgrhead:`, `mgr:`, `mgrpath:`, `changed:`, `mgrseen:`, `problem:`, `after:`, `amend:`, `head:amend:`, `drop:`) (Story 2).

**The agents and the tools (Story 3):**

- `resumable(status string) bool` in `internal/cli/flow_agent.go` (Story 3 changes it): also true for `DONE` and `DONE_WITH_CONCERNS`; the refusal's text lists them.
- `rolePreamble(role string) string` (Story 3 changes it) gains cases for `drafter`, `recon`, `skeleton-reviewer`, `risk-reviewer` and `premise-check`.
- The drafter's report lines (Story 3 writes them into `drafter.md` and its preamble; Stories 4 and 5 read them with `TagLine`): `ENTRY: <the entry line>: <why it cannot hold>`, `UNAPPLIED: <finding id>: <why>`, a gap as `QUESTION: <the question>` before `STATUS: NEEDS_CONTEXT`. Each value is one physical line.
- The seams recon's lines (Story 3 writes them into `recon.md`; Story 5's brief repeats them and its parser reads them): `FINDING <Critical|Important> Story <id>[, Story <id>]: <the defect>`, the same with ` ENTRY` after the ids for an entry's finding, `FINDING none`, and a last line that starts `COVERAGE`.
- The manager's settlement lines (Story 3 writes them into `manager.md` and `managerPreamble`; Stories 4 and 5 read them from `Verdict.Lines`): `SETTLED: <finding id>: <what changed>`, `CLOSE: <finding id>: <why it is wrong>`, `SPLIT: <story id>: <half id>, <half id>`, `FIX: <story id>: <what changed for it>`, `WAVE: <finding id>: <story id>[, <story id>]`.
- `loom flow check-plan --skeleton --json PLAN` (Story 3): exit 0 prints one JSON object, exit 1 prints the `FAIL` lines of `--skeleton`. The object: `{"spec": string, "part": string, "budget_draft": number, "contract_lines": number, "stories": [{"id": string, "title": string, "tier": string, "form": string, "files": [string], "after": [string], "markers": [string]}]}`; `part` is `"2 of 3"` or `""`, `budget_draft` 0 with no Budget line, `tier` `deep` or `light`, `markers` the profile's landmine markers the entry's text names.

**The draft engine (Stories 4 and 5)**, package `flowdraft` in `internal/flowdraft`:

- New kinds in `flowcore`'s table (Story 4 adds them): `KindSettle = "settle"` (text, `stop`), `KindTriage = "triage"` (text, `stop`), `KindPlanCheck = "plan-check"` (text, `stop`), `KindForm = "form"` (`full`, `stop`, text), `KindOpenFinding = "open-finding"` (`accept`, `stop`, text); `WordFull = "full"`. `Managed` stays the run's list; the draft engine's own `managed(kind string) bool` (Story 4, private) adds `settle`, `triage`, `plan-check` and `form` to it.
- `const Schema = 1` (Story 4); `type State struct` (Story 4):
  - `flowcore.Common` embedded
  - `Drafts string` (json `drafts`): the drafts directory, absolute
  - `Part string` (`part,omitempty`), `Budget float64` (`budget,omitempty`): the skeleton's
  - `Stories []Story` (`stories`)
  - `Summary Summary` (`summary`)
  - `DesignStage string` (`design_stage,omitempty`): the line the commit step wrote
- `type Story struct { ID string; Title string; Tier string; Form string; Effort string; After []string; Markers []string; Files []string; Row Row }` (Story 4), json keys the lower-case names; `Effort` is `xhigh` when `Markers` is not empty, else "".
- `type Row struct { Drafter string; Drafted bool; Settled int; Findings int; Review string; Fixer string }` (Story 4): derived on each pass; `Review` is `pending`, `skipped`, `clean`, `findings` or `re-check`.
- `type Summary struct { Drafted int; Sources []SourceCount; Reviewed []string; Skipped []string; SeamsNames int; SeamsFull bool; WaveJobs int; Dropped []string; Open []string; USD float64 }` (Story 4 declares it, Story 5 fills it) and `type SourceCount struct { Source string; Found int; Closed int; Fixed int; Open int }` (Story 4); `Source` is `skeleton`, `premises`, `seams` or `review`; `Dropped` the `**Parallel:**` pairs dropped, `Open` the ids of findings the owner accepted open.
- `func Load(path string) (*State, error)`, `func Save(path string, st *State) error`, `func Run(st *State, fx Effects) error` (Story 4).
- The phases (Story 4), `Common.Phase`'s values: `questions`, `settling`, `drafting <n> of <m>`, `checking`, `reviewing`, `fixing`, `committed`.
- Step names (Story 4): `<id>-s<story>-draft<k>`, `<id>-s<story>-fix<k>`, `<id>-s<story>-risk<k>`, `<id>-s<story>-recheck<k>`, `<id>-skeleton<k>`, `<id>-premise<k>`, `<id>-seams<k>`, each from `Engine.Next` with the prefix before `<k>`, `<story>` through `StoryPrefix`; the manager's from `MgrStep` with the scope "".
- Question keys (Story 4 for the first four, Story 5 for the rest), each round `n` from 1 as `<base>:<n>`: `settle`, `ctx:<step name>:<pass>`, `entry:<story>`, `failed:<step name>`, `check:<pass>:<story or head>`, `form:<story>`, `premise:<pass>:<plan line>`, `spec:<story>:<n>`, `triage`, `leftover`, `open:<finding id>`.
- `func (e *engine) decide(t *flowcore.Track, q flowcore.Question) (flowcore.Verdict, error)` (Story 4, private; Story 5 calls it): asks `q` in rounds, the manager's answer ending it; when a round's answer is the owner's it asks the next round, up to five, and after the fifth returns the owner's answer as `Verdict.Answer` with no `Lines`; `stop` is `flowcore.ErrStopped`.
- Finding ids (Story 5): `K<n>` a skeleton finding (Story 4 numbers these), `P<n>` a premise row, `M<n>` a seams finding, `R<story>.<n>` a review finding, `F<n>` an amendment's `FIX:` line. `type Finding struct { ID string; Source string; Severity string; Stories []string; Entry bool; Line int; Text string; State string }` (Story 4); `State` is `open`, `closed`, `fixed`, `unapplied`, `wave` or `accepted`; `Line` is a draft line of `Stories[0]`, or 0.
- The drafts directory's files the engine writes (Story 4: `profile.md`, `findings/skeleton.md`; Story 5: `findings/premises.md`, `findings/seams.md`, `findings/seams-changed.md`, `findings/seams-rerun.md`, `findings/review-S<id>.md`, `findings/index.md`, `findings/S<id>.md`, `findings/wave-S<id>.md`, `findings/owner-S<id>.md`, `reviewing/S<id>.md`, `rechecking/S<id>.md`).
- `type Effects interface` (Story 4 declares all of it; Story 6 implements it on `draftFX`), embedding `flowcore.Effects`, every path below relative to the drafts directory unless it says otherwise:
  - `Save(st *State) error`
  - `Skeleton() (sk Skeleton, fails string, err error)`: `check-plan --skeleton --json`.
  - `Profile() (path string, err error)`: writes the drafter's profile block to `profile.md` once and is its absolute path.
  - `Read(path string) (text string, err error)`: "" and no error for a file that is not there.
  - `Write(path string, text string) error`: writes the file whole, making its directory.
  - `Copy(dir string, ids []string) error`: copies each `S<id>.md` into `dir`.
  - `Differs(dir string, id string) (bool, error)`: whether `S<id>.md` differs from its copy in `dir`.
  - `KeepPlan(name string) error`: saves the plan file as it stands beside the agent step `name`, keeping a copy already saved.
  - `PlanDiff(name string) (diff string, err error)`: the unified diff of the plan file above its marker line from the copy `KeepPlan` saved for `name` to now, "" when they are equal.
  - `DropPlanEdit(first string, last string) (saved string, err error)`: writes the plan's diff from the copy `KeepPlan` saved for `first` to `<agents dir>/<last>/rejected-plan.diff`, restores that copy, and is the diff's path; a replay that finds the file keeps it.
  - `Join() (jm JoinMap, fails string, err error)`: `loom flow join`.
  - `CheckPlan() (stories []Checked, fails string, warns []string, err error)`: `loom flow check-plan --json`, and the `WARN [lint]` lines of a plain run.
  - `Premises() (flags string, err error)`: `loom flow premises --rev <Base>`, "" when nothing is flagged.
  - `Packet(changed bool) (path string, names int, err error)`: `loom flow packet --seams`, with `--changed` and its count when `changed`.
  - `Select() (sel []Selected, fails string, err error)`: `loom flow plan-review --select`.
  - `Price() (Priced, error)`: `loom flow costs draft <id> --json`.
  - `Stamp(line string) (planLines int, err error)`: writes `line` directly above `## Stories` in the plan file, replacing a `**Design stage:**` line already there, and is the plan's line count after a join.
  - `RosterID() (string, error)`: `loom flow conf roster`'s output.
- `type Skeleton struct { Spec string; Part string; BudgetDraft float64; ContractLines int; Stories []Entry }` and `type Entry struct { ID string; Title string; Tier string; Form string; Files []string; After []string; Markers []string }` (Story 4), the JSON of Story 3's command.
- `type JoinMap struct { Stories []Joined }` and `type Joined struct { ID string; Start int; Lines int; Entry [2]int }` (Story 4), `join.json`'s schema.
- `type Checked struct { ID string; Line int; End int }` (Story 4) and `type Selected struct { ID string; Review bool; Why string }` (Story 4).
- `type Priced struct { USD float64; WithThinking float64; Skeleton float64; Risk float64; Manager float64; Forms []FormCost }` and `type FormCost struct { Form string; Stories int; USD float64 }` (Story 4).
- `func DesignStage(st *State, p Priced, planLines int, roster string, end string) string` (Story 5): the line, `**Design stage:** draft run <id>, <start> to <end> UTC: $<USD> logged, $<WithThinking> with estimated thinking; <n> plan lines, $<per 1,000> per 1,000 lines; skeleton review $<X>; risk review $<X>; manager $<X>; budget $<X>; forms: full <n> stories $<X>, mechanical <n> stories $<X>, brief <n> story $<X>; <roster>.`, each figure with two decimals but the budget's, `budget` left out when the state has none, a form with no stories left out, `story` for one.
- `func StateDoc(st *State) string` (Story 5): the state as markdown, for the `drafts-state` document: a `**Phase:**` line, the start and the base, a table a story (Story, Tier, Form, Effort, Drafter, Settled, Findings, Plan review, Fixer), the open question, and the summary once the draft has ended.
- The commit's subject (Story 5): `docs(flow): draft <plan stem>`.

**The commands (Story 6)**, in `internal/cli`:

- `loom flow draft start PLAN`, `engine ID` (hidden), `show [ID]`, `wait [ID]`, `answer ID --from spec|owner [--key KEY]`, `cancel [ID]`, `resume [ID] [--auto]`, `list` (Story 6), each as its `loom flow run` namesake behaves, with `draft` for `run` in every line it prints: `started <id>, job <N>`, `parked <id>: <kind> (story X)`, `ended <id>: …`, `answered <id>: engine job <N>`, `lost <id>: …`.
- The refusals Story 8's daemon reads (Story 6): `loom flow draft answer: <id>'s open question is <its key>, not <KEY>; nothing was answered` (exit 2); `loom flow draft resume: <id>'s engine is not lost; nothing was resumed` (exit 0); `loom flow draft resume: the daemon already resumed <id> once` (exit 2).
- A draft's id (Story 6): `<plan stem>-draft`, then `<plan stem>-draft-2` and on; its state `<state>/drafts/<id>.json`, its lock `<state>/drafts/drafts.lock`.
- The engine job (Story 6): `[exe, "flow", "draft", "engine", id]`, described `flow draft <id>`, of kind `sched.KindRun`, with `LOOM_FLOW_RUN` set to its own `LOOM_JOB` before it submits anything.
- The manager's agent run in a draft (Story 6) gets its prefix file and `LOOM_FLOW_PLAN=<the plan's absolute path>` as a run's manager does.

**Costs (Story 7):**

- `loom flow costs draft ID [--json]` (Story 7): with `--json`, the object `costs run --json` prints for a run, built from the draft's state and agent records, with these keys added: `"skeleton_review": number`, `"risk_review": number`, `"manager": number`, `"usd_est": number`, `"forms": [{"form": string, "stories": number, "usd": number}]`. A story's rows are those whose step name holds `-s<story>-`; the manager, the skeleton review, the seams recon and the premise checks go to no form.
- Every reader of the Design stage line (Story 7) takes both `/flow:draft session <ids>, …` and `draft run <id>, …`, and reads `manager $<X>` when it is there.

**The board (Stories 8 and 9):**

- `flowview.Summary` gains `Kind string` (Story 8): `flowview.KindRun = "run"` or `flowview.KindDraft = "draft"`, "" for a flow with neither; with `KindDraft` its `Run`, `Engine`, `Status`, `Phase`, `Asks`, `OpenQuestion` and `RunWritten` are the draft's. A plan with a run state is `KindRun`.
- The daemon's commands (Story 8): `flow <Kind> answer`, `flow <Kind> resume` and `flow <Kind> resume --auto` for the summary's `Kind`, and `flow costs <Kind> <id> --json` for its price; `AnswerFlow`'s and `ResumeFlow`'s signatures do not change.
- The `drafts-state` document (Story 8): `flowdraft.StateDoc` of the plan's newest draft state, else `STATE.md`.
- `flowSummaryJSON` gains `kind` (Story 9), `"run"`, `"draft"` or `""`; `flowQuestionKind` gains `settle`, `triage`, `plan-check`, `form` and `open-finding` (Story 9).
- `pushFlowEnded`'s body for a draft that ends done (Story 9): `<plan title>: drafted`.

**For every story:** each test's `Fails without:` line names a change to the code that the test, as written, really catches when run. A guard is pinned on both sides: the case it spares and the case it must still act on. An engine test builds its state through `Load`, `Save` and the production start path, and crashes the engine at every save.

## Stories

- **Story 1** — The shared core: the state, the records and the engine's generic half move to `internal/flowcore`.

  Moves what both engines use out of `internal/flowrun` (spec §10, P1): the types and parsers the contract lists, `Common` as the embedded head of `State`, and the engine's memo, lock, wait, parking, agent dispatch, resume, `outlast`, `settle` and `failed` as `Engine` and `Track`, with the run's own parts (the story a question counts for, the lane's notes and head, the tree check, the judge, which stays in `flowrun` until Story 2) reached through `Hooks`. Adds `Track.Each` with its own tests, since the run engine does not use it. `flowrun` keeps an alias for every exported name that moves, so no file outside `internal/flowrun` and `internal/flowcore` changes but the lint's package list and the architecture table. No behaviour changes: the run engine's tests pass as they are, but for the state literals that now name `Common`. The replay, lock and tree-check rules move to `internal/flowcore/CLAUDE.md`, naming the tests that still enforce them from `internal/flowrun`.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowcore/state.go`, `internal/flowcore/answers.go`, `internal/flowcore/records.go`, `internal/flowcore/parse.go`, `internal/flowcore/engine.go`, `internal/flowcore/engine_test.go`, `internal/flowcore/answers_test.go`, `internal/flowcore/parse_test.go`, `internal/flowcore/records_test.go`, `internal/flowcore/testmain_test.go`, `internal/flowcore/README.md`, `internal/flowcore/CLAUDE.md`, `internal/flowrun/engine.go`, `internal/flowrun/judge.go`, `internal/flowrun/state.go`, `internal/flowrun/answers.go`, `internal/flowrun/records.go`, `internal/flowrun/parse.go`, `internal/flowrun/steps.go`, `internal/flowrun/record.go`, `internal/flowrun/briefs.go`, `internal/flowrun/engine_test.go`, `internal/flowrun/judge_test.go`, `internal/flowrun/answers_test.go`, `internal/flowrun/parse_test.go`, `internal/flowrun/records_test.go`, `internal/flowrun/restory_test.go`, `internal/flowrun/steps_test.go`, `internal/flowrun/record_test.go`, `internal/flowrun/README.md`, `internal/flowrun/CLAUDE.md`, `tools/claudemd/lint.go`, `docs/ARCHITECTURE.md`
  - **Interfaces:** exposes every name under "The shared core"; uses none
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowcore/ ./internal/flowrun/ ./internal/cli/ ./internal/flowview/ ./core/... ./internal/web/ ./tools/claudemd/`
  - **Review:** deep
  - **Form:** mechanical (moves the engine's generic half to a new package behind hooks and renames what crosses the package line; the run engine's replay tests gate it; only `Hooks`, `Track.Each` and their tests are new code)
  - **Reading:** spec §10, P1, P12; `internal/flowrun/README.md`; `internal/flowrun/CLAUDE.md`; `internal/flowrun/engine.go:1-720`, `:1150-1260`; `internal/flowrun/state.go`; `internal/flowrun/answers.go`; `internal/flowrun/records.go`; `internal/flowrun/parse.go`; `internal/flowrun/judge.go:142-175`; `internal/flowrun/testmain_test.go`; `tools/claudemd/lint.go:40-80`; `docs/ARCHITECTURE.md:20-40`

- **Story 2** — The judge moves to the core, behind hooks.

  Moves the manager judge (`judge`, `attempt`, `afterStep`, `commit`, `verdict`, `amendSpec`, `restoreHeads`, `recordOwnerAnswer`, `giveUp`, `dropped`) into `flowcore.Judge` (P2). The run engine builds one whose `Check` is `check-plan` and `Restory`, whose `Land` commits the plan, whose `Drop` is `DropPlanEdit` and whose `Scope` is the story or the final round, and passes its `Ask` and `Replayed` as the hooks, so a run judges exactly as part 1 left it. Three things are new for both engines: a manager step that ends at its turn cap is resumed up to `ManagerContinues` times before it counts as unfinished; a verdict keeps the tagged lines the host names; and `Judge.Open` and `Judge.Before` let a host whose plan file is never clean (the draft) save the file before each step and drop a rejected edit to that copy. The judge's rules move to `internal/flowcore/CLAUDE.md`.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowcore/judge.go`, `internal/flowcore/judge_test.go`, `internal/flowcore/engine.go`, `internal/flowcore/README.md`, `internal/flowcore/CLAUDE.md`, `internal/flowrun/judge.go`, `internal/flowrun/judge_test.go`, `internal/flowrun/engine.go`, `internal/flowrun/engine_test.go`, `internal/flowrun/README.md`, `internal/flowrun/CLAUDE.md`
  - **Interfaces:** exposes every name under "The judge"; uses Story 1's `Engine`, `Track`, `Hooks`, `Effects`, `Common`, `Verdict` and `Question`
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowcore/ ./internal/flowrun/ ./internal/cli/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §3, §4, §5, §6, P2, the answers on §5 and §4; `internal/flowrun/judge.go`; `internal/flowrun/judge_test.go:1-120`; `internal/flowrun/engine.go:420-470`; `internal/flowrun/CLAUDE.md`
  - **Drafts after:** Story 1

- **Story 3** — The agents report by line, a finished run takes a second brief, and the skeleton check prints JSON.

  Makes the draft's agents usable headless (P6, §13). `resumable` accepts a run that reported DONE or DONE_WITH_CONCERNS, so the engine can resume a question-round drafter with the settled contract. `rolePreamble` gains cases for the drafter, the recon and the three plan reviewers, each restating the lines its engine reads. `drafter.md` drops the hand-back and SendMessage wording and gains its `ENTRY:` and `UNAPPLIED:` lines; `recon.md` gains the seams report's lines; `manager.md` and `managerPreamble` say "the plan or skeleton your brief names" and list the settlement lines. `check-plan --skeleton --json` prints the story list the engine reads. Every definition change is recorded in `flow/PROVENANCE.md` with 2026-11-26; no pin changes.

  - **Developer:** intermediate-dev
  - **Files:** `internal/cli/flow_agent.go`, `internal/cli/flow_agent_exec.go`, `internal/cli/flow_agent_test.go`, `internal/cli/flow_run_fx.go`, `flow/plugin/agents/drafter.md`, `flow/plugin/agents/recon.md`, `flow/plugin/agents/manager.md`, `flow/plugin/agents/skeleton-reviewer.md`, `flow/plugin/agents/risk-reviewer.md`, `flow/plugin/agents/premise-check.md`, `flow/lib/check_plan.py`, `flow/lib/check_plan_test.py`, `flow/lib/plan_skeleton.py`, `flow/lib/plan_skeleton_test.py`, `flow/PROVENANCE.md`, `flow/README.md`, `docs/claude/flow-agent-jobs.md`, `USAGE.md`
  - **Interfaces:** exposes `resumable`'s new statuses, the drafter's, the seams recon's and the manager's lines, and `check-plan --skeleton --json`; uses none
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
  - **Review:** light
  - **Form:** brief (definition text, preamble cases, one status check and a JSON printer over what the skeleton lint already parses; the gates cover them)
  - **Reading:** spec §13, P4, P6; `internal/cli/flow_agent.go:320-415`; `internal/cli/flow_agent_exec.go:20-125`, `:440-470`; `internal/cli/flow_run_fx.go:186-220`; `flow/plugin/agents/drafter.md`; `flow/plugin/agents/recon.md`; `flow/plugin/agents/manager.md`; `flow/lib/check_plan.py:680-790`; `flow/lib/plan_skeleton.py`; `flow/CLAUDE.md`

- **Story 4** — The draft engine: its state, the question round, the settlement and the drafting.

  Adds `internal/flowdraft` (§11, §12, P3 to P5, P11): the state over `flowcore.Common`, the five new kinds, the briefs the skill gives its agents, the parsers of a questions file's headings, a skeleton review's findings and the drafter's lines, and `Run` up to the last drafter's report. `Run` reads the skeleton, saves the profile block, forks one drafter per story and the skeleton reviewer (`Track.Each`), replaces once an agent whose file fails its shape check, asks the `settle` question through `decide` (the manager's `SETTLED:`, `CLOSE:` and `SPLIT:` lines checked against the numbered findings; only here may the story list change), then resumes the drafters with the skeleton's diff in waves by `Drafts after:`, a split's second half going to a fresh drafter. After each wave it asks the manager each drafter's gap in story order and resumes it, for at most three passes, and asks a `plan-check` question for each story whose report holds `ENTRY:` lines; an amendment's `FIX:` lines become findings for Story 5. The judge it builds has `Open` set, `KeepPlan` as `Before`, the skeleton check and the story-list rule as `Check`, no `Land`, and `DropPlanEdit` as `Drop`. It ends by calling a private `finish(t *flowcore.Track) error`, which this story leaves returning nil with the phase `checking` and Story 5 replaces.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowdraft/state.go`, `internal/flowdraft/state_test.go`, `internal/flowdraft/steps.go`, `internal/flowdraft/briefs.go`, `internal/flowdraft/briefs_test.go`, `internal/flowdraft/parse.go`, `internal/flowdraft/parse_test.go`, `internal/flowdraft/engine.go`, `internal/flowdraft/engine_test.go`, `internal/flowdraft/fake_test.go`, `internal/flowdraft/testmain_test.go`, `internal/flowdraft/README.md`, `internal/flowdraft/CLAUDE.md`, `internal/flowcore/answers.go`, `internal/flowcore/answers_test.go`, `tools/claudemd/lint.go`, `docs/ARCHITECTURE.md`
  - **Interfaces:** exposes the kinds, `State`, `Story`, `Row`, `Summary`, `SourceCount`, `Finding`, `Load`, `Save`, `Run`, the phases, the step names, the question keys, `decide`, the whole `Effects` interface and its value types; uses Stories 1 and 2's core and Story 3's report lines
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowdraft/ ./internal/flowcore/ ./internal/flowrun/ ./tools/claudemd/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §9, §11, §12, P1 to P5, P11; `flow/plugin/skills/draft/SKILL.md:1-164`, `:361-396`; `flow/plugin/agents/drafter.md`; `flow/plugin/agents/skeleton-reviewer.md`; `flow/plugin/docs/dispatch.md:280-371`; `internal/flowrun/engine.go:249-349`, `:1150-1260`; `internal/flowrun/briefs.go:1-60`; `internal/flowrun/engine_test.go:1-160`

- **Story 5** — The draft engine: the checks, the reviews, the fix round and the commit.

  Replaces Story 4's `finish` with the rest of the draft (§11, P4, P8, P10). The join and check step places each failure and premise flag by `join.json` (a story's draft line, or a `plan-check` or `form` question for the skeleton's), runs one premise check a group, gives each draft one fix job and runs once more. The seams packet and recon, the review copies, the selection and one risk reviewer a marked story run forked; a `SPEC` finding is a `design-finding` question. The fix round numbers the open findings in `findings/index.md`, asks `triage`, writes each story's findings file, forks the fixers, asks `leftover` when any reported `UNAPPLIED:`, re-checks the seams, runs the wave once and the risk re-check, and asks one `open-finding` question for each finding still open, whose typed decision goes to one fresh fixer for each story it names. The commit step prices the draft, stamps the Design stage line, joins and checks, commits the plan and fills the summary. `StateDoc` renders the state for the board.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowdraft/check.go`, `internal/flowdraft/check_test.go`, `internal/flowdraft/review.go`, `internal/flowdraft/review_test.go`, `internal/flowdraft/fix.go`, `internal/flowdraft/fix_test.go`, `internal/flowdraft/commit.go`, `internal/flowdraft/commit_test.go`, `internal/flowdraft/doc.go`, `internal/flowdraft/doc_test.go`, `internal/flowdraft/engine.go`, `internal/flowdraft/engine_test.go`, `internal/flowdraft/fake_test.go`, `internal/flowdraft/briefs.go`, `internal/flowdraft/briefs_test.go`, `internal/flowdraft/parse.go`, `internal/flowdraft/parse_test.go`, `internal/flowdraft/README.md`, `internal/flowdraft/CLAUDE.md`
  - **Interfaces:** exposes the finding ids, the findings files, `DesignStage`, `StateDoc` and the commit's subject; uses Story 4's state, `decide`, `Effects` and step names, Story 2's `Judge.Commit`, and Story 3's seams and drafter lines
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowdraft/ ./internal/flowcore/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §11, §14, P4, P5, P8, P10, P11; `flow/plugin/skills/draft/SKILL.md:165-359`; `flow/plugin/docs/dispatch.md:373-509`; `flow/plugin/agents/risk-reviewer.md`; `flow/plugin/agents/premise-check.md`; `flow/plugin/agents/recon.md`; `internal/flowrun/parse.go:187-279`; `internal/flowrun/engine.go:880-960`
  - **Drafts after:** Story 4

- **Story 6** — `loom flow draft`, its effects, and a skill that only starts the draft.

  Adds the commands and `draftFX` (§12, P3, P9). `start` refuses as `run start` does, and when the skeleton check fails, the plan names no spec, a state has the id, another draft of the plan is live, or the drafts directory holds a draft no engine wrote; it builds the state from the skeleton and queues the engine, which holds `drafts.lock` for its life and marks its jobs with `LOOM_FLOW_RUN`. `answer`, `resume` (with `--auto`), `cancel`, `show`, `wait` and `list` follow their `run` namesakes; `show` prints the rows and, once ended, the summary. `draftFX` implements `flowdraft.Effects` over the agent runs, git and flow's tools, with new `runTools` methods for the join, the skeleton's JSON, the packet, the selection, the drafts directory, the drafter's block, the roster and `costs draft`; the manager's run gets its prefix and its plan as a run's does. Shares with `flow_run.go`, rather than copies, what both commands need (the lock, the queueing, the mode check, the lost-engine test). `/flow:draft` shrinks to its two checks, `loom flow draft start` and the board's name. `internal/cli/CLAUDE.md` is 5 bytes under its budget: the rule on `runs.lock` is reworded to cover both engines within it, and supporting text goes to `docs/claude/flow-agent-jobs.md`.

  - **Developer:** intermediate-dev
  - **Files:** `internal/cli/flow_draft.go`, `internal/cli/flow_draft_test.go`, `internal/cli/flow_draft_fx.go`, `internal/cli/flow_draft_fx_test.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_fx.go`, `internal/cli/flow_run_judge.go`, `internal/cli/flow_conf.go`, `internal/cli/flow_conf_test.go`, `internal/cli/flow.go`, `internal/cli/flow_test.go`, `internal/cli/flow_wait.go`, `internal/cli/README.md`, `internal/cli/CLAUDE.md`, `docs/claude/flow-agent-jobs.md`, `flow/plugin/skills/draft/SKILL.md`, `flow/plugin/docs/dispatch.md`, `flow/README.md`, `USAGE.md`
  - **Interfaces:** exposes the `loom flow draft` commands, their printed lines and refusals, the draft's id, state path and lock, and the engine job; uses Story 4's `State`, `Load`, `Save`, `Run`, `Effects` and value types, Story 5's `StateDoc`, Story 3's `check-plan --skeleton --json` and Story 7's `costs draft --json`
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowdraft/`
  - **Review:** deep
  - **Form:** full (uses `os.Environ()` as the engine job's environment, as `queueEngine` does)
  - **Reading:** spec §12, P3, P4, P9, P12; `internal/cli/CLAUDE.md`; `internal/cli/flow_run.go:27-160`, `:166-320`, `:444-500`, `:642-712`, `:774-1143`, `:1236-1324`; `internal/cli/flow_run_fx.go:29-222`, `:342-395`; `internal/cli/flow_run_judge.go`; `internal/cli/flow_conf.go:200-345`; `internal/cli/flow.go:33-131`; `flow/plugin/skills/draft/SKILL.md:43-97`; `flow/plugin/skills/run/SKILL.md`
  - **Drafts after:** Story 4

- **Story 7** — A draft is priced from its agent records.

  Adds `loom flow costs draft` (§14, P10): a draft's state and agent records priced as a run's are, with each story's rows found by its step names, the per-form split from the stories' forms, and the skeleton review's, the risk review's and the manager's figures. Teaches every reader of the Design stage line its second shape (`draft run <id>, …`) and the `manager $<X>` figure: `agent_costs.py`'s epic and design reports (a draft run excludes no session), `plan_measures.py`, and `internal/flowview`'s logged-cost reader. Documents both shapes in `records.md` and the retro skill.

  - **Developer:** intermediate-dev
  - **Files:** `flow/lib/agent_costs.py`, `flow/lib/agent_costs_test.py`, `flow/lib/plan_measures.py`, `flow/lib/plan_measures_test.py`, `internal/flowview/costs.go`, `internal/flowview/costs_test.go`, `internal/cli/flow.go`, `flow/plugin/docs/records.md`, `flow/plugin/skills/retro/SKILL.md`, `flow/README.md`, `USAGE.md`
  - **Interfaces:** exposes `loom flow costs draft ID [--json]` and its JSON keys, and the readers of both Design stage shapes; uses the draft's state file's keys (`id`, `start`, `end`, `agents`, `stories` with `id` and `form`) and its step names from Story 4, and `DesignStage`'s line from Story 5
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./internal/flowview/'`
  - **Review:** light
  - **Form:** brief (a second entry to pricing that exists, and a second shape for patterns that exist; the Python and Go tests cover them)
  - **Reading:** spec §14, P10; `flow/lib/agent_costs.py:430-530`, `:545-715`, `:755-815`, `:960-1010`; `flow/lib/plan_measures.py:25-70`, `:120-200`; `internal/flowview/costs.go:215-235`; `flow/plugin/docs/records.md:35-80`

- **Story 8** — The daemon sees a draft: its summary, its card, its resume and its price.

  `internal/flowview` reads `<state>/drafts/*.json` with `flowdraft.Load` beside the runs' (P7): a plan with a draft state and no run state gets a summary of kind `draft`, whose run, engine job, status, phase and open question are the draft's, with "n of m drafted" from its rows; an unreadable draft state says why, as a run's does. The `drafts-state` document is `flowdraft.StateDoc` when the plan has a draft state. `core` takes the subcommand of `AnswerFlow`, `ResumeFlow`, the automatic resume and the pricing from the summary's kind, so a draft's question is a card, a lost draft engine is resumed once and then carded, and a draft's cost shows as a run's. `core/CLAUDE.md` is 17 bytes under its budget: its flow rules are reworded to cover both kinds within it.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowview/find.go`, `internal/flowview/find_test.go`, `internal/flowview/stages.go`, `internal/flowview/docs.go`, `internal/flowview/docs_test.go`, `internal/flowview/detail.go`, `internal/flowview/detail_test.go`, `internal/flowview/helpers_test.go`, `internal/flowview/README.md`, `internal/flowview/CLAUDE.md`, `core/flows.go`, `core/flows_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/view.go`, `core/README.md`, `core/CLAUDE.md`
  - **Interfaces:** exposes `Summary.Kind`, `KindRun`, `KindDraft` and the daemon's commands by kind; uses Story 4's `Load` and `State`, Story 5's `StateDoc`, and Story 6's commands, refusals and state path
  - **Verify:** `CGO_ENABLED=0 go test ./core/... ./internal/flowview/ ./internal/web/`
  - **Review:** deep
  - **Form:** brief (a second state file read into the summary that exists and one more word in four argv lists; the names contract fixes the kind's values and which fields a draft fills)
  - **Reading:** spec §7, P7, P9, the answers on §7 and §8; `internal/flowview/CLAUDE.md`; `internal/flowview/find.go:25-160`, `:200-460`; `internal/flowview/stages.go:40-170`; `internal/flowview/docs.go:55-90`; `core/flow_cards.go`; `core/flows.go:225-260`, `:430-490`; `core/view.go:105-145`

- **Story 9** — The phone shows a draft's kind, its questions and its end.

  The web layer passes the summary's kind on, lists the five new question kinds, pushes `<plan title>: drafted` once when a draft ends done (and its status when it ends otherwise), and the flow panel names `loom flow draft resume` in a lost draft's hint and shows a draft's phase line in place of the run's word (P7). No rows are added for a draft. `internal/web/CLAUDE.md` is 85 bytes under its budget.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/flow.go`, `internal/web/flow_test.go`, `internal/web/unions.go`, `internal/web/unions_test.go`, `internal/web/triggers.go`, `internal/web/triggers_test.go`, `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/panels/flow/flow.test.tsx`, `internal/web/dist`
  - **Interfaces:** exposes the `kind` field, the five question kinds and the draft's push; uses Story 8's `Summary.Kind` and Story 4's kinds
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'`
  - **Review:** light
  - **Form:** brief (one field, five union members, one push body and two strings; the web tests and the union check cover them)
  - **Reading:** spec §7, P7; `internal/web/CLAUDE.md`; `internal/web/ui/CLAUDE.md`; `internal/web/flow.go:30-60`, `:105-225`; `internal/web/unions.go:110-125`; `internal/web/triggers.go:25-35`, `:300-350`; `internal/web/ui/src/panels/flow/FlowBody.tsx:15-45`, `:95-110`, `:175-235`, `:380-395`

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
