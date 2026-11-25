# The Flow Pipeline, Part 1: The Manager and the Cards Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: this plan is written for the supervised option. Run `/flow:draft <this plan>` from a fresh session, then `/flow:run <this plan>`.

**Goal:** Make a flow run need no session after its start: the run engine asks a headless `flow:manager` each question it would park on, and what only the owner can answer shows as a card the owner answers from the PWA, the TUI or the CLI.

**Architecture:** `internal/flowrun`'s `ask` gains a judge step: for the kinds the manager is asked first it runs a memoised `flow:manager` agent run whose appended system prompt is the spec at the run's base commit (the cached prefix) and whose brief holds the spec's `## Answers` and the question; the report answers the question or hands it to the owner. The engine, through new `Effects`, appends answers to the spec, commits the spec and a manager-edited plan by pathspec, and parks only for the owner. The daemon publishes a parked run's question as a card in the session's flow summaries, counts it as needing the owner, answers and resumes runs by running `loom flow run answer` and `loom flow run resume` in the session's worktree, and resumes a lost engine once by itself. The PWA's question box and a TUI overlay take the answer. No `rpc.Protocol` bump: every wire change is an addition.

**Tech Stack:** Go (testify), Bubble Tea, Python 3 and bash (`flow/lib`), TypeScript, React 19, Vite, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`

**Part:** 1 of 3

**Budget:** draft $29; run $17 (estimate 2026-11-25)

## File structure

- `flow/plugin/agents/manager.md` (new): the manager's definition. `flow/lib/guarded-agents.txt`, `flow/lib/git_guard.py`, `flow/lib/check-agents.sh`, `flow/embed.go`: the guard's third mode. `internal/cli/flow.go`: the hook passes the mode on.
- `internal/flowrun/judge.go` (new): which kinds the manager is asked, the brief, the report's verdict, the judge step, the spec's amendments. `engine.go`: `ask` calls it; the new `Effects`. `state.go`, `answers.go`, `steps.go`, `record.go`: the new fields, the new kind, the `mgr` step, the record's count.
- `internal/cli/flow_run_fx.go`, `flow_agent_exec.go`, `flow_agent.go`: the new effects, the prefix file and its flag, the manager's environment and preamble. `flow_run.go`: `answer --key`, `resume --auto`, the record copy's commit. `flow/plugin/skills/run/SKILL.md`: the skill starts the run and stops.
- `internal/flowview/find.go`: a summary carries its run's open question. `core/view.go`, `core/flows.go`, `core/flow_cards.go` (new), `core/iface.go`, `core/loop_core.go`, `core/requests.go`, `core/rpc/`: the card, `NeedsYou`, `AnswerFlow`, `ResumeFlow`, the one automatic resume.
- `internal/web/flow.go`, `routes.go`, `unions.go`, `triggers.go`, `fleet.go`: the card's JSON, the two POST routes, the two pushes, the group. `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/commands/flow.ts` (new): the card and its commands.
- `app/state_flow_card.go` (new), `ui/overlay/flowCardOverlay.go` (new), `script/defaults.lua`: the TUI's overlay and its key.

## Names contract

**The guard's third mode (Story 1):**

- `flow.Manager Mode = "manager"` in `flow/embed.go` (Story 1); `Mode.Guards(tool string) bool` answers true for `Bash`, `Write` and `Edit` under it, and `parseGuarded` accepts `<agent> manager`.
- `flow/lib/guarded-agents.txt` gains the line `manager manager` (Story 1).
- `git_guard.py --manager` (Story 1): a Bash call is held to the drafter's read-only git; a Write or Edit is allowed only when its path, symlinks resolved, is the file the environment variable `LOOM_FLOW_PLAN` names, and is refused when the variable is unset or empty.
- The agent `flow:manager` (Story 1), `flow/plugin/agents/manager.md`: `model: fable`, `effort: low`, `maxTurns: 40`, `tools: Bash, Read, Edit, SendMessage`, `experimental.cacheTtl: 1h`.
- The manager's report lines (Story 1 writes them into the definition, Story 2 reads them with `TagLine`): `ANSWER: <the decision>` with an optional `AMEND: <the text that records it>`, or `OWNER: <the question for the owner>` with `READING: <what the spec says>` and `RECOMMEND: <the answer it would give>`; then `STATUS: DONE`. Each value is one physical line.

**The judge (Story 2)**, in `internal/flowrun`:

- `Question` gains three fields (Story 2): `Ask string` (json `ask,omitempty`), `Reading string` (json `reading,omitempty`), `Recommend string` (json `recommend,omitempty`).
- `const FromManager = "manager"` (Story 2); `State.Answer(text string, session string, from string, head string) error` accepts it beside `FromSpec` and `FromOwner`.
- `const KindCommitFailed = "commit-failed"` (Story 2): takes `retry` or `stop`, no text.
- `State.AutoResumed bool` (json `auto_resumed,omitempty`) (Story 2 defines it; Story 3 sets it).
- `func Managed(kind string) bool` (Story 2): true for `needs-context`, `blocked-decision`, `design-finding`, `premise-design`, `unresolved-findings`, `gate-failure`, `agent-failed` and `docs-strayed`.
- `func AnswerForm(kind string) (words []string, text bool)` (Story 2): the words a kind's answer may be, in the order `takes` lists them, and whether it takes free text; an unknown kind gives `nil, true`.
- `type Verdict struct { Answer string; Amend string; Ask string; Reading string; Recommend string }` (Story 2) and `func ParseVerdict(report string) (Verdict, error)` (Story 2): an error when the report has neither an `ANSWER:` nor an `OWNER:` line, or both.
- `func ManagerBrief(st *State, q Question, answers string, earlier string) string` (Story 2): `answers` is the spec's `## Answers` text, `earlier` the failure a second attempt is told of, or "".
- `type Committed struct { Head string; Refused string }` (Story 2): `Refused` holds a hook's output when the commit was refused, and `Head` is then "".
- `Effects` gains (Story 2 declares them, Story 3 implements them on `runFX`):
  - `Manager(name string, brief string) (Report, error)`: starts or follows the `flow:manager` agent run `name` in the session's worktree.
  - `Answers() (string, error)`: the text under the spec's `## Answers` heading, or "" when it has none.
  - `AmendSpec(entry string) error`: appends `entry` under the spec's `## Answers` heading, adding the heading at the file's end when it is missing, and changes nothing when the section already holds `entry`.
  - `Dirty() ([]string, error)`: the repo-relative paths `git status --porcelain` shows changed in the session's worktree.
  - `CheckPlan() (stories []Story, fails string, err error)`: `check-plan`'s stories for the run's plan, and its FAIL lines when it fails.
  - `Commit(path string, subject string) (Committed, error)`: commits `path` alone by pathspec with `subject`, never with `--no-verify`.
- The manager's steps are named `e.next(e.storyPrefix()+"mgr")`, so `<run>-s3-mgr1`; `StepOf` (Story 2) reads them with the kind `mgr`.
- Memo keys (Story 2): `mgr:<question key>:<n>` holds an attempt's `Verdict`, `amend:<question key>` that the spec holds the answer, `head:amend:<question key>` the head after its commit.
- The record's line (Story 2), which `flow/plugin/docs/records.md` documents: `- Questions: %d; answered by the manager: %d; from the spec: %d; by the owner: %d.`

**The engine's commands (Story 3)**, in `internal/cli`:

- `loom flow run answer RUN --from spec|owner [--key KEY]` (Story 3): with `--key`, it refuses with exit 2 and `loom flow run answer: <run>'s open question is <its key>, not <KEY>; nothing was answered` when the run's open question has another key.
- `loom flow run resume [RUN] [--auto]` (Story 3): with `--auto`, it refuses with exit 2 and `loom flow run resume: the daemon already resumed <run> once` when `State.AutoResumed` is set, and sets it otherwise.
- The manager's agent run gets `LOOM_FLOW_PLAN=<the plan's absolute path>` in its environment and `--append-system-prompt-file <agents dir>/<name>/prefix.md` in its argv, on a resume too (Story 3); `prefix.md` is `git show <State.Base>:<State.Spec>`.

**The card (Story 4)**, in `core` and `internal/flowview`:

- `flowview.Summary` gains `Question *flowrun.Question` (Story 4), set where `Asks` is.
- `type FlowCard struct { Run string; Key string; Kind string; Story string; Text string; Ask string; Reading string; Recommend string; Paths []string; Words []string; FreeText bool }` in `core/view.go` (Story 4), and `FlowSummary` gains `Card *FlowCard`.
- `const FlowCardEngineLost = "engine-lost"` (Story 4): the kind of the card for a run whose engine is lost after its automatic resume; its `Key` is `engine:<engine job id>`, its `Words` are `resume`, its `FreeText` false.
- `func (v InstanceView) NeedsYou() bool` (Story 4 changes it): also true when any of `v.Flows` has a `Card`.
- `Core` gains (Story 4): `AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID)` and `ResumeFlow(id InstanceID, run string, req ReqID)`; a refusal's text is the command's first stderr line.

**The PWA (Story 5)**, in `internal/web`:

- `flowQuestionJSON` gains (Story 5): `paths` (`[]string`), `ask`, `reading`, `recommend` (strings), `words` (`[]string`), `free` (bool); a flow's `question` is built from its summary's `Card`, so `flowQuestionKind` gains `commit-failed` and `engine-lost`.
- `POST /api/v1/sessions/{id}/flow/answer` (Story 5): log name `flow-answer`, client name `flowAnswer`, body `{ run: string, key: string, answer: string }`.
- `POST /api/v1/sessions/{id}/flow/resume` (Story 5): log name `flow-resume`, client name `flowResume`, body `{ run: string }`.
- Push kinds (Story 5): `pushAsks = "asks"`, once per session, run and card key, body `flow asks: <the card's Ask, else its Text, cut to attention.MaxGist>`; `pushFlowEnded = "flow_ended"`, once per run that goes from running or parked to ended, body `<plan title>: <status>`.
- `groupOf` (Story 5): a session whose view has a card is listed under `groupNeedsYou` with the label `Flow asks`, whatever its status.
- Commands (Story 5), in `internal/web/ui/src/commands/flow.ts`: `flow.answer` and `flow.resume`.

**The TUI (Story 6):**

- The action `cs.actions.answer_flow_card()` (Story 6), bound to `A` in `script/defaults.lua` with the help text `answer flow`; on a session with no card it shows the notice `no flow question on this session`.

**For every story:** each test's `Fails without:` line names a change to the code that the test, as written, really catches when run. A guard is pinned on both sides: the case it spares and the case it must still act on.

## Stories

- **Story 1** — The manager agent and the guard's third mode.

  Adds `flow:manager` and the guard mode that holds it to the plan file: the mode in `flow/embed.go`, the list line, `git_guard.py --manager`, the hook passing the mode, the agent lint accepting it, and the definition, whose body tells the manager what it is for (answer from the spec in the system prompt and the answers in the brief; `OWNER:` whenever the spec does not settle it, and always in place of `stop`; edit only the plan; never commit). Records the new agent in `flow/PROVENANCE.md` under `## manager` (Fable at low, `cacheTtl: 1h`, `maxTurns: 40`, the owner's instruction of 2026-11-25 in the spec's Decisions) and in the dispatch guide and the package's docs, which count the agents.

  - **Developer:** intermediate-dev
  - **Files:** `flow/embed.go`, `flow/embed_test.go`, `flow/lib/guarded-agents.txt`, `flow/lib/git_guard.py`, `flow/lib/git_guard_test.py`, `flow/lib/check-agents.sh`, `flow/lib/check_agents_test.py`, `flow/plugin/agents/manager.md`, `flow/PROVENANCE.md`, `flow/plugin/docs/dispatch.md`, `flow/README.md`, `flow/CLAUDE.md`, `internal/cli/flow.go`, `internal/cli/flow_test.go`
  - **Interfaces:** exposes `flow.Manager`, `git_guard.py --manager`, `LOOM_FLOW_PLAN` as the guard reads it, the agent `flow:manager` and its report lines; uses none
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/'`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec Decisions, §4, §5, §6; `flow/embed.go:118-185`; `flow/lib/git_guard.py`; `flow/lib/check-agents.sh`; `flow/lib/guarded-agents.txt`; `internal/cli/flow.go:130-200`; `flow/plugin/agents/drafter.md`; `flow/plugin/agents/premise-check.md`; `flow/PROVENANCE.md`; `flow/plugin/docs/dispatch.md:1062-1085`

- **Story 2** — The judge step in the run engine.

  `track.ask` asks the manager before it parks. For a kind `Managed` names, with no memoised answer, it reads the spec's answers, runs the manager, and reads the verdict: an `ANSWER:` (other than `stop`) is recorded in the spec when it has an `AMEND:`, and becomes the question's answer from `FromManager`; an `OWNER:`, an `ANSWER: stop`, a failed manager run and an unreadable report park the question with `Ask`, `Reading` and `Recommend` filled from what there is. After a manager step the engine reads `Dirty`: nothing changed goes on; only the plan changed runs `CheckPlan`, `Restory` and `Commit`, and a failing check or a changed story list sends the manager the failure once (`earlier`), then parks; anything else changed asks `tree-moved` naming the paths, and touches none. An owner's answer to a managed kind is appended to the spec and committed on the pass that reads it. Every spec or plan commit the engine makes becomes its head, memoised, so a replay's tree check passes; a refused commit asks `commit-failed`. `usage-limit` is answered `wait` without parking; `lane`, `tree-moved` and `commit-failed` park at once. A lane track's question is judged as the main track's is. The record counts answers by source.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowrun/judge.go`, `internal/flowrun/judge_test.go`, `internal/flowrun/engine.go`, `internal/flowrun/engine_test.go`, `internal/flowrun/state.go`, `internal/flowrun/answers.go`, `internal/flowrun/answers_test.go`, `internal/flowrun/steps.go`, `internal/flowrun/steps_test.go`, `internal/flowrun/record.go`, `internal/flowrun/record_test.go`, `internal/flowrun/README.md`, `internal/flowrun/CLAUDE.md`, `flow/plugin/docs/records.md`
  - **Interfaces:** exposes the `Question` fields, `FromManager`, `KindCommitFailed`, `State.AutoResumed`, `Managed`, `AnswerForm`, `Verdict`, `ParseVerdict`, `ManagerBrief`, `Committed`, the six new `Effects` methods, the `mgr` step kind and the record's line; uses the manager's report lines from Story 1
  - **Verify:** `CGO_ENABLED=0 go test ./internal/flowrun/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §3, §4, §5, §6, §8; `internal/flowrun/README.md`; `internal/flowrun/CLAUDE.md`; `internal/flowrun/engine.go:62-120`, `:226-262`, `:330-475`, `:477-640`; `internal/flowrun/state.go:36-80`, `:132-281`; `internal/flowrun/answers.go`; `internal/flowrun/steps.go`; `internal/flowrun/briefs.go:1-60`; `internal/flowrun/record.go:95-125`; `internal/flowrun/parse.go`

- **Story 3** — The engine's effects and commands, and a skill that only starts the run.

  Implements Story 2's effects on `runFX`: the manager's agent run, started with its prefix file, its `LOOM_FLOW_PLAN` and a `manager` case in `rolePreamble` that names the report lines; the spec's answers, read and appended; `Dirty`, `CheckPlan` and `Commit` over the tools and git the fx already holds. The agent run's record keeps the prefix file's path, so a retry after a usage limit or an API error passes it again. Adds `answer --key` and `resume --auto`, has the `engine` command commit the record's copy by pathspec when the profile names a directory, and rewrites `/flow:run` to start the run, name the board and end, with the dispatch guide's run-engine section saying who answers now.

  - **Developer:** intermediate-dev
  - **Files:** `internal/cli/flow_run_fx.go`, `internal/cli/flow_run_judge_test.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_agent_exec.go`, `internal/cli/flow_agent_exec_test.go`, `internal/cli/flow_agent.go`, `internal/cli/flow_agent_test.go`, `internal/cli/README.md`, `internal/cli/CLAUDE.md`, `flow/plugin/skills/run/SKILL.md`, `flow/plugin/docs/dispatch.md`, `USAGE.md`
  - **Interfaces:** exposes `answer --key`, `resume --auto` and their refusal texts; uses Story 2's `Effects` methods, `Committed`, `State.AutoResumed` and Story 1's `LOOM_FLOW_PLAN` and `flow:manager`
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §3, §5, §7, §8; `internal/cli/CLAUDE.md`; `internal/cli/flow_agent_exec.go:20-110`, `:160-205`, `:386-412`; `internal/cli/flow_agent.go:105-165`, `:353-400`; `internal/cli/flow_run_fx.go:80-210`, `:530-550`; `internal/cli/flow_run.go:130-165`, `:435-583`, `:749-971`; `flow/plugin/skills/run/SKILL.md`; `flow/plugin/docs/dispatch.md:931-977`
  - **Drafts after:** Story 2

- **Story 4** — The card in the daemon: published, counted, answered, and a lost engine resumed once.

  A summary carries its parked run's question, and `flowSummaries` turns it into a `FlowCard` with the kind's words and text flag from `flowrun.AnswerForm`. `NeedsYou` counts a card, and every caller of `NeedsYou` is checked for what a card should and should not do there. `AnswerFlow` and `ResumeFlow` run this binary's `flow run answer <run> --from owner --key <key>` (the answer on stdin) and `flow run resume <run>` in the session's worktree, on a background job with a timeout, as `loomFlowCosts` runs `flow costs`, and ask for a fresh flow look when they return. When a look finds a run's engine lost and its state not `AutoResumed`, the daemon runs `flow run resume <run> --auto` once for that engine job; a run lost with `AutoResumed` set gets the `engine-lost` card, its text the engine job's failure or cancel reason and its last log line, its path the job's log.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowview/find.go`, `internal/flowview/find_test.go`, `internal/flowview/README.md`, `core/view.go`, `core/view_test.go`, `core/flows.go`, `core/flows_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/iface.go`, `core/loop_core.go`, `core/requests.go`, `core/requests_test.go`, `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `core/README.md`, `core/CLAUDE.md`, `docs/ARCHITECTURE.md`
  - **Interfaces:** exposes `flowview.Summary.Question`, `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, the changed `NeedsYou`, `Core.AnswerFlow` and `Core.ResumeFlow`; uses Story 2's `Question` fields, `AnswerForm` and `State.AutoResumed`, and Story 3's `answer --key` and `resume --auto` with their refusal texts
  - **Verify:** `CGO_ENABLED=0 go test ./core/... ./internal/flowview/`
  - **Review:** deep
  - **Form:** full (it builds a subprocess's environment from `os.Environ()`, as `loomFlowCosts` does)
  - **Reading:** spec §7, §8; `docs/claude/adding-a-core-method.md`; `core/CLAUDE.md`; `internal/flowview/CLAUDE.md`; `internal/flowview/find.go:30-46`, `:111-145`; `core/flows.go:25-60`, `:130-245`, `:278-300`, `:496-530`; `core/view.go:60-120`, `:183-189`; `core/iface.go:90-110`; `core/requests.go:175-300`; `core/rpc/rpc.go:15-33`
  - **Drafts after:** Story 3

- **Story 5** — The card in the PWA: the answer form, the two routes, the pushes and the group.

  The flow JSON's `question` is built from the summary's card, with its paths, the manager's wording and the answer's form. Two typed POST routes call `AnswerFlow` and `ResumeFlow` through `call.act`, a refusal answering 409 with the command's text. In the new app the board's question box becomes the card: the ask (or the text), the reading and the recommendation when there are any, the paths, a button per word and, when the kind takes text, a text field whose send carries it; an `engine-lost` card shows its one `resume` button. The commands `flow.answer` and `flow.resume` follow `commands/asks.ts`. The push watch sends `asks` once per card and `flow_ended` once per run that ends, each with a first projection that pushes nothing, as `observeEscalations` has; both service workers title them. `groupOf` lists a session with a card under needs-you. The classic app keeps its question box. The bundle and the generated contract are rebuilt and committed with the change.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/flow.go`, `internal/web/flow_test.go`, `internal/web/routes.go`, `internal/web/routes_test.go`, `internal/web/unions.go`, `internal/web/triggers.go`, `internal/web/triggers_test.go`, `internal/web/fleet.go`, `internal/web/fleet_test.go`, `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/panels/flow/flow.test.tsx`, `internal/web/ui/src/commands/flow.ts`, `internal/web/ui/src/commands/flow.test.ts`, `internal/web/ui/src/commands/index.ts`, `internal/web/ui/public/sw.js`, `internal/web/static/sw.js`, `internal/web/dist/`, `internal/web/README.md`, `USAGE.md`
  - **Interfaces:** exposes the two routes, the question's new JSON fields, the two push kinds and the two commands; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'`
  - **Review:** deep
  - **Form:** brief
  - **Reading:** spec §7, §8; `internal/web/CLAUDE.md`; `internal/web/ui/CLAUDE.md`; `internal/web/flow.go:25-210`; `internal/web/routes.go:23-180`, `:273-361`; `internal/web/asks.go:253-294`; `internal/web/triggers.go`; `internal/web/fleet.go:222-262`; `internal/web/unions.go`; `internal/web/ui/src/panels/flow/FlowBody.tsx`; `internal/web/ui/src/commands/asks.ts`; `internal/web/ui/src/api/reads.ts:493-550`; `internal/web/ui/public/sw.js`
  - **Drafts after:** Story 4

- **Story 6** — The TUI's answer overlay.

  A session with a card already shows as needing the owner through `NeedsYou`. This story adds the way to answer there: `answer_flow_card`, on the selected session's first card, opens an overlay that shows the card (the ask or the text, the reading, the recommendation, the paths) and takes a word by its listed key or, when the kind takes text, a typed answer; it sends `AnswerFlow`, or `ResumeFlow` for an `engine-lost` card, with a request id, and a refusal shows as a notice with the daemon's text and leaves the overlay open. The card is copied into the overlay when it opens, so the overlay holds no model object, and the answer names the run and the key it was opened on. It follows the modal-state checklist, with its key in `script/defaults.lua` and `USAGE.md`.

  - **Developer:** intermediate-dev
  - **Files:** `app/state_flow_card.go`, `app/state_flow_card_test.go`, `app/app.go`, `app/requests.go`, `app/overlay_host.go`, `script/api_actions.go`, `script/api_actions_test.go`, `ui/overlay/flowCardOverlay.go`, `ui/overlay/flowCardOverlay_test.go`, `script/defaults.lua`, `script/README.md`, `docs/specs/scripting.md`, `app/README.md`, `USAGE.md`
  - **Interfaces:** exposes the action `answer_flow_card` and its key; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
  - **Verify:** `CGO_ENABLED=0 go test ./app/ ./ui/... ./script/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §7; `docs/claude/adding-a-modal-state.md`; `app/CLAUDE.md`; `ui/CLAUDE.md`; `script/CLAUDE.md`; `app/app.go:54-150`; `app/requests.go`; `app/state_prompt.go`; `app/state_confirm.go`; `app/work_caps.go`; `ui/overlay/textInput.go`; `ui/overlay/workCapsOverlay.go`; `ui/overlay/iface.go`; `script/defaults.lua`
  - **Drafts after:** Story 4

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
