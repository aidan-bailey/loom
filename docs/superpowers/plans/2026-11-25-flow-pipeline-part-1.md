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
- `const KindCommitFailed = "commit-failed"` (Story 2): takes `retry` or `stop`, no text. Its question key is `commit:<spec|plan>:<the judged question's key>:<n>`, `n` the attempt from 1, so a memoised `retry` never answers the next refusal.
- `State.AutoResumed bool` (json `auto_resumed,omitempty`) (Story 2 defines it; Story 3's `resume --auto` sets it): the automatic resume is once per loss, so the engine (Story 2) clears it on its first save after a step it dispatched ends.
- `func Managed(kind string) bool` (Story 2): true for `needs-context`, `blocked-decision`, `design-finding`, `premise-design`, `unresolved-findings`, `gate-failure`, `agent-failed` and `docs-strayed`. A managed kind is asked of the manager only on the main track of a run that has a spec: on a lane track (`e.lane != nil`), or when `State.Spec` is "", it parks for the owner at once with no manager call and an empty `Ask`.
- `usage-limit` (Story 2): answered `wait` without parking only when the reset time is known and that reset was not hit before; an unknown reset and a repeated one (`again`) park for the owner at once. `lane`, `tree-moved` and `commit-failed` park at once.
- `func AnswerForm(kind string) (words []string, text bool)` (Story 2): the words a kind's answer may be, in the order `takes` lists them, and whether it takes free text; an unknown kind gives `nil, true`.
- `type Verdict struct { Answer string; Amend string; Ask string; Reading string; Recommend string }` (Story 2) and `func ParseVerdict(report string) (Verdict, error)` (Story 2): an error when the report has neither an `ANSWER:` nor an `OWNER:` line, or both.
- `func ManagerBrief(st *State, q Question, answers string, earlier string) string` (Story 2): `answers` is the spec's `## Answers` text, `earlier` the failure a second attempt is told of, or "".
- `type Committed struct { Head string; Refused string }` (Story 2): `Refused` holds the tail of a hook's output, capped, when the commit was refused, and `Head` is then "".
- `Effects` gains (Story 2 declares them, with temporary stubs on `runFX`; Story 3 implements them there, and quotes the stubs' header comment and seven method bodies as Story 2 writes them, a named text no fix changes):
  - `Manager(name string, brief string) (Report, error)`: starts or follows the `flow:manager` agent run `name` in the session's worktree. The judge appends `name` to `State.Agents` and saves before it calls `Manager`, so a cancel, the record and the board see the run; it makes no tree check and never goes through `agent()`.
  - `Answers() (string, error)`: the text under the spec's `## Answers` heading, or "" when it has none.
  - `AmendSpec(entry string) error`: appends `entry` on a line of its own under the spec's `## Answers` heading, adding the heading at the file's end when it is missing, and changes nothing when the section already holds `entry` as a whole line. The engine's `entry` is one physical line with no trailing newline: `- <question key> (<kind>[, Story <id>]): <the question's text on one line> -- <manager|owner>: <the answer on one line>`.
  - `Dirty() ([]string, error)`: the repo-relative paths `git status --porcelain=v1 -z --untracked-files=all` lists in the session's worktree, both paths of a rename or a copy.
  - `DropPlanEdit(name string) (saved string, err error)`: writes the plan's uncommitted diff against HEAD to `<agents dir>/<name>/rejected-plan.diff`, `name` the manager step's, restores the plan file to HEAD, and returns the diff's path. When the plan has no uncommitted change and that file exists (a replay after a crash), it keeps the file as it is and returns its path.
  - `CheckPlan() (stories []Story, fails string, err error)`: `check-plan`'s stories for the run's plan, and its FAIL lines when it fails.
  - `Commit(path string, subject string) (Committed, error)`: commits the repo-relative `path` (`State.Plan` or `State.Spec`) alone by pathspec with `subject`, never with `--no-verify`. When `path` has nothing to commit it returns `Committed{Head: <the current HEAD>}` and no error, so a replayed commit is idempotent. The engine's subjects are `docs(flow): record the answer to <question key> in the spec` and `docs(flow): edit the plan for <question key>`.
- The manager's steps (Story 2) are named by a private `mgrStep(key string, n int) string`, a pure function of the question's key and the attempt, never through `e.next` (which counts per pass, and a replay skips memoised questions): `<run>-` then `storyPrefix(e.cur)+"-"` in a story, `final-` in the final phase and nothing before any story, then `mgr-<h>-<n>`, `h` the first 8 hex digits of the key's SHA-256 and `n` the attempt from 1; so `<run>-s3-mgr-1a2b3c4d-1`, `<run>-final-mgr-1a2b3c4d-1`, `<run>-mgr-1a2b3c4d-1`. `const KindMgr = "mgr"` (Story 2), and `StepOf` reads all three shapes with that kind.
- Memo keys (Story 2): `mgr:<question key>:<n>` holds an attempt's `Verdict`, `mgrdirty:<question key>:<n>` the `Dirty` paths read before that attempt's step, `after:<question key>:<n>` the reading after it (the head after the plan's commit, or "" when the plan was not edited), `amend:<question key>` that the spec holds the answer, `head:amend:<question key>` the head after its commit.
- After a manager step (Story 2): the paths the step changed are those `Dirty` lists after it and `mgrdirty:` does not. With no `after:` memo the engine runs `CheckPlan` and `Restory` whether or not the plan is among them (a crash between the plan's commit and the save leaves it clean), and commits the plan only when it is. A changed path other than the plan asks `tree-moved`.
- A question gets at most two manager attempts (Story 2): a failing `CheckPlan`, a changed story list, and an `ANSWER:` that the existing `CheckAnswer` refuses for the kind each send the manager the failure once (`earlier`); the second failure parks, after `DropPlanEdit` when the plan was edited, with the failure in `Reading` and the saved diff's path in the question's paths.
- `agentRecorded(agents string, name string) bool` (Story 2), private to `internal/cli` in `flow_run.go`: whether an agent step has a record. The judge names the manager's step in `State.Agents` before it starts, and a manager that never starts leaves no record, so `loom flow run cancel` skips a last step with none and `loom flow run show` names the last recorded step (both Story 2). Story 3 uses the helper and does not define it.
- The record's line (Story 2), which `flow/plugin/docs/records.md` documents: `- Questions: %d; answered by the manager: %d; from the spec: %d; by the owner: %d.`

**The engine's commands (Story 3)**, in `internal/cli`:

- `loom flow run answer RUN --from spec|owner [--key KEY]` (Story 3): with `--key`, it refuses with exit 2 and `loom flow run answer: <run>'s open question is <its key>, not <KEY>; nothing was answered` when the run's open question has another key.
- `loom flow run resume [RUN] [--auto]` (Story 3): with `--auto` it decides under the run's lock. When the run is not running, or its engine job is queued or running, it exits 0, prints `loom flow run resume: <run>'s engine is not lost; nothing was resumed` and sets nothing. When `State.AutoResumed` is set it refuses with exit 2 and `loom flow run resume: the daemon already resumed <run> once`. Otherwise it queues the engine and sets `State.AutoResumed` in the same save.
- `flowrun.AgentRecord` gains `Prefix string` (json `prefix,omitempty`) and `Plan string` (json `plan,omitempty`) (Story 3), in `internal/flowrun/records.go`: the prefix file's path and the `LOOM_FLOW_PLAN` value, which a retry and a resume read back.
- `loom flow run cancel` (Story 3 changes it): commits the record's copy by pathspec as the `engine` command does, through one shared write-and-commit.
- `State.Plan` and `State.Spec` are repo-relative, clean paths: `loom flow run start` (Story 3 changes it) normalises what was typed (a `./` prefix, an absolute path, a path given from a subdirectory), and Story 2 compares them with `Dirty`'s paths as they are.
- The manager's agent run gets `LOOM_FLOW_PLAN=<the plan's absolute path>` in its environment and `--append-system-prompt-file <agents dir>/<name>/prefix.md` in its argv, on a resume too (Story 3); `prefix.md` is `git show <State.Base>:<State.Spec>`.

**The card (Story 4)**, in `core` and `internal/flowview`:

- `flowview.Summary` gains `OpenQuestion *flowrun.Question` (Story 4), set where `Asks` is (`FlowDetail` embeds `Summary` and has a `Question` of its own).
- `type FlowCard struct { Run string; Key string; Kind string; Story string; Text string; Ask string; Reading string; Recommend string; Paths []string; Words []string; FreeText bool }` in `core/view.go` (Story 4), and `FlowSummary` gains `Card *FlowCard`.
- `FlowCard`'s values (Story 4): `Key` is the question's key; `Story`, `Text`, `Ask`, `Reading`, `Recommend` and `Paths` are the question's; `Words` and `FreeText` are those `flowrun.AnswerForm` gives the kind. `Paths` and `Words` may be nil. `cloneViews` copies a flow's `Card` deeply.
- `const FlowCardEngineLost = "engine-lost"` (Story 4): the kind of the card for a run whose engine is lost and whose automatic resume failed or was refused; its `Key` is `engine:<engine job id>`, its `Story` "", its `Paths` the engine job's log, its `Words` are `resume`, its `FreeText` false.
- The automatic resume (Story 4): when a look finds a run running with its engine job ended or gone, the daemon runs `flow run resume <run> --auto` once per engine job id, and only for a run whose state file was last written within 24 hours; an older one gets the `engine-lost` card with no command run. A session the daemon can't act for yet (its launch not adopted since a restart) is left for the next look, unmarked and with no card; one it can never act for gets the card with the reason. Exit 0 (queued, or not lost) shows nothing and asks for a fresh look; any other exit gives that engine job the `engine-lost` card, its text the command's first stderr line, the job's failure or cancel reason and its last log line. The card goes when a look shows the run with another engine job or no longer running.
- The daemon's commands (Story 4): `AnswerFlow`, `ResumeFlow` and the automatic resume build their subprocess's environment from `os.Environ()` plus the session's launch (its flow env with `LOOM_FLOW_ROOT`, its `LOOM_LAUNCH`) and its account's env, with no fallback account.
- `func (v InstanceView) HasFlowCard() bool` (Story 4): true when any of `v.Flows` has a `Card`. `func (v InstanceView) NeedsYou() bool` (Story 4 changes it): also true when `HasFlowCard` is, except on a `Deleting` row.
- `Core` gains (Story 4): `AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID)` and `ResumeFlow(id InstanceID, run string, req ReqID)`; the Reply comes when the command ends, `Err` nil on success and, on a command failure, a plain error whose text is the command's first stderr line. Before any command they refuse with `core.ErrRefused` and `answer a flow of <title>: <why>` or `resume a flow of <title>: <why>` when the session is a workspace terminal or not one a look can read, has no launch id, no flow env or no flow root, its account is not registered, or `run` is not a run in its summaries (`ResumeFlow`: not a lost one). The key goes as the one word `--key=<key>`.

**The PWA (Story 5)**, in `internal/web`:

- `flowQuestionJSON` gains (Story 5): `paths` (`[]string`), `ask`, `reading`, `recommend` (strings), `words` (`[]string`), `free` (bool); a flow's `question` is built from its summary's `Card`, so `flowQuestionKind` gains `commit-failed` and `engine-lost`.
- `POST /api/v1/sessions/{id}/flow/answer` (Story 5): log name `flow-answer`, client name `flowAnswer`, body `{ run: string, key: string, answer: string }`.
- `POST /api/v1/sessions/{id}/flow/resume` (Story 5): log name `flow-resume`, client name `flowResume`, body `{ run: string }`.
- Both routes (Story 5) check only that their body's fields are non-empty and within `maxBody`; whether `run` is one of the session's is `Core`'s to refuse. A Reply with an `Err` answers 409 with the error's text. `paths` and `words` are sent as `[]`, never `null`.
- Push kinds (Story 5): `pushAsks = "asks"`, once per session, run and card key, body `flow asks: <the card's Ask, else its Text, cut to attention.MaxGist>`; `pushFlowEnded = "flow_ended"`, once per run that goes from running or parked to ended, body `<plan title>: <status>`. The watch's first projection records every card and every running or parked run it sees and pushes nothing; `asks` is pushed for a (session, run, card key) not seen before, and `flow_ended` only for a run an earlier projection saw running or parked. `pushAllows` lists `pushAsks` with the `n.Waiting` kinds and `pushFlowEnded` with the `n.Finished` kinds.
- `groupOf` (Story 5): a session whose view has a card is listed under `groupNeedsYou` with the label `Flow asks`, whatever its status but `Deleting`: a `Deleting` row keeps the group its status gives it, as `NeedsYou` leaves it out.
- Commands (Story 5), in `internal/web/ui/src/commands/flow.ts`: `flow.answer` and `flow.resume`.

**The TUI (Story 6):**

- The action `cs.actions.answer_flow_card()` (Story 6), bound to `A` in `script/defaults.lua` with the help text `answer flow`; on a session with no card it shows the notice `no flow question on this session`.

**For every story:** each test's `Fails without:` line names a change to the code that the test, as written, really catches when run. A guard is pinned on both sides: the case it spares and the case it must still act on.

**Design stage:** /flow:draft session 8b7f5de6-43ff-451f-8ca2-5edd733028e9, 2026-11-25T13:16:04Z to 2026-11-25T15:28:07Z UTC: $67.15 logged, $67.55 with estimated thinking; 11454 plan lines, $5.86 per 1,000 lines; skeleton review $3.25; risk review $14.47; budget $29; forms: full 5 stories $44.51, brief 1 story $4.93; loom flow roster 0e25f6995f89.

## Stories

- **Story 1** — The manager agent and the guard's third mode.

  Adds `flow:manager` and the guard mode that holds it to the plan file: the mode in `flow/embed.go`, the list line, `git_guard.py --manager`, the hook passing the mode, the agent lint accepting it, and the definition, whose body tells the manager what it is for (answer from the spec in the system prompt and the answers in the brief; `OWNER:` whenever the spec does not settle it, and always in place of `stop`; edit only the plan; never commit). Records the new agent in `flow/PROVENANCE.md` under `## manager` (Fable at low, `cacheTtl: 1h`, `maxTurns: 40`, the owner's instruction of 2026-11-25 in the spec's Decisions) and in the dispatch guide and the package's docs, which count the agents.

  - **Developer:** intermediate-dev
  - **Files:** `flow/embed.go`, `flow/embed_test.go`, `flow/lib/guarded-agents.txt`, `flow/lib/git_guard.py`, `flow/lib/git_guard_test.py`, `flow/lib/check-agents.sh`, `flow/lib/check_agents_test.py`, `flow/plugin/agents/manager.md`, `flow/PROVENANCE.md`, `flow/plugin/docs/dispatch.md`, `flow/README.md`, `flow/CLAUDE.md`, `internal/cli/flow.go`, `internal/cli/flow_test.go`, `USAGE.md`
  - **Interfaces:** exposes `flow.Manager`, `git_guard.py --manager`, `LOOM_FLOW_PLAN` as the guard reads it, the agent `flow:manager` and its report lines; uses none
  - **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec Decisions, §4, §5, §6; `flow/embed.go:118-183`; `flow/lib/git_guard.py`; `flow/lib/check-agents.sh`; `flow/lib/guarded-agents.txt`; `internal/cli/flow.go:130-200`; `flow/plugin/agents/drafter.md`; `flow/plugin/agents/premise-check.md`; `flow/PROVENANCE.md`; `flow/plugin/docs/dispatch.md:1062-1085`

- **Story 2** — The judge step in the run engine.

  `track.ask` asks the manager before it parks. For a kind `Managed` names, with no memoised answer, it reads the spec's answers, runs the manager, and reads the verdict: an `ANSWER:` (other than `stop`) is recorded in the spec when it has an `AMEND:`, and becomes the question's answer from `FromManager`; an `OWNER:`, an `ANSWER: stop`, a failed manager run and an unreadable report park the question with `Ask`, `Reading` and `Recommend` filled from what there is. The engine reads `Dirty` before a manager step and after it, and judges only the paths the step added: it runs `CheckPlan` and `Restory`, and `Commit` when the plan changed; a failing check, a changed story list or an answer the kind refuses sends the manager the failure once (`earlier`), then parks, the rejected plan edit saved and restored by `DropPlanEdit`; anything else changed asks `tree-moved` naming the paths, and touches none. An owner's answer to a managed kind is appended to the spec and committed on the pass that reads it. Every spec or plan commit the engine makes becomes its head, memoised, so a replay's tree check passes; a refused commit asks `commit-failed`. `usage-limit` is answered `wait` without parking when its reset is known and new, and parks otherwise; `lane`, `tree-moved` and `commit-failed` park at once. A lane track's question, and every question of a run with no spec, parks for the owner with no manager call. The record counts answers by source. Until Story 3 implements them, `runFX` gets a temporary stub of each new `Effects` method, marked for Story 3 to replace, so `internal/cli` builds.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowrun/judge.go`, `internal/flowrun/judge_test.go`, `internal/flowrun/engine.go`, `internal/flowrun/engine_test.go`, `internal/flowrun/state.go`, `internal/flowrun/answers.go`, `internal/flowrun/answers_test.go`, `internal/flowrun/steps.go`, `internal/flowrun/steps_test.go`, `internal/flowrun/record.go`, `internal/flowrun/record_test.go`, `internal/flowrun/testdata/record.golden`, `internal/flowrun/README.md`, `internal/flowrun/CLAUDE.md`, `flow/plugin/docs/records.md`, `internal/cli/flow_run_fx.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_rejoin_test.go`
  - **Interfaces:** exposes the `Question` fields, `FromManager`, `KindCommitFailed`, `State.AutoResumed`, `Managed`, `AnswerForm`, `Verdict`, `ParseVerdict`, `ManagerBrief`, `Committed`, the seven new `Effects` methods, `KindMgr` and the manager's step names and the record's line; uses the manager's report lines from Story 1
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowrun/ ./internal/cli/ ./internal/flowview/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §3, §4, §5, §6, §8; `internal/flowrun/README.md`; `internal/flowrun/CLAUDE.md`; `internal/flowrun/engine.go:62-120`, `:226-262`, `:330-475`, `:477-640`; `internal/flowrun/state.go:36-80`, `:132-281`; `internal/flowrun/answers.go`; `internal/flowrun/steps.go`; `internal/flowrun/briefs.go:1-60`; `internal/flowrun/record.go:95-125`; `internal/flowrun/parse.go`

- **Story 3** — The engine's effects and commands, and a skill that only starts the run.

  Implements Story 2's effects on `runFX`, replacing its temporary stubs: the manager's agent run, started with its prefix file, its `LOOM_FLOW_PLAN` and a `manager` case in `rolePreamble` that names the report lines; the spec's answers, read and appended; `Dirty`, `CheckPlan`, `Commit` and `DropPlanEdit` over the tools and git the fx already holds. The agent run's record keeps the prefix file's path and the plan's (`AgentRecord.Prefix`, `Plan`), so a retry after a usage limit or an API error, and a resume, pass them again. Adds `answer --key` and `resume --auto`, has the `engine` and `cancel` commands commit the record's copy by pathspec when the profile names a directory, and rewrites `/flow:run` to start the run, name the board and end, with the dispatch guide's run-engine section saying who answers now.

  - **Developer:** intermediate-dev
  - **Files:** `internal/cli/flow_run_fx.go`, `internal/cli/flow_run_judge.go`, `internal/cli/flow_run_judge_test.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_agent_exec.go`, `internal/cli/flow_agent.go`, `internal/cli/flow_agent_test.go`, `internal/flowrun/records.go`, `internal/flowrun/records_test.go`, `internal/cli/README.md`, `internal/cli/CLAUDE.md`, `docs/claude/flow-agent-jobs.md`, `flow/plugin/skills/run/SKILL.md`, `flow/plugin/docs/dispatch.md`, `flow/plugin/docs/records.md`, `flow/plugin/skills/retro/SKILL.md`, `flow/README.md`, `USAGE.md`
  - **Interfaces:** exposes `answer --key`, `resume --auto` with their refusal texts and exit codes, `AgentRecord.Prefix` and `AgentRecord.Plan`; uses Story 2's `Effects` methods, `Committed`, `State.AutoResumed` and Story 1's `LOOM_FLOW_PLAN` and `flow:manager`
  - **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowrun/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §3, §5, §7, §8; `internal/cli/CLAUDE.md`; `internal/cli/flow_agent_exec.go:20-110`, `:160-205`, `:386-412`; `internal/cli/flow_agent.go:105-165`, `:353-400`; `internal/cli/flow_run_fx.go:80-210`, `:530-550`; `internal/cli/flow_run.go:130-165`, `:435-583`, `:749-971`; `flow/plugin/skills/run/SKILL.md`; `flow/plugin/docs/dispatch.md:931-977`
  - **Drafts after:** Story 2

- **Story 4** — The card in the daemon: published, counted, answered, and a lost engine resumed once.

  A summary carries its parked run's question, and `flowSummaries` turns it into a `FlowCard` with the kind's words and text flag from `flowrun.AnswerForm`. `NeedsYou` counts a card, and every caller of `NeedsYou` is checked for what a card should and should not do there. `AnswerFlow` and `ResumeFlow` run this binary's `flow run answer <run> --from owner --key <key>` (the answer on stdin) and `flow run resume <run>` in the session's worktree, on a background job with a timeout, with the session's launch environment and account on top of `os.Environ()`, and ask for a fresh flow look when they return; they refuse before any command when the session has no launch to take it from. When a look finds a run's engine lost, the daemon runs `flow run resume <run> --auto` once for that engine job, and the command judges: when it fails, or refuses for a run already resumed once, that engine job gets the `engine-lost` card, its text the command's first stderr line, the engine job's failure or cancel reason and its last log line, its path the job's log. The card's accent in the TUI reads the card too (`ui/card.go`), and the rule the story teaches goes into `docs/claude/adding-a-core-method.md`.

  - **Developer:** intermediate-dev
  - **Files:** `internal/flowview/find.go`, `internal/flowview/find_test.go`, `internal/flowview/README.md`, `core/view.go`, `core/view_test.go`, `core/views.go`, `core/model.go`, `core/flows.go`, `core/flows_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/iface.go`, `core/loop_core.go`, `core/requests.go`, `core/requests_test.go`, `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `core/README.md`, `docs/claude/adding-a-core-method.md`, `docs/ARCHITECTURE.md`, `ui/card.go`, `ui/card_test.go`, `session/claude_flow.go`, `session/claude_flow_test.go`, `session/seams.go`
  - **Interfaces:** exposes `flowview.Summary.OpenQuestion`, `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `InstanceView.HasFlowCard`, the changed `NeedsYou`, `Core.AnswerFlow` and `Core.ResumeFlow`; uses Story 2's `Question` fields, `AnswerForm` and `State.AutoResumed`, and Story 3's `answer --key` and `resume --auto` with their refusal texts and exit codes
  - **Verify:** `CGO_ENABLED=0 go test ./core/... ./internal/flowview/ ./ui/ ./session/`
  - **Review:** deep
  - **Form:** full (it builds a subprocess's environment from `os.Environ()`, as `loomFlowCosts` does)
  - **Reading:** spec §7, §8; `docs/claude/adding-a-core-method.md`; `core/CLAUDE.md`; `internal/flowview/CLAUDE.md`; `internal/flowview/find.go:30-46`, `:111-145`; `core/flows.go:25-60`, `:130-245`, `:278-300`, `:496-530`; `core/view.go:60-120`, `:183-189`; `core/iface.go:90-110`; `core/requests.go:175-300`; `core/rpc/rpc.go:15-33`
  - **Drafts after:** Story 3

- **Story 5** — The card in the PWA: the answer form, the two routes, the pushes and the group.

  The flow JSON's `question` is built from the summary's card, with its paths, the manager's wording and the answer's form. Two typed POST routes call `AnswerFlow` and `ResumeFlow` through `call.act`, a refusal answering 409 with the command's text. In the new app the board's question box becomes the card: the ask (or the text), the reading and the recommendation when there are any, the paths, a button per word and, when the kind takes text, a text field whose send carries it; an `engine-lost` card shows its one `resume` button. The commands `flow.answer` and `flow.resume` follow `commands/asks.ts`. The push watch sends `asks` once per card and `flow_ended` once per run that ends, each with a first projection that pushes nothing, as `observeEscalations` has; both service workers title them. `groupOf` lists a session with a card under needs-you. The classic app keeps its question box. The bundle and the generated contract are rebuilt and committed with the change.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/flow.go`, `internal/web/flow_test.go`, `internal/web/routes.go`, `internal/web/routes_test.go`, `internal/web/api_test.go`, `internal/web/unions.go`, `internal/web/unions_test.go`, `internal/web/triggers.go`, `internal/web/triggers_test.go`, `internal/web/fleet.go`, `internal/web/fleet_test.go`, `internal/web/push.go`, `internal/web/push_test.go`, `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/panels/flow/flow.test.tsx`, `internal/web/ui/src/panels/flow/story.test.tsx`, `internal/web/ui/src/commands/flow.ts`, `internal/web/ui/src/commands/flow.test.ts`, `internal/web/ui/src/commands/index.ts`, `internal/web/ui/src/fixtures.test.ts`, `tools/webshot/fixture/flow.json`, `internal/web/ui/public/sw.js`, `internal/web/static/sw.js`, `internal/web/dist/`, `internal/web/README.md`, `USAGE.md`
  - **Interfaces:** exposes the two routes, the question's new JSON fields, the two push kinds and the two commands; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
  - **Verify:** `bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'`
  - **Review:** deep
  - **Form:** brief (the two POST routes only call `Core` through `call.act`, and the push watch's once-keys and baseline are fixed in the names contract; the owner, 2026-11-25)
  - **Reading:** spec §7, §8; `internal/web/CLAUDE.md`; `internal/web/ui/CLAUDE.md`; `internal/web/flow.go:25-210`; `internal/web/routes.go:23-180`, `:273-361`; `internal/web/asks.go:253-294`; `internal/web/triggers.go`; `internal/web/fleet.go:222-262`; `internal/web/unions.go`; `internal/web/ui/src/panels/flow/FlowBody.tsx`; `internal/web/ui/src/commands/asks.ts`; `internal/web/ui/src/api/reads.ts:493-550`; `internal/web/ui/public/sw.js`
  - **Drafts after:** Story 4

- **Story 6** — The TUI's answer overlay.

  A session with a card already shows as needing the owner through `NeedsYou`. This story adds the way to answer there: `answer_flow_card`, on the selected session's first card, opens an overlay that shows the card (the ask or the text, the reading, the recommendation, the paths) and takes a word by its listed key or, when the kind takes text, a typed answer; it sends `AnswerFlow`, or `ResumeFlow` for an `engine-lost` card, with a request id, and a refusal shows as a notice with the daemon's text and leaves the overlay open. The card is copied into the overlay when it opens, so the overlay holds no model object, and the answer names the run and the key it was opened on. It follows the modal-state checklist, with its key in `script/defaults.lua` and `USAGE.md`.

  - **Developer:** intermediate-dev
  - **Files:** `app/state_flow_card.go`, `app/state_flow_card_test.go`, `app/app.go`, `app/requests.go`, `app/overlay_host.go`, `app/app_scripts.go`, `app/migration_parity_test.go`, `script/intent.go`, `script/api_actions.go`, `script/api_actions_test.go`, `ui/overlay/flowCardOverlay.go`, `ui/overlay/flowCardOverlay_test.go`, `script/defaults.lua`, `script/README.md`, `docs/specs/scripting.md`, `app/README.md`, `ui/README.md`, `USAGE.md`
  - **Interfaces:** exposes the action `answer_flow_card` and its key; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
  - **Verify:** `CGO_ENABLED=0 go test ./app/ ./ui/... ./script/`
  - **Review:** deep
  - **Form:** full
  - **Reading:** spec §7; `docs/claude/adding-a-modal-state.md`; `app/CLAUDE.md`; `ui/CLAUDE.md`; `script/CLAUDE.md`; `app/app.go:54-150`; `app/requests.go`; `app/state_prompt.go`; `app/state_confirm.go`; `app/work_caps.go`; `ui/overlay/textInput.go`; `ui/overlay/workCapsOverlay.go`; `ui/overlay/iface.go`; `script/defaults.lua`
  - **Drafts after:** Story 4

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->

## Story 1: The manager agent and the guard's third mode

- **Developer:** intermediate-dev
- **Files:** `flow/embed.go`, `flow/embed_test.go`, `flow/lib/guarded-agents.txt`, `flow/lib/git_guard.py`, `flow/lib/git_guard_test.py`, `flow/lib/check-agents.sh`, `flow/lib/check_agents_test.py`, `flow/plugin/agents/manager.md`, `flow/PROVENANCE.md`, `flow/plugin/docs/dispatch.md`, `flow/README.md`, `flow/CLAUDE.md`, `internal/cli/flow.go`, `internal/cli/flow_test.go`, `USAGE.md`
- **Interfaces:** exposes `flow.Manager`, `git_guard.py --manager`, `LOOM_FLOW_PLAN` as the guard reads it, the agent `flow:manager` and its report lines; uses none
- **Verify:** `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
- **Review:** deep
- **Form:** full

This story adds `flow:manager`, the headless judge the run engine will ask each question it would park on, and the guard mode that holds it to the plan file: `flow.Manager` in `flow/embed.go`, `git_guard.py --manager`, the hook passing `--manager` on, the agent lint accepting the mode, the `manager manager` list line, and the definition, whose body is the manager's whole instruction. It ends with the pin's provenance and the docs that count or list the agents. The tasks are ordered so each leaves the tree green: the Go mode, the guard and the lint come first and the list line lands with the definition it names, since `TestGuarded_TheShippedListParsesAndNamesRealAgents` and the lint both fail a list line without its file. No code here holds a landmine marker.

### Task 1.1: The `manager` mode in `flow/embed.go`

**Files:**
- Modify: `flow/embed.go:118-166`
- Test: `flow/embed_test.go`

- [ ] **Step 1: Write the failing tests**

In `flow/embed_test.go`, replace the body of `TestMode_Guards`, which is today

```go
func TestMode_Guards(t *testing.T) {
	assert.True(t, Developer.Guards("Bash"))
	assert.False(t, Developer.Guards("Write"))
	for _, tool := range []string{"Bash", "Write", "Edit"} {
		assert.True(t, Drafter.Guards(tool), tool)
	}
	assert.False(t, Drafter.Guards("Read"))
}
```

with

```go
func TestMode_Guards(t *testing.T) {
	assert.True(t, Developer.Guards("Bash"))
	assert.False(t, Developer.Guards("Write"))
	for _, tool := range []string{"Bash", "Write", "Edit"} {
		assert.True(t, Drafter.Guards(tool), tool)
		assert.True(t, Manager.Guards(tool), tool)
	}
	assert.False(t, Drafter.Guards("Read"))
	assert.False(t, Manager.Guards("Read"))
	assert.False(t, Manager.Guards("SendMessage"))
}
```

and add, after `TestParseGuarded_RefusesABadLine`:

```go
func TestParseGuarded_AcceptsEachMode(t *testing.T) {
	g, err := parseGuarded(fstest.MapFS{"lib/guarded-agents.txt": {Data: []byte("# c\na developer\nb drafter\nm manager\n")}})
	require.NoError(t, err)
	assert.Equal(t, map[string]Mode{"a": Developer, "b": Drafter, "m": Manager}, g)

	_, err = parseGuarded(fstest.MapFS{"lib/guarded-agents.txt": {Data: []byte("x reviewer\n")}})
	assert.ErrorContains(t, err, "developer|drafter|manager")
}
```

Fails without: `TestMode_Guards`: the `Manager` case removed from `Guards` (`Manager.Guards("Bash")` is false). `TestParseGuarded_AcceptsEachMode`: `Manager` left out of `parseGuarded`'s accepted modes (it returns the "want" error for `m manager`), or the error text left at `developer|drafter`.

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./flow/ -run 'TestMode_Guards|TestParseGuarded_AcceptsEachMode'`
Expected: FAIL to build, `undefined: Manager`.

- [ ] **Step 3: Implement**

In `flow/embed.go`, replace

```go
	// Drafter checks every Bash, Write and Edit call, with
	// git_guard.py --drafter.
	Drafter Mode = "drafter"
)
```

with

```go
	// Drafter checks every Bash, Write and Edit call, with
	// git_guard.py --drafter.
	Drafter Mode = "drafter"
	// Manager checks every Bash, Write and Edit call, with
	// git_guard.py --manager: Bash is held to the drafter's read-only git,
	// and a write lands only on the plan file LOOM_FLOW_PLAN names.
	Manager Mode = "manager"
)
```

replace

```go
	case Drafter:
		return tool == "Bash" || tool == "Write" || tool == "Edit"
```

with

```go
	case Drafter, Manager:
		return tool == "Bash" || tool == "Write" || tool == "Edit"
```

and replace

```go
		if len(f) != 2 || (Mode(f[1]) != Developer && Mode(f[1]) != Drafter) {
			return nil, fmt.Errorf("flow: guarded-agents.txt:%d: want `<agent> developer|drafter`, got %q", n, line)
		}
```

with

```go
		if len(f) != 2 || (Mode(f[1]) != Developer && Mode(f[1]) != Drafter && Mode(f[1]) != Manager) {
			return nil, fmt.Errorf("flow: guarded-agents.txt:%d: want `<agent> developer|drafter|manager`, got %q", n, line)
		}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./flow/`
Expected: `ok  	github.com/aidan-bailey/loom/flow` (the shipped list still names no manager; Task 1.4 adds it).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flow): add the manager mode to the guard's modes" -- flow/embed.go flow/embed_test.go
```

### Task 1.2: `git_guard.py --manager`

**Files:**
- Modify: `flow/lib/git_guard.py` (the module docstring; `drafter_git_violation`, `git_violation`, `violation`, `main`; a new `manager_write_violation` before `main`)
- Test: `flow/lib/git_guard_test.py`

- [ ] **Step 1: Write the failing tests**

In `flow/lib/git_guard_test.py`, replace

```python
def run_hook(payload: dict, drafter: bool = False, project_dir: str | None = None) -> tuple[int, str]:
    env = {k: v for k, v in CLEAN_ENV.items() if k != "CLAUDE_PROJECT_DIR"}
    if project_dir is not None:
        env["CLAUDE_PROJECT_DIR"] = project_dir
    argv = [sys.executable, str(SCRIPT)] + (["--drafter"] if drafter else [])
```

with

```python
def run_hook(payload: dict, drafter: bool = False, project_dir: str | None = None,
             manager: bool = False, plan: str | None = None) -> tuple[int, str]:
    env = {k: v for k, v in CLEAN_ENV.items() if k not in ("CLAUDE_PROJECT_DIR", "LOOM_FLOW_PLAN")}
    if project_dir is not None:
        env["CLAUDE_PROJECT_DIR"] = project_dir
    if plan is not None:
        env["LOOM_FLOW_PLAN"] = plan
    argv = [sys.executable, str(SCRIPT)] + (["--drafter"] if drafter else []) + (["--manager"] if manager else [])
```

and add, directly before `class MessageTest(unittest.TestCase):`:

```python
class ManagerGuardTest(unittest.TestCase):
    def bash(self, command: str) -> tuple[int, str]:
        return run_hook({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": "/",
                         "tool_input": {"command": command}}, manager=True)

    def edit(self, tool: str, path: str, plan: str | None, cwd: str = "/") -> tuple[int, str]:
        return run_hook({"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": cwd,
                         "tool_input": {"file_path": path}}, manager=True, plan=plan)

    def test_bash_is_held_to_read_only_git(self):
        for command in [
            "git status --short",
            "git log --oneline -3",
            "git -C /x show HEAD:docs/plan.md",
            "sed -n 1,40p a.go | cat",
        ]:
            code, err = self.bash(command)
            self.assertEqual(code, 0, f"blocked {command!r}: {err}")
        for command in [
            "git commit -m x -- docs/plan.md",  # a developer's pathspec commit: not a manager's
            "git add docs/plan.md",
            "git stash",
            "git checkout -- docs/plan.md",
            "bash -c 'git reset --hard'",
        ]:
            code, err = self.bash(command)
            self.assertEqual(code, 2, f"allowed {command!r}")
            self.assertIn("manager-guard", err)
            self.assertIn("blocked for managers: a manager only reads git", err)
            self.assertIn("The manager definition forbids it", err)

    def test_an_unparseable_command_falls_back_to_a_search(self):
        code, err = self.bash("git commit 'unbalanced")
        self.assertEqual(code, 2, err)
        self.assertIn("blocked for managers", err)
        code, err = self.bash("git log 'unbalanced")
        self.assertEqual(code, 0, err)

    def test_a_write_or_edit_lands_only_on_the_plan(self):
        with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory() as outside:
            Path(tmp, "docs").mkdir()
            Path(tmp, "link").symlink_to(outside)
            plan = str(Path(tmp, "docs", "plan.md"))
            for tool in ("Write", "Edit"):
                code, err = self.edit(tool, plan, plan)
                self.assertEqual(code, 0, f"{tool}: {err}")
                for other in [
                    str(Path(tmp, "docs", "spec.md")),
                    str(Path(tmp, "docs", "plan.md2")),  # the plan's name is a prefix of it
                    str(Path(tmp, "docs", "plan.md", "x")),
                    str(Path(tmp, "plan.md")),  # the plan's own name, in another directory
                    str(Path(outside, "plan.md")),
                    str(Path(tmp, "link", "plan.md")),  # through a link out of the tree
                    "/tmp/elsewhere.md",
                    "",
                ]:
                    code, err = self.edit(tool, other, plan)
                    self.assertEqual(code, 2, f"{tool} allowed {other!r}")
                    self.assertIn("manager-guard", err)
                    self.assertIn("edits only the plan", err)

    def test_the_plan_is_found_through_dots_relative_paths_and_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "docs").mkdir()
            plan = str(Path(tmp, "docs", "plan.md"))
            Path(plan).write_text("x")
            Path(tmp, "alias.md").symlink_to(plan)
            Path(tmp, "dlink").symlink_to(Path(tmp, "docs"))
            for path, cwd in [
                ("plan.md", str(Path(tmp, "docs"))),
                ("docs/../docs/plan.md", tmp),
                (str(Path(tmp, "alias.md")), "/"),
                (str(Path(tmp, "dlink", "plan.md")), "/"),  # the edit goes through a linked directory
            ]:
                code, err = self.edit("Edit", path, plan, cwd)
                self.assertEqual(code, 0, f"{path}: {err}")
            # the variable itself may spell the plan through a linked directory
            linked = str(Path(tmp, "dlink", "plan.md"))
            for path in (plan, str(Path(tmp, "alias.md")), linked):
                code, err = self.edit("Edit", path, linked, "/")
                self.assertEqual(code, 0, f"LOOM_FLOW_PLAN={linked}, edit of {path}: {err}")
            code, err = self.edit("Edit", str(Path(tmp, "docs", "spec.md")), linked, "/")
            self.assertEqual(code, 2, "a linked spelling of the plan must not widen what is allowed")

    def test_a_path_the_guard_cannot_place_is_blocked_not_crashed(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan = str(Path(tmp, "plan.md"))
            for tool in ("Write", "Edit"):
                for path, cwd in [("a\x00b", tmp), (5, tmp), (["x"], tmp), ("plan.md", 5)]:
                    code, err = self.edit(tool, path, plan, cwd)
                    self.assertEqual(code, 2, f"{tool} allowed file_path={path!r} cwd={cwd!r}: {err}")
                    self.assertIn("manager-guard", err)
                    self.assertIn("edits only the plan", err)

    def test_a_write_is_refused_when_the_plan_is_not_named(self):
        for plan in (None, ""):
            for tool in ("Write", "Edit"):
                code, err = self.edit(tool, "/tmp/docs/plan.md", plan)
                self.assertEqual(code, 2, f"{tool} allowed with LOOM_FLOW_PLAN={plan!r}")
                self.assertIn("LOOM_FLOW_PLAN", err)

    def test_other_tools_and_garbage_pass(self):
        code, err = run_hook({"tool_name": "Read", "tool_input": {"file_path": "/etc/passwd"}}, manager=True)
        self.assertEqual(code, 0, err)
        result = subprocess.run([sys.executable, str(SCRIPT), "--manager"], input="not json",
                                capture_output=True, text=True, env=CLEAN_ENV)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_the_drafters_and_developers_writes_ignore_the_plan_variable(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            plan = str(Path(root, "docs", "plan.md"))
            code, err = run_hook({"tool_name": "Write", "cwd": "/", "tool_input": {"file_path": plan}},
                                 drafter=True, project_dir=root, plan=plan)
            self.assertEqual(code, 2, "a drafter may not write the plan")
            self.assertIn("drafter-guard", err)
            code, err = run_hook({"tool_name": "Write", "cwd": "/", "tool_input": {"file_path": "/anywhere/a.rs"}}, plan=plan)
            self.assertEqual(code, 0, err)


```

Fails without: `test_bash_is_held_to_read_only_git`: `--manager` ignored in `main` (the developer's rules let `git commit -m x -- docs/plan.md` through), or `role` not passed down (the message says "blocked for drafters"). `test_an_unparseable_command_falls_back_to_a_search`: `role` or the read-only flag left out of `violation`'s fallback branch (the unbalanced `git commit` is let through). `test_a_write_or_edit_lands_only_on_the_plan`: `manager_write_violation` comparing with `startswith`, by basename, or allowing any path (`plan.md2`, `other/plan.md` or `spec.md` is let through). `test_the_plan_is_found_through_dots_relative_paths_and_links`: `os.path.realpath` replaced by a plain string compare (the alias and the `..` spelling are refused), `allowed = os.path.realpath(plan)` changed to `allowed = plan` (every edit is refused when `LOOM_FLOW_PLAN` spells the plan through the linked directory), or the relative path read against another directory than the call's cwd. `test_a_path_the_guard_cannot_place_is_blocked_not_crashed`: the `try/except` removed from `manager_write_violation` (a NUL byte makes `os.path.realpath` raise `ValueError`, a non-string path or cwd makes `os.path.join` raise `TypeError`, the hook exits 1 and the edit goes through). `test_a_write_is_refused_when_the_plan_is_not_named`: the unset or empty variable treated as "no limit" (the write is allowed). `test_the_drafters_and_developers_writes_ignore_the_plan_variable`: the plan check applied whatever the mode (the developer's write to `/anywhere/a.rs` is refused), or the drafter's write allowed by the variable.

- [ ] **Step 2: Run them to see them fail**

Run: `bash -c 'cd flow/lib && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q git_guard_test'`
Expected: FAILED, the `ManagerGuardTest` tests failing with `AssertionError: 0 != 2` (the guard ignores `--manager`, so a commit and every write pass).

- [ ] **Step 3: Implement**

In `flow/lib/git_guard.py`, in the module docstring, replace

```python
A Bash redirect can still write anywhere; the drafter's definition forbids that
in prose.
"""
```

with

```python
A Bash redirect can still write anywhere; the drafter's definition forbids that
in prose.

With `--manager` it guards the run engine's manager, which answers a parked
question and may edit the plan file. Its Bash calls are held to the same
read-only git, and Write and Edit are allowed only on the file the environment
variable `LOOM_FLOW_PLAN` names, symlinks resolved (a relative path is read
against the call's cwd). With the variable unset or empty every Write and Edit
is blocked, and so is a path that can't be resolved. Anything else the manager changes the engine finds
afterwards.
"""
```

Replace

```python
def drafter_git_violation(subcommand: str) -> str | None:
    if subcommand in DRAFTER_GIT:
        return None
    return f"`git {subcommand}` is blocked for drafters: a drafter only reads git, and never stages, commits or changes the tree"


def git_violation(args: list[str], cwd: str, drafter: bool = False) -> str | None:
```

with

```python
def drafter_git_violation(subcommand: str, role: str = "drafter") -> str | None:
    if subcommand in DRAFTER_GIT:
        return None
    return f"`git {subcommand}` is blocked for {role}s: a {role} only reads git, and never stages, commits or changes the tree"


def git_violation(args: list[str], cwd: str, drafter: bool = False, role: str = "drafter") -> str | None:
```

Replace

```python
    if drafter:
        return drafter_git_violation(subcommand)
```

with

```python
    if drafter:
        return drafter_git_violation(subcommand, role)
```

Replace

```python
def violation(command: str, cwd: str, drafter: bool = False, depth: int = 0) -> str | None:
    """The reason to block `command`, or None to let it through. A shell's -c string is read as a command line
    of its own, up to MAX_NESTING deep."""
```

with

```python
def violation(command: str, cwd: str, drafter: bool = False, depth: int = 0, role: str = "drafter") -> str | None:
    """The reason to block `command`, or None to let it through. A shell's -c string is read as a command line
    of its own, up to MAX_NESTING deep. `drafter` holds the command to read-only git, as a drafter's or a
    manager's is; `role` names which, in the reason."""
```

Replace

```python
                reason = drafter_git_violation(match.group(1))
```

with

```python
                reason = drafter_git_violation(match.group(1), role)
```

Replace

```python
            reason = violation(inner, cwd, drafter, depth + 1)
```

with

```python
            reason = violation(inner, cwd, drafter, depth + 1, role)
```

Replace

```python
            reason = git_violation(args[1:], cwd, drafter)
```

with

```python
            reason = git_violation(args[1:], cwd, drafter, role)
```

Add, directly before `def main() -> int:`:

```python
def manager_write_violation(path: str, cwd: str) -> str | None:
    """The reason to block a manager's Write or Edit of `path`, or None when it is the plan file LOOM_FLOW_PLAN
    names. Both are resolved through symlinks, a relative `path` against `cwd`; an unset or empty variable names
    no file, so every write is blocked, and so is a path that can't be resolved."""
    plan = os.environ.get("LOOM_FLOW_PLAN") or ""
    if not plan:
        return "a manager edits only the plan, and LOOM_FLOW_PLAN names none here"
    try:
        allowed = os.path.realpath(plan)
        if path and os.path.realpath(os.path.join(cwd, path)) == allowed:
            return None
    except (Exception, SystemExit) as err:
        # Fail closed, as `write_violation` does: a NUL byte makes realpath raise ValueError and a non-string path
        # or cwd makes join raise TypeError, and an uncaught error exits 1, which Claude Code treats as
        # non-blocking (the edit goes through).
        return f"a manager edits only the plan, and `{path}` can't be placed: {err}"
    return f"a manager edits only the plan, {allowed}, and `{path}` is not it"


```

Then edit `main` in three places.

Replace

```python
    drafter = "--drafter" in sys.argv[1:]
    try:
```

with

```python
    manager = "--manager" in sys.argv[1:]
    drafter = "--drafter" in sys.argv[1:] and not manager
    readonly = drafter or manager  # Bash held to read-only git
    role = "manager" if manager else "drafter"
    try:
```

replace

```python
        reason = violation(tool_input.get("command") or "", cwd, drafter)
    elif drafter and tool in ("Write", "Edit"):
```

with

```python
        reason = violation(tool_input.get("command") or "", cwd, readonly, role=role)
    elif manager and tool in ("Write", "Edit"):
        reason = manager_write_violation(tool_input.get("file_path") or "", cwd)
    elif drafter and tool in ("Write", "Edit"):
```

and replace

```python
        if drafter:
            print(f"drafter-guard: {reason}. The drafter definition forbids it.", file=sys.stderr)
```

with

```python
        if readonly:
            print(f"{role}-guard: {reason}. The {role} definition forbids it.", file=sys.stderr)
```

- [ ] **Step 4: Run them to see them pass**

Run: `bash -c 'cd flow/lib && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q git_guard_test'`
Expected: `OK` (the existing drafter tests print the same `drafter-guard:` and `blocked for drafters: a drafter only reads git` text as before).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flow): add git_guard.py --manager, read-only git and writes to the plan file alone" -- flow/lib/git_guard.py flow/lib/git_guard_test.py
```

### Task 1.3: The agent lint accepts the `manager` mode

**Files:**
- Modify: `flow/lib/check-agents.sh:181`
- Test: `flow/lib/check_agents_test.py`

- [ ] **Step 1: Write the failing test**

In `flow/lib/check_agents_test.py`, add after the `DRAFTER = textwrap.dedent(...)` constant (before `COMMAND = textwrap.dedent(`):

```python
MANAGER = textwrap.dedent(
    """\
    ---
    name: manager
    description: A test manager. Pins set by the owner; change only on their instruction.
    model: fable
    effort: low
    maxTurns: 10
    tools: Bash, Read, Edit, SendMessage
    experimental:
      cacheTtl: 1h
    ---

    You answer from the spec, and edit only the plan.
    """
)
```

and add after `test_a_listed_drafter_passes_without_the_index_rules`:

```python
    def test_a_listed_manager_passes_without_the_index_rules(self):
        (self.root / "lib" / "guarded-agents.txt").write_text("dev developer\nmanager manager\n")
        (self.root / "plugin" / "agents" / "manager.md").write_text(MANAGER)
        code, out = self.lint()
        self.assertEqual(code, 0, out)

    def test_a_manager_without_a_turn_cap_or_a_list_line_fails(self):
        (self.root / "plugin" / "agents" / "manager.md").write_text(MANAGER.replace("maxTurns: 10\n", ""))
        (self.root / "lib" / "guarded-agents.txt").write_text("dev developer\nmanager manager\n")
        code, out = self.lint()
        self.assertEqual(code, 1, out)
        self.assertIn("manager.md: edits files but sets no maxTurns", out)
        (self.root / "plugin" / "agents" / "manager.md").write_text(MANAGER)
        (self.root / "lib" / "guarded-agents.txt").write_text("dev developer\n")
        code, out = self.lint()
        self.assertEqual(code, 1, out)
        self.assertIn("manager.md: edits files but", out)
        self.assertIn("doesn't list it", out)
```

Fails without: `test_a_listed_manager_passes_without_the_index_rules`: the `manager` mode left out of the lint's accepted modes (it fails `'manager' has mode 'manager'`). `test_a_manager_without_a_turn_cap_or_a_list_line_fails`: the turn-cap or the listed-agent check skipped for the `manager` mode.

- [ ] **Step 2: Run it to see it fail**

Run: `bash -c 'cd flow/lib && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q check_agents_test'`
Expected: FAILED on `test_a_listed_manager_passes_without_the_index_rules`: `AssertionError: 1 != 0` with `FAIL [guard] lib/guarded-agents.txt: 'manager' has mode 'manager'; the modes are developer and drafter`.

- [ ] **Step 3: Implement**

In `flow/lib/check-agents.sh`, replace

```bash
    elif [[ "$mode" != drafter ]]; then
      fail guard "$GUARDED: '$base' has mode '$mode'; the modes are developer and drafter"
    fi
```

with

```bash
    elif [[ "$mode" != drafter && "$mode" != manager ]]; then
      fail guard "$GUARDED: '$base' has mode '$mode'; the modes are developer, drafter and manager"
    fi
```

and in the comment above it, replace

```bash
  # commit, never rewrite history: `--amend` stands for the ban); the drafter
  # writes plan text under its drafts directory and never commits. Every
```

with

```bash
  # commit, never rewrite history: `--amend` stands for the ban); the drafter
  # writes plan text under its drafts directory and never commits, and the
  # manager edits the plan file alone and never commits. Every
```

- [ ] **Step 4: Run it to see it pass**

Run: `bash -c 'cd flow/lib && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q check_agents_test'`
Expected: `OK`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flow): let the agent lint list an agent in the manager mode" -- flow/lib/check-agents.sh flow/lib/check_agents_test.py
```

### Task 1.4: The `flow:manager` definition, its list line and the hook's `--manager`

**Files:**
- Create: `flow/plugin/agents/manager.md`
- Modify: `flow/lib/guarded-agents.txt:1-9`
- Modify: `internal/cli/flow.go:136`, `:180-183`
- Modify: `flow/embed_test.go` (`TestGuarded_TheShippedListParsesAndNamesRealAgents`)
- Test: `internal/cli/flow_test.go`

- [ ] **Step 1: Write the failing tests**

In `flow/embed_test.go`, in `TestGuarded_TheShippedListParsesAndNamesRealAgents`, replace

```go
	assert.Equal(t, Drafter, g["drafter"])
```

with

```go
	assert.Equal(t, Drafter, g["drafter"])
	assert.Equal(t, Manager, g["manager"])
```

In `internal/cli/flow_test.go`, in `TestFlowGuard_ChecksOnlyTheCallsAGuardedAgentsModeCovers`, replace

```go
	assert.Contains(t, out, "--drafter")
```

with

```go
	assert.Contains(t, out, "--drafter")
	assert.NotContains(t, out, "--manager")
```

and add after that test:

```go
func TestFlowGuard_TheManagerGetsItsModesFlagOnEveryToolItIsCheckedOn(t *testing.T) {
	needPython(t)
	root := fakeFlowRoot(t, map[string]string{"git_guard.py": guardScript(2)})
	manager := `"agent_type":"flow:manager"`

	for _, tool := range []string{"Bash", "Write", "Edit"} {
		code, out, _ := guard(t, root, `{`+manager+`,"tool_name":"`+tool+`"}`)
		assert.Equal(t, 2, code, tool)
		assert.Contains(t, out, "--manager", tool)
		assert.NotContains(t, out, "--drafter", tool)
	}
	code, out, _ := guard(t, root, `{`+manager+`,"tool_name":"Read"}`)
	assert.Equal(t, 0, code, "a Read is not its mode's")
	assert.Empty(t, out, "the guard did not run")
}
```

Fails without: `TestGuarded_TheShippedListParsesAndNamesRealAgents`: the `manager manager` line left out of `lib/guarded-agents.txt` (`g["manager"]` is empty). `TestFlowGuard_TheManagerGetsItsModesFlagOnEveryToolItIsCheckedOn`: the `case flow.Manager` removed from `runFlowGuard` (the guard script is run without `--manager` and prints `[]`), or the list line missing (the call passes with code 0). The drafter test's new `NotContains`: `--manager` appended for every non-developer mode.

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./flow/ ./internal/cli/ -run 'TestGuarded_TheShippedList|TestFlowGuard_'`
Expected: FAIL: `TestGuarded_TheShippedListParsesAndNamesRealAgents` with `expected: "manager" actual: ""`; `TestFlowGuard_TheManagerGetsItsModesFlagOnEveryToolItIsCheckedOn` with `Not equal: expected: 2 actual: 0`.

- [ ] **Step 3: Implement**

Create `flow/plugin/agents/manager.md`:

```markdown
---
name: manager
description: The run engine's judge. Answers one parked question of a plan run from the spec it is given, or hands it to the owner with its reading of the spec and a recommendation; may edit the plan file and nothing else. Never stops a run, never commits. Fable at low effort by the owner's instruction (2026-11-25). Pins set by the owner; change only on their instruction.
model: fable
effort: low
maxTurns: 40
tools: Bash, Read, Edit, SendMessage
experimental:
  cacheTtl: 1h
---

You judge one question that a plan run's engine would otherwise park for the
owner. You work in the repository the session is in; its CLAUDE.md files are
your rules. You are called fresh for each question and start from nothing but
what this prompt and the brief give you.

Your system prompt holds the spec of the plan being run, at the commit the run
started from, whole. Your brief holds the text of the spec's `## Answers`
section as it stands now, which records every earlier decision of this run and
supersedes the spec where they differ, then the question: its kind, its text,
the paths it names and the form its answer takes. A brief may also tell you
that an earlier attempt of yours failed, and how: read it and don't repeat it.
You don't read the spec with a tool, since it is in your prompt.

Decide whether the spec, with its answers, settles the question.

- **It settles it.** Answer in the form the brief says the answer takes (a
  word from its list, or free text when it takes text). When the decision is
  not already written in the spec or its answers, give a one-line `AMEND:` that
  records it, worded so a later reader of `## Answers` needs nothing else to
  know what was decided and why. The engine appends it for you.
- **It does not.** The spec is silent, two of its passages disagree, the
  answer needs a choice the owner has not made, or you would be guessing: report
  `OWNER:`. A guess recorded as a decision binds every later question of the
  run, so when you are not sure, ask. Write the question as the owner should
  read it, cold: what is being decided and what each way costs. Give `READING:`,
  what the spec says on it, quoting it where short, and `RECOMMEND:`, the
  answer you would give.
- **The answer is `stop`.** Never answer `stop`: ending a run is the owner's
  alone. Where `stop` is what you would say, report `OWNER:` and say so in
  `RECOMMEND:`.

You may read the repository to check a claim the question makes (`Read`, and
read-only git: `git log`, `git show`, `git diff`, `git status`). You never
stage, commit or change the tree with git: the guard refuses it.

You may edit one file, the plan the run is executing, which the guard names by
`LOOM_FLOW_PLAN` and refuses every other write to. Do it only when the answer
changes what the plan says (a story's text, a name, a command), and keep the
plan's story list as it is: don't add, remove or reorder stories, and keep each
story's heading. Never edit the spec: the engine appends your `AMEND:`. Never
commit: the engine checks the plan, then commits it. A Bash redirect or `tee`
into another file gets past the guard and is a defect, which the engine turns
into a question for the owner.

## Report

Your report is your last message, in these lines and nothing else. Each tag
starts its line, and each value is one physical line, so fold a longer one
into a sentence rather than a list.

An answer:

    ANSWER: <the decision, in the form the brief says>
    AMEND: <the text that records it; leave this line out when the spec already records the decision>
    STATUS: DONE

A question for the owner:

    OWNER: <the question, for the owner to read cold>
    READING: <what the spec says on it>
    RECOMMEND: <the answer you would give>
    STATUS: DONE

Report `STATUS: DONE` in both cases, never NEEDS_CONTEXT or BLOCKED: a
question you can't settle is an `OWNER:` one. Your report goes back to the
engine as the run's result. Don't also send it with SendMessage: it would be
read twice.
```

In `flow/lib/guarded-agents.txt`, replace

```
# and Edit call, with writes confined to the drafts directory
# (git_guard.py --drafter). check-agents.sh fails an agent that can Write or
# Edit and is missing here. One `<agent> <mode>` per line.
```

with

```
# and Edit call, with writes confined to the drafts directory
# (git_guard.py --drafter). manager: the same calls, with Bash held to
# read-only git and writes confined to the plan file LOOM_FLOW_PLAN names
# (git_guard.py --manager). check-agents.sh fails an agent that can Write or
# Edit and is missing here. One `<agent> <mode>` per line.
```

and append the line, after `drafter drafter`:

```
manager manager
```

In `internal/cli/flow.go`, in `newFlowGuardCmd`, replace

```go
		Short: "Loom's PreToolUse hook: the git guard for flow's developers and drafter",
```

with

```go
		Short: "Loom's PreToolUse hook: the guard for flow's developers, drafter and manager",
```

and in `runFlowGuard`, replace

```go
	if mode == flow.Drafter {
		args = append(args, "--drafter")
	}
```

with

```go
	switch mode {
	case flow.Drafter:
		args = append(args, "--drafter")
	case flow.Manager:
		args = append(args, "--manager")
	}
```

- [ ] **Step 4: Run them to see them pass**

Run: `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
Expected: the unit tests `OK`, `OK: agent definitions passed (15 files)`, then `ok  	github.com/aidan-bailey/loom/flow` and `ok  	github.com/aidan-bailey/loom/internal/cli`.

- [ ] **Step 5: Commit**

```bash
git add -N flow/plugin/agents/manager.md
git commit -m "feat(flow,cli): add the flow:manager agent and have the guard hook run it in manager mode" -- flow/plugin/agents/manager.md flow/lib/guarded-agents.txt internal/cli/flow.go internal/cli/flow_test.go flow/embed_test.go
```

### Task 1.5: Record the agent and bring the docs that list or count the agents along

**Files:**
- Modify: `flow/PROVENANCE.md` (a `## manager` section between `## junior-dev` and `## plan-execution-supervisor`)
- Modify: `flow/plugin/docs/dispatch.md:1066-1076`, `:795-805`, `:999-1020`
- Modify: `flow/README.md:12`
- Modify: `flow/CLAUDE.md:3`
- Modify: `USAGE.md` (the flow paragraph's guard sentence, near line 1153, and the `flow guard` row, near line 1404)

- [ ] **Step 1: Edit the provenance**

In `flow/PROVENANCE.md`, replace

```markdown
## junior-dev

## plan-execution-supervisor
```

with

```markdown
## junior-dev

## manager

- 2026-11-25, a new agent at `model: fable`, `effort: low`, `maxTurns: 40`, `cacheTtl: 1h`, on the owner's instruction in the flow pipeline's design (`docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`, Decisions 4): the run engine's judge, which answers a parked question from the spec it is given or hands it to the owner, and may edit the plan file and no other (loom's git guard, mode `manager`). `cacheTtl: 1h` because a headless run's main thread would otherwise write its prompt cache at five minutes, and a run's questions can be most of an hour apart (the spec's §3). Evidence: the spec's design session; the first runs' records, read by `/flow:retro`, decide any change.

## plan-execution-supervisor
```

- [ ] **Step 2: Edit the dispatch guide**

In `flow/plugin/docs/dispatch.md`, replace

```markdown
`flow:senior-dev`, `flow:verifier` and `flow:junior-dev` set `1h`. The cost of `5m` is a cold
```

with

```markdown
`flow:senior-dev`, `flow:verifier`, `flow:junior-dev` and `flow:manager` set `1h`. The cost of `5m` is a cold
```

Replace

```markdown
guard must run on a `Bash|Write|Edit` matcher. Adding a genuinely new
```

with

```markdown
guard must run on a `Bash|Write|Edit` matcher; the `flow:manager`, listed with
mode `manager`, needs no shared-index rules either. Adding a genuinely new
```

Replace

```markdown
`lib/git_guard.py` on the call (`--drafter` for the drafter). It exits 2, which
```

with

```markdown
`lib/git_guard.py` on the call (`--drafter` for the drafter, `--manager` for the
manager). It exits 2, which
```

and replace

```markdown
Bash redirect could still write anywhere; the drafter's definition forbids it.
```

with

```markdown
Bash redirect could still write anywhere; the drafter's definition forbids it.

The `flow:manager`, the run engine's judge, runs under `--manager`: its Bash
calls are held to the same read-only git, and its Write and Edit only to the
file the environment variable `LOOM_FLOW_PLAN` names (the plan being run),
symlinks resolved, and to nothing when the variable is unset or empty. Anything
else it changed, a Bash redirect included, the engine finds in the worktree
afterwards.
```

- [ ] **Step 3: Edit the package docs**

In `flow/README.md`, replace

```markdown
| `plugin/agents/` | the 14 pinned agents: `drafter`,
```

with

```markdown
| `plugin/agents/` | the 15 pinned agents: `drafter`,
```

and replace

```markdown
`premise-check`, `recon`, `glance` |
```

with

```markdown
`premise-check`, `recon`, `glance`, `manager` |
```

In `flow/CLAUDE.md`, replace

```markdown
(`plugin/`: 14 pinned agents,
```

with

```markdown
(`plugin/`: 15 pinned agents,
```

In `USAGE.md`, anchoring on the text (other stories edit lines of this section, so its line numbers move), replace

```markdown
blocks the git commands that would sweep or rewrite the shared worktree for the developers and the drafter.
```

with

```markdown
blocks the git commands that would sweep or rewrite the shared worktree for the developers, holds the drafter to read-only git and to writes under its drafts directory, and holds the manager to read-only git and to writes to the plan file alone.
```

and replace

```markdown
| `flow guard` | Loom's PreToolUse hook: the git guard for flow's developers and drafter (reads the hook's JSON on stdin) |
```

with

```markdown
| `flow guard` | Loom's PreToolUse hook: the guard for flow's developers (no sweeping or history-rewriting git), drafter (read-only git, writes under its drafts directory) and manager (read-only git, writes to the plan file alone); reads the hook's JSON on stdin |
```

- [ ] **Step 4: Run the gates**

Run: `bash -c 'bash flow/lib/test.sh && CGO_ENABLED=0 go test ./flow/ && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/'`
Expected: `OK: agent definitions passed (15 files)` (the lint scans `plugin/docs` for banned words too), then both packages `ok`. Then `go run ./tools/claudemd` prints no failure for `flow/CLAUDE.md`.

- [ ] **Step 5: Commit**

```bash
git commit -m "docs(flow): record flow:manager's pins and the guard's manager mode" -- flow/PROVENANCE.md flow/plugin/docs/dispatch.md flow/README.md flow/CLAUDE.md USAGE.md
```

## Story 2: The judge step in the run engine

- **Developer:** intermediate-dev
- **Files:** `internal/flowrun/judge.go`, `internal/flowrun/judge_test.go`, `internal/flowrun/engine.go`, `internal/flowrun/engine_test.go`, `internal/flowrun/state.go`, `internal/flowrun/answers.go`, `internal/flowrun/answers_test.go`, `internal/flowrun/steps.go`, `internal/flowrun/steps_test.go`, `internal/flowrun/record.go`, `internal/flowrun/record_test.go`, `internal/flowrun/testdata/record.golden`, `internal/flowrun/README.md`, `internal/flowrun/CLAUDE.md`, `flow/plugin/docs/records.md`, `internal/cli/flow_run_fx.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_rejoin_test.go`
- **Interfaces:** exposes the `Question` fields, `FromManager`, `KindCommitFailed`, `State.AutoResumed`, `Managed`, `AnswerForm`, `Verdict`, `ParseVerdict`, `ManagerBrief`, `Committed`, the seven new `Effects` methods, `KindMgr` and the manager's step names and the record's line; uses the manager's report lines from Story 1
- **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/flowrun/ ./internal/cli/ ./internal/flowview/`
- **Review:** deep
- **Form:** full

`track.ask` asks the manager before it parks. For a `Managed` kind, on the main track of a run with a spec, with no memoised answer, the judge reads the spec's answers, runs `flow:manager` as a step named from the question's key (`mgrStep`), and reads its verdict: an `ANSWER:` becomes the question's answer from `FromManager` (recorded in the spec when it has an `AMEND:`); an `OWNER:`, an `ANSWER: stop`, a failed run and an unreadable report park the question with `Ask`, `Reading` and `Recommend` filled from what there is. After each step the engine reads what it left (`Dirty` and HEAD before and after), asks `tree-moved` when the step changed any path but the plan or moved HEAD, checks and commits a plan edit, and sends the manager a failure once (`earlier`) before it parks, the rejected plan edit saved by `DropPlanEdit` (idempotent by the contract, so a drop replayed after a crash keeps the diff). A question the engine asks inside another's judgement (`tree-moved`, `commit-failed`) is not counted again in the story's `Row.Escalated`. The engine clears `State.AutoResumed` on its first save after a step it dispatched ends. The owner's answer to a managed kind is appended to the spec and committed on the pass that reads it, and every spec or plan commit becomes the engine's head. `usage-limit` waits by policy for a known, new reset; `lane`, `tree-moved`, `commit-failed`, a lane track's question and every question of a run with no spec park for the owner with no manager call. The record counts answers by source. The judge names its manager step in `State.Agents` before it runs and the stub `Manager` starts no agent, so `loom flow run cancel` skips a last step with no record and `show` names the last recorded one (`agentRecorded`, Task 2.4). The seven new `Effects` methods get temporary stubs on `runFX` until Story 3 implements them. None of this code holds a landmine marker.

Existing tests keep their shape through three choices the tasks write down: `newState` keeps its spec, so the fake's default manager step ends with an `OWNER:` line that has no text (a question then parks exactly as it did, with empty `Ask`, `Reading` and `Recommend`); the fake's `Dirty`, `CheckPlan` and `Commit` do nothing unless a test scripts them; and `TestRun_AUsageLimit`'s far-reset cases are rewritten for the policy.

### Task 2.1: The names: question fields, kinds, answer sources, step kind

**Files:**
- Modify: `internal/flowrun/state.go:3-4`, `:132-142`, `:208-217`, `:60-63`
- Modify: `internal/flowrun/answers.go:9-61`, `:100-101`
- Modify: `internal/flowrun/steps.go:10-100`
- Test: `internal/flowrun/answers_test.go`
- Test: `internal/flowrun/steps_test.go`

- [ ] **Step 1: Write the failing tests**

In `internal/flowrun/answers_test.go`, replace this line in `TestStateAnswer_RecordsWhereTheAnswerCameFrom`:

```go
	assert.Error(t, st.Answer("Blue.", "m", "manager", ""), "only spec or owner")
```

with:

```go
	assert.Error(t, st.Answer("Blue.", "m", "someone", ""), "only spec, owner or manager")
```

Append to the end of `internal/flowrun/answers_test.go`:

```go
func TestStateAnswer_AcceptsTheManager(t *testing.T) {
	st := &State{Status: Parked, Question: &Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}}
	assert.NoError(t, st.Answer("Blue.", "", FromManager, ""))
	if assert.Len(t, st.Answers, 1) {
		assert.Equal(t, FromManager, st.Answers[0].From)
	}
	assert.Empty(t, st.Managers, "the engine's judge is no session")
	assert.Equal(t, Running, st.Status)
}

func TestCheckAnswer_CommitFailed(t *testing.T) {
	for answer, ok := range map[string]bool{"retry": true, "stop": true, "continue": false, "accept": false, "Fix the hook.": false} {
		_, err := CheckAnswer(KindCommitFailed, answer)
		assert.Equal(t, ok, err == nil, answer)
	}
	assert.Equal(t, "retry or stop", Takes(KindCommitFailed))
}

func TestAnswerForm(t *testing.T) {
	words, text := AnswerForm(KindGateFailure)
	assert.Equal(t, []string{WordRetry, WordAccept, WordStop}, words, "in the order takes lists them")
	assert.True(t, text)
	words, text = AnswerForm(KindTreeMoved)
	assert.Equal(t, []string{WordContinue, WordStop}, words)
	assert.False(t, text)
	words, text = AnswerForm(KindNeedsContext)
	assert.Empty(t, words)
	assert.True(t, text)
	words, text = AnswerForm(KindCommitFailed)
	assert.Equal(t, []string{WordRetry, WordStop}, words)
	assert.False(t, text)
	words, text = AnswerForm("nope")
	assert.Nil(t, words)
	assert.True(t, text, "an unknown kind takes text")
	words, _ = AnswerForm(KindGateFailure)
	words[0] = "changed"
	again, _ := AnswerForm(KindGateFailure)
	assert.Equal(t, WordRetry, again[0], "the words are a copy")
}

func TestManaged(t *testing.T) {
	for _, kind := range []string{KindNeedsContext, KindBlocked, KindDesignFinding, KindPremiseDesign, KindUnresolved, KindGateFailure, KindAgentFailed, KindDocsStrayed} {
		assert.True(t, Managed(kind), kind)
	}
	for _, kind := range []string{KindTreeMoved, KindUsageLimit, KindLane, KindCommitFailed, "nope"} {
		assert.False(t, Managed(kind), kind)
	}
}
```

Append to the end of `internal/flowrun/steps_test.go`:

```go
func TestStepOf_ManagersSteps(t *testing.T) {
	stories := []Story{{ID: "1"}, {ID: "2-b"}}
	for _, c := range []struct {
		name string
		want Step
	}{
		{"r-s1-mgr-1a2b3c4d-1", Step{Story: "1", Kind: KindMgr, K: 1}},
		{"r-s2-b-mgr-0f0f0f0f-12", Step{Story: "2-b", Kind: KindMgr, K: 12}},
		{"r-final-mgr-1a2b3c4d-2", Step{Final: true, Kind: KindMgr, K: 2}},
		{"r-mgr-ffffffff-1", Step{Kind: KindMgr, K: 1}},
	} {
		got, ok := StepOf("r", c.name, stories)
		assert.True(t, ok, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
	for _, name := range []string{"r-s1-mgr-1a2b3c4-1", "r-s1-mgr-1a2b3c4d-0", "r-s1-mgr-1A2B3C4D-1", "r-s1-mgr-1a2b3c4d", "r-s3-mgr-1a2b3c4d-1", "r-mgr-1a2b3c4d", "r-final-mgr1"} {
		_, ok := StepOf("r", name, stories)
		assert.False(t, ok, name)
	}
}

func TestQuestionStep_AManagersQuestions(t *testing.T) {
	stories := []Story{{ID: "1"}, {ID: "3"}}
	for _, c := range []struct {
		q    Question
		want Step
	}{
		{Question{Key: "tree:r-s1-mgr-1a2b3c4d-1", Story: "1"}, Step{Story: "1", Kind: KindMgr, K: 1}},
		{Question{Key: "commit:spec:ctx:r-s1-dev1:1:1", Story: "1"}, Step{Story: "1", Kind: KindDev, K: 1}},
		{Question{Key: "commit:plan:premise-design:2"}, Step{Kind: KindPremise}},
		{Question{Key: "commit:plan:design:final:1", Story: "final"}, Step{Final: true, Kind: KindReview}},
	} {
		got, ok := QuestionStep("r", c.q, stories)
		assert.True(t, ok, c.q.Key)
		assert.Equal(t, c.want, got, c.q.Key)
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestStateAnswer|TestCheckAnswer|TestAnswerForm|TestManaged|TestStepOf_Managers|TestQuestionStep'`

Expected: the build fails with `undefined: FromManager`, `undefined: KindCommitFailed`, `undefined: AnswerForm`, `undefined: Managed` and `undefined: KindMgr`, then `FAIL github.com/aidan-bailey/loom/internal/flowrun [build failed]`.

- [ ] **Step 3: Implement**

`internal/flowrun/state.go`, the package comment: the engine no longer parks on every judgement. Replace:

```go
// and parks on every judgement for the manager. It replays: every step has a
```

with:

```go
// and asks the headless manager each judgement before it parks the run, for
// the owner alone. It replays: every step has a
```

`internal/flowrun/state.go`, the `Question` struct: after the `At` field, add the three fields. Replace:

```go
	At string `json:"at,omitempty"`
}
```

with:

```go
	At string `json:"at,omitempty"`

	// Ask, Reading and Recommend are what the manager made of the question
	// when it handed it to the owner (spec §4): the question as the owner
	// should read it, what the spec says on it, and the answer it would give.
	// Empty when the manager was not asked, or said nothing.
	Ask       string `json:"ask,omitempty"`
	Reading   string `json:"reading,omitempty"`
	Recommend string `json:"recommend,omitempty"`
}
```

`internal/flowrun/state.go`, the `State` struct: after the `Why` field and before the `// Rebuilt on every pass` comment, add `AutoResumed` (a field without a comment, so gofmt's alignment of the block holds). Replace:

```go
	Why         string                     `json:"why,omitempty"`
	// Rebuilt on every pass (planning amendment 2).
```

with:

```go
	Why         string                     `json:"why,omitempty"`
	AutoResumed bool                       `json:"auto_resumed,omitempty"`
	// Rebuilt on every pass (planning amendment 2).
```

(`AutoResumed` is set by `loom flow run resume --auto`, Story 3: the daemon resumed the run's lost engine once. Run `gofmt -l internal/flowrun/` after the edit; if it lists `state.go`, `gofmt -w internal/flowrun/state.go` fixes the alignment of this block only.)

`internal/flowrun/state.go`, `State.Answer`. Replace:

```go
// with where it came from (FromSpec or FromOwner) and the HEAD the run
```

with:

```go
// with where it came from (FromSpec, FromOwner or FromManager) and the HEAD the run
```

and replace:

```go
	if from != FromSpec && from != FromOwner {
		return fmt.Errorf("an answer comes from %q or %q, not %q", FromSpec, FromOwner, from)
	}
```

with:

```go
	if from != FromSpec && from != FromOwner && from != FromManager {
		return fmt.Errorf("an answer comes from %q, %q or %q, not %q", FromSpec, FromOwner, FromManager, from)
	}
```

(`FromManager` itself is defined with the verdict, Task 2.2.)

`internal/flowrun/answers.go`: add the kind. Replace:

```go
	KindDocsStrayed   = "docs-strayed"
```

with:

```go
	KindDocsStrayed   = "docs-strayed"
	// KindCommitFailed is a spec or plan commit a hook refused (the judge
	// step, spec §5); it takes retry or stop, and goes straight to the owner.
	KindCommitFailed = "commit-failed"
```

and add its entry to `takes`. Replace:

```go
	KindLane:          {[]string{WordRetry, WordRedo, WordStop}, false},
}
```

with:

```go
	KindLane:          {[]string{WordRetry, WordRedo, WordStop}, false},
	KindCommitFailed:  {[]string{WordRetry, WordStop}, false},
}
```

and append, after `Takes`, replacing its last two lines:

```go
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}
```

with:

```go
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}

// AnswerForm is what an answer to kind may be: the words, in the order takes
// lists them, and whether it takes free text, for a client that draws the
// form (a button a word, a field for text). An unknown kind takes text.
func AnswerForm(kind string) (words []string, text bool) {
	t, ok := takes[kind]
	if !ok {
		return nil, true
	}
	return slices.Clone(t.words), t.text
}

// managed is the kinds the manager is asked first (spec §6). usage-limit is
// answered by policy; lane, tree-moved and commit-failed need hands in the
// worktree or are the owner's alone.
var managed = []string{KindNeedsContext, KindBlocked, KindDesignFinding, KindPremiseDesign, KindUnresolved, KindGateFailure, KindAgentFailed, KindDocsStrayed}

// Managed reports whether the manager is asked about a question of kind
// before it parks for the owner.
func Managed(kind string) bool { return slices.Contains(managed, kind) }
```

`internal/flowrun/steps.go`: the step kind. Replace:

```go
	KindDocs    = "docs"
)
```

with:

```go
	KindDocs    = "docs"
	KindMgr     = "mgr"
)
```

the attempt pattern. After:

```go
var premiseAttempt = regexp.MustCompile(`^premise([1-9][0-9]*)$`)
```

add:

```go
// mgrAttempt is a manager step's tail: mgr, the first 8 hex digits of its
// question key's SHA-256 and the attempt from 1 (the judge's mgrStep).
var mgrAttempt = regexp.MustCompile(`^mgr-[0-9a-f]{8}-([1-9][0-9]*)$`)
```

and `StepOf` reads the three shapes. Replace:

```go
	if m := premiseAttempt.FindStringSubmatch(rest); m != nil {
		n, _ := strconv.Atoi(m[1])
		return Step{Kind: KindPremise, K: n}, true
	}
	if tail, ok := strings.CutPrefix(rest, finalStory+"-"); ok {
		m := attempt.FindStringSubmatch(tail)
```

with:

```go
	if m := premiseAttempt.FindStringSubmatch(rest); m != nil {
		n, _ := strconv.Atoi(m[1])
		return Step{Kind: KindPremise, K: n}, true
	}
	if m := mgrAttempt.FindStringSubmatch(rest); m != nil { // a question before any story: the premises'
		n, _ := strconv.Atoi(m[1])
		return Step{Kind: KindMgr, K: n}, true
	}
	if tail, ok := strings.CutPrefix(rest, finalStory+"-"); ok {
		if m := mgrAttempt.FindStringSubmatch(tail); m != nil {
			n, _ := strconv.Atoi(m[1])
			return Step{Final: true, Kind: KindMgr, K: n}, true
		}
		m := attempt.FindStringSubmatch(tail)
```

and in the story loop, replace:

```go
		if m := attempt.FindStringSubmatch(tail); m != nil {
			n, _ := strconv.Atoi(m[2])
			return Step{Story: id, Kind: m[1], K: n}, true
		}
```

with:

```go
		if m := mgrAttempt.FindStringSubmatch(tail); m != nil {
			n, _ := strconv.Atoi(m[1])
			return Step{Story: id, Kind: KindMgr, K: n}, true
		}
		if m := attempt.FindStringSubmatch(tail); m != nil {
			n, _ := strconv.Atoi(m[2])
			return Step{Story: id, Kind: m[1], K: n}, true
		}
```

and `QuestionStep` reads a `commit-failed` key. Replace:

```go
	case "premise-design":
		return Step{Kind: KindPremise}, true
	}
```

with:

```go
	case "commit":
		// commit:<spec|plan>:<the judged question's key>:<n>: the step of the
		// question whose answer the commit was recording.
		_, inner, _ := strings.Cut(rest, ":")
		if i := strings.LastIndex(inner, ":"); i >= 0 {
			inner = inner[:i]
		}
		return QuestionStep(run, Question{Key: inner, Story: q.Story}, stories)
	case "premise-design":
		return Step{Kind: KindPremise}, true
	}
```

Also update the doc comment of `QuestionStep` by replacing its line `// blocked:, gates:, strays:, limit:) is that attempt; a review's question (design:,` with `// blocked:, gates:, strays:, limit:, and a manager step's tree:) is that attempt; a review's question (design:,`.

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestStateAnswer|TestCheckAnswer|TestAnswerForm|TestManaged|TestStepOf|TestQuestionStep|TestTakes'`

Expected: `ok  github.com/aidan-bailey/loom/internal/flowrun`.

Then the whole package, which must still pass with nothing else changed: `CGO_ENABLED=0 go test ./internal/flowrun/` prints `ok`.

Fails without: TestStateAnswer_AcceptsTheManager: the `from != FromManager` term removed from `State.Answer`. TestCheckAnswer_CommitFailed: the `KindCommitFailed` entry removed from `takes` (an unknown kind). TestAnswerForm: the `slices.Clone` replaced by returning `t.words` (the mutation reaches `takes`), or the unknown-kind branch returning `nil, false`. TestManaged: `KindCommitFailed` or `KindUsageLimit` added to `managed`, or `KindDocsStrayed` dropped. TestStepOf_ManagersSteps: any of the three `mgrAttempt` branches removed in `StepOf`, or the pattern's `{8}` loosened. TestQuestionStep_AManagersQuestions: the `case "commit"` removed, or its `LastIndex` cut dropped (the attempt number then lands in the inner key).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun): add the judge's names: question fields, commit-failed, manager answers, mgr steps" -- internal/flowrun/state.go internal/flowrun/answers.go internal/flowrun/steps.go internal/flowrun/answers_test.go internal/flowrun/steps_test.go
```

### Task 2.2: The verdict, the brief and the commit result

**Files:**
- Create: `internal/flowrun/judge.go`
- Create: `internal/flowrun/judge_test.go`

- [ ] **Step 1: Write the failing tests**

Create `internal/flowrun/judge_test.go`:

```go
package flowrun

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseVerdict(t *testing.T) {
	for _, c := range []struct {
		name, report string
		want         Verdict
		err          string
	}{
		{"an answer", "ANSWER: blue\nSTATUS: DONE", Verdict{Answer: "blue"}, ""},
		{"an answer with its amendment, in bold", "Thinking it over.\n**ANSWER:** accept\nAMEND: The tint is accepted.\nSTATUS: DONE", Verdict{Answer: "accept", Amend: "The tint is accepted."}, ""},
		{"an owner question", "OWNER: Which tint is it?\nREADING: The spec says blue once and teal once.\nRECOMMEND: blue\nSTATUS: DONE",
			Verdict{Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue"}, ""},
		{"an owner line with no text still hands the question over", "OWNER:\nSTATUS: DONE", Verdict{}, ""},
		{"neither", "I think it is blue.\nSTATUS: DONE", Verdict{}, "neither an ANSWER: nor an OWNER: line"},
		{"both", "ANSWER: blue\nOWNER: Which tint?\nSTATUS: DONE", Verdict{}, "both an ANSWER: and an OWNER: line"},
		{"an empty answer", "ANSWER:\nSTATUS: DONE", Verdict{}, "its ANSWER: line is empty"},
		{"two answers", "ANSWER: blue\nANSWER: teal\nSTATUS: DONE", Verdict{}, "more than one ANSWER: line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseVerdict(c.report)
			if c.err != "" {
				assert.ErrorContains(t, err, c.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestManagerBrief(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	q := Question{Key: "gates:r-s1-gates1", Kind: KindGateFailure, Story: "1", Text: "go vet fails", Paths: []string{"/logs/vet.log"}}
	brief := ManagerBrief(st, q, "- ctx:r-s1-dev1:1 (needs-context, Story 1): Which? -- manager: Blue.", "")
	for _, want := range []string{
		"the run r", "The plan is p.md", "- ctx:r-s1-dev1:1 (needs-context, Story 1): Which? -- manager: Blue.",
		"Kind: gate-failure", "Story: 1", "Question key: gates:r-s1-gates1", "- /logs/vet.log", "Its answer takes: a decision, retry, accept or stop.",
		"go vet fails", "`ANSWER: <the decision>`", "`OWNER: <the question", "Never answer `stop`", "STATUS: DONE",
	} {
		assert.Contains(t, brief, want)
	}
	assert.NotContains(t, brief, "Your last attempt failed")

	none := ManagerBrief(st, Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}, "  \n", "")
	assert.Contains(t, none, "None yet.")
	assert.NotContains(t, none, "Story:", "a question with no story names none")
	assert.NotContains(t, none, "Paths it names")

	again := ManagerBrief(st, q, "", "check-plan fails on the plan:\nFAIL: Story 1 has no Verify line")
	assert.Contains(t, again, "## Your last attempt failed\n\ncheck-plan fails on the plan:\nFAIL: Story 1 has no Verify line\n")
}
```

Fails without: TestParseVerdict: the `answers+owners == 0` case removed (a report with neither passes as an empty verdict); the `answers > 0 && owners > 0` case removed; the empty-answer case removed; the `answers > 1` case removed; `TagLine` replaced by a plain `strings.HasPrefix` (the bold `**ANSWER:**` line is missed). TestManagerBrief: the answers section, the question key line or the `earlier` section dropped from `ManagerBrief`.

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestParseVerdict|TestManagerBrief'`

Expected: the build fails with `undefined: Verdict`, `undefined: ParseVerdict` and `undefined: ManagerBrief`, then `FAIL ... [build failed]`.

- [ ] **Step 3: Implement**

Create `internal/flowrun/judge.go`:

```go
package flowrun

import (
	"errors"
	"fmt"
	"strings"
)

// FromManager is an answer the engine's judge took from flow:manager's
// ANSWER: line, or from a policy (usage-limit's wait): no session answered
// it. The record counts answers by source (spec §8).
const FromManager = "manager"

// Verdict is a manager report's lines (spec §4): an ANSWER: with its
// optional AMEND: (the text that records it in the spec), or an OWNER: with
// its READING: (what the spec says on it) and RECOMMEND: (the answer the
// manager would give). The engine builds a verdict with neither Answer nor
// Ask for a manager run that failed or reported nothing it can read, with
// Reading saying why: it hands the question to the owner too.
type Verdict struct {
	Answer    string
	Amend     string
	Ask       string
	Reading   string
	Recommend string
}

// ParseVerdict reads report's ANSWER:, AMEND:, OWNER:, READING: and
// RECOMMEND: lines, each through TagLine. A report with neither an ANSWER:
// nor an OWNER: line, with both, with an empty or a second ANSWER: line, is
// an error: the engine never guesses a decision. An OWNER: line with no
// text is still an OWNER: (the question's own text is then the card's).
func ParseVerdict(report string) (Verdict, error) {
	var v Verdict
	answers, owners := 0, 0
	for _, line := range strings.Split(report, "\n") {
		if t, ok := TagLine(line, "ANSWER:"); ok {
			answers++
			v.Answer = t
		} else if t, ok := TagLine(line, "AMEND:"); ok {
			v.Amend = t
		} else if t, ok := TagLine(line, "OWNER:"); ok {
			owners++
			v.Ask = t
		} else if t, ok := TagLine(line, "READING:"); ok {
			v.Reading = t
		} else if t, ok := TagLine(line, "RECOMMEND:"); ok {
			v.Recommend = t
		}
	}
	switch {
	case answers+owners == 0:
		return Verdict{}, errors.New("its report has neither an ANSWER: nor an OWNER: line")
	case answers > 0 && owners > 0:
		return Verdict{}, errors.New("its report has both an ANSWER: and an OWNER: line")
	case answers > 1:
		return Verdict{}, errors.New("its report has more than one ANSWER: line")
	case answers == 1 && v.Answer == "":
		return Verdict{}, errors.New("its ANSWER: line is empty")
	}
	return v, nil
}

// Committed is a commit the engine asked for: its head, or, when a hook
// refused it, the tail of the hook's output (capped by the effect; never
// assume it is the whole output) and no head.
type Committed struct {
	Head    string
	Refused string
}

// ManagerBrief is the brief of a manager step for question q (spec §4). The
// spec itself is the agent's cached system prompt, so the brief holds the
// answers recorded since (answers: the spec's `## Answers` text), the
// question with the form its answer takes, and how to report. earlier is
// the failure a second attempt is told of, or "".
func ManagerBrief(st *State, q Question, answers string, earlier string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Judge one question of the run %s, as the manager. The spec is in your system prompt, as it stood at the run's base commit; the answers recorded since are below. The plan is %s: it is the one file you may edit, and you never commit.\n\n", st.ID, st.Plan)
	b.WriteString("## Answers so far\n\n")
	if a := strings.TrimSpace(answers); a != "" {
		b.WriteString(a + "\n")
	} else {
		b.WriteString("None yet.\n")
	}
	b.WriteString("\n## The question\n\n")
	fmt.Fprintf(&b, "Kind: %s\n", q.Kind)
	if q.Story != "" {
		fmt.Fprintf(&b, "Story: %s\n", q.Story)
	}
	fmt.Fprintf(&b, "Question key: %s\n", q.Key)
	if len(q.Paths) > 0 {
		b.WriteString("Paths it names, which you may read:\n")
		for _, p := range q.Paths {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	fmt.Fprintf(&b, "Its answer takes: %s.\n\n%s\n", Takes(q.Kind), q.Text)
	b.WriteString("\n## Your report\n\nAnswer in the form the question takes with `ANSWER: <the decision>`, and add `AMEND: <the text that records it in the spec>` when the spec should keep it; or hand the question to the owner with `OWNER: <the question, as the owner should read it>`, `READING: <what the spec says on it>` and `RECOMMEND: <the answer you would give>`. Never answer `stop`: that is the owner's. Each value is one line. End with `STATUS: DONE`.\n")
	if e := strings.TrimSpace(earlier); e != "" {
		fmt.Fprintf(&b, "\n## Your last attempt failed\n\n%s\n\nFix it, or hand the question to the owner.\n", e)
	}
	return b.String()
}
```

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestParseVerdict|TestManagerBrief'`

Expected: `ok  github.com/aidan-bailey/loom/internal/flowrun`.

- [ ] **Step 5: Commit**

```bash
git add -N internal/flowrun/judge.go internal/flowrun/judge_test.go
git commit -m "feat(flowrun): parse the manager's verdict and build its brief" -- internal/flowrun/judge.go internal/flowrun/judge_test.go
```

### Task 2.3: The seven effects, the fake's and the temporary stubs on `runFX`

**Files:**
- Modify: `internal/flowrun/engine.go:111-115`
- Modify: `internal/flowrun/engine_test.go:23-81`, `:237-244`, `:326-336`
- Modify: `internal/cli/flow_run_fx.go:540-542`
- Test: `internal/flowrun/judge_test.go`

- [ ] **Step 1: Write the failing test**

Append to `internal/flowrun/judge_test.go`:

```go
// The judge's seven effects reach the fake through Effects, and the fake
// behaves as the real ones are specified to: Commit of a path with nothing
// to commit gives the current HEAD, a commit moves it, and AmendSpec adds an
// entry once.
func TestEffects_TheJudgesEffectsReachTheFake(t *testing.T) {
	f := newFake()
	var fx Effects = f
	r, err := fx.Manager("r-s1-mgr-00000000-1", "Question key: k\n")
	assert.NoError(t, err)
	assert.Equal(t, "OWNER:\nSTATUS: DONE", r.Text, "by default the manager hands the question to the owner")
	assert.Equal(t, "/reports/r-s1-mgr-00000000-1", r.Path)

	c, err := fx.Commit("p.md", "docs(flow): x")
	assert.NoError(t, err)
	assert.Equal(t, Committed{Head: "h0"}, c, "nothing to commit gives the current HEAD")
	assert.NoError(t, fx.AmendSpec("- k (needs-context): Q? -- manager: A."))
	assert.NoError(t, fx.AmendSpec("- k (needs-context): Q? -- manager: A."))
	text, err := fx.Answers()
	assert.NoError(t, err)
	assert.Equal(t, "- k (needs-context): Q? -- manager: A.", text, "an entry is added once")
	dirty, err := fx.Dirty()
	assert.NoError(t, err)
	assert.Equal(t, []string{"s.md"}, dirty)
	c, err = fx.Commit("s.md", "docs(flow): y")
	assert.NoError(t, err)
	assert.Equal(t, Committed{Head: "h1"}, c)
	dirty, _ = fx.Dirty()
	assert.Empty(t, dirty)
	f.refuse["p.md"] = 1
	f.paths = []string{"p.md"}
	c, _ = fx.Commit("p.md", "docs(flow): z")
	assert.Equal(t, Committed{Refused: "hook: no"}, c)
	saved, err := fx.DropPlanEdit("r-s1-mgr-00000000-2")
	assert.NoError(t, err)
	assert.Equal(t, "/drops/r-s1-mgr-00000000-2/rejected-plan.diff", saved)
	assert.NotEmpty(t, f.diffs["r-s1-mgr-00000000-2"], "the dropped edit is saved")
	again, err := fx.DropPlanEdit("r-s1-mgr-00000000-2")
	assert.NoError(t, err)
	assert.Equal(t, saved, again, "a drop replayed after a crash gives the same path")
	assert.NotEmpty(t, f.diffs["r-s1-mgr-00000000-2"], "and keeps the diff: the plan is already back at HEAD")
	fresh, err := fx.DropPlanEdit("r-s1-mgr-00000000-3")
	assert.NoError(t, err)
	assert.Equal(t, "/drops/r-s1-mgr-00000000-3/rejected-plan.diff", fresh)
	assert.Empty(t, f.diffs["r-s1-mgr-00000000-3"], "a clean plan with no diff yet writes an empty one")
	f.paths = []string{"main.go"}
	clean, err := fx.Clean("")
	assert.NoError(t, err)
	assert.False(t, clean, "a worktree with changed files is not clean")
	f.paths = nil
	stories, fails, err := fx.CheckPlan()
	assert.NoError(t, err)
	assert.Empty(t, fails)
	assert.Nil(t, stories, "no state saved yet")
}
```

Fails without: TestEffects_TheJudgesEffectsReachTheFake: any one of the seven methods missing from `Effects` (the call through `fx` does not build), `Commit` returning a new head for a path that is not dirty, `AmendSpec` appending an entry it already holds, the fake's `DropPlanEdit` overwriting a kept diff with an empty one (the replayed drop's assertion), or the fake's `Clean` ignoring `f.paths`.

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run TestEffects_TheJudgesEffectsReachTheFake`

Expected: the build fails with `f.refuse undefined`, `fx.Manager undefined (type Effects has no field or method Manager)`, and the same for `Commit`, `AmendSpec`, `Answers`, `Dirty`, `DropPlanEdit` and `CheckPlan`.

- [ ] **Step 3: Implement**

`internal/flowrun/engine.go`: add the seven methods to `Effects`. Replace:

```go
	OnlyPlanCommits(base, head string) (bool, error)
	Save(st *State) error
}
```

with:

```go
	OnlyPlanCommits(base, head string) (bool, error)
	// Manager starts or follows the flow:manager agent run name in the
	// session's worktree with brief (the judge step, spec §4). The judge
	// appends name to State.Agents and saves before it calls Manager, so a
	// cancel, the record and the board see the run; there is no tree check.
	Manager(name, brief string) (Report, error)
	// Answers is the text under the spec's `## Answers` heading, or "" when
	// it has none.
	Answers() (string, error)
	// AmendSpec appends entry on a line of its own under the spec's
	// `## Answers` heading, adding the heading at the file's end when it is
	// missing, and changes nothing when the section already holds entry as a
	// whole line.
	AmendSpec(entry string) error
	// Dirty is the repo-relative paths `git status --porcelain=v1 -z
	// --untracked-files=all` lists in the session's worktree, both paths of a
	// rename or a copy.
	Dirty() ([]string, error)
	// DropPlanEdit writes the plan's uncommitted diff against HEAD to
	// <agents dir>/<name>/rejected-plan.diff, name a manager step's, restores
	// the plan file to HEAD, and is the diff's path.
	DropPlanEdit(name string) (saved string, err error)
	// CheckPlan is check-plan's stories for the run's plan, and its FAIL
	// lines when it fails.
	CheckPlan() (stories []Story, fails string, err error)
	// Commit commits the repo-relative path (State.Plan or State.Spec) alone
	// by pathspec with subject, never with --no-verify. A path with nothing
	// to commit gives Committed{Head: the current HEAD} and no error, so a
	// replayed commit is idempotent.
	Commit(path string, subject string) (Committed, error)
	Save(st *State) error
}
```

`internal/flowrun/engine_test.go`, the fake's fields. Replace:

```go
	hold       map[string]chan struct{} // an Agent call waits on it before it returns
	entered    map[string]chan struct{} // closed when that Agent call begins
	mu         sync.Mutex
}
```

with:

```go
	hold       map[string]chan struct{} // an Agent call waits on it before it returns
	entered    map[string]chan struct{} // closed when that Agent call begins
	mu         sync.Mutex

	// The judge's effects (spec §4, §5). mgrScript is a manager step's
	// reports by the question key it is asked, one per attempt; a key it
	// lacks ends OWNER with no text, so a question parks as it did before
	// the judge.
	mgrScript map[string][]Report
	// touch is the paths a manager step leaves changed, by "<key>:<attempt>".
	touch map[string][]string
	// managers is every Manager call's step name, a follow included.
	managers []string
	// mgrBriefs is the brief of each step's first call.
	mgrBriefs map[string]string
	// paths is what Dirty lists: the worktree's changed files.
	paths []string
	// specLines is the spec's `## Answers` entries.
	specLines []string
	// committed and subjects are each commit Commit made, its path and subject.
	committed []string
	subjects  []string
	// refuse is the refusals a path's Commit gives before it succeeds.
	refuse map[string]int
	// checkFails is the FAIL texts CheckPlan gives, one a call; fresh the
	// stories it reads (the saved state's when nil); checks its calls.
	checkFails []string
	fresh      []Story
	checks     int
	// checkFail, when set, is the FAIL text CheckPlan gives on every call
	// (a restart replays calls, so a count of failures would drift).
	checkFail string
	// dropped is the manager steps DropPlanEdit was called for, and diffs the
	// rejected-plan.diff each wrote, by step name.
	dropped []string
	diffs   map[string]string
	// mgrCommits is the manager steps that commit in the worktree, by
	// "<key>:<attempt>": HEAD moves under the engine.
	mgrCommits map[string]bool
}
```

and the constructor. Replace:

```go
		hold: map[string]chan struct{}{}, entered: map[string]chan struct{}{}}
}
```

with:

```go
		hold: map[string]chan struct{}{}, entered: map[string]chan struct{}{},
		mgrScript: map[string][]Report{}, touch: map[string][]string{}, mgrBriefs: map[string]string{}, refuse: map[string]int{},
		diffs: map[string]string{}, mgrCommits: map[string]bool{}}
}
```

and the fake's methods. Replace:

```go
// laned is s marked as a laned story.
```

with:

```go
// Manager is the scripted manager step. Its brief names the question
// ("Question key: <key>"), and the step's attempt is its name's last number.
func (f *fakeFX) Manager(name, brief string) (Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.managers = append(f.managers, name)
	key := ""
	for _, l := range strings.Split(brief, "\n") {
		if v, ok := strings.CutPrefix(l, "Question key: "); ok {
			key = v
		}
	}
	n, _ := strconv.Atoi(name[strings.LastIndex(name, "-")+1:])
	if _, seen := f.mgrBriefs[name]; !seen {
		f.mgrBriefs[name] = brief
		for _, p := range f.touch[fmt.Sprintf("%s:%d", key, n)] {
			f.touchPath(p)
		}
		if f.mgrCommits[fmt.Sprintf("%s:%d", key, n)] {
			f.head++
		}
	}
	r := Report{Status: "DONE", Text: "OWNER:\nSTATUS: DONE"}
	if rs := f.mgrScript[key]; n-1 < len(rs) {
		r = rs[n-1]
	}
	if r.Path == "" {
		r.Path = "/reports/" + name
	}
	return r, nil
}

// touchPath marks p changed in the worktree; f.mu is held.
func (f *fakeFX) touchPath(p string) {
	if !slices.Contains(f.paths, p) {
		f.paths = append(f.paths, p)
	}
}

// managerRuns is the manager steps Manager was called for, each once.
func (f *fakeFX) managerRuns() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range f.managers {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func (f *fakeFX) Answers() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.specLines, "\n"), nil
}

// AmendSpec adds entry once, and leaves the spec file changed.
func (f *fakeFX) AmendSpec(entry string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.specLines, entry) {
		f.specLines = append(f.specLines, entry)
		f.touchPath("s.md")
	}
	return nil
}

func (f *fakeFX) Dirty() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths), nil
}

// DropPlanEdit is as the Effects contract says: it writes the plan's diff and
// restores the plan, and a plan with no uncommitted change keeps a diff that
// is there (a replay after a crash), writing an empty one only when there is
// none.
func (f *fakeFX) DropPlanEdit(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = append(f.dropped, name)
	edited := slices.Contains(f.paths, "p.md")
	if _, kept := f.diffs[name]; edited || !kept {
		diff := ""
		if edited {
			diff = "the manager's edit of p.md, rejected in " + name
		}
		f.diffs[name] = diff
	}
	f.paths = slices.DeleteFunc(f.paths, func(p string) bool { return p == "p.md" })
	return "/drops/" + name + "/rejected-plan.diff", nil
}

func (f *fakeFX) CheckPlan() ([]Story, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	switch {
	case len(f.checkFails) > 0:
		fails := f.checkFails[0]
		f.checkFails = f.checkFails[1:]
		return nil, fails, nil
	case f.checkFail != "":
		return nil, f.checkFail, nil
	case f.fresh != nil:
		return slices.Clone(f.fresh), "", nil
	case f.saved != nil:
		return clone(f.saved).Stories, "", nil
	}
	return nil, "", nil
}

// Commit commits path while it is changed: a refusal a test scripted, else a
// new head. A path with nothing to commit gives the current head.
func (f *fakeFX) Commit(path, subject string) (Committed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.paths, path) {
		return Committed{Head: "h" + strconv.Itoa(f.head)}, nil
	}
	if f.refuse[path] > 0 {
		f.refuse[path]--
		return Committed{Refused: "hook: no"}, nil
	}
	f.paths = slices.DeleteFunc(f.paths, func(p string) bool { return p == path })
	f.head++
	f.committed = append(f.committed, path)
	f.subjects = append(f.subjects, subject)
	return Committed{Head: "h" + strconv.Itoa(f.head)}, nil
}

// laned is s marked as a laned story.
```

and the fake's `Clean`, which sees the changed files the judge's effects leave too (the real one reads `git status`; a fake that ignores them lets a fresh dispatch pass over a tree the engine would park on). Replace:

```go
		return !l.dirty, nil
	}
	return !f.dirty, nil
}
```

with:

```go
		return !l.dirty, nil
	}
	return !f.dirty && len(f.paths) == 0, nil
}
```

`internal/cli/flow_run_fx.go`: the temporary stubs. Replace:

```go
func (fx *runFX) OnlyPlanCommits(base, head string) (bool, error) {
	return onlyPlanCommits(fx.git, fx.plan, fx.spec, base, head)
}
```

with:

```go
func (fx *runFX) OnlyPlanCommits(base, head string) (bool, error) {
	return onlyPlanCommits(fx.git, fx.plan, fx.spec, base, head)
}

// The judge's effects, as temporary stubs (Story 2 of part 1): Story 3's
// task that implements them on runFX replaces every one. The stub manager
// hands each question to the owner, as the engine did before the judge, so
// no run behaves differently until Story 3.

// Manager is a temporary stub: it ends at once with an OWNER: line that has
// no text.
func (fx *runFX) Manager(name, brief string) (flowrun.Report, error) {
	return flowrun.Report{Status: "DONE", Text: "OWNER:\nSTATUS: DONE"}, nil
}

// Answers is a temporary stub: the spec holds no answers.
func (fx *runFX) Answers() (string, error) { return "", nil }

// AmendSpec is a temporary stub: it records nothing.
func (fx *runFX) AmendSpec(entry string) error { return nil }

// Dirty is a temporary stub: the worktree shows no change.
func (fx *runFX) Dirty() ([]string, error) { return nil, nil }

// DropPlanEdit is a temporary stub: it drops nothing.
func (fx *runFX) DropPlanEdit(name string) (string, error) { return "", nil }

// CheckPlan is a temporary stub: the run's own stories, from its saved
// state, which the engine's Restory then finds unchanged.
func (fx *runFX) CheckPlan() ([]flowrun.Story, string, error) {
	st, err := flowrun.Load(fx.statePath)
	if err != nil {
		return nil, "", err
	}
	return st.Stories, "", nil
}

// Commit is a temporary stub: it commits nothing, and has no head to give.
func (fx *runFX) Commit(path, subject string) (flowrun.Committed, error) {
	return flowrun.Committed{}, nil
}
```

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run TestEffects_TheJudgesEffectsReachTheFake`

Expected: `ok`. Then `CGO_ENABLED=0 go vet ./internal/flowrun/ ./internal/cli/` prints nothing (`runFX` still satisfies `Effects`), and `CGO_ENABLED=0 go test ./internal/flowrun/` prints `ok` (the engine does not call the new methods yet).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun,cli): declare the judge's seven effects, with the fake's and temporary stubs on runFX" -- internal/flowrun/engine.go internal/flowrun/engine_test.go internal/flowrun/judge_test.go internal/cli/flow_run_fx.go
```

### Task 2.4: The judge step in `ask`, and `usage-limit` by policy

**Files:**
- Modify: `internal/flowrun/judge.go`
- Modify: `internal/flowrun/engine.go:277-286` (`wait`), `:388-411` (`ask`), `:520-566` (`outlast`)
- Modify: `internal/flowrun/engine_test.go` (`TestRun_AUsageLimit`, the lane test)
- Modify: `internal/cli/flow_run_test.go:191-193`
- Modify: `internal/cli/flow_run.go:1018-1019`, `:1123-1124`, `:1146`
- Modify: `internal/cli/flow_rejoin_test.go:281`
- Test: `internal/flowrun/judge_test.go`

- [ ] **Step 1: Write the failing tests**

Replace the import block of `internal/flowrun/judge_test.go`:

```go
import (
	"testing"

	"github.com/stretchr/testify/assert"
)
```

with:

```go
import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Append to `internal/flowrun/judge_test.go`:

```go
// ctxKey is the question key of ctxRun's one question.
const ctxKey = "ctx:r-s1-dev1:1"

// ctxRun is a run whose developer asks one question, which the judge takes
// first.
func ctxRun() (*State, *fakeFX) {
	f := newFake()
	f.reports["r-s1-dev1"] = Report{Status: "NEEDS_CONTEXT", Question: "Which colour?"}
	return newState(story("1", "intermediate-dev")), f
}

// mgrName is the name of the manager's attempt n at key, in story id's
// scope ("" for a step outside any story), as the engine names it.
func mgrName(st *State, f *fakeFX, id, key string, n int) string {
	return (&track{engine: newEngine(st, f), cur: id}).mgrStep(key, n)
}

// mgrSays is a manager report of lines, ending as the manager's does.
func mgrSays(lines ...string) Report {
	return Report{Status: "DONE", Text: strings.Join(lines, "\n") + "\nSTATUS: DONE"}
}

func TestRun_TheManagerAnswersAQuestion(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
	drive(t, st, f, nil) // a question that parks fails the test
	require.Equal(t, Done, st.Status)
	assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
	require.Len(t, st.Answers, 1)
	assert.Equal(t, FromManager, st.Answers[0].From)
	assert.Equal(t, "blue", st.Answers[0].Answer)
	assert.Equal(t, ctxKey, st.Answers[0].Key)
	assert.Equal(t, "h0", st.Answers[0].At)
	runs := f.managerRuns()
	require.Len(t, runs, 1)
	assert.Regexp(t, `^r-s1-mgr-[0-9a-f]{8}-1$`, runs[0])
	assert.Contains(t, st.Agents, runs[0], "the run, the record and the board see the step")
	assert.Contains(t, f.mgrBriefs[runs[0]], "Question key: "+ctxKey)
	assert.Contains(t, f.mgrBriefs[runs[0]], "Which colour?")
	assert.Empty(t, f.specLines, "no AMEND, so nothing is recorded in the spec")
	assert.Equal(t, 1, st.Stories[0].Row.Escalated)
}
```

Fails without: TestRun_TheManagerAnswersAQuestion: the judge call in `ask` removed (the question parks and `drive` fails the test), the answer recorded with another source than `FromManager`, or the step's name left out of `State.Agents`.

Continue appending to `internal/flowrun/judge_test.go`:

```go
func TestRun_AnOwnerVerdictParksTheCard(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("OWNER: Which tint is it?", "READING: The spec says blue once and teal once.", "RECOMMEND: blue")}
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, Question{Key: ctxKey, Kind: KindNeedsContext, Story: "1", Text: "Which colour?", Paths: []string{"/reports/r-s1-dev1"}, At: "h0",
		Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue"}, *st.Question)
	assert.Empty(t, st.Answers)
	drive(t, st, f, map[string]string{ctxKey: "teal"})
	assert.Equal(t, Done, st.Status)
	assert.Len(t, f.managerRuns(), 1, "the question was judged once")
}

// A manager that does not answer parks the question with what there is: its
// stop as an owner question, a failed run and an unreadable report with the
// report's path.
func TestRun_ANonAnswerParksWithWhatThereIs(t *testing.T) {
	for _, c := range []struct {
		name   string
		report Report
		check  func(t *testing.T, q Question, run string)
	}{
		{"an answer of stop", mgrSays("ANSWER: stop"), func(t *testing.T, q Question, run string) {
			assert.Equal(t, "The manager would stop the run, which only the owner decides.", q.Ask)
			assert.Equal(t, WordStop, q.Recommend)
			assert.Equal(t, []string{"/reports/r-s1-dev1"}, q.Paths)
		}},
		{"a failed run", Report{Status: "failed", Why: "it ended with no result"}, func(t *testing.T, q Question, run string) {
			assert.Empty(t, q.Ask)
			assert.Equal(t, "the manager's run did not finish: it ended with no result", q.Reading)
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/reports/" + run}, q.Paths, "the card carries the manager's report")
		}},
		{"an unreadable report", mgrSays("I think it is blue."), func(t *testing.T, q Question, run string) {
			assert.Equal(t, "the manager's report can't be read: its report has neither an ANSWER: nor an OWNER: line", q.Reading)
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/reports/" + run}, q.Paths)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{c.report}
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			assert.Equal(t, ctxKey, st.Question.Key)
			runs := f.managerRuns()
			require.Len(t, runs, 1)
			c.check(t, *st.Question, runs[0])
			drive(t, st, f, map[string]string{ctxKey: "blue"})
			assert.Equal(t, Done, st.Status)
		})
	}
}

func TestRun_ARunWithNoSpecParksAtOnce(t *testing.T) {
	st, f := ctxRun()
	st.Spec = ""
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, Question{Key: ctxKey, Kind: KindNeedsContext, Story: "1", Text: "Which colour?", Paths: []string{"/reports/r-s1-dev1"}, At: "h0"}, *st.Question)
	assert.Empty(t, f.managerRuns(), "there is no spec to give the manager")
}

// tree-moved and an unknown usage-limit reset park with no manager call;
// lane is pinned beside it by TestRun_ALaneQuestionParksWhileItsPartnerWorks.
func TestRun_PolicyKindsParkWithoutTheManager(t *testing.T) {
	t.Run("tree-moved", func(t *testing.T) {
		f := newFake()
		f.head = 3
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Empty(t, f.managerRuns())
	})
	t.Run("an unknown usage-limit reset", func(t *testing.T) {
		f := newFake()
		f.reports["r-s1-dev1"] = limitAt("", 0)
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, KindUsageLimit, st.Question.Kind)
		assert.Empty(t, f.managerRuns())
	})
}

// An answer the question's kind refuses goes back to the manager once with
// the refusal, and parks after a second one with the last answer as the
// recommendation.
func TestRun_AnAnswerTheKindRefusesGoesBackOnce(t *testing.T) {
	t.Run("the second attempt answers", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: blue")}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
		assert.Contains(t, f.mgrBriefs[runs[1]], `a needs-context question doesn't take "retry"; it takes an answer`)
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "blue", st.Answers[0].Answer)
	})
	t.Run("a second refusal parks", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: accept")}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Len(t, f.managerRuns(), 2, "two attempts, no more")
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "accept"`)
		assert.Equal(t, "accept", st.Question.Recommend)
		assert.Empty(t, f.dropped, "the plan was not edited, so there is no edit to drop")
		assert.Equal(t, []string{"/reports/r-s1-dev1"}, st.Question.Paths)
	})
}

// A manager step's name is a function of the question's key and the step's
// place: a story's, the final round's, or before any story's.
func TestRun_TheManagersStepsAreNamedByTheirScope(t *testing.T) {
	t.Run("a story's", func(t *testing.T) {
		st, f := ctxRun()
		require.NoError(t, runSettled(st, f))
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-s1-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Story: "1", Kind: KindMgr, K: 1}, got)
	})
	t.Run("the final round's", func(t *testing.T) {
		f := newFake()
		f.reports["r-final-review1"] = Report{Status: "DONE", Text: "FINDING: Important design a.go:3 fix\nVERDICT: CHANGES_REQUESTED\nSTATUS: DONE"}
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		require.Equal(t, "design:final", st.Question.Key)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-final-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Final: true, Kind: KindMgr, K: 1}, got)
	})
	t.Run("before any story", func(t *testing.T) {
		f := newFake()
		f.premises = "plan_premises: p.md against the tree at h0\n" +
			"Story 1 (plan:100): 3 premises, 2 flagged\n  plan:120  missing  a.go: no such file\n  plan:130  stale    b.go: changed\n" +
			"2 of 3 premises flagged. Not flagged: 0, 0, 0.\n"
		f.reports["r-premise1"] = Report{Status: "DONE", Text: "plan:130 | STALE | DESIGN | b.go:4 | the type changed\n"}
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		require.Equal(t, "premise-design", st.Question.Key)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Kind: KindMgr, K: 1}, got)
	})
}

// A pass over a finished run replays every question from its memo: no
// manager step is asked again.
func TestRun_AReplayAsksTheManagerNothingTwice(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	st.Status, st.End = Running, ""
	require.NoError(t, runSettled(st, f))
	assert.Equal(t, Done, st.Status)
	assert.Len(t, f.managerRuns(), 1)
	assert.Len(t, f.managers, 1, "not even a follow")
	assert.Len(t, st.Answers, 1)
}

// A manager step that stops on the account's usage limit or on an API error
// is resumed like any agent run (outlast), not read as a failed judgement: no
// owner card, and only the outcome is memoized.
func TestRun_AManagerThatStopsOnALimitOrAnAPIErrorIsResumed(t *testing.T) {
	for _, c := range []struct {
		name   string
		report Report
	}{
		{"a usage limit with a reset within the wait", limitAt("five_hour", time.Hour)},
		{"an API error", Report{Status: AgentAPIError, Why: "overloaded"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			name := mgrName(st, f, "1", ctxKey, 1)
			f.mgrScript[ctxKey] = []Report{c.report}
			f.resumes[name] = []Report{mgrSays("ANSWER: blue")}
			drive(t, st, f, nil) // a question that parks fails the test
			require.Equal(t, Done, st.Status)
			assert.Len(t, f.resumesOf(name), 1, "the stopped step is resumed once")
			assert.Equal(t, []string{name}, f.managerRuns(), "no second attempt: the stop was no failed judgement")
			require.Len(t, st.Answers, 1)
			assert.Equal(t, "blue", st.Answers[0].Answer)
			assert.Equal(t, FromManager, st.Answers[0].From)
			assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		})
	}
}

// AutoResumed is set by the daemon's one automatic resume of a lost engine;
// the engine clears it on its first save after a step it dispatched ends, and
// a resumed engine that dies before any step ends leaves it set. The saves of
// the first story's first run are the premises' memo (1), the step's name in
// State.Agents (2) and its report (3).
func TestRun_AutoResumedIsClearedByTheFirstSaveAfterAStepEnds(t *testing.T) {
	setup := func() (*State, *fakeFX) {
		st := newState(story("1", "intermediate-dev"))
		st.AutoResumed = true
		return st, newFake()
	}
	t.Run("a step that ends clears it", func(t *testing.T) {
		st, f := setup()
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.False(t, st.AutoResumed)
		require.NotNil(t, f.saved)
		assert.False(t, f.saved.AutoResumed)
	})
	t.Run("a crash before the save after the first step leaves it set", func(t *testing.T) {
		for k := 1; k <= 3; k++ {
			st, f := setup()
			f.failAt = k
			require.ErrorIs(t, runSettled(st, f), errCrash, "save %d", k)
			var resumed *State // the engine restarts from the file, or from the start with none
			if f.saved != nil {
				assert.True(t, f.saved.AutoResumed, "the last save before save %d", k)
				resumed = clone(f.saved)
			} else {
				resumed, _ = setup()
			}
			require.NoError(t, runSettled(resumed, f))
			assert.Equal(t, Done, resumed.Status)
			assert.False(t, f.saved.AutoResumed, "cleared once a step ends")
		}
	})
	t.Run("the save that records the ended step carries the clear", func(t *testing.T) {
		st, f := setup()
		f.failAt = 4
		require.ErrorIs(t, runSettled(st, f), errCrash)
		require.NotNil(t, f.saved)
		assert.Contains(t, f.saved.Memo, "agent:r-s1-dev1", "save 3 holds the first step's report")
		assert.False(t, f.saved.AutoResumed)
	})
}
```

Fails without: TestRun_AManagerThatStopsOnALimitOrAnAPIErrorIsResumed: the `e.outlast(name, r)` call removed from `attempt` (the limit is read as a failed run: the question parks and `drive` fails the test). TestRun_AutoResumedIsClearedByTheFirstSaveAfterAStepEnds: the clear in `wait` removed (the first and last subtests see it set), or moved to the start of `start()` (the crash subtest sees it cleared before any step ended).

Fails without: TestRun_AnOwnerVerdictParksTheCard: `verdict`'s copy of `Ask`, `Reading` and `Recommend` into the question removed. TestRun_ANonAnswerParksWithWhatThereIs: the `WordStop` conversion in `verdictOf` removed (an `ANSWER: stop` would be answered `stop` and end the run), the report's path left out of the failure's paths, or `ParseVerdict`'s error not turned into a verdict with a `Reading`. TestRun_ARunWithNoSpecParksAtOnce: the `e.st.Spec != ""` term removed from `ask`'s condition (a manager step runs). TestRun_PolicyKindsParkWithoutTheManager: `KindTreeMoved` added to `managed`, or `ask` judging every kind. TestRun_AnAnswerTheKindRefusesGoesBackOnce: the `CheckAnswer` call removed from `attempt` (the refused `retry` is returned as the answer), the retry loop left at one attempt (the first case parks), or a third attempt allowed. TestRun_TheManagersStepsAreNamedByTheirScope: the `Phase == "final"` case or the `e.cur` case removed from `mgrStep` (the final round's step is named like the premises'). TestRun_AReplayAsksTheManagerNothingTwice: `ask`'s `q:` recall moved after the judge.

Replace, in `internal/flowrun/engine_test.go`, inside `TestRun_AUsageLimit`, the far-reset case in the table. Replace:

```go
		{"a reset further away parks", "seven_day", 3 * 24 * time.Hour, "7-day limit, resets "},
		{"an unknown reset parks", "", 0, "an unknown time"},
```

with:

```go
		{"an unknown reset parks", "", 0, "an unknown time"},
```

and insert, before `	for _, tc := range []struct {` in that test, a subtest for the policy:

```go
	t.Run("a known reset further away waits as a policy, with no question", func(t *testing.T) {
		f := newFake()
		f.reports["r-s1-review1"] = limitAt("seven_day", 3*24*time.Hour)
		st := newState(story("1", "intermediate-dev"))
		drive(t, st, f, nil) // a question that parks fails the test
		assert.Equal(t, Done, st.Status)
		assert.Len(t, f.resumesOf("r-s1-review1"), 1, "wait resubmits, and the queue holds it")
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "limit:r-s1-review1:1", st.Answers[0].Key)
		assert.Equal(t, WordWait, st.Answers[0].Answer)
		assert.Equal(t, FromManager, st.Answers[0].From)
		assert.Empty(t, f.managerRuns(), "a policy asks no manager")
	})
```

and replace, in the "stop stops" subtest:

```go
		f.reports["r-s1-dev1"] = limitAt("seven_day", 3*24*time.Hour)
```

with:

```go
		f.reports["r-s1-dev1"] = limitAt("", 0)
```

In the lane test, pin that a lane track's question is no manager call. Replace:

```go
	assert.Equal(t, "h1", st.Question.At, "the main track's head, which answer compares HEAD with, not the lane's h0")
```

with:

```go
	assert.Equal(t, "h1", st.Question.At, "the main track's head, which answer compares HEAD with, not the lane's h0")
	assert.Empty(t, f.managerRuns(), "a lane track's question goes to the owner with no manager call")
```

In `internal/cli/flow_run_test.go`, `TestFlowRun_EndToEnd` now sees story 2's question go to the manager first (the stub hands it to the owner), so its agent list holds one manager step. Replace:

```go
	assert.Equal(t, []string{id + "-s1-dev1", id + "-s1-review1", id + "-s1-fix1", id + "-s1-review2", id + "-s1-docs1",
		id + "-s2-dev1", id + "-s2-review1", id + "-s2-docs1", id + "-final-review1"}, st.Agents)
```

with:

```go
	var built []string
	managerSteps := 0
	for _, name := range st.Agents {
		if strings.Contains(name, "-mgr-") {
			managerSteps++
			continue
		}
		built = append(built, name)
	}
	assert.Equal(t, 1, managerSteps, "story 2's NEEDS_CONTEXT went to the manager first")
	assert.Equal(t, []string{id + "-s1-dev1", id + "-s1-review1", id + "-s1-fix1", id + "-s1-review2", id + "-s1-docs1",
		id + "-s2-dev1", id + "-s2-review1", id + "-s2-docs1", id + "-final-review1"}, built)
```

The judge names its manager step in `State.Agents` before it calls `Manager`, and the stub `Manager` of Task 2.3 starts no agent, so a run parked on a managed question ends with a step that has no record. Two existing `internal/cli` tests read that last step: `TestFlowRun_CancelEndsTheRunAndWritesItsRecord` (`cancel` cancels the last step's agent run, and exits 125 on a missing record) and `TestFlowRunShow_NamesTheLastAgentRunsJobAndReport` (`show` prints the last step, now the bare manager step name where it wants `plan-s2-dev1 (job N, report …)`). `cancel` skips a last step with no record and `show` names the last recorded step, each through `agentRecorded`, with a test on both sides. Append to the end of `internal/cli/flow_run_test.go`:

```go
// The judge names its manager step in the run's state before any agent
// exists, so a parked run's last step may have no record: cancel leaves it
// alone and ends the run.
func TestFlowRun_CancelSkipsALastStepWithNoRecord(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.NotEmpty(t, st.Agents)
	last := st.Agents[len(st.Agents)-1]
	require.Contains(t, last, "-mgr-", "the judge's manager step is the run's last, and started no agent")
	require.NoFileExists(t, flowrun.AgentPath(filepath.Join(state, "agents"), last))

	out, _, err := runRun(t, "", "cancel", "plan")

	require.NoError(t, err, out)
	assert.Contains(t, out, "cancelled plan\n")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
}

// A last step that has a record is still cancelled: the guard skips only a
// step with none.
func TestFlowRun_CancelCancelsALastStepThatHasARecord(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	agents := filepath.Join(state, "agents")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Agents = append(st.Agents, "plan-s2-review1")
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-s2-review1", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))

	out, _, err := runRun(t, "", "cancel", "plan")

	require.NoError(t, err, out)
	rec, err := flowrun.LoadAgent(agents, "plan-s2-review1")
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentCancelled, rec.Status, "the last step had a record, so cancel marked its run cancelled")
}
```

In `internal/cli/flow_rejoin_test.go`, add `"os"` to the imports (`TestAgentRecorded` writes a file). Replace:

```go
	"net"
	"path/filepath"
```

with:

```go
	"net"
	"os"
	"path/filepath"
```

Append to the end of `internal/cli/flow_rejoin_test.go`:

```go
// agentRecorded is false only for a step with no record file; a record it
// can't read is left to the caller, which reports it.
func TestAgentRecorded(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, flowrun.SaveAgent(dir, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "ran", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	require.NoError(t, os.WriteFile(flowrun.AgentPath(dir, "garbled"), []byte("{"), 0o600))

	assert.True(t, agentRecorded(dir, "ran"))
	assert.True(t, agentRecorded(dir, "garbled"), "a record that can't be read is cancelAgentRun's to report")
	assert.False(t, agentRecorded(dir, "plan-s1-mgr-00000000-1"), "a step that never started has none")
}

// show names the last step that has a record, not the manager step the judge
// named in the state before it ran (and which may never have started an agent).
func TestFlowRunShow_NamesTheLastRecordedAgentStep(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	agents := filepath.Join(state, "agents")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Contains(t, st.Agents[len(st.Agents)-1], "-mgr-", "the parked run's last step is the judge's manager step")

	out, _, err := runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "last agent run: plan-s2-dev1 (job ", "the manager step has no record, so the step before it is named")
	assert.NotContains(t, out, "-mgr-")

	st.Agents = append(st.Agents, "plan-s2-review1")
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-s2-review1", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	out, _, err = runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "last agent run: plan-s2-review1 (job 7)\n", "a last step with a record is the one named")

	st.Agents = []string{"plan-s2-mgr-00000000-1"}
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.NotContains(t, out, "last agent run", "no step has a record, so none is named")
}
```

Fails without: TestAgentRecorded: `agentRecorded` reading the record instead of stat-ing it (the garbled one reads as unrecorded), or `true` always (the missing step reads as recorded). TestFlowRun_CancelSkipsALastStepWithNoRecord: the `agentRecorded` guard removed from `cancel` (`cancelAgentRun` fails on the manager step's missing record and `cancel` exits 125 with `the record is left as it is`). TestFlowRun_CancelCancelsALastStepThatHasARecord: the guard inverted or made to skip every last step (the record stays `running`). TestFlowRunShow_NamesTheLastRecordedAgentStep: `show` printing `st.Agents[n-1]` as before (the first assertion names the manager step), `lastRecordedAgent` returning the first recorded step instead of the last (the second names `plan-s2-dev1`), or printing the line when none is recorded.

Fails without: TestRun_AUsageLimit's policy case: the `e.policy` branch in `outlast` removed (the far reset parks and `drive` fails the test), or the `!again` term dropped (a repeated reset waits instead of parking, which "the same reset again asks" catches). TestFlowRun_EndToEnd: the judge call in `ask` removed (no manager step).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestRun_TheManager|TestRun_AnOwnerVerdict|TestRun_ANonAnswer|TestRun_ARunWithNoSpec|TestRun_PolicyKinds|TestRun_AnAnswerTheKind|TestRun_TheManagersSteps|TestRun_AReplayAsks|TestRun_AManagerThatStops|TestRun_AutoResumed|TestRun_AUsageLimit|TestRun_ALaneQuestion'`

Expected failures (the engine does not call the manager yet): `TestRun_TheManagerAnswersAQuestion` ends `an unexpected question ctx:r-s1-dev1:1 (needs-context): Which colour?`; `TestRun_AnOwnerVerdictParksTheCard` shows a `Question` without `Ask`, `Reading` or `Recommend`; `TestRun_TheManagersStepsAreNamedByTheirScope` fails with `Should have 1 item(s), but has 0`; the usage-limit policy subtest fails with `an unexpected question limit:r-s1-review1:1`; `TestRun_AManagerThatStopsOnALimitOrAnAPIErrorIsResumed` fails with `an unexpected question ctx:r-s1-dev1:1`; `TestRun_AutoResumedIsClearedByTheFirstSaveAfterAStepEnds/a_step_that_ends_clears_it` fails with `Should be false`; `FAIL github.com/aidan-bailey/loom/internal/flowrun`.

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestAgentRecorded|TestFlowRun_Cancel|TestFlowRunShow'`

Expected: the build fails with `undefined: agentRecorded`, then `FAIL github.com/aidan-bailey/loom/internal/cli [build failed]`.

- [ ] **Step 3: Implement**

Replace the import block of `internal/flowrun/judge.go`:

```go
import (
	"errors"
	"fmt"
	"strings"
)
```

with:

```go
import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
)
```

Append to `internal/flowrun/judge.go`:

```go
// managerAttempts is how many times a question goes to the manager: the
// second carries the first's failure (spec §5).
const managerAttempts = 2

// problemMemo is what the engine found wrong with a manager step's plan
// edit, memoized as problem:<key>:<n>: Text is the failure ("" for none),
// PlanOpen that the plan file is still edited and uncommitted, and Kept the
// lines Restory says it kept as the run started them.
type problemMemo struct {
	Text     string   `json:"text,omitempty"`
	PlanOpen bool     `json:"plan_open,omitempty"`
	Kept     []string `json:"kept,omitempty"`
}

// attempted is one manager attempt as the engine read it.
type attempted struct {
	name string      // the step's name
	v    Verdict     // what it reported
	path string      // its report, for a card when it said nothing readable
	pm   problemMemo // what was wrong with its plan edit
}

// mgrStep is the name of the manager's attempt n at the question key: a pure
// function of the key and the attempt, never of a per-pass count, since a
// replay skips every answered question. <run>-, then s<id>- in a story or
// final- in the final round, then mgr-<the first 8 hex digits of the key's
// SHA-256>-<n>.
func (e *track) mgrStep(key string, n int) string {
	scope := ""
	switch {
	case e.cur != "":
		scope = storyPrefix(e.cur) + "-"
	case e.st.Phase == "final":
		scope = finalStory + "-"
	}
	h := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%s-%smgr-%x-%d", e.st.ID, scope, h[:4], n)
}

// questionAt is the head a question records when it parks: the main
// track's, which answer compares HEAD in the session's worktree with (spec
// §5.4), also for a lane track's question.
func (e *track) questionAt() string {
	if e.lane != nil {
		return e.main.head
	}
	return e.head
}

// answered records a as q's answer, from from, and saves; q.At is the head
// the track holds.
func (e *track) answered(q Question, a, from string) error {
	q.At = e.questionAt()
	e.st.Question, e.st.Status = &q, Parked
	if err := e.st.Answer(a, "", from, ""); err != nil {
		return err
	}
	return e.fx.Save(e.st)
}

// policy is q's answer when the engine answers it by policy, without
// parking: word, recorded as the manager's (spec §6), or the answer already
// recorded.
func (e *track) policy(q Question, word string) (string, error) {
	q.Story = e.cur
	var a string
	if e.recall("q:"+q.Key, &a) {
		return a, nil
	}
	return word, e.answered(q, word, FromManager)
}

// judge asks the manager about q, a Managed kind on the main track of a run
// with a spec, up to managerAttempts times (spec §4). It is the answer when
// the manager gave one, recorded; otherwise "" with q's Ask, Reading and
// Recommend (and Paths) filled in, for ask to park on.
func (e *track) judge(q *Question) (string, error) {
	earlier, carried := "", false
	for n := 1; ; n++ {
		a, err := e.attempt(*q, n, earlier, carried)
		if err != nil {
			return "", err
		}
		for _, k := range a.pm.Kept {
			e.note("%s", k)
		}
		problem := a.pm.Text
		switch {
		case problem == "":
			return e.verdict(q, a)
		case n < managerAttempts:
			earlier, carried = problem, a.pm.PlanOpen
		default:
			return "", e.giveUp(q, a, problem)
		}
	}
}

// attempt is the manager's attempt n at q, each stage memoized under the
// question's key and n before the next one runs (a replay takes the same
// path): mgrdirty: and mgrhead: what was changed and where HEAD stood before
// the step, mgr: its verdict (mgrpath: its report's path), changed: the paths
// it added, mgrseen: where HEAD stood after it, then problem: and after: what
// the engine made of its plan edit (afterStep). earlier is the failure the
// attempt is told of; carried says the plan was left edited and uncommitted
// by the attempt before.
func (e *track) attempt(q Question, n int, earlier string, carried bool) (attempted, error) {
	name := e.mgrStep(q.Key, n)
	suffix := fmt.Sprintf("%s:%d", q.Key, n)
	a := attempted{name: name}
	var before []string
	if !e.recall("mgrdirty:"+suffix, &before) {
		var err error
		if before, err = e.fx.Dirty(); err != nil {
			return a, err
		}
		if err := e.remember("mgrdirty:"+suffix, before); err != nil {
			return a, err
		}
	}
	var headBefore string
	if !e.recall("mgrhead:"+suffix, &headBefore) {
		var err error
		if headBefore, err = e.fx.Head(e.dir); err != nil {
			return a, err
		}
		if err := e.remember("mgrhead:"+suffix, headBefore); err != nil {
			return a, err
		}
	}
	if e.recall("mgr:"+suffix, &a.v) {
		e.recall("mgrpath:"+suffix, &a.path)
	} else {
		if !slices.Contains(e.st.Agents, name) {
			e.st.Agents = append(e.st.Agents, name)
			if err := e.fx.Save(e.st); err != nil {
				return a, err
			}
		}
		answers, err := e.fx.Answers()
		if err != nil {
			return a, err
		}
		brief := ManagerBrief(e.st, q, answers, earlier)
		var r Report
		if err := e.wait(func() (err error) { r, err = e.fx.Manager(name, brief); return err }); err != nil {
			return a, err
		}
		// A usage limit or an API error ends the step with no report to judge:
		// it is resumed like any agent run, and only its outcome is memoized.
		if r, err = e.outlast(name, r); err != nil {
			return a, err
		}
		a.v, a.path = verdictOf(r), r.Path
		if a.path != "" {
			if err := e.remember("mgrpath:"+suffix, a.path); err != nil {
				return a, err
			}
		}
		if err := e.remember("mgr:"+suffix, a.v); err != nil {
			return a, err
		}
	}
	var changed []string
	if !e.recall("changed:"+suffix, &changed) {
		after, err := e.fx.Dirty()
		if err != nil {
			return a, err
		}
		changed = added(after, before)
		if err := e.remember("changed:"+suffix, changed); err != nil {
			return a, err
		}
	}
	var headAfter string
	if !e.recall("mgrseen:"+suffix, &headAfter) {
		var err error
		if headAfter, err = e.fx.Head(e.dir); err != nil {
			return a, err
		}
		if err := e.remember("mgrseen:"+suffix, headAfter); err != nil {
			return a, err
		}
	}
	var head string
	if e.recall("after:"+suffix, &head) {
		e.recall("problem:"+suffix, &a.pm)
		if head != "" {
			e.head = head
		}
		var h string
		if e.recall("head:tree:"+name, &h) {
			e.head = h
		}
		return a, nil
	}
	moved := ""
	if headAfter != headBefore { // the manager's git guard can be bypassed (spec §5)
		moved = fmt.Sprintf("HEAD moved from %s to %s during the step", headBefore, headAfter)
	}
	refused := "" // an answer the question's kind refuses is a failed attempt like a failed check
	if a.v.Answer != "" {
		if _, err := CheckAnswer(q.Kind, a.v.Answer); err != nil {
			refused = "your ANSWER: is refused: " + err.Error()
		}
	}
	pm, head, err := e.afterStep(q, name, changed, moved, carried, refused)
	if err != nil {
		return a, err
	}
	a.pm = pm
	if err := e.remember("problem:"+suffix, pm); err != nil {
		return a, err
	}
	if err := e.remember("after:"+suffix, head); err != nil {
		return a, err
	}
	if head != "" {
		e.head = head
	}
	return a, nil
}

// afterStep is what the engine makes of what a manager step left: its plan
// problem and the head after the plan's commit. moved is "" or says HEAD
// moved during the step; refused is "" or the failure of an answer the
// question's kind refuses. Temporary stub: it finds nothing wrong but a
// refused answer; Task 2.5 replaces it.
func (e *track) afterStep(q Question, name string, changed []string, moved string, carried bool, refused string) (problemMemo, string, error) {
	return problemMemo{Text: refused}, "", nil
}

// added is the paths in after that before does not hold, once each.
func added(after, before []string) []string {
	var out []string
	for _, p := range after {
		if !slices.Contains(before, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// verdictOf is the verdict a manager run's report comes to: its lines; or,
// for a run that did not finish or a report that does not read, a verdict
// with no answer and no question, whose Reading says why; an ANSWER: stop,
// which is the owner's alone (spec §6), becomes an owner question.
func verdictOf(r Report) Verdict {
	if !r.done() {
		why := r.Why
		if why == "" {
			why = "it reported " + r.Status
		}
		return Verdict{Reading: "the manager's run did not finish: " + why}
	}
	v, err := ParseVerdict(r.Text)
	if err != nil {
		return Verdict{Reading: "the manager's report can't be read: " + err.Error()}
	}
	if v.Answer == WordStop {
		return Verdict{Ask: "The manager would stop the run, which only the owner decides.", Reading: v.Reading, Recommend: WordStop}
	}
	return v
}

// verdict settles q from a clean attempt: the manager's answer, recorded
// (and in the spec when it has an AMEND:), or "" with q's wording for the
// owner's card.
func (e *track) verdict(q *Question, a attempted) (string, error) {
	v := a.v
	if v.Answer == "" {
		q.Ask, q.Reading, q.Recommend = v.Ask, v.Reading, v.Recommend
		if v.Ask == "" && v.Reading != "" && a.path != "" {
			q.Paths = append(slices.Clone(q.Paths), a.path) // a run that said nothing readable: its report
		}
		return "", nil
	}
	if v.Amend != "" {
		if err := e.amendSpec(*q, "manager", v.Amend); err != nil {
			return "", err
		}
	}
	if err := e.answered(*q, v.Answer, FromManager); err != nil {
		return "", err
	}
	return v.Answer, nil
}

// amendSpec records text, the manager's amendment or the owner's answer, in
// the spec's answers and commits the spec. Temporary stub: Task 2.6
// replaces it.
func (e *track) amendSpec(q Question, who, text string) error { return nil }

// giveUp readies q for the owner after a second failed attempt: the failure
// in Reading, the manager's last wording kept, its answer (when it gave one)
// as the recommendation, and the rejected plan edit saved and dropped.
func (e *track) giveUp(q *Question, a attempted, problem string) error {
	if a.pm.PlanOpen {
		saved, err := e.dropped(q.Key, a.name)
		if err != nil {
			return err
		}
		q.Paths = append(slices.Clone(q.Paths), saved)
	}
	q.Ask, q.Reading, q.Recommend = a.v.Ask, problem, a.v.Recommend
	if q.Recommend == "" {
		q.Recommend = a.v.Answer
	}
	return nil
}

// dropped is DropPlanEdit for the manager step name, memoized under the
// question's key: the path of the diff it saved.
func (e *track) dropped(key, name string) (string, error) {
	var saved string
	if e.recall("drop:"+key, &saved) {
		return saved, nil
	}
	saved, err := e.fx.DropPlanEdit(name)
	if err != nil {
		return "", err
	}
	return saved, e.remember("drop:"+key, saved)
}
```

`internal/flowrun/engine.go`, `ask`. Replace the comment and the head of the function, which counts the question:

```go
// ask is the answer to q, or parks the run on it.
func (e *track) ask(q Question) (string, error) {
	q.Story = e.cur
	if s := e.storyOf(e.cur); s != nil {
		s.Row.Escalated++
	}
```

with:

```go
// ask is the answer to q, or parks the run on it, and counts it in its
// story's Row.Escalated. A Managed kind on the main track of a run with a
// spec goes to the manager first (judge); every other question parks for the
// owner.
func (e *track) ask(q Question) (string, error) { return e.question(q, true) }

// askNested is ask for a question the engine asks inside another's
// judgement or recording (the judge's tree-moved and commit-failed): the
// question it sits in is the one counted. A pass that replays the judged
// question from its memo skips the nested ones, so counting them would make
// the record's count depend on which pass the run ended on.
func (e *track) askNested(q Question) (string, error) { return e.question(q, false) }

// question is ask and askNested; counted says whether it adds to its story's
// Row.Escalated.
func (e *track) question(q Question, counted bool) (string, error) {
	q.Story = e.cur
	if s := e.storyOf(e.cur); counted && s != nil {
		s.Row.Escalated++
	}
```

and replace:

```go
	q.At = e.head
	if e.lane != nil {
		q.At = e.main.head // answer compares it with HEAD in the session's worktree (spec §5.4)
	}
```

with:

```go
	if e.lane == nil && e.st.Spec != "" && Managed(q.Kind) {
		a, err := e.judge(&q)
		if err != nil {
			return "", err
		}
		if a != "" {
			return a, nil
		}
	}
	q.At = e.questionAt()
```

`internal/flowrun/engine.go`, `wait`: the step that ended clears `State.AutoResumed`, which the next save persists. Replace:

```go
	err := fn()
	e.mu.Lock()
	if e.closed {
		return errClosed
	}
	return err
}
```

with:

```go
	err := fn()
	e.mu.Lock()
	if e.closed {
		return errClosed
	}
	if err == nil {
		e.st.AutoResumed = false // a step it dispatched ended: the daemon's one automatic resume is spent (Story 3 sets it)
	}
	return err
}
```

`internal/flowrun/engine.go`, `outlast`. Replace, in its doc comment:

```go
// reset further away, an unknown one, or the reset the run's last limit
// named (its retry ran unheld), asks the manager: wait retries the same
// way, stop stops. The retry resumes the run's session (the CLI
```

with:

```go
// reset further away is waited out as a policy (spec §6): the question is
// answered wait, recorded as the manager's, with no park. An unknown reset,
// or the reset the run's last limit named (its retry ran unheld), parks for
// the owner: wait retries the same way, stop stops. The retry resumes the
// run's session (the CLI
```

and replace the question's line:

```go
					a, err := e.ask(Question{Key: fmt.Sprintf("limit:%s:%d", name, n), Kind: KindUsageLimit, Text: text})
```

with:

```go
					q := Question{Key: fmt.Sprintf("limit:%s:%d", name, n), Kind: KindUsageLimit, Text: text}
					var a string
					var err error
					if !again && !l.Resets.IsZero() { // a known reset that was not hit before: waiting is the policy
						a, err = e.policy(q, WordWait)
					} else {
						a, err = e.ask(q)
					}
```

`internal/cli/flow_run.go`: `agentRecorded` and `lastRecordedAgent`. Replace:

```go
// agentRunLine is agent run name with its current job and, when it ended
```

with:

```go
// agentRecorded reports whether agent run name has a record in agents (the
// agents dir). A step the engine named in the run's state before it started
// (the judge's manager step) and that never started has none, and nothing to
// cancel; any other error reading it is left to the caller, which reports it.
func agentRecorded(agents string, name string) bool {
	_, err := os.Stat(agentPath(agents, name))
	return !errors.Is(err, fs.ErrNotExist)
}

// lastRecordedAgent is the last of names that has a record in agents, or "".
func lastRecordedAgent(agents string, names []string) string {
	for i := len(names) - 1; i >= 0; i-- {
		if agentRecorded(agents, names[i]) {
			return names[i]
		}
	}
	return ""
}

// agentRunLine is agent run name with its current job and, when it ended
```

`cancel`: a last step with no record has no agent run to cancel. Replace:

```go
				if n := len(st.Agents); n > 0 {
					if _, _, err := d.cancelAgentRun(dirs.agents, st.Agents[n-1]); err != nil {
```

with:

```go
				if n := len(st.Agents); n > 0 && agentRecorded(dirs.agents, st.Agents[n-1]) {
					if _, _, err := d.cancelAgentRun(dirs.agents, st.Agents[n-1]); err != nil {
```

`show`: the last agent run is the last step that has a record. Replace:

```go
			if n := len(st.Agents); n > 0 {
				fmt.Fprintf(w, "last agent run: %s\n", agentRunLine(dirs.agents, st.Agents[n-1]))
			}
```

with:

```go
			if name := lastRecordedAgent(dirs.agents, st.Agents); name != "" {
				fmt.Fprintf(w, "last agent run: %s\n", agentRunLine(dirs.agents, name))
			}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/`

Expected: `ok`. The whole package passes: existing tests park as before because the fake's default manager step ends `OWNER:` with no text and its `Dirty`, `CheckPlan` and `Commit` do nothing.

Run: `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ -run 'TestFlowRun_EndToEnd|TestAgentRecorded|TestFlowRun_Cancel|TestFlowRunShow|TestAgentRunLine'`

Expected: `ok  github.com/aidan-bailey/loom/internal/cli`. This includes `TestFlowRun_CancelEndsTheRunAndWritesItsRecord` and `TestFlowRunShow_NamesTheLastAgentRunsJobAndReport`, which the judge's manager step (named in `State.Agents`, no record) turns red until the guard and `lastRecordedAgent` are in. `TestStepOf_ParsesEveryNameTheEngineSubmits` now also parses the manager steps of its scenarios.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun): ask the manager before parking a question, and wait out a known usage limit by policy" -- internal/flowrun/judge.go internal/flowrun/engine.go internal/flowrun/engine_test.go internal/flowrun/judge_test.go internal/cli/flow_run_test.go internal/cli/flow_run.go internal/cli/flow_rejoin_test.go
```

### Task 2.5: What a manager step left: the plan's check and commit, `tree-moved`, `commit-failed`

**Files:**
- Modify: `internal/flowrun/judge.go` (`afterStep`, new `commit`)
- Test: `internal/flowrun/judge_test.go`

- [ ] **Step 1: Write the failing tests**

Replace the import block of `internal/flowrun/judge_test.go`:

```go
import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

with:

```go
import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Append to `internal/flowrun/judge_test.go`:

```go
// A plan the manager edited is checked, re-read into the run's stories, and
// committed by the engine, whose head it becomes; a plan it left alone is
// checked too and committed never.
func TestRun_AManagersPlanEditIsCommitted(t *testing.T) {
	t.Run("an edited plan", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.fresh = []Story{{ID: "1", Line: 150, End: 199, Developer: "intermediate-dev", Tier: "deep", Verify: "go test ./y"}}
		drive(t, st, f, nil) // a tree-moved question fails the test: the commit is the run's head
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"p.md"}, f.committed)
		assert.Equal(t, []string{"docs(flow): edit the plan for " + ctxKey}, f.subjects)
		assert.Equal(t, 150, st.Stories[0].Line, "Restory moved the story's range")
		assert.Equal(t, "go test ./y", st.Stories[0].Verify)
		assert.Equal(t, 1, f.checks)
	})
	t.Run("an unedited plan is checked and not committed", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, 1, f.checks, "check-plan runs after every manager step")
		assert.Empty(t, f.committed)
	})
}

// A manager step that changes any other path parks as tree-moved naming the
// paths; the engine neither checks nor commits the plan edit beside them. A
// continue leaves the tree as it is, so the next fresh dispatch finds those
// paths uncommitted and parks again, as it does in production.
func TestRun_AManagerStepThatChangesOtherPathsAsksTreeMoved(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX, string) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md", "main.go"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		return st, f, runs[0]
	}
	t.Run("continue goes on with the manager's answer, and the stray paths park the next dispatch", func(t *testing.T) {
		st, f, run := parked(t)
		assert.Equal(t, "tree:"+run, st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "main.go")
		assert.NotContains(t, st.Question.Text, "p.md", "the plan is the manager's to edit")
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "the judged question is the one counted")
		assert.Zero(t, f.checks)
		assert.Empty(t, f.committed, "nothing is committed beside a path the engine cannot account for")
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status, "p.md and main.go are still uncommitted at the next fresh dispatch")
		assert.Equal(t, "tree:r-s1-review1", st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "uncommitted changes")
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		assert.Empty(t, f.committed)
		f.paths = nil // the owner cleans the tree
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Done, st.Status)
		assert.Equal(t, 2, st.Stories[0].Row.Escalated, "the judged question and the dispatch's own")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("stop", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
	})
}

// A manager step that commits (its git guard bypassed, spec §5) moves HEAD
// under the engine: the engine takes none of it silently, and neither checks
// nor commits a plan edit beside it; continue takes the new HEAD as the head.
func TestRun_AManagerStepThatMovesHeadAsksTreeMoved(t *testing.T) {
	parked := func(t *testing.T, touch ...string) (*State, *fakeFX, string) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = touch
		f.mgrCommits[ctxKey+":1"] = true
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Equal(t, "tree:"+runs[0], st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "HEAD moved from h0 to h1")
		assert.Zero(t, f.checks)
		assert.Empty(t, f.committed)
		return st, f, runs[0]
	}
	t.Run("with a plan edit open beside it", func(t *testing.T) {
		parked(t, "p.md") // the plan is neither checked nor committed on top of the manager's commit
	})
	t.Run("continue takes the new HEAD", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		drive(t, st, f, nil) // the next dispatch's tree check passes at h1
		assert.Equal(t, Done, st.Status)
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("stop", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
	})
}

// An answer the question's kind refuses is never recorded as the answer,
// whatever else the step did: when the step also moved HEAD or changed a
// stray path and the owner answers continue on the tree-moved card, the
// refusal is still the attempt's problem, as on the ordinary path (a second
// attempt, then a park), and the plan edit beside it is open as there.
func TestRun_ARefusedAnswerSurvivesATreeMovedContinue(t *testing.T) {
	answersTo := func(st *State, key string) []string {
		var out []string
		for _, a := range st.Answers {
			if a.Key == key {
				out = append(out, a.Answer)
			}
		}
		return out
	}
	for _, c := range []struct {
		name      string
		touch     []string
		moves     bool
		afterward []string // the paths the owner leaves dirty when they continue
		committed []string
	}{
		{"HEAD moved", nil, true, nil, nil},
		{"a stray path", []string{"main.go"}, false, nil, nil},
		{"a plan edit beside the stray path is carried and committed with the second answer", []string{"p.md", "main.go"}, false, []string{"p.md"}, []string{"p.md"}},
	} {
		t.Run(c.name+": the second attempt answers", func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: blue")}
			f.touch[ctxKey+":1"] = c.touch
			f.mgrCommits[ctxKey+":1"] = c.moves
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			require.Equal(t, KindTreeMoved, st.Question.Kind)
			require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
			f.paths = slices.Clone(c.afterward) // the owner cleans the stray paths
			drive(t, st, f, nil)
			assert.Equal(t, Done, st.Status)
			runs := f.managerRuns()
			require.Len(t, runs, 2, "the refused answer goes back to the manager")
			assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
			assert.Contains(t, f.mgrBriefs[runs[1]], `a needs-context question doesn't take "retry"`)
			assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
			assert.NotContains(t, f.calls, "resume r-s1-dev1 retry")
			got := answersTo(st, ctxKey) // the owner's tree-moved answer is another key's
			require.Len(t, got, 1, "only the answer the kind takes is recorded")
			assert.Equal(t, "blue", got[0])
			assert.Equal(t, c.committed, f.committed)
			assert.Empty(t, f.dropped)
		})
	}
	t.Run("a second refusal parks and drops the plan edit", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: retry")}
		f.touch[ctxKey+":1"] = []string{"p.md", "main.go"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, KindTreeMoved, st.Question.Kind)
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		f.paths = []string{"p.md"} // the owner cleans main.go
		require.NoError(t, runSettled(st, f))
		runs := f.managerRuns()
		require.Len(t, runs, 2, "the refused answer goes back once")
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, ctxKey, st.Question.Key, "parked on the judged question, not on a recorded answer")
		assert.Equal(t, KindNeedsContext, st.Question.Kind)
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "retry"`)
		assert.Equal(t, []string{runs[1]}, f.dropped, "the carried plan edit is dropped with the card")
		assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
		assert.Empty(t, f.committed)
		assert.Empty(t, answersTo(st, ctxKey), "no answer is recorded for the judged question")
		assert.NotContains(t, f.calls, "resume r-s1-dev1 retry")
	})
}

// A plan edit that fails check-plan, or changes the stories, goes back to
// the manager once with the failure; a second failure parks with the
// rejected edit saved and dropped.
func TestRun_AFailingPlanEditGoesBackOnce(t *testing.T) {
	const fail = "FAIL: Story 1 has no Verify line"
	t.Run("the second attempt fixes it", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.checkFails = []string{fail}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Contains(t, f.mgrBriefs[runs[1]], "check-plan fails on the plan:\n"+fail)
		assert.Equal(t, []string{"p.md"}, f.committed, "the fixed plan is committed once, though the second step did not touch it")
		assert.Empty(t, f.dropped)
	})
	for _, c := range []struct {
		name, reading string
		setup         func(f *fakeFX)
	}{
		{"check-plan fails twice", "check-plan fails on the plan:\n" + fail, func(f *fakeFX) { f.checkFails = []string{fail, fail} }},
		{"the story list changes", "the plan's story list changed: ", func(f *fakeFX) {
			f.fresh = []Story{{ID: "9", Line: 100, End: 199, Developer: "intermediate-dev", Tier: "deep"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
			f.touch[ctxKey+":1"] = []string{"p.md"}
			c.setup(f)
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			runs := f.managerRuns()
			require.Len(t, runs, 2)
			assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
			assert.Equal(t, []string{runs[1]}, f.dropped, "the rejected edit is dropped once, by the last step's name")
			assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/drops/" + runs[1] + "/rejected-plan.diff"}, st.Question.Paths)
			assert.Contains(t, st.Question.Reading, c.reading)
			assert.Equal(t, "blue", st.Question.Recommend, "the manager's answer is the card's recommendation")
			assert.Empty(t, f.committed)
			drive(t, st, f, map[string]string{ctxKey: "blue"})
			assert.Equal(t, Done, st.Status)
		})
	}
}

// An answer the question's kind refuses is a failed attempt like a failed
// check, and the plan edit beside it is committed with no answer: the edit
// stays open, carried to the next attempt or dropped with the card.
func TestRun_ARefusedAnswersPlanEditIsNotCommitted(t *testing.T) {
	t.Run("the second attempt answers, and the carried edit is committed then", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: accept"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"p.md"}, f.committed, "committed once, with the answer that was kept")
		assert.Equal(t, 1, f.checks, "the first attempt's refused answer ends it before check-plan")
		assert.Empty(t, f.dropped)
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "blue", st.Answers[0].Answer)
	})
	t.Run("a second refusal parks and drops the edit", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: accept"), mgrSays("ANSWER: retry")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Equal(t, []string{runs[1]}, f.dropped)
		assert.Empty(t, f.committed)
		assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
		assert.Equal(t, []string{"/reports/r-s1-dev1", "/drops/" + runs[1] + "/rejected-plan.diff"}, st.Question.Paths)
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "retry"`)
		assert.Zero(t, f.checks)
	})
}

// A restart at every save of the "check-plan fails twice" run: the rejected
// edit is saved once and kept. DropPlanEdit may run again for the same step
// after a crash between the drop and its memo, and by the Effects contract a
// plan already back at HEAD keeps the diff it wrote.
func TestRun_ARejectedPlanEditSurvivesARestartAtEverySave(t *testing.T) {
	script := func() (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.checkFail = "FAIL: Story 1 has no Verify line"
		return st, f
	}
	st, f := script()
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	runs := f.managerRuns()
	require.Len(t, runs, 2)
	require.NotEmpty(t, f.diffs[runs[1]], "the edit is saved")
	wantPaths := slices.Clone(st.Question.Paths)
	total := f.saves
	for k := 1; k <= total; k++ {
		t.Run(fmt.Sprintf("a crash at save %d", k), func(t *testing.T) {
			st, f := script()
			f.failAt = k
			err := runSettled(st, f)
			for err != nil {
				require.ErrorIs(t, err, errCrash)
				if f.saved != nil {
					st = clone(f.saved) // the engine restarts from the file
				} else {
					st, _ = script()
				}
				err = runSettled(st, f)
			}
			require.Equal(t, Parked, st.Status)
			assert.Equal(t, wantPaths, st.Question.Paths)
			assert.NotEmpty(t, f.diffs[runs[1]], "the saved diff the card points at survives every crash")
			assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
			assert.Empty(t, f.committed)
			assert.Len(t, f.managerRuns(), 2, "two attempts, however many restarts")
		})
	}
}

// A commit a hook refuses asks commit-failed, which takes retry or stop.
func TestRun_AHookRefusingThePlanCommit(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.refuse["p.md"] = 1
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, "commit:plan:"+ctxKey+":1", st.Question.Key)
		assert.Equal(t, KindCommitFailed, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "hook: no")
		assert.Contains(t, st.Question.Text, "p.md")
		assert.Empty(t, f.committed)
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "the judged question is counted once, the nested commit-failed not again")
		return st, f
	}
	t.Run("retry commits again", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("retry", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Done, st.Status)
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "and the same on the pass that replays it")
		assert.Equal(t, []string{"p.md"}, f.committed)
		assert.Len(t, f.managerRuns(), 1, "the judged question is not asked again")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("stop", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
		assert.Empty(t, f.committed)
	})
	t.Run("a second refusal asks again under its own key", func(t *testing.T) {
		st, f := parked(t)
		f.refuse["p.md"] = 1
		require.NoError(t, st.Answer("retry", "", FromOwner, ""))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, "commit:plan:"+ctxKey+":2", st.Question.Key, "a memoised retry never answers the next refusal")
	})
}
```

Fails without: TestRun_AManagersPlanEditIsCommitted: the plan's `Commit` removed (nothing committed), the head not taken from the commit (the next dispatch parks tree-moved), `Restory` not called (the range stays 100), or `CheckPlan` skipped when the plan is clean (`checks` is 0 in the second case). TestRun_AManagerStepThatChangesOtherPathsAsksTreeMoved: the strays check removed (the plan is committed and `checks` is 1), the plan left out of the exclusion (`p.md` named in the text), or the `continue` answer not reading the head (`headAt`) so the next dispatch parks again; the nested question counted by `ask` instead of `askNested` (the first assertion on `Row.Escalated` reads 2); the fake's `Clean` ignoring `f.paths` (the second park is missing). TestRun_AManagerStepThatMovesHeadAsksTreeMoved: the `moved != ""` term removed from the tree-moved condition (the plan is checked and committed on top of the manager's commit, or the run goes on silently), or `mgrhead:`/`mgrseen:` not read (`moved` always ""). TestRun_ARefusedAnswerSurvivesATreeMovedContinue: the `if refused != ""` return after the tree-moved `continue` removed from `afterStep` (that is the code before this fix, which returned no problem there: the refused `retry` is recorded as the answer and the developer resumed with it, so `managerRuns` holds 1 run, not 2 and the last case's run does not park on the judged question), or its `PlanOpen` left false (the carried plan edit is never committed in the third case, and never dropped in the last). TestRun_ARefusedAnswersPlanEditIsNotCommitted: the `refused` return placed after the `CheckPlan`/commit (the refused attempt commits the plan, so `committed` holds it in the second case and `checks` reads 2 in the first), or its `PlanOpen` dropped (the second case's edit is never dropped). TestRun_ARejectedPlanEditSurvivesARestartAtEverySave: `drop:` remembered before `DropPlanEdit` runs (a crash between them leaves the card's path with no diff), or the drop's step name taken from anything but the attempt's. TestRun_AFailingPlanEditGoesBackOnce: `carried` ignored (the fixed plan is never committed, as the second step did not touch it), the `Restory` error not turned into a problem (the run ends with an error instead of a card), `DropPlanEdit` not called or called with the first step's name, or a third attempt. TestRun_AHookRefusingThePlanCommit: `Refused` ignored (the commit is taken as made), the question key without its counter (the second refusal reads the first's `retry`), or `stop` not read back from the memo on the replay; `askNested` replaced by `ask` in `commit` (the `Row.Escalated` assertions read 2 on the parked pass).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestRun_AManagersPlanEdit|TestRun_AManagerStepThat|TestRun_AFailingPlanEdit|TestRun_ARefusedAnswer|TestRun_ARejectedPlanEdit|TestRun_AHookRefusingThePlanCommit'`

Expected: `TestRun_AManagersPlanEditIsCommitted/an_edited_plan` fails (`[]string{"p.md"}` expected, `[]string(nil)` actual; `Restory` never ran); the tree-moved tests fail with `Should be Parked`... (`Done`); the plan-failure tests fail with `Should have 2 item(s), but has 1`; the head-moved, refused-answer, tree-moved-continue and restart tests fail with `Should be Parked` (the run goes on to `Done`); the hook tests fail with `Should be Parked`; `FAIL github.com/aidan-bailey/loom/internal/flowrun`.

- [ ] **Step 3: Implement**

In `internal/flowrun/judge.go`, replace the stub:

```go
// afterStep is what the engine makes of what a manager step left: its
// plan problem and the head after the plan's commit. moved is "" or says HEAD
// moved during the step; refused is "" or the failure of an answer the
// question's kind refuses. Temporary stub: it finds nothing wrong but a
// refused answer; Task 2.5 replaces it.
func (e *track) afterStep(q Question, name string, changed []string, moved string, carried bool, refused string) (problemMemo, string, error) {
	return problemMemo{Text: refused}, "", nil
}
```

with:

```go
// afterStep is what the engine makes of what a manager step left (spec §5).
// State.Plan and State.Spec are repo-relative, clean paths, as `loom flow run
// start` normalises them, so they are compared with Dirty's paths as they
// are. Any path but the plan changed, or a HEAD that moved during the step (moved: the
// manager's git guard can be bypassed), asks tree-moved, and the engine
// changes none of it, the plan edit with it; after the owner's continue a
// refused answer (refused) is still the attempt's problem, with the plan edit
// open as it is below. Else a refused answer ends the attempt with the plan
// edit left open, uncommitted, for the next attempt or the drop; else
// check-plan runs on the plan, whether or not it
// was edited (a crash between the plan's commit and the save leaves it
// clean), Restory re-reads its stories, and the plan is committed when the
// step edited it (changed) or the attempt before left it edited and
// uncommitted (carried). It is the step's problem and the head after the
// plan's commit ("" when it made none).
func (e *track) afterStep(q Question, name string, changed []string, moved string, carried bool, refused string) (problemMemo, string, error) {
	plan := slices.Contains(changed, e.st.Plan)
	var strays []string
	for _, p := range changed {
		if p != e.st.Plan {
			strays = append(strays, p)
		}
	}
	if len(strays) > 0 || moved != "" {
		var why []string
		if moved != "" {
			why = append(why, moved)
		}
		if len(strays) > 0 {
			why = append(why, "it changed "+strings.Join(strays, ", "))
		}
		a, err := e.askNested(Question{Key: "tree:" + name, Kind: KindTreeMoved,
			Text: fmt.Sprintf("The manager's step %s left what the engine cannot account for, and the engine changed none of it: %s", name, strings.Join(why, "; "))})
		if err != nil {
			return problemMemo{}, "", err
		}
		if a == WordStop {
			return problemMemo{}, "", errStopped
		}
		if _, err = e.headAt("tree:" + name); err != nil {
			return problemMemo{}, "", err
		}
		if refused != "" { // a refused answer is never the answer, whatever else the step did
			return problemMemo{Text: refused, PlanOpen: plan || carried}, "", nil
		}
		return problemMemo{}, "", nil
	}
	open := plan || carried
	if refused != "" {
		return problemMemo{Text: refused, PlanOpen: open}, "", nil
	}
	stories, fails, err := e.fx.CheckPlan()
	if err != nil {
		return problemMemo{}, "", err
	}
	if fails != "" {
		return problemMemo{Text: "check-plan fails on the plan:\n" + strings.TrimSpace(fails), PlanOpen: open}, "", nil
	}
	kept, err := e.st.Restory(stories)
	if err != nil {
		return problemMemo{Text: "the plan's story list changed: " + err.Error(), PlanOpen: open}, "", nil
	}
	pm := problemMemo{Kept: kept}
	if !open {
		return pm, "", nil
	}
	head, err := e.commit(q.Key, "plan", e.st.Plan, "docs(flow): edit the plan for "+q.Key)
	return pm, head, err
}

// commit commits path alone with subject (what is "spec" or "plan", for the
// question's key) and is its head. A commit a hook refuses asks commit-failed
// as commit:<what>:<key>:<n>, n counting the refusals from 1 so that a
// memoized retry never answers the next one: retry commits again, stop stops.
func (e *track) commit(key, what, path, subject string) (string, error) {
	for c := 1; ; c++ {
		qk := fmt.Sprintf("commit:%s:%s:%d", what, key, c)
		var prior string
		if e.recall("q:"+qk, &prior) {
			if prior == WordStop {
				return "", errStopped
			}
			continue // retry: commit again
		}
		cm, err := e.fx.Commit(path, subject)
		if err != nil {
			return "", err
		}
		if cm.Refused == "" {
			return cm.Head, nil
		}
		_, err = e.askNested(Question{Key: qk, Kind: KindCommitFailed,
			Text: fmt.Sprintf("A hook refused the commit of the %s (%s); the end of its output:\n%s", what, path, strings.TrimSpace(cm.Refused))})
		return "", err // errParked: the question is the owner's
	}
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/`

Expected: `ok`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun): check and commit a manager's plan edit, and ask tree-moved or commit-failed" -- internal/flowrun/judge.go internal/flowrun/judge_test.go
```

### Task 2.6: The spec's answers: the amendments, the owner's answer, the heads and the replay

**Files:**
- Modify: `internal/flowrun/judge.go` (`amendSpec`, `restoreHeads`, `recordOwnerAnswer`)
- Modify: `internal/flowrun/engine.go:395-400` (`ask`'s recalled branch)
- Test: `internal/flowrun/judge_test.go`

- [ ] **Step 1: Write the failing tests**

Append to `internal/flowrun/judge_test.go` (its imports hold `fmt` and `slices` since Task 2.5):

```go
// The manager's AMEND: is recorded in the spec's answers and committed, and
// the commit is the run's head.
func TestRun_AnAnswerWithAnAmendmentIsRecordedInTheSpec(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
	drive(t, st, f, nil) // a tree-moved question fails the test: the commit is the run's head
	require.Equal(t, Done, st.Status)
	assert.Equal(t, []string{"- " + ctxKey + " (needs-context, Story 1): Which colour? -- manager: The colour is blue."}, f.specLines)
	assert.Equal(t, []string{"s.md"}, f.committed)
	assert.Equal(t, []string{"docs(flow): record the answer to " + ctxKey + " in the spec"}, f.subjects)
	runs := f.managerRuns()
	require.Len(t, runs, 1)
	assert.Contains(t, f.mgrBriefs[runs[0]], "None yet.")
}

// The owner's answer to a managed kind is appended to the spec and committed
// on the pass that reads it, once, however many passes replay it; an answer
// from the spec, or to a kind the manager is not asked, is not.
func TestRun_TheOwnersAnswerIsRecordedInTheSpec(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("OWNER: Which tint is it?", "READING: Blue once, teal once.", "RECOMMEND: blue")}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Empty(t, f.specLines, "nothing is recorded before the owner answers")
		return st, f
	}
	t.Run("the owner's", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("teal", "", FromOwner, ""))
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"- " + ctxKey + " (needs-context, Story 1): Which colour? -- owner: teal"}, f.specLines)
		assert.Equal(t, []string{"s.md"}, f.committed)
		assert.Len(t, f.managerRuns(), 1)
		st.Status, st.End = Running, ""
		require.NoError(t, runSettled(st, f)) // a replay of the whole run
		assert.Equal(t, Done, st.Status)
		assert.Len(t, f.specLines, 1, "appended once")
		assert.Equal(t, []string{"s.md"}, f.committed, "committed once")
	})
	t.Run("one from the spec", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("teal", "m", FromSpec, ""))
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Empty(t, f.specLines)
		assert.Empty(t, f.committed)
	})
	t.Run("a kind the manager is not asked", func(t *testing.T) {
		f := newFake()
		f.head = 3
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, KindTreeMoved, st.Question.Kind)
		require.NoError(t, st.Answer("continue", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Empty(t, f.specLines)
	})
}

// A hook refusing the spec's commit asks commit-failed too; the manager's
// answer is recorded once it is committed.
func TestRun_AHookRefusingTheSpecCommit(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
	f.refuse["s.md"] = 1
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, "commit:spec:"+ctxKey+":1", st.Question.Key)
	assert.Equal(t, KindCommitFailed, st.Question.Kind)
	assert.Empty(t, st.Answers, "the answer is recorded once the spec holds it")
	require.NoError(t, st.Answer("retry", "", FromOwner, ""))
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	assert.Equal(t, []string{"s.md"}, f.committed)
	assert.Len(t, f.specLines, 1)
	assert.Len(t, f.managerRuns(), 1)
	assert.Equal(t, FromManager, st.Answers[len(st.Answers)-1].From)
}

// A restart at every save of a manager's step that edits the plan and
// amends the spec submits and commits each once: every stage of an attempt
// is memoized before the next runs (spec §4, §5).
func TestRun_AManagersStepsReplayAtEverySave(t *testing.T) {
	script := func() (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		return st, f
	}
	st, f := script()
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	require.Equal(t, []string{"p.md", "s.md"}, f.committed)
	want := f.submits()
	slices.Sort(want)
	wantHead := f.head
	for k := 1; k <= f.saves; k++ {
		t.Run(fmt.Sprintf("a crash at save %d", k), func(t *testing.T) {
			st, f := script()
			f.failAt = k
			err := runSettled(st, f)
			for err != nil {
				require.ErrorIs(t, err, errCrash)
				if f.saved != nil {
					st = clone(f.saved) // the engine restarts from the file
				} else {
					st, _ = script()
				}
				err = runSettled(st, f)
			}
			require.Equal(t, Done, st.Status)
			assert.Equal(t, []string{"p.md", "s.md"}, f.committed, "each committed once")
			assert.Len(t, f.specLines, 1)
			assert.Equal(t, wantHead, f.head)
			got := f.submits()
			slices.Sort(got)
			assert.Equal(t, want, got)
			assert.Len(t, st.Answers, 1)
		})
	}
}
```

Fails without: TestRun_AnAnswerWithAnAmendmentIsRecordedInTheSpec: the `AmendSpec` call or the spec's `Commit` removed from `amendSpec`, or the head not taken from the commit (the next dispatch parks tree-moved). TestRun_TheOwnersAnswerIsRecordedInTheSpec: `recordOwnerAnswer` removed from `ask`'s recalled branch (nothing recorded), its `From == FromOwner` term removed (the answer from the spec is recorded too), its `Managed` term removed (the tree-moved answer is recorded), or the `amend:` memo not read (the replay appends and commits again). TestRun_AHookRefusingTheSpecCommit: the answer recorded before the spec's commit succeeds (the second assertion fails), or `commit` called with `"plan"` for the spec (the key reads `commit:plan:`). TestRun_AManagersStepsReplayAtEverySave: `head:amend:` remembered after `amend:` (a crash between them loses the head), the `amend:` memo set before the commit, the plan commit's head left out of `after:`, or the `mgrdirty:` reading, the `mgrhead:` reading or the `mgrseen:` reading not memoized (a crash after the plan's commit reads the moved HEAD and asks tree-moved, or the changed paths include the plan's own commit).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestRun_AnAnswerWithAnAmendment|TestRun_TheOwnersAnswer|TestRun_AHookRefusingTheSpecCommit|TestRun_AManagersStepsReplay'`

Expected: `TestRun_AnAnswerWithAnAmendmentIsRecordedInTheSpec` fails with `Not equal: expected: []string{"- ctx:r-s1-dev1:1 (needs-context, Story 1): Which colour? -- manager: The colour is blue."} actual: []string(nil)`; the owner's answer subtest fails the same way; `TestRun_AHookRefusingTheSpecCommit` fails with `Should be Parked`; `FAIL github.com/aidan-bailey/loom/internal/flowrun`.

- [ ] **Step 3: Implement**

In `internal/flowrun/judge.go`, replace the stub:

```go
// amendSpec records text, the manager's amendment or the owner's answer, in
// the spec's answers and commits the spec. Temporary stub: Task 2.6
// replaces it.
func (e *track) amendSpec(q Question, who, text string) error { return nil }
```

with:

```go
// amendSpec records text, the manager's amendment or the owner's answer
// (who says which), in the spec's answers and commits the spec, memoized as
// head:amend:<key> and then amend:<key>: a replay finds the commit and takes
// its head. The entry is one line (the Effects contract).
func (e *track) amendSpec(q Question, who, text string) error {
	var done bool
	if e.recall("amend:"+q.Key, &done) {
		var h string
		if e.recall("head:amend:"+q.Key, &h) && h != "" {
			e.head = h
		}
		return nil
	}
	story := ""
	if q.Story != "" {
		story = ", Story " + q.Story
	}
	entry := fmt.Sprintf("- %s (%s%s): %s -- %s: %s", q.Key, q.Kind, story, oneLine(q.Text), who, oneLine(text))
	if err := e.fx.AmendSpec(entry); err != nil {
		return err
	}
	head, err := e.commit(q.Key, "spec", e.st.Spec, "docs(flow): record the answer to "+q.Key+" in the spec")
	if err != nil {
		return err
	}
	if head != "" {
		e.head = head
	}
	if err := e.remember("head:amend:"+q.Key, head); err != nil {
		return err
	}
	return e.remember("amend:"+q.Key, true)
}

// restoreHeads sets the head the engine took for the question key, on a
// replay that skips the judge: a manager step's own tree decision, its plan's
// commit, the HEAD an answer took, and the spec's amendment, in that order.
func (e *track) restoreHeads(key string) {
	var h string
	for n := 1; n <= managerAttempts; n++ {
		if e.recall("head:tree:"+e.mgrStep(key, n), &h) && h != "" {
			e.head = h
		}
		if e.recall(fmt.Sprintf("after:%s:%d", key, n), &h) && h != "" {
			e.head = h
		}
	}
	if e.recall("took:"+key, &h) && h != "" {
		e.head = h // the manager's own commits, taken with its answer
	}
	if e.recall("head:amend:"+key, &h) && h != "" {
		e.head = h
	}
}

// recordOwnerAnswer appends the owner's answer to a Managed kind's question
// to the spec on the pass that reads it (spec §5), once: it is q's answer a,
// and a run with no spec, or an answer from another source, records none.
func (e *track) recordOwnerAnswer(q Question, a string) error {
	if !Managed(q.Kind) || e.st.Spec == "" {
		return nil
	}
	for i := len(e.st.Answers) - 1; i >= 0; i-- {
		if got := e.st.Answers[i]; got.Key == q.Key {
			if got.From != FromOwner {
				return nil
			}
			return e.amendSpec(q, FromOwner, a)
		}
	}
	return nil
}
```

`internal/flowrun/engine.go`, `ask`'s recalled branch. Replace:

```go
	if e.recall("q:"+q.Key, &a) {
		var head string
		if e.lane == nil && e.recall("took:"+q.Key, &head) {
			e.head = head // the manager's own commits, taken with its answer
		}
		return a, nil
	}
```

with:

```go
	if e.recall("q:"+q.Key, &a) {
		if e.lane == nil {
			e.restoreHeads(q.Key)
			if err := e.recordOwnerAnswer(q, a); err != nil {
				return "", err
			}
		}
		return a, nil
	}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/`

Expected: `ok`. Then, since the package's rules require it for a change to the engine's concurrency-adjacent code, `CC=clang CGO_ENABLED=1 go test -race ./internal/flowrun/` prints `ok` (drop `CC=clang` where gcc exists).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun): record the manager's amendments and the owner's answers in the spec, and take their commits as the head" -- internal/flowrun/judge.go internal/flowrun/engine.go internal/flowrun/judge_test.go
```

### Task 2.7: The record's line, and the package docs

**Files:**
- Modify: `internal/flowrun/record.go:94-111`
- Modify: `internal/flowrun/testdata/record.golden:30`
- Modify: `internal/cli/flow_run_test.go:207`
- Modify: `flow/plugin/docs/records.md:52-54`
- Modify: `internal/flowrun/README.md:3`, `:12-14`
- Modify: `internal/flowrun/CLAUDE.md:3`, `:15`
- Test: `internal/flowrun/record_test.go`

- [ ] **Step 1: Write the failing test**

Append to `internal/flowrun/record_test.go`:

```go
// The record counts answers by source: the manager's (the engine's judge,
// and its usage-limit policy), the spec's (an older run's manager session),
// the owner's.
func TestRecord_CountsAnswersBySource(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	st.Answers = []Answer{
		{Question: Question{Kind: KindNeedsContext, Story: "1", Text: "Which?"}, Answer: "blue", From: FromManager},
		{Question: Question{Kind: KindBlocked, Story: "1", Text: "Which store?"}, Answer: "The cache.", From: FromOwner},
		{Question: Question{Kind: KindGateFailure, Story: "1", Text: "A gate."}, Answer: "retry", From: FromSpec},
		{Question: Question{Kind: KindAgentFailed, Story: "1", Text: "Failed."}, Answer: "retry", From: FromManager},
	}
	got := Record(st, RecordInputs{})
	assert.Contains(t, got, "- Questions: 4; answered by the manager: 2; from the spec: 1; by the owner: 1.\n")
	assert.Contains(t, got, "- Asked (needs-context, Story 1): Which?\n  Answered by the manager: blue\n")
	assert.Contains(t, got, "  Answered by the owner: The cache.\n")
	assert.Contains(t, got, "  Answered from the spec: retry\n")
}
```

Fails without: TestRecord_CountsAnswersBySource: the `FromManager` case removed from the counting switch (the manager's answers count as the owner's), or from the `by` switch (they read `by the owner`). `TestRecord` fails on the golden's line until it is updated.

In `internal/flowrun/testdata/record.golden`, replace the line:

```
- Questions: 4; answered from the spec: 3; by the owner: 1.
```

with:

```
- Questions: 4; answered by the manager: 0; from the spec: 3; by the owner: 1.
```

In `internal/cli/flow_run_test.go`, replace:

```go
	assert.Contains(t, text, "- Questions: 1; answered from the spec: 0; by the owner: 1.")
```

with:

```go
	assert.Contains(t, text, "- Questions: 1; answered by the manager: 0; from the spec: 0; by the owner: 1.")
```

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run 'TestRecord'`

Expected: `TestRecord_CountsAnswersBySource` fails with `Should contain: "- Questions: 4; answered by the manager: 2; from the spec: 1; by the owner: 1.\n"` and `TestRecord` fails on the golden line (`- Questions: 4; answered from the spec: 3; by the owner: 1.` against the new golden); `FAIL`.

- [ ] **Step 3: Implement**

`internal/flowrun/record.go`: the count. Replace:

```go
	if len(st.Answers) > 0 {
		spec := 0
		for _, a := range st.Answers {
			if a.From == FromSpec {
				spec++
			}
		}
		fmt.Fprintf(&b, "- Questions: %d; answered from the spec: %d; by the owner: %d.\n", len(st.Answers), spec, len(st.Answers)-spec)
	}
```

with:

```go
	if len(st.Answers) > 0 {
		manager, spec := 0, 0
		for _, a := range st.Answers {
			switch a.From {
			case FromManager:
				manager++
			case FromSpec:
				spec++
			}
		}
		fmt.Fprintf(&b, "- Questions: %d; answered by the manager: %d; from the spec: %d; by the owner: %d.\n", len(st.Answers), manager, spec, len(st.Answers)-manager-spec)
	}
```

and each question's source. Replace:

```go
		by := "by the owner"
		if a.From == FromSpec {
			by = "from the spec"
		}
```

with:

```go
		by := "by the owner"
		switch a.From {
		case FromSpec:
			by = "from the spec"
		case FromManager:
			by = "by the manager"
		}
```

`flow/plugin/docs/records.md`. Replace:

```
     with the count of questions answered from the spec and by the owner
     (`loom flow run answer --from`), then list every question with its
     answer and where it came from.
```

with:

```
     with the line `- Questions: N; answered by the manager: M; from the spec:
     S; by the owner: O.` (by the manager: the engine's own `flow:manager`
     judge, and its usage-limit policy; from the spec: an older run's manager
     session, `loom flow run answer --from spec`; by the owner:
     `--from owner`), then list every question with its answer and where it
     came from.
```

`internal/flowrun/README.md`, its opening paragraph. Replace:

```
and sends every judgement to the manager as a question.
```

with:

```
and asks the headless manager each judgement first, parking the run for the owner's card only when the manager can't answer.
```

`internal/flowrun/README.md`. Replace (the end of the Parking bullet's kind list):

```
`docs-strayed`, `usage-limit`). `Run` saves it and returns.
```

with:

```
`docs-strayed`, `usage-limit`, `lane`, `commit-failed`). `Run` saves it and returns.
```

and insert, before the `- **Plan edits.**` bullet, replacing:

```
- **Plan edits.** A story's `Line` and `End`
```

with:

```
- **The judge.** `track.ask` asks the manager before it parks (`judge.go`, spec §4–§6). A `Managed` kind on the main track of a run with a spec runs the `flow:manager` agent as a step named by `mgrStep` (`<run>-[s<id>-|final-]mgr-<8 hex of the key's SHA-256>-<n>`, a pure function of the key and the attempt, read back by `StepOf` as `KindMgr`); its report is a `Verdict` (`ParseVerdict`: `ANSWER:` with `AMEND:`, or `OWNER:` with `READING:` and `RECOMMEND:`). An `ANSWER:` is recorded as the question's answer from `FromManager` (in the spec's `## Answers` when it has an `AMEND:`); anything else parks the question with `Ask`, `Reading` and `Recommend`. A report that stops on a usage limit or an API error is resumed (`outlast`) before it is read. The step's memo keys, written in this order: `mgrdirty:<key>:<n>` (`Dirty` before), `mgrhead:` (HEAD before), `mgr:` (the verdict) and `mgrpath:`, `changed:` (the paths it added), `mgrseen:` (HEAD after), `problem:` and `after:` (what `afterStep` made of its plan edit: check-plan, `Restory`, the plan's commit and its head). `State.Plan` and `State.Spec` are repo-relative, clean paths (`loom flow run start` normalises them), and the judge compares them with `Dirty`'s paths as they are. Any other changed path, or a HEAD that moved during the step, asks `tree-moved` (as a nested question, `askNested`, which `Row.Escalated` does not count again); a failing check, a changed story list or an answer `CheckAnswer` refuses (its plan edit left open, not committed; a refused answer is the attempt's problem after a `tree-moved` `continue` too, never the recorded answer) goes back once as `earlier`, then parks with the edit saved by `DropPlanEdit`, which the effect keeps when replayed. A commit a hook refuses asks `commit-failed` (`commit:<spec|plan>:<key>:<n>`). The owner's answer to a managed kind is appended to the spec and committed on the pass that reads it (`recordOwnerAnswer`, `amend:` and `head:amend:`). `usage-limit` is answered `wait` by policy for a known reset not hit before; `lane`, `tree-moved`, `commit-failed`, a lane track's question and a run with no spec park for the owner with no manager call. `Question.Ask`, `Reading` and `Recommend` carry the manager's wording to the owner's card; `AnswerForm` gives a kind's words and whether it takes text; `State.AutoResumed` is set by `loom flow run resume --auto` (part 1, Story 3) and cleared by `wait` when the first step the engine dispatched ends.
- **Plan edits.** A story's `Line` and `End`
```

and replace, at the end of the Records and names bullet:

```
`TestStepOf_ParsesEveryNameTheEngineSubmits` drives the engine and parses every name it recorded.
```

with:

```
`TestStepOf_ParsesEveryNameTheEngineSubmits` drives the engine and parses every name it recorded. A `commit-failed` question's key is read back as the question it was recording.
```

`internal/flowrun/CLAUDE.md`. Replace the first paragraph's clause:

```
and parks the run on every judgement for the manager;
```

with:

```
and asks the headless `flow:manager` each judgement the engine would park on, parking the run only for the owner;
```

and add the two rules before `## Pointers`. Replace:

```
## Pointers
```

with:

```
- **Name a manager step from its question's key and attempt (`mgrStep`), never from `next`, and memoize each stage of an attempt (`mgrdirty:`, `mgrhead:`, `mgr:`, `changed:`, `mgrseen:`, `problem:`, `after:`, `amend:`, `head:amend:`) before the next one runs.** A replay skips answered questions, so a per-pass count reuses an ended run's step name and follows its report, and an unmemoized `Dirty` reading or commit takes another path on replay: a spec or plan commit made twice, or a park on the engine's own change, silently. **Enforced** by `TestRun_AManagersStepsReplayAtEverySave` and `TestRun_TheManagersStepsAreNamedByTheirScope`.
- **Ask the manager only about a `Managed` kind, on the main track, in a run with a spec; park `lane`, `tree-moved`, `commit-failed`, a lane track's question and a spec-less run's at once, with no manager call.** The manager runs in the session's worktree, where a lane track's partner is editing and `AmendSpec` has no file to write, so a call there reads the partner's files as the manager's and moves HEAD under it, silently. **Enforced** by `TestRun_PolicyKindsParkWithoutTheManager`, `TestRun_ARunWithNoSpecParksAtOnce` and `TestRun_ALaneQuestionParksWhileItsPartnerWorks`.

## Pointers
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test -timeout 30m ./internal/flowrun/ ./internal/cli/ ./internal/flowview/`

Expected: `ok` for all three. Then `go run ./tools/claudemd -v` shows `internal/flowrun/CLAUDE.md` within its budgets, and `CGO_ENABLED=0 go test -run TestRepo_ClaudeMDStructure .` (the repo's doc lint, in the root package) prints `ok`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowrun): count the record's answers by source, and document the judge" -- internal/flowrun/record.go internal/flowrun/record_test.go internal/flowrun/testdata/record.golden internal/cli/flow_run_test.go flow/plugin/docs/records.md internal/flowrun/README.md internal/flowrun/CLAUDE.md
```

## Story 3: The engine's effects and commands, and a skill that only starts the run

- **Developer:** intermediate-dev
- **Files:** `internal/cli/flow_run_fx.go`, `internal/cli/flow_run_judge.go`, `internal/cli/flow_run_judge_test.go`, `internal/cli/flow_run.go`, `internal/cli/flow_run_test.go`, `internal/cli/flow_agent_exec.go`, `internal/cli/flow_agent.go`, `internal/cli/flow_agent_test.go`, `internal/flowrun/records.go`, `internal/flowrun/records_test.go`, `internal/cli/README.md`, `internal/cli/CLAUDE.md`, `docs/claude/flow-agent-jobs.md`, `flow/plugin/skills/run/SKILL.md`, `flow/plugin/docs/dispatch.md`, `flow/plugin/docs/records.md`, `flow/plugin/skills/retro/SKILL.md`, `flow/README.md`, `USAGE.md`
- **Interfaces:** exposes `answer --key`, `resume --auto` with their refusal texts and exit codes, `AgentRecord.Prefix` and `AgentRecord.Plan`; uses Story 2's `Effects` methods, `Committed`, `State.AutoResumed` and Story 1's `LOOM_FLOW_PLAN` and `flow:manager`
- **Verify:** `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowrun/`
- **Review:** deep
- **Form:** full

The run engine's judge step (Story 2) calls seven effects that `runFX` holds as temporary stubs; this story replaces them with the real ones and adds the two flags the daemon's cards need. The manager's agent run is started with its prefix file (`git show <State.Base>:<State.Spec>`, written to `<agents dir>/<name>/prefix.md`), `LOOM_FLOW_PLAN` and a `manager` case in `rolePreamble` that names the report lines; the agent run's record keeps both (`AgentRecord.Prefix` and `Plan`), so a retry after a usage limit or an API error, and a resume, pass them again. `Answers` and `AmendSpec` read and append the spec's `## Answers` section; `Dirty`, `CheckPlan`, `Commit` and `DropPlanEdit` run over the tools and the git the fx already holds. `loom flow run answer` gains `--key`, `loom flow run resume` gains `--auto` (the daemon's automatic resume, once per loss: Story 2's engine clears `State.AutoResumed` on its first save after a step ends, so a later loss is resumed again and a second loss before any progress is the owner's), and the `engine` and `cancel` commands commit the record's in-repo copy by pathspec when the profile names a directory. `loom flow run start` stores the plan and spec as clean repo-relative paths however they were typed, every `loom flow run` command works from the repository's top, and `show` and `wait` print the manager's ask, reading and recommendation, which a terminal owner would otherwise never see. `/flow:run` shrinks to starting the run and naming the board, and the dispatch guide, the records guide, the README and USAGE say who answers now. The effects live in a new file, `internal/cli/flow_run_judge.go`, beside the stubs they replace; the test fixture (`runFixture`) gains the spec file and the git identity a production repo has, in the task that makes the effects real (Task 3.5). No code here holds a landmine marker, so the developer runs at the story's default effort.

### Task 3.1: `answer --key` and `resume --auto`

**Files:**
- Modify: `internal/cli/flow_run.go:749-755` (`newFlowRunAnswerCmd`'s head), `:795-797`, `:843-844`, `:922-970` (`newFlowRunResumeCmd`)
- Create: `internal/cli/flow_run_judge_test.go`

`cancel` is not edited here: Story 2 owns `agentRecorded` and the guard that lets `cancel` skip a last agent step with no record (the judge names its manager step in `State.Agents` before the agent exists), and its tests.

- [ ] **Step 1: Write the failing tests**

Create `internal/cli/flow_run_judge_test.go`:

```go
package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parkedRun is the run "plan" of Story 2's question, started and run to its
// park, and the path of its state file. Until Task 3.5 gives the fixture a
// spec, the judge's stubs park it; after it, the real effects do, through a
// manager step that can't start (the fixture has no manager agent).
func parkedRun(t *testing.T) (*testDaemon, string) {
	t.Helper()
	d, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	return d, filepath.Join(state, "runs", "plan.json")
}

// An answer that names the question it answers lands only on that one: a
// daemon that sends a card's key never answers a question the card's reader
// did not see (flow pipeline spec §7).
func TestFlowRun_AnAnswerNamesTheQuestionItAnswers(t *testing.T) {
	_, path := parkedRun(t)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)
	key := st.Question.Key

	_, _, err = runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", "not-"+key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run answer: plan's open question is "+key+", not not-"+key+"; nothing was answered")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Parked, st.Status, "the run stays parked")
	assert.Empty(t, st.Answers, "nothing was answered")

	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", key)
	require.NoError(t, err, out)
	assert.Regexp(t, `^answered plan: engine job \d+\n$`, out)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	require.Len(t, st.Answers, 1)
	assert.Equal(t, key, st.Answers[0].Key)
	assert.Equal(t, "Blue.", st.Answers[0].Answer)
}

// The daemon's automatic resume goes through the lock and records itself: a
// lost engine is queued again once per loss. A second loss before the resumed
// engine has made progress is refused (Story 2's engine clears the flag on its
// first save after a step ends, which no engine ran here), and a loss after
// that progress is resumed again. The plain resume, which the engine-lost card
// runs, is not held to the flag.
func TestFlowRun_ResumeAutoResumesALostEngineOncePerLoss(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan") // the engine job (`true`) ended without parking: lost
	assert.Equal(t, 1, exitCode(t, err), out)

	out, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 2\n", out)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	assert.True(t, st.AutoResumed, "set in the save that queued the engine")
	assert.Equal(t, int64(2), st.Engine)

	out, _, err = runRun(t, "", "wait", "plan") // lost again
	assert.Equal(t, 1, exitCode(t, err), out)
	_, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run resume: the daemon already resumed plan once")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, int64(2), st.Engine, "no engine was queued by the refused resume")

	st.AutoResumed = false // what Story 2's engine does on its first save after a step ends: the loss that follows is a new one
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 3\n", out, "a later loss is resumed again")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.True(t, st.AutoResumed, "set again by that resume")

	out, _, err = runRun(t, "", "wait", "plan") // lost a third time, the flag set
	assert.Equal(t, 1, exitCode(t, err), out)
	out, _, err = runRun(t, "", "resume", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 4\n", out, "the plain resume still works after the automatic one")
}

// --auto decides under the lock whether the engine is lost, and does nothing
// when it is not: a run that isn't running, or whose engine job hasn't ended,
// exits 0 with its own words and sets nothing.
func TestFlowRun_ResumeAutoLeavesARunWhoseEngineIsNotLost(t *testing.T) {
	notLost := "loom flow run resume: plan's engine is not lost; nothing was resumed\n"
	t.Run("a parked run", func(t *testing.T) {
		_, path := parkedRun(t)
		out, _, err := runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out)
		st, err := flowrun.Load(path)
		require.NoError(t, err)
		assert.Equal(t, flowrun.Parked, st.Status)
		assert.False(t, st.AutoResumed)
	})
	t.Run("an engine job that is still running", func(t *testing.T) {
		_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
		engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)

		out, _, err := runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out)
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		assert.Equal(t, int64(1), st.Engine, "no second engine was queued")
		assert.False(t, st.AutoResumed)
		_, _, err = runRun(t, "", "resume", "plan")
		assert.Equal(t, exitUsage, exitCode(t, err), "the plain resume still refuses an engine that hasn't ended")

		_, _, err = runRun(t, "", "cancel", "plan") // ends the sleeping engine job
		require.NoError(t, err)
	})
	t.Run("an engine job that runs after the daemon already resumed the run", func(t *testing.T) {
		// The race the order of the checks guards: the daemon judged engine job N lost,
		// then the owner's plain resume queued job N+1 before --auto took the lock.
		_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "wait", "plan") // job 1 ended: lost
		assert.Equal(t, 1, exitCode(t, err))
		_, _, err = runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "wait", "plan") // job 2 ended: lost again
		assert.Equal(t, 1, exitCode(t, err))

		engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it
		out, _, err := runRun(t, "", "resume", "plan")
		require.NoError(t, err, out)
		assert.Equal(t, "resumed plan: engine job 3\n", out)

		out, _, err = runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out, "an engine that runs is not lost, whether or not the daemon already resumed the run")
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		assert.Equal(t, int64(3), st.Engine, "no fourth engine")
		assert.True(t, st.AutoResumed, "the flag is untouched")

		_, _, err = runRun(t, "", "cancel", "plan") // ends the sleeping engine job
		require.NoError(t, err)
	})
}

// A resume whose state can't be saved after the engine was queued cancels that
// engine job: neither the state nor the flag names it, so the daemon, which
// sees the old finished job as the run's engine, would resume onto a live one.
func TestFlowRun_ResumeAutoCancelsTheEngineItQueuedWhenTheStateWontSave(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root process writes into a read-only directory")
	}
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	runs := filepath.Join(state, "runs")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "wait", "plan") // the engine job (`true`) ended without parking: lost
	assert.Equal(t, 1, exitCode(t, err))
	engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it

	require.NoError(t, os.Chmod(runs, 0o500))
	t.Cleanup(func() { _ = os.Chmod(runs, 0o700) })
	_, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.Error(t, err)
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "the state")
	require.NoError(t, os.Chmod(runs, 0o700))

	assert.Equal(t, sched.Cancelled, d.waitFinished(t, 2).State, "the engine the failed save left unnamed was cancelled, not left to run")
	st, err := flowrun.Load(filepath.Join(runs, "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, int64(1), st.Engine)
	assert.False(t, st.AutoResumed)
}
```

Fails without: TestFlowRun_AnAnswerNamesTheQuestionItAnswers: the `key != "" && st.Question.Key != key` refusal removed (the wrong-key answer succeeds, so `require.Error` fails), or the comparison inverted (the matching key is refused). TestFlowRun_ResumeAutoResumesALostEngineOncePerLoss: `st.AutoResumed = true` removed (the second `--auto` queues job 3 instead of refusing, so `require.Error` fails), the `auto &&` term dropped from the refusal (the plain resume at the end is refused too, which its assertion catches), the refusal made to hold after the flag is cleared (the `--auto` that must queue job 3 is refused), or the refusal moved before the engine-alive check (the next test's last subtest catches it). TestFlowRun_ResumeAutoLeavesARunWhoseEngineIsNotLost: the `auto` branch for a run that isn't running removed (a parked run exits 2 with "resume queues the engine of a running run"), the `auto` branch for an engine that hasn't ended removed (exit 2 with "which hasn't ended"), `--auto` made to set `AutoResumed` on those paths (the `assert.False` lines), or the `auto && st.AutoResumed` refusal moved ahead of the engine-alive check (the last subtest's `--auto` meets a live engine with the flag set and exits 2 instead of 0). TestFlowRun_ResumeAutoCancelsTheEngineItQueuedWhenTheStateWontSave: the `cancelJobs` call after the failed save removed (job 2 runs its `sleep 20` to the end, so its state is Done, not Cancelled).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_AnAnswerNamesTheQuestionItAnswers|TestFlowRun_ResumeAuto'`

Expected: the build fails with `st.AutoResumed undefined (type *flowrun.State has no field or method AutoResumed)` if Story 2 has not landed in this tree, otherwise the tests fail with `unknown flag: --key` (the first) and `unknown flag: --auto` (the others).

- [ ] **Step 3: Implement**

`internal/cli/flow_run.go`, `answer`'s head. Replace:

```go
func newFlowRunAnswerCmd() *cobra.Command {
	var from string
	cmd := &cobra.Command{
		Use:   "answer RUN --from spec|owner < ANSWER",
		Short: "Answer a parked run's question, on stdin, and queue its engine again",
		Long: "--from says where the answer came from: spec when you settled it without the owner (from the spec, " +
			"the plan or the code), owner when you asked the owner. The run's record counts them.",
```

with:

```go
func newFlowRunAnswerCmd() *cobra.Command {
	var from, key string
	cmd := &cobra.Command{
		Use:   "answer RUN --from spec|owner [--key KEY] < ANSWER",
		Short: "Answer a parked run's question, on stdin, and queue its engine again",
		Long: "--from says where the answer came from: spec when you settled it without the owner (from the spec, " +
			"the plan or the code), owner when you asked the owner. The run's record counts them. --key answers only " +
			"the question with that key: when the run's open question has another, it refuses and nothing is answered.",
```

Replace:

```go
			if st.Status != flowrun.Parked || st.Question == nil {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: %s is %s; only a parked run takes an answer", id, st.Status)}
			}
```

with:

```go
			if st.Status != flowrun.Parked || st.Question == nil {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: %s is %s; only a parked run takes an answer", id, st.Status)}
			}
			if key != "" && st.Question.Key != key {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run answer: %s's open question is %s, not %s; nothing was answered", id, st.Question.Key, key)}
			}
```

Replace:

```go
	cmd.Flags().StringVar(&from, "from", "", "Where the answer came from: spec (settled without the owner) or owner (you asked the owner)")
	return cmd
```

with:

```go
	cmd.Flags().StringVar(&from, "from", "", "Where the answer came from: spec (settled without the owner) or owner (you asked the owner)")
	cmd.Flags().StringVar(&key, "key", "", "The key of the question this answers: refuse when the run's open question has another")
	return cmd
```

`internal/cli/flow_run.go`, `resume`. Replace:

```go
func newFlowRunResumeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "resume [RUN]",
		Short: "Queue a running run's engine again after it was lost",
		Args:  cobra.MaximumNArgs(1),
```

with:

```go
func newFlowRunResumeCmd() *cobra.Command {
	var auto bool
	cmd := &cobra.Command{
		Use:   "resume [RUN] [--auto]",
		Short: "Queue a running run's engine again after it was lost",
		Long: "--auto is the daemon's automatic resume of a lost engine, once per loss: under the run's lock it does nothing, " +
			"and exits 0, when the run isn't running or its engine job hasn't ended; it refuses (exit 2) when the daemon " +
			"already resumed the run and the resumed engine has made no progress since (the engine clears the record of " +
			"the resume on its first save after a step ends); otherwise it queues the engine and records the resume in the run's state.",
		Args: cobra.MaximumNArgs(1),
```

Replace:

```go
			if st.Status != flowrun.Running {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: %s is %s; resume queues the engine of a running run (a parked one takes loom flow run answer)", id, st.Status)}
			}
			return flowDaemon(c, func(d *client) error {
				if v, ok := jobOf(d.Queue(), sched.JobID(st.Engine)); ok && !v.State.Finished() {
					return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: the engine of %s is job %d, which hasn't ended", id, v.ID)}
				}
				if err := d.queueEngine(st, cwd); err != nil {
					return err
				}
				if err := flowrun.Save(runStatePath(dirs.runs, id), st); err != nil {
```

with:

```go
			notLost := fmt.Sprintf("loom flow run resume: %s's engine is not lost; nothing was resumed\n", id)
			if st.Status != flowrun.Running {
				if auto {
					fmt.Fprint(c.OutOrStdout(), notLost)
					return nil
				}
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: %s is %s; resume queues the engine of a running run (a parked one takes loom flow run answer)", id, st.Status)}
			}
			return flowDaemon(c, func(d *client) error {
				if v, ok := jobOf(d.Queue(), sched.JobID(st.Engine)); ok && !v.State.Finished() {
					if auto {
						fmt.Fprint(c.OutOrStdout(), notLost)
						return nil
					}
					return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: the engine of %s is job %d, which hasn't ended", id, v.ID)}
				}
				if auto && st.AutoResumed {
					return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run resume: the daemon already resumed %s once", id)}
				}
				if err := d.queueEngine(st, cwd); err != nil {
					return err
				}
				if auto {
					st.AutoResumed = true // in the save that follows the queueing: a loss before the engine makes progress is the owner's
				}
				if err := flowrun.Save(runStatePath(dirs.runs, id), st); err != nil {
					_ = d.cancelJobs([]sched.JobID{sched.JobID(st.Engine)}) // the state names the old, ended engine: a live one it doesn't name would be resumed onto
```

Replace:

```go
				fmt.Fprintf(c.OutOrStdout(), "resumed %s: engine job %d\n", id, st.Engine)
				return nil
			})
		},
	}
}
```

with:

```go
				fmt.Fprintf(c.OutOrStdout(), "resumed %s: engine job %d\n", id, st.Engine)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&auto, "auto", false, "The daemon's automatic resume, once per loss: do nothing for an engine that isn't lost, refuse a run the daemon resumed whose engine has made no progress since")
	return cmd
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_AnAnswerNamesTheQuestionItAnswers|TestFlowRun_ResumeAuto|TestFlowRun_Refusals|TestFlowRun_CancelEnds|TestFlowRun_LostEngineSaysResume'` (the test that cancels the engine of a failed save is skipped when the tests run as root)

Expected: `ok  github.com/aidan-bailey/loom/internal/cli`.

- [ ] **Step 5: Commit**

```bash
git add -N internal/cli/flow_run_judge_test.go
git commit -m "feat(cli): answer --key refuses another question, and resume --auto resumes a lost engine once per loss" -- internal/cli/flow_run.go internal/cli/flow_run_judge_test.go
```

### Task 3.2: The manager's launch: its prefix file and its plan, on a first run and on a resume

**Files:**
- Modify: `internal/flowrun/records.go:64-65`
- Modify: `internal/cli/flow_agent_exec.go:51`, `:70`, `:78-84`, `:86-88`, `:186-190`, `:386-389`, `:408-409`
- Modify: `internal/cli/flow_agent.go:90`, `:152-157` (`queueAgent`), `:359`, `:366` (`answerArgv`)
- Modify: `internal/cli/flow_run_fx.go:102`
- Modify: `internal/cli/flow_agent_test.go:607`, `:626`, `:628`
- Modify: `internal/cli/CLAUDE.md:38`, `docs/claude/flow-agent-jobs.md`
- Test: `internal/flowrun/records_test.go`, `internal/cli/flow_run_judge_test.go`

- [ ] **Step 1: Write the failing tests**

`internal/flowrun/records_test.go`. Replace the import block:

```go
import (
	"os"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

with:

```go
import (
	"encoding/json"
	"os"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Replace:

```go
func TestGateRecord_SaveLoadAndVerdicts(t *testing.T) {
```

with:

```go
// A manager's run keeps its prefix file's path and its plan's, which a retry
// and a resume read back; a record without them leaves the keys out.
func TestAgentRecord_KeepsTheManagersPrefixAndPlan(t *testing.T) {
	dir := t.TempDir()
	rec := &AgentRecord{Schema: AgentSchema, ID: "r-mgr-00000000-1", Role: "manager", Status: AgentRunning, Jobs: []AgentRecordJob{{ID: 3}},
		Prefix: "/state/agents/r-mgr-00000000-1/prefix.md", Plan: "/w/docs/plan.md"}
	require.NoError(t, SaveAgent(dir, rec))
	got, err := LoadAgent(dir, rec.ID)
	require.NoError(t, err)
	assert.Equal(t, rec.Prefix, got.Prefix)
	assert.Equal(t, rec.Plan, got.Plan)

	plain := &AgentRecord{Schema: AgentSchema, ID: "r-s1-dev1", Role: "intermediate-dev", Status: AgentRunning, Jobs: []AgentRecordJob{{ID: 4}}}
	require.NoError(t, SaveAgent(dir, plain))
	raw, err := os.ReadFile(AgentPath(dir, plain.ID))
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(raw, &keys))
	assert.NotContains(t, keys, "prefix")
	assert.NotContains(t, keys, "plan")
}

func TestGateRecord_SaveLoadAndVerdicts(t *testing.T) {
```

Fails without: TestAgentRecord_KeepsTheManagersPrefixAndPlan: the `Prefix` or `Plan` field removed from `AgentRecord` (the test does not build), or its `omitempty` dropped (a plain record's keys are present, so `NotContains` fails).

`internal/cli/flow_run_judge_test.go`. Replace the import block:

```go
import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

with:

```go
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Append to `internal/cli/flow_run_judge_test.go`:

```go
// The manager's report lines are named in its run's preamble, and no other
// role's preamble carries them.
func TestRolePreamble_TheManagersNamesItsReportLines(t *testing.T) {
	p := rolePreamble("manager")
	assert.True(t, strings.HasPrefix(p, headlessPreamble), "after the headless preamble")
	for _, line := range []string{"ANSWER:", "AMEND:", "OWNER:", "READING:", "RECOMMEND:", "STATUS: DONE"} {
		assert.Contains(t, p, line)
	}
	for _, role := range []string{"intermediate-dev", "story-reviewer", "doc-writer", "recon"} {
		assert.NotContains(t, rolePreamble(role), "RECOMMEND:", role)
	}
}

// agentCommand passes the prefix file as the appended system prompt, and
// only when there is one.
func TestAgentCommand_PassesThePrefixFileOnlyWhenThereIsOne(t *testing.T) {
	with := agentCommand("claude", "manager", "low", 40, "auto", "/root", "{}", "Go.", "", nil, "/p/prefix.md")
	assert.Contains(t, "\n"+strings.Join(with, "\n")+"\n", "\n--append-system-prompt-file\n/p/prefix.md\n")
	without := agentCommand("claude", "manager", "low", 40, "auto", "/root", "{}", "Go.", "", nil, "")
	assert.NotContains(t, without, "--append-system-prompt-file")
}

// A manager's resume, and its retry from the brief after a limit that left
// no session, pass its prefix again, and its job's environment carries its
// plan: only its own, whatever the submitter's environment holds.
func TestAnswerArgv_KeepsTheManagersPrefixAndPlan(t *testing.T) {
	agentFixture(t, "manager")
	root := os.Getenv(flow.EnvRoot)
	prefix := "/state/agents/r-s1-mgr-0f0f0f0f-1/prefix.md"
	run := &agentRun{ID: "r-s1-mgr-0f0f0f0f-1", Role: "manager", Cwd: t.TempDir(), Session: "sess-1", Status: "NEEDS_CONTEXT",
		Prefix: prefix, Plan: "/w/docs/plan.md"}
	flag := "\n--append-system-prompt-file\n" + prefix + "\n"

	argv, err := answerArgv(run, root, "Blue.")
	require.NoError(t, err)
	assert.Contains(t, "\n"+strings.Join(argv, "\n")+"\n", flag, "a resume passes the prefix again")

	brief := filepath.Join(t.TempDir(), "brief.md")
	require.NoError(t, os.WriteFile(brief, []byte("Judge it."), 0o600))
	run.Session, run.Status, run.Brief = "", flowrun.AgentUsageLimit, brief
	argv, err = answerArgv(run, root, "Go on.")
	require.NoError(t, err)
	assert.Contains(t, "\n"+strings.Join(argv, "\n")+"\n", flag, "a retry from the brief passes it too")

	run.Prefix = ""
	argv, err = answerArgv(run, root, "Go on.")
	require.NoError(t, err)
	assert.NotContains(t, argv, "--append-system-prompt-file", "a run with no prefix passes none")

	env := []string{"PATH=/bin", envFlowPlan + "=/stray/plan.md"}
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=manager", "LOOM_FLOW_PLAN=/w/docs/plan.md"}, agentJobEnv(env, run, ""),
		"the record's plan replaces the submitter's")
	run.Plan = ""
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=manager"}, agentJobEnv(env, run, ""),
		"a run with no plan carries none, a stray value dropped")
}
```

Fails without: TestRolePreamble_TheManagersNamesItsReportLines: the `manager` case missing from `rolePreamble` (it returns the bare headless preamble, with no `RECOMMEND:`), or the case added for every role (the other roles' `NotContains` fails). TestAgentCommand_PassesThePrefixFileOnlyWhenThereIsOne: the `--append-system-prompt-file` argument not added, or added when `prefix` is "". TestAnswerArgv_KeepsTheManagersPrefixAndPlan: `run.Prefix` not passed on in `answerArgv`'s resume branch or in its retry branch (each `Contains` fails), `agentJobEnv` not appending `run.Plan` (the first `Equal` fails), or `agentEnv` not dropping a stray `LOOM_FLOW_PLAN` (the second `Equal` keeps `/stray/plan.md`).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run TestAgentRecord_KeepsTheManagersPrefixAndPlan && CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRolePreamble_TheManagers|TestAgentCommand_PassesThePrefix|TestAnswerArgv_KeepsTheManagers'`

Expected: the first fails to build with `unknown field Prefix in struct literal of type AgentRecord`, the second with `undefined: envFlowPlan`, `undefined: agentJobEnv` and `too many arguments in call to agentCommand`.

- [ ] **Step 3: Implement**

`internal/flowrun/records.go`. Replace:

```go
	Rules      []string `json:"rules,omitempty"`
	RulesBytes int      `json:"rules_bytes,omitempty"`
}
```

with:

```go
	Rules      []string `json:"rules,omitempty"`
	RulesBytes int      `json:"rules_bytes,omitempty"`

	// Prefix is the file the run's job passes as --append-system-prompt-file
	// and Plan its LOOM_FLOW_PLAN (the manager's run, flow pipeline part 1):
	// a retry and a resume read them back, so each job carries them.
	Prefix string `json:"prefix,omitempty"`
	Plan   string `json:"plan,omitempty"`
}
```

`internal/cli/flow_agent_exec.go`. After the line:

```go
const envAgentRole = "LOOM_FLOW_AGENT"
```

add:

```go

// envFlowPlan names the one file the manager's guard lets it edit
// (flow/lib/git_guard.py --manager): the plan's absolute path. Only a
// manager's job carries it (agentJobEnv); every other agent's environment
// is stripped of it.
const envFlowPlan = "LOOM_FLOW_PLAN"
```

Replace:

```go
// rolePreamble is headlessPreamble with role's own lines.
func rolePreamble(role string) string {
	switch role {
```

with:

```go
// managerPreamble follows headlessPreamble for the manager's run (flow
// pipeline spec §4): the run engine's judge step reads these lines.
const managerPreamble = "Your report states your decision in tagged lines, each value on one physical line: `ANSWER: <the decision>`, " +
	"with `AMEND: <the text that records it in the spec>` when the spec should keep it; or `OWNER: <the question as the owner should read it>` " +
	"with `READING: <what the spec says on it>` and `RECOMMEND: <the answer you would give>`. " +
	"Never answer `stop`, and never end NEEDS_CONTEXT: hand any question the spec does not settle to the owner with `OWNER:`. " +
	"Then end with `STATUS: DONE`."

// rolePreamble is headlessPreamble with role's own lines.
func rolePreamble(role string) string {
	switch role {
	case "manager":
		return headlessPreamble + " " + managerPreamble
```

Replace:

```go
// 2026-11-06), so each job carries it. rules are the package rules
// directories it pre-loads, one --add-dir each (package rules spec §2.2).
func agentCommand(program, role, effort string, maxTurns int, mode, root, settings, prompt, session string, rules []string) []string {
```

with:

```go
// 2026-11-06), so each job carries it. rules are the package rules
// directories it pre-loads, one --add-dir each (package rules spec §2.2).
// prefix, when it isn't "", is the file passed as --append-system-prompt-file:
// the manager's spec, the one placement of a prompt prefix that Claude caches
// (flow pipeline spec §3), on a resume too.
func agentCommand(program, role, effort string, maxTurns int, mode, root, settings, prompt, session string, rules []string, prefix string) []string {
```

Replace:

```go
	for _, d := range rules {
		argv = append(argv, "--add-dir", d)
	}
	if session != "" {
```

with:

```go
	for _, d := range rules {
		argv = append(argv, "--add-dir", d)
	}
	if prefix != "" {
		argv = append(argv, "--append-system-prompt-file", prefix)
	}
	if session != "" {
```

Replace:

```go
// variables, with LOOM_FLOW_AGENT set to role, for a definition that pins
```

with:

```go
// variables and LOOM_FLOW_PLAN (agentJobEnv sets it for a manager), with
// LOOM_FLOW_AGENT set to role, for a definition that pins
```

Replace:

```go
		if scrubbedVar(name) || name == envAgentRole || (ttl == "5m" && name == envCache5m) || (rules && name == envRulesFromDirs) {
```

with:

```go
		if scrubbedVar(name) || name == envAgentRole || name == envFlowPlan || (ttl == "5m" && name == envCache5m) || (rules && name == envRulesFromDirs) {
```

Replace:

```go
// unknown role, an empty or oversized brief, a preloaded skill or the
// settings it can't read.
func agentArgv(root, role, effort, cwd string, brief []byte, rules []string) ([]string, error) {
```

with:

```go
// unknown role, an empty or oversized brief, a preloaded skill or the
// settings it can't read. prefix is agentCommand's.
func agentArgv(root, role, effort, cwd string, brief []byte, rules []string, prefix string) ([]string, error) {
```

Replace:

```go
		rolePreamble(role)+"\n\n"+skills+string(brief), "", rules), nil
```

with:

```go
		rolePreamble(role)+"\n\n"+skills+string(brief), "", rules, prefix), nil
```

`internal/cli/flow_agent.go`. Replace:

```go
			argv, err := agentArgv(root, role, effort, cwd, brief, nil)
```

with:

```go
			argv, err := agentArgv(root, role, effort, cwd, brief, nil, "")
```

Replace:

```go
	sub.Env, sub.Kind = agentEnv(sub.Env, run.Role, frontmatterCacheTTL(definition), len(run.Rules) > 0), sched.KindAgent
```

with:

```go
	sub.Env, sub.Kind = agentJobEnv(sub.Env, run, frontmatterCacheTTL(definition)), sched.KindAgent
```

Replace:

```go
// queueAgent submits argv as run's agent job in run's directory, with the
```

with:

```go
// agentJobEnv is the environment of run's agent job: env as agentEnv leaves
// it, and for a run whose record holds a plan (the manager's) LOOM_FLOW_PLAN
// set to it, which the manager's guard reads. A stray value in env is
// dropped, so no other agent's job carries one.
func agentJobEnv(env []string, run *agentRun, ttl string) []string {
	out := agentEnv(env, run.Role, ttl, len(run.Rules) > 0)
	if run.Plan != "" {
		out = append(out, envFlowPlan+"="+run.Plan)
	}
	return out
}

// queueAgent submits argv as run's agent job in run's directory, with the
```

Replace (in `answerArgv`):

```go
		return agentArgv(root, run.Role, run.Effort, run.Cwd, brief, run.Rules)
```

with:

```go
		return agentArgv(root, run.Role, run.Effort, run.Cwd, brief, run.Rules, run.Prefix)
```

Replace:

```go
	return agentCommand(agentProgram(), run.Role, agentEffort(run.Effort, definition), frontmatterMaxTurns(definition), agentPermissionMode(), root, settings, answer, run.Session, run.Rules), nil
```

with:

```go
	return agentCommand(agentProgram(), run.Role, agentEffort(run.Effort, definition), frontmatterMaxTurns(definition), agentPermissionMode(), root, settings, answer, run.Session, run.Rules, run.Prefix), nil
```

`internal/cli/flow_run_fx.go`. Replace:

```go
		argv, err := agentArgv(fx.root, role, effort, cwd, []byte(brief), rules)
```

with:

```go
		argv, err := agentArgv(fx.root, role, effort, cwd, []byte(brief), rules, "")
```

`internal/cli/flow_agent_test.go`. Replace:

```go
		argv, err := agentArgv(root, role, "", cwd, []byte("Go."), nil)
```

with:

```go
		argv, err := agentArgv(root, role, "", cwd, []byte("Go."), nil, "")
```

Replace:

```go
	_, err := agentArgv(root, "nobody", "", cwd, []byte("Go."), nil)
```

with:

```go
	_, err := agentArgv(root, "nobody", "", cwd, []byte("Go."), nil, "")
```

Replace:

```go
	_, err = agentArgv(root, "recon", "", cwd, []byte("  "), nil)
```

with:

```go
	_, err = agentArgv(root, "recon", "", cwd, []byte("  "), nil, "")
```

`internal/cli/CLAUDE.md`, rule 38. The package's file is 19,978 bytes against a 20,000-byte budget, so the rule is reworded in place, its detail moving to `docs/claude/flow-agent-jobs.md` below. Replace this line (it is one line):

```
- **Give every agent job its definition's pins and, from the engine, its package rules: `--effort` from `agentEffort` (the run's own, else the pin, on a resume too), `FORCE_PROMPT_CACHING_5M=1` for `cacheTtl: 5m` (`agentEnv`, `frontmatterCacheTTL`), and an `--add-dir` per directory `agentRules` finds above its scope's files, with `CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1`, kept for a resume; an unreadable diff fails the step.** Without them half the engine's agents ran below their pin or blind to their package's rules. **Enforced** by `TestFlowAgent_ThePinnedEffortReachesEveryJob`, `TestFlowAgent_AFiveMinutePinReachesTheJob`, `TestAgentRules`, `TestAnswerArgv_KeepsTheRunsRules` and `TestFlowRun_AgentsPreloadTheirPackageRules`.
```

with this line:

```
- **Give every agent job its pins (`--effort`, `FORCE_PROMPT_CACHING_5M=1` for `cacheTtl: 5m`), from the engine its package rules (an `--add-dir` per directory `agentRules` finds), and the manager its spec and plan (`AgentRecord.Prefix` as `--append-system-prompt-file`, `Plan` as `LOOM_FLOW_PLAN`), each read back from its record on a resume; an unreadable diff fails the step.** Without them agents ran below their pin or blind to their package's rules, and a resumed manager lost its cached spec. **Enforced** by `TestFlowAgent_ThePinnedEffortReachesEveryJob`, `TestFlowAgent_AFiveMinutePinReachesTheJob`, `TestAgentRules`, `TestAnswerArgv_KeepsTheRunsRules`, `TestAnswerArgv_KeepsTheManagersPrefixAndPlan` and `TestFlowRun_AgentsPreloadTheirPackageRules`.
```

`docs/claude/flow-agent-jobs.md`. Replace:

```
The 2026-11-14 check also found that `--append-system-prompt-file` reaches an `--agent` run too, but its text isn't tracked as loaded, so a later read would load the same `CLAUDE.md` again. Prefer `--add-dir` for anything that is a `CLAUDE.md`.
```

with:

```
The 2026-11-14 check also found that `--append-system-prompt-file` reaches an `--agent` run too, but its text isn't tracked as loaded, so a later read would load the same `CLAUDE.md` again. Prefer `--add-dir` for anything that is a `CLAUDE.md`.

One run takes a prefix that way on purpose: the run engine's manager (`flow:manager`). A 2026-11-25 spike (flow pipeline spec §3) found that only the appended system prompt, launched with `--agent` as these jobs are, is cached across separate calls: the same text in the user prompt, or a system prompt grown by one appended answer, is written again. So the manager's job passes the spec as it stood at the run's base commit (`<agents dir>/<name>/prefix.md`, the bytes of `git show <State.Base>:<State.Spec>`, the same in every call of the run) as `--append-system-prompt-file`, and the plan's absolute path as `LOOM_FLOW_PLAN`, which its guard reads (`git_guard.py --manager`). Both live in the run's record (`AgentRecord.Prefix` and `Plan`, `runFX.Manager`) and `answerArgv` and `agentJobEnv` pass them again on a resume or a retry from the brief (`TestAnswerArgv_KeepsTheManagersPrefixAndPlan`, `TestRunFX_ManagerRunsWithTheSpecAtTheBaseAndThePlan`); a manager resumed without the prefix writes its spec again at the price of a cache miss, and without the plan can edit nothing. `agentEnv` drops any `LOOM_FLOW_PLAN` it inherits, so no other agent carries one.
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/flowrun/ -run TestAgentRecord && CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRolePreamble_TheManagers|TestAgentCommand_PassesThePrefix|TestAnswerArgv|TestAgentArgv|TestFlowAgent|TestFlowRun_AgentsPreload'`

Expected: `ok` for both. Then `CGO_ENABLED=0 go test ./tools/claudemd/ -run TestRepo_ClaudeMDStructure` prints `ok`: `internal/cli/CLAUDE.md` is 19,995 bytes (`go run ./tools/claudemd -v` shows the headroom), and the test the rule now names exists. `TestRunFX_ManagerRunsWithTheSpecAtTheBaseAndThePlan`, which the new doc paragraph names, is written in Task 3.3.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(cli,flowrun): pass the manager's prefix file and plan on every job of its run" -- internal/flowrun/records.go internal/flowrun/records_test.go internal/cli/flow_agent_exec.go internal/cli/flow_agent.go internal/cli/flow_run_fx.go internal/cli/flow_agent_test.go internal/cli/flow_run_judge_test.go internal/cli/CLAUDE.md docs/claude/flow-agent-jobs.md
```

### Task 3.3: `Manager`: the judge's agent run, with the spec at the base as its prefix

**Files:**
- Modify: `internal/cli/flow_run_fx.go:39-41` (`runFX`'s fields), the temporary `Manager` stub
- Modify: `internal/cli/flow_run.go:472` (the engine's `runFX`)
- Create: `internal/cli/flow_run_judge.go`
- Test: `internal/cli/flow_run_judge_test.go`

- [ ] **Step 1: Write the failing tests**

`internal/cli/flow_run_judge_test.go`. Replace the import block:

```go
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

with:

```go
import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Append to `internal/cli/flow_run_judge_test.go`:

```go
// managerRepo is a repository whose base commit holds docs/spec.md ("v1")
// and docs/plan.md, and whose working tree has since changed the spec to
// "v2": what a manager's prefix must not show.
func managerRepo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	gitIn(t, repo, "init", "-q")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n"), 0o600))
	gitIn(t, repo, "add", "docs")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	base = gitIn(t, repo, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv2\n"), 0o600))
	return repo, base
}

// managerFX is the engine's runFX for the repo, over the test daemon's
// agents dir.
func managerFX(t *testing.T, repo, base string) *runFX {
	t.Helper()
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	t.Cleanup(cleanup)
	c := &cobra.Command{}
	c.SetContext(context.Background())
	return &runFX{c: c, root: os.Getenv(flow.EnvRoot), agents: dir, cwd: repo, plan: "docs/plan.md", spec: "docs/spec.md", base: base, out: io.Discard}
}

// The manager's run has the spec as it stood at the base for its system
// prompt, and its plan's absolute path in its environment, on its first job
// and on the job that resumes it; no other agent's job has either, whatever
// the submitter's environment holds.
func TestRunFX_ManagerRunsWithTheSpecAtTheBaseAndThePlan(t *testing.T) {
	_, _, logDir := agentFixture(t, "manager", "intermediate-dev")
	t.Setenv(envFlowPlan, "/stray/plan.md")
	repo, base := managerRepo(t)
	fx := managerFX(t, repo, base)
	name := "r-s1-mgr-0f0f0f0f-1"
	prefix := filepath.Join(fx.agents, name, "prefix.md")
	flag := "\n--append-system-prompt-file\n" + prefix + "\n"
	plan := filepath.Join(repo, "docs", "plan.md")

	r, err := fx.Manager(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status, "the fake claude asks: the run is followed to its end")
	got, err := os.ReadFile(prefix)
	require.NoError(t, err)
	assert.Equal(t, "# Spec\n\nv1\n", string(got), "the spec as it stood at the base, not the worktree's")
	args, err := os.ReadFile(filepath.Join(logDir, "0.args"))
	require.NoError(t, err)
	assert.Contains(t, "\n"+string(args), flag)
	assert.Contains(t, string(args), managerPreamble)
	assert.Equal(t, plan, jobEnv(t, logDir, "0.env")[envFlowPlan], "the plan's absolute path replaces the stray value")
	rec, err := readAgentRun(agentPath(fx.agents, name))
	require.NoError(t, err)
	assert.Equal(t, prefix, rec.Prefix)
	assert.Equal(t, plan, rec.Plan)

	r, err = fx.Manager(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status, "a second call follows the run it finds, and starts nothing")
	_, err = os.Stat(filepath.Join(logDir, "1.args"))
	assert.True(t, os.IsNotExist(err), "no second job")

	r, err = fx.Resume(name, "Blue.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	args, err = os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, "\n"+string(args), "\n--resume\nsess-1\n")
	assert.Contains(t, "\n"+string(args), flag, "the resume passes the prefix again")
	assert.Equal(t, plan, jobEnv(t, logDir, "1.env")[envFlowPlan], "and the plan")

	_, _, err = runAgent(t, "Build it.", "run", "intermediate-dev")
	require.NoError(t, err)
	_, _, err = runAgent(t, "", "wait", "60")
	require.NoError(t, err)
	args, err = os.ReadFile(filepath.Join(logDir, "2.args"))
	require.NoError(t, err)
	assert.NotContains(t, string(args), "--append-system-prompt-file")
	_, set := jobEnv(t, logDir, "2.env")[envFlowPlan]
	assert.False(t, set, "a developer's job carries no LOOM_FLOW_PLAN")
}

// A manager that can't start fails its step as a failed run, which the judge
// turns into a card with the reason: nothing is queued.
func TestRunFX_ManagerFailsItsStepWhenItCantStart(t *testing.T) {
	agentFixture(t, "manager")
	repo, base := managerRepo(t)
	name := "r-mgr-00000000-1"
	for _, c := range []struct{ name, spec, base string }{
		{"a spec the base lacks", "docs/missing.md", base},
		{"a base that is no commit", "docs/spec.md", "nope"},
		{"no base at all", "docs/spec.md", ""},
		{"no spec", "", base},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := managerFX(t, repo, c.base)
			fx.spec = c.spec
			r, err := fx.Manager(name, "Judge.")
			require.NoError(t, err)
			assert.Equal(t, agentFailed, r.Status)
			assert.Contains(t, r.Why, "can't be read")
			started, err := fx.AgentStarted(name)
			require.NoError(t, err)
			assert.False(t, started, "nothing was started")
		})
	}
}

// A flow root with no manager agent (an older one) fails the step the same
// way, with the refusal's own words.
func TestRunFX_ManagerFailsItsStepWithoutTheAgent(t *testing.T) {
	agentFixture(t, "intermediate-dev")
	repo, base := managerRepo(t)
	fx := managerFX(t, repo, base)
	r, err := fx.Manager("r-mgr-00000000-1", "Judge.")
	require.NoError(t, err)
	assert.Equal(t, agentFailed, r.Status)
	assert.Contains(t, r.Why, "no agent manager")
}
```

Fails without: TestRunFX_ManagerRunsWithTheSpecAtTheBaseAndThePlan: `git show` reading the worktree's spec instead of `fx.base`'s (the prefix is `v2`), `--append-system-prompt-file` or `LOOM_FLOW_PLAN` left off the first job (the `Contains` and the env `Equal` fail), the record's `Prefix` or `Plan` not set (the `rec` assertions fail, and the resume loses the flag and the variable), `Manager` starting a second job for a name whose record exists (`1.args` appears), or `agentEnv` leaving the stray value in a developer's job (`set` is true). TestRunFX_ManagerFailsItsStepWhenItCantStart: the prefix read's error returned as an error (`require.NoError` fails), or its guards for an empty base or spec removed (`git show :docs/spec.md` reads the index, so "no base at all" starts a run and `started` is true). TestRunFX_ManagerFailsItsStepWithoutTheAgent: the refusal of `agentArgv` returned as an error instead of a failed report.

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_Manager'`

Expected: the build fails with `unknown field base in struct literal of type runFX`.

- [ ] **Step 3: Implement**

`internal/cli/flow_run_fx.go`. In `runFX`, replace:

```go
	plan      string
	spec      string
	out       io.Writer  // the engine job's output.log
```

with:

```go
	plan      string
	spec      string
	base      string
	out       io.Writer  // the engine job's output.log
```

and delete the temporary `Manager` stub and its comment, these lines and the blank line after them:

```go
// Manager is a temporary stub: it ends at once with an OWNER: line that has
// no text.
func (fx *runFX) Manager(name, brief string) (flowrun.Report, error) {
	return flowrun.Report{Status: "DONE", Text: "OWNER:\nSTATUS: DONE"}, nil
}

```

`internal/cli/flow_run.go`, the engine's `runFX` (the line in `newFlowRunEngineCmd`). Replace:

```go
				runDir: filepath.Join(dirs.runs, id), statePath: runStatePath(dirs.runs, id), cwd: cwd, plan: st.Plan, spec: st.Spec, out: c.OutOrStdout()}
```

with:

```go
				runDir: filepath.Join(dirs.runs, id), statePath: runStatePath(dirs.runs, id), cwd: cwd, plan: st.Plan, spec: st.Spec, base: st.Base, out: c.OutOrStdout()}
```

Create `internal/cli/flow_run_judge.go`:

```go
package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowrun"
)

// managerRole is the flow agent the run engine's judge step runs (flow
// pipeline spec §4).
const managerRole = "manager"

// Manager starts, or follows, the flow:manager agent run name in the
// session's worktree with brief, and is its report. Its system prompt is the
// spec as it stood at the run's base commit, written to <agents dir>/<name>/
// prefix.md and passed as --append-system-prompt-file: byte for byte the same
// in every call of the run, the one placement Claude caches (spec §3). Its
// environment holds LOOM_FLOW_PLAN, the plan's absolute path, which its guard
// reads (git_guard.py --manager). Both are kept in the run's record, so a
// resume passes them again. A manager that can't start (a spec the base
// lacks, an older flow root with no manager agent, a brief past the agent
// jobs' 48 KiB) is a failed report, which the judge hands to the owner with
// the reason, not an error that stops the engine.
func (fx *runFX) Manager(name, brief string) (flowrun.Report, error) {
	started, err := fx.AgentStarted(name)
	if err != nil {
		return flowrun.Report{}, err
	}
	if !started {
		prefix, err := fx.writePrefix(name)
		if err != nil {
			return flowrun.Report{Status: agentFailed, Why: err.Error()}, nil
		}
		plan := fx.plan
		if !filepath.IsAbs(plan) {
			plan = filepath.Join(fx.cwd, plan)
		}
		argv, err := agentArgv(fx.root, managerRole, "", fx.cwd, []byte(brief), nil, prefix)
		if msg, ok := refused(err); ok {
			return flowrun.Report{Status: agentFailed, Why: msg}, nil
		}
		if err != nil {
			return flowrun.Report{}, err
		}
		fx.logf("start %s: flow:%s, its prefix the spec at %s", name, managerRole, shortSHA(fx.base))
		err = fx.daemon(func(d *client) error {
			if ok, err := fx.AgentStarted(name); err != nil || ok {
				return err // a start the lost daemon took after all
			}
			return d.startAgent(io.Discard, fx.agents, fx.root, &agentRun{Schema: agentRunSchema, ID: name, Role: managerRole, Cwd: fx.cwd, Prefix: prefix, Plan: plan}, argv, []byte(brief))
		})
		if msg, ok := refused(err); ok {
			return flowrun.Report{Status: agentFailed, Why: msg}, nil
		}
		if err != nil {
			return flowrun.Report{}, err
		}
	}
	return fx.follow(name)
}

// writePrefix writes the spec as it stood at the run's base commit to the
// manager run name's prefix.md, and is its path. A base or spec the run does
// not have, or a spec the base does not hold, is an error: git show with an
// empty base would read the index.
func (fx *runFX) writePrefix(name string) (string, error) {
	if fx.base == "" || fx.spec == "" {
		return "", fmt.Errorf("the spec at the run's base can't be read: the run has no base commit or no spec")
	}
	spec, err := fx.gitRawIn(fx.cwd, "show", fx.base+":"+fx.spec)
	if err != nil {
		return "", fmt.Errorf("the spec %s at the run's base %s can't be read: %v", fx.spec, shortSHA(fx.base), err)
	}
	dir := filepath.Join(fx.agents, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("the manager's prefix can't be written: %v", err)
	}
	path := filepath.Join(dir, "prefix.md")
	if err := config.AtomicWriteFile(path, []byte(spec), 0o600); err != nil {
		return "", fmt.Errorf("the manager's prefix can't be written: %v", err)
	}
	return path, nil
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_Manager|TestFlowRun_EndToEnd'`

Expected: `ok`. `TestFlowRun_EndToEnd` (Story 2 changed it to filter the manager's step out of the agent list and to expect exactly one) still passes with the real `Manager`: its fixture's repo has no spec file at the base (Task 3.5 adds one) and no manager agent, so the step ends as a failed report, which the judge parks as it parked before; `Answers` is still Story 2's stub, which reads no file. Then `CGO_ENABLED=0 go vet ./internal/cli/` prints nothing.

- [ ] **Step 5: Commit**

```bash
git add -N internal/cli/flow_run_judge.go
git commit -m "feat(cli): run the flow:manager agent with the spec at the base as its prefix" -- internal/cli/flow_run_fx.go internal/cli/flow_run.go internal/cli/flow_run_judge.go internal/cli/flow_run_judge_test.go
```

### Task 3.4: `Dirty`, `CheckPlan`, `DropPlanEdit` and `Commit`

**Files:**
- Modify: `internal/cli/flow_run_fx.go` (the four temporary stubs of `Dirty`, `DropPlanEdit`, `CheckPlan` and `Commit`)
- Modify: `internal/cli/flow_run.go:898-911` (`rereadStories`)
- Modify: `internal/cli/flow_run_judge.go`
- Test: `internal/cli/flow_run_judge_test.go`

These four come before `Answers` and `AmendSpec` (Task 3.5) on purpose: the engine commits an owner's answer to the spec through `AmendSpec` and `Commit`, so a real `AmendSpec` over `Commit`'s stub would leave the spec dirty and park the next dispatch as a moved tree.

- [ ] **Step 1: Write the failing tests**

Append to `internal/cli/flow_run_judge_test.go`:

```go
// judgeRepo is a repository with docs/plan.md, docs/spec.md and other.txt
// committed, and a runFX over it. It has an identity of its own: the
// effects commit with whatever the repository holds.
func judgeRepo(t *testing.T) (string, *runFX) {
	t.Helper()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.name", "t")
	gitIn(t, repo, "config", "user.email", "t@t")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0o700))
	for f, text := range map[string]string{"docs/plan.md": "# Plan\n", "docs/spec.md": "# Spec\n", "other.txt": "other\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte(text), 0o600))
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	return repo, &runFX{cwd: repo, plan: "docs/plan.md", spec: "docs/spec.md", agents: t.TempDir(), out: &strings.Builder{}}
}

// Dirty lists every changed path, relative to the repository, an untracked
// directory's files one by one and both paths of a rename.
func TestRunFX_DirtyListsTheRepoRelativePathsOfEveryChange(t *testing.T) {
	repo, fx := judgeRepo(t)
	dirty, err := fx.Dirty()
	require.NoError(t, err)
	assert.Empty(t, dirty, "a clean tree")

	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv2\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "new", "deep"), 0o700))
	for _, f := range []string{"new/a.txt", "new/deep/b.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte("x"), 0o600))
	}
	gitIn(t, repo, "mv", "other.txt", "moved.txt")
	dirty, err = fx.Dirty()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"docs/spec.md", "new/a.txt", "new/deep/b.txt", "moved.txt", "other.txt"}, dirty,
		"an untracked directory's files one by one, and a rename's both paths")

	fx.cwd = filepath.Join(repo, "docs")
	dirty, err = fx.Dirty()
	require.NoError(t, err)
	assert.Contains(t, dirty, "docs/spec.md", "relative to the repository, not to the worktree's directory")
}

// Commit commits the one path by pathspec, and only that one; a path with
// nothing to commit gives the current head; a new file is committed too.
func TestRunFX_CommitCommitsOnePathAlone(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nedited\n"), 0o600))
	before := gitIn(t, repo, "rev-parse", "HEAD")

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan for k")
	require.NoError(t, err)
	head := gitIn(t, repo, "rev-parse", "HEAD")
	assert.Equal(t, flowrun.Committed{Head: head}, c)
	assert.NotEqual(t, before, head)
	assert.Equal(t, "docs(flow): edit the plan for k", gitIn(t, repo, "log", "-1", "--format=%s"))
	assert.Equal(t, "docs/plan.md", gitIn(t, repo, "show", "--name-only", "--format=", "HEAD"), "the plan alone")
	assert.Equal(t, "M docs/spec.md", gitIn(t, repo, "status", "--porcelain"), "the spec's edit is left alone")

	again, err := fx.Commit("docs/plan.md", "docs(flow): again")
	require.NoError(t, err)
	assert.Equal(t, flowrun.Committed{Head: head}, again, "nothing to commit gives the current head")
	assert.Equal(t, head, gitIn(t, repo, "rev-parse", "HEAD"), "and makes no commit")

	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "new.md"), []byte("new\n"), 0o600))
	fx.cwd = filepath.Join(repo, "docs") // a path is the repository's, whatever directory the worktree command runs in
	c, err = fx.Commit("docs/new.md", "docs(flow): add new")
	require.NoError(t, err)
	assert.NotEmpty(t, c.Head)
	assert.Empty(t, c.Refused)
	assert.Equal(t, "docs/new.md", gitIn(t, repo, "show", "--name-only", "--format=", "HEAD"), "a new file is committed too")
	assert.Equal(t, "M docs/spec.md", gitIn(t, repo, "status", "--porcelain"))
}

// A commit a hook refuses is a result with the hook's output, no head, and
// the edit kept; the hook is never skipped.
func TestRunFX_ACommitAHookRefusesComesBackRefused(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o700))
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'no commits today' >&2\nexit 1\n"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))
	before := gitIn(t, repo, "rev-parse", "HEAD")

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err, "a refusal is the result, not an error")
	assert.Empty(t, c.Head)
	assert.Contains(t, c.Refused, "no commits today")
	assert.Equal(t, before, gitIn(t, repo, "rev-parse", "HEAD"), "no commit was made")
	assert.Equal(t, "M docs/plan.md", gitIn(t, repo, "status", "--porcelain"), "the edit is kept")

	require.NoError(t, os.Remove(hook))
	c, err = fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err)
	assert.NotEmpty(t, c.Head, "once the hook lets it, the same commit goes through")
}

// A hook that prints pages comes back as its capped tail: the refusal lands in
// state.json, in the record and on the owner's card, and a hook's verdict is
// at the end of its output.
func TestRunFX_ARefusalKeepsOnlyTheTailOfTheHooksOutput(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o700))
	hook := "#!/bin/sh\ni=0\nwhile [ $i -lt 2000 ]; do echo \"lint warning number $i in some file\"; i=$((i+1)); done >&2\necho 'the last word' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err)
	assert.Empty(t, c.Head)
	assert.LessOrEqual(t, len(c.Refused), maxRefusal+len("…\n"), "the tail is capped")
	assert.True(t, strings.HasPrefix(c.Refused, "…\n"), "and the cut is marked")
	assert.True(t, strings.HasSuffix(c.Refused, "the last word"), "what is kept is the end of the output")
	assert.NotContains(t, c.Refused, "number 0 in", "the start is dropped")
}

// DropPlanEdit saves the plan's uncommitted diff, restores the plan to HEAD
// and leaves every other change; a second call, with the plan clean, keeps
// the diff it saved.
func TestRunFX_DropPlanEditSavesTheDiffAndRestoresThePlan(t *testing.T) {
	repo, fx := judgeRepo(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	require.NoError(t, os.WriteFile(plan, []byte("# Plan\n\nedited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nedited\n"), 0o600))
	name := "r-s1-mgr-0f0f0f0f-2"

	saved, err := fx.DropPlanEdit(name)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(fx.agents, name, "rejected-plan.diff"), saved)
	diff, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Contains(t, string(diff), "+edited")
	got, err := os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, "# Plan\n", string(got), "the plan is back at HEAD")
	dirty, err := fx.Dirty()
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/spec.md"}, dirty, "the spec's edit is left alone")

	again, err := fx.DropPlanEdit(name)
	require.NoError(t, err)
	assert.Equal(t, saved, again)
	kept, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Equal(t, string(diff), string(kept), "a replay with the plan clean leaves the saved diff's bytes alone")
	assert.NotEmpty(t, kept)

	// A plan edited again, with a diff already saved: the new diff replaces it.
	require.NoError(t, os.WriteFile(plan, []byte("# Plan\n\nedited twice\n"), 0o600))
	_, err = fx.DropPlanEdit(name)
	require.NoError(t, err)
	kept, err = os.ReadFile(saved)
	require.NoError(t, err)
	assert.Contains(t, string(kept), "+edited twice")
	assert.NotContains(t, string(kept), "+edited\n")
}

// CheckPlan is check-plan's stories, or its FAIL lines, for the run's plan.
func TestRunFX_CheckPlanGivesTheStoriesOrTheFailLines(t *testing.T) {
	_, fx := judgeRepo(t)
	fx.tools = fakeRunTools{stories: []flowrun.Story{runStory("1", "intermediate-dev"), runStory("2", "junior-dev")}}
	stories, fails, err := fx.CheckPlan()
	require.NoError(t, err)
	require.Len(t, stories, 2)
	assert.Equal(t, "1", stories[0].ID)
	assert.Equal(t, "2", stories[1].ID)
	assert.Empty(t, fails)

	fx.tools = fakeRunTools{fails: "FAIL [plan] docs/plan.md: story 2 has no Files line\n"}
	stories, fails, err = fx.CheckPlan()
	require.NoError(t, err)
	assert.Nil(t, stories)
	assert.Equal(t, "FAIL [plan] docs/plan.md: story 2 has no Files line", fails)
}
```

Fails without: TestRunFX_DirtyListsTheRepoRelativePathsOfEveryChange: `--untracked-files=all` dropped (the directory `new/` is listed, not its files), a rename's second path not listed (`other.txt` missing), or `-z` dropped (the paths come quoted or split wrongly), and paths made relative to the worktree's directory (the last `Contains`). TestRunFX_CommitCommitsOnePathAlone: the commit made without the `--` pathspec (the spec's edit goes in with it, so `show --name-only` lists two files), a nothing-to-commit path making an empty commit or returning an error (`again`), or a new file not added first (`pathspec did not match`). TestRunFX_ACommitAHookRefusesComesBackRefused: `--no-verify` added (the hook never runs and the plan is committed), or a failed `git commit` returned as an error (`require.NoError` fails). TestRunFX_ARefusalKeepsOnlyTheTailOfTheHooksOutput: `tailOf` not applied (the whole 70 KB comes back, so the length assertion fails), or it keeping the head of the output instead of its end (`HasSuffix` fails and `number 0 in` is present). TestRunFX_DropPlanEditSavesTheDiffAndRestoresThePlan: the restore left out (the plan still reads `edited`), the whole worktree restored (the spec's edit is lost and `Dirty` is empty), or a clean second call overwriting the saved diff with an empty one (the `kept` bytes differ from `diff`), or a dirty plan never rewriting a saved diff (the last two assertions). TestRunFX_CheckPlanGivesTheStoriesOrTheFailLines: the FAIL lines returned as an error, or the stories returned with a failure.

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_Dirty|TestRunFX_Commit|TestRunFX_ACommit|TestRunFX_ARefusal|TestRunFX_DropPlanEdit|TestRunFX_CheckPlan'`

Expected: the build fails with `undefined: maxRefusal`; with that constant declared, the tests fail against the temporary stubs: `Dirty` returns nothing (`Should not be empty`), `Commit` returns an empty `Committed{}` and commits nothing, `DropPlanEdit` returns "", and `CheckPlan` reads a state file that does not exist (`no such file or directory`).

- [ ] **Step 3: Implement**

`internal/cli/flow_run_fx.go`: delete the stubs of `Dirty`, `DropPlanEdit`, `CheckPlan` and `Commit`, each with its comment, and the blank line before the first. The header comment and the stubs of `Answers` and `AmendSpec` stay for Task 3.5. The lines to delete are:

```go

// Dirty is a temporary stub: the worktree shows no change.
func (fx *runFX) Dirty() ([]string, error) { return nil, nil }

// DropPlanEdit is a temporary stub: it drops nothing.
func (fx *runFX) DropPlanEdit(name string) (string, error) { return "", nil }

// CheckPlan is a temporary stub: the run's own stories, from its saved
// state, which the engine's Restory then finds unchanged.
func (fx *runFX) CheckPlan() ([]flowrun.Story, string, error) {
	st, err := flowrun.Load(fx.statePath)
	if err != nil {
		return nil, "", err
	}
	return st.Stories, "", nil
}

// Commit is a temporary stub: it commits nothing, and has no head to give.
func (fx *runFX) Commit(path, subject string) (flowrun.Committed, error) {
	return flowrun.Committed{}, nil
}
```

`internal/cli/flow_run.go`, `rereadStories`: it and `CheckPlan` read check-plan's stories the same way, so both call one helper. Replace:

```go
	raw, fails, err := newRunTools(root).CheckPlan(st.Plan)
	switch {
	case err != nil:
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
	case fails != "":
		return nil, refuse("loom flow check-plan fails on it:\n" + strings.TrimSpace(fails) + "\n")
	}
	var checked struct {
		Stories []flowrun.Story `json:"stories"`
	}
	if err := json.Unmarshal(raw, &checked); err != nil {
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow run: check_plan.py --json: " + err.Error()}
	}
	kept, err := st.Restory(checked.Stories)
```

with:

```go
	stories, fails, err := checkedStories(newRunTools(root), st.Plan)
	switch {
	case err != nil:
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
	case fails != "":
		return nil, refuse("loom flow check-plan fails on it:\n" + strings.TrimSpace(fails) + "\n")
	}
	kept, err := st.Restory(stories)
```

`internal/cli/flow_run_judge.go`. Replace the import block:

```go
import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowrun"
)
```

with:

```go
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowrun"
)
```

Append to `internal/cli/flow_run_judge.go`:

```go

// topPath is the pathspec for p, a repository-relative path (State.Plan or
// State.Spec), that names it whatever directory git runs in: top-anchored
// and literal. An absolute path is already unambiguous.
func topPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return ":(top,literal)" + p
}

// Dirty is the repo-relative paths `git status --porcelain=v1 -z
// --untracked-files=all` lists in the session's worktree, both paths of a
// rename or a copy. Porcelain v1 paths are the repository's, whatever
// directory git runs in.
func (fx *runFX) Dirty() ([]string, error) {
	out, err := fx.gitRawIn(fx.cwd, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	return porcelainPaths(out), nil
}

// porcelainPaths is every path in `git status --porcelain=v1 -z` output:
// "XY path" entries, and for a rename or copy "XY to" followed by its source
// as an entry of its own.
func porcelainPaths(out string) []string {
	var paths []string
	entries := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		paths = append(paths, e[3:])
		if strings.ContainsAny(e[:2], "RC") && i+1 < len(entries) {
			i++
			paths = append(paths, entries[i])
		}
	}
	return paths
}

// checkedStories is check-plan's stories for plan, or its FAIL lines when
// it fails. An error is a script that could not run or whose output could
// not be read.
func checkedStories(tools runTools, plan string) (stories []flowrun.Story, fails string, err error) {
	raw, fails, err := tools.CheckPlan(plan)
	switch {
	case err != nil:
		return nil, "", err
	case fails != "":
		return nil, fails, nil
	}
	var checked struct {
		Stories []flowrun.Story `json:"stories"`
	}
	if err := json.Unmarshal(raw, &checked); err != nil {
		return nil, "", fmt.Errorf("check_plan.py --json: %w", err)
	}
	return checked.Stories, "", nil
}

// CheckPlan is check-plan's stories for the run's plan, and its FAIL lines
// when it fails.
func (fx *runFX) CheckPlan() ([]flowrun.Story, string, error) {
	stories, fails, err := checkedStories(fx.tools, fx.plan)
	return stories, strings.TrimSpace(fails), err
}

// DropPlanEdit writes the plan's uncommitted diff against HEAD to
// <agents dir>/<name>/rejected-plan.diff, name a manager step's, restores
// the plan file to HEAD, and is the diff's path. It touches no other file. A
// call that finds the plan clean (a replay after the restore) keeps the diff
// an earlier call saved.
func (fx *runFX) DropPlanEdit(name string) (string, error) {
	plan := topPath(fx.plan)
	diff, err := fx.gitRawIn(fx.cwd, "diff", "HEAD", "--", plan)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(fx.agents, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	saved := filepath.Join(dir, "rejected-plan.diff")
	if _, statErr := os.Stat(saved); diff != "" || errors.Is(statErr, fs.ErrNotExist) {
		if err := config.AtomicWriteFile(saved, []byte(diff), 0o600); err != nil {
			return "", err
		}
	}
	if _, err := fx.git("checkout", "HEAD", "--", plan); err != nil {
		return "", err
	}
	return saved, nil
}

// Commit commits the repo-relative path alone by pathspec with subject,
// never with --no-verify, so the repo's hooks run. A path with nothing to
// commit gives Committed{Head: the current HEAD}, so a replayed commit
// changes nothing. A commit git refuses (a hook, or an identity it lacks)
// is not an error: it is Committed{Refused: the tail of git's output, capped
// at maxRefusal}, the head "", and the change stays in the tree for a retry.
func (fx *runFX) Commit(path, subject string) (flowrun.Committed, error) {
	spec := topPath(path)
	status, err := fx.git("status", "--porcelain=v1", "--untracked-files=all", "--", spec)
	if err != nil {
		return flowrun.Committed{}, err
	}
	if status == "" {
		head, err := fx.Head("")
		return flowrun.Committed{Head: head}, err
	}
	if strings.HasPrefix(status, "??") {
		if _, err := fx.git("add", "--", spec); err != nil {
			return flowrun.Committed{}, err
		}
	}
	var out bytes.Buffer
	cmd := internalexec.GitCommand(context.Background(), fx.cwd, "commit", "-q", "-m", subject, "--", spec)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		refusal := strings.TrimSpace(out.String())
		if refusal == "" {
			refusal = err.Error()
		}
		return flowrun.Committed{Refused: tailOf(refusal, maxRefusal)}, nil
	}
	head, err := fx.Head("")
	return flowrun.Committed{Head: head}, err
}

// maxRefusal caps the hook output a refused commit keeps in Committed.Refused,
// which lands in state.json, the record and the owner's card: a hook that runs
// a linter or the tests can print thousands of lines.
const maxRefusal = 2000

// tailOf is s when it is at most max bytes, else its last max bytes (from a
// rune's start), after a marker line that says the start was cut: the end is
// where a linter's summary and a hook's verdict are.
func tailOf(s string, max int) string {
	if len(s) <= max {
		return s
	}
	tail := s[len(s)-max:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return "…\n" + tail
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_|TestFlowRun_AnAnswerRereadsTheStoriesOfAnEditedPlan|TestFlowRun_AnAnswerRefusesAPlanItCantReread'`

Expected: `ok`; the two existing `TestFlowRun_AnAnswer…` tests show that `rereadStories` still gives the same refusals through `checkedStories`. `CGO_ENABLED=0 go vet ./internal/cli/` prints nothing. Then `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/` prints `ok`: the engine's tests still park as they did, since `Answers` and `AmendSpec` are still Story 2's stubs, and the real `Dirty` and `CheckPlan` find nothing changed and the plan's stories unchanged, and `Commit` finds nothing to commit.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(cli): implement the judge's dirty, check-plan, drop and commit effects" -- internal/cli/flow_run_fx.go internal/cli/flow_run.go internal/cli/flow_run_judge.go internal/cli/flow_run_judge_test.go
```

### Task 3.5: `Answers` and `AmendSpec`: the spec's `## Answers` section

**Files:**
- Modify: `internal/cli/flow_run_fx.go` (the temporary `Answers` and `AmendSpec` stubs and their header)
- Modify: `internal/cli/flow_run_judge.go`
- Modify: `internal/cli/flow_run_test.go:113-124` (`runFixture`)
- Test: `internal/cli/flow_run_judge_test.go`

This is the task that makes the engine's managed-question tests run against real effects: `Answers` returns the read error for a spec it can't read (a missing spec is an error, never "no answers"), and the fixture's `State.Spec` is `docs/spec.md` (it comes from `fakeRunTools.CheckPlan`), a file the fixture's repo never had. So the fixture is built as production is: the spec committed at the base, and an identity in the repository for the commits the engine makes.

- [ ] **Step 1: Write the failing tests**

Append to `internal/cli/flow_run_judge_test.go`:

```go
// specFX is a runFX over a spec file of the given content, mode 0640.
func specFX(t *testing.T, content string) (*runFX, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "spec.md")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o640))
	return &runFX{cwd: dir, spec: "spec.md"}, path
}

// The answers are the text under the `## Answers` heading, to the next
// section or the end.
func TestRunFX_AnswersAreTheTextUnderTheHeading(t *testing.T) {
	for _, c := range []struct{ name, spec, want string }{
		{"no section", "# Spec\n\nText.\n", ""},
		{"an empty section", "# Spec\n\n## Answers\n", ""},
		{"its entries", "# Spec\n\n## Answers\n\n- k1 (needs-context): Q? -- manager: A.\n- k2 (design-finding, Story 2): Q2? -- owner: B.\n",
			"- k1 (needs-context): Q? -- manager: A.\n- k2 (design-finding, Story 2): Q2? -- owner: B."},
		{"stops at the next section", "# Spec\n\n## Answers\n\n- k1: a\n\n## Later\n\nNot an answer.\n", "- k1: a"},
		{"a heading that only starts with the name", "## Answers and more\n\n- x\n", ""},
		{"a heading quoted in a code fence", "# Spec\n\n```\n## Answers\n\n- x\n```\n", ""},
		{"the real section after a quoted one", "# Spec\n\n```md\n## Answers\n\n- quoted\n```\n\n## Answers\n\n- k1: a\n", "- k1: a"},
		{"a heading inside a fence in the section", "## Answers\n\n- k1: a\n\n~~~\n## Later\n- b\n~~~\n", "- k1: a\n\n~~~\n## Later\n- b\n~~~"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, _ := specFX(t, c.spec)
			got, err := fx.Answers()
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
	fx, _ := specFX(t, "")
	fx.spec = "gone.md"
	_, err := fx.Answers()
	assert.Error(t, err, "a spec that can't be read is an error, not no answers")
}

// An amendment is appended on a line of its own under the heading, the
// heading added at the end when missing; an entry the section already holds,
// as a whole line, changes nothing.
func TestRunFX_AmendSpecAppendsOnceUnderTheHeading(t *testing.T) {
	entry := "- k1 (needs-context, Story 2): Which colour? -- manager: Blue."
	for _, c := range []struct{ name, spec, want string }{
		{"no heading: it is added at the end", "# Spec\n\nText.\n", "# Spec\n\nText.\n\n## Answers\n\n" + entry + "\n"},
		{"an empty section", "# Spec\n\n## Answers\n", "# Spec\n\n## Answers\n\n" + entry + "\n"},
		{"after the entries already there", "# Spec\n\n## Answers\n\n- k0: a\n", "# Spec\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
		{"a file with no newline at its end", "# Spec\n\n## Answers\n\n- k0: a", "# Spec\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
		{"before a later section", "## Answers\n\n- k0: a\n\n## Later\n\nText.\n", "## Answers\n\n- k0: a\n" + entry + "\n\n## Later\n\nText.\n"},
		{"an entry it holds as a whole line", "## Answers\n\n- k0: a\n" + entry + "\n", "## Answers\n\n- k0: a\n" + entry + "\n"},
		{"a heading quoted in a code fence is no section", "# Spec\n\n```\n## Answers\n```\n", "# Spec\n\n```\n## Answers\n```\n\n## Answers\n\n" + entry + "\n"},
		{"the real section after a quoted one", "```\n## Answers\n```\n\n## Answers\n\n- k0: a\n", "```\n## Answers\n```\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, path := specFX(t, c.spec)
			require.NoError(t, fx.AmendSpec(entry))
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, c.want, string(got))
			require.NoError(t, fx.AmendSpec(entry), "again")
			again, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, c.want, string(again), "an entry is added once")
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "the file's mode is kept")
		})
	}
	t.Run("an entry that only starts like one is not held", func(t *testing.T) {
		fx, path := specFX(t, "## Answers\n\n"+entry+" And more.\n")
		require.NoError(t, fx.AmendSpec(entry))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "## Answers\n\n"+entry+" And more.\n"+entry+"\n", string(got))
	})
	t.Run("an entry that is not one line is refused", func(t *testing.T) {
		fx, path := specFX(t, "# Spec\n")
		assert.Error(t, fx.AmendSpec("two\nlines"))
		assert.Error(t, fx.AmendSpec("  "))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "# Spec\n", string(got), "the spec is untouched")
	})
}
```

Fails without: TestRunFX_AnswersAreTheTextUnderTheHeading: the section's end not found (the "stops at the next section" case includes `Not an answer.`), the heading matched as a prefix (the "only starts with the name" case lists `- x`), a heading inside a code fence taken for the section (the fence cases list `- x`, or the quoted section's `- quoted`, and a `## Later` in a fence ends the section early), or a missing spec read as no answers (the final `assert.Error`). TestRunFX_AmendSpecAppendsOnceUnderTheHeading: the whole-line comparison made a `Contains` (the "only starts like one" case adds nothing) or removed (a second call appends again), the entry added at the end of the file instead of the section's (the "before a later section" case), a heading quoted in a fence taken for the section (the entry lands inside the fence, in both fence cases), the mode not passed to `AtomicWriteFile` (`0o600`), or the one-line check removed (the two refusals succeed).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_AnswersAre|TestRunFX_AmendSpec'`

Expected: the tests fail against the temporary stubs: `Answers` returns "" for every case (`expected: "- k1 ..."` in "its entries"), `AmendSpec` leaves the file as it was.

- [ ] **Step 3: Implement**

`internal/cli/flow_run_fx.go`: delete the header comment and the two temporary stubs that Task 3.4 left (a blank line stays between `OnlyPlanCommits`'s function and `onlyPlanCommits`'s comment). The lines to delete are:

```go

// The judge's effects, as temporary stubs (Story 2 of part 1): Story 3's
// task that implements them on runFX replaces every one. The stub manager
// hands each question to the owner, as the engine did before the judge, so
// no run behaves differently until Story 3.

// Answers is a temporary stub: the spec holds no answers.
func (fx *runFX) Answers() (string, error) { return "", nil }

// AmendSpec is a temporary stub: it records nothing.
func (fx *runFX) AmendSpec(entry string) error { return nil }
```

`internal/cli/flow_run_judge.go`. Replace the import block:

```go
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowrun"
)
```

with:

```go
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowrun"
)
```

Append to `internal/cli/flow_run_judge.go`:

```go

// answersHeading is the heading of the spec's last section, where the engine
// records what settles a question (flow pipeline spec §3, §5).
const answersHeading = "## Answers"

// fenceOf is the fence marker a markdown line opens or closes a fenced code
// block with (three or more backticks or tildes, after at most three spaces),
// or "".
func fenceOf(line string) string {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return t[:n]
}

// outsideFences calls visit with the index of each line of lines that is not
// inside a fenced code block, nor a fence line itself, until visit says to
// stop. A spec about specs quotes `## Answers` lines inside fences.
func outsideFences(lines []string, from int, visit func(i int) bool) {
	fence := ""
	for i := from; i < len(lines); i++ {
		if m := fenceOf(lines[i]); m != "" {
			switch {
			case fence == "":
				fence = m
			case strings.HasPrefix(m, fence) && strings.TrimSpace(strings.TrimLeft(lines[i], " ")[len(m):]) == "":
				fence = "" // a closing fence is at least as long and has no info string
			}
			continue
		}
		if fence == "" && !visit(i) {
			return
		}
	}
}

// answersSection finds the answers section in a spec's lines: the index of
// its heading (the last `## Answers` line outside a fenced code block) and
// the index one past its last line (the next `## ` heading outside a fence,
// or the end), or -1 and 0 when the spec has no such heading.
func answersSection(lines []string) (head, end int) {
	head = -1
	outsideFences(lines, 0, func(i int) bool {
		if strings.TrimRight(lines[i], " \t\r") == answersHeading {
			head = i
		}
		return true
	})
	if head < 0 {
		return -1, 0
	}
	end = len(lines)
	outsideFences(lines, head+1, func(i int) bool {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			return false
		}
		return true
	})
	return head, end
}

// specFile is the spec's path in the session's worktree.
func (fx *runFX) specFile() string {
	if filepath.IsAbs(fx.spec) {
		return fx.spec
	}
	return filepath.Join(fx.cwd, fx.spec)
}

// Answers is the text under the spec's `## Answers` heading, or "" when it
// has none. A spec that can't be read is an error.
func (fx *runFX) Answers() (string, error) {
	data, err := os.ReadFile(fx.specFile())
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	head, end := answersSection(lines)
	if head < 0 {
		return "", nil
	}
	return strings.TrimSpace(strings.Join(lines[head+1:end], "\n")), nil
}

// AmendSpec appends entry, one line, on a line of its own after the last
// line of the spec's `## Answers` section, adding the heading at the file's
// end when it is missing. It changes nothing when the section already holds
// entry as a whole line, so a replayed amendment adds nothing. The file keeps
// its mode.
func (fx *runFX) AmendSpec(entry string) error {
	if strings.TrimSpace(entry) == "" || strings.ContainsAny(entry, "\r\n") {
		return fmt.Errorf("a spec amendment is one non-empty line, not %q", entry)
	}
	path := fx.specFile()
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	head, end := answersSection(lines)
	var text string
	if head < 0 {
		text = strings.TrimRight(string(data), "\n") + "\n\n" + answersHeading + "\n\n" + entry + "\n"
	} else {
		for _, l := range lines[head+1 : end] {
			if strings.TrimRight(l, "\r") == entry {
				return nil
			}
		}
		at := end
		for at > head+1 && strings.TrimSpace(lines[at-1]) == "" {
			at-- // after the section's last line, before the blank lines that part it from the next
		}
		insert := []string{entry}
		if at == head+1 {
			insert = []string{"", entry}
		}
		text = strings.Join(slices.Insert(lines, at, insert...), "\n")
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
	}
	return config.AtomicWriteFile(path, []byte(text), info.Mode().Perm())
}
```

`internal/cli/flow_run_test.go`, `runFixture`: the fixture repo gets the spec the plan names and an identity, as a production repo has. Replace:

```go
	for _, args := range [][]string{{"init", "-q"}, {"add", "docs"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base"}} {
```

with:

```go
	// The spec fakeRunTools.CheckPlan names, committed at the base as a
	// production run's is: the real Answers reads it, and the manager's prefix
	// is its text at the base.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# A spec\n"), 0o600))
	// The repository has an identity of its own: the engine commits an owner's
	// answer to the spec, and a record's copy, with whatever the repository holds.
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "t"}, {"config", "user.email", "t@t"}, {"add", "docs"}, {"commit", "-q", "-m", "base"}} {
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestRunFX_AnswersAre|TestRunFX_AmendSpec|TestRunFX_Manager'`

Expected: `ok`. `CGO_ENABLED=0 go vet ./internal/cli/` prints nothing. All seven effects are now real, and `go build ./...` finds no temporary stub left in `flow_run_fx.go`.

This is the first task that runs the engine's managed-question tests against the real `Answers`, so run them all: `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowrun/` prints `ok` for both. Each of these parks a run on a managed question, so each reads the spec before it asks the manager: `TestFlowRun_EndToEnd`, `TestFlowRun_AnAnswerTakesTheManagersPlanCommit`, `TestFlowRun_AFailedAgentPointsAtItsLogAndRetriesWithTheDecision`, `TestFlowRun_AnAnswerRereadsTheStoriesOfAnEditedPlan` and `TestFlowRun_AnAnswerRefusesAPlanItCantReread` (both through `planEditFixture`), `TestFlowRun_Refusals`, `TestFlowRun_CancelEndsTheRunAndWritesItsRecord`, `TestFlowRun_TheEngineMarksItsJobs`, and Task 3.1's tests that use `parkedRun`. Without the fixture's spec every one of them stops on `open …/docs/spec.md: no such file or directory` (a missing spec stays an error in `Answers`, never "no answers") instead of parking; with it they park as before, through a manager step that ends as a failed report (the fixture has no manager agent, so no `claude` job starts and the fake's job numbers do not move: the retried developer of the failed-agent test is still `1.args`). `TestFlowRun_EndToEnd` and the failed-agent test answer from the owner, so the engine now also appends that answer to the spec's `## Answers` and commits it with the fixture's identity before it goes on.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(cli): read and append the spec's answers for the judge step, and give the engine's fixture a spec and an identity" -- internal/cli/flow_run_fx.go internal/cli/flow_run_judge.go internal/cli/flow_run_judge_test.go internal/cli/flow_run_test.go
```

### Task 3.6: The engine and `cancel` commit the record's copy, and the judge runs end to end

**Files:**
- Modify: `internal/cli/flow_run.go:540-568` (`record`)
- Test: `internal/cli/flow_run_judge_test.go`

- [ ] **Step 1: Write the failing tests**

`internal/cli/flow_run_judge_test.go`: the import block is unchanged. Append:

```go
// copyingTools is fakeRunTools whose profile names dir as the record's
// in-repo copy.
type copyingTools struct {
	fakeRunTools
	dir string
}

func (c copyingTools) Show() (string, error) {
	out, err := c.fakeRunTools.Show()
	return strings.Replace(out, "Record copy in the repo: none", "Record copy in the repo: "+c.dir, 1), err
}

// copyRun is runFixture with the record's copy named docs/runs (the
// fixture's repository has an identity for the engine's commit).
func copyRun(t *testing.T, stories ...flowrun.Story) (state string) {
	t.Helper()
	_, state, _ = runFixture(t, stories...)
	newRunTools = func(string) runTools { return copyingTools{fakeRunTools{stories: stories}, "docs/runs"} } // runFixture's cleanup restores it
	return state
}

// A run that ends has its record's in-repo copy committed by pathspec, in a
// commit of its own, and leaves the tree clean.
func TestFlowRun_TheEngineCommitsTheRecordsCopy(t *testing.T) {
	story := runStory("4", "intermediate-dev")
	state := copyRun(t, story)
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended plan: done")

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Empty(t, st.Why, "the copy was committed")
	assert.Equal(t, "docs(flow): record the run plan", gitIn(t, ".", "log", "-1", "--format=%s"))
	assert.Equal(t, "docs/runs/"+filepath.Base(st.Record), gitIn(t, ".", "show", "--name-only", "--format=", "HEAD"), "the copy alone")
	assert.Empty(t, gitIn(t, ".", "status", "--porcelain"))
}

// A cancel commits the copy too, though the run's last agent step is a
// manager that never started (the fixture has no manager agent: the step has
// no record, and nothing to cancel); a hook that refuses the commit leaves the
// copy written, the record kept, and the run's Why saying so.
func TestFlowRun_CancelCommitsTheRecordsCopyAndSaysWhenAHookRefuses(t *testing.T) {
	cancelled := func(t *testing.T, hook bool) (*flowrun.State, string) {
		state := copyRun(t, runStory("2", "intermediate-dev"))
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "engine", "plan")
		require.NoError(t, err)
		if hook {
			require.NoError(t, os.MkdirAll(filepath.Join(".git", "hooks"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(".git", "hooks", "pre-commit"), []byte("#!/bin/sh\necho 'hook said no' >&2\nexit 1\n"), 0o700))
		}
		before := gitIn(t, ".", "rev-parse", "HEAD")
		out, _, err := runRun(t, "", "cancel", "plan")
		require.NoError(t, err, out)
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		require.Equal(t, flowrun.Cancelled, st.Status)
		return st, before
	}
	t.Run("a cancel", func(t *testing.T) {
		st, before := cancelled(t, false)
		assert.Empty(t, st.Why)
		assert.NotEqual(t, before, gitIn(t, ".", "rev-parse", "HEAD"))
		assert.Equal(t, "docs/runs/"+filepath.Base(st.Record), gitIn(t, ".", "show", "--name-only", "--format=", "HEAD"))
		assert.Empty(t, gitIn(t, ".", "status", "--porcelain"))
	})
	t.Run("a hook that refuses the commit", func(t *testing.T) {
		st, before := cancelled(t, true)
		assert.Contains(t, st.Why, "was written but not committed")
		assert.Contains(t, st.Why, "hook said no")
		assert.Equal(t, before, gitIn(t, ".", "rev-parse", "HEAD"), "no commit was made")
		assert.FileExists(t, st.Record, "the record is kept")
		assert.FileExists(t, filepath.Join("docs", "runs", filepath.Base(st.Record)), "and so is its copy")
	})
}

// A cancel that crashed after the copy's commit and before it saved the state
// runs again: it finds the commit among the run's own and writes no second
// copy (<name>-2.md) or commit.
func TestFlowRun_ACancelReplayedAfterTheCopysCommitCommitsNoSecondCopy(t *testing.T) {
	state := copyRun(t, runStory("2", "intermediate-dev"))
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	committed := gitIn(t, ".", "rev-parse", "HEAD")

	st, err := flowrun.Load(path) // the crash: the commit was made, the state not saved
	require.NoError(t, err)
	st.Status, st.Record, st.End = flowrun.Running, "", ""
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)

	assert.Equal(t, committed, gitIn(t, ".", "rev-parse", "HEAD"), "no second commit")
	copies, err := os.ReadDir(filepath.Join("docs", "runs"))
	require.NoError(t, err)
	assert.Len(t, copies, 1, "no second copy")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
	assert.Empty(t, st.Why)
}

// A copy directory that .gitignore covers can't be committed, and the engine
// says so: git has nothing to commit there, which Commit answers with the
// current HEAD, and the copy would otherwise be silently lost.
func TestFlowRun_ARecordCopyThatGitIgnoresIsReported(t *testing.T) {
	state := copyRun(t, runStory("4", "intermediate-dev"))
	require.NoError(t, os.WriteFile(".gitignore", []byte("docs/runs/\n"), 0o600))
	gitIn(t, ".", "add", ".gitignore")
	gitIn(t, ".", "commit", "-q", "-m", "ignore the run copies")
	before := gitIn(t, ".", "rev-parse", "HEAD")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.Done, st.Status)
	assert.Contains(t, st.Why, "docs/runs/"+filepath.Base(st.Record))
	assert.Contains(t, st.Why, "git ignores it")
	// HEAD moves during the run (the fake developer commits "dev"), so "no
	// record commit" is read from the commits since before, not from HEAD.
	subjects := strings.Split(gitIn(t, ".", "log", "--format=%s", before+"..HEAD"), "\n")
	assert.Contains(t, subjects, "dev", "the developer's commit is in the window, so it is not empty")
	assert.NotContains(t, subjects, "docs(flow): record the run plan", "no commit holds the record's copy")
	assert.Empty(t, gitIn(t, ".", "ls-files", "docs/runs"), "and git tracks none of it")
	assert.FileExists(t, filepath.Join("docs", "runs", filepath.Base(st.Record)), "the copy is written")
}

// The judge on the real effects, end to end: story 2's NEEDS_CONTEXT goes to
// a manager run, whose spec prefix is the spec at the base and whose
// environment holds the plan; its ANSWER: and AMEND: are recorded in the
// spec, committed, and become the developer's answer; the run ends with the
// tree clean.
func TestFlowRun_AManagerAnswersAQuestionAndTheEngineRecordsIt(t *testing.T) {
	_, state, logDir := runFixture(t, runStory("2", "intermediate-dev"))
	root := os.Getenv(flow.EnvRoot)
	require.NoError(t, os.WriteFile(filepath.Join(root, "plugin", "agents", "manager.md"),
		[]byte("---\nname: manager\nmodel: sonnet\nskills:\n  - flow:habits\n---\n\nYou judge.\n"), 0o600))
	script := strings.Replace(fakeRunClaude, "case \"$prompt\" in\n",
		"case \"$prompt\" in\n  *\"Question key:\"*) result 'ANSWER: Blue.\\nAMEND: Blue is the colour.\\nSTATUS: DONE';;\n", 1)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(firstOnPath(t, "claude")), "claude"), []byte(script), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join("docs", "spec.md"), []byte("# Spec\n\nBlue or red.\n"), 0o600)) // the fixture's spec, with a question's two answers in it
	gitIn(t, ".", "add", "docs/spec.md")
	gitIn(t, ".", "commit", "-q", "-m", "a spec")
	cwd, err := os.Getwd()
	require.NoError(t, err)

	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended plan: done", "the manager answered: nothing parked")

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	require.Len(t, st.Answers, 1)
	assert.Equal(t, flowrun.FromManager, st.Answers[0].From)
	assert.Equal(t, "Blue.", st.Answers[0].Answer)
	spec, err := os.ReadFile(filepath.Join("docs", "spec.md"))
	require.NoError(t, err)
	assert.Contains(t, string(spec), "\n## Answers\n")
	assert.Contains(t, string(spec), "-- manager: Blue is the colour.")
	assert.Contains(t, gitIn(t, ".", "log", "--format=%s"), "docs(flow): record the answer to ")
	assert.Empty(t, gitIn(t, ".", "status", "--porcelain"), "the spec's commit left the tree clean")

	var found bool
	files, err := filepath.Glob(filepath.Join(logDir, "*.args"))
	require.NoError(t, err)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		lines := strings.Split(string(raw), "\n")
		for i, l := range lines {
			if l != "--append-system-prompt-file" || i+1 >= len(lines) {
				continue
			}
			found = true
			prefix, err := os.ReadFile(lines[i+1])
			require.NoError(t, err)
			assert.Equal(t, "# Spec\n\nBlue or red.\n", string(prefix), "the spec as it stood at the base, before the amendment")
			assert.Equal(t, filepath.Join(cwd, "docs", "plan.md"), jobEnv(t, logDir, strings.TrimSuffix(filepath.Base(f), ".args")+".env")[envFlowPlan])
		}
	}
	assert.True(t, found, "the manager's job passed a prefix file")
}
```

Fails without: TestFlowRun_TheEngineCommitsTheRecordsCopy: the `fx.Commit` call removed from `record` (the copy stays untracked, so the `git status` assertion and the subject check fail). TestFlowRun_CancelCommitsTheRecordsCopyAndSaysWhenAHookRefuses: the commit not made on the cancel path (the first case's `rev-parse` is unchanged), a refusal swallowed (the second case's `Why` is empty), or the refusal turned into a lost record (`st.Record` missing). TestFlowRun_ACancelReplayedAfterTheCopysCommitCommitsNoSecondCopy: the `recordCommitted` check removed from `record` (the replay writes `<name>-2.md` and commits it, so HEAD moves and the directory holds two copies). TestFlowRun_ARecordCopyThatGitIgnoresIsReported: the `ls-files` check removed (the empty status gives `Commit`'s "nothing to commit" head, `Why` stays empty), or the copy committed in spite of the ignore (a forced add: the record's subject is among the commits since `before` and `ls-files` lists the copy). TestFlowRun_AManagerAnswersAQuestionAndTheEngineRecordsIt: the real `Manager` not wired into the engine (no manager job, `found` is false and the question parks), `AmendSpec` or `Commit` still stubbed (the spec has no `## Answers`, or the tree is dirty and the next dispatch parks as tree-moved), or the prefix read from the worktree's spec after the amendment (`# Spec` plus the answers).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_TheEngineCommitsTheRecordsCopy|TestFlowRun_CancelCommitsTheRecordsCopy|TestFlowRun_ACancelReplayed|TestFlowRun_ARecordCopyThatGitIgnores|TestFlowRun_AManagerAnswers'`

Expected: the first fails on `git status --porcelain` showing `?? docs/runs/` (the copy is written and not committed); the cancel cases fail the same way (the first on the unchanged HEAD, the second on a `Why` with no `hook said no`); the replay test fails on `Len` (two copies: the replay writes `<name>-2.md`, and with Step 3 but not its `recordCommitted` check it would also commit it, moving HEAD); the ignored-copy test fails on an empty `Why`; the last passes when Tasks 3.3 to 3.5 and Story 2 are in, since nothing in this task changes the judge.

- [ ] **Step 3: Implement**

`internal/cli/flow_run.go`, `record`, which `engine` and `cancel` both reach through `writeRecord`. The copy is committed by pathspec, in a commit of its own, unless this run's own commits already hold it. Replace:

```go
	if st.RecordCopy != "" {
		top, err := fx.git("rev-parse", "--show-toplevel")
```

with:

```go
	if st.RecordCopy != "" {
		if fx.recordCommitted(st) {
			return nil // a replay after a crash between that commit and the state's save: the copy is in the repository already
		}
		top, err := fx.git("rev-parse", "--show-toplevel")
```

Replace:

```go
		if err := config.AtomicWriteFile(filepath.Join(copyDir, name), []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}
```

with:

```go
		if err := config.AtomicWriteFile(filepath.Join(copyDir, name), []byte(text), 0o644); err != nil {
			return err
		}
		rel := filepath.ToSlash(filepath.Join(st.RecordCopy, name))
		// git has nothing to commit in an ignored directory, which Commit answers
		// with the current HEAD: say it can't be committed instead of losing the copy.
		ignored, err := fx.git("ls-files", "--others", "--ignored", "--exclude-standard", "--", topPath(rel))
		if err != nil {
			return err
		}
		if ignored != "" {
			return fmt.Errorf("its in-repo copy %s was written, but git ignores it, so it can't be committed (check .gitignore against the profile's paths.records)", rel)
		}
		c, err := fx.Commit(rel, recordSubject(st.ID))
		if err != nil {
			return err
		}
		if c.Refused != "" {
			return fmt.Errorf("its in-repo copy %s was written but not committed: %s", rel, c.Refused)
		}
	}
	return nil
}

// recordSubject is the subject of the engine's commit of run id's record copy.
func recordSubject(id string) string { return "docs(flow): record the run " + id }

// recordCommitted reports whether the run's own commits (State.Base..HEAD)
// already hold the commit of its record's copy: a cancel or an engine that
// crashed between that commit and its save runs record again, and would commit
// a second copy as <name>-2.md. False when git can't say, which writes it.
func (fx *runFX) recordCommitted(st *flowrun.State) bool {
	subjects, err := fx.git("log", "--format=%s", st.Base+"..HEAD")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(subjects, "\n") {
		if line == recordSubject(st.ID) {
			return true
		}
	}
	return false
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_TheEngineCommitsTheRecordsCopy|TestFlowRun_CancelCommitsTheRecordsCopy|TestFlowRun_ACancelReplayed|TestFlowRun_ARecordCopyThatGitIgnores|TestFlowRun_AManagerAnswers|TestFlowRun_CancelEnds|TestFlowRun_EndToEnd'`

Expected: `ok`. Then the whole package and the engine's: `CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowrun/` prints `ok` for both.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(cli): commit the run record's in-repo copy when a run ends or is cancelled" -- internal/cli/flow_run.go internal/cli/flow_run_judge_test.go
```

### Task 3.7: What an owner at a terminal gets: clean repo paths from `start`, one working directory, and the manager's words in `show` and `wait`

**Files:**
- Modify: `internal/cli/flow_run.go:181`, `:452`, `:773`, `:931`, `:986` (the five `os.Getwd()` lines), `:208` and `:247` (`start`'s plan and spec), `:723-727` (`printRunStop`), `:1112-1117` (`show`'s question)
- Modify: `internal/cli/flow_run_judge.go`
- Test: `internal/cli/flow_run_judge_test.go`

`State.Plan` and `State.Spec` are repo-relative, clean paths (the names contract): Story 2 compares them as they are with the paths `git status` lists, which are the repository's whatever directory git runs in, and this story's effects open them from the run's directory. `start` stored `args[0]` as typed, so `./docs/plan.md`, an absolute path, or `plan.md` typed in `docs/` made every such comparison miss. Two things follow. `start` stores the paths normalised and refuses a plan outside the repository. And every `loom flow run` command that reads the state works from the repository's top (the process changes its directory there first), so a path stored relative to the top resolves for `engine`, `answer`, `resume` and `cancel` too, whatever directory the owner typed them in. Last, the three words the manager adds to a question (`Ask`, `Reading`, `Recommend`) reach a terminal: `show` and `wait` printed only the question's text, paths and takes, so an owner at a terminal never saw them although the CLI is one of the owner's channels.

- [ ] **Step 1: Write the failing tests**

Append to `internal/cli/flow_run_judge_test.go`:

```go
// start stores the plan and the spec as clean repo-relative paths, however the
// plan was typed, and from whatever directory: Story 2 compares them with the
// repository's paths that git lists.
func TestFlowRun_StartStoresRepoRelativePaths(t *testing.T) {
	for _, c := range []struct{ name, dir, typed string }{
		{"as typed", "", "docs/plan.md"},
		{"a ./ prefix", "", "./docs/plan.md"},
		{"not clean", "", "docs/../docs//plan.md"},
		{"absolute", "", "ABS"},
		{"from a subdirectory", "docs", "plan.md"},
		{"from a subdirectory, up and over", "docs", "../docs/plan.md"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
			repo, err := os.Getwd()
			require.NoError(t, err)
			typed := c.typed
			if typed == "ABS" {
				typed = filepath.Join(repo, "docs", "plan.md")
			}
			if c.dir != "" {
				t.Chdir(filepath.Join(repo, c.dir))
			}
			out, _, err := runRun(t, "", "start", typed)
			require.NoError(t, err, out)
			st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
			require.NoError(t, err)
			assert.Equal(t, "docs/plan.md", st.Plan)
			assert.Equal(t, "docs/spec.md", st.Spec)
		})
	}
}

// A plan outside the repository is refused with exit 2, whether it is named by
// an absolute path or by a path that climbs out; nothing is written or queued.
func TestFlowRun_StartRefusesAPlanOutsideTheRepository(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	outside := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(outside, []byte("# A plan\n"), 0o600))
	for _, typed := range []string{outside, "../plan.md"} {
		_, _, err := runRun(t, "", "start", typed)
		require.Error(t, err, typed)
		assert.Equal(t, exitUsage, exitCode(t, err), typed)
		assert.ErrorContains(t, err, "is outside the repository", typed)
	}
	assert.NoFileExists(t, filepath.Join(state, "runs", "plan.json"))
	assert.Empty(t, d.jobs(), "nothing was queued")
}

// The commands that read a run's state work from the repository's top, whatever
// directory they are typed in: the stored paths are the top's.
func TestFlowRun_CommandsWorkFromASubdirectoryOfTheRepo(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	repo, err := os.Getwd()
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)

	t.Chdir(filepath.Join(repo, "docs"))
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err, "the engine reads the spec at docs/spec.md, not docs/docs/spec.md")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)

	t.Chdir(filepath.Join(repo, "docs"))
	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner")
	require.NoError(t, err, out)
	t.Chdir(filepath.Join(repo, "docs"))
	out, _, err = runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
}

// show and wait print what the manager made of a parked question, each of its
// ask, reading and recommendation that it has, and print nothing of them for a
// question that has none.
func TestFlowRun_ShowAndWaitPrintTheManagersAskReadingAndRecommendation(t *testing.T) {
	_, path := parkedRun(t)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Question.Ask, st.Question.Reading, st.Question.Recommend = "", "", ""
	require.NoError(t, flowrun.Save(path, st))
	for _, command := range []string{"wait", "show"} {
		out, _, err := runRun(t, "", command, "plan")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "ask:", command)
		assert.NotContains(t, out, "reading:", command)
		assert.NotContains(t, out, "recommend:", command)
	}

	st.Question.Ask = "Which colour should the border be?"
	st.Question.Reading = "The spec says blue in section 2 and red in section 5."
	st.Question.Recommend = "blue"
	require.NoError(t, flowrun.Save(path, st))
	for _, command := range []string{"wait", "show"} {
		out, _, err := runRun(t, "", command, "plan")
		require.NoError(t, err, out)
		assert.Contains(t, out, "ask: Which colour should the border be?\n", command)
		assert.Contains(t, out, "reading: The spec says blue in section 2 and red in section 5.\n", command)
		assert.Contains(t, out, "recommend: blue\n", command)
	}
}
```

Fails without: TestFlowRun_StartStoresRepoRelativePaths: `plan` left as `args[0]` (the `./`, unclean, absolute and subdirectory cases store what was typed), the directory the command ran in used instead of the top (the subdirectory cases store `plan.md`), or `Spec: spec` left as `checked.Spec` (a check-plan that prints another form is stored as printed). TestFlowRun_StartRefusesAPlanOutsideTheRepository: the `..` test dropped from `repoRelative` (the climbing path is stored as `../plan.md`, and `start` goes on to read a file the repository doesn't hold), or the refusal made an exit 125. TestFlowRun_CommandsWorkFromASubdirectoryOfTheRepo: `atRepoTop` not used by `engine` (the real `Answers` opens `docs/docs/spec.md` and the engine stops with an error, so its `require.NoError` fails), or by `answer` or `cancel` (their git calls and `check-plan` read `docs/plan.md` from `docs/`). TestFlowRun_ShowAndWaitPrintTheManagersAskReadingAndRecommendation: `printAsk` not called from `printRunStop` (the `wait` case) or from `show` (the `show` case), a field left out of it (its line is missing), or the lines printed when the question has none (the first loop's `NotContains`).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_StartStoresRepoRelativePaths|TestFlowRun_StartRefusesAPlanOutside|TestFlowRun_CommandsWorkFromASubdirectory|TestFlowRun_ShowAndWaitPrint'`

Expected: `TestFlowRun_StartStoresRepoRelativePaths` fails on every case but the first with `Expected: "docs/plan.md" Actual: "./docs/plan.md"` (`"ABS"` as the absolute path, `plan.md` and `../docs/plan.md` for the subdirectory cases); the outside test fails on `require.Error` (`start` goes on to the doctor and check-plan); the subdirectory test fails on the engine's `require.NoError` (`open …/docs/docs/spec.md: no such file or directory`); the last fails on the `Contains` lines.

- [ ] **Step 3: Implement**

`internal/cli/flow_run.go`. Append the two helpers:

```go

// atRepoTop changes the process's directory to the top of the repository it
// runs in, and is that top and the directory it ran in. Every loom flow run
// command works from the top: State.Plan and State.Spec are paths relative to
// it, which the git, check-plan and file reads of the engine and of answer,
// resume and cancel resolve there, from whatever directory the owner typed the
// command in.
func atRepoTop() (top, from string, err error) {
	from, err = os.Getwd()
	if err != nil {
		return "", "", err
	}
	if top, err = (&runFX{cwd: from}).git("rev-parse", "--show-toplevel"); err != nil {
		return "", "", err
	}
	if err := os.Chdir(top); err != nil {
		return "", "", err
	}
	return top, from, nil
}

// repoRelative is p, typed relative to dir or absolute, as a clean slash path
// relative to the repository's top; an error when it lies outside the
// repository. Symlinks of the top and of p's directory are resolved first, so
// /var and /private/var name the same place.
func repoRelative(top, dir, p string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		p = filepath.Join(resolved, filepath.Base(p))
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	rel, err := filepath.Rel(top, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository %s", p, top)
	}
	return filepath.ToSlash(rel), nil
}
```

The five `cwd, err := os.Getwd()` lines (`grep -n 'cwd, err := os.Getwd()' internal/cli/flow_run.go` prints 5 lines, in `start`, `engine`, `answer`, `resume` and `cancel`, and 0 after this edit; the only `os.Getwd()` left is `atRepoTop`'s). In `start`, replace:

```go
			cwd, err := os.Getwd()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			tools := newRunTools(root)
```

with:

```go
			cwd, here, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			tools := newRunTools(root)
```

and in each of the other four, replace the line `cwd, err := os.Getwd()` with:

```go
			cwd, _, err := atRepoTop()
```

In `start`, replace:

```go
			plan := args[0]
			raw, fails, err := tools.CheckPlan(plan)
```

with:

```go
			plan, err := repoRelative(cwd, here, args[0])
			if err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow run: the plan " + err.Error()}
			}
			raw, fails, err := tools.CheckPlan(plan)
```

Replace:

```go
			if err := json.Unmarshal(raw, &checked); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: check_plan.py --json: " + err.Error()}
			}
			show, err := tools.Show()
```

with:

```go
			if err := json.Unmarshal(raw, &checked); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: check_plan.py --json: " + err.Error()}
			}
			spec := checked.Spec
			if spec != "" {
				if spec, err = repoRelative(cwd, cwd, spec); err != nil {
					return &ExitError{Code: exitUsage, Msg: "loom flow run: the spec " + err.Error()}
				}
			}
			show, err := tools.Show()
```

Replace:

```go
				Schema: flowrun.Schema, Status: flowrun.Running, Plan: plan, Spec: checked.Spec, Base: base,
```

with:

```go
				Schema: flowrun.Schema, Status: flowrun.Running, Plan: plan, Spec: spec, Base: base,
```

`printRunStop`. Replace:

```go
		fmt.Fprintf(out, "parked %s: %s%s\n%s\n", st.ID, q.Kind, where, strings.TrimSpace(q.Text))
		if len(q.Paths) > 0 {
```

with:

```go
		fmt.Fprintf(out, "parked %s: %s%s\n%s\n", st.ID, q.Kind, where, strings.TrimSpace(q.Text))
		printAsk(out, q)
		if len(q.Paths) > 0 {
```

`show`. Replace:

```go
				fmt.Fprintf(w, "question (%s): %s\n", q.Kind, oneLine(q.Text))
				if len(q.Paths) > 0 {
```

with:

```go
				fmt.Fprintf(w, "question (%s): %s\n", q.Kind, oneLine(q.Text))
				printAsk(w, q)
				if len(q.Paths) > 0 {
```

`internal/cli/flow_run_judge.go`. Append:

```go

// printAsk prints what the manager made of a question, each of its Ask,
// Reading and Recommend that it has, on a line of its own: the card's words,
// for an owner at a terminal.
func printAsk(w io.Writer, q *flowrun.Question) {
	for _, f := range []struct{ label, text string }{{"ask", q.Ask}, {"reading", q.Reading}, {"recommend", q.Recommend}} {
		if text := oneLineFields(f.text); text != "" {
			fmt.Fprintf(w, "%s: %s\n", f.label, text)
		}
	}
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./internal/cli/ -run 'TestFlowRun_'`

Expected: `ok`: the new tests, and every earlier `TestFlowRun_…` test, whose repository is the top they already ran in. `CGO_ENABLED=0 go vet ./internal/cli/` prints nothing. The parked runs of the earlier tests now print a `reading:` line in `wait` and `show` (the manager's failed start), which their `Contains` assertions on the question's text and `answer with:` line are not affected by.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(cli): start stores repo-relative paths, the run commands work from the top, and show and wait print the manager's words" -- internal/cli/flow_run.go internal/cli/flow_run_judge.go internal/cli/flow_run_judge_test.go
```

### Task 3.8: `/flow:run` only starts the run, and the docs say who answers

**Files:**
- Modify: `flow/plugin/skills/run/SKILL.md`
- Modify: `flow/plugin/docs/dispatch.md:58-72`, `:586`, `:599-601`, `:895-896`, `:949-961`, `:975`, `:994-996`
- Modify: `flow/plugin/docs/records.md:10-11`, `:99`
- Modify: `flow/plugin/skills/retro/SKILL.md:145-146`
- Modify: `internal/cli/flow_run.go:41` (the `run` command's `Short`)
- Modify: `flow/README.md:3`
- Modify: `USAGE.md:1150`, `:1402`
- Modify: `internal/cli/README.md` (before the commands table)

- [ ] **Step 1: Write the skill**

`flow/plugin/skills/run/SKILL.md`: replace the whole file with:

```markdown
---
name: run
description: Start a plan's run with loom's run engine from a fresh session (/clear, then /flow:run <plan>), name where to watch it, and end. The engine drives every story through headless flow agents and gates, asks a headless manager each question it would park on, and shows what only the owner can answer as a card the owner answers from the PWA, the TUI or the CLI. It writes the run's record itself.
argument-hint: <plan path>
disable-model-invocation: true
---

Start the run of the plan at `$ARGUMENTS` with loom's run engine, tell the
owner where to watch it, and end your turn. Nothing waits on a session: the
engine asks `flow:manager` each question it would park on, and a question only
the owner can answer is a card on this session. Start from a fresh session
(`/clear` first), and keep your turns few.

1. Run `loom flow run start $ARGUMENTS`. If it refuses, show its lines and
   stop. (It refuses unless `claude_permission_mode` is `auto` or
   `bypassPermissions`, since its agents run headless; and it refuses a dirty
   tree, a failing doctor or check-plan, and a run here that hasn't ended.) It
   prints `started <run>, job <N>`.
2. Tell the owner, in a few lines and without waiting:
   - the run's id, and that the flow board of this session in the PWA shows it
     (`loom flow run show <run>` shows it in a terminal);
   - that the engine answers what the spec settles, and a question only the
     owner can answer arrives as a card: in the PWA's flow board, as a push,
     and in the TUI on this session with the `A` key; or from a terminal with
     `loom flow run answer <run> --from owner [--key <key>] < answer`;
   - that the daemon resumes a lost engine once per loss, and a card offers
     `resume` (`loom flow run resume <run>`) when the resumed engine is lost
     again before it finishes a step; `loom flow run cancel <run>` ends the run
     and writes its record.
3. When the plan has a `**Part:** N of M` line with N below M, add what comes
   next: when the run has ended, merge this part to main, then start a design
   session for part N+1 from the spec's `## Delivery` section (the dispatch
   guide's Epics section).
4. End your turn. Do not run `loom flow run wait`, answer a question, commit
   anything, or start a developer or verifier in this worktree: the engine
   does all of it, and commits the spec's answers, the plan's edits and the
   record's copy itself. Write nothing to your memory about the run: its
   record, and the doc passes' lessons in the repo, hold what is worth keeping.
```

- [ ] **Step 2: Update the dispatch guide**

`flow/plugin/docs/dispatch.md`. Replace:

```
It asks the manager every judgement as a typed question: a NEEDS_CONTEXT,
an intermediate's BLOCKED, a design finding, a premise's DESIGN verdict,
findings a fix round left open, a second gate failure, a failed agent, a
doc pass that changed what isn't a doc, a tree that moved. The manager waits on `loom flow run wait` in a background
Bash, which costs no turns, and answers with `loom flow run answer --from
spec|owner`: the record counts the questions the spec settled, which a
judge (3c, not built) could have answered, against the ones that needed the
owner. A failed agent's question takes a decision, which its retry's brief
carries. A plan the manager edits and commits with an answer moves the
stories' line ranges for the later briefs; a run can't add, remove or
reorder its stories. `start` refuses a `claude_permission_mode` other than
```

with:

```
It asks a typed question for every judgement: a NEEDS_CONTEXT, an
intermediate's BLOCKED, a design finding, a premise's DESIGN verdict, findings
a fix round left open, a second gate failure, a failed agent, a doc pass that
changed what isn't a doc, a tree that moved. Every one of those but the last
goes to `flow:manager` first, a headless agent run: its system prompt is the
spec as it stood at the run's base commit (`prefix.md`, passed as
`--append-system-prompt-file`, the same bytes in every call so the prompt
cache holds), its brief the spec's `## Answers` and the question, and its
report is `ANSWER:` (with `AMEND:`, the text the spec should keep) or
`OWNER:` (with `READING:` and `RECOMMEND:`). The engine appends each
amendment, and each owner's answer to a question the manager is asked first,
to `## Answers` and commits the spec by pathspec. The manager may edit the
plan, the one file its guard lets it write (`LOOM_FLOW_PLAN`); a plan that
fails check-plan or changes the story list goes back to it once, then to the
owner. A tree that moved, a lane, a commit a hook refused, a `stop` and a
question the manager hands over park the run as a card, which the owner
answers from the PWA's flow board, the TUI's overlay or `loom flow run answer
RUN --from owner [--key KEY] < answer`; `--key` refuses an answer to any
question but the one its sender saw. No session waits on the run: `/flow:run`
starts it and ends. The daemon resumes a lost engine once per loss (`loom flow
run resume RUN --auto`; the engine clears the mark of that resume on its first
save after a step ends), and a loss of the resumed engine before that is a card
too. The record counts the
answers by source, and its in-repo copy, when the profile names a directory,
is committed by pathspec when the run ends or is cancelled. A failed agent's
question takes a decision, which its retry's brief carries. A plan the
manager edits moves the stories' line ranges for the later briefs; a run
can't add, remove or reorder its stories. `start` refuses a
`claude_permission_mode` other than
```

Seven more places in `flow/plugin/docs/dispatch.md` speak of the manager as the run's session, or of what it does at the run's end, and the engine's questions now go to a headless agent. Replace:

```
The tiers spend each model where it pays. The manager holds the judgment and
talks to the owner, but sits idle while the plan runs. Loom's run engine, a
Go process, routes the work and spends no tokens. The developers (Haiku or
```

with:

```
The tiers spend each model where it pays. In a run, `flow:manager`, a headless
agent the engine asks one question at a time, holds the judgment, and the owner
answers only what it hands over; the session that starts the run ends its turn
at once. Loom's run engine, a Go process, routes the work and spends no tokens. The developers (Haiku or
```

Replace:

```
manager turn re-reads the whole conversation. The drafting manager's turns are
its agents' reports, and the run manager's are the engine's questions, so a
design conversation carried into either is paid for again on
```

with:

```
manager turn re-reads the whole conversation. The drafting manager's turns are
its agents' reports, and the run session has only the few it takes to start
the run, so a design conversation carried into either is paid for again on
```

Replace:

```
| The last resort: a slice an `flow:intermediate-dev` failed twice, the second time with the manager's decision in its brief, or one the manager asks for | `flow:senior-dev` (Opus @ high) |
```

with:

```
| The last resort: a slice an `flow:intermediate-dev` failed twice, the second time with the answer to its question in its brief, or one the owner asks for | `flow:senior-dev` (Opus @ high) |
```

Replace:

```
`BLOCKED` moves the slice to `flow:intermediate-dev`; an intermediate's goes to
the manager for a decision, then to a fresh `flow:intermediate-dev`, and only if that
fails as well to `flow:senior-dev`. Outside a plan, dispatch a developer with a
```

with:

```
`BLOCKED` moves the slice to `flow:intermediate-dev`; an intermediate's is a
question the engine puts to `flow:manager` (and to the owner when it hands it
over), and the answer goes to a fresh `flow:intermediate-dev`, and only if that
fails as well to `flow:senior-dev`. Outside a plan, dispatch a developer with a
```

Replace:

```
Pausing the manager's session spares the run's jobs; killing it ends the run. Agents run with `--max-turns` from their
```

with:

```
Pausing the session that started the run spares the run's jobs; killing it ends the run. Agents run with `--max-turns` from their
```

Replace:

```
It never touches code, generated files or the owner's memory, which the
manager updates at the run's end. When it committed,
```

with:

```
It never touches code, generated files or the owner's memory. When it committed,
```

Replace:

```
dirty, or whose commits don't apply, asks the manager `lane`: `retry`
after fixing it by hand, `redo` to build the story again in the session's
worktree, or `stop`. A lane is removed only once its commits are on the
```

with:

```
dirty, or whose commits don't apply, parks the run at once as a `lane`
question for the owner (the manager is not asked): `retry` after fixing it by
hand, `redo` to build the story again in the run's worktree, or `stop`. A
lane is removed only once its commits are on the
```

- [ ] **Step 3: Update the records guide, the retro skill, the `run` command's help, the flow README, USAGE and the package README**

`flow/plugin/docs/records.md`. The copy is committed by the engine, not by a manager, and the notes' answers come from the manager agent's spec-settled answers and the owner's. Replace:

```
`paths.records`, the engine also writes a copy there, which the manager
commits in the repo. Records hold facts. Judging them is a
```

with:

```
`paths.records`, the engine also writes a copy there and commits it by
pathspec, in a commit of its own, when the run ends or is cancelled (a hook
that refuses the commit, or a `.gitignore` that covers the directory, leaves
the copy written and says so in the run's `Why`). Records hold facts. Judging them is a
```

Replace:

```
4. **Notes**: facts worth keeping, such as answers the manager or owner gave
```

with:

```
4. **Notes**: facts worth keeping, such as answers the spec settled or the owner gave
```

`flow/plugin/skills/retro/SKILL.md`. Replace:

```
- A record's cost section covers the run's time window, so a side question
  the manager answered during the run lands in `main`.
```

with:

```
- A record's cost section covers the run's time window, so a side question
  a session answered during the run lands in `main`.
```

`internal/cli/flow_run.go`, the `run` command. Replace:

```go
		Short: "Run a plan with the run engine: it drives the stories, and parks on every question for the manager",
```

with:

```go
		Short: "Run a plan with the run engine: it drives the stories, asks a headless manager each question it can, and parks on what only the owner can answer",
```

`flow/README.md`. Replace:

```
and asks the manager every judgement (`/flow:run`, `loom flow run`, in [`../internal/flowrun`](../internal/flowrun))
```

with:

```
and asks `flow:manager`, a headless agent, each judgement, and the owner only what it hands over (`/flow:run`, `loom flow run`, in [`../internal/flowrun`](../internal/flowrun))
```

`USAGE.md`, the `/flow:run` bullet. Replace:

```
parks on every question for the session to answer from the spec or ask you, and writes the run's record.
```

with:

```
asks a headless `flow:manager` each question it would park on, shows what only you can answer as a card (in the PWA's flow board, in the TUI with `A` on the session, or by `loom flow run answer`), and writes the run's record. The session that starts the run ends its turn at once.
```

`USAGE.md`, the flow run row (line 1402). Replace:

```
`flow run answer <run> --from spec\|owner < answer`, `flow run show\|list\|resume\|cancel [<run>]`
```

with:

```
`flow run answer <run> --from spec\|owner [--key <key>] < answer`, `flow run resume [<run>] [--auto]`, `flow run show\|list\|cancel [<run>]`
```

and replace:

```
which the record counts, queue a lost engine again, or cancel the run and write its record |
```

with:

```
which the record counts (`--key` refuses an answer to any question but the one named), queue a lost engine again (`--auto` is the daemon's automatic resume, once per loss: it does nothing for an engine that isn't lost and refuses a run it resumed whose engine has made no progress since), or cancel the run and write its record (the engine and a cancel commit the record's in-repo copy by pathspec when the profile names a directory) |
```

`internal/cli/README.md`. Replace:

```
| Command | Request or read |
|---|---|
| `workspace add` | `Register` |
```

with:

```
The run engine's judge effects on `runFX` live in `flow_run_judge.go`. `Manager` starts `flow:manager` as an agent run whose record keeps its prefix file (`AgentRecord.Prefix`, the spec at the run's base commit, passed as `--append-system-prompt-file`) and its plan (`AgentRecord.Plan`, the job's `LOOM_FLOW_PLAN`), so a retry and a resume pass both again; `Answers` and `AmendSpec` read and append the spec's `## Answers` section; `Dirty`, `CheckPlan`, `DropPlanEdit` and `Commit` run over the worktree's git and the run's plan. `flow run answer --key` refuses an answer to a question other than the open one, and `flow run resume --auto` is the daemon's automatic resume, once per loss, decided under the run's lock. `flow run start` stores the plan and spec as repo-relative paths (`repoRelative`), every `flow run` command works from the repository's top (`atRepoTop`), and `flow run show` and `wait` print the manager's ask, reading and recommendation (`printAsk`). The engine and `flow run cancel` commit the record's in-repo copy by pathspec (`writeRecord`).

| Command | Request or read |
|---|---|
| `workspace add` | `Register` |
```

- [ ] **Step 4: Run the checks**

Run: `bash flow/lib/test.sh` (the plugin's skills and docs are linted by `loom flow check-agents`) and `CGO_ENABLED=0 go test ./tools/claudemd/ -run TestRepo_ClaudeMDStructure && CGO_ENABLED=0 go test -timeout 30m ./internal/cli/ ./internal/flowrun/ ./flow/`

Expected: each prints `ok`, and `bash flow/lib/test.sh` ends with its pass line. The README's paths and names (`flow_run_judge.go`, `AgentRecord.Prefix`, `writeRecord`, `repoRelative`, `atRepoTop`, `printAsk`) resolve, which the structure test checks.

- [ ] **Step 5: Commit**

```bash
git commit -m "docs(flow,cli): /flow:run starts the run and ends; the guides, USAGE and READMEs say who answers" -- flow/plugin/skills/run/SKILL.md flow/plugin/docs/dispatch.md flow/plugin/docs/records.md flow/plugin/skills/retro/SKILL.md flow/README.md USAGE.md internal/cli/README.md internal/cli/flow_run.go
```

## Story 4: The card in the daemon: published, counted, answered, and a lost engine resumed once

- **Developer:** intermediate-dev
- **Files:** `internal/flowview/find.go`, `internal/flowview/find_test.go`, `internal/flowview/README.md`, `core/view.go`, `core/view_test.go`, `core/views.go`, `core/model.go`, `core/flows.go`, `core/flows_test.go`, `core/flow_cards.go`, `core/flow_cards_test.go`, `core/iface.go`, `core/loop_core.go`, `core/requests.go`, `core/requests_test.go`, `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `core/README.md`, `docs/claude/adding-a-core-method.md`, `docs/ARCHITECTURE.md`, `ui/card.go`, `ui/card_test.go`, `session/claude_flow.go`, `session/claude_flow_test.go`, `session/seams.go`
- **Interfaces:** exposes `flowview.Summary.OpenQuestion`, `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `InstanceView.HasFlowCard`, the changed `NeedsYou`, `Core.AnswerFlow` and `Core.ResumeFlow`; uses Story 2's `Question` fields, `AnswerForm` and `State.AutoResumed`, and Story 3's `answer --key` and `resume --auto` with their refusal texts and exit codes
- **Verify:** `CGO_ENABLED=0 go test ./core/... ./internal/flowview/ ./ui/ ./session/`
- **Review:** deep
- **Form:** full (it builds a subprocess's environment from `os.Environ()`, as `loomFlowCosts` does)

A flow run parked on a question is the owner's card, and the daemon is where every client learns of it. A summary (`flowview.Summary`) carries its parked run's `OpenQuestion`; `flowSummaries` turns it into a `FlowCard` whose words and text flag come from `flowrun.AnswerForm`; `InstanceView.NeedsYou` counts a card, which brings the TUI's tab bar, overview tiers, jump and peer counts with it (`overviewTier`, `tabStatusOf`, the jump and `peerSectionFor` all call `NeedsYou`, and need no edit; a row being killed is the one status it ignores a card on), while the card accent reads `CardData`, a copy of the same rule, so `ui/card.go` gets a field. `Core.AnswerFlow` and `Core.ResumeFlow` run this binary's `loom flow run answer <run> --from owner --key=<key>` (the answer on stdin) and `loom flow run resume <run>` in the session's worktree, on a job with a timeout, and ask for a fresh flow look when they return. The command queues an engine job whose environment is a copy of its own, so the daemon's subprocess carries what the session's pane would: `LOOM_LAUNCH` (the owner of every job the run submits), `LOOM_FLOW_ROOT` (which the engine and every agent job need) and the account's env, on top of `os.Environ()`; a session that has none of them is refused before any command, and so is a run the session's summaries do not hold. When a look finds a run running with its engine job ended or gone, the daemon runs `loom flow run resume <run> --auto` once per engine job id, and only for a run whose state file was written within the last 24 hours (`Summary.RunWritten`, the state file's mtime, which a look reads): exit 0 shows nothing and asks for a fresh look, and any other exit, a run written longer ago (no command runs) or a session the daemon can never act for gives that engine job the `engine-lost` card, its text the command's first stderr line (or why nothing ran), the job's failure or cancel reason and the last line of its log, its path the job's log; a session it cannot act for yet (its launch not adopted since a restart) is left for the next look, unmarked and with no card; the card goes when a look shows the run with another engine job or no longer running. The command's refusal for a run already resumed (`State.AutoResumed`) is once per loss, not once per run: the engine clears it when a step ends. The new session accessor `Instance.FlowEnv` (the launch's flow root, read from the flow files on disk for a session restored since the launch) and its test seam, a shared runner (`loomFlow`) beside `loomFlowCosts`, and a trap in `docs/claude/adding-a-core-method.md` are part of it. The code builds a subprocess's environment from `os.Environ()` (`loomFlow`, which `loomFlowCosts` shares), a landmine marker: the developer of this story runs at `effort: xhigh`.

### Task 4.1: A summary carries its parked run's open question and when its state was written

**Files:**
- Modify: `internal/flowview/find.go:30-46`, `:136-140`
- Modify: `internal/flowview/README.md:15`
- Modify: `docs/specs/protocol.md` (regenerated)
- Test: `internal/flowview/find_test.go`

`FlowDetail` embeds `Summary` and has a `Question` of its own, so the summary's field is `OpenQuestion`: a field of the same name one level down would be hidden from the wire (`TestWire_EveryFieldSurvives` would fail on `Reply.Flow.Detail`). `RunWritten` is the shown run's state file's mtime (`runFile.mod`, which a look already reads): the daemon resumes a lost engine on its own only for a run written within 24 hours (Task 4.7), and `Updated` (the newest of every file of the flow, a plan edit included) cannot say that. The zero `Reply` in `docs/specs/protocol.md` prints every field of `Summary`, so the reference is regenerated in this task.

- [ ] **Step 1: Write the failing test**

Append to `internal/flowview/find_test.go`:

```go
// A parked run's open question rides its summary, whole: the daemon turns it
// into the owner's card, and a run that isn't parked has none.
func TestFind_AParkedRunsQuestionRidesItsSummary(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	question := &flowrun.Question{
		Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "Which port?",
		Ask: "Which port does the daemon bind?", Reading: "the spec names none", Recommend: "4300",
		Paths: []string{"internal/web/web.go"}, At: "abc123",
	}
	st := runState("r", flowrun.Parked, flowrun.Story{ID: "1"})
	st.Question = question
	writeRun(t, flowStateDir(t, repo), st)

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].OpenQuestion)
	assert.Equal(t, *question, *got[0].OpenQuestion)

	st.Status = flowrun.Running // a state that still holds a question, as a run that took its answer may for a moment
	writeRun(t, flowStateDir(t, repo), st)
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].OpenQuestion, "only a parked run's question is the owner's")
}

// A run's summary says when its state file was last written, as the daemon's
// automatic resume reads it: the state's mtime, not the newest of the flow's
// files, and none for a flow with no run.
func TestFind_ARunsSummaryCarriesWhenItsStateWasWritten(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, got[0].RunWritten.IsZero(), "a flow with no run has no state to date")

	writeRun(t, flowStateDir(t, repo), runState("r", flowrun.Running, flowrun.Story{ID: "1"}))
	written := time.Now().Add(-30 * time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(flowStateDir(t, repo), "runs", "r.json"), written, written))

	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, written.Equal(got[0].RunWritten), "the state file's mtime: %s", got[0].RunWritten)
	assert.True(t, got[0].Updated.After(got[0].RunWritten), "the plan was written later, and Updated is the newest of the flow's files")
}
```

Fails without: TestFind_AParkedRunsQuestionRidesItsSummary: the two lines that set `OpenQuestion` in `summaryOf` removed (`require.NotNil` fails), or moved out of the `flowrun.Parked` guard (the running state keeps its question, and the last assertion fails). TestFind_ARunsSummaryCarriesWhenItsStateWasWritten: `s.RunWritten = r.mod` removed from `summaryOf` (the second look's time is zero), set from `f.updated` instead of the run's `mod` (the last assertion fails, the two times being equal), or set when the flow has no run (the first assertion fails).

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./internal/flowview/ -run 'TestFind_AParkedRunsQuestionRidesItsSummary|TestFind_ARunsSummaryCarriesWhenItsStateWasWritten'`

Expected: the build fails with `got[0].OpenQuestion undefined (type Summary has no field or method OpenQuestion)` and `got[0].RunWritten undefined (type Summary has no field or method RunWritten)`, then `FAIL github.com/aidan-bailey/loom/internal/flowview [build failed]`.

- [ ] **Step 3: Implement**

In `internal/flowview/find.go`, `Summary`, replace:

```go
	Unreadable string    // why a file of the flow can't be read, "" when every one can
}
```

with:

```go
	Unreadable string    // why a file of the flow can't be read, "" when every one can
	// OpenQuestion is the shown run's question while it is parked, nil
	// otherwise: the daemon's owner card. (FlowDetail's own Question is the
	// same question, read for the board.)
	OpenQuestion *flowrun.Question
	// RunWritten is when the shown run's state file was last written (its
	// mtime), zero for no run: the daemon resumes a lost engine on its own
	// only for a run written recently (core/flow_cards.go).
	RunWritten time.Time
}
```

Each comment line starts a new alignment block, so the fields above keep their columns.

In `summaryOf`, replace:

```go
		s.Run, s.Engine, s.Phase, s.Total = r.st.ID, r.st.Engine, runPhase(r.st), len(r.st.Stories)
```

with:

```go
		s.Run, s.Engine, s.Phase, s.Total = r.st.ID, r.st.Engine, runPhase(r.st), len(r.st.Stories)
		s.RunWritten = r.mod
```

In `summaryOf`, replace:

```go
		if r.st.Status == flowrun.Parked && r.st.Question != nil {
			s.Asks = r.st.Question.Kind
		}
```

with:

```go
		if r.st.Status == flowrun.Parked && r.st.Question != nil {
			s.Asks = r.st.Question.Kind
			q := *r.st.Question
			s.OpenQuestion = &q
		}
```

In `internal/flowview/README.md`, replace:

```
| `find.go` | `Summary`, `Find`, `gather` (one look at a worktree),
```

with:

```
| `find.go` | `Summary` (a parked run's question rides it as `OpenQuestion`, its state file's mtime as `RunWritten`), `Find`, `gather` (one look at a worktree),
```

Then rewrite the wire reference, which prints the new field in the zero `Reply`:

Run: `CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update`

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./internal/flowview/ ./core/rpc/`

Expected: `ok  github.com/aidan-bailey/loom/internal/flowview` and `ok  github.com/aidan-bailey/loom/core/rpc`; `git diff --stat docs/specs/protocol.md` shows one line changed, the zero `Reply`'s, now holding `"Unreadable":"","OpenQuestion":null,"RunWritten":"0001-01-01T00:00:00Z","Stages":null`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(flowview): a summary carries its parked run's open question" -- internal/flowview/find.go internal/flowview/find_test.go internal/flowview/README.md docs/specs/protocol.md
```

### Task 4.2: `FlowCard`, `FlowSummary.Card`, and a card that `NeedsYou` counts

**Files:**
- Modify: `core/view.go:107-116`, `:183-189`
- Modify: `core/views.go:183-193`
- Test: `core/view_test.go`

`cloneViews` only `slices.Clone`s `Flows`, so every published copy would share each flow's `Card` and `OpenQuestion` (and their `Paths` and `Words`) with the model's summaries; core/CLAUDE.md's Clone rule asks for a deep copy of every slice and pointer a view holds.

- [ ] **Step 1: Write the failing tests**

In `core/view_test.go`, replace:

```go
import (
	"testing"

	"github.com/aidan-bailey/loom/session"
```

with:

```go
import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
```

Append to `core/view_test.go`:

```go
// TestCloneViews_CopiesAFlowsCardAndQuestion: a published view's flow card
// and open question must not share their slices, or themselves, with the
// model's copy.
func TestCloneViews_CopiesAFlowsCardAndQuestion(t *testing.T) {
	views := []InstanceView{{ID: 1, Flows: []FlowSummary{{
		Summary: flowview.Summary{Run: "r", OpenQuestion: &flowrun.Question{Key: "k", Paths: []string{"a.go"}}},
		Card:    &FlowCard{Run: "r", Key: "k", Paths: []string{"a.go"}, Words: []string{"stop"}},
	}}}}
	c := cloneViews(views)
	c[0].Flows[0].Card.Key = "changed"
	c[0].Flows[0].Card.Paths[0] = "b.go"
	c[0].Flows[0].Card.Words[0] = "retry"
	c[0].Flows[0].OpenQuestion.Key = "changed"
	c[0].Flows[0].OpenQuestion.Paths[0] = "b.go"

	got := views[0].Flows[0]
	assert.Equal(t, "k", got.Card.Key)
	assert.Equal(t, []string{"a.go"}, got.Card.Paths)
	assert.Equal(t, []string{"stop"}, got.Card.Words)
	assert.Equal(t, "k", got.OpenQuestion.Key)
	assert.Equal(t, []string{"a.go"}, got.OpenQuestion.Paths)

	none := cloneViews([]InstanceView{{Flows: []FlowSummary{{}}}})
	assert.Nil(t, none[0].Flows[0].Card, "no card stays none")
	assert.Nil(t, none[0].Flows[0].OpenQuestion, "no question stays none")
	assert.Nil(t, cloneViews([]InstanceView{{}})[0].Flows, "nil stays nil")
}

// TestInstanceView_NeedsYouCountsAFlowCard: a flow run parked on a question
// is the owner's to answer, whatever the session is doing, but a row being
// killed asks for nothing.
func TestInstanceView_NeedsYouCountsAFlowCard(t *testing.T) {
	card := &FlowCard{Run: "r", Key: "k", Kind: "needs-context"}
	for _, tc := range []struct {
		name string
		v    InstanceView
		card bool
		want bool
	}{
		{"a running session with a card", InstanceView{Status: session.Running, Flows: []FlowSummary{{Card: card}}}, true, true},
		{"a paused session with a card", InstanceView{Status: session.Paused, Flows: []FlowSummary{{Card: card}}}, true, true},
		{"a card on a later flow", InstanceView{Status: session.Running, Flows: []FlowSummary{{}, {Card: card}}}, true, true},
		{"a deleting session with a card", InstanceView{Status: session.Deleting, Flows: []FlowSummary{{Card: card}}}, true, false},
		{"flows with no card", InstanceView{Status: session.Running, Flows: []FlowSummary{{}}}, false, false},
		{"no flows", InstanceView{Status: session.Running}, false, false},
		{"a prompting session with no card", InstanceView{Status: session.Prompting}, false, true},
	} {
		assert.Equal(t, tc.card, tc.v.HasFlowCard(), tc.name)
		assert.Equal(t, tc.want, tc.v.NeedsYou(), tc.name)
	}
}
```

Fails without: TestCloneViews_CopiesAFlowsCardAndQuestion: `out[i].Flows = cloneFlows(out[i].Flows)` reverted to `slices.Clone` (the first edit through the clone reaches the model's card), the `Card` copy dropped from `cloneFlows` (the `Key` edit leaks), `d.Paths, d.Words = slices.Clone(…)` dropped (the `Paths` or `Words` edit leaks), or the `OpenQuestion` copy dropped (its `Key` or `Paths` edit leaks). TestInstanceView_NeedsYouCountsAFlowCard: the card term removed from `NeedsYou` (the first three cases fail), its `Deleting` guard dropped (the deleting case fails), or `HasFlowCard` looking only at the first flow (the later-flow case fails).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestCloneViews_CopiesAFlowsCardAndQuestion|TestInstanceView_NeedsYouCountsAFlowCard'`

Expected: the build fails with `undefined: FlowCard` and `tc.v.HasFlowCard undefined (type InstanceView has no field or method HasFlowCard)`, then `FAIL github.com/aidan-bailey/loom/core [build failed]`.

- [ ] **Step 3: Implement**

In `core/view.go`, replace:

```go
// FlowSummary is one of a session's flows (flowview.Summary) with what
// only the model knows: Lost when its run says it runs while its engine
// job has ended or left the queue, and Spent, the run's last priced total
// (valid when Priced).
type FlowSummary struct {
	flowview.Summary
	Lost   bool
	Spent  float64
	Priced bool
}
```

with:

```go
// FlowSummary is one of a session's flows (flowview.Summary) with what
// only the model knows: Lost when its run says it runs while its engine
// job has ended or left the queue, Spent, the run's last priced total
// (valid when Priced), and Card, the owner's card while the run waits for
// an answer (core/flow_cards.go), nil for none.
type FlowSummary struct {
	flowview.Summary
	Lost   bool
	Spent  float64
	Priced bool
	Card   *FlowCard
}

// FlowCard is a flow run's question for the owner (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a parked
// run's open question, or, as FlowCardEngineLost, a lost engine the daemon
// could not resume. Key names the question, so an answer lands only on the
// one its sender saw; Ask, Reading and Recommend are the manager's words
// when it handed the question over (Text is the question itself); Words and
// FreeText are the answer's form (flowrun.AnswerForm), and Paths and Words
// may be nil.
type FlowCard struct {
	Run       string
	Key       string
	Kind      string
	Story     string
	Text      string
	Ask       string
	Reading   string
	Recommend string
	Paths     []string
	Words     []string
	FreeText  bool
}

// FlowCardEngineLost is the Kind of the card for a run whose engine is lost
// and whose automatic resume failed or was refused: its Key is
// "engine:<engine job id>", its Paths the engine job's log, its only word
// "resume", and its Text how the engine ended.
const FlowCardEngineLost = "engine-lost"
```

In `core/view.go`, replace:

```go
// NeedsYou reports whether v waits on the person: a dialog Claude holds
// open (Prompting), or a stopped turn whose last message asks for them (the
// stop classifier's needs_you). The TUI's attention, the overview's jump,
// the tab bar, the PWA's group and its pushes all read it.
func (v InstanceView) NeedsYou() bool {
	return v.Status == session.Prompting || (v.Status == session.Ready && v.Verdict == attention.NeedsYou)
}
```

with:

```go
// NeedsYou reports whether v waits on the person: a dialog Claude holds
// open (Prompting), a stopped turn whose last message asks for them (the
// stop classifier's needs_you), or a flow run parked on a question for them
// (HasFlowCard), whatever the session is doing but being killed. The TUI's
// attention, the overview's jump, the tab bar, the PWA's group and its pushes
// all read it.
func (v InstanceView) NeedsYou() bool {
	return v.Status == session.Prompting || (v.Status == session.Ready && v.Verdict == attention.NeedsYou) ||
		(v.Status != session.Deleting && v.HasFlowCard())
}

// HasFlowCard reports whether any of v's flows has a card for the owner.
func (v InstanceView) HasFlowCard() bool {
	for _, f := range v.Flows {
		if f.Card != nil {
			return true
		}
	}
	return false
}
```

In `core/views.go`, replace:

```go
// cloneViews deep-copies views: the slice and each view's Subagents and
// Asks, the fields that refer to shared memory. Its other reference fields
```

with:

```go
// cloneViews deep-copies views: the slice and each view's Subagents, Asks
// and Flows, the fields that refer to shared memory. Its other reference fields
```

and replace:

```go
		out[i].Flows = slices.Clone(out[i].Flows)
	}
	return out
}
```

with:

```go
		out[i].Flows = cloneFlows(out[i].Flows)
	}
	return out
}

// cloneFlows deep-copies flows: the slice, and each flow's open question
// and card with their Paths and Words, which a clone's holder must not
// share with the model's summaries.
func cloneFlows(flows []FlowSummary) []FlowSummary {
	out := slices.Clone(flows)
	for i := range out {
		if q := out[i].OpenQuestion; q != nil {
			c := *q
			c.Paths = slices.Clone(q.Paths)
			out[i].OpenQuestion = &c
		}
		if c := out[i].Card; c != nil {
			d := *c
			d.Paths, d.Words = slices.Clone(c.Paths), slices.Clone(c.Words)
			out[i].Card = &d
		}
	}
	return out
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestCloneViews|TestInstanceView_NeedsYou|TestView_'`

Expected: `ok  github.com/aidan-bailey/loom/core`.

Run: `CGO_ENABLED=0 go test ./core/rpc/`

Expected: `ok  github.com/aidan-bailey/loom/core/rpc` (the wire test fills every field of `InstanceView`, the new ones included; `FlowSummary` is in no zero event the reference prints, so `docs/specs/protocol.md` is unchanged; if it reports a diff, run it with `-update` and commit the file).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(core): a flow card in the summary, counted by NeedsYou" -- core/view.go core/views.go core/view_test.go
```

### Task 4.3: A flow card carries the card's attention accent

**Files:**
- Modify: `ui/card.go:182`, `:206-208`, `:237`
- Test: `ui/card_test.go`

`CardData.NeedsAttention` is a copy of `NeedsYou` by status and verdict (it takes a `CardData`, not a view), so the accent never shows a flow card until `CardData` holds one. The other callers of `NeedsYou` call the method, which now counts a card (not on a `Deleting` row): `overviewTier` (tier 1, after its own `Deleting` check), `tabStatusOf`, both overview jumps (which skip `Deleting` rows) and `peerSectionFor` need no edit.

- [ ] **Step 1: Write the failing tests**

Append to `ui/card_test.go`:

```go
func TestCardData_AFlowCardNeedsAttention(t *testing.T) {
	asking := []core.FlowSummary{{Card: &core.FlowCard{Run: "r", Key: "k", Kind: "needs-context"}}}
	for _, tc := range []struct {
		name string
		v    core.InstanceView
		want bool
	}{
		{"a running session with a card", core.InstanceView{Status: session.Running, Flows: asking}, true},
		{"a paused session with a card", core.InstanceView{Status: session.Paused, Flows: asking}, true},
		{"a deleting session with a card", core.InstanceView{Status: session.Deleting, Flows: asking}, false},
		{"a running session with flows and no card", core.InstanceView{Status: session.Running, Flows: []core.FlowSummary{{}}}, false},
		{"a running session with no flows", core.InstanceView{Status: session.Running}, false},
	} {
		d := BuildCardData(tc.v, Pane{}, false, "", 0)
		assert.Equal(t, tc.want, d.NeedsAttention(), tc.name)
		assert.Equal(t, tc.v.HasFlowCard(), d.FlowAsks, tc.name)
	}
}

// The overview's tiers follow NeedsYou: a session whose run waits for the
// owner is attention, not "running".
func TestOverviewTier_AFlowCardIsAttention(t *testing.T) {
	asking := []core.FlowSummary{{Card: &core.FlowCard{Run: "r", Key: "k"}}}
	assert.Equal(t, 1, overviewTier(core.InstanceView{Status: session.Running, Flows: asking}))
	assert.Equal(t, 2, overviewTier(core.InstanceView{Status: session.Running}))
	assert.Equal(t, 5, overviewTier(core.InstanceView{Status: session.Deleting, Flows: asking}), "a mid-kill row is never attention")
}
```

Fails without: TestCardData_AFlowCardNeedsAttention: `d.FlowAsks` dropped from `NeedsAttention` (the first two cases fail), the `Deleting` term dropped from `NeedsAttention` (the third fails), or `FlowAsks: v.HasFlowCard()` dropped from `BuildCardData` (the `HasFlowCard` comparison fails). TestOverviewTier_AFlowCardIsAttention: the `v.HasFlowCard()` term dropped from `NeedsYou` (tier 2), or the `Deleting` case moved below the attention case (tier 1 for the deleting row); it passes once Task 4.2 is in and pins that this caller follows.

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./ui/ -run 'TestCardData_AFlowCardNeedsAttention|TestOverviewTier_AFlowCardIsAttention'`

Expected: the build fails with `d.FlowAsks undefined (type CardData has no field or method FlowAsks)`, then `FAIL github.com/aidan-bailey/loom/ui [build failed]`.

- [ ] **Step 3: Implement**

In `ui/card.go`, replace:

```go
	Verdict     string
	VerdictGist string
	// Subagents lists the session's live subagents and teammates, working
```

with:

```go
	Verdict     string
	VerdictGist string
	// FlowAsks is set when one of the session's flow runs waits for the
	// person's answer (core.InstanceView.HasFlowCard).
	FlowAsks bool
	// Subagents lists the session's live subagents and teammates, working
```

Replace:

```go
	return d.Status != session.Deleting && (d.Status == session.Prompting || d.asksYou() || d.BellPending)
```

with:

```go
	return d.Status != session.Deleting && (d.Status == session.Prompting || d.asksYou() || d.FlowAsks || d.BellPending)
```

Replace:

```go
		VerdictGist:         sanitizeCardText(v.VerdictGist),
		Account:             accountLabel(&v),
```

with:

```go
		VerdictGist:         sanitizeCardText(v.VerdictGist),
		FlowAsks:            v.HasFlowCard(),
		Account:             accountLabel(&v),
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./ui/ -run 'TestCardData|TestOverviewTier|TestStatusLabel|TestRenderCard'`

Expected: `ok  github.com/aidan-bailey/loom/ui`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(ui): a flow card carries the card's attention accent" -- ui/card.go ui/card_test.go
```

### Task 4.4: `flowSummaries` turns a parked run's question into its card

**Files:**
- Create: `core/flow_cards.go`
- Create: `core/flow_cards_test.go`
- Modify: `core/flows.go:212-228`

- [ ] **Step 1: Write the failing tests**

Create `core/flow_cards_test.go`:

```go
package core

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A parked run's question is the owner's card in its session's flows: its
// words and its paths, and the answer's form from flowrun.AnswerForm.
func TestFlowCards_AParkedRunsQuestionIsTheOwnersCard(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    flowrun.Question
		want FlowCard
	}{
		{"a decision the manager handed over",
			flowrun.Question{Key: "needs-context:r-s2-dev1", Kind: flowrun.KindNeedsContext, Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}},
			FlowCard{Run: "r", Key: "needs-context:r-s2-dev1", Kind: "needs-context", Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}, FreeText: true}},
		{"a gate failure",
			flowrun.Question{Key: "gate-failure:r-s1-gates1", Kind: flowrun.KindGateFailure, Text: "go test failed"},
			FlowCard{Run: "r", Key: "gate-failure:r-s1-gates1", Kind: "gate-failure", Text: "go test failed", Words: []string{"retry", "accept", "stop"}, FreeText: true}},
		{"a tree the owner must look at",
			flowrun.Question{Key: "tree-moved:r-s1", Kind: flowrun.KindTreeMoved, Text: "files changed", Paths: []string{"x.go", "y.go"}},
			FlowCard{Run: "r", Key: "tree-moved:r-s1", Kind: "tree-moved", Text: "files changed", Paths: []string{"x.go", "y.go"}, Words: []string{"continue", "stop"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlowFixture(t)
			q := tc.q
			f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q}}
			f.m.wantFlowLook(f.inst)
			f.pump(t)

			v := f.m.viewOf(f.inst)
			require.Len(t, v.Flows, 1)
			require.NotNil(t, v.Flows[0].Card)
			assert.Equal(t, tc.want, *v.Flows[0].Card)
			assert.True(t, v.NeedsYou(), "the card counts as needing the owner")

			if len(q.Paths) > 0 {
				q.Paths[0] = "changed"
				assert.Equal(t, tc.want.Paths, v.Flows[0].Card.Paths, "the card holds a copy of the question's paths")
			}
		})
	}
}

// A run that is not parked has no card, and its session no claim on the owner.
func TestFlowCards_ARunWithNoOpenQuestionHasNoCard(t *testing.T) {
	f := newFlowFixture(t)
	f.job(7, sched.KindRun, 0, sched.Running) // the engine runs
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	v := f.m.viewOf(f.inst)
	require.Len(t, v.Flows, 1)
	assert.Nil(t, v.Flows[0].Card)
	assert.False(t, v.NeedsYou())
}
```

Fails without: TestFlowCards_AParkedRunsQuestionIsTheOwnersCard: `AnswerForm`'s words or text flag replaced by constants (the gate failure's `Words` or the tree-moved case's `FreeText` differ), the manager's `Ask`, `Reading` or `Recommend` left out of `flowCardOf` (the first case fails), or `slices.Clone(q.Paths)` replaced by `q.Paths` (the last assertion sees `changed`). TestFlowCards_ARunWithNoOpenQuestionHasNoCard: `cardOf` building a card when `OpenQuestion` is nil (a nil dereference, or a card from an empty question).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./core/ -run TestFlowCards_`

Expected: the first test fails: `v.Flows[0].Card` is nil (`Error: Expected value not to be nil.`); the second passes already (no card is built yet).

- [ ] **Step 3: Implement**

Create `core/flow_cards.go`:

```go
package core

import (
	"slices"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
)

// The owner's cards (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a flow run
// parked on a question, or whose engine is lost past repair, is a FlowCard
// in its summary (FlowSummary.Card), which counts its session as needing the
// owner (InstanceView.NeedsYou). The model builds each card from the
// summaries of its last look, so every client sees it without a read.

// flowCardOf is the card for the open question q of run: the question's own
// words and paths, and the answer's form as flowrun.AnswerForm gives it.
func flowCardOf(run string, q flowrun.Question) *FlowCard {
	words, text := flowrun.AnswerForm(q.Kind)
	return &FlowCard{
		Run: run, Key: q.Key, Kind: q.Kind, Story: q.Story, Text: q.Text,
		Ask: q.Ask, Reading: q.Reading, Recommend: q.Recommend,
		Paths: slices.Clone(q.Paths), Words: words, FreeText: text,
	}
}

// cardOf is the card of s, nil for none.
func (fs *flowState) cardOf(s flowview.Summary) *FlowCard {
	if s.OpenQuestion != nil {
		return flowCardOf(s.Run, *s.OpenQuestion)
	}
	return nil
}
```

In `core/flows.go`, replace:

```go
// flowSummaries is id's flows for its view: a copy of the last look's,
// with what only the model knows (Lost, Spent).
```

with:

```go
// flowSummaries is id's flows for its view: a copy of the last look's,
// with what only the model knows (Lost, Spent, Card).
```

and replace:

```go
		f := FlowSummary{Summary: s, Lost: m.engineLost(s)}
```

with:

```go
		f := FlowSummary{Summary: s, Lost: m.engineLost(s), Card: fs.cardOf(s)}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestFlowCards_|TestFlows_|TestReadFlow'`

Expected: `ok  github.com/aidan-bailey/loom/core`.

- [ ] **Step 5: Commit**

```bash
git add -N core/flow_cards.go core/flow_cards_test.go
git commit -m "feat(core): turn a parked run's question into its card" -- core/flow_cards.go core/flow_cards_test.go core/flows.go
```

### Task 4.5: The launch's flow env, and one runner for the daemon's `loom flow` commands

**Files:**
- Modify: `session/claude_flow.go:60-65`
- Modify: `session/seams.go`
- Modify: `core/flows.go:57-58`, `:499-522`
- Test: `session/claude_flow_test.go`, `core/flows_test.go`

A command the daemon runs for a session has to carry the session's own `LOOM_FLOW_ROOT`: the engine job that `answer` and `resume` queue copies their environment, and the engine and every agent job end at `flowRootOfSession` without it. `Instance.flowEnv` is unexported, so `core` gets an accessor (session/CLAUDE.md's rule is that only `launchCommand` builds a launch's env; the accessor only reads what that built). That field is set only by a real launch and never serialized, so after a daemon restart (or a reattach) every running session would have lost its flow env until its agent relaunched: once the launch is adopted, the accessor reads the flow root from the flow files the launch wrote into its hooks folder instead. `loomFlowCosts` is the one place that runs this binary for the model, so its body becomes `loomFlow` with the timeout, a stdin and the binary as parameters, and the costs path keeps its behaviour.

- [ ] **Step 1: Write the failing tests**

Append to `session/claude_flow_test.go`:

```go
func TestInstance_FlowEnvNamesTheLaunchsFlowRoot(t *testing.T) {
	inst := hooksInstance(t, "claude")
	assert.Nil(t, inst.FlowEnv(), "no launch yet")
	withFlow(t, inst, "/opt/loom/bin/loom")
	inst.launchProgram(LaunchEnv{Program: "claude"}, true)

	root := filepath.Join(SubagentHooksDir(inst.ConfigDir, inst.Title), "flow")
	env := inst.FlowEnv()
	assert.Equal(t, []string{flow.EnvRoot + "=" + root}, env)
	assert.True(t, flow.IsRoot(root))

	env[0] = flow.EnvRoot + "=/elsewhere"
	assert.Equal(t, []string{flow.EnvRoot + "=" + root}, inst.FlowEnv(), "a caller's edit does not reach the instance")

	// A daemon restart leaves a restored instance with no flow env of its own
	// (the field is never serialized) until its first hook scan adopts the
	// launch; the flow files that launch wrote are still on disk, and name it.
	launch, hooked := inst.HookLaunch()
	require.True(t, hooked)
	restored := &Instance{Title: inst.Title, program: "claude", ConfigDir: inst.ConfigDir, Status: Running}
	assert.Nil(t, restored.FlowEnv(), "its launch is not adopted yet, so it names no flow root")
	require.True(t, restored.ApplyHookScan(HookScanResult{LaunchID: launch, Replayed: true}))
	assert.Equal(t, []string{flow.EnvRoot + "=" + root}, restored.FlowEnv(), "a restored instance reads the root from disk")

	SetFlowEnabled(inst.ConfigDir, false)
	inst.launchProgram(LaunchEnv{Program: "claude"}, true)
	assert.Nil(t, inst.FlowEnv(), "a launch with flow off has none")

	relaunched, hooked := inst.HookLaunch()
	require.True(t, hooked)
	restored = &Instance{Title: inst.Title, program: "claude", ConfigDir: inst.ConfigDir, Status: Running}
	require.True(t, restored.ApplyHookScan(HookScanResult{LaunchID: relaunched, Replayed: true}))
	assert.Nil(t, restored.FlowEnv(), "a restored instance whose launch wrote no flow files has none")
}
```

Fails without: TestInstance_FlowEnvNamesTheLaunchsFlowRoot: `FlowEnv` returning `i.flowEnvVars` itself (the edit reaches the instance), returning nil whatever the launch holds (the root assertion fails), the disk branch dropped (the restored instance's root assertion fails), its `flow.IsRoot` check dropped (the restored instance of the launch with flow off names a root that is not there), or its check that the launch is adopted dropped (the first `restored.FlowEnv()` names a root before any scan).

Append to `core/flows_test.go`:

```go
// loomScript makes loomFlow run an executable shell script with body in
// place of this binary.
func loomScript(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loom")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755))
	swap(t, &loomExecutable, func() (string, error) { return path, nil })
}

// loomFlow runs the binary in the directory it is given, with the daemon's
// environment and the added variables over it (an added one winning over the
// daemon's own), and the input on stdin.
func TestLoomFlow_RunsTheBinaryWhereAndAsItIsTold(t *testing.T) {
	loomScript(t, `printf 'dir=%s\n' "$(pwd -P)"
printf 'added=%s\n' "$LOOM_TEST_FLOW_ADDED"
printf 'kept=%s\n' "$LOOM_TEST_FLOW_KEPT"
printf 'args=%s\n' "$*"
printf 'stdin=%s\n' "$(cat)"
`)
	t.Setenv("LOOM_TEST_FLOW_ADDED", "the daemon's own")
	t.Setenv("LOOM_TEST_FLOW_KEPT", "inherited")
	dir := t.TempDir()
	want, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	out, err := loomFlow(dir, []string{"LOOM_TEST_FLOW_ADDED=the session's"}, time.Minute, "Blue.", "flow", "run", "answer")
	require.NoError(t, err)
	assert.Equal(t, "dir="+want+"\nadded=the session's\nkept=inherited\nargs=flow run answer\nstdin=Blue.\n", string(out))

	out, err = loomFlow(dir, nil, time.Minute, "", "flow", "costs")
	require.NoError(t, err)
	assert.Contains(t, string(out), "\nstdin=\n", "no stdin is none")
}

func TestLoomFlow_AFailureCarriesTheFirstStderrLine(t *testing.T) {
	loomScript(t, "echo 'loom flow run answer: refused' >&2\necho 'a second line' >&2\nexit 2\n")
	_, err := loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "loom flow run answer: refused")

	loomScript(t, "exit 3\n")
	_, err = loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "exit status 3", "a silent failure says how it ended")

	swap(t, &loomExecutable, func() (string, error) { return "", errors.New("no binary") })
	_, err = loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "no binary")
}

func TestLoomFlow_AStuckCommandIsStoppedAtItsTimeout(t *testing.T) {
	loomScript(t, "exec sleep 60\n")
	start := time.Now()
	_, err := loomFlow(t.TempDir(), nil, 200*time.Millisecond, "", "flow")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 30*time.Second, "the timeout stopped it, not the sleep's end")
}

// A grandchild that keeps the command's stdout open (a git hook, a helper the
// command spawned) outlives the timeout's kill of the command itself: the
// call still returns, within the wait delay, since the Reply it feeds must
// come.
func TestLoomFlow_AGrandchildHoldingThePipeDoesNotHoldTheCall(t *testing.T) {
	swap(t, &flowWaitDelay, 200*time.Millisecond)
	loomScript(t, "sleep 8 &\nexec sleep 8\n")
	start := time.Now()
	_, err := loomFlow(t.TempDir(), nil, 200*time.Millisecond, "", "flow")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 4*time.Second, "the call returned at the timeout and the wait delay, not when the grandchild ended")
}
```

Fails without: TestLoomFlow_RunsTheBinaryWhereAndAsItIsTold: `cmd.Dir = dir` removed (the script's directory is the test's), `append(os.Environ(), env...)` reversed to `append(env, os.Environ()...)` (the added variable loses to the daemon's own) or replaced by `env` alone (`kept` is empty), or the `cmd.Stdin` line removed (`stdin=` is empty). TestLoomFlow_AFailureCarriesTheFirstStderrLine: the cut after the first newline removed (the error holds both lines), or the fallback to `err.Error()` removed (the silent failure has an empty message). TestLoomFlow_AStuckCommandIsStoppedAtItsTimeout: the context's timeout dropped (the test takes the sleep's minute). TestLoomFlow_AGrandchildHoldingThePipeDoesNotHoldTheCall: `cmd.WaitDelay = flowWaitDelay` removed (the call waits for the background `sleep 8` to release the pipe, past the 4 seconds).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./session/ -run TestInstance_FlowEnvNamesTheLaunchsFlowRoot`

Expected: the build fails with `inst.FlowEnv undefined (type *Instance has no field or method FlowEnv)`, then `FAIL github.com/aidan-bailey/loom/session [build failed]`.

Run: `CGO_ENABLED=0 go test ./core/ -run TestLoomFlow_`

Expected: the build fails with `undefined: loomExecutable` and `undefined: loomFlow`, then `FAIL github.com/aidan-bailey/loom/core [build failed]`.

- [ ] **Step 3: Implement**

In `session/claude_flow.go`, replace:

```go
func (i *Instance) flowEnv() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return slices.Clone(i.flowEnvVars)
}
```

with:

```go
func (i *Instance) flowEnv() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return slices.Clone(i.flowEnvVars)
}

// FlowEnv is flowEnv for the daemon: the environment naming the current
// launch's flow root (LOOM_FLOW_ROOT), nil when the launch got no flow. A
// loom command the daemon runs for the session carries it, as one typed in
// the session's pane would, since the engine job such a command queues copies
// its environment and cannot find the flow files without it.
//
// Only a real launch (prepareHooks) sets flowEnvVars, and it is never
// serialized: a session restored after a daemon restart, or reattached to its
// live tmux session, has none. Once its launch is adopted (HookLaunch is true)
// the flow files that launch wrote are in its hooks folder, and name the root
// the same way: the folder is emptied at every real launch, so a root there
// is the current launch's. Before the adoption it is nil.
func (i *Instance) FlowEnv() []string {
	if env := i.flowEnv(); env != nil {
		return env
	}
	if _, hooked := i.HookLaunch(); !hooked || i.ConfigDir == "" {
		return nil
	}
	root := flowDirOf(SubagentHooksDir(i.ConfigDir, i.Title))
	if !flow.IsRoot(root) {
		return nil
	}
	return []string{flow.EnvRoot + "=" + root}
}
```

Append to `session/seams.go`:

```go

// SetFlowEnvForTest sets the environment FlowEnv returns, as a launch with
// flow would have it, so core's tests can run a flow command for a session
// without launching one.
func (i *Instance) SetFlowEnvForTest(env []string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.flowEnvVars = env
}
```

In `core/flows.go`, replace:

```go
// flowCostsTimeout bounds one run of the pricer.
const flowCostsTimeout = 60 * time.Second
```

with:

```go
// flowCostsTimeout bounds one run of the pricer.
const flowCostsTimeout = 60 * time.Second

// loomExecutable is the binary loomFlow runs: this one. A test swaps it.
var loomExecutable = os.Executable

// flowWaitDelay is how long loomFlow waits, once its command has ended or its
// timeout has killed it, for a process it left holding stdout or stderr open
// (a git hook, a helper) before it gives up on the output. A test swaps it.
var flowWaitDelay = 5 * time.Second
```

Replace the whole of `loomFlowCosts`:

```go
// loomFlowCosts runs this binary's `flow costs <args>` in dir with env
// added to the daemon's environment, and returns its stdout; an error
// carries its first stderr line.
func loomFlowCosts(dir string, env []string, args ...string) ([]byte, error) {
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), flowCostsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"flow", "costs"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if line == "" {
			line = err.Error()
		}
		return nil, errors.New(line)
	}
	return stdout.Bytes(), nil
}
```

with:

```go
// loomFlowCosts runs this binary's `flow costs <args>` in dir with env
// added to the daemon's environment, and returns its stdout; an error
// carries its first stderr line.
func loomFlowCosts(dir string, env []string, args ...string) ([]byte, error) {
	return loomFlow(dir, env, flowCostsTimeout, "", append([]string{"flow", "costs"}, args...)...)
}

// loomFlow runs this binary with args in dir for at most timeout, with env
// added to the daemon's environment (a later entry wins over the daemon's
// own) and stdin as its input (none when empty), and returns its stdout; an
// error carries its first stderr line.
func loomFlow(dir string, env []string, timeout time.Duration, stdin string, args ...string) ([]byte, error) {
	bin, err := loomExecutable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = flowWaitDelay
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if line == "" {
			line = err.Error()
		}
		return nil, errors.New(line)
	}
	return stdout.Bytes(), nil
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./session/ -run 'TestInstance_FlowEnv|TestLaunchProgram_.*Flow'`

Expected: `ok  github.com/aidan-bailey/loom/session`.

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestLoomFlow_|TestReadFlow|TestFlows_'`

Expected: `ok  github.com/aidan-bailey/loom/core`.

- [ ] **Step 5: Commit**

```bash
git commit -m "refactor(core,session): one runner for the daemon's loom flow commands, and the launch's flow env" -- session/claude_flow.go session/claude_flow_test.go session/seams.go core/flows.go core/flows_test.go
```

### Task 4.6: `AnswerFlow` and `ResumeFlow`

**Files:**
- Modify: `core/iface.go:106`
- Modify: `core/loop_core.go:119-121`
- Modify: `core/requests.go:166-184`, `:211`, `:260-265`, `:132-137`
- Modify: `core/model.go:556-562`
- Modify: `core/flow_cards.go`
- Modify: `core/rpc/methods_gen.go` and `docs/specs/protocol.md` (generated)
- Modify: `core/README.md:90`
- Modify: `docs/claude/adding-a-core-method.md` (a trap)
- Test: `core/flow_cards_test.go`, `core/requests_test.go`

Both are requests: they run a command on a job and reply when it ends (`Err` nil, or the command's first stderr line), after refusing, before any command, whatever the session cannot act for. The refusals are fail-closed: a session no look can read, no launch id (the engine would have no owner), no flow env or no flow root (the engine could not start), an account the registry lacks (no fallback account), or a `run` the session's summaries do not hold. The run name goes into argv, so it is checked against those summaries; the key goes as the one word `--key=<key>`, so a key that looks like a flag cannot become one.

- [ ] **Step 1: Write the failing tests**

In `core/flow_cards_test.go`, replace:

```go
import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

with:

```go
import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)
```

Append to `core/flow_cards_test.go`:

```go
// actCall is one run of a flow command, as runFlowAct saw it.
type actCall struct {
	dir   string
	env   []string
	stdin string
	args  []string
}

// actFixture is a flow fixture whose run is parked on a question, with
// runFlowAct swapped to record each call and answer with err, and the model's
// clock (flowNow) held at now. A hooked one has a launch id (L1) and a
// withRoot one the flow files a launch writes, as a launch's env names them.
type actFixture struct {
	*flowFixture
	now   time.Time
	root  string
	calls []actCall
	err   error
}

func newActFixture(t *testing.T, hooked, withRoot bool) *actFixture {
	t.Helper()
	f := &actFixture{flowFixture: newFlowFixture(t), now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
	swap(t, &flowNow, func() time.Time { return f.now })
	q := &flowrun.Question{Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "NEEDS_CONTEXT"}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: q}}
	if hooked {
		adoptLaunch(t, f.m, f.inst, "L1", time.Now())
	}
	if withRoot {
		f.root = filepath.Join(t.TempDir(), "flow")
		require.NoError(t, flow.Write(f.root))
		f.inst.SetFlowEnvForTest([]string{flow.EnvRoot + "=" + f.root})
	}
	swap(t, &runFlowAct, func(dir string, env []string, stdin string, args ...string) error {
		f.calls = append(f.calls, actCall{dir: dir, env: env, stdin: stdin, args: args})
		return f.err
	})
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	return f
}

// runSummary is the summary of run r with the given status on engine job
// engine, its state file last written ago before f's clock.
func (f *actFixture) runSummary(status string, engine int64, ago time.Duration) flowview.Summary {
	return flowview.Summary{Plan: "docs/p.md", Stage: flowview.StageRun, Status: status, Run: "r", Engine: engine, Total: 2, RunWritten: f.now.Add(-ago)}
}

// lostRun is a running run, written an hour ago, whose engine, job 7, is the
// one a test gives the queue (or leaves out of it).
func (f *actFixture) lostRun() []flowview.Summary {
	return []flowview.Summary{f.runSummary(flowrun.Running, 7, time.Hour)}
}

// useAccount gives f's session a registered account and returns the
// CLAUDE_CONFIG_DIR entry a command run for it must carry, which the daemon's
// own environment does not hold.
func (f *actFixture) useAccount(t *testing.T) string {
	t.Helper()
	withAccounts(t, f.m, "work")
	f.inst.SetAccount("work")
	env, err := f.m.accountEnv("work")
	require.NoError(t, err)
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	require.NotEmpty(t, dir, "the account's env names its config dir")
	require.NotEqual(t, os.Getenv("CLAUDE_CONFIG_DIR"), dir, "the entry tells the account's apart from the daemon's own")
	return "CLAUDE_CONFIG_DIR=" + dir
}

// AnswerFlow runs `loom flow run answer` where the session's worktree is and
// as the session would: its launch owns the jobs the engine submits, its
// flow files are the engine's, and the answer goes on stdin. The Reply comes
// when the command ends, and a fresh look follows.
func TestAnswerFlow_RunsItsCommandWhereAndAsTheSessionWould(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	before := f.looks

	f.m.AnswerFlow(f.id, "r", "needs-context:r-s1-dev1", "Port 4300.", 5)
	assert.Empty(t, f.calls, "the command runs on a job, not on the loop")
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "answer", "r", "--from", "owner", "--key=needs-context:r-s1-dev1"}, c.args)
	assert.Equal(t, "Port 4300.", c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1", "the jobs the engine submits belong to the session")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root, "the engine finds the launch's flow files")
	assert.Contains(t, c.env, account, "the engine and its agents bill the session's account, not the daemon's default")
	assert.NoError(t, replyFor(t, events, 5).Err)
	assert.Equal(t, before+1, f.looks, "a fresh look follows")
}

// A session the daemon restarted under has no flow env of its own: the engine
// it answers for is found through the flow files its launch wrote, which its
// first hook scan (adoptLaunch) names. Built through the production path, not
// SetFlowEnvForTest, which no restore ever calls.
func TestAnswerFlow_ARestoredSessionAnswersThroughItsFlowFilesOnDisk(t *testing.T) {
	f := newActFixture(t, true, false)
	root := filepath.Join(session.SubagentHooksDir(f.inst.ConfigDir, f.inst.Title), "flow")
	require.NoError(t, flow.Write(root))

	f.m.AnswerFlow(f.id, "r", "needs-context:r-s1-dev1", "Port 4300.", 8)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Contains(t, f.calls[0].env, "LOOM_FLOW_ROOT="+root)
	assert.Contains(t, f.calls[0].env, "LOOM_LAUNCH=L1")
	assert.NoError(t, replyFor(t, events, 8).Err)
}

// A command that fails answers with its first stderr line, which is no
// refusal of the model's: the command ran. A look follows all the same, since
// a command that failed late may have changed the run.
func TestAnswerFlow_ACommandThatFailsRepliesWithItsFirstStderrLine(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run answer: r's open question is needs-context:r-s1-dev1, not other; nothing was answered")
	before := f.looks

	f.m.AnswerFlow(f.id, "r", "other", "x", 6)
	events := f.pump(t)

	r := replyFor(t, events, 6)
	assert.EqualError(t, r.Err, f.err.Error())
	assert.NotErrorIs(t, r.Err, ErrRefused)
	assert.Len(t, f.calls, 1)
	assert.Equal(t, before+1, f.looks)
}

// The key reaches the command as one word, so a key that looks like a flag is
// a value, never an option.
func TestAnswerFlow_TheKeyGoesAsOneWord(t *testing.T) {
	f := newActFixture(t, true, true)

	f.m.AnswerFlow(f.id, "r", "--from", "x", 7)
	f.pump(t)

	require.Len(t, f.calls, 1)
	require.Len(t, f.calls[0].args, 6)
	assert.Equal(t, "--key=--from", f.calls[0].args[5])
}

// Whatever the session cannot act for is refused before any command runs: the
// reply is a refusal naming the operation, the session and why, and nothing ran.
func TestFlowCommands_RefuseBeforeAnyCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T) (*actFixture, string)
	}{
		{"a run the session's flows do not hold", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "other", "k", "a", 1)
			return f, `answer a flow of owner: "other" is not a run of the session's flows`
		}},
		{"an empty run", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "", "k", "a", 1)
			return f, `answer a flow of owner: "" is not a run of the session's flows`
		}},
		{"a run named like a flag", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "--help", "k", "a", 1)
			return f, `answer a flow of owner: "--help" is not a run of the session's flows`
		}},
		{"a session with no launch id", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, false, true)
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session has no launch id, so the run's jobs would have no owner"
		}},
		{"a launch with no flow files", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, false)
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session's launch has no flow files"
		}},
		{"flow files that are gone", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			require.NoError(t, os.Remove(filepath.Join(f.root, flow.RosterFile)))
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session's flow files are gone (" + f.root + " is no flow root); relaunching its agent writes them again"
		}},
		{"an account the registry lacks", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.inst.SetAccount("gone")
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, `answer a flow of owner: the session's account: account "gone" isn't registered`
		}},
		{"a resume of a run whose engine is not lost", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.ResumeFlow(f.id, "r", 1)
			return f, `resume a flow of owner: the engine of "r" is not lost (its run isn't running, or its engine job hasn't ended)`
		}},
		{"a resume with no launch id", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, false, true)
			f.sums = f.lostRun() // job 7 is not in the queue: lost, and the session's launch is not adopted yet
			f.m.wantFlowLook(f.inst)
			f.pump(t)
			f.m.ResumeFlow(f.id, "r", 1)
			return f, "resume a flow of owner: the session has no launch id, so the run's jobs would have no owner"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, want := tc.run(t)
			events := f.pump(t)

			r := replyFor(t, events, 1)
			assert.EqualError(t, r.Err, want)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Empty(t, f.calls, "a refusal runs nothing")
		})
	}
}

// ResumeFlow resumes the engine the owner's card names: the plain command,
// which `--auto` (the daemon's own, once) is not.
func TestResumeFlow_RunsTheCommandForALostEngine(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	f.m.ResumeFlow(f.id, "r", 2)
	assert.ErrorIs(t, replyFor(t, f.pump(t), 2).Err, ErrRefused, "the run is parked: its engine is not lost")

	f.job(7, sched.KindRun, 0, sched.Failed)
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t) // the lost engine is the daemon's to try first
	f.calls = nil

	f.m.ResumeFlow(f.id, "r", 3)
	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)} // what the command queued
	f.job(9, sched.KindRun, 0, sched.Running)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "resume", "r"}, c.args)
	assert.Empty(t, c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
	assert.Contains(t, c.env, account)
	assert.NoError(t, replyFor(t, events, 3).Err)
}
```

In `core/requests_test.go`, in `TestRequests_RefuseWhatTheTUIRefuses`, replace:

```go
		{"read a flow document of a terminal", func(f fixture) { f.m.ReadFlowDoc(f.id["term"], "p.md", "spec", 1) }, "read a flow document of term: not allowed on a workspace terminal"},
```

with:

```go
		{"read a flow document of a terminal", func(f fixture) { f.m.ReadFlowDoc(f.id["term"], "p.md", "spec", 1) }, "read a flow document of term: not allowed on a workspace terminal"},
		{"answer a flow of a terminal", func(f fixture) { f.m.AnswerFlow(f.id["term"], "r", "k", "a", 1) }, "answer a flow of term: not allowed on a workspace terminal"},
		{"resume a flow of a terminal", func(f fixture) { f.m.ResumeFlow(f.id["term"], "r", 1) }, "resume a flow of term: not allowed on a workspace terminal"},
		{"answer a flow of an unstarted session", func(f fixture) { f.m.AnswerFlow(f.id["new"], "r", "k", "a", 1) }, "answer a flow of new: the session has no worktree to read its flows from"},
		{"resume a flow of an unstarted session", func(f fixture) { f.m.ResumeFlow(f.id["new"], "r", 1) }, "resume a flow of new: the session has no worktree to read its flows from"},
```

Fails without: TestAnswerFlow_RunsItsCommandWhereAndAsTheSessionWould: `LOOM_LAUNCH` or the flow env left out of `flowCommandEnv` (the first two `Contains`), `acct...` dropped from its final `append` (the account's `CLAUDE_CONFIG_DIR` entry is missing, and the daemon's own would bill), `cmd` run on the loop (the first `Empty` fails), `fx.AnswerFlow` replying before the job ends (the Reply would carry no command), `deliverFlowAct` not asking a look (`before+1`). TestAnswerFlow_ARestoredSessionAnswersThroughItsFlowFilesOnDisk: the disk branch of `Instance.FlowEnv` (Task 4.5) removed (the answer is refused with "the session's launch has no flow files" and no command runs). TestAnswerFlow_ACommandThatFailsRepliesWithItsFirstStderrLine: the job's error wrapped as a refusal (`NotErrorIs`), or the look skipped on an error. TestAnswerFlow_TheKeyGoesAsOneWord: the key passed as `"--key", key` (seven words). TestFlowCommands_RefuseBeforeAnyCommand: each refusal of `flowCommand` or `flowCommandEnv` removed (that case's command runs and `f.calls` is not empty), `flowRunOf` matching a prefix or an empty run, or `lost && !m.engineLost(s)` dropped (the resume of a parked run runs). TestResumeFlow_RunsTheCommandForALostEngine: `--auto` added to the owner's resume (`args`), or the account's env left out (the last `Contains`). The requests table: the `isWorkspaceTerminal` case left out of the new `precondition` case (the terminal rows run a command), or the `flowLookable` refusal dropped (the unstarted rows).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestAnswerFlow_|TestFlowCommands_|TestResumeFlow_|TestRequests_RefuseWhatTheTUIRefuses'`

Expected: the build fails with `f.m.AnswerFlow undefined (type *Model has no field or method AnswerFlow)`, `f.m.ResumeFlow undefined`, `undefined: runFlowAct`, then `FAIL github.com/aidan-bailey/loom/core [build failed]`.

- [ ] **Step 3: Implement**

In `core/iface.go`, replace:

```go
	ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID)
```

with:

```go
	ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID)
	// A parked flow run's question answered as its owner, and a lost engine
	// queued again: each runs this binary's `loom flow run` in the session's
	// worktree (spec 2026-11-25-flow-pipeline §7), and the Reply comes when
	// the command ends, its Err the command's first stderr line.
	AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID)
	ResumeFlow(id InstanceID, run string, req ReqID)
```

In `core/loop_core.go`, replace:

```go
func (l *Loop) ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID) {
	l.do(func(m *Model) { m.ReadFlowDoc(id, plan, doc, req) })
}
```

with:

```go
func (l *Loop) ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID) {
	l.do(func(m *Model) { m.ReadFlowDoc(id, plan, doc, req) })
}
func (l *Loop) AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID) {
	l.do(func(m *Model) { m.AnswerFlow(id, run, key, answer, req) })
}
func (l *Loop) ResumeFlow(id InstanceID, run string, req ReqID) {
	l.do(func(m *Model) { m.ResumeFlow(id, run, req) })
}
```

In `core/requests.go`, replace:

```go
	opAnswer      requestOp = "answer"
)
```

with:

```go
	opAnswer      requestOp = "answer"
	opAnswerFlow  requestOp = "answer a flow of"
	opResumeFlow  requestOp = "resume a flow of"
)
```

Replace (in `precondition`'s doc comment):

```go
//   - read the conversation and read the diff: no key reads them, so their
```

with:

```go
//   - answer a flow and resume a flow: refused for a workspace terminal, as
//     the flow reads are; the request itself refuses what a flow command
//     needs and the session lacks (flowCommand).
//   - read the conversation and read the diff: no key reads them, so their
```

Replace:

```go
	case opReadMockup, opReadJobLog, opReadFlow, opReadFlowDoc:
		// A companion, a job and a flow's files can outlive any status of
		// its session.
```

with:

```go
	case opReadMockup, opReadJobLog, opReadFlow, opReadFlowDoc, opAnswerFlow, opResumeFlow:
		// A companion, a job and a flow's files can outlive any status of
		// its session.
```

In `outcome`, replace:

```go
	case flowDocResult:
		return r.err, nil
```

with:

```go
	case flowDocResult:
		return r.err, nil
	case flowActResult:
		return r.err, nil
```

In `core/model.go`, in `Deliver`, replace:

```go
	case flowReadResult:
		m.deliverFlowRead(msg)
```

with:

```go
	case flowReadResult:
		m.deliverFlowRead(msg)
	case flowActResult:
		m.deliverFlowAct(msg)
```

In `core/flow_cards.go`, replace:

```go
import (
	"slices"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
)
```

with:

```go
import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)
```

and append to `core/flow_cards.go`:

```go

// flowActTimeout bounds one run of a flow command for a session (answer,
// resume): it takes the run's lock, may read the plan again and queues the
// engine.
const flowActTimeout = 2 * time.Minute

// runFlowAct runs this binary's `loom flow <args>` in dir, with env added to
// the daemon's environment and stdin as the command's input, and returns an
// error carrying the command's first stderr line when it fails. A test swaps
// it.
var runFlowAct = loomFlowAct

func loomFlowAct(dir string, env []string, stdin string, args ...string) error {
	_, err := loomFlow(dir, env, flowActTimeout, stdin, append([]string{"flow"}, args...)...)
	return err
}

// errLaunchNotAdopted is why a session whose launch no hook scan has adopted
// yet can't be acted for: it has no launch id, so the run's jobs would have no
// owner.
var errLaunchNotAdopted = errors.New("the session has no launch id, so the run's jobs would have no owner")

// flowCommandEnv is the environment added to the daemon's for a flow command
// run for inst, as a command typed in inst's pane would have it: its launch
// (LOOM_LAUNCH, which makes the session the owner of every job the run
// submits: its looks, its cancel when the session is killed), its flow root
// (LOOM_FLOW_ROOT, which the engine and its agent jobs need) and its
// account's env. The command copies its environment into the engine job it
// queues, so each of the three is the run's for good. A session that has
// none of them, or whose account the registry lacks (no fallback account),
// gets an error saying which. A few stats on the loop: the flow root's.
//
// errLaunchNotAdopted is the one error that is not final: a session restored
// after a daemon restart has no launch id until its first hook scan adopts
// it, so it can't be acted for yet, and the next look can. Every other error
// is for good (the launch has no hooks or no flow files, the account is not
// registered).
func (m *Model) flowCommandEnv(inst *session.Instance) ([]string, error) {
	launch, hooked := inst.HookLaunch()
	switch {
	case launch == "":
		return nil, errLaunchNotAdopted
	case !hooked:
		return nil, errors.New("the session's launch has no hooks, so the run's jobs would have no owner")
	}
	flowEnv := inst.FlowEnv()
	root := envValue(flowEnv, flow.EnvRoot)
	switch {
	case root == "":
		return nil, errors.New("the session's launch has no flow files")
	case !flow.IsRoot(root):
		return nil, fmt.Errorf("the session's flow files are gone (%s is no flow root); relaunching its agent writes them again", root)
	}
	acct, err := m.accountEnv(inst.Account())
	if err != nil {
		return nil, fmt.Errorf("the session's account: %w", err)
	}
	env := append(slices.Clone(flowEnv), claudemod.EnvLaunch+"="+launch)
	return append(env, acct...), nil
}

// flowCmd is a flow command's place and environment, taken on the model's
// goroutine for a job: the session it runs for, its worktree, and what is
// added to the daemon's environment.
type flowCmd struct {
	inst *session.Instance
	dir  string
	env  []string
}

// flowRunOf is the summary of session id's flow whose run is run, from the
// last look; an empty run is none.
func (m *Model) flowRunOf(id InstanceID, run string) (flowview.Summary, bool) {
	if fs := m.flows[id]; fs != nil && run != "" {
		for _, s := range fs.sums {
			if s.Run == run {
				return s, true
			}
		}
	}
	return flowview.Summary{}, false
}

// flowCommand admits op for session id and checks what its command needs, on
// the model's goroutine: the session is one a look can read, run is a run of
// its flows (a lost one when lost: the run goes into the command's argv, so
// a name the session does not hold is never passed on), and its launch, flow
// files and account are there to take the command's environment from. A
// refusal answers req, naming op, the session and why, and runs nothing.
func (m *Model) flowCommand(op requestOp, id InstanceID, run string, lost bool, req ReqID) (flowCmd, bool) {
	inst, _, ok := m.admit(op, id, req)
	if !ok {
		return flowCmd{}, false
	}
	refuse := func(why string) (flowCmd, bool) {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", op, inst.Title, why))
		return flowCmd{}, false
	}
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		return refuse("the session has no worktree to read its flows from")
	}
	s, found := m.flowRunOf(id, run)
	switch {
	case !found:
		return refuse(fmt.Sprintf("%q is not a run of the session's flows", run))
	case lost && !m.engineLost(s):
		return refuse(fmt.Sprintf("the engine of %q is not lost (its run isn't running, or its engine job hasn't ended)", run))
	}
	env, err := m.flowCommandEnv(inst)
	if err != nil {
		return refuse(err.Error())
	}
	return flowCmd{inst: inst, dir: dir, env: env}, true
}

// flowActResult is AnswerFlow's and ResumeFlow's job result: the session the
// command ran for, and how it ended.
type flowActResult struct {
	inst *session.Instance
	err  error
}

// flowActJob runs a flow command for c, the answer or nothing on stdin.
func flowActJob(c flowCmd, stdin string, args []string) any {
	return flowActResult{inst: c.inst, err: runFlowAct(c.dir, c.env, stdin, args...)}
}

// AnswerFlow answers the open question key of run, a flow run of session
// id's worktree, as its owner: it runs `loom flow run answer <run> --from
// owner --key=<key>` there with the answer on stdin, so the command (which
// holds the run's lock) takes the head and queues the engine, and refuses an
// answer to any question but the one its sender saw. The Reply comes when the
// command ends: Err is nil, or the command's first stderr line; a session
// that cannot act for the run is refused (ErrRefused) before any command.
func (m *Model) AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID) {
	c, ok := m.flowCommand(opAnswerFlow, id, run, false, req)
	if !ok {
		return
	}
	args := []string{"run", "answer", run, "--from", flowrun.FromOwner, "--key=" + key}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, answer, args) }))
}

// ResumeFlow queues the engine of run, a flow run of session id's worktree
// whose engine is lost, again: it runs `loom flow run resume <run>` there,
// the owner's way after the daemon's own resume did not (`--auto`). The Reply
// comes when the command ends, as AnswerFlow's does.
func (m *Model) ResumeFlow(id InstanceID, run string, req ReqID) {
	c, ok := m.flowCommand(opResumeFlow, id, run, true, req)
	if !ok {
		return
	}
	args := []string{"run", "resume", run}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, "", args) }))
}

// deliverFlowAct asks for a fresh look at the session's flows once a command
// ended, whatever came of it: a command that failed late may have changed the
// run. The Reply is deliverTracked's.
func (m *Model) deliverFlowAct(r flowActResult) {
	if m.holding(r.inst) == nil {
		return
	}
	m.wantFlowLook(r.inst)
}
```

Regenerate the wire and its reference:

Run: `go generate ./core/rpc`

Run: `CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update`

The generator adds `AnswerFlowParams`, `AnswerFlowResult`, `ResumeFlowParams` and `ResumeFlowResult`, their entries in the method table, dispatch and `*Client`; the reference gains two entries after `### ReadFlowDoc (request)`: `### AnswerFlow (request)` with `Params: {"id":0,"run":"","key":"","answer":"","req":0}` and `### ResumeFlow (request)` with `Params: {"id":0,"run":"","req":0}`, both `Result: {}`. No `rpc.Protocol` bump: adding a method is compatible (an older server answers `unsupported`).

In `core/README.md`, replace:

```
otherwise when the request's job lands (`track`, `deliverTracked`).
```

with:

```
otherwise when the request's job lands (`track`, `deliverTracked`). `AnswerFlow` (a parked flow run's question, answered as its owner) and `ResumeFlow` (a lost engine, queued again) are requests too: each runs this binary's `loom flow run answer` or `resume` in the session's worktree on a job, under the session's launch, flow and account environment, and replies when the command ends, `Err` holding its first stderr line when it failed; before any command they refuse (`ErrRefused`) a workspace terminal, a session with no worktree to read, no launch id, no flow files or no registered account, and a run its flows do not hold (`core/flow_cards.go`).
```

In `docs/claude/adding-a-core-method.md`, in `## Traps`, replace:

```
- **Removing a method** leaves its forwarder,
```

with:

```
- **A method that runs a `loom` subcommand for a session (`AnswerFlow`, `ResumeFlow`) adds the session's own environment to `os.Environ()`: its `LOOM_LAUNCH` (`Instance.HookLaunch`), its flow env (`Instance.FlowEnv`, `LOOM_FLOW_ROOT`) and its account's (`Model.accountEnv`), and refuses when one is missing (`flowCommandEnv` in `core/flow_cards.go`).** The command copies its environment into the engine job it queues: a job with no `LOOM_LAUNCH` has no owner (no looks, not cancelled with its session), one with no `LOOM_FLOW_ROOT` ends at its first agent, and the daemon's own `CLAUDE_CONFIG_DIR` would run agents on another account. *Silent* in any test that swaps the runner (`runFlowAct`): pin the environment it is given, as `TestAnswerFlow_RunsItsCommandWhereAndAsTheSessionWould` does.
- **Removing a method** leaves its forwarder,
```

(The anchor is the start of the bullet; the rest of that line stays as it is.)

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestAnswerFlow_|TestFlowCommands_|TestResumeFlow_|TestRequests_|TestLoop'`

Expected: `ok  github.com/aidan-bailey/loom/core`.

Run: `CGO_ENABLED=0 go test ./core/rpc/`

Expected: `ok  github.com/aidan-bailey/loom/core/rpc` (`TestGenerated_IsFresh`, `TestMethods_CoverCore` and `TestProtocolReference` hold the regenerated files).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(core,rpc): AnswerFlow and ResumeFlow run the flow commands for a session" -- core/iface.go core/loop_core.go core/requests.go core/requests_test.go core/model.go core/flow_cards.go core/flow_cards_test.go core/rpc/methods_gen.go docs/specs/protocol.md core/README.md docs/claude/adding-a-core-method.md
```

### Task 4.7: A lost engine is resumed once by the daemon, and shows the `engine-lost` card when that does not queue it

**Files:**
- Modify: `core/flows.go:61-69`, `:153-166`
- Modify: `core/flow_cards.go`
- Modify: `core/model.go:556-562`
- Modify: `core/README.md:31`
- Modify: `docs/ARCHITECTURE.md:30`, `:104`
- Test: `core/flow_cards_test.go`

The daemon runs `loom flow run resume <run> --auto` when a look finds a run running with its engine job ended or gone, once per engine job id (`flowState.resumed`, set when the command is started or its card is given, whatever comes of it), and only for a run whose state file was written within `flowAutoResumeWithin` (24 hours) of the model's clock: the look reads that time from the state file's mtime (`Summary.RunWritten`, Task 4.1), and the queue keeps only the last finished jobs, so an old abandoned run's engine is gone from it and would otherwise be resumed, with paid agents, on the first look after every restart. An older run (or one whose time is unknown) gets the card at once with no command run. The command judges under the run's lock (Story 3): exit 0 means it queued the engine, or the engine is not lost (the look raced the engine's own park), so nothing is shown and a fresh look is asked for; any other exit, and a session the daemon can never act for (no hooks, no flow files, no registered account), gives that engine job its card in `flowState.lost`, with the command's first stderr line (or why nothing ran), how the engine job ended and the last line of its log. A session it cannot act for *yet* (`errLaunchNotAdopted`: a restart left its launch unadopted until its first hook scan) is left alone: no command, no card, and nothing marked, so the next look tries again. The command's own refusal ("the daemon already resumed r once") means once for this loss: the engine clears `State.AutoResumed` on its first save after a step ends (Story 2), so a later loss of the same run is tried again. A look that shows the run with another engine job, or no longer running, drops the card (`forgetEngines`).

- [ ] **Step 1: Write the failing tests**

Append to `core/flow_cards_test.go`:

```go
// lostEngine makes f's run a running one whose engine, job 7, ended as state
// with the reasons given and a log of its own, and returns that log's path.
func (f *actFixture) lostEngine(t *testing.T, state sched.State, failure, cancel string) string {
	t.Helper()
	f.job(7, sched.KindRun, 0, state)
	rec := &f.m.queue.store.Jobs[f.m.queue.index(7)]
	rec.Failure, rec.CancelReason = failure, cancel
	dir := f.m.queue.jobDir(7)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, sched.LogFile)
	require.NoError(t, os.WriteFile(path, []byte("starting\nloom flow run: the engine stopped: boom\n\n"), 0o600))
	f.sums = f.lostRun()
	return path
}

// A look that finds a running run whose engine job is gone runs the
// daemon's own resume, once: exit 0 shows nothing and asks for a fresh look.
func TestFlowAuto_ALostEngineIsResumedOnceByTheDaemon(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	f.sums = f.lostRun() // job 7 is not in the queue
	before := f.looks

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, c.args)
	assert.Empty(t, c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
	assert.Contains(t, c.env, account, "the engine the command queues bills the session's account")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card, "exit 0 shows nothing")
	assert.Equal(t, before+2, f.looks, "this look, and the fresh one the command's exit asks for")

	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.Len(t, f.calls, 1, "once per engine job: the second look finds the same lost engine and runs nothing")
}

// The daemon's try is once per engine job id: the engine the first resume
// queued, lost in its turn, gets its own try.
func TestFlowAuto_EachEngineJobGetsItsOwnTry(t *testing.T) {
	f := newActFixture(t, true, true)
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.Len(t, f.calls, 1)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 2)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, f.calls[1].args)
}

func TestFlowAuto_AnEngineThatRunsIsLeftAlone(t *testing.T) {
	f := newActFixture(t, true, true)
	f.job(7, sched.KindRun, 0, sched.Running)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls)
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
}

// A resume that fails, or is refused, gives the engine job the engine-lost
// card: the command's first stderr line, how the engine ended with its
// reason, and its log's last line, the log as the card's path.
func TestFlowAuto_AResumeThatFailsGivesTheEngineLostCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   sched.State
		failure string
		cancel  string
		ended   string
	}{
		{"an engine whose shim vanished", sched.Lost, "the shim vanished without writing its result", "", "ended as lost (the shim vanished without writing its result)"},
		{"an engine cancelled with its session", sched.Cancelled, "", "because the session was paused", "ended as cancelled (because the session was paused)"},
		{"an engine that ended with no reason", sched.Done, "", "", "ended as done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActFixture(t, true, true)
			f.err = errors.New("loom flow run resume: the daemon already resumed r once")
			logPath := f.lostEngine(t, tc.state, tc.failure, tc.cancel)

			f.m.wantFlowLook(f.inst)
			f.pump(t)

			require.Len(t, f.calls, 1)
			v := f.m.viewOf(f.inst)
			require.NotNil(t, v.Flows[0].Card)
			want := FlowCard{Run: "r", Key: "engine:7", Kind: FlowCardEngineLost, Paths: []string{logPath}, Words: []string{"resume"}}
			want.Text = "loom flow run resume: the daemon already resumed r once; the engine (job 7) " + tc.ended + "; its log ends: loom flow run: the engine stopped: boom"
			assert.Equal(t, want, *v.Flows[0].Card)
			assert.True(t, v.NeedsYou(), "a lost engine the daemon could not resume is the owner's")
		})
	}
}

// An engine the queue no longer holds has no reason and no log to name.
func TestFlowAuto_AnEngineGoneFromTheQueueHasNoLogToName(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the engine of r is job 7, which hasn't ended")
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, "loom flow run resume: the engine of r is job 7, which hasn't ended; the engine (job 7) is no longer in the queue", card.Text)
	assert.Nil(t, card.Paths)
}

// A session the daemon can never act for (here: its launch wrote no flow
// files) runs no command, and its lost engine is the owner's all the same,
// with the reason.
func TestFlowAuto_ASessionTheDaemonCanNeverActForGetsTheCardToo(t *testing.T) {
	f := newActFixture(t, true, false)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls, "nothing ran")
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, "the daemon did not resume the run: the session's launch has no flow files; the engine (job 7) is no longer in the queue", card.Text)
}

// A session the daemon can't act for yet (a restart left its launch
// unadopted) is left for the next look: no command, no card, and nothing
// marked, so the look after its first hook scan resumes the engine.
func TestFlowAuto_ASessionNotYetAdoptedIsLeftForTheNextLook(t *testing.T) {
	f := newActFixture(t, false, true)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls, "nothing ran")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card, "no card for what the next look may do")
	assert.Empty(t, f.m.flows[f.id].resumed, "the daemon's one try is not used up")

	adoptLaunch(t, f.m, f.inst, "L1", time.Time{})
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, f.calls[0].args)
	assert.Contains(t, f.calls[0].env, "LOOM_LAUNCH=L1")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
}

// The daemon resumes only a run whose state was written within 24 hours: an
// older one, one whose time is unknown, and one whose engine job the queue has
// long dropped get the card at once and no command, and are not tried again.
func TestFlowAuto_OnlyARunWrittenWithin24HoursIsResumed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ago     time.Duration
		unknown bool
		resumed bool
	}{
		{"written a minute inside the bound", 24*time.Hour - time.Minute, false, true},
		{"written a minute outside the bound", 24*time.Hour + time.Minute, false, false},
		{"written a week ago", 7 * 24 * time.Hour, false, false},
		{"a state with no time", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActFixture(t, true, true)
			sum := f.runSummary(flowrun.Running, 7, tc.ago) // job 7 is not in the queue
			if tc.unknown {
				sum.RunWritten = time.Time{}
			}
			f.sums = []flowview.Summary{sum}

			f.m.wantFlowLook(f.inst)
			f.pump(t)
			f.m.wantFlowLook(f.inst)
			f.pump(t)

			card := f.m.viewOf(f.inst).Flows[0].Card
			if tc.resumed {
				require.Len(t, f.calls, 1, "a recent run's engine is resumed, once")
				assert.Nil(t, card, "exit 0 shows nothing")
				return
			}
			assert.Empty(t, f.calls, "an old run's engine is not resumed")
			require.NotNil(t, card)
			assert.Equal(t, FlowCardEngineLost, card.Kind)
			assert.Equal(t, "engine:7", card.Key)
			assert.Equal(t, "the daemon did not resume the run: its state was last written more than 24 hours ago; the engine (job 7) is no longer in the queue", card.Text)
			assert.True(t, f.m.viewOf(f.inst).NeedsYou())
		})
	}
}

// The card goes when a look shows the run with another engine job, and what
// the daemon remembers of the engine goes with it.
func TestFlowAuto_TheCardGoesWhenTheRunIsOnAnotherEngineJob(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.NotNil(t, f.m.viewOf(f.inst).Flows[0].Card)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)}
	f.job(9, sched.KindRun, 0, sched.Running)
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
	assert.Empty(t, f.m.flows[f.id].lost)
	assert.Empty(t, f.m.flows[f.id].resumed)
}

// ... and when a look shows the run no longer running.
func TestFlowAuto_TheCardGoesWhenTheRunEnds(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.NotNil(t, f.m.viewOf(f.inst).Flows[0].Card)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Done, 7, time.Minute)}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
	assert.Empty(t, f.m.flows[f.id].lost)
	assert.Empty(t, f.m.flows[f.id].resumed)
}
```

Fails without: TestFlowAuto_ALostEngineIsResumedOnceByTheDaemon: the `!fs.resumed[s.Engine]` term dropped from `resumeLostEngines` (the second look runs it again), `fs.resumed[s.Engine] = true` dropped, `--auto` left off the args, or `deliverFlowAuto` not asking a look on exit 0 (`before+2`). TestFlowAuto_EachEngineJobGetsItsOwnTry: `resumed` keyed by run instead of engine job (the second call never runs). TestFlowAuto_AnEngineThatRunsIsLeftAlone: `m.engineLost(s)` dropped from `resumeLostEngines` (a running engine is resumed). TestFlowAuto_AResumeThatFailsGivesTheEngineLostCard: the failure's card not stored (`Card` nil), the cancel or failure reason left out of `engineFactsOf` (`ended`), `lastLogLine` taking the first line or the last empty one (the log's text), or the log path not carried (`Paths`). TestFlowAuto_AnEngineGoneFromTheQueueHasNoLogToName: the unknown-job branch of `engineFacts.text` removed, or the log path built for a job the queue lacks. TestFlowAuto_ASessionTheDaemonCanNeverActForGetsTheCardToo: the `envErr` branch skipped (the command runs without the session's environment, or nothing is shown), or `errLaunchNotAdopted` matched for every `flowCommandEnv` error (the card is never given: `Card` is nil). TestFlowAuto_ASessionNotYetAdoptedIsLeftForTheNextLook: the `errors.Is(err, errLaunchNotAdopted)` return removed from `autoResume` (a card appears with the no-launch reason), or taken after `fs.resumed[s.Engine] = true` (`resumed` is not empty, and the look after the adoption runs no command). TestFlowAuto_OnlyARunWrittenWithin24HoursIsResumed: the age check removed from `autoResume` (the three old cases run the command and show no card), the bound narrowed to 23 hours (the case a minute inside it shows the card) or widened to 25 (the case a minute outside it runs the command), or the zero `RunWritten` read as recent (the unknown-time case runs the command). The account's env is pinned in TestFlowAuto_ALostEngineIsResumedOnceByTheDaemon too: `acct...` dropped from `flowCommandEnv` (its `account` `Contains`). TestFlowAuto_TheCardGoesWhenTheRunIsOnAnotherEngineJob: `forgetEngines` not called after a look (the card and the remembered try stay), or `runsEngine` ignoring the engine's id (the card stays on the new engine job's run). TestFlowAuto_TheCardGoesWhenTheRunEnds: `runsEngine` ignoring the status (the finished run keeps its card).

- [ ] **Step 2: Run them to see them fail**

Run: `CGO_ENABLED=0 go test ./core/ -run TestFlowAuto_`

Expected: the build fails with `f.m.flows[f.id].lost undefined (type *flowState has no field or method lost)` and `f.m.flows[f.id].resumed undefined (type *flowState has no field or method resumed)`, then `FAIL github.com/aidan-bailey/loom/core [build failed]`.

- [ ] **Step 3: Implement**

In `core/flows.go`, replace:

```go
	design  map[string]float64 // by spec, once its plan is committed
}
```

with:

```go
	design  map[string]float64 // by spec, once its plan is committed
	// resumed is the engine jobs the daemon started its automatic resume for
	// (by id), so it runs once per engine job (core/flow_cards.go).
	resumed map[int64]bool
	// lost is the engine jobs whose automatic resume did not queue them
	// again (by id): each is an engine-lost card while a look shows its run
	// running on it.
	lost map[int64]engineCard
}
```

In `deliverFlowLook`, replace:

```go
	} else {
		fs.sums = r.sums
	}
```

with:

```go
	} else {
		fs.sums = r.sums
		fs.forgetEngines()
		m.resumeLostEngines(r.inst, fs)
	}
```

In `core/model.go`, in `Deliver`, replace:

```go
	case flowActResult:
		m.deliverFlowAct(msg)
```

with:

```go
	case flowActResult:
		m.deliverFlowAct(msg)
	case flowAutoResult:
		m.deliverFlowAuto(msg)
```

In `core/flow_cards.go`, replace:

```go
import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)
```

with:

```go
import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)
```

Replace:

```go
// cardOf is the card of s, nil for none.
func (fs *flowState) cardOf(s flowview.Summary) *FlowCard {
	if s.OpenQuestion != nil {
		return flowCardOf(s.Run, *s.OpenQuestion)
	}
	return nil
}
```

with:

```go
// cardOf is the card of s: its parked run's question, or the engine-lost
// card of its running run's engine job when the daemon could not resume that
// one; nil for none.
func (fs *flowState) cardOf(s flowview.Summary) *FlowCard {
	switch {
	case s.OpenQuestion != nil:
		return flowCardOf(s.Run, *s.OpenQuestion)
	case s.Status == flowrun.Running && s.Engine != 0:
		if c, ok := fs.lost[s.Engine]; ok {
			return engineLostCard(s.Run, s.Engine, c)
		}
	}
	return nil
}

// flowCardResume is the one word of an engine-lost card: ResumeFlow.
const flowCardResume = "resume"

// engineCard is what the model keeps of one lost engine job whose automatic
// resume did not queue it again: its card's text, and its log's path, "" when
// the queue no longer held the job.
type engineCard struct {
	text string
	log  string
}

// engineLostCard is the card for run's lost engine job engine.
func engineLostCard(run string, engine int64, c engineCard) *FlowCard {
	card := &FlowCard{
		Run: run, Key: "engine:" + strconv.FormatInt(engine, 10), Kind: FlowCardEngineLost,
		Text: c.text, Words: []string{flowCardResume},
	}
	if c.log != "" {
		card.Paths = []string{c.log}
	}
	return card
}

// runsEngine reports whether a summary of the last look shows a running run
// on engine job id.
func (fs *flowState) runsEngine(id int64) bool {
	for _, s := range fs.sums {
		if s.Status == flowrun.Running && s.Engine == id {
			return true
		}
	}
	return false
}

// forgetEngines drops what fs remembers of the engine jobs no running run of
// its summaries is on any more: the card of a lost engine goes when a look
// shows the run with another engine job or no longer running, and the
// automatic resume's try goes with it.
func (fs *flowState) forgetEngines() {
	for id := range fs.lost {
		if !fs.runsEngine(id) {
			delete(fs.lost, id)
		}
	}
	for id := range fs.resumed {
		if !fs.runsEngine(id) {
			delete(fs.resumed, id)
		}
	}
}

// How much of an engine job's log's end is read for its last line, how long
// that line and each reason may be.
const (
	engineLogTail     = 16 << 10
	engineLineLimit   = 300
	engineReasonLimit = 200
)

// engineFacts is what the queue says of an engine job, taken on the model's
// goroutine: known is false for a job the queue no longer holds.
type engineFacts struct {
	id     int64
	known  bool
	state  sched.State
	reason string
	log    string
}

// engineFactsOf is the queue's facts of engine job id: how it ended, its
// cancel and failure reasons (each cut to one line, the cancel first) and
// the path of its log. A queue that isn't loaded knows nothing.
func (m *Model) engineFactsOf(id int64) engineFacts {
	f := engineFacts{id: id}
	q := m.queue
	if q == nil || !q.ready() {
		return f
	}
	i := q.index(sched.JobID(id))
	if i < 0 {
		return f
	}
	rec := q.store.Jobs[i]
	f.known, f.state, f.log = true, rec.State, filepath.Join(q.jobDir(rec.ID), sched.LogFile)
	var why []string
	for _, r := range []string{rec.CancelReason, rec.Failure} {
		if r = cutLine(r, engineReasonLimit); r != "" {
			why = append(why, r)
		}
	}
	f.reason = strings.Join(why, "; ")
	return f
}

// text is an engine-lost card's text: what the daemon's resume said (its
// command's first stderr line, or why it did not run), how the engine job
// ended and why, and the last line of its log.
func (f engineFacts) text(said, last string) string {
	var parts []string
	if said != "" {
		parts = append(parts, said)
	}
	if !f.known {
		parts = append(parts, fmt.Sprintf("the engine (job %d) is no longer in the queue", f.id))
	} else {
		ended := fmt.Sprintf("the engine (job %d) ended as %s", f.id, f.state)
		if f.reason != "" {
			ended += " (" + f.reason + ")"
		}
		parts = append(parts, ended)
	}
	if last != "" {
		parts = append(parts, "its log ends: "+last)
	}
	return strings.Join(parts, "; ")
}

// cutLine is s on one line (its whitespace runs one space each), cut to limit
// characters.
func cutLine(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}

// lastLogLine is the last non-empty line of the log at path, read from its
// last engineLogTail bytes; "" when there is none or the log can't be read.
func lastLogLine(path string) string {
	if path == "" {
		return ""
	}
	data, _, err := sched.ReadLogEnd(path, engineLogTail)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := cutLine(lines[i], engineLineLimit); line != "" {
			return line
		}
	}
	return ""
}

// flowAutoResult is the automatic resume's job result: the engine job the
// daemon tried, the queue's facts of that job, how the command ended (nil for
// exit 0) and the last line of the job's log, read when it failed.
type flowAutoResult struct {
	inst   *session.Instance
	engine int64
	facts  engineFacts
	err    error
	last   string
}

// resumeLostEngines starts the daemon's own resume for each running run of
// fs's summaries whose engine job has ended or gone and has not been tried.
func (m *Model) resumeLostEngines(inst *session.Instance, fs *flowState) {
	for _, s := range fs.sums {
		if m.engineLost(s) && !fs.resumed[s.Engine] {
			m.autoResume(inst, fs, s)
		}
	}
}

// flowAutoResumeWithin is how recently a run's state file must have been
// written (Summary.RunWritten) for the daemon to resume its lost engine on its
// own. The queue keeps only the last finished jobs, so the engine of a run the
// owner walked away from is long gone from it, and the first look after every
// restart would start paid agents for that run again.
const flowAutoResumeWithin = 24 * time.Hour

// autoResume runs `loom flow run resume <run> --auto` for s's lost engine on
// a background job, once per engine job id: the command judges under the
// run's lock whether the engine is lost, and queues it again unless it
// already did for this loss (Story 3's `--auto`, `State.AutoResumed`, which
// the engine clears when a step ends). A run whose state was written longer
// ago than flowAutoResumeWithin, and a session the daemon can never act for,
// run nothing, and their job's result says why. A session it can't act for yet
// (errLaunchNotAdopted) and a worktree no look can read any more are left to
// the next look, and not marked tried.
func (m *Model) autoResume(inst *session.Instance, fs *flowState, s flowview.Summary) {
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		return
	}
	var env []string
	var why error // why no command runs for s, nil when one does
	if flowNow().Sub(s.RunWritten) > flowAutoResumeWithin {
		why = errors.New("the daemon did not resume the run: its state was last written more than 24 hours ago")
	} else {
		var err error
		env, err = m.flowCommandEnv(inst)
		switch {
		case errors.Is(err, errLaunchNotAdopted):
			return
		case err != nil:
			why = fmt.Errorf("the daemon did not resume the run: %w", err)
		}
	}
	if fs.resumed == nil {
		fs.resumed = map[int64]bool{}
	}
	fs.resumed[s.Engine] = true
	facts := m.engineFactsOf(s.Engine)
	run, engine := s.Run, s.Engine
	m.spawnBackground(func() any {
		res := flowAutoResult{inst: inst, engine: engine, facts: facts}
		if why != nil {
			res.err = why
		} else {
			res.err = runFlowAct(dir, env, "", "run", "resume", run, "--auto")
		}
		if res.err != nil {
			res.last = lastLogLine(facts.log)
		}
		return res
	})
}

// deliverFlowAuto handles the automatic resume's end: exit 0 (the command
// queued the engine, or found it not lost) shows nothing and asks for a fresh
// look, whose summaries say which; any other end gives the engine job its
// card, unless a look has shown the run elsewhere since.
func (m *Model) deliverFlowAuto(r flowAutoResult) {
	if m.holding(r.inst) == nil {
		return
	}
	if r.err == nil {
		m.wantFlowLook(r.inst)
		return
	}
	fs := m.flowsOf(m.idOf(r.inst))
	if !fs.runsEngine(r.engine) {
		return
	}
	if fs.lost == nil {
		fs.lost = map[int64]engineCard{}
	}
	fs.lost[r.engine] = engineCard{text: r.facts.text(r.err.Error(), r.last), log: r.facts.log}
}
```

In `core/README.md`, replace:

```
and cached by its agents' statuses), `ReadFlows` and `ReadFlowDoc` |
```

with:

```
and cached by its agents' statuses), `ReadFlows` and `ReadFlowDoc` |
| `flow_cards.go` | the owner's cards: a parked run's question (`flowCardOf`) and a lost engine's (`engineLostCard`), built into `FlowSummary.Card` from the last look; `AnswerFlow` and `ResumeFlow`, and the daemon's one automatic resume of a lost engine of a run written within 24 hours (`autoResume`), which run this binary's `loom flow run answer` and `resume` in the session's worktree under the session's launch, flow and account environment (`flowCommandEnv`) |
```

In `docs/ARCHITECTURE.md`, replace:

```
run records and retros live in `<global dir>/flow/records/`.
```

with:

```
run records and retros live in `<global dir>/flow/records/`. A flow run parked on a question is a card in its session's summaries (`core.FlowCard`, built by `core/flow_cards.go`), which counts the session as needing the owner (`InstanceView.NeedsYou`: the tab bar, the overview jump, the PWA's group); `Core.AnswerFlow` and `Core.ResumeFlow` answer it by running `loom flow run answer` and `resume` in the session's worktree with that session's `LOOM_LAUNCH`, flow root and account, so the engine they queue is the session's, and the daemon runs `loom flow run resume --auto` once for each lost engine of a run written within the last 24 hours, and shows an `engine-lost` card when that does not queue it (or the run is older, which gets no command).
```

In `docs/ARCHITECTURE.md`, in the `internal/flowrun/` row of the packages table (line 30), replace:

```
parking on every judgement for the manager; it reaches
```

with:

```
asking the headless manager at each judgement and parking for the owner's card (`core.FlowCard`) only when it can't answer; it reaches
```

- [ ] **Step 4: Run them to see them pass**

Run: `CGO_ENABLED=0 go test ./core/ -run 'TestFlowAuto_|TestFlowCards_|TestAnswerFlow_|TestResumeFlow_|TestFlowCommands_|TestFlows_|TestReadFlow'`

Expected: `ok  github.com/aidan-bailey/loom/core`.

Run: `CGO_ENABLED=0 go test ./core/... ./internal/flowview/ ./ui/ ./session/`

Expected: `ok` for each package (the story's Verify line).

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(core): resume a lost engine once, and show the engine-lost card" -- core/flow_cards.go core/flow_cards_test.go core/flows.go core/model.go core/README.md docs/ARCHITECTURE.md
```

## Story 5: The card in the PWA: the answer form, the two routes, the pushes and the group

- **Developer:** intermediate-dev
- **Files:** `internal/web/flow.go`, `internal/web/flow_test.go`, `internal/web/routes.go`, `internal/web/routes_test.go`, `internal/web/api_test.go`, `internal/web/unions.go`, `internal/web/unions_test.go`, `internal/web/triggers.go`, `internal/web/triggers_test.go`, `internal/web/fleet.go`, `internal/web/fleet_test.go`, `internal/web/push.go`, `internal/web/push_test.go`, `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/ui/src/panels/flow/FlowBody.tsx`, `internal/web/ui/src/panels/flow/flow.test.tsx`, `internal/web/ui/src/panels/flow/story.test.tsx`, `internal/web/ui/src/commands/flow.ts`, `internal/web/ui/src/commands/flow.test.ts`, `internal/web/ui/src/commands/index.ts`, `internal/web/ui/src/fixtures.test.ts`, `tools/webshot/fixture/flow.json`, `internal/web/ui/public/sw.js`, `internal/web/static/sw.js`, `internal/web/dist/`, `internal/web/README.md`, `USAGE.md`
- **Interfaces:** exposes the two routes, the question's new JSON fields, the two push kinds and the two commands; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
- **Verify:** `bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'`
- **Review:** deep
- **Form:** brief (the two POST routes only call `Core` through `call.act`, and the push watch's once-keys and baseline are fixed in the names contract; the owner, 2026-11-25)

The daemon now publishes a parked run's question as `core.FlowSummary.Card` (Story 4). This story shows it on the phone: the flow board's `question` is built from the card (the manager's wording, the paths and the answer's form) instead of from the run's raw question; two typed POST routes, `flow/answer` and `flow/resume`, hand the owner's answer to `Core.AnswerFlow` and `Core.ResumeFlow` through `call.act`; the push watch sends `asks` once per card and `flow_ended` once per run that ends; `groupOf` lists a session with a card under needs-you; and in the new app the board's question box becomes the card, with a button per word, a text field when the kind takes text, and one `resume` button for an `engine-lost` card, through the commands `flow.answer` and `flow.resume`. The classic app keeps its question box and learns nothing of the routes. The story is `brief`: each task gives the behaviour and the tests, and the developer writes the code. No code of this story holds a landmine marker, so its developer runs at the default effort.

Facts every task shares. `internal/web` has no session state and never copies `admit`'s or `precondition`'s checks (`internal/web/CLAUDE.md`): the routes check that their fields are non-empty, and `Core` refuses a `run` that is not one of the session's. A route is one entry of `Layer.routes()` with a typed handler, and `go generate ./internal/web` rewrites `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md` and `internal/web/api.fields`, which are committed with the change and never edited by hand. The JSON the app reads only grows. The bundle `internal/web/dist/` is rebuilt only in Task 5.7, and the Go gates never compare it with the source, so it is stale, not wrong, until then. A new command is drawn by `CommandButton` or run by `runCommand`, never by a `fetch`. Contract names used from Story 4, in `core`: `FlowCard` (`Run`, `Key`, `Kind`, `Story`, `Text`, `Ask`, `Reading`, `Recommend`, `Paths`, `Words`, `FreeText`), `FlowSummary.Card` (a `*FlowCard`, nil for no card), `FlowCardEngineLost` (`"engine-lost"`), `InstanceView.HasFlowCard()`, `Core.AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID)` and `Core.ResumeFlow(id InstanceID, run string, req ReqID)`. `FlowCard.Paths` and `Words` may be nil.

### Task 5.1: The board's question is the card

**Files:**
- Modify: `internal/web/flow.go:125-131` (`flowQuestionJSON`), `:176-200` (`flowOf`), `:338-361` (`readFlow`)
- Modify: `internal/web/unions.go:118-121` (the `flowStepKind` and `flowQuestionKind` values), `internal/web/unions_test.go:47-48`, `:102-107` (the two lists that pin them)
- Modify: `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts` (generated, by `go generate ./internal/web`)
- Modify: `tools/webshot/fixture/flow.json:501-506` (the `question`), `internal/web/ui/src/fixtures.test.ts:177-184` (`flowStepKind`), `:185` (`flowQuestionKind`)
- Test: `internal/web/flow_test.go`, `internal/web/ui/src/panels/flow/story.test.tsx`

**Behaviour.** `flowQuestionJSON` keeps `key`, `kind`, `story`, `text` and gains `paths` (`[]string`), `ask`, `reading`, `recommend` (strings), `words` (`[]string`) and `free` (bool), each from the card's field of that name (`free` from `FreeText`). `paths` and `words` are sent as `[]`, never `null`, whatever the card holds (a nil slice becomes an empty one). The flow JSON's `question` is built from the card alone: `flowOf` takes a third parameter, `card *core.FlowCard`, and `question` is null when it is nil, even when `v.Detail.Question` is set (a parked run always has a card, so the raw question is only a stale copy). `readFlow` already looks through `l.client.View(id)`'s `Flows` for the flow whose `Plan` is the board's `Detail.Plan` to take its `Lost` flag: it takes the `Card` from the same flow through one small helper, `flowStateOf(v core.InstanceView, plan string) (lost bool, card *core.FlowCard)` (private to this story), which `readFlow` calls and a test calls directly; no flow of that plan gives `false, nil`. `flowQuestionKind`'s union (`unions.go`) gains `commit-failed` and `engine-lost` after `lane`, before the empty string. Update the doc comment of `flowQuestionJSON` to say it is the card of a parked run or a lost engine.

The manager's steps (Story 2, `flowrun.KindMgr`, `"mgr"`) are agent steps of a story, so the board already carries them in that story's `steps` with `kind: "mgr"`; `flowStepKind`'s union (`unions.go`) gains `mgr` after `docs`, so the declared contract, `gen.ts` and the fixture check hold it. `StepItem` (`FlowStoryBody.tsx`) draws any step as `<kind><k> <role> · <status>`, so a manager step reads `mgr1 manager · DONE` with its report linked, and no cell of the row changes (the cells are the row's `rowKinds`, which the manager's step is not one of): the board needs no code change for it.

- [ ] **Step 1: Write the failing tests** in `internal/web/flow_test.go`. Change the two `flowOf(view, …)` calls of `TestFlowOf_TheBoardAsJSON` to pass the card `&core.FlowCard{Run: "r", Key: "blocked:r-s2-dev1", Kind: "blocked-decision", Story: "2", Text: "BLOCKED"}` as their third argument, keeping its other assertions (its `question.key` assertion now reads the card's key). Add:
  - `TestFlowOf_TheQuestionIsTheCard`: a view whose `Detail.Question` is `{Key: "raw", Kind: flowrun.KindBlocked, Text: "raw text"}` and a card `{Run: "r", Key: "k1", Kind: "needs-context", Story: "3", Text: "the question", Ask: "may the chip show asks?", Reading: "the spec is silent", Recommend: "show the kind", Paths: []string{"a.go", "b.go"}, Words: []string{"retry", "stop"}, FreeText: true}`; marshal `flowOf(view, false, card)` and assert the decoded `question` equals exactly those values under the keys `key`, `kind`, `story`, `text`, `ask`, `reading`, `recommend`, `paths`, `words`, `free`. Fails without: the `question` built from `d.Question` (key `raw`), a card field left out of the JSON (its key differs), or `free` not copied from `FreeText`.
  - `TestFlowOf_ACardWithNoPathsOrWordsSendsEmptyLists`: a card with nil `Paths` and `Words`; the raw JSON of `flowOf` contains `"paths":[]` and `"words":[]` and no `"paths":null` or `"words":null`. Fails without: the nil slices copied as they are (they encode as `null`).
  - `TestFlowOf_NoCardIsNoQuestion`: `Detail.Question` set, a nil card; the raw JSON holds `"question":null`. Fails without: a fallback to `d.Question` when the card is nil.
  - `TestFlowOf_AnEngineLostCardIsAQuestionOfItsOwnKind`: a card of `Kind: core.FlowCardEngineLost`, `Key: "engine:7"`, `Words: []string{"resume"}`, `FreeText: false`, `Paths: []string{"/logs/7.log"}`, with `lost` true; `question.kind` is `"engine-lost"`, `words` is `["resume"]`, `free` is false, `paths` is the log, and `summary.status` is `"lost"`. Fails without: the kind or the form not copied from the card.
  - `TestFlowStateOf_TakesTheLostFlagAndCardOfThePlanItsBoardIsOf`: a view with two flows, plans `a.md` (no card, not lost) and `b.md` (a card `{Run: "r", Key: "k"}` and `Lost` true); `flowStateOf(v, "b.md")` gives `true` and that card, `flowStateOf(v, "a.md")` gives `false, nil`, and `flowStateOf(v, "none.md")` gives `false, nil`. Fails without: the helper taking the first flow's card or ignoring the plan (the second or third assertion sees the other flow's), or dropping the card (the first sees nil).
  - `TestFlowQuestionKind_HoldsTheKindsTheCardsCarry`: `unions()[reflect.TypeFor[flowQuestionKind]()].values` contains `commit-failed` and `engine-lost` and still `lane` and `""` (read the union's field names from `unions.go`). Fails without: either value missing from the union.
  - `TestFlowStepKind_HoldsTheManagersStep`: `unions()[reflect.TypeFor[flowStepKind]()].values` contains `mgr` and still `docs`. Fails without: `mgr` missing from the union.
  In `internal/web/unions_test.go`, the two lists that pin the unions change with them (edit only these lines):
  - `TestUnions_EachTypeIsListedUnderItsName`'s `unionRows`: in the `flowStepKind` row `[]string{"premise", "dev", "gates", "review", "fix", "docs"}` add `"mgr"` after `"docs"`; in the `flowQuestionKind` row add `"commit-failed", "engine-lost"` after `"lane"` and before `""`.
  - `TestUnions_ValuesAreWhatTheCodeSends`: in the `flowStepKind` entry add `flowrun.KindMgr` after `flowrun.KindDocs`; in the `flowQuestionKind` entry add `flowrun.KindCommitFailed, core.FlowCardEngineLost` after `flowrun.KindLane` and before `""`. Fails without: a value of the code (`flowrun.KindMgr`, `flowrun.KindCommitFailed`, `core.FlowCardEngineLost`) missing from the union (both tests see the lists differ), or a list edited and not the union.
  In `internal/web/ui/src/panels/flow/story.test.tsx`, beside the steps' cases (`stepsOf`, `stepOf`): `a manager step is drawn as mgr<k> with its role and its report linked`: over `board((f) => {...})` set the first step of row `"1"` (`stepOf(f, "1", 0)`) to `kind = "mgr"`, `k = 1`, `role = "manager"`, `report = true`; its item's text starts `mgr1 manager · ` and it holds a link (as the dev step's does). Fails without: `mgr` in the generated `FlowStepKind` (the typecheck of `pnpm run check` rejects the assignment, since a runtime render accepts any string).

- [ ] **Step 2: Run them to see them fail**

```bash
bash -c 'CGO_ENABLED=0 go test ./internal/web/ -run "TestFlowOf_|TestFlowStateOf_|TestFlowQuestionKind_|TestFlowStepKind_|TestUnions_"; pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui exec tsc --noEmit'
```

Expected: the package does not build (`too many arguments in call to flowOf`, `undefined: flowStateOf`), then `FAIL github.com/aidan-bailey/loom/internal/web [build failed]` (once it builds, the two `TestUnions_` tests fail on the lists that name `mgr`, `commit-failed` and `engine-lost`); the typecheck fails on `story.test.tsx` with `Type '"mgr"' is not assignable to type 'FlowStepKind'`.

- [ ] **Step 3: Implement** the behaviour above. Then update the places the generated types reach: run `go generate ./internal/web` (it appends the new `FlowQuestion.*`, `FlowQuestionKind` and `FlowStepKind` lines to `internal/web/api.fields` and rewrites `gen.ts` and `docs/specs/web-api.md`); add the six new fields to the `question` of `tools/webshot/fixture/flow.json` (the fixture is held to the generated type by `internal/web/ui/src/fixtures.test.ts`), giving it an `ask` (`"Should the fleet chip show a parked run's question kind or the word asks?"`), a `reading` (`"The spec does not say."`), a `recommend` (`"Show the kind."`), `paths` `["internal/flowview/detail.go"]`, `words` `["stop"]` and `free` `true`, so the webshot screen draws a full card; add `mgr: true` to the `flowStepKind` record at `fixtures.test.ts:177-184` after `docs: true`, and `"commit-failed": true` and `"engine-lost": true` to the `flowQuestionKind` record at `fixtures.test.ts:185` after `lane: true` (a `Record<FlowStepKind, true>` or `Record<FlowQuestionKind, true>` fails to typecheck while a union value is missing).

- [ ] **Step 4: Run them to see them pass**

```bash
bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check'
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web` (`TestUnions_`, `TestContract_GeneratedFilesAreFresh` and `TestContract_FieldsOnlyGrow` are in the Go run), then the typecheck and the Vitest run pass.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(web): build the flow board's question from the session's card" -- internal/web/flow.go internal/web/flow_test.go internal/web/unions.go internal/web/unions_test.go internal/web/api.fields docs/specs/web-api.md internal/web/ui/src/api/gen.ts internal/web/ui/src/fixtures.test.ts internal/web/ui/src/panels/flow/story.test.tsx tools/webshot/fixture/flow.json
```

### Task 5.2: The routes `flow/answer` and `flow/resume`

**Files:**
- Modify: `internal/web/flow.go` (the two body types and the two handlers, after `readFlowDoc`)
- Modify: `internal/web/routes.go:312-323` (two entries in `Layer.routes()`, after the flow reads)
- Modify: `internal/web/api.fields`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts` (generated)
- Modify: `internal/web/api_test.go:53-87` (the recording backend)
- Test: `internal/web/routes_test.go`

**Behaviour.** Two typed POST routes in `Layer.routes()`, each with a `doc` of one to three sentences (`TestRoutes_EveryRouteHasADoc`), `ok: http.StatusOK` and a body type with `json` tags:
- `POST /api/v1/sessions/{id}/flow/answer`, `log: "flow-answer"`, `client: "flowAnswer"`, body `flowAnswerBody {Run string "run"; Key string "key"; Answer string "answer"}`, handler `answerFlow`. Its doc says: `{run, key, answer}`, the owner's answer to the open question `key` of the flow run `run`, as `loom flow run answer` takes it; a missing or empty field is 400, and the model's refusal (a run that is not the session's, a question that is no longer open, a command that failed) the model's 409 with its words.
- `POST /api/v1/sessions/{id}/flow/resume`, `log: "flow-resume"`, `client: "flowResume"`, body `flowResumeBody {Run string "run"}`, handler `resumeFlow`. Its doc says: `{run}`, queues the engine of a flow run whose engine is lost again, as `loom flow run resume` does; an empty `run` is 400 and the model's refusal 409.

Each handler resolves the session with `c.session()`, answers 400 with a `statusError` (`bad request: …` naming the empty field, as `flowPlan` words its refusal) when a field is empty, checks nothing else (the body is already capped at `maxBody` by `readJSON`; `run` is `Core`'s to refuse, never validated here), and calls `l.client.AnswerFlow(id, body.Run, body.Key, body.Answer, req)` or `l.client.ResumeFlow(id, body.Run, req)` through `c.act`, so a Reply with an `Err` is 409 with the error's text, a wait past `replyWait` is 202, and the log line carries the route's log name. They never copy `admit`.

The recording backend of `api_test.go` (`recordingBackend`, which embeds `*core.Loop` and records `Send`, `Answer` and `ControlJob`) gains `AnswerFlow` and `ResumeFlow` methods that record the call under its mutex (fields `flowAnswers []flowAnswerCall{id, run, key, answer}` and `flowResumes []flowResumeCall{id, run}`) and call the embedded `Loop`'s method, as `Answer` does.

- [ ] **Step 1: Write the failing tests** in `internal/web/routes_test.go`, over `newAPIEnv` with `apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}}` and `env.do` (the real model refuses a session with no worktree, so every call that reaches it answers 409):
  - `TestAPI_FlowAnswerWithAnEmptyFieldIsBadRequestAndReachesNoModel`: a table of bodies (`{"run":"","key":"k","answer":"stop"}`, `{"run":"r","key":"","answer":"stop"}`, `{"run":"r","key":"k","answer":""}`) each answers 400 with a non-empty `error` naming the field, and `env.rb.flowAnswers` stays empty. A field the route does not take (`{"run":"r","key":"k","answer":"a","extra":1}`) is 400 too. Fails without: a field's check removed from `answerFlow` (that body reaches the model, answers 409 and records a call), or the body type decoding loosely.
  - `TestAPI_FlowAnswerReachesCoreWithItsFieldsAndAnswers409WithItsText`: POST `{"run":"r1","key":"k1","answer":"retry"}`; the recorded call is `{env.ids["one"], "r1", "k1", "retry"}`, the status 409 and the error text starts `answer a flow of one: ` (the model's refusal, `core.ErrRefused`), and `env.logged()` holds a `loggedAction` named `flow-answer` for the session whose result is the 409's. Fails without: a field passed in the wrong place (the recorded call differs), the route answering the refusal as 200 or 500 (the status), or the log name wrong.
  - `TestAPI_FlowResumeWithAnEmptyRunIsBadRequestAndReachesNoModel`: `{"run":""}` is 400 and `env.rb.flowResumes` stays empty. Fails without: the empty-run check removed.
  - `TestAPI_FlowResumeReachesCoreWithItsRunAndAnswers409WithItsText`: POST `{"run":"r1"}`; the recorded call is `{env.ids["one"], "r1"}`, the status 409, the error starts `resume a flow of one: `, and the log line is named `flow-resume`. Fails without: the handler calling `AnswerFlow`, or the log name wrong.
  - `TestRoutes_TheFlowRoutesAreOnTheTable`: `requireRows` (as `TestRoutes_TheActionRoutesAreOnTheTable`, `routes_test.go:747`) with the rows `POST /api/v1/sessions/{id}/flow/answer` (the row's name is the client name `flowAnswer`, status 200, body `reflect.TypeFor[flowAnswerBody]()`, response `reflect.TypeFor[noticesJSON]()`) and `POST /api/v1/sessions/{id}/flow/resume` (`flowResume`, `flowResumeBody`). Fails without: a route's method, path, client name or body type differing from the contract's.
  The generic tests (`TestRoutes_EveryClosedRouteRefusesAnUnpairedDevice`, `TestRoutes_ClientNamesAreUnique`, `TestRoutes_EveryRouteHasADoc`, `TestContract_GeneratedFilesAreFresh`) pin the table's shape and need no new case.

- [ ] **Step 2: Run them to see them fail**

```bash
CGO_ENABLED=0 go test ./internal/web/ -run 'TestAPI_FlowAnswer|TestAPI_FlowResume|TestAPI_FlowRoutesOf'
```

Expected: the cases fail with `404` where `400` or `409` is wanted (no such route), and a compile error `env.rb.flowAnswers undefined` until the recorder is added.

- [ ] **Step 3: Implement** the behaviour above, then run `go generate ./internal/web`.

- [ ] **Step 4: Run them to see them pass**

```bash
CGO_ENABLED=0 go test ./internal/web/
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(web): answer and resume a flow run from the phone" -- internal/web/flow.go internal/web/routes.go internal/web/routes_test.go internal/web/api_test.go internal/web/api.fields docs/specs/web-api.md internal/web/ui/src/api/gen.ts
```

### Task 5.3: A session with a card is listed under "Flow asks"

**Files:**
- Modify: `internal/web/fleet.go:222-262` (`groupOf`)
- Test: `internal/web/fleet_test.go`

**Behaviour.** `groupOf` returns `groupNeedsYou, "Flow asks"` for a view where `v.HasFlowCard()` (Story 4) is true and `v.Status` is not `session.Deleting`, before its status switch: a Running, Loading, Paused, Recoverable, unstarted Ready or Prompting session with a card is under needs-you with that label, and a Ready started one that `NeedsYou` already counted is labelled `Flow asks` instead of `Asks you`. A `Deleting` row with a card keeps the group its status gives it (`working`, `Deleting`), as Story 4's `NeedsYou` leaves a `Deleting` row out, so the fleet's group and `NeedsYou` agree. A view with flows but no card (`Flows: []core.FlowSummary{{}}`) is unchanged. The doc comment of `groupOf` names the card's rule. The badge follows without a change: `pushWatch.observe` counts the sessions `groupOf` puts in `groupNeedsYou`.

- [ ] **Step 1: Write the failing tests** in `internal/web/fleet_test.go`, beside `TestGroupOf_EachStatusLandsInItsGroup` and using its `fleetView(id, title, status)`:
  - `TestGroupOf_ACardListsTheSessionUnderFlowAsksWhateverItsStatusButDeleting`: a table over every status the sibling test lists but Deleting (Prompting, started Ready, unstarted Ready, Running, Loading, Paused, Recoverable) with `Flows: []core.FlowSummary{{Card: &core.FlowCard{Run: "r", Key: "k"}}}`: each is `needs_you` and `Flow asks`. Fails without: the card term removed from `groupOf` (every case falls back to its status's group), or placed after the switch (the cases that return early keep their own group).
  - `TestGroupOf_ADeletingRowWithACardKeepsItsStatusGroup`: a Deleting started view with the same card is `working` and `Deleting`. Fails without: the `Deleting` exclusion (the card term alone puts it under `needs_you` and `Flow asks`, disagreeing with `NeedsYou`).
  - `TestGroupOf_FlowsWithNoCardChangeNothing`: the same statuses with `Flows: []core.FlowSummary{{}}` give the groups and labels of `TestGroupOf_EachStatusLandsInItsGroup`. Fails without: `groupOf` reading `len(v.Flows)` rather than a card (a Running session moves to needs-you).
  - `TestGroupOf_ACardOnALaterFlowCounts`: `Flows: {{}, {Card: …}}` on a Running session is `needs_you`. Fails without: only the first flow looked at.
  In `internal/web/triggers_test.go`, `TestPushWatch_ACardCountsInTheBadge`: `observe` a baseline with a Running view that has a card and a Prompting one, then a projection that makes a third session Prompting; the push's `Badge` is 3. Fails without: `observe`'s `groupOf` count missing the card (the badge is 2).

- [ ] **Step 2: Run them to see them fail**

```bash
CGO_ENABLED=0 go test ./internal/web/ -run 'TestGroupOf_|TestPushWatch_ACardCountsInTheBadge'
```

Expected: `--- FAIL: TestGroupOf_ACardListsTheSessionUnderFlowAsksWhateverItsStatusButDeleting` with each case showing `working` or `paused` where `needs_you` is wanted, and the badge case `expected: 3, actual: 2`.

- [ ] **Step 3: Implement** the behaviour above.

- [ ] **Step 4: Run them to see them pass**

```bash
CGO_ENABLED=0 go test ./internal/web/
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(web): list a session with a flow card under needs-you" -- internal/web/fleet.go internal/web/fleet_test.go internal/web/triggers_test.go
```

### Task 5.4: The pushes `asks` and `flow_ended`

**Files:**
- Modify: `internal/web/triggers.go:21-26` (the kinds), `:62-87` (`payload`, `urgency`), `:126-177` (`pushWatch`, `forget`)
- Modify: `internal/web/push.go:136-146` (`apply`), `:222-233` (`pushAllows`)
- Test: `internal/web/triggers_test.go`, `internal/web/push_test.go`

**Behaviour.** Two new kinds beside the existing ones: `pushAsks = "asks"` and `pushFlowEnded = "flow_ended"`. `pushWatch` gains a per-workspace memory of what its last projection showed of each session's flows, `flows map[core.WorkspaceID]map[core.InstanceID]flowSeen`, where a `flowSeen` holds the set of `(run, card key)` pairs of the session's cards and the set of run ids the session's flows showed as `running` or `parked` (`flowrun.Running`, `flowrun.Parked`); it is rebuilt from the projection each time, so it never grows past what the views hold, and `forget` drops a workspace the model no longer serves, so one served again starts over. A new method `observeFlows(ws core.WorkspaceID, views []core.InstanceView) []pushJob`, called by `pusher.apply` for each `core.ViewsChanged` right after `observe` (so the badge is the one `observe` just counted), works out:
- a workspace's first projection (no memory for it) records every card and every running or parked run it sees and pushes nothing; workspace terminals are skipped;
- *asks*: a flow whose `Card` is non-nil and whose `(Run, Key)` the session's previous projection did not list (a session new after the baseline counts as listing nothing) gives `pushJob{Kind: pushAsks, Session: v.ID, Title: pushTitle(v), Body: "flow asks: " + pushPlain(<the card's Ask, else its Text>, attention.MaxGist)}`, once per `(session, run, key)`; a card with neither gives the body `flow asks`;
- *flow_ended*: a flow whose `Run` the previous projection listed as running or parked for that session and whose `Status` is now ended (`flowrun.Ended`) gives `pushJob{Kind: pushFlowEnded, Session: v.ID, Title: pushTitle(v), Body: pushPlain(<the flow's Title>, 80) + ": " + <its Status>}`; a flow seen ended for the first time, a run whose previous projection did not list it live, and a flow still running (a `Lost` one included, which is not ended) push nothing;
- every job carries `Badge: w.badge()`.
`payload()` gives an `asks` or `flow_ended` push the url `/#s/<id>/flow` (the board of the session's newest flow); `urgency()` is `high` for `asks` and `normal` for `flow_ended`; the topic stays the session's. `pushAllows` (`push.go`) lists `pushAsks` with `pushWaiting` and `pushEscalated` (the device's `Waiting` toggle) and `pushFlowEnded` with `pushFinished` and `pushDone` (its `Finished` toggle), each still refused while the device is paused. The doc comment of `observe`'s neighbour `observeFlows` states the baseline rule.

- [ ] **Step 1: Write the failing tests** in `internal/web/triggers_test.go`, with a helper `flowView(id core.InstanceID, status session.Status, flows ...core.FlowSummary) core.InstanceView` over `pushTestView` and a helper `cardFlow(run, key, ask, text string) core.FlowSummary` (a `Summary{Run: run, Status: flowrun.Parked, Title: "p"}` with that card):
  - `TestPushWatch_AFlowCardPushesOnce`: for workspace 10, an empty baseline projection and then a projection (each projection is `w.observe(10, views)` followed by `w.observeFlows(10, views)`, as `apply` calls them, so the badge is counted) with a card `("r", "k1", "may the chip show asks?", "text")`; `observeFlows` returns one job equal to `pushJob{Kind: pushAsks, Session: 1, Title: "fix the build", Body: "flow asks: may the chip show asks?", Badge: 1}` (the badge is 1 because the session counts as needing you); the same projection again returns none. Fails without: the card term missing (no job), the key not recorded (the repeat pushes again), or `Badge` left at 0.
  - `TestPushWatch_TheFirstFlowProjectionRecordsAndPushesNothing`: a baseline holding a card and a running run returns none; the next projection with the same card and run returns none; a projection with the same run and a new card key pushes one `asks`; a projection with the card's old key under another run pushes one. Fails without: the baseline pushing (the first assertion), the memory not recorded at the baseline (the second pushes), or the key being the run alone or the key alone (the last two assertions each see none).
  - `TestPushWatch_AsksBodyIsTheAskElseTheTextCutToMaxGist`: a card with an `Ask` uses it; a card with an empty `Ask` uses its `Text`; a `Text` of 300 runes is cut to at most `attention.MaxGist` runes ending in `…`; a card with neither has the body `flow asks`. Fails without: the `Text` fallback missing, the cut missing, or `Ask` ignored.
  - `TestPushWatch_AFlowEndedPushesOnceForARunSeenRunningOrParked`: the baseline shows run `r` running; the next projection shows it `done` with title `the plan`: one job `{Kind: pushFlowEnded, Session: 1, Title: "fix the build", Body: "the plan: done", Badge: 0}`; the same again none. A table repeats it for `parked` → `stopped` and `running` → `cancelled`. Fails without: the `flowrun.Ended` test replaced by a single status (the other two end states push nothing), the previous-live set not consulted, or no memory after the push (the repeat pushes).
  - `TestPushWatch_AnEndedRunNeverSeenLiveNeverPushes`: a baseline showing `r` already `done` and a later projection showing a run `x` `done` that no earlier projection listed both return none; a `running` flow with `Lost` true and a status that stays `running` returns none. Fails without: the push firing on "ended" alone.
  - `TestPushWatch_EachWorkspaceHasItsOwnFlowBaseline`: workspace 10 baselined with a card, then workspace 11's first projection with another card pushes nothing, and workspace 10 pushes nothing for its old card. Fails without: one baseline flag for all workspaces.
  - `TestPushWatch_AWorkspaceNoLongerServedStartsOverAsAFlowBaseline`: after `forget` of the served list without workspace 10, its next projection holding a card pushes nothing. Fails without: `forget` not clearing the flows memory.
  - `TestPushJob_FlowPushesOpenTheBoardAndAsksIsUrgent`: for each of the two kinds the decoded `payload()` has `url` `/#s/<id>/flow` and the kind; `urgency()` is `high` for `asks`, `normal` for `flow_ended`; `topic()` equals the one of a `pushWaiting` job for the same session. Fails without: the url left as `/#s/<id>`, or `asks` left out of the urgent kinds.
  - `TestPushAllows_AsksFollowsTheWaitingToggleAndFlowEndedTheFinishedOne`: `pushAsks` is allowed for `{Waiting: true}` and refused for `{Finished: true}`; `pushFlowEnded` the reverse; each is refused for a device paused until an hour from now. Fails without: either case missing from `pushAllows` (the first assertion fails), or the toggles swapped.
  In `internal/web/push_test.go`, `TestPusher_AFlowCardGoesToTheDevicesThatTakeWaiting` (as `TestPusher_AnEscalationGoesToTheDevicesThatTakeWaiting`: three devices `both`, `waitingOnly`, `finishedOnly`; `rig.p.deliver(pushJob{Kind: pushAsks, Session: 1, Title: "t", Body: "flow asks: q"})` reaches `both` and `waitingOnly`) and `TestPusher_AFlowEndedGoesToTheDevicesThatTakeFinished` (the same with `pushFlowEnded`, reaching `both` and `finishedOnly`), and `TestPusher_TheSenderPostsAFlowCardFromAViewsProjection`: `rig.p.apply` with a `core.ViewsChanged{WS: 10, Views: …}` baseline holding no card queues nothing, a second one holding a card queues one job, and the same projection again queues no more. Fails without: `observeFlows` not called from `apply` (nothing is queued), or the kinds missing from `pushAllows` (the devices list is empty).

- [ ] **Step 2: Run them to see them fail**

```bash
CGO_ENABLED=0 go test ./internal/web/ -run 'TestPushWatch_.*Flow|TestPushWatch_AFlowCardPushesOnce|TestPushWatch_AsksBody|TestPushWatch_AnEndedRun|TestPushJob_FlowPushes|TestPushAllows_AsksFollows|TestPusher_AFlow|TestPusher_TheSenderPostsAFlowCard'
```

Expected: the package does not build (`undefined: pushAsks`, `undefined: pushFlowEnded`, `w.observeFlows undefined`), then `FAIL github.com/aidan-bailey/loom/internal/web [build failed]`.

- [ ] **Step 3: Implement** the behaviour above.

- [ ] **Step 4: Run them to see them pass**

```bash
CGO_ENABLED=0 go test ./internal/web/
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(web): push a flow's question and its end" -- internal/web/triggers.go internal/web/triggers_test.go internal/web/push.go internal/web/push_test.go
```

### Task 5.5: Both service workers title the two pushes

**Files:**
- Modify: `internal/web/ui/public/sw.js:76-82`, `internal/web/static/sw.js:81-87` (the `title` fallback in `showPush`)
- Test: `internal/web/triggers_test.go`

**Behaviour.** Where a push's `title` is missing, `showPush` falls back by kind: `waiting` gives `A session needs you`; `asks` now gives `A flow asks you` and `flow_ended` gives `A flow ended`; any other kind `loom`. Both workers get the same words (the new app's `ui/public/sw.js` and the classic app's `static/sw.js`). Their tag stays `session-<id>`, so a flow push replaces an older one of its session. The classic worker is frozen otherwise; this is the one change it takes, because a push is delivered to whichever worker the device registered. The header comment of each names the two kinds.

- [ ] **Step 1: Write the failing test** `TestServiceWorkers_BothTitleAFlowPush` in `internal/web/triggers_test.go`: read `ui/public/sw.js` and `static/sw.js` (paths relative to the package directory, with `os.ReadFile`) and assert each contains `data.kind === "asks"`, `A flow asks you`, `data.kind === "flow_ended"` and `A flow ended`. Fails without: either worker's fallback edited in one file only (the other file's assertions fail), or a word differing between them.

- [ ] **Step 2: Run it to see it fail**

```bash
CGO_ENABLED=0 go test ./internal/web/ -run TestServiceWorkers_BothTitleAFlowPush
```

Expected: `--- FAIL: TestServiceWorkers_BothTitleAFlowPush` with `"…" does not contain "A flow asks you"` for each file.

- [ ] **Step 3: Implement** the two edits, keeping each file's own formatting (the new app's worker is Prettier-formatted: run `pnpm -C internal/web/ui run check`, which lints it).

- [ ] **Step 4: Run it to see it pass**

```bash
bash -c 'CGO_ENABLED=0 go test ./internal/web/ && node --check internal/web/ui/public/sw.js && node --check internal/web/static/sw.js'
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web`, and no output from `node --check`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(web): title a flow's pushes in both service workers" -- internal/web/ui/public/sw.js internal/web/static/sw.js internal/web/triggers_test.go
```

### Task 5.6: The commands `flow.answer` and `flow.resume`

**Files:**
- Create: `internal/web/ui/src/commands/flow.ts`, `internal/web/ui/src/commands/flow.test.ts`
- Modify: `internal/web/ui/src/commands/index.ts` (import `./flow` after `./asks`)

**Behaviour.** Two commands, written as `commands/asks.ts` writes its own (`defineCommand`, `api` from `@/api/request`, `showOutcome` from `@/app/toasts`), in `commands/flow.ts`:
- `flow.answer`, title `Answer`, args `FlowAnswerArgs { session: number; run: string; key: string; answer: string }` (exported). `key(args)` is `${args.run}:${args.key}`, so two cards never hold each other and a second tap on one waits. `when` is `ctx.session !== undefined`. `run` calls `api.flowAnswer(args.session, { run, key, answer })` and hands the outcome to `showOutcome(outcome, "Answer")`. It acts on `args.session`, the session whose board draws the card, never on the route's (`ctx.session`), because the inspector can draw a board beside a middle that shows another session. It has no confirmation sheet and no `palette` mark (its args are picked by a view).
- `flow.resume`, title `Resume`, args `FlowResumeArgs { session: number; run: string }` (exported), `key(args)` is `args.run`, `when` as above, `run` calls `api.flowResume(args.session, { run })` and `showOutcome(outcome, "Resume")`. No confirmation sheet, no `palette` mark.
`index.ts` imports `./flow` so `main.tsx` and a test that draws the card register the commands. A 409 is the daemon's refusal and shows as the toast `showOutcome` already draws; no command reads the daemon's text itself.

- [ ] **Step 1: Write the failing tests** in `internal/web/ui/src/commands/flow.test.ts`, in the shape of `asks.test.ts` (the `testkit` helpers `command`, `context`, `makeSession`, `seed`, `resetFleet`, `spyOnAdd`, `deferred`; `vi.spyOn(api, "flowAnswer")`):
  - `flow.answer sends the run, the key and the answer to the session of its args`: `runCommand` with args `{ session: 6, run: "r1", key: "k1", answer: "stop" }` in a context whose session has id 1 calls `api.flowAnswer(6, { run: "r1", key: "k1", answer: "stop" })` once. Fails without: `run` using `ctx.session.id` (it is called with 1), or a field of the body dropped.
  - `flow.answer toasts a refusal and no more`: the api answering `{ kind: "refused", text: "answer a flow of x: …" }` (use the outcome shape `testkit`'s `noticesOk` and the sibling tests use for a non-ok outcome) shows one error toast with that text and the command does not throw. Fails without: the outcome not handed to `showOutcome`.
  - `flow.answer holds a second tap on the same card, not on another`: with the first call pending (`deferred`), a second `runCommand` with the same run and key sends no request; one with another key sends one. Fails without: `key` missing or built from the run alone or the key alone.
  - `flow.answer is off with no session and while the snapshot is stale`: `commandEnabled` is false for `context(undefined)` and for a stale context, true for a live one with a session. Fails without: `when` removed (the first case is enabled) or the command marked `offline`.
  - `flow.resume sends its run to the session of its args` and `flow.resume holds a second tap on the same run`: the same two checks over `api.flowResume(6, { run: "r1" })`. Fails without: `run` using the route's session, or `key` missing.
  - `neither flow command is listed by the palette`: `command("flow.answer")` and `command("flow.resume")` have no `palette` mark. Fails without: either command given `palette: true` (the palette would run it with no args).

- [ ] **Step 2: Run them to see them fail**

```bash
pnpm -C internal/web/ui exec vitest run src/commands/flow.test.ts
```

Expected: the file fails to load: `Failed to resolve import "./flow"`.

- [ ] **Step 3: Implement** the behaviour above.

- [ ] **Step 4: Run them to see them pass**

```bash
bash -c 'pnpm -C internal/web/ui exec vitest run src/commands && pnpm -C internal/web/ui run check'
```

Expected: the commands' test files pass (including `palette.test.ts`, whose set of ten palette commands is unchanged), then the typecheck and lint pass.

- [ ] **Step 5: Commit**

```bash
git add -N internal/web/ui/src/commands/flow.ts internal/web/ui/src/commands/flow.test.ts
git commit -m "feat(web): the commands that answer and resume a flow" -- internal/web/ui/src/commands/flow.ts internal/web/ui/src/commands/flow.test.ts internal/web/ui/src/commands/index.ts
```

### Task 5.7: The card on the board, the bundle and the docs

**Files:**
- Modify: `internal/web/ui/src/panels/flow/FlowBody.tsx:125-141` (`Question`) and `:461` (its use)
- Modify: `internal/web/ui/src/panels/flow/flow.test.tsx:381-399` (the question box's case)
- Modify: `internal/web/dist/` (rebuilt)
- Modify: `internal/web/README.md:25,28,73-75,111`, `USAGE.md:728-736`, `:800-807`

**Behaviour.** `Question` becomes the card, drawn from `flow.question` (the generated question type of Task 5.1) and the board's `flow.summary.run` and the `id` the Body already takes; it stays in `FlowBody.tsx`, so the lazy `FlowBody` chunk and the first-load budget are untouched. The box keeps its legend, `parked · <kind> · story <story>` (no story part when `story` is empty), and for the `engine-lost` kind `engine lost`. Under it, in order:
- the ask (`question.ask`) when it is not empty, else the text (`question.text`), as `break-words whitespace-pre-wrap` text; when an ask is shown the text follows it, labelled `question`, so the owner can read what the manager was asked;
- the reading (`question.reading`) labelled `the spec says`, and the recommendation (`question.recommend`) labelled `recommended`, each only when not empty;
- the paths (`question.paths`) one per line, each a plain text node, and only when there are any;
- a button per word of `question.words`, in the order given, drawn by `CommandButton` as `flow.answer` with args `{ session: <the Body's sessionId>, run: flow.summary.run, key: question.key, answer: <the word> }` and the word as its `label`; for an `engine-lost` card the one word `resume` is drawn as `flow.resume` with args `{ session, run: flow.summary.run }` instead (the kind decides, never the word);
- when `question.free` is true, a `<textarea>` (16px form text, 44px minimum height written `min-h-[44px]`, the tokens of `app.css`, a label `Your answer`) and a `Send` button, `flow.answer` with the typed text trimmed as `answer`, disabled while the trimmed text is empty or longer than `MAX_MESSAGE_BYTES` UTF-8 bytes (`@/lib/utf8`, as the ask commands count it); the typed text is local state keyed by the card's `key`, so a new question starts with an empty field, and it is cleared when its send's command ran.
The "open manager ›" link goes: there is no manager session to open. No `style` attribute, no HTML from a string, every colour from a token. A board whose `question` is null draws no box.

- [ ] **Step 1: Write the failing tests** in `flow.test.tsx`, replacing the case `the question box: the kind and story, the text, and the way to the manager's conversation` (its link assertion cannot hold) with the cases below, over `show({ flow: board(…) })` and `vi.spyOn(api, "flowAnswer")` / `api.flowResume` (import `api` from `@/api/request`, `userEvent` is already imported):
  - `the question card: the legend, the ask, the question, the reading and the recommendation`: the canned board (Task 5.1's fixture question) shows `parked · blocked-decision · story 3`, the ask's text, the question's text, `the spec says` with its reading and `recommended` with its recommendation; with `story` empty the legend has no story part. Fails without: a field not drawn (its text is missing), or the legend's story part not conditional.
  - `the question card draws the text alone when the manager gave no ask, and no empty labels`: with `ask`, `reading` and `recommend` all `""`, the text shows and neither label does. Fails without: the labels drawn for empty values, or the text missing when there is no ask.
  - `the question card lists its paths and no list for none`: `paths: ["a.go", "b.go"]` shows both texts; `paths: []` shows none of the list's markup (query by its label). Fails without: the paths left out, or an empty list drawn.
  - `a word is a button that answers the question it was drawn for`: `words: ["retry", "stop"]` draws two buttons, in that order; clicking `stop` calls `api.flowAnswer(6, { run: <summary.run>, key: <question.key>, answer: "stop" })` once. Fails without: a button per word missing, the order changed, or the key or the run not sent.
  - `a card that takes text draws a field whose send carries the typed answer`: `free: true`; `Send` is disabled while the field is empty or blank; after typing `  use the kind  `, clicking `Send` calls `api.flowAnswer` with `answer: "use the kind"`; a text over 64 KiB disables `Send`. Fails without: the field missing, the text not trimmed, or the byte limit missing.
  - `a card that takes no text draws no field`: `free: false` has no textbox. Fails without: the field drawn whatever `free` says.
  - `a new question starts with an empty field`: type into the field, re-render with another `question.key`; the field is empty. Fails without: the typed text kept across questions (not keyed by the card).
  - `an engine-lost card offers one resume button that resumes the run`: `kind: "engine-lost"`, `words: ["resume"]`, `free: false`, `paths: ["/logs/7.log"]`: one button `resume`, no textbox, the legend `parked · engine lost` (no story part), and clicking it calls `api.flowResume(6, { run: <summary.run> })` and never `api.flowAnswer`. Fails without: the kind not deciding the command (the click calls `api.flowAnswer`).
  - `no question, no box, and no link to a manager`: `question: null` draws no legend, and the canned board draws no link named `open manager ›`. Fails without: the old link kept.
  The Vitest run also holds the generated-type check of the fixtures (`fixtures.test.ts`).

- [ ] **Step 2: Run them to see them fail**

```bash
pnpm -C internal/web/ui exec vitest run src/panels/flow/flow.test.tsx
```

Expected: the new cases fail (`Unable to find an element with the text: the spec says`, `Unable to find an accessible element with the role "button" and name "stop"`).

- [ ] **Step 3: Implement** the card, then rebuild the bundle with `pnpm -C internal/web/ui run build`, and write the docs:
  - `internal/web/README.md`: line 25 (the `flow.go` row) names the two POST routes `answerFlow` and `resumeFlow` and `flowStateOf`; line 28 (the `push.go`, `triggers.go` row) adds the asks and flow_ended triggers; the group paragraph (line 75) says a session whose view has a flow card is `needs_you` labelled "Flow asks" whatever its status but `Deleting`, whose row keeps its status's group; the push paragraph (line 111) gets two sentences after the escalated one: *asks* goes once per session, run and card key, titled by the session and with the body `flow asks: <the card's ask, else its text, cut to 100 characters>`, under the device's waiting toggle with `Urgency: high`; *flow_ended* goes once for a run an earlier projection saw running or parked that now ended, with the body `<plan title>: <status>`, under the finished toggle with `normal`; both open `/#s/<id>/flow`, and the first projection of a workspace records the cards and live runs and pushes nothing. The flow-routes sentence of the new app's paragraph (line 99's neighbour, where the flow tab is described) says the board's question is the card with its buttons, text field and paths.
  - `USAGE.md`, the flow-tab paragraph (line 728 onward), three edits, each anchored on text that sits on one line of the file (the first phrase runs over a line break, so it is replaced as the two lines it spans, their two-space indent kept):
    - Replace the two lines `  document), the run's open question with a way to the manager's` and `  conversation, a row per story with its steps (dev, gate, review, fix, doc) as` (`USAGE.md:733-734` today) with `  document), the run's open question as a card (the question, the manager's` and `  reading and recommendation, the paths, a button per answer and a text field when the answer is free), a row per story with its steps (dev, gate, review, fix, doc) as`; reflow to the paragraph's width as the file does, keeping every other word of the two lines.
    - Replace the sentence `The flow screens only show.` (one line, `USAGE.md:740` today) with `The board's card is the one flow screen that answers: a button sends a word, the text field sends a typed answer, and an engine-lost card has a resume button; the other flow screens only show.` (reflowed the same way).
    - Between `host's past runs.` and the sentence the previous edit rewrites (both on `USAGE.md:740` today), add a sentence that a session with a flow card is listed under needs-you as `Flow asks` and the phone is pushed once for it and once when a run ends. In the Notifications bullet (line 800 onward), which says each device chooses *waiting*, *finished* or both, add that a flow's question (a flow card) is pushed under *waiting* and a flow run's end under *finished*, and that both open the session's flow board.

- [ ] **Step 4: Run them to see them pass**

```bash
bash -c 'CGO_ENABLED=0 go test ./internal/web/ && pnpm -C internal/web/ui install --frozen-lockfile && pnpm -C internal/web/ui run check && pnpm -C internal/web/ui run dist:check'
```

Expected: `ok  github.com/aidan-bailey/loom/internal/web` (including `TestDist_FirstLoadIsWithinBudget` and `TestDist_LazyViewsAreChunksOfTheirOwn`), the typecheck, lint and Vitest pass, and `dist:check` reports the bundle fresh. Then render the board once outside the worktree: `go run ./tools/webshot -app next -screens flow -out <a directory outside the worktree>` and look at the card.

- [ ] **Step 5: Commit**

```bash
git add -N internal/web/dist
git commit -m "feat(web): the flow board's question is a card the owner answers" -- internal/web/ui/src/panels/flow/FlowBody.tsx internal/web/ui/src/panels/flow/flow.test.tsx internal/web/dist internal/web/README.md USAGE.md
```

## Story 6: The TUI's answer overlay

- **Developer:** intermediate-dev
- **Files:** `app/state_flow_card.go`, `app/state_flow_card_test.go`, `app/app.go`, `app/requests.go`, `app/overlay_host.go`, `app/app_scripts.go`, `app/migration_parity_test.go`, `script/intent.go`, `script/api_actions.go`, `script/api_actions_test.go`, `ui/overlay/flowCardOverlay.go`, `ui/overlay/flowCardOverlay_test.go`, `script/defaults.lua`, `script/README.md`, `docs/specs/scripting.md`, `app/README.md`, `ui/README.md`, `USAGE.md`
- **Interfaces:** exposes the action `answer_flow_card` and its key; uses Story 4's `FlowCard`, `FlowSummary.Card`, `FlowCardEngineLost`, `Core.AnswerFlow` and `Core.ResumeFlow`
- **Verify:** `CGO_ENABLED=0 go test ./app/ ./ui/... ./script/`
- **Review:** deep
- **Form:** full

A session with a card already shows as needing the owner through `NeedsYou`; this story adds the way to answer it there. The overlay (`ui/overlay/flowCardOverlay.go`) draws a copy of the card (the ask, else the text; the reading; the recommendation; the paths) and takes a listed word by its number key or, when the kind takes text, a typed answer (`Tab` switches between the two when a card takes both). `app/state_flow_card.go` opens it from the new action `cs.actions.answer_flow_card()` on the selected session's first card, sends `AnswerFlow` (`ResumeFlow` for an `engine-lost` card) with a `ReqID`, holds the overlay until the Reply, and shows a failure's text in the overlay and as a notice while leaving it open. The run, key and session are copied into `home.flowCard` when the overlay opens, so the answer names what the owner saw whatever the selection or the card does meanwhile, and the overlay holds no model object. The new state follows the modal-state checklist (`handleKeyPress`, `handleMenuHighlighting`, `View()`, a burst test and a draw test), and `A` stays off `overviewKeyAllowed` and `offlineKeyAllowed`. The code holds none of the profile block's landmine markers.

### Task 6.1: The overlay

**Files:**
- Create: `ui/overlay/flowCardOverlay.go`
- Create: `ui/overlay/flowCardOverlay_test.go`

- [ ] **Step 1: Write the failing test**

Create `ui/overlay/flowCardOverlay_test.go`. It reuses `capsKey` from `workCapsOverlay_test.go` (same package) for the named keys and single characters.

```go
package overlay

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
)

func flowCardWords(words ...string) *FlowCardOverlay {
	return NewFlowCardOverlay(FlowCardView{Kind: "commit-failed", Ask: "the hook refused the spec commit", Words: words})
}

func flowCardText() *FlowCardOverlay {
	return NewFlowCardOverlay(FlowCardView{Kind: "needs-context", Text: "which store holds it?", FreeText: true})
}

// typeFlowCard types s, a space as the space key.
func typeFlowCard(o *FlowCardOverlay, s string) {
	for _, r := range s {
		if r == ' ' {
			o.HandleKeyPress(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			continue
		}
		o.HandleKeyPress(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func renderFlowCard(o *FlowCardOverlay) string { return ansi.Strip(o.Render()) }

func TestFlowCardOverlay_ANumberKeyAnswersWithItsWord(t *testing.T) {
	o := flowCardWords("retry", "stop")

	closed, answer, submit := o.HandleKeyPress(capsKey("2"))
	assert.False(t, closed)
	assert.True(t, submit)
	assert.Equal(t, "stop", answer)

	_, answer, submit = o.HandleKeyPress(capsKey("1"))
	assert.True(t, submit)
	assert.Equal(t, "retry", answer)

	for _, k := range []string{"3", "0", "x", "enter"} {
		_, _, submit = o.HandleKeyPress(capsKey(k))
		assert.False(t, submit, "%q is no listed word", k)
	}
}

func TestFlowCardOverlay_ATextCardSendsTheTrimmedText(t *testing.T) {
	o := flowCardText()
	_, _, submit := o.HandleKeyPress(capsKey("enter"))
	assert.False(t, submit, "nothing typed, nothing to send")

	typeFlowCard(o, "  use the 2nd store ")
	closed, answer, submit := o.HandleKeyPress(capsKey("enter"))
	assert.False(t, closed)
	assert.True(t, submit)
	assert.Equal(t, "use the 2nd store", answer, "digits are text on a card with no words, and the answer is trimmed")

	blank := flowCardText()
	typeFlowCard(blank, "   ")
	_, _, submit = blank.HandleKeyPress(capsKey("enter"))
	assert.False(t, submit, "spaces alone are no answer")

	cleared := flowCardText()
	typeFlowCard(cleared, "abc")
	cleared.HandleKeyPress(capsKey("backspace"))
	typeFlowCard(cleared, "x")
	_, answer, _ = cleared.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, "abx", answer)
	cleared.HandleKeyPress(capsKey("ctrl+u"))
	_, _, submit = cleared.HandleKeyPress(capsKey("enter"))
	assert.False(t, submit, "ctrl+u empties the field")
}

func TestFlowCardOverlay_ACardWithBothNeedsTabToType(t *testing.T) {
	both := func() *FlowCardOverlay {
		return NewFlowCardOverlay(FlowCardView{Kind: "agent-failed", Text: "it failed", Words: []string{"retry", "stop"}, FreeText: true})
	}

	pick := both()
	_, answer, submit := pick.HandleKeyPress(capsKey("1"))
	assert.True(t, submit, "it starts on the words")
	assert.Equal(t, "retry", answer)

	typed := both()
	typed.HandleKeyPress(capsKey("tab"))
	typeFlowCard(typed, "1x")
	_, answer, submit = typed.HandleKeyPress(capsKey("enter"))
	assert.True(t, submit)
	assert.Equal(t, "1x", answer, "after tab a digit is text")

	back := both()
	back.HandleKeyPress(capsKey("tab"))
	back.HandleKeyPress(capsKey("tab"))
	_, answer, submit = back.HandleKeyPress(capsKey("2"))
	assert.True(t, submit)
	assert.Equal(t, "stop", answer, "a second tab returns to the words")

	wordsOnly := flowCardWords("retry", "stop")
	wordsOnly.HandleKeyPress(capsKey("tab"))
	_, answer, submit = wordsOnly.HandleKeyPress(capsKey("1"))
	assert.True(t, submit, "tab does nothing on a card that takes no text")
	assert.Equal(t, "retry", answer)
}

func TestFlowCardOverlay_SendingHoldsTheKeysButEscClosesIt(t *testing.T) {
	o := flowCardWords("retry", "stop")
	o.SetSending(true)
	_, _, submit := o.HandleKeyPress(capsKey("1"))
	assert.False(t, submit, "a sent answer is not sent twice")
	assert.Contains(t, renderFlowCard(o), "sending")

	closed, _, _ := o.HandleKeyPress(capsKey("esc"))
	assert.True(t, closed)
	closed, _, _ = o.HandleKeyPress(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	assert.True(t, closed, "ctrl+c closes it too")

	o.SetError("answer refused: the question moved on")
	assert.Contains(t, renderFlowCard(o), "the question moved on")
	assert.NotContains(t, renderFlowCard(o), "sending")
	_, answer, submit := o.HandleKeyPress(capsKey("1"))
	assert.True(t, submit, "a refusal ends the hold: the owner can answer again")
	assert.Equal(t, "retry", answer)
}

func TestFlowCardOverlay_AnEditClearsTheError(t *testing.T) {
	o := flowCardText()
	o.SetError("refused for a reason")
	assert.Contains(t, renderFlowCard(o), "refused for a reason")
	typeFlowCard(o, "a")
	assert.NotContains(t, renderFlowCard(o), "refused for a reason")
}

func TestFlowCardOverlay_ShowsTheAskInPlaceOfTheText(t *testing.T) {
	with := NewFlowCardOverlay(FlowCardView{Kind: "needs-context", Text: "the raw question", Ask: "Which store holds it?", Words: []string{"stop"}})
	out := renderFlowCard(with)
	assert.Contains(t, out, "Which store holds it?")
	assert.NotContains(t, out, "the raw question")

	without := NewFlowCardOverlay(FlowCardView{Kind: "gate-failure", Text: "the gate failed on story 3", Words: []string{"retry"}})
	assert.Contains(t, renderFlowCard(without), "the gate failed on story 3")
}

func TestFlowCardOverlay_ShowsTheCardsParts(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{
		Session: "plan-work", Run: "r-1", Kind: "needs-context", Story: "s3", Text: "which store?",
		Reading: "the spec names two stores", Recommend: "use the second", Paths: []string{"/w/spec.md", "/w/plan.md"},
		Words: []string{"retry", "stop"}, FreeText: true,
	})
	out := renderFlowCard(o)
	for _, want := range []string{
		"needs-context", "plan-work", "r-1", "s3",
		"the spec names two stores", "use the second", "/w/spec.md", "/w/plan.md",
		"1  retry", "2  stop", "> ", "tab type an answer",
	} {
		assert.Contains(t, out, want)
	}

	bare := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "usage-limit", Text: "wait", Words: []string{"wait"}}))
	assert.NotContains(t, bare, "The spec says")
	assert.NotContains(t, bare, "The manager recommends")
	assert.NotContains(t, bare, "Paths")
	assert.NotContains(t, bare, "> ", "no text field on a card that takes no text")
}

func TestFlowCardOverlay_BoundsWhatItDraws(t *testing.T) {
	long := NewFlowCardOverlay(FlowCardView{Kind: "design-finding", Text: strings.Repeat("word ", 400), Words: []string{"stop"}})
	out := renderFlowCard(long)
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "word") {
			n++
		}
	}
	assert.LessOrEqual(t, n, flowCardTextLines, "a long text is cut")
	assert.Contains(t, out, "…")

	paths := make([]string, 9)
	for i := range paths {
		paths[i] = "/logs/p" + string(rune('1'+i)) + ".log"
	}
	many := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths}))
	assert.Contains(t, many, "/logs/p6.log")
	assert.NotContains(t, many, "/logs/p7.log")
	assert.Contains(t, many, "+3 more")

	exact := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths[:6]}))
	assert.Contains(t, exact, "/logs/p6.log")
	assert.NotContains(t, exact, "more", "six paths all fit")
}

func TestFlowCardOverlay_FitsItsWidth(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{Kind: "design-finding", Text: strings.Repeat("word ", 100), Paths: []string{"/" + strings.Repeat("deep/", 30) + "file"}, Words: []string{"stop"}})
	o.SetSize(60, 40)
	for _, l := range strings.Split(o.View(), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(l), 60, l)
	}
}

func TestFlowCardOverlay_CleansWhatAnAgentWrote(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "good\rBAD", Recommend: "ok\x07done", Words: []string{"stop"}})
	out := renderFlowCard(o)
	assert.Contains(t, out, "good BAD")
	assert.Contains(t, out, "ok done")
	assert.NotContains(t, out, "\r")
	assert.NotContains(t, out, "\x07")
}

func TestNewFlowCardOverlay_CopiesTheCard(t *testing.T) {
	paths := []string{"/a/log"}
	words := []string{"retry"}
	o := NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths, Words: words})
	paths[0], words[0] = "/changed", "changed"

	out := renderFlowCard(o)
	assert.Contains(t, out, "/a/log")
	assert.Contains(t, out, "1  retry")
	assert.NotContains(t, out, "changed")
	_, answer, _ := o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, "retry", answer)
}
```

Fails without: TestFlowCardOverlay_ANumberKeyAnswersWithItsWord: the word looked up at `n` instead of `n-1` (the first assertion gets the wrong word) or the range test dropped (`3` and `0` submit). TestFlowCardOverlay_ATextCardSendsTheTrimmedText: `strings.TrimSpace` dropped (the answer keeps its spaces), the blank-answer guard dropped (the spaces submit), digits routed to word picks while typing (`2nd` is lost), `ctrl+u` or `backspace` unhandled. TestFlowCardOverlay_ACardWithBothNeedsTabToType: `tab` not toggling (the typed `1x` answers `retry` at once), the toggle also working on a words-only card (`tab` then `1` no longer submits), or the card starting in text mode. TestFlowCardOverlay_SendingHoldsTheKeysButEscClosesIt: the `sending` check dropped (the first `1` submits), `esc` or `ctrl+c` ignored while sending, `SetError` leaving `sending` set (the last `1` does not submit). TestFlowCardOverlay_AnEditClearsTheError: `o.err = ""` dropped from the append branch. TestFlowCardOverlay_ShowsTheAskInPlaceOfTheText: the render always drawing `Text`, or never `Ask`. TestFlowCardOverlay_ShowsTheCardsParts: any section dropped from `Render` (the missing string), or a label drawn for an empty part (the `bare` assertions). TestFlowCardOverlay_BoundsWhatItDraws: `clipLines` not applied (more than `flowCardTextLines` lines), the path cap dropped (`p7` shows), or the cap off by one (`exact` shows "more"). TestFlowCardOverlay_FitsItsWidth: `Width(max(o.width, 50))` replaced by `Width(max(o.width, 50) + 6)`, or the paragraph width not reduced by the frame. TestFlowCardOverlay_CleansWhatAnAgentWrote: `ui.CleanText` dropped from the text or the recommendation. TestNewFlowCardOverlay_CopiesTheCard: the `slices.Clone` calls dropped from the constructor.

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./ui/overlay/ -run 'FlowCard'`

Expected: the build fails with `undefined: FlowCardOverlay`, `undefined: FlowCardView`, `undefined: NewFlowCardOverlay` and `undefined: flowCardTextLines`, then `FAIL github.com/aidan-bailey/loom/ui/overlay [build failed]`.

- [ ] **Step 3: Implement**

Create `ui/overlay/flowCardOverlay.go`:

```go
package overlay

import (
	"fmt"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/ui"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	// flowCardTextLines is how many lines the card draws of the question: it
	// can be a paragraph, and an overlay taller than the screen is cut at
	// both ends.
	flowCardTextLines = 10
	// flowCardNoteLines is the same for the reading and the recommendation,
	// which the manager writes as one line each.
	flowCardNoteLines = 4
	// flowCardPathLines is how many paths the card lists before "+N more".
	flowCardPathLines = 6
)

// FlowCardView is the question a FlowCardOverlay shows, copied from the
// daemon's card (core.FlowCard) when the overlay opens: ui/overlay imports no
// core, and a copy cannot change under the person reading it.
type FlowCardView struct {
	// Session is the title of the session the card is on, Run the name of
	// its run.
	Session, Run string
	// Kind is the question's kind, Story the story it concerns ("" for none).
	Kind, Story string
	// Text is the question as the engine asked it; Ask, Reading and
	// Recommend are the manager's wording of it, each "" when it gave none.
	Text, Ask, Reading, Recommend string
	// Paths are the files the question points at.
	Paths []string
	// Words are the answers the kind takes as listed words, numbered from 1
	// on the card; FreeText says it also takes a typed answer.
	Words []string
	// FreeText says the kind takes a typed answer.
	FreeText bool
}

// FlowCardOverlay is the TUI's answer form for a flow's question: the card's
// parts, a numbered list of its words and, for a kind that takes text, a
// field. It owns no request: HandleKeyPress reports an answer to send (a
// word, or the typed text), and the caller sends it and reports the model's
// reply (SetSending, SetError, or closing the form).
type FlowCardOverlay struct {
	card FlowCardView
	// text is the typed answer; typing says the keys go to it rather than to
	// the word list.
	text   []rune
	typing bool
	// sending marks an answer sent and unanswered; err is the refusal shown
	// in place of the hints.
	sending bool
	err     string
	width   int
}

var _ Overlay = (*FlowCardOverlay)(nil)

// NewFlowCardOverlay opens the form on a copy of c. A card that takes only
// text starts in the field; one that lists words starts on them, and `tab`
// moves to the field when it takes text too.
func NewFlowCardOverlay(c FlowCardView) *FlowCardOverlay {
	c.Paths = slices.Clone(c.Paths)
	c.Words = slices.Clone(c.Words)
	return &FlowCardOverlay{card: c, typing: c.FreeText && len(c.Words) == 0, width: 70}
}

// SetSending marks an answer as sent and unanswered: the form holds its
// state and ignores every key but the one that closes it.
func (o *FlowCardOverlay) SetSending(sending bool) { o.sending = sending }

// SetError shows the model's refusal in the form and ends the hold, so the
// owner can answer again. The next edit clears it.
func (o *FlowCardOverlay) SetError(msg string) {
	o.err = msg
	o.sending = false
}

// HandleKeyPress processes one key press. closed reports that the form
// should be dismissed (esc or ctrl+c, which also work while an answer is in
// flight); submit reports an answer to send, which is answer: a listed word,
// or the typed text with its outer spaces cut.
func (o *FlowCardOverlay) HandleKeyPress(msg tea.KeyPressMsg) (closed bool, answer string, submit bool) {
	key := msg.String()
	if key == "esc" || key == "ctrl+c" {
		return true, "", false
	}
	if o.sending {
		return false, "", false
	}
	if key == "tab" {
		if o.card.FreeText && len(o.card.Words) > 0 {
			o.typing = !o.typing
			o.err = ""
		}
		return false, "", false
	}
	if !o.typing {
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if n := int(key[0] - '1'); n < len(o.card.Words) {
				o.err = ""
				return false, o.card.Words[n], true
			}
		}
		return false, "", false
	}
	switch key {
	case "enter":
		if a := strings.TrimSpace(string(o.text)); a != "" {
			o.err = ""
			return false, a, true
		}
	case "backspace":
		if n := len(o.text); n > 0 {
			o.text = o.text[:n-1]
		}
		o.err = ""
	case "ctrl+u":
		o.text = nil
		o.err = ""
	default:
		if msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
			o.text = append(o.text, []rune(msg.Text)...)
			o.err = ""
		}
	}
	return false, "", false
}

// HandleKey satisfies the Overlay interface. The app calls HandleKeyPress,
// for the answer.
func (o *FlowCardOverlay) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	closed, _, _ := o.HandleKeyPress(msg)
	return closed, nil
}

// SetSize satisfies the Overlay interface; the form uses the width.
func (o *FlowCardOverlay) SetSize(width, _ int) { o.width = width }

// View satisfies the Overlay interface.
func (o *FlowCardOverlay) View() string { return o.Render() }

var flowCardTitleStyle, flowCardLabelStyle, flowCardNormalStyle, flowCardHintStyle, flowCardErrStyle lipgloss.Style

func init() { ui.RegisterThemeHook(rebuildFlowCardStyles) }

func rebuildFlowCardStyles() {
	flowCardTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Accent)
	flowCardLabelStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Text)
	flowCardNormalStyle = lipgloss.NewStyle().Foreground(ui.Text)
	flowCardHintStyle = lipgloss.NewStyle().Foreground(ui.Faint)
	flowCardErrStyle = lipgloss.NewStyle().Foreground(ui.ErrorColor)
}

// clipLines keeps the first n lines of s, the last of them an ellipsis when
// s had more.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n-1], "\n") + "\n…"
}

// Render draws the form.
func (o *FlowCardOverlay) Render() string {
	// The box is o.width wide with its border (lipgloss v2), and its padding
	// takes two columns each side.
	inner := max(o.width, 50) - 6
	para := lipgloss.NewStyle().Width(inner)
	text := func(s string, lines int) string {
		return flowCardNormalStyle.Render(clipLines(para.Render(ui.CleanText(s)), lines)) + "\n"
	}

	var b strings.Builder
	b.WriteString(flowCardTitleStyle.Render("Flow question · "+ui.CleanText(o.card.Kind)) + "\n")
	var where []string
	for _, p := range []string{o.card.Session, o.card.Run, o.card.Story} {
		if p != "" {
			where = append(where, ui.CleanText(p))
		}
	}
	if len(where) > 0 {
		b.WriteString(flowCardHintStyle.Render(para.Render(strings.Join(where, " · "))) + "\n")
	}
	b.WriteString("\n")

	main := o.card.Ask
	if main == "" {
		main = o.card.Text
	}
	b.WriteString(text(main, flowCardTextLines))
	for _, s := range []struct{ label, text string }{{"The spec says", o.card.Reading}, {"The manager recommends", o.card.Recommend}} {
		if s.text != "" {
			b.WriteString("\n" + flowCardLabelStyle.Render(s.label) + "\n")
			b.WriteString(text(s.text, flowCardNoteLines))
		}
	}
	if len(o.card.Paths) > 0 {
		b.WriteString("\n" + flowCardLabelStyle.Render("Paths") + "\n")
		for i, p := range o.card.Paths {
			if i == flowCardPathLines {
				b.WriteString(flowCardHintStyle.Render(fmt.Sprintf("+%d more", len(o.card.Paths)-flowCardPathLines)) + "\n")
				break
			}
			b.WriteString(text(p, 2))
		}
	}

	if len(o.card.Words) > 0 || o.card.FreeText {
		b.WriteString("\n")
	}
	for i, w := range o.card.Words {
		style := flowCardNormalStyle
		if o.typing {
			style = flowCardHintStyle
		}
		b.WriteString(style.Render(fmt.Sprintf("  %d  %s", i+1, ui.CleanText(w))) + "\n")
	}
	if o.card.FreeText {
		line, style := "> "+ui.CleanText(string(o.text)), flowCardHintStyle
		if o.typing {
			line, style = line+"_", flowCardNormalStyle
		}
		b.WriteString(style.Render(para.Render(line)) + "\n")
	}

	b.WriteString("\n")
	switch {
	case o.sending:
		b.WriteString(flowCardHintStyle.Render("sending…"))
	case o.err != "":
		b.WriteString(flowCardErrStyle.Render(para.Render(ui.CleanText(o.err))))
	default:
		b.WriteString(flowCardHintStyle.Render(para.Render(o.hints())))
	}
	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.Accent).
		Padding(1, 2).
		Width(max(o.width, 50))
	return border.Render(b.String())
}

// hints is the footer's key help for the form as it stands.
func (o *FlowCardOverlay) hints() string {
	var h []string
	switch {
	case o.typing:
		h = append(h, "enter send")
	case len(o.card.Words) == 1:
		h = append(h, "1 answer")
	case len(o.card.Words) > 1:
		h = append(h, fmt.Sprintf("1-%d answer", len(o.card.Words)))
	}
	if o.card.FreeText && len(o.card.Words) > 0 {
		if o.typing {
			h = append(h, "tab pick a word")
		} else {
			h = append(h, "tab type an answer")
		}
	}
	return strings.Join(append(h, "esc close"), " · ")
}
```

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./ui/overlay/ -run 'FlowCard'`

Expected: `ok  	github.com/aidan-bailey/loom/ui/overlay`.

- [ ] **Step 5: Commit**

```bash
git add -N ui/overlay/flowCardOverlay.go ui/overlay/flowCardOverlay_test.go
git commit -m "feat(ui): add the flow question card overlay" -- ui/overlay/flowCardOverlay.go ui/overlay/flowCardOverlay_test.go
```

### Task 6.2: The state, its request and its reply

**Files:**
- Create: `app/state_flow_card.go`
- Create: `app/state_flow_card_test.go`
- Modify: `app/app.go` (the `state` constants, the `home` struct beside `pendingConfirmation`, `handleMenuHighlighting`, `handleKeyPress`, `View()`)
- Modify: `app/requests.go` (`pendingReq`, `handleReply`)
- Modify: `app/overlay_host.go` (`overlayKind`, an accessor)

`runAnswerFlowCard`, which opens the overlay, is called by Task 6.3's intent case; until then only the tests call it.

- [ ] **Step 1: Write the failing test**

Create `app/state_flow_card_test.go`. `flowWatch` is a home's Core that records the two requests and patches a card onto a chosen row of the views the model publishes (`Views`), so the selection, the opener and the key path run on real rows: nothing else puts a card on a row of the test model.

```go
package app

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flowWatch is a home's Core that records the flow card's requests instead of
// sending them, and shows a card on the rows patch names.
type flowWatch struct {
	core.Core
	patch   map[core.InstanceID]func(*core.InstanceView)
	answers []flowAnswerCall
	resumes []flowResumeCall
	reqs    []core.ReqID
}

type flowAnswerCall struct {
	id               core.InstanceID
	run, key, answer string
}

type flowResumeCall struct {
	id  core.InstanceID
	run string
}

// watchFlow puts a flowWatch between m and its model.
func watchFlow(t *testing.T, m *home) *flowWatch {
	t.Helper()
	w := &flowWatch{Core: m.core, patch: map[core.InstanceID]func(*core.InstanceView){}}
	testStacks.Store(core.Core(w), stackOf(m))
	t.Cleanup(func() { testStacks.Delete(core.Core(w)) })
	m.core = w
	return w
}

func (w *flowWatch) Views(id core.WorkspaceID) []core.InstanceView {
	vs := slices.Clone(w.Core.Views(id))
	for i := range vs {
		if p := w.patch[vs[i].ID]; p != nil {
			p(&vs[i])
		}
	}
	return vs
}

func (w *flowWatch) AnswerFlow(id core.InstanceID, run, key, answer string, req core.ReqID) {
	w.answers = append(w.answers, flowAnswerCall{id: id, run: run, key: key, answer: answer})
	w.reqs = append(w.reqs, req)
}

func (w *flowWatch) ResumeFlow(id core.InstanceID, run string, req core.ReqID) {
	w.resumes = append(w.resumes, flowResumeCall{id: id, run: run})
	w.reqs = append(w.reqs, req)
}

// setCard shows c on the row id as a started, running session's only flow.
func (w *flowWatch) setCard(id core.InstanceID, c *core.FlowCard) {
	w.patch[id] = func(v *core.InstanceView) {
		v.Started, v.Status = true, session.Running
		v.Flows = []core.FlowSummary{{Card: c}}
	}
}

func wordsCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "q1", Kind: "commit-failed", Ask: "the hook refused the spec commit", Words: []string{"retry", "stop"}}
}

func textCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "q1", Kind: "needs-context", Text: "which store holds it?", FreeText: true}
}

func lostCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "engine:7", Kind: core.FlowCardEngineLost, Text: "the engine job failed", Paths: []string{"/logs/7.log"}, Words: []string{"resume"}}
}

// flowHome is a home with one session, selected, showing card c.
func flowHome(t *testing.T, c core.FlowCard) (*home, *flowWatch, *session.Instance) {
	t.Helper()
	m := newTestHome(t)
	m.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 120, Height: 40})
	inst := mustAddInstance(t, m, "plan-work")
	w := watchFlow(t, m)
	w.setCard(idOf(m, inst), &c)
	selectIn(m, m.list, inst)
	return m, w, inst
}

func pressFlowCard(t *testing.T, m *home, key string) {
	t.Helper()
	handleStateFlowCardKey(m, keyFor(t, key))
}

func typeFlowCard(m *home, s string) {
	for _, r := range s {
		handleStateFlowCardKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestFlowCardOf(t *testing.T) {
	first := &core.FlowCard{Run: "r-1", Key: "a"}
	second := &core.FlowCard{Run: "r-2", Key: "b"}
	row := func(mod func(*core.InstanceView)) *core.InstanceView {
		v := &core.InstanceView{ID: 7, Started: true, Status: session.Running, Flows: []core.FlowSummary{{}, {Card: first}, {Card: second}}}
		if mod != nil {
			mod(v)
		}
		return v
	}
	cases := []struct {
		name string
		v    *core.InstanceView
		want *core.FlowCard
	}{
		{"no row", nil, nil},
		{"the first flow that has a card", row(nil), first},
		{"a paused session still answers", row(func(v *core.InstanceView) { v.Status = session.Paused }), first},
		{"no flows", row(func(v *core.InstanceView) { v.Flows = nil }), nil},
		{"flows without a card", row(func(v *core.InstanceView) { v.Flows = []core.FlowSummary{{}} }), nil},
		{"a draft row", row(func(v *core.InstanceView) { v.ID = 0 }), nil},
		{"a workspace terminal", row(func(v *core.InstanceView) { v.IsWorkspaceTerminal = true }), nil},
		{"a session not started", row(func(v *core.InstanceView) { v.Started = false }), nil},
		{"a recoverable orphan", row(func(v *core.InstanceView) { v.Status = session.Recoverable }), nil},
		{"a session loading", row(func(v *core.InstanceView) { v.Status = session.Loading }), nil},
		{"a session being deleted", row(func(v *core.InstanceView) { v.Status = session.Deleting }), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, flowCardOf(tc.v))
		})
	}
}

func TestAnswerFlowCard_WithNoCardShowsTheNotice(t *testing.T) {
	m := newTestHome(t)
	inst := mustAddInstance(t, m, "a")
	selectIn(m, m.list, inst)

	runAnswerFlowCard(m)
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Contains(t, m.errBox.String(), "no flow question on this session")
}

func TestAnswerFlowCard_WithNoSessionSaysSo(t *testing.T) {
	m := newTestHome(t)
	runAnswerFlowCard(m)
	assert.Equal(t, stateDefault, m.state)
	assert.Contains(t, m.errBox.String(), "no session selected")
}

func TestAnswerFlowCard_OpensTheSelectedSessionsCard(t *testing.T) {
	c := textCard()
	c.Ask, c.Reading, c.Recommend, c.Paths = "Which store holds it?", "the spec names two stores", "use the second", []string{"/w/spec.md"}
	m, _, inst := flowHome(t, c)

	runAnswerFlowCard(m)
	require.Equal(t, stateFlowCard, m.state)
	require.NotNil(t, m.flowCardOverlay())
	assert.Equal(t, overlayFlowCard, m.activeOverlayKind)
	assert.Equal(t, flowCardTarget{id: idOf(m, inst), run: "r-1", key: "q1", kind: "needs-context"}, m.flowCard)
	out := ansi.Strip(m.flowCardOverlay().Render())
	for _, want := range []string{"Which store holds it?", "the spec names two stores", "use the second", "/w/spec.md", "plan-work", "r-1"} {
		assert.Contains(t, out, want)
	}
}

func TestFlowCard_AWordAnswersTheCardItWasOpenedOn(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)

	pressFlowCard(t, m, "2")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m, inst), run: "r-1", key: "q1", answer: "stop"}}, w.answers)
	assert.Empty(t, w.resumes)
	require.Len(t, w.reqs, 1)
	assert.NotZero(t, w.reqs[0], "a request with no ReqID shows its refusal nowhere")
	assert.Equal(t, stateFlowCard, m.state, "the overlay waits for the Reply")
	assert.Contains(t, ansi.Strip(m.flowCardOverlay().Render()), "sending")

	pressFlowCard(t, m, "1")
	assert.Len(t, w.answers, 1, "an answer in flight is not sent twice")
}

func TestFlowCard_TypedTextIsTheAnswer(t *testing.T) {
	m, w, inst := flowHome(t, textCard())
	runAnswerFlowCard(m)

	typeFlowCard(m, "use the 2nd store")
	assert.Empty(t, w.answers, "typing sends nothing")
	pressFlowCard(t, m, "enter")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m, inst), run: "r-1", key: "q1", answer: "use the 2nd store"}}, w.answers)
}

func TestFlowCard_AnEngineLostCardResumesTheRun(t *testing.T) {
	m, w, inst := flowHome(t, lostCard())
	runAnswerFlowCard(m)

	pressFlowCard(t, m, "1")
	assert.Equal(t, []flowResumeCall{{id: idOf(m, inst), run: "r-1"}}, w.resumes)
	assert.Empty(t, w.answers, "a lost engine has no answer to send")
	require.Len(t, w.reqs, 1)
	assert.NotZero(t, w.reqs[0])
}

func TestFlowCard_TheAnswerNamesTheRunAndKeyItWasOpenedOn(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	opened := idOf(m, inst)

	// The row's card moves on to another question, and the selection to
	// another session with a card of its own, while the overlay is open.
	other := mustAddInstance(t, m, "b")
	w.setCard(idOf(m, other), &core.FlowCard{Run: "r-9", Key: "q9", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	w.setCard(opened, &core.FlowCard{Run: "r-1", Key: "q2", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	selectIn(m, m.list, other)

	pressFlowCard(t, m, "1")
	assert.Equal(t, []flowAnswerCall{{id: opened, run: "r-1", key: "q1", answer: "retry"}}, w.answers)
}

func TestFlowCardReply_ARefusalStaysInTheOverlay(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	refusal := errors.New("r-1's open question is q2, not q1; nothing was answered")
	m.handleReply(core.Reply{Req: w.reqs[0], Err: refusal})

	assert.Equal(t, stateFlowCard, m.state, "the overlay stays open")
	require.NotNil(t, m.flowCardOverlay())
	assert.Contains(t, ansi.Strip(m.flowCardOverlay().Render()), "nothing was answered")
	assert.Contains(t, m.errBox.String(), "nothing was answered", "and the daemon's text is a notice")
	assert.NotContains(t, ansi.Strip(m.flowCardOverlay().Render()), "press A again", "the row still shows this question, so it is no news")

	pressFlowCard(t, m, "2")
	require.Len(t, w.answers, 2, "the owner can answer again")
	assert.Equal(t, "stop", w.answers[1].answer)
}

func TestFlowCardReply_ARefusalAfterTheQuestionMovedOnSaysSo(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	// The run moves on to q2 while the answer to q1 is in flight.
	w.setCard(idOf(m, inst), &core.FlowCard{Run: "r-1", Key: "q2", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	m.syncViews()
	m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("r-1's open question is q2, not q1; nothing was answered")})

	assert.Equal(t, stateFlowCard, m.state, "the overlay stays open")
	out := ansi.Strip(m.flowCardOverlay().Render())
	assert.Contains(t, out, "nothing was answered")
	assert.Contains(t, out, "the question changed: close this and press A again")
}

func TestFlowCardReply_SuccessClosesTheOverlay(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	m.handleReply(core.Reply{Req: w.reqs[0]})
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Equal(t, flowCardTarget{}, m.flowCard)
	assert.Contains(t, m.errBox.String(), "answered r-1")

	m2, w2, _ := flowHome(t, lostCard())
	runAnswerFlowCard(m2)
	pressFlowCard(t, m2, "1")
	m2.handleReply(core.Reply{Req: w2.reqs[0]})
	assert.Contains(t, m2.errBox.String(), "resumed r-1")
}

func TestFlowCardReply_ALateReplyLeavesAnotherOverlayAlone(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	first := w.reqs[0]
	pressFlowCard(t, m, "esc")
	require.Equal(t, stateDefault, m.state)

	runAnswerFlowCard(m)
	reopened := m.flowCardOverlay()
	require.NotNil(t, reopened)

	m.handleReply(core.Reply{Req: first})
	assert.Equal(t, stateFlowCard, m.state, "the first overlay's Reply does not close the second")
	assert.Same(t, reopened, m.flowCardOverlay())
	assert.Contains(t, m.errBox.String(), "answered r-1", "but its success is still said")
}

func TestFlowCardReply_AFailureAfterTheOverlayClosedIsStillShown(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	pressFlowCard(t, m, "esc")

	m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("answer a flow of a: the session has no worktree to read its flows from")})
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Contains(t, m.errBox.String(), "the session has no worktree")
}

func TestFlowCard_EscClosesIt(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "esc")
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Equal(t, flowCardTarget{}, m.flowCard)
	assert.Empty(t, w.answers)
}

// TestHandleKeyPress_FlowCardTypingBurstNotScrambled: "t" is a registered
// global key, so a fast burst typed into the card's field used to be
// reordered ("toy" typed as "oyt") by handleMenuHighlighting's deferred
// replay, unless the state is on its exclusion list; the burst also proves
// handleKeyPress routes the keys to the card, not the default keymap.
func TestHandleKeyPress_FlowCardTypingBurstNotScrambled(t *testing.T) {
	m, w, _ := flowHome(t, textCard())
	runAnswerFlowCard(m)

	typeBurstThroughHandleKeyPress(t, m, "toy")

	out := ansi.Strip(m.flowCardOverlay().Render())
	assert.Contains(t, out, "> toy_", "a fast burst must type in order")
	assert.NotContains(t, out, "oyt")
	assert.Equal(t, stateFlowCard, m.state)
	assert.Empty(t, w.answers, "typing must not itself answer")
}

func TestView_DrawsTheFlowCard(t *testing.T) {
	m, _, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	require.Equal(t, stateFlowCard, m.state)

	screen := ansi.Strip(m.View().Content)
	assert.Contains(t, screen, "Flow question")
	assert.Contains(t, screen, "the hook refused the spec commit")
	assert.Len(t, strings.Split(screen, "\n"), 40, "drawn over the screen, not below it")
}
```

Fails without: TestFlowCardOf: the `ID == 0`, `IsWorkspaceTerminal`, `Started` or a status term dropped from `flowCardOf` (that case returns the card), the `Paused` case wrongly refused (a status test written as `!v.Active()`), or only the first flow looked at (the first-with-a-card case returns nil). TestAnswerFlowCard_WithNoCardShowsTheNotice and WithNoSessionSaysSo: the notice, or the nil-row guard, removed (no text; a nil dereference). TestAnswerFlowCard_OpensTheSelectedSessionsCard: `openFlowCard` setting no `m.flowCard`, a part of the card left out of the `FlowCardView` copy, or the state not set. TestFlowCard_AWordAnswersTheCardItWasOpenedOn: `m.newReq` replaced by 0, the `SetSending(true)` removed (the second `1` sends again), or `AnswerFlow` not called. TestFlowCard_TypedTextIsTheAnswer: the typed text not passed as the answer. TestFlowCard_AnEngineLostCardResumesTheRun: the `kind == core.FlowCardEngineLost` branch dropped (it calls `AnswerFlow`). TestFlowCard_TheAnswerNamesTheRunAndKeyItWasOpenedOn: the handler reading the run, key or session from the selected row at submit instead of `m.flowCard`. TestFlowCardReply_ARefusalStaysInTheOverlay: the error line not set (`SetError` dropped), the `handleError` notice dropped, the overlay dismissed on an error, or `flowCardMovedOn` always true (the unchanged row gets "press A again"). TestFlowCardReply_ARefusalAfterTheQuestionMovedOnSaysSo: the `flowCardMovedOn` term dropped from the error branch, or its key comparison removed (the changed row reads as unchanged). TestFlowCardReply_SuccessClosesTheOverlay: the success branch not dismissing, `m.flowCard` not cleared, or the `done` notice not set. TestFlowCardReply_ALateReplyLeavesAnotherOverlayAlone: `o == p.form` replaced by `o != nil` (the first Reply closes the second overlay). TestFlowCardReply_AFailureAfterTheOverlayClosedIsStillShown: the error shown only when the overlay is open. TestFlowCard_EscClosesIt: the `closed` case not dismissing or not clearing `m.flowCard`. TestHandleKeyPress_FlowCardTypingBurstNotScrambled: `stateFlowCard` missing from `handleMenuHighlighting`'s list (the burst is scrambled), or from `handleKeyPress`'s switch (the keys reach the default keymap and the field stays empty). TestView_DrawsTheFlowCard: `stateFlowCard` missing from `View()`'s overlay list (no "Flow question" on screen).

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./app/ -run 'FlowCard'`

Expected: the build fails with `undefined: flowCardOf`, `undefined: runAnswerFlowCard`, `undefined: stateFlowCard`, `undefined: handleStateFlowCardKey`, `undefined: overlayFlowCard`, `undefined: flowCardTarget` and `m.flowCardOverlay undefined`, then `FAIL github.com/aidan-bailey/loom/app [build failed]`.

- [ ] **Step 3: Implement**

Create `app/state_flow_card.go`:

```go
package app

import (
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"github.com/aidan-bailey/loom/ui/overlay"

	tea "charm.land/bubbletea/v2"
)

// noFlowQuestion is the notice for a session with no card.
const noFlowQuestion = "no flow question on this session"

// flowCardTarget is what the open flow card overlay answers, copied from the
// row and its card when the overlay opened: an answer goes to this session,
// run and question whatever the selection, or the card, does meanwhile, and
// the daemon refuses it when the run's open question has moved on.
type flowCardTarget struct {
	id       core.InstanceID
	run, key string
	kind     string
}

// pendingCard is an answer or a resume of a flow card waiting for its Reply.
// form is the overlay that sent it; done is what a success says.
type pendingCard struct {
	form *overlay.FlowCardOverlay
	done string
}

// flowCardOf is the first card among v's flows (newest first), or nil when v
// has none or is not a session the daemon reads flows of or acts for: a
// draft row, a workspace terminal, an unstarted session, or one Recoverable,
// Loading or Deleting. It mirrors core's flowLookable, which AnswerFlow and
// ResumeFlow refuse by.
func flowCardOf(v *core.InstanceView) *core.FlowCard {
	if v == nil || v.ID == 0 || v.IsWorkspaceTerminal || !v.Started {
		return nil
	}
	switch v.Status {
	case session.Recoverable, session.Loading, session.Deleting:
		return nil
	}
	for _, f := range v.Flows {
		if f.Card != nil {
			return f.Card
		}
	}
	return nil
}

// runAnswerFlowCard opens the card overlay on the selected session's first
// card, or says why it can't.
func runAnswerFlowCard(m *home) (tea.Model, tea.Cmd) {
	v := m.list.GetSelectedInstance()
	if v == nil {
		m.errBox.SetInfo("no session selected")
		return m, nil
	}
	c := flowCardOf(v)
	if c == nil {
		m.errBox.SetInfo(noFlowQuestion)
		return m, nil
	}
	m.openFlowCard(v, *c)
	return m, nil
}

// openFlowCard opens the overlay on a copy of c, the card of v's row, and
// records what its answer will name.
func (m *home) openFlowCard(v *core.InstanceView, c core.FlowCard) {
	o := overlay.NewFlowCardOverlay(overlay.FlowCardView{
		Session: v.Title, Run: c.Run, Kind: c.Kind, Story: c.Story,
		Text: c.Text, Ask: c.Ask, Reading: c.Reading, Recommend: c.Recommend,
		Paths: c.Paths, Words: c.Words, FreeText: c.FreeText,
	})
	o.SetSize(int(float32(m.lastWidth)*ui.OverlayWidthPercent), int(float32(m.lastHeight)*ui.OverlayHeightPercent))
	m.flowCard = flowCardTarget{id: v.ID, run: c.Run, key: c.Key, kind: c.Kind}
	m.setOverlay(o, overlayFlowCard)
	m.state = stateFlowCard
}

// handleStateFlowCardKey drives the card overlay. Esc closes it; an answer
// goes to the daemon as AnswerFlow (ResumeFlow for a lost engine's card, which
// has no answer to carry) and the overlay holds until the Reply
// (flowCardReplied).
func handleStateFlowCardKey(m *home, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := m.flowCardOverlay()
	if o == nil {
		return m, nil
	}
	closed, answer, submit := o.HandleKeyPress(msg)
	switch {
	case closed:
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	case submit:
		t := m.flowCard
		o.SetSending(true)
		lost := t.kind == core.FlowCardEngineLost
		done := "answered " + t.run
		if lost {
			done = "resumed " + t.run
		}
		req := m.newReq(pendingReq{card: &pendingCard{form: o, done: done}})
		if lost {
			m.core.ResumeFlow(t.id, t.run, req)
		} else {
			m.core.AnswerFlow(t.id, t.run, t.key, answer, req)
		}
	}
	return m, nil
}

// flowCardMovedOn reports whether the row the open overlay was opened on now
// shows another question (another run or key) or none, read by ID (viewByID)
// because the overlay's copy follows nothing: every answer from it would be
// refused the same way, so the overlay says to reopen it.
func (m *home) flowCardMovedOn() bool {
	t := m.flowCard
	v, _ := m.viewByID(t.id)
	c := flowCardOf(v)
	return c == nil || c.Run != t.run || c.Key != t.key
}

// flowCardReplied routes the Reply of an AnswerFlow or a ResumeFlow. A
// failure (a refusal, or the command's first stderr line) goes into the
// overlay that sent it while that one is still open, which stays open for
// another answer, and is always shown as a notice. A success closes it; a
// Reply for an overlay since closed or replaced only says how it ended, and
// leaves the one open alone.
func (m *home) flowCardReplied(p *pendingCard, r core.Reply) tea.Cmd {
	o := m.flowCardOverlay()
	open := o != nil && o == p.form
	if r.Err != nil {
		if open {
			text := r.Err.Error()
			if m.flowCardMovedOn() {
				text += "; the question changed: close this and press A again"
			}
			o.SetError(text)
		}
		return m.handleError(r.Err)
	}
	if open {
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	}
	m.errBox.SetInfo(p.done)
	return nil
}
```

Modify `app/overlay_host.go`. In the `overlayKind` block, replace

```go
	overlayIssuePicker
	overlayWorkCaps
)
```

with

```go
	overlayIssuePicker
	overlayWorkCaps
	overlayFlowCard
)
```

and append after `workCapsOverlay`:

```go
// flowCardOverlay returns the active FlowCardOverlay, or nil when a
// different overlay is active.
func (m *home) flowCardOverlay() *overlay.FlowCardOverlay {
	if o, ok := m.activeOverlay.(*overlay.FlowCardOverlay); ok {
		return o
	}
	return nil
}
```

Modify `app/requests.go`. In `pendingReq`, replace

```go
	work   *pendingWork   // a request of the work view (work.go)
}
```

with

```go
	work   *pendingWork   // a request of the work view (work.go)
	card   *pendingCard   // an answer or a resume of a flow card (state_flow_card.go)
}
```

and in `handleReply`, replace

```go
	case p.work != nil:
		return m.workReplied(p.work, r)
```

with

```go
	case p.work != nil:
		return m.workReplied(p.work, r)
	case p.card != nil:
		return m.flowCardReplied(p.card, r)
```

Modify `app/app.go`:

1. Replace

```go
	// (opened by the 'e' key in the work view).
	stateWorkCaps
)
```

with

```go
	// (opened by the 'e' key in the work view).
	stateWorkCaps
	// stateFlowCard is the state when a flow question's answer card is
	// displayed (opened by the 'A' key on a session with a card).
	stateFlowCard
)
```

2. In `home`, replace

```go
	pendingConfirmation overlay.ConfirmationTask
	// pendingDir is the directory path awaiting workspace registration confirmation
```

with

```go
	pendingConfirmation overlay.ConfirmationTask
	// flowCard is what the open flow card overlay answers: the session, run
	// and question key it was opened on (state_flow_card.go).
	flowCard flowCardTarget
	// pendingDir is the directory path awaiting workspace registration confirmation
```

3. In `handleMenuHighlighting`, replace the end of the long condition `m.state == stateSettings || m.state == stateWorkCaps {` with `m.state == stateSettings || m.state == stateWorkCaps || m.state == stateFlowCard {`.

4. In `handleKeyPress`, replace

```go
	case stateWorkCaps:
		return handleStateWorkCapsKey(m, msg)
```

with

```go
	case stateWorkCaps:
		return handleStateWorkCapsKey(m, msg)
	case stateFlowCard:
		return handleStateFlowCardKey(m, msg)
```

5. In `View()`, replace

```go
		case statePrompt, stateHelp, stateConfirm, stateWorkspace, stateSettings, stateMergePicker, stateLaunchOptions, stateIssuePicker, stateWorkCaps:
```

with

```go
		case statePrompt, stateHelp, stateConfirm, stateWorkspace, stateSettings, stateMergePicker, stateLaunchOptions, stateIssuePicker, stateWorkCaps, stateFlowCard:
```

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./app/ -run 'FlowCard'`

Expected: `ok  	github.com/aidan-bailey/loom/app`.

- [ ] **Step 5: Commit**

```bash
git add -N app/state_flow_card.go app/state_flow_card_test.go
git commit -m "feat(app): answer a flow card from the TUI" -- app/state_flow_card.go app/state_flow_card_test.go app/app.go app/requests.go app/overlay_host.go
```

### Task 6.3: The action, the key and the docs

**Files:**
- Modify: `script/intent.go`
- Modify: `script/api_actions.go`
- Test: `script/api_actions_test.go`
- Modify: `script/defaults.lua`
- Modify: `app/app_scripts.go`
- Test: `app/migration_parity_test.go`
- Modify: `app/state_flow_card_test.go`
- Modify: `script/README.md`, `docs/specs/scripting.md`, `app/README.md`, `ui/README.md`, `USAGE.md`

- [ ] **Step 1: Write the failing tests**

In `script/api_actions_test.go`, insert before `func TestCsActionsInlineAttachPanes(t *testing.T) {`:

```go
func TestCsActionsAnswerFlowCardEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("A", function() cs.actions.answer_flow_card() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "A")
	_, ok := h.enqueued[0].(AnswerFlowCardIntent)
	assert.True(t, ok)
}
```

In `app/migration_parity_test.go`, replace

```go
		{"open_settings", "S", script.SettingsIntent{}},
```

with

```go
		{"open_settings", "S", script.SettingsIntent{}},
		{"answer_flow_card", "A", script.AnswerFlowCardIntent{}},
```

Append to `app/state_flow_card_test.go`:

```go
func TestAnswerFlowCardIntent_OpensTheOverlayOnTheSelectedSessionsCard(t *testing.T) {
	m, _, _ := flowHome(t, wordsCard())

	m.handleScriptIntent(pendingIntent{intent: script.AnswerFlowCardIntent{}}, m.workspaceSlot)
	assert.Equal(t, stateFlowCard, m.state)
	assert.NotNil(t, m.flowCardOverlay())
}

func TestAnswerFlowCardIntent_WithNoCardShowsTheNotice(t *testing.T) {
	m := newTestHome(t)
	selectIn(m, m.list, mustAddInstance(t, m, "a"))

	m.handleScriptIntent(pendingIntent{intent: script.AnswerFlowCardIntent{}}, m.workspaceSlot)
	assert.Equal(t, stateDefault, m.state)
	assert.Contains(t, m.errBox.String(), "no flow question on this session")
}

// TestAnswerFlowCardKey_StaysOffTheOverviewAndOfflineGates: A acts on the
// focus selection, so overview drops it, and it needs the model, so the
// offline gate refuses it with the info line instead of dispatching it into
// a refusal.
func TestAnswerFlowCardKey_StaysOffTheOverviewAndOfflineGates(t *testing.T) {
	assert.False(t, overviewKeyAllowed["A"])
	assert.False(t, offlineKeyAllowed["A"])
}
```

and add `"github.com/aidan-bailey/loom/script"` to its imports, between the `core` and `session` imports (the group is sorted).

Fails without: TestCsActionsAnswerFlowCardEnqueues: the `answer_flow_card` primitive missing from `script/api_actions.go` (the call raises "attempt to call a nil value"). TestMigrationParity/answer_flow_card: `A` unbound in `script/defaults.lua`, bound to another action, or the primitive enqueueing another intent. TestAnswerFlowCardIntent_OpensTheOverlayOnTheSelectedSessionsCard: the `case script.AnswerFlowCardIntent` missing from `handleScriptIntent` (the state stays default). TestAnswerFlowCardIntent_WithNoCardShowsTheNotice: the case calling `openFlowCard` without `flowCardOf` (it opens on nothing or panics). TestAnswerFlowCardKey_StaysOffTheOverviewAndOfflineGates: `"A": true` added to either map.

- [ ] **Step 2: Run it to see it fail**

Run: `CGO_ENABLED=0 go test ./script/ ./app/ -run 'AnswerFlowCard|MigrationParity'`

Expected: the build fails with `undefined: AnswerFlowCardIntent` in `script` and `undefined: script.AnswerFlowCardIntent` in `app`, then `FAIL github.com/aidan-bailey/loom/script [build failed]` and `FAIL github.com/aidan-bailey/loom/app [build failed]`.

- [ ] **Step 3: Implement**

`script/intent.go`: after

```go
// SettingsIntent opens the settings overlay for editing config.json fields.
type SettingsIntent struct{}
```

add

```go

// AnswerFlowCardIntent opens the answer overlay on the selected session's
// first flow card (the question its run parked on for the owner).
type AnswerFlowCardIntent struct{}
```

and after `func (SettingsIntent) intent()           {}` add

```go
func (AnswerFlowCardIntent) intent()     {}
```

`script/api_actions.go`: after

```go
	actions.RawSetString("open_settings", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, SettingsIntent{})
	}))
```

add

```go

	actions.RawSetString("answer_flow_card", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, AnswerFlowCardIntent{})
	}))
```

`script/defaults.lua`: after

```lua
-- Settings
cs.bind("S", function() cs.actions.open_settings() end,        { help = "settings" })
```

add

```lua

-- Flow: answer the selected session's open flow question (its card)
cs.bind("A", function() cs.actions.answer_flow_card() end,     { help = "answer flow" })
```

`app/app_scripts.go`: in `handleScriptIntent`, replace

```go
	case script.SettingsIntent:
		_, cmd = runOpenSettings(m)
```

with

```go
	case script.SettingsIntent:
		_, cmd = runOpenSettings(m)
	case script.AnswerFlowCardIntent:
		_, cmd = runAnswerFlowCard(m)
```

`script/README.md`: after the line ending

```
(`script.ResumeValue`, `Engine.ResumeWithHost`).
```

add the bullet

```
- `cs.actions.answer_flow_card()` (`A`) enqueues `AnswerFlowCardIntent`, which the app answers by opening the flow card overlay on the selected session's first card (`app/state_flow_card.go`); it yields no value and changes no instance.
```

`docs/specs/scripting.md`: after the row

```
| `cs.actions.open_settings()` | — | | `SettingsIntent` |
```

add

```
| `cs.actions.answer_flow_card()` | — | | `AnswerFlowCardIntent` |
```

`app/README.md`: after the work-view bullet, whose last words are ``which `applyCoreEvent`'s `QueueChanged` case republishes through `ui.SetJobBadges`.``, add the bullet

```
- A session whose flow is parked on a question for the owner has a card in its `Flows` (`core.FlowSummary.Card`, counted by `NeedsYou`). `A` is the action `cs.actions.answer_flow_card` (`AnswerFlowCardIntent`, `runAnswerFlowCard` in `app/state_flow_card.go`), which opens `stateFlowCard`: a `ui/overlay.FlowCardOverlay` over a copy of the selected session's first card (`flowCardOf` refuses what core's `flowLookable` refuses), with the session, run and question key copied into `home.flowCard`. A listed word is picked by its number, a typed answer sent with `Enter` (`Tab` switches on a card that takes both); the overlay sends `AnswerFlow`, or `ResumeFlow` for an `engine-lost` card, with a `ReqID` and holds until the Reply (`flowCardReplied`), which shows a failure in the overlay (adding "press A again" when the row now shows another question) and as a notice and closes it on success. `A` is off `overviewKeyAllowed` and `offlineKeyAllowed`.
```

`ui/README.md`: in the `ui/overlay/` bullet, replace

```
issue picker and the work view's caps form (`ui/overlay/workCapsOverlay.go`).
```

with

```
issue picker, the work view's caps form (`ui/overlay/workCapsOverlay.go`) and a flow question's answer card (`ui/overlay/flowCardOverlay.go`).
```

`USAGE.md`: in the Keyboard Reference table, after the row

```
| `F` | Open the feedback view: the notes sessions filed about loom (see [Feedback from Sessions](#feedback-from-sessions)) |
```

add

```
| `A` | Answer the selected session's open flow question: a card shows the question, the manager's reading and recommendation, and any paths; a number key sends a listed answer, `Tab` switches to typing one where the question takes text (`Enter` sends it), `Esc` closes. Not available in overview mode |
```

- [ ] **Step 4: Run it to see it pass**

Run: `CGO_ENABLED=0 go test ./app/ ./ui/... ./script/`

Expected: `ok` for `github.com/aidan-bailey/loom/app`, `.../ui`, `.../ui/overlay`, `.../ui/review` and `.../script`, with no failure.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(script,app): bind A to answer_flow_card" -- script/intent.go script/api_actions.go script/api_actions_test.go script/defaults.lua script/README.md app/app_scripts.go app/migration_parity_test.go app/state_flow_card_test.go docs/specs/scripting.md app/README.md ui/README.md USAGE.md
```
