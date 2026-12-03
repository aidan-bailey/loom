# The flow pipeline: one approval from skeleton to finished run

Date: 2026-11-25. Branch `aidanb/enforced-flow`. Decided with the owner in a brainstorm the same day. An epic of three parts (Delivery).

## Problem

The supervised flow takes three sessions' worth of the owner's hands. The owner brainstorms the spec and skeleton (lately at Fable medium), pauses the session and resumes it at Fable low, runs `/clear` and types `/flow:draft <plan>`, then `/clear` and `/flow:run <plan>`. Each stage's manager is the session's own conversation, which is re-read on every turn, so both skills tell it to keep turns short. Nothing but habit holds the stages' model and effort, and nothing but the owner's typing connects them.

The run engine (`internal/flowrun`) already took the run's mechanical work out of the conversation; its manager now only answers parked questions. This spec finishes that move: the draft gets an engine too, both engines ask a headless manager instead of a session, and a pipeline carries a plan from the owner's approval of its skeleton to the end of its run.

## Decisions

1. **The owner keeps two gates and the questions.** The owner approves the skeleton and its budget before any drafting, and starts the run after the draft from a one-tap card that shows the draft's summary. Between and after them the pipeline stops only on a question the spec does not settle.
2. **The draft is an engine in Go**, as the run is, not a headless session that follows the skill.
3. **Owner questions and both gates land on the PWA's flow board and in a TUI overlay** (the TUI has no flow board; the owner chose an alert and an answer overlay over building one, 2026-11-25), and are answerable from the CLI. No interactive manager session exists.
4. **The manager is a new pinned agent, `flow:manager`, Fable at low effort** (the owner's instruction, 2026-11-25; recorded in `flow/PROVENANCE.md` when the agent is added). It is called fresh for each judgement.
5. **The spec and its answers are a cached prefix** of every manager call, append-only (§3).
6. **`/flow:draft` and `/flow:run` are removed outright** in part 3, as `/flow:supervise` was.
7. **Drafters go one per story.** The skill let the manager pair two stories on one drafter; the engine does not judge which stories pair.

## The pipeline

### §1 States

One record per plan, owned by the daemon:

`submitted → drafting → drafted → running → ended`, and `cancelled` from any state before `ended`.

| State | What the board shows |
|---|---|
| `submitted` | A gate card: approve the skeleton and budget, or send it back |
| `drafting`, `running` | The engine's progress, and a question card whenever the manager returns one to the owner |
| `drafted` | A gate card: start the run, or cancel, with the draft's summary and its cost against the budget |
| `ended` | The run's record |

### §2 The four pieces

1. **The manager judge** (§3–§6): both engines send every judgement to `flow:manager` first.
2. **Owner cards** (§7): the two gates and the owner's questions are one kind of item on the board.
3. **The draft engine** (§9–§14).
4. **The pipeline** (§15–§19): submit, the gates, the chain from the draft to the run, and the design session's pause.

## Part 1: the manager and the cards, on the run engine

### §3 The cached prefix

A spike on 2026-11-25 (six pairs of separate headless calls, Haiku, a prefix of about 25,000 tokens) settled where the spec goes:

| Placement of the prefix | Second call |
|---|---|
| The appended system prompt | Cached: 39,597 tokens read, against 14,420 with no prefix |
| The same, launched with `--agent` as `loom flow agent` launches | Cached: 31,758 read, against 6,581 |
| The user prompt, ahead of the question | Not cached: all 48,655 tokens written again |
| The system prompt, grown by one appended answer | Not cached: the whole block written again |

So a manager call carries:

1. in the appended system prompt (`--append-system-prompt-file`), the spec as it stood at the run's base commit, byte for byte the same in every call of the run;
2. in the brief, the text of the spec's `## Answers` section as it stands now, then the question.

The engine builds both; the manager does not read the spec with a tool. The answers are not cached, and are small.

`## Answers` is the last section of the spec and only ever grows. The engine appends to it (§5) and commits the spec by pathspec. A design session that amends a spec's earlier sections does so before the run starts.

`flow:manager` pins `cacheTtl: 1h`: a headless run's main thread writes at an hour on a subscription unless the five-minute switch is set, and a run's questions can be most of an hour apart.

### §4 The judge step

Where the run engine parks a question today, it first runs a memoised agent step, named as the engine names every step (`<run>-s3-mgr1`) and memoised under the question's key, so a replay asks nothing twice. The brief is the prefix, then the question's kind, its text, the paths it names and the form its answer takes. The manager reports in tagged lines, read by `TagLine`:

- `ANSWER:` the decision, in the form the question takes, with `AMEND:` the text that records it; or
- `OWNER:` the question as the owner should read it, with `READING:` what the spec says on it and `RECOMMEND:` the answer the manager would give.

An `ANSWER:` is memoised as the question's answer, counted as `--from spec` is today. An `OWNER:` parks the question as a card (§7).

### §5 Who writes what

- **The spec.** The manager never edits it. The engine appends each `AMEND:`, and the owner's answer with its question for every kind the manager is asked first (§6), to `## Answers` and commits the spec by pathspec in the repo's commit convention, never with `--no-verify`. The run takes that commit as its head, as it takes a manager session's spec commits today.
- **The plan.** The manager may edit the plan file and no other. The git guard gets a third mode, `manager`: its Bash calls are held to the read-only git a drafter's are, and Write and Edit only to the file `LOOM_FLOW_PLAN` names in the agent's environment, refused when it is unset. After a manager step the engine checks that only the plan changed, runs `check-plan`, re-reads the stories' ranges as `loom flow run answer` does (`State.Restory`), and commits the plan by pathspec. A plan that fails the check, or adds, removes or reorders stories, goes back to the manager once with the failure, then to the owner.
- **Anything else changed** by a manager step (a Bash redirect gets past the guard) is left as it is, the plan's edit with it, and the engine asks `tree-moved`, naming the paths: it changes nothing it cannot account for.
- **A commit a hook refuses** asks `commit-failed`, a new kind that takes `retry` or `stop`, with the hook's output; it goes straight to the owner.

### §6 What does not reach the manager

- `usage-limit` is answered `wait` by policy.
- `lane` and `tree-moved` go straight to a card: they need hands in the worktree.
- `stop` is the owner's alone. The manager's definition says so, and an `ANSWER: stop` is treated as `OWNER:`.
- A manager step that fails, or reports neither `ANSWER:` nor `OWNER:`, becomes a card with its report's path.

Every other kind (`needs-context`, `blocked-decision`, `design-finding`, `premise-design`, `unresolved-findings`, `gate-failure`, `agent-failed`, `docs-strayed`) goes to the manager first.

### §7 Owner cards

A card is a parked item for the owner. A run that is parked on a question has a card: with the judge, nothing else parks. It carries the question's kind, story, text and paths; the manager's `OWNER:` wording, reading and recommendation when it has them; and the answer's form, which is the kind's words (buttons) and whether it takes free text (`flowrun`'s `takes`, exported).

- **The daemon.** A session's flow summaries, which it already publishes, carry the card, so every client sees it without a read. `Core` gains `AnswerFlow`, which runs `loom flow run answer <run> --from owner --key <key>` in the session's worktree, the answer on stdin: that command holds the run's lock, takes the head and queues the engine, and a second writer of the state file would race it. `--key` is new: the command refuses when the run's open question is another one, so an answer never lands on a question its sender did not see. A refusal comes back with the command's own text. Adding methods bumps no protocol version (`core/rpc/rpc.go`'s rule).
- **The alert.** A session with a card counts as needing the owner (`InstanceView.NeedsYou`), so the TUI's tab bar, card accent and overview jump, and the PWA's needs-you group and badge, all show it. The PWA pushes once per card (run and question key), as it pushes an issue escalation; a later push for the session replaces it by tag, and nothing withdraws it when it is answered, since nothing in loom withdraws a notification today.
- **The PWA.** The flow board's question box becomes the card, with its buttons, its text field and its paths; the classic app keeps showing the question's text.
- **The TUI** has no flow board, and gets none here. A key on a session with a card opens an overlay that shows the card and takes the answer: a word by its key, or text.
- **The CLI.** `loom flow run answer <run> --from owner` stays.

### §8 What the session did besides answering

- **A lost engine.** When the daemon sees a run's engine lost, it runs `loom flow run resume <run> --auto` once: `--auto` records in the run's state that the engine was resumed by the daemon, and refuses when it already was. A second loss is a card of kind `engine-lost` with the engine job's last log line and its log's path; its one word, `resume`, runs `loom flow run resume <run>` through `Core`'s `ResumeFlow`.
- **The end of a run.** The engine's command commits the record's copy by pathspec when the profile names a directory, and the PWA pushes that the run ended and how. Nothing is written to a session's memory.
- **The record** counts the questions the manager answered, those the owner did, and those a manager session answered from the spec (older runs); the manager's cost is the row its agent runs already get.

`/flow:run` shrinks to starting the run and naming the board; it no longer waits or answers.

## Part 2: the draft engine

### §9 What stays

The drafters' files in the drafts directory (`S<id>.md`, `questions/`, `risk/`, `premises/`, `findings/`, `reviewing/`, `rechecking/`, `join.json`), and `loom flow join`, `check-plan`, `premises`, `packet` and `plan-review`, stay as they are. The engine replaces the manager's hands, and the agents' definitions change only where §13 says.

### §10 The shared core

Replay, the memo, parking, tracks, and the usage-limit and API-error retries (`outlast`) move out of `internal/flowrun` into a package both engines import. It is the part's first story, changes no behaviour, and has the run engine's tests as its gate.

### §11 The steps

| Step | The engine | Judgement |
|---|---|---|
| Start | `loom flow conf doctor`, the skeleton check, the drafts directory, a clean tree, the base commit, the drafter's profile block. It refuses as `run start` refuses. | None |
| Questions | One drafter per story and one skeleton reviewer, as parallel headless agent runs; `xhigh` for a story whose entry names a landmine marker. A questions file that is not the five lists, or a review with no `COVERAGE` line, goes to a fresh agent with the same brief. | None |
| Settle | Runs the skeleton check after the manager's edits and sends a failure back once. | The manager, one `settle` call: the questions files and the skeleton findings in; the names contract, the entries and the splits amended in the skeleton; each finding it judges wrong closed with its reason. A gap in the spec, and a story count over the budget, go to the owner. |
| Drafting | Resumes each drafter with the diff of the names contract, in waves by `Drafts after:`. | The manager on a drafter's `NEEDS_CONTEXT` gap in the contract, or an entry line a drafting report says cannot hold. Its answer names, in `FIX:` lines, the drafts an amendment touches; each gets a fix job once its drafter has reported. |
| Join and check | The join, `check-plan`, `premises`, one `flow:premise-check` per batch of flags. It turns a plan line into a draft line (k = n − start + 1), gives each draft one fix job for everything found, and runs the step once more. It drops a `**Parallel:**` pair that fails. | The manager for a DESIGN verdict, a failure that names an entry, and a landmine marker in a light story. The owner for a marker in a mechanical or brief story, since a story's Form is the owner's. |
| Seams and review | The seams packet and a `flow:recon`, the review copies, `plan-review --select`, one `flow:risk-reviewer` per story it marks `review`. | None |
| Fix | Bundles each story's open findings into its findings file, runs one fresh drafter per story with findings, runs the join-and-check step again, then the seams re-check (the changed-names packet, or the full recon when the contract changed), the wave once, and a re-check by a fresh risk reviewer of each reviewed story whose draft differs from its review copy. | The manager, one `triage` call before the fixers: cross-story decisions written into the contract, each wrong finding closed with its reason, each text a later story quotes named in the contract. It settles what a fixer leaves unapplied. Anything open after the wave goes to the owner. |
| Commit | Prices the draft from its own agent records, writes the Design stage line into the skeleton's head, joins and checks again, and commits the plan by pathspec. | None |

A typical draft makes two manager calls, `settle` and `triage`, and one per gap.

Every fix job goes to a fresh drafter, with the brief the skill gives it today. The engine sends no running drafter new work; only the settled contract, and the answer to a drafter's own `NEEDS_CONTEXT`, resume one.

### §12 State and CLI

The engine's state file replaces `STATE.md`: the phase, each story's row (tier, effort, what was settled, findings, plan review, fixer), the findings files, the open question and the steps in flight. It lives beside the runs' state, written whole.

`loom flow draft` mirrors `loom flow run`: `start`, `show`, `wait`, `answer`, `cancel`, `resume`, `list`. A parked draft question is a card exactly as a run's is (§7), and the manager's rules of §3–§6 hold; in the draft the plan file the manager may edit is the skeleton.

`/flow:draft` shrinks to starting the draft and naming the board, until part 3 removes it.

### §13 Changes to agents and tools

- **`flow:recon`'s seams report** tags each finding with the story or stories it names, in a line the engine reads, so bundling needs no reading of prose.
- **The Design stage line** names the draft run in place of session ids; `loom flow costs records` reads both shapes.
- **`flow:drafter`** is dispatched as a headless agent run and resumed through the engine; its definition's hand-back rules are checked against that in the part's design.

### §14 Costs

The draft's cost comes from its agent records, as a run's does, with no session to price. The record keeps the per-form split and the skeleton-review and risk-review figures the Design stage line carries today, and adds the manager's.

## Part 3: the pipeline and the gates

### §15 The record

The pipeline record lives in the daemon's flow state, keyed by the plan's path in its worktree. It holds the state, the submitting session's `InstanceID` and Claude account, the draft run's id and the run's id. Only the daemon moves it; the board and the CLI ask through `Core`.

### §16 Submit

`loom flow submit <plan>`, run by the design session once the owner has settled the forms and the budget in conversation. It refuses unless:

- `check-plan --skeleton` passes;
- the skeleton has its `**Budget:**` line;
- the spec and the skeleton are committed and the tree is clean;
- the permission mode is one headless agents run under (the check `run start` makes today, made here so it fails before any spend);
- no pipeline is live for the plan.

The supervised option's text (the session context and the dispatch guide) then ends with `loom flow submit` in place of the two `/clear` steps.

### §17 The gates

- **Approve the skeleton and budget.** The card shows the stories, their forms and the estimate. *Approve* pauses the design session by its `InstanceID`, then starts the draft engine in its worktree. If the pause fails, nothing starts and the card says why. *Send back* takes a note, delivers it to the design session as a message, and removes the record.
- **Start the run.** The card shows what was drafted, what the skeleton review, the checks, the seams recon and the plan review found and how each finding was settled, which stories the review read, and the draft's cost against its budget. *Start run* starts the run engine. *Cancel* ends the pipeline and leaves the committed plan.

No agent can pass a gate: the gate's `Core` methods are reached from the board and from `loom flow` subcommands that refuse inside a flow agent's run.

### §18 The end, failures and cancel

- At `ended` the board shows the record and the session stays paused, for the owner to resume or merge. For part N of M with N below M the card names what comes next: merge the part, then a design session for part N+1.
- A daemon restart resumes each live engine by replay.
- *Cancel*, from the board or `loom flow cancel <plan>`, stops the engine, its agent runs and its gate runs, writes the record, and leaves the worktree as it is.
- A record the daemon cannot read is kept and reported as a card; no state is guessed and nothing restarts.

### §19 The flow copy

Headless agents run from a copy of the flow plugin that is written when a Claude session launches. An engine the daemon starts beside a paused session needs a copy of its own, written at approval and used by every agent of the pipeline, so an upgrade of loom during a run does not mix two builds' prompts. How it is written and where it lives is settled in part 3's design.

### §20 Removal

`/flow:draft` and `/flow:run` are removed with every text that names them: the session context's supervised option, the dispatch guide, `/flow:init`'s output, the READMEs and the `CLAUDE.md` rules. Part 3's design session maps the full blast radius and confirms it with the owner before anything is deleted.

## Tests

- Each engine against fake effects, as `internal/flowrun`'s tests run today, with fixtures built through the production path.
- The judge's routing, both sides pinned: a kind that goes to the manager and one that must not; an `ANSWER: stop` that becomes a card; a manager step that touched a file outside the plan.
- The prefix: two calls' prompts share their opening bytes, and an appended answer changes nothing before it.
- The pipeline's guards, both sides: a submit that refuses and one that passes; an approve whose pause fails and starts nothing.
- An `e2e` test driving submit, approve, draft, the second gate and the run with a stub agent runner, on a private tmux server.
- Web tests for the cards; `bash flow/lib/test.sh` for the agent and tool changes.

## Out of scope

- A "discuss in a session" button on a card. Added only if owner questions turn out to need a conversation.
- Lowering the manager's pin, or splitting it by call. A retro decides from the records.
- Stopping the chain on cost alone: the second gate shows the cost and the owner decides.
- The design stage itself: brainstorming stays an interactive session.

## Delivery

An epic of 3 parts, each a plan merged to main before the next part is designed.

1. **Part 1: the manager and the cards.** The prefix (§3, its spike done); `flow:manager` and the judge step on the run engine (§4–§6); owner cards in `Core`, the TUI and the PWA (§7); the lost-engine resume, the end of a run and the record's new lines (§8). It ends with `/flow:run` needing no session after its start.
2. **Part 2: the draft engine.** The shared core (§10); the steps (§11); the state and `loom flow draft` (§12); the agent and tool changes (§13); costs (§14). It ends with `/flow:draft` needing no session after its start.
3. **Part 3: the pipeline and the gates.** The record, submit, the two gates, the end and cancel (§15–§18); the pipeline's flow copy (§19); the removal of the two skills (§20). It ends with one approval carrying a skeleton to the second gate, and one tap from there to a finished run.

### Part 2 settlements (2026-11-26)

From a recon of the tree as part 1 landed (`aidanb/enforced-flow` at 61917f2b, the tree main takes by fast-forward) and decisions made with the owner the same day. Where one differs from §9–§14, it holds. Sections are numbered P1 to P12.

**What the recon found.** Part 1 landed with every name its contract gave, unchanged. A headless agent run that reported DONE takes no further prompt (`resumable`, `internal/cli/flow_agent.go`), though the mechanism (`--resume <session>`) is there. `internal/flowview` reads only `<state>/runs/*.json` through `flowrun.Load`, and `Core`'s `AnswerFlow`, `ResumeFlow`, the automatic resume and the pricing hard-code `flow run …`. No engine code runs more than two agents at once, and a lane runs in its own worktree. `rolePreamble` has no case for the drafter, the recon or the three plan reviewers. The seams report is prose. `internal/cli/CLAUDE.md`, `core/CLAUDE.md` and `internal/web/CLAUDE.md` are within 5, 17 and 85 bytes of their budgets. Part 1's own draft left two files the skill never named, `D/profile.md` and `D/findings/owner-S<id>.md`; the engine keeps both ideas (P4, P8).

#### P1 The shared core (§10)

A new package, `internal/flowcore`, holds what both engines use; `internal/flowrun` keeps a type alias or a forwarding function for every name that moves, so no importer outside it changes in that story.

- **Moved as they are:** the agent report and records (`Report`, `Limit`, `AgentRecord` and its helpers), `TagLine`, `ScrubbedVar`, the statuses, `Question`, `Answer`, the answer sources, the kinds' table (`CheckAnswer`, `Takes`, `AnswerForm`), `Verdict`, `ParseVerdict`, `Committed`, `Scope`, and the premise-check parsers (`PremiseGroups`, `PremiseVerdicts`).
- **The state both engines save** is one embedded struct, `flowcore.Common` (the id, status, plan, spec, base, times, roster, profile, managers, engine job, agent names, memo, open question, answers, the reason, the automatic-resume mark, the phase and the notes). Its JSON keys are the ones `flowrun.State` has today, so a run's state file reads and writes unchanged. Each engine keeps its own `Load`, `Save` and schema.
- **The engine's generic half** becomes `flowcore.Engine` (the memo, `next`, the lock, `wait`, the first outcome) and `flowcore.Track` (`ask`, `policy`, `agent`, `resume`, `outlast`, `settle`, `failed`, the head). What is the run's alone reaches them through a `Hooks` value the engine is built with: which story a question belongs to and whether it counts, where a note goes, the head a question records, the tree check before a fresh dispatch, and the judge's hooks (P2).
- **Forked tracks.** `Track.Each` runs a function on n tracks at once, each holding the engine's lock while it runs engine code and letting go of it only in a wait, and returns when all have ended, with the first error in index order; each forked track's notes are appended in index order at the join. A forked track's question never goes to the manager: it parks for the owner, as a lane track's does. The run engine's lane keeps its own code and is not rebuilt on `Each`.
- The story changes no behaviour. Its gate is `internal/flowrun`'s, `internal/cli`'s and `internal/flowview`'s tests, unchanged but for the names they import; the replay rules move to `internal/flowcore/CLAUDE.md` with the tests that enforce them, which stay in `internal/flowrun` and drive the core through the run engine.

#### P2 The judge is shared too

§12 holds the draft to §3–§6, so the judge moves into the core in a second story, behind hooks: the file the manager may edit, the check the engine runs on it after a step (the run: `check-plan` and `Restory`; the draft: the skeleton check and its own re-read), whether and how an accepted edit is committed, how a rejected one is saved and dropped, the brief, and the scope a manager step is named by. The run's behaviour stays as part 1 left it, with three additions that both engines get:

- **A manager step that ends at its turn cap is resumed** with "continue" up to twice before it counts as unfinished. `flow:manager`'s pin stays as it is (40 turns); a settlement edits more than a judgement does.
- **A verdict keeps the report's other tagged lines** the host names (`Verdict.Lines`), memoized with it, so an engine reads a manager's `CLOSE:` or `FIX:` line from the memo and never from the report file.
- **A manager call is never made while a forked track runs** (P1): the manager edits the skeleton the drafters read, and two calls at once would each see the other's edit as a stray.

#### P3 The draft's state, ids and lock (§12)

- The engine is `internal/flowdraft`. Its state is `<state>/drafts/<id>.json`, written whole; its lock is `<state>/drafts/drafts.lock`; its agent records share `<state>/agents/` with the runs'.
- A draft's id is `<plan stem>-draft`, then `-draft-2` and on. `start` refuses when a run state or a draft state already has the id, and when another draft of the plan has not ended.
- Step names: `<id>-s<story>-draft<k>` (a story's drafter: its question round, and the drafting that resumes it), `<id>-s<story>-fix<k>`, `<id>-s<story>-risk<k>`, `<id>-s<story>-recheck<k>`, `<id>-skeleton<k>`, `<id>-premise<k>`, `<id>-seams<k>`, and the manager's as P2 names them. A story's cost is read from the `-s<story>-` part.
- `loom flow draft start` refuses as `run start` does (the tree, the permission mode, the doctor), and also when the skeleton check fails, the plan has no `**Spec:**` file, or the drafts directory already holds a draft (`S<id>.md`) the engine did not write: an older `/flow:draft`'s drafts are finished by hand or removed, never adopted. The tree is checked clean only here: the plan file stays modified until the last step.
- The engine job carries `LOOM_FLOW_RUN` as a run's does, so a pause of the session does not cancel its agents.

#### P4 The steps, where §11 left a choice

- **Briefs.** The engine saves the drafter's profile block once as `D/profile.md` and every brief names that path. A brief holds what the skill's holds today.
- **Questions.** One drafter per story (Decision 7) and one skeleton reviewer, all forked at once. The engine checks a questions file for its five headings (`## Names used`, `## Names defined`, `## Proposed`, `## Entry lines`, `## Size`) and a review for its `COVERAGE` line; a miss goes to a fresh agent once, then is an `agent-failed` question.
- **Settle.** One `settle` question (P5). The skeleton review is saved as `D/findings/skeleton.md` with its findings numbered `K1`, `K2`, …; the manager's report names every one in a `SETTLED: <id>: <what changed>` or a `CLOSE: <id>: <why it is wrong>` line, and the engine sends back, once, a report that leaves one out. An accepted split is a `SPLIT: <story>: <half>, <half>` line: the story's drafter is resumed for the first half and a fresh drafter drafts the second with no question round. Only the settle may change the story list; any later edit that adds, removes or reorders stories fails its attempt.
- **Drafting.** The engine resumes each drafter with the text the skill sends, and the lines of the names contract and of its entry that the settlement changed (a line diff of the skeleton as the questions saw it against the settled one), in waves ordered by `Drafts after:`. Resuming needs `resumable` to accept a run that reported DONE or DONE_WITH_CONCERNS; nothing else about a resume changes. The drafter's five-minute cache has lapsed by then; the resume still costs less than a fresh drafter reading its files again.
- **Gaps.** A drafter that reports NEEDS_CONTEXT waits until its wave's other drafters have ended; the engine then asks the manager each gap in story order (`needs-context`), resumes each drafter with its answer, and repeats until none asks. The answer's `FIX: <story>: <what changed for it>` lines name the drafts an amendment touches; each becomes a finding of that story's first fix job. An entry line a drafting report says cannot hold (`ENTRY: <line>: <why>`) is one `plan-check` question per story.
- **Join and check.** A `check-plan` failure or a premise flag is placed by `join.json`: a line inside a story's draft is that story's finding, given as a draft line; a line in an entry or above the marker is a `plan-check` question for the manager. A landmine marker in a light story is a `plan-check` question; in a mechanical or brief story it is a `form` question, which the manager always hands to the owner. Premise flags go to one `flow:premise-check` per group as the run engine groups them (`PremiseGroups`); a COSMETIC verdict is a finding, a DESIGN or UNSURE one a `premise-design` question. The live-check recon the skill allowed for a premise is dropped: an UNSURE verdict is the manager's.
- **Seams and review.** As §11. The engine copies every draft to `D/reviewing/` before the batch, and a risk reviewer's `SPEC` finding is a `design-finding` question asked before the triage.
- **Fix.** The engine numbers every open finding (`P<n>` a premise row, `M<n>` a seams finding, `R<story>.<n>` a review finding, `F<n>` an amendment's `FIX:` line) in `D/findings/index.md`, which the one `triage` question names. The manager edits the contract and the entries, closes what is wrong (`CLOSE:`), and names each text a later story quotes in the contract. The engine then writes each story's `D/findings/S<id>.md` from what is still open and runs the fixers. A fixer reports what it left as `UNAPPLIED: <id>: <why>`; when any did, a second `triage` question settles each: `CLOSE:`, or `WAVE: <id>: <stories>`. Then the join and check once more, the seams re-check, the wave once (`D/findings/wave-S<id>.md`), the join and check again, and the risk re-check (`D/rechecking/`).
- **What is still open after the wave** is one `open-finding` question a finding, straight to the owner (P8).
- **A `**Parallel:**` pair** that the check or the seams findings refute is dropped by the manager in the question that reports it, and the draft's summary names it.
- **Commit.** The engine prices the draft (P10), writes the Design stage line above `## Stories` itself, joins and checks, and commits the plan by pathspec with the subject `docs(flow): draft <plan stem>`; a hook's refusal is `commit-failed`. The spec's answers were committed as they were recorded.
- **The summary.** The state keeps what the skill's hand-over said (what was drafted, each source's findings and how many were closed, fixed or left open, which stories the review read, the seams re-check's counts, the pairs dropped, the cost against the budget), `loom flow draft show` prints it, and part 3's second gate shows it.

#### P5 Questions in the draft

Every judgement of the draft is a question, so the judge's rules (two attempts, the check after an edit, the rejected edit saved, the tree check, the answer recorded in the spec) hold for all of them. Five kinds are new:

| Kind | Asked | Takes |
|---|---|---|
| `settle` | once, after the question round | a decision or `stop` |
| `triage` | before the fixers, and once more for what they left | a decision or `stop` |
| `plan-check` | a check failure or an entry line that is the skeleton's | a decision or `stop` |
| `form` | a landmine marker in a mechanical or brief story | `full`, a reason for the Form line, or `stop` |
| `open-finding` | a finding open after the wave | `accept`, a decision or `stop` |

The draft also asks `needs-context`, `premise-design`, `design-finding`, `agent-failed`, `usage-limit`, `tree-moved` and `commit-failed` as the run does. `settle`, `triage`, `plan-check` and `form` are managed; `open-finding` goes straight to the owner.

**An owner's answer is applied by the manager.** For a managed draft kind the answer the engine wants is the manager's `ANSWER:` after it has edited the skeleton. When the manager hands the question to the owner, the owner's answer is recorded in the spec's `## Answers` as part 1 records it, and the engine asks the same question again as its next round (`<key>:2`), whose manager call reads that answer and applies it. `stop` stops the draft at any round. A `form` question's first round always comes back as the owner's.

A story count over the profile's budget fails the skeleton check after a settlement; the manager is told to hand such a settlement to the owner, who gives a `**Size:**` reason or stops the draft to cut an epic.

#### P6 The agents and the tools (§13)

- **`flow:drafter`** gets a `rolePreamble` case and its definition the same lines: `ENTRY: <entry line>: <why it cannot hold>` and `UNAPPLIED: <finding id>: <why>`, a gap as `QUESTION:` before `STATUS: NEEDS_CONTEXT`, and no word of a hand-back or of SendMessage, which reaches no one in a headless run. Its tools and pins do not change.
- **The seams recon's lines**, given in the engine's brief and in `recon.md`: `FINDING <Critical|Important> Story <id>[, Story <id>…]: <the defect, citing both lines>`, with `ENTRY` after the ids when the finding is an entry's, a file outside every Files line reported against the story that should edit it, `FINDING none`, and a last `COVERAGE` line.
- **`flow:manager`**'s definition says "the plan or skeleton your brief names" and lists the settlement lines (`SETTLED:`, `CLOSE:`, `SPLIT:`, `FIX:`, `WAVE:`); `managerPreamble` with it.
- **The skeleton reviewer, the risk reviewer and the premise check** keep their formats, which already read by line, and get preamble cases that restate them.
- **`loom flow check-plan --skeleton --json <plan>`** is new: the spec, the part, the budget's draft figure, the count of contract lines, and each entry's id, title, tier, form, files, `Drafts after:` ids and the landmine markers its entry names. The engine reads the story list from it and from nothing else.
- Each definition change is recorded in `flow/PROVENANCE.md` with this date; no pin changes.

#### P7 The board and the cards

Decided with the owner: the board shows a draft's phase line and its cards, and no rows.

- `flowview.Summary` gains `Kind`, `run` or `draft`, saying which engine its run, engine job, status, phase and open question are; a plan's draft is shown until a run of the plan exists. The phase is the engine's (`questions`, `settling`, `drafting 4 of 9`, `checking`, `reviewing`, `fixing`, `committed`).
- `AnswerFlow`, `ResumeFlow`, the automatic resume and the pricing take their subcommand (`run` or `draft`) from the summary's `Kind`. Nothing is added to `Core`'s interface or to the web routes.
- The `drafts-state` document is the engine's state rendered as the table `STATE.md` held, and the old `STATE.md` when a drafts directory has no engine state.
- The PWA's question kinds gain the five of P5; its lost-engine hint names the right command; the end of a draft pushes `<plan title>: drafted` once, as the end of a run pushes.
- The TUI's overlay takes any card and needs no change.

#### P8 The open-finding card

Decided with the owner: `accept` leaves the finding, since the run reviews every story in full; `stop` stops the draft; a typed decision is recorded in the spec's `## Answers` and goes, as `D/findings/owner-S<id>.md`, to one fresh fixer for each story the finding names. Those fixes are joined and checked once and get no further review; a check that fails then is a `plan-check` question.

#### P9 The lost engine and the end

- The daemon resumes a lost draft engine once, by the rules of part 1's answers (the 24 hours, once per loss), through `loom flow draft resume <id> --auto`.
- `loom flow draft cancel` stops the engine and its agent runs and leaves the drafts and the plan file as they are.
- `/flow:draft` checks that the repo has no roster of its own and that the plan is under the worktree, runs `loom flow draft start`, names the board, and ends.

#### P10 Costs (§14)

`loom flow costs draft <id> [--json]` prices a draft from its agent records as `costs run` prices a run: a row a role, the manager's among them, each story's from its step names, the per-form split from the stories' forms, with the manager, the skeleton review, the seams recon and the premise checks in no form. The Design stage line becomes `**Design stage:** draft run <id>, <start> to <end> UTC: …`, with `manager $<X>` after the risk review's figure; every reader takes both shapes, and `costs design` excludes nothing for a draft run, which leaves no session of its own.

#### P11 Bounds

- A question round, a drafting wave and a fix round each run every story's agent at once: the work queue admits them as it admits any agent job.
- A managed question gets two manager attempts a round and at most five rounds; the fifth round's hand-over is the owner's to answer or stop, with no further manager call.
- A fresh agent replaces one whose file fails its shape check once; the second failure is `agent-failed`.
- The gap loop of a wave ends after three passes; a drafter still at NEEDS_CONTEXT then is `agent-failed`.
- An answer is at most 48 KiB, as a run's.

#### P12 Rules and docs

`internal/flowcore` and `internal/flowdraft` each get a `CLAUDE.md` and a `README.md`, a row in `docs/ARCHITECTURE.md`, and a `TestMain` that isolates loom's dirs. `internal/cli/CLAUDE.md` and `core/CLAUDE.md` have no room: a rule that today names `loom flow run` is reworded to cover both engines within its budget, and supporting text goes to `docs/claude/flow-agent-jobs.md`.

### Part 3 settlements (2026-11-30)

From a recon of the tree as parts 1 and 2 landed (main at 5ca25d7d) and decisions made with the owner the same day. Where one differs from §15–§20, it holds. Sections are numbered T1 to T12.

**What the recon found.** The daemon persists no flow state: `flowview.Find` re-reads each worktree's `<state>/runs` and `<state>/drafts` on every flow look, and `<state>` is per worktree (the profile's `paths.state`, else `<git-dir>/flow`). Every command the daemon runs for a flow (`AnswerFlow`, `ResumeFlow`, the automatic resume) takes its environment from the session: `LOOM_FLOW_ROOT`, which names a copy of the plugin in the session's hooks folder that a resume or a kill of the session deletes, and the hook launch id, which lives in memory only, so after a daemon restart a paused session has none (`errLaunchNotAdopted`). A pause spares the engine's and the agents' jobs (`cancelOwnerJobs` skips `KindRun` and `Run != 0`). Nothing refuses a `loom flow` command inside an agent's run; `LOOM_FLOW_AGENT` marks one. A message to a paused session is refused. The engine-lost card is already a card that is no engine's question. The two skills are named by no Go string: the removal is the two `SKILL.md` files, one test assertion, the session context's fragment, the plugin's manifest, Python tool strings, two agent descriptions and docs. `core/CLAUDE.md`, `internal/cli/CLAUDE.md` and `internal/web/CLAUDE.md` are within 35, 34 and 125 bytes of their budgets. Part 2's three Minors (the literal `Decision: continue`, the estimate's overhead, `draftUnfinished`) are still in the tree.

#### T1 The record (§15)

Decided with the owner: the record lives in the worktree, beside the engines' state, and only the daemon writes it.

- A new package, `internal/flowpipe`, holds the record's type, its load and save, and the rule that moves it (T5). The record is `<state>/pipelines/<id>.json`, written whole to a temporary file and renamed, with a `version` field; a record of a newer version is read for its cards and never written.
- A pipeline's id is the plan's stem, then `<stem>-2` and on, free only when no record in the worktree holds it.
- It holds the state; the plan and spec, repo-relative and clean; the design session's `InstanceID`, title and Claude account; the pipeline's launch id (T3); the draft's id and the run's id; the Part line; the times of each move; whether an ended record was dismissed; the last gate action's failure; and what the first gate's card shows (T6).
- A worktree has at most one live pipeline (any state before `ended` or `cancelled`), as it has at most one live engine. Ended and cancelled records stay, and a later submit of the same plan takes the next id.
- The daemon writes records from jobs, never from the loop's goroutine, one write at a time per pipeline.
- `flowview.Find` reads the records with the engine states, and `Summary` gains the pipeline's id, state and card data. Every client gets them through `FlowSummary`, with no new event or view.
- A record that fails to decode, is over 256 KiB, or names an engine state that is gone is kept and shows as a `pipeline-unreadable` card (T6) with its path and the reason. No word acts on it, and no gate of that worktree's pipeline moves until it is fixed by hand.

#### T2 Submit (§16)

- `loom flow submit <plan>` refuses unless `check-plan --skeleton` passes, the skeleton has its `**Budget:**` line, the spec and the skeleton are committed and the tree is clean, the permission mode is `auto` or `bypassPermissions` (`checkAgentMode`), and `loom flow conf doctor` passes. It also refuses when the repo defines its own roster (`.claude/agents/plan-execution-supervisor.md`), the check the removed skills made.
- It then calls `Core.SubmitFlow`, the one method part 3 adds to `Core`, with its `$LOOM_LAUNCH`, the worktree, the plan and spec, the skeleton's JSON (`check-plan --skeleton --json`) and the text `loom flow estimate` prints. The daemon refuses a launch no served session holds, a worktree that is not that session's, and a worktree with a live pipeline; otherwise it writes the record as `submitted`.
- The command prints that the first gate is on the board and that the session ends its turn there.

#### T3 The pipeline's launch and environment

- At approval the daemon mints the launch id `pipeline:<id>` and stores it in the record. `instByLaunch` resolves a `pipeline:` launch through the served records to the record's session, so every job the pipeline's engines queue is owned by the design session across daemon restarts. A kill of the session cancels them as it cancels its own jobs; a pause spares them as today.
- Every command the daemon runs for a pipeline (the draft's and the run's start, answer, resume, the automatic resume, cancel) takes its environment from the record: `LOOM_FLOW_ROOT` naming the pipeline's flow copy (T4), `LOOM_LAUNCH` the pipeline's launch, and the account's environment from the record's account. It never reads the instance's launch or flow root, so `errLaunchNotAdopted` never holds for a pipeline.
- A flow look matches an engine state to its pipeline by the id `--pipeline` stored in it (T5), never by the plan's path or a start time.

#### T4 The flow copy (§19)

- At approval the daemon writes `flow.Write`, from its own build, into `<git-dir>/loom-flow/<id>/`: outside the tree, so the tree stays clean whatever `paths.state` says, and gone with the worktree.
- Every agent of the pipeline, the draft's and the run's, runs from it. A resume or a kill of the design session leaves it, and an upgrade of loom during the pipeline changes no prompt.
- It is written again by each `approve` (a retry after a failed start), and removed when the record moves to `ended` or `cancelled`, or is removed by a send-back.

#### T5 The gates and the moves (§17, §18)

- **`approve`** (the first gate): the daemon writes the flow copy, then pauses the design session by its `InstanceID` and waits for the pause's completion. A session already paused is not paused again. A pause that fails starts nothing, and the card shows why. It then runs `loom flow draft start <plan> --pipeline <id>` in the worktree with the record's environment; the record moves to `drafting`. A start that refuses leaves the record `submitted` with the start's own text on the card. The session stays paused, and `approve` can be retried.
- **`send back`** (the first gate, typed text): delivers the note to the design session as a message and removes the record. A session that is not live refuses it; the card says to resume the session first.
- **`start`** (the second gate): runs `loom flow run start <plan> --pipeline <id>` with the record's environment; the record moves to `running`. A start that refuses leaves it `drafted` with the reason on the card.
- **`cancel`** (both gates; `loom flow cancel <plan>` in any state before `ended`): runs the live engine's `loom flow draft|run cancel <id>` when one is live, then moves the record to `cancelled`. A cancel that fails leaves the record's state, with the failure on the card.
- **`--pipeline <id>`** is new on `loom flow draft start` and `loom flow run start`, stored in the engine state's `Common`, and printed by `show`.
- **The moves** are made on a flow look, from the engine states, and are idempotent, so a daemon restart needs no replay of the pipeline: `submitted` → `drafting` when a draft state names the pipeline (an approve whose record write was lost), `drafting` → `drafted` when that draft is done, `drafting` → `ended` when it is stopped, cancelled or failed, `drafted` → `running` when a run state names the pipeline, and `running` → `ended` on any end of the run. An ended record keeps the engine's status as its outcome.
- **A daemon restart** resumes a pipeline's lost engine by part 1's rules (within 24 hours of the state's last save, once per loss), with the record's environment.
- **Timeouts.** A pipeline's start commands run under a 5-minute bound of their own; answer, resume and cancel keep `flowActTimeout`.
- A gate's action checks the record's session still holds the worktree before it acts, and a record whose session is gone gets no action.

#### T6 The cards

Four card kinds are added beside the engine's questions and `engine-lost`. A card's `Text` carries its body as plain lines, which the PWA shows preformatted.

| Kind | Shown | Key | Words | Free text |
|---|---|---|---|---|
| `gate-draft` | `submitted` | `gate:<id>:submitted` | `approve`, `cancel` | the send-back note |
| `gate-run` | `drafted` | `gate:<id>:drafted` | `start`, `cancel` | no |
| `pipeline-ended` | `ended`, not dismissed | `ended:<id>` | `done` | no |
| `pipeline-unreadable` | T1 | `pipeline:<record path>` | none | no |

- `gate-draft` shows the stories (id, title, tier, Form), the estimate's text and the Budget line, from what the submit stored. `gate-run` shows the draft's summary from its state (what was drafted, each source's findings and how each was settled, which stories the review read, the pairs dropped) and its cost against the budget. `pipeline-ended` shows the outcome and the run's cost as the board prices it against the run's budget, with the plan and the record as its paths, and for part N of M with N below M: merge this part, then start part N+1's design session. `done` marks the record dismissed. A `cancelled` record shows no card.
- While an engine runs, its own cards show as today, and the board's phase line names the pipeline's state.
- The words travel through `AnswerFlow`, which routes a key starting `gate:` or `ended:` to the pipeline and every other key to the engine as today: no route or method is added for them. A key whose state has moved on is refused with the record's state, so no word lands on a gate its sender did not see.
- Every pipeline card counts as `NeedsYou`. The PWA pushes once per card key, as it pushes a question. For a pipeline's engines, the push that a draft ended and the push that a run ended are replaced by the `gate-run` and `pipeline-ended` pushes, so nothing is pushed twice.
- The TUI's overlay takes any card, and needs only the new kinds' labels.
- Bounds: a send-back note is at most 48 KiB, as an answer is; the estimate's text the record stores is at most 16 KiB, and a submit with a longer one is refused.

#### T7 Who passes a gate

Decided with the owner: gates are passed from the board, the TUI's overlay, or a shell outside loom.

- `loom flow approve <plan>`, `loom flow send-back <plan> --note <text>`, `loom flow start <plan>` and `loom flow cancel <plan>` resolve the session whose worktree holds the plan and the key from its summary, then call `AnswerFlow`. Each refuses in any process loom launched: when `LOOM_LAUNCH`, `LOOM_FLOW_AGENT`, `LOOM_FLOW_RUN`, `LOOM_JOB` or `LOOM_DAEMON_CHILD` is set. That includes the design session itself and a `!` command typed in a loom pane.
- `loom flow submit` is the design session's and is not refused there.
- `loom flow pipelines` lists the worktree's records and their states, read from the files, with no daemon call.

#### T8 The removal (§20)

From the recon's sweep:

- **Deleted:** `flow/plugin/skills/draft/` and `flow/plugin/skills/run/`. `flow/embed_test.go` checks `skills/init` in their place. `flow/plugin/.claude-plugin/plugin.json`, `flow/README.md` and `flow/CLAUDE.md` name the skills that are left. `flow/PROVENANCE.md` gets a removal row and keeps its history.
- **The supervised option** in `session/loom_context_flow.md` and `flow/plugin/docs/dispatch.md` becomes: a skeleton now, then `loom flow submit <plan>`; the owner approves it on the board, the draft engine drafts it, and the owner starts the run from the board. The label "3. Supervised" stays. The context's skill list and "owner's to type" line name `/flow:init` and `/flow:retro` only. `dispatch.md`'s fresh-session passage and the design session's last step hand over through submit, its two engine sections drop the skill names from their headings, and a plan written by hand is run with `loom flow run start <plan>` from a session.
- **Reworded:** `/flow:init`'s output; `USAGE.md`'s supervised section and its CLI table; `docs/ARCHITECTURE.md`; `docs/claude/flow-agent-jobs.md`; the READMEs of `internal/flowrun` and `internal/flowdraft`; `flow:risk-reviewer`'s and `flow:skeleton-reviewer`'s descriptions; `flow/plugin/docs/records.md`; the user-visible strings of the Python tools and the CLI (`plan-review`'s help, `draft start`'s refusal).
- **Kept:** every reader of the older `**Design stage:** /flow:draft session …` shape, the `STATE.md` reading of older drafts, and text that describes what an older draft did.

#### T9 Part 2's Minors

Decided with the owner: one story.

- An owner's `continue` on a draft's `design-finding` or `premise-design` reaches the fixer as an instruction to go on as the draft stands, never as the line `Decision: continue` (`internal/flowdraft/review.go`, `handle.go`).
- `loom flow estimate` adds the draft overhead for every draft-run record, not only when the record has per-form draft figures (`flow/lib/plan_estimate.py`).
- `draftUnfinished` (`internal/flowview/stages.go`) holds only for a draft that runs or is parked, so an ended draft's stage shows ended.

#### T10 Rules and docs

`internal/flowpipe` gets a `CLAUDE.md`, a `README.md`, a row in `docs/ARCHITECTURE.md` and a `TestMain` that isolates loom's dirs. The rules that only the daemon writes a record, that a pipeline's commands take the record's environment, and that gate commands refuse inside loom live there. `core/CLAUDE.md`, `internal/cli/CLAUDE.md` and `internal/web/CLAUDE.md` gain no bytes: a rule there that part 3 changes is reworded within its budget, and supporting text goes to `docs/claude/flow-agent-jobs.md`.

#### T11 Tests

As the spec's Tests section, and with both sides pinned: a submit that refuses and one that passes; a gate command refused inside loom and allowed outside; an approve whose pause fails and starts nothing; a start that refuses and leaves the gate; each move of T5 from engine states, with a record write lost before it; a `pipeline:` launch resolving to its session, and a kill cancelling its jobs; a resume of the design session leaving the flow copy; a stale gate key refused. The e2e test drives submit, approve, the draft, the second gate and the run with a stub agent runner on a private tmux server.

#### T12 Bounds

A record is at most 256 KiB; a send-back note 48 KiB; the stored estimate 16 KiB; a pipeline's start command 5 minutes. A worktree has one live pipeline. An ended pipeline's record stays until the worktree goes.

## Answers

Settled while part 1 was drafted, 2026-11-25. Where one differs from a section above, the answer holds.

- **§6, `usage-limit` (the owner).** The engine answers `wait` by itself only when the reset time is known and this is the first time that reset was hit. An unknown reset, and the same reset hit twice, park as an owner card: the queue cannot hold the retry there, and an automatic `wait` would loop, dispatching an agent job each time until the reset.
- **§4, a lane track (the owner).** During a parallel pair a lane track's question skips the manager and parks as an owner card: the manager would run in the session's worktree while the main track's developer edits and commits there.
- **§5, a rejected plan edit (the owner).** When the manager's plan edit fails `check-plan`, or changes the story list, a second time, the engine saves the edit as a diff file beside the manager step's record, restores the plan to HEAD, and parks with the diff's path on the card. The tree stays clean and the edit is kept.
- **Story 5's Form (the owner).** It stays brief; the names contract fixes the push kinds' once-keys, their first-projection baseline and the routes' refusal status.
- **§5, "anything else changed by a manager step" (the manager, from the spec's wording).** The engine reads the changed paths before the step and after it, and judges only the paths the step added: a developer's uncommitted work from before the step is not the manager's.
- **§8, a cancelled run's record (the manager, from §8's intent).** `loom flow run cancel` commits the record's copy by pathspec as the engine's command does, so the next start finds a clean tree.
- **§4, a run with no spec (the manager, fail closed).** There is no prefix and nowhere to record an answer, so every question parks for the owner with no manager call.
- **§7, the daemon's commands (the manager).** `AnswerFlow`, `ResumeFlow` and the automatic resume run their command with the session's launch environment (its flow root, its launch id and its account), and refuse with a reason when the session has none: the engine job the command queues copies that environment, and dies at start or runs ownerless without it.
- **§8, judging a lost engine (the manager).** `resume --auto` is the judge, under the run's lock: it does nothing when the engine is not lost, and records the automatic resume only when it queues one. The `engine-lost` card shows only after that command has failed or refused for a run already resumed once, so an ordinary park never shows it.
- **§8, which lost engines are resumed (the owner).** The daemon resumes by itself only a run whose state was last saved within the past 24 hours. An older lost run gets the `engine-lost` card and no command: a run the owner walked away from is never restarted.
- **§8, "once" (the owner).** The automatic resume is once per loss, not once per run: the engine clears the mark on its first save after a step it dispatched ends, so a later loss is resumed again, and an engine that dies before it advances is not.
- **§5, the plan's and the spec's paths (the manager).** `loom flow run start` stores both repo-relative and clean, however they were typed: the engine compares them with git's paths, and a mismatch would read every plan edit as a stray file.
- **§7, the binary the daemon's commands run (the manager, from the join's rule that a loom inside loom never replaces the daemon).** A flow command the daemon runs (`AnswerFlow`, `ResumeFlow`, the automatic resume, `flow costs`) carries `LOOM_DAEMON_CHILD=1` in its environment, and `replaceGuard` refuses whenever it is set, whatever `TMUX` says: after an in-place rebuild the binary at the daemon's path is a newer build, and its join would otherwise stop the daemon that spawned it and is waiting on it. The command's join then uses the older daemon as it is when the protocol is the same (`useOlder`), and is refused with the join's own text when it is not.
- **§7, how far `LOOM_DAEMON_CHILD` travels (the manager).** It marks the one process the daemon runs and goes no further: the environment of a job that process queues (the engine, and so every agent and gate) does not carry it, and a loomdev sandbox strips it with the host's other links, so a sandbox started under a run still replaces its own daemon.

Settled while part 2 was drafted, 2026-11-26. Where one differs from a section above, the answer holds.

- **P3, Story 1's and Story 8's Form (the owner).** Both are full: Story 1 adds `Track.Each` and `Hooks`, new concurrency code no move covers, and Story 8 changes the commands the daemon runs and which state a plan's card shows.
- **P3, P9, a new start after a draft ended (the owner).** `loom flow draft start` takes a drafts directory that is empty or absent. A non-empty one that an ended draft state of the same plan names is moved aside to `<dir>.<that draft's id>`, kept and reported in the start's output; any other non-empty one (an older `/flow:draft`'s, with or without an `S<id>.md`, or a live draft's) is refused. Nothing is adopted or deleted, and `profile.md` is written once per draft, into the directory that draft started with.
- **P3, one engine per worktree (the owner).** `loom flow run start` and `loom flow draft start` each refuse while any run or any draft in the state dir has not ended, as `run start` refuses a second run today. Each takes `runs.lock` and then `drafts.lock` for its checks, and an id is free only when neither a run state nor a draft state holds it, so a run and a draft never share an id or a step name in `<state>/agents/`.
- **P11, the fifth round (the owner).** The fifth round's card of a managed draft question takes `stop`, or `continue` once the owner has edited the skeleton by hand; `loom flow draft answer` refuses anything else there. On `continue` the engine runs the question's check on the skeleton as it stands (the skeleton check, and the story-list rule outside the settle) and goes on; a check that fails parks the same card again with the failure. `continue` means the same at an earlier round.
- **P5, a settlement over the story budget (the manager, from P5's "hand such a settlement to the owner").** In the draft, a manager step that hands its question to the owner is not held to the check or to naming every finding, and its skeleton edit stays as it is for the next round, whose manager call reads the owner's answer and finishes it; `stop` leaves the skeleton as the hand-over left it. A `form` question goes to the manager like any managed kind, and the manager's definition has it hand the first round over.
- **P4, P11, texts too long for a job's argv (the manager).** The engine never puts the settlement's diff or a questions file into a brief: it writes the diff to `D/settled.diff` and a brief or a question names paths. A job's argv is capped at 64 KiB and a brief at 48 KiB.
- **P7, which engine a plan's summary shows (the manager, from P7's "until a run of the plan exists").** The state with the later start, a run's or a draft's; a plan drafted again after a run ended or was cancelled shows the draft, and its cards and its resume are the draft's.
- **P3, `continue` on a draft's `tree-moved` (the manager).** A draft's plan file is modified until the commit, so the draft's tree check and `loom flow draft answer`'s `continue` look at every path but the plan file.
- **P4, a split (the manager).** The question round always runs over the story list as the start read it, which the engine memoizes; the settled list is memoized after the settle, and a split's second half is a fresh drafter under its own id.

Settled while part 2 was built, 2026-11-27. Where one differs from a section above, the answer holds.

- **P8, P4, a check failure still open (the owner).** `accept` is for a finding the run's review can still catch; a plan that fails `check-plan` can be neither committed nor run. An `open-finding` card whose finding is a `check-plan` failure takes a typed decision (one fresh fixer for each story it names, as P8) or `stop`; an `accept` parks the same card again and says why. The commit's last check places a failure as the join and check places one: a line inside a story's draft is that story's `open-finding` card, and only a line in an entry or above the marker is a `plan-check` question for the manager. P8's "a check that fails then is a `plan-check` question" holds for the head alone.
- **P5, P11, the words of a draft's question (the manager, from the fifth-round answer's "`continue` means the same at an earlier round").** Every question the draft engine asks through its rounds (`settle`, `triage`, `plan-check`, `form`, `needs-context`, `premise-design`, `design-finding`) takes a decision, `continue` or `stop`, and `form` also `full`. `accept` is not a word there, since `continue` already means "go on as it stands": the CLI refuses it and the card offers no button for it. On a drafter's gap, `continue` resumes the drafter told to go on without an answer. The run's kinds keep their words.
- **P10, what a draft's forms hold (the manager, from P10's "in no form").** A form's figure in a draft run's Design stage line is its stories' drafters and fixers alone. The risk review, the skeleton review, the manager, the seams recon and the premise checks are in no form, each with its own figure, so the estimate adds the risk review once; `loom flow estimate` reads a draft run's manager, recon and premise figures as one overhead term a story.
- **§14, P10, the starting session (the manager, from §14's "with no session to price").** `loom flow costs draft` prices agent records only. The session that started a draft stays in the state's managers, which the cards use, and its transcript is never priced as the draft's.
- settle:1 (settle): Settle the skeleton after its question round. The questions files, one a story: - Story 1: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S1.md - Story 2: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S2.md - Story 3: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S3.md - Story 4: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S4.md - Story 5: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S5.md - Story 6: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S6.md - Story 7: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S7.md - Story 8: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S8.md - Story 9: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/questions/S9.md The skeleton review, its findings numbered: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/findings/skeleton.md Report a SETTLED: or CLOSE: line for each of K1, K2, K3, K4, K5, K6, K7, K8, K9, K10, K11, K12. A SPLIT: line names every split the skeleton now holds, including one you made in an earlier round of this question. -- manager: **T3, T1, the pipeline's launch (the manager, settling the skeleton review's K1 and K2).** The launch is `pipeline:<InstanceID>:<id>`, not `pipeline:<id>`: a pipeline id is unique only in its worktree and a launch is global to the daemon. The daemon resolves it only through a table of live records' launches, set when approve mints one and from each flow look; a job submitted under it before the session's first look after a restart is held until that look, and an unresolved one is refused, never queued ownerless. **T4, T5, the flow copy's removal (K4, K7, K8).** The copy of an ended or cancelled record is removed only once its engine's job has ended in the queue, since the engine command's last step still needs its flow root, and only through `flowpipe.RemoveCopy`, which proves the path is `<git-dir>/loom-flow/<plain id>`; a record's id is a plain name equal to its file's stem. **T1, ids (K6).** A new id also skips every id an engine state names. **T1, T2, T5, writes (K3, K11, K12).** Every write of an existing record re-loads it in its job, one at a time per record; one gate action and one submit run at a time per pipeline and per worktree. **T3, T6, a run started by hand (K5).** The pipeline's environment, ended card and dropped pushes apply only to an engine whose state names that pipeline. **T7 (K9, closed).** The gate commands' guard stays the refusal on the five environment variables, as decided with the owner; it stops an accident, not an agent that strips its environment on purpose. **No split** was proposed or made.
- entry:3:1 (plan-check, Story 3): The drafter of Story 3 reports entry lines that cannot hold: - Story 3 **Files**: `internal/flowview/pipeline_test.go` is created, not modified. Also, `docs/specs/protocol.md` is regenerated in Task 3.4 with `go test ./core/rpc -run TestProtocolReference -update`, not by hand. `internal/flowcore/state_test.go` does not exist yet, so it is created too. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 3's Files (the manager, on the drafter's entry report).** A Files line names every path a story touches, created, modified or regenerated alike; the plan's File structure section marks which are new or generated. Story 3 creates `internal/flowview/pipeline_test.go` and `internal/flowcore/state_test.go` and regenerates `docs/specs/protocol.md` with `TestProtocolReference -update`, as the repo's rule against editing generated files requires.
- entry:4:1 (plan-check, Story 4): The drafter of Story 4 reports entry lines that cannot hold: - Story 4 **Files** `core/flows.go`: `flowState` needs a `submitting bool` field, the per-worktree hold on a submit in flight; a worktree is one session's, so the hold lives on the session's state. - Story 4 **Files** `core/model.go`: `Deliver` needs a `case flowSubmitResult` to clear the hold; without it the result logs `deliver.unknown_result`. - Story 4 **Files** `core/requests.go`: `outcome` needs a `case flowSubmitResult` so the Reply carries the job's refusal. - Story 4 **Developer**: `flow:intermediate-dev` holds. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 4's Files (the manager, on the drafter's entry report).** Story 4 also edits `core/flows.go`, `core/model.go` and `core/requests.go`: the per-worktree hold on a submit in flight is `submitting` on the session's `flowState` (a worktree is one session's), `Deliver` clears it on the job's `flowSubmitResult`, which would otherwise log `deliver.unknown_result`, and `outcome` puts that result's refusal on the Reply.
- entry:5:1 (plan-check, Story 5): The drafter of Story 5 reports entry lines that cannot hold: - Story 5 **Files:** `core/model.go`: two `Deliver` cases (`pipelineSaveResult` in Task 5.2, `copyRemoveResult` in Task 5.4) are needed; Story 4 edits the same switch, so the cases anchor by name. - Story 5 **Files:** `core/queue_requests.go`: `SubmitJob` must call `holdSubmit` (Task 5.3); `submitJob` itself is in `queue_ops.go`. - Story 5 **Files:** `core/queue_ops_test.go`: the file doesn't exist; the launch and held-submission tests sit in `core/flow_pipeline_test.go`, so drop it from the line. - Story 5 **Files:** `core/CLAUDE.md`: 35 bytes of room, so the only edit is adding `savePipeline` to the "A `Job` reads no model state" rule (+16 bytes). The supporting text goes to `docs/claude/flow-agent-jobs.md`. - Story 5 **Developer:** `flow:intermediate-dev` holds. The story holds no landmine marker: the `os.RemoveAll(` is in Story 2's `RemoveCopy`, which this story only calls. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 5's Files (the manager, on the drafter's entry report).** Story 5 also edits `core/model.go` (the `Deliver` cases for `pipelineSaveResult` and `copyRemoveResult`, anchored by name because Story 4 edits the same switch) and `core/queue_requests.go` (`SubmitJob` holds a `pipeline:` submission through `holdSubmit`; `submitJob` stays in `core/queue_ops.go`). It does not touch `core/queue_ops_test.go`, which does not exist: its launch and held-submission tests sit in `core/flow_pipeline_test.go`. Its one `core/CLAUDE.md` edit names `savePipeline` in the rule that a job reads no model state (16 of the 35 bytes of room, per T10), and the supporting text goes to `docs/claude/flow-agent-jobs.md`. The story holds no landmine marker, since the `os.RemoveAll(` is in Story 2's `RemoveCopy`, which Story 5 only calls.
- entry:6:1 (plan-check, Story 6): The drafter of Story 6 reports entry lines that cannot hold: - Story 6 **Files**: lacks `core/model.go` (one `Deliver` case for the gate result, Task 6.1) and `core/README.md` (a `flow_gates.go` row, Task 6.7); `core/flow_cards_test.go` is listed but untouched, since the tests sit in `core/flow_gates_test.go`. - Story 6 **Interfaces**: `AnswerFlow` takes the word or the note through `answer`, a word being a trimmed, case-folded match, so the CLI's `send-back` refuses a note equal to a word. Also exposes `pipelineStartTimeout`, `sendBackHeader`, `gateFresh` and the seams `runPipelineStart`, `writeFlowCopy`, `gatePause`, `findGateTarget` and `sendGateWord`. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 6's Files and names (the manager, on the drafter's entry report).** Story 6 also edits `core/model.go` (the gate result's `Deliver` case, anchored by name beside Story 4's and Story 5's) and `core/README.md` (a `flow_gates.go` row), and does not touch `core/flow_cards_test.go`: its tests sit in `core/flow_gates_test.go`. The contract names its private `sendBackHeader`, `gateFresh` (every acting gate job's first step: load, `Move`, then the key check, its errors refusals that save no `Failure`) and the test seams `runPipelineStart`, `writeFlowCopy`, `gatePause`, `findGateTarget` and `sendGateWord`. Because `AnswerFlow` reads an answer that trimmed and case-folded equals a gate word as that word, `loom flow send-back` refuses such a `--note` before any daemon call.
- entry:7:1 (plan-check, Story 7): The drafter of Story 7 reports entry lines that cannot hold: - Story 7 **Files**: the three webshot fixtures and the flow tests are listed, but `flows.test.tsx` holds no whole-summary literal (it derives from `fixtureFlows()`), so it needs no change. Other test literals that `pnpm run typecheck` flags also need `pipeline: null`. - Story 7 **Verify**: it already covers `pnpm run check`, but nothing runs `go generate ./internal/web`. Task 7.1 runs it, and `TestContract_GeneratedFilesAreFresh` inside the `./internal/web/` test catches it if skipped. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 7's Files and Verify (the manager, on the drafter's entry report).** Story 7 does not touch `internal/web/ui/src/panels/flows/flows.test.tsx`: the UI's tests build their flow summaries from the three webshot fixtures, which gain `"pipeline": null`, and a whole-summary literal that `pnpm run typecheck` still flags gains it in a file the story reports as a deviation. `internal/web/api.fields`, `docs/specs/web-api.md` and `gen.ts` are regenerated by `go generate ./internal/web`, never by hand; the Verify line stays as it is, since `TestContract_GeneratedFilesAreFresh` in `go test ./internal/web/` fails on a stale one and a gate rewrites no file.
- entry:8:1 (plan-check, Story 8): The drafter of Story 8 reports entry lines that cannot hold: - Story 8 **Files:** `flow/lib/plan_review_test.py`, `internal/cli/flow_test.go`, `internal/cli/flow_draft_test.go` and `session/loom_context_test.go` are missing from the list, though tasks 8.2, 8.4 and 8.5 edit them for their tests. - Story 8 **Interfaces:** it says "none", but the story also uses Story 3's `show` line `pipeline: <ID>` and its `--pipeline` flag, which the dispatch guide's draft-engine text mentions. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 8's Files and Interfaces (the manager, on the drafter's entry report).** Story 8 also edits the tests that pin the strings it rewords: `flow/lib/plan_review_test.py`, `internal/cli/flow_test.go`, `internal/cli/flow_draft_test.go` and `session/loom_context_test.go`, all run by its Verify line as it stands. It exposes nothing, and uses, beside the names of Stories 4 and 6's commands, Story 3's `--pipeline` flag and `show` line `pipeline: <ID>`, which the dispatch guide's draft-engine text names.
- entry:9:1 (plan-check, Story 9): The drafter of Story 9 reports entry lines that cannot hold: - Story 9 **Files**: add `e2e/testdata/flowstub/S1.md`. It is the stub drafter's finished draft of the one story, copied into the drafts directory; it is not in the entry's list. - Story 9 **Interfaces**: the stub drafter also reads the draft engine's brief sentences ("Question round: write only <path>", "If <path> already holds a draft") and the `loom job list` OWNER column. Neither is a named contract item, so a reword of those briefs in another story breaks the stub. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: **Story 9's Files and the texts its stub reads (the manager, on the drafter's entry report).** Story 9 also creates `e2e/testdata/flowstub/S1.md`, the stub drafter's finished draft of the one story, copied into the drafts directory. Its stub tells a drafter's question round from its drafting by two sentences of the draft engine's briefs (`Question round: write only <path>, then report.` and `If <path> already holds a draft, finish it against the settled contract without redoing what is there.`, `internal/flowdraft/briefs.go`), and its test reads a job's owner from the `OWNER` column of `loom job list`; the names contract pins all three as landed texts no story of part 3 rewords, Story 8's removal among them, since a reword would break the e2e test silently.
- check:1:head:1 (plan-check): A check on the plan fails outside every story's draft: - plan:187 | STALE | COSMETIC | core/view.go:234 is the last line; the cited span 100-234 is what exists | `core/view.go:100-234 - plan:200 | STALE | COSMETIC | core/flow_cards.go:499 is the last line (end of `deliverFlowAuto`) | `core/flow_cards.go:300-499 - plan:200 | STALE | COSMETIC | core/watch_actions.go:580 is the last line; 581-590 do not exist | `core/watch_actions.go:560-580 - plan:213 | STALE | COSMETIC | internal/web/unions.go:131 lists the flowcore card kinds, and the file ends at 134 | `internal/web/unions.go:120-134 Amend the entry, the names contract or the plan's head so that the check holds, and answer with what you changed. A **Parallel:** pair the check refutes is dropped from the **Parallel:** line (its stories then run in order), and the draft's summary names it. A landmine marker in a light story is made deep, or kept light with a reason in its Review line that names the marker. -- manager: **Stories 5, 6 and 7's Reading spans (the manager, on the premise check's four COSMETIC stale flags).** A Reading span ends at its file's last line: Story 5 reads `core/view.go:100-234`, Story 6 `core/flow_cards.go:300-499` and `core/watch_actions.go:560-580`, and Story 7 `internal/web/unions.go:120-134`; each span overran its file by one to ten lines, and the code each story is pointed at is unchanged.
- spec:3:1:1 (design-finding, Story 3): The plan review of Story 3 found code that follows the spec or the entry, and the spec or entry is what is wrong (plan line 509, draft line 32): the contract's `--pipeline` line (plan:72) lists the refusals as plan, state, newer and unreadable only, so any process in the worktree passes, including the live design session while the record is `submitted`; its start is moved to `drafting` with `Approved` set though the owner never approved, and the pipeline's environment later points at a flow copy that was never written; add a refusal unless `rec.Launch` is non-empty and equals `$LOOM_LAUNCH` (approve saves the launch before the start, Story 6 step 4), and pin both sides in the refusal table Settle it as a design question: decide what the code must do, and write the decision where the story's drafter reads it (the names contract or the entry); its fixer is given your answer. -- manager: **T5, T7, who may start an engine with `--pipeline` (the manager, from §17's "No agent can pass a gate", on Story 3's plan review).** `loom flow draft start --pipeline` and `loom flow run start --pipeline` refuse, beside a record that is missing, unreadable, newer, another plan's or in the wrong state, one whose `Launch` is empty or is not the command's `$LOOM_LAUNCH`. Approve saves the pipeline's launch before it runs the start and the daemon runs both starts under that launch, so only the daemon's start after an approve passes; without the check the design session could start the draft of a `submitted` record itself, and the look would move it to `drafting` as approved, with no flow copy written. Like T7's guard, it stops an accident, not a process that sets its environment on purpose.
- triage:1 (triage): Triage the findings of the draft before its fixers start: /tb/Source/Personal/loom/.loom/worktrees/aidanb/enforced-flow_18eb497d40b4e6b2/.flow/drafts/2026-11-30-flow-pipeline-part-3/findings/index.md lists them, numbered, each with its source, the stories it names and where it is (F1, F2, F3, F4, P10, P11, R2.1, R2.2, R2.3, R2.4, R2.5, R2.6, R2.7, R3.1, R3.2, R3.3, R3.4, R4.1, R4.2, R4.3, R4.4, R4.5, R5.1, R5.2, R5.3, R5.4, R5.5, R5.6, R6.1, R6.2, R6.3, R6.4, R6.5, R7.1, R7.2, R7.3, R9.1, R9.2, R9.3, R9.4, R9.5, R9.6). Write each cross-story decision into the names contract. Name there each text a later story quotes from an earlier one (its "current" block): every fixer leaves a named text unchanged, so fixers working at once can't break a later story's quote. A finding that names a story's entry (marked entry) is yours: amend the entry. Report `CLOSE: <finding id>: <why it is wrong>` for each finding that is wrong; a finding of a draft you leave open goes to that story's fixer, and a draft an amendment of yours makes wrong needs a `FIX: <story id>: <what changed for it>` line. -- owner: Keep your settlement from your last attempt (mgr-c1de1cf2-2): its decisions are the owner's answer. That attempt's names-contract edit was rejected and is not in the plan, only because of the format of its FIX: lines. Re-apply that edit as you made it; the diff is at /tb/Source/Personal/loom/.git/worktrees/enforced-flow_18eb497d40b4e6b2/flow/agents/2026-11-30-flow-pipeline-part-3-draft-mgr-c1de1cf2-2/rejected-plan.diff. Then report the same FIX: lines with the bare story id after FIX:, for example `FIX: 2: the contract adds flowpipe.Create ...`, never `FIX: Story 2: ...` or `FIX: S2: ...`. Keep the same ANSWER: line, and close no finding.
- open:R2.8 (open-finding, Story 2): This finding is still open after the fix round and the wave: R2.8 [review, Minor] Story 2 (draft line 49): the "encoding exactly `MaxRecord` bytes saves" case measures the encoding with an empty `Failure`, but `Failure` is `omitempty` (plan:58), so setting it adds `,\n "failure": ""` as well as the padding; the file is about MaxRecord+16 bytes and a correct `Save` refuses it, so the case is red on correct code; measure the encoding with `Failure` set to "x" and pad to `MaxRecord-L+1`, or pad a field without `omitempty` such as `Title` `accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again. -- owner: pad `Title`, which has no `omitempty`, instead of `Failure`: encode the record with `Title` "" for length L, set `Title` to `MaxRecord` minus L `x` bytes, assert the file is exactly `MaxRecord` bytes and loads, and that one more `x` is refused with the first record still on disk. (Applied to the plan by hand on 2026-12-02; the answer first recorded here, "what would you suggest?", was a question taken for a decision.)
- hand edits (owner, 2026-12-02): instead of the fixers the open-finding cards would send, these findings were applied to the plan and its drafts by hand. R9.7: `plainLoom` also unsets `LOOM_FLOW_ROOT` (`-u`, never set empty). R9.8: `engineOf` returns every engine row; exactly one before the restart, exactly two after it (resumed once per loss). These were first accepted and are applied as well: R2.9 (`Create` syncs the directory after the link, as `AtomicWriteFile` does, a failure ignored); R2.10 (`RemoveCopy` removes through an `os.Root` opened on the resolved git dir and `OpenRoot("loom-flow")` inside it, with a `beforeCopyRemoval` test seam pinning a swapped link); R3.5 (the `--pipeline` launch refusal is a guard against mistakes by the design session and shells, not a secret); R4.6 (the ended-session submit test swaps `flowLooksOn` on); R5.7 (`flowLookServes` is `Loading` or `flowLookable`, so a session no look will serve is not held); R6.6 (`savePipelineThen`: a cancel drops its mark from the `done` of its `cancelled` save); R6.8 (`deliverGate` runs the send-back's re-check before its early return); R7.4 (the `Newer` fixture is built at `Schema + 1`); R7.5 (the capped push body is asserted as the exact string).
- plan:2 (unresolved-findings, Story 2): Reviews of Story 2 found problems in the plan's own code: - TestRemoveCopy_FollowsNoLinkOut's test list makes the before-open swap target an outside dir, but its "Fails without" says the root.Lstat check is caught by a swap to a link inside the git dir, the only case where that check matters (os.Root.OpenRoot refuses outside links on its own); and removing the parent comparison does not let the outside keep go, since Lstat and os.Root back it up -- manager: **Story 2, `TestRemoveCopy_FollowsNoLinkOut` (the manager, from the contract's "a symlink there is an error, whatever it points at", on Story 2's review).** The test also covers a `loom-flow` that is a relative symlink to `objects` inside the git dir, set up beforehand and swapped in by `beforeCopyRemoval`; both are errors that leave `<g>/objects/p/keep`. That in-root link is the only case the `root.Lstat` check and the parent comparison decide, since `os.Root.OpenRoot` refuses a link out of the git dir by itself, and the plan's "Fails without" line names those cases.
- plan:5 (unresolved-findings, Story 5): Reviews of Story 5 found problems in the plan's own code: - Task 5.7 adds 16 bytes to core/CLAUDE.md, contradicting the Global Constraint that core/CLAUDE.md gains no bytes - Task 5.4 names TestPipelineCopies_AnEndedRecordsCopyGoesOnceItsEngineEnded's second look as the proof of one removal at a time per id, but that look runs after the copy is removed and cannot fail - The removePipeline contract (docs/superpowers/plans/2026-11-30-flow-pipeline-part-3.md, the line after savePipelineThen's) doesn't say that a relative path calls `done` at once, inside the call (core/flow_pipeline.go:359), so Story 6's send-back needs the same warning savePipelineThen now has -- manager: **Story 5's plan findings (the manager, from T10's "gain no bytes" and the code as it landed).** Task 5.7's `core/CLAUDE.md` edit gains no bytes, rewording the rule that a job reads no model state so it names `savePipeline`. One flow-copy removal at a time per id is proved by `TestPipelineCopies_AQueuedRemovalIsNotQueuedAgainByTheNextLook`, not by a look that runs after the copy is gone. `removePipeline`, like `savePipelineThen`, calls `done` at once inside the call, with the error `the pipeline path is not absolute`, when its path is relative, so Story 6's send-back sets nothing after the call that its `done` reads.
- plan:6 (unresolved-findings, Story 6): Reviews of Story 6 found problems in the plan's own code: - Task 6.6 specifies `sendGateWord(d, target, answer)` with the key built inside the seam, yet its test `TestFlowGate_SendsTheRecordsCurrentKeyAndTheWord` expects to catch "the key built from a fixed state" through the swapped recorder, which never sees the key. They also kept 1 Minor finding, which the final round fixes; their reports have the FINDING lines. -- manager: **Story 6, the gate key that `sendGateWord` sends (the manager, from T6's "so no word lands on a gate its sender did not see", on Story 6's review).** The gate command computes the key from the record it read (`gateKeyOf(rec)`) and passes it in through `sendGateWord(d, target, key, answer)`. The seam builds no key. `TestFlowGate_SendsTheRecordsCurrentKeyAndTheWord` checks the key the swapped recorder received, so a key built from a fixed state fails the test.
- plan:7 (unresolved-findings, Story 7): Reviews of Story 7 found problems in the plan's own code: - Global Constraints say internal/web/CLAUDE.md gains no bytes, while Story 7 directs adding a clause within its "125 bytes of room"; the two contradict, and the implementer followed the story (19994/20000 bytes) They also kept 3 Minor findings, which the final round fixes; their reports have the FINDING lines. -- manager: **Story 7, `internal/web/CLAUDE.md` (the manager, from T10's "gain no bytes", on Story 7's review).** The flow-card push rule is reworded within its own length to cover a pipeline's pushes and name the new test, so the file ends no larger than it was before Story 7. The entry's "125 bytes of room" contradicted T10 and is removed, as Story 5's `core/CLAUDE.md` edit was settled.
- plan:8 (unresolved-findings, Story 8): Reviews of Story 8 found problems in the plan's own code: - Task 8.3 asks records.md:42 to say "an older `/flow:draft` session did", but its own test `TestPlugin_NoTextNamesARemovedSkillAsACommand` requires every `/flow:draft` in records.md to be followed by " session", so the plan's wording fails the plan's test. They also kept 6 Minor findings, which the final round fixes; their reports have the FINDING lines. -- manager: **Story 8, records.md's Design stage sentence (the manager, from T8's "text that describes what an older draft did" is kept, on Story 8's review).** It reads "the draft engine writes it as it commits the plan, and an older draft session did". In records.md, `/flow:draft` appears only in the older shape `/flow:draft session …` that its reader keeps, so the plan's count test holds. The plan's earlier wording, "an older `/flow:draft` session did", failed that test.
- unresolved:s9:1 (unresolved-findings, Story 9): After a fix round, a re-review of Story 9 still finds Critical or Important issues: - Important e2e/flow_pipeline_test.go:612 The record is still `drafted` when `start` returns (the reply precedes the daemon's background look, core/flow_gates.go:380, core/requests.go:76), so accept drafted|running|ended here, or poll until running|ended and assert no state outside those three appears -- manager: **T5, the record's state just after a gate (the manager, from T5's "the moves are made on a flow look", on Story 9's re-review).** A gate's reply comes before the daemon's background look, so a record read just after `loom flow start` can still be `drafted` (just after `approve`, `submitted` or `drafting`). A test reads the state at that moment as any of those states or a later one, and waits with `Eventually` for the state it needs, never asserting that the move has already happened.
- design:final (design-finding): The whole-implementation review found a design-level issue; its report has the FINDING lines -- manager: **T3, T7, a pipeline's question answered from the CLI (the manager, from Decision 3's "answerable from the CLI" and T3/T4's "every agent of the pipeline runs from it", on the final review).** `loom flow draft|run answer` and `resume` stay the owner's CLI. For an engine state whose `Pipeline` is set and whose record's `Launch` is not the command's `$LOOM_LAUNCH`, they queue nothing themselves: they hand the answer, or the resume, to the daemon's `AnswerFlow` or `ResumeFlow`, which runs the command with the record's environment, so the engine never takes a shell's launch or flow copy and is never queued without an owner. A pipeline's cards show only on the session its record names, the one session whose words a gate accepts.
