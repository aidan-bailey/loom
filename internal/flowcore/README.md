# internal/flowcore

What flow's run engine (`internal/flowrun`) and draft engine (flowdraft, which part 2 of the pipeline adds) share, so that a draft's questions, retries and parking behave as a run's do (spec `docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`, §10). `internal/flowrun` keeps an alias or a forwarding function under its old name for every exported name that moved here.

## The model

- **The state** (`Common`) is the head of each engine's state file: the id, the status, the plan, the spec, the base, the times, the roster, the profile, the managers, the engine job, the agent runs' names, the memo, the open question, the answers, the reason, the automatic-resume mark, the phase and the notes. Its JSON keys are the ones a run's state has always had. `Common.Answer` memoizes an answer as `q:<key>`.
- **Questions and answers.** `Question`, `Answer`, the kinds (`needs-context`, `blocked-decision`, …, `lane`) and the answer words, with the table of what each kind takes (`CheckAnswer`, `Takes`, `AnswerForm`) and the kinds the manager is asked first (`Managed`).
- **The records.** `AgentRecord` is `<state>/agents/<name>.json`, which `internal/cli` writes and `internal/flowview` reads; `Report` is an agent run's end.
- **The parsers.** `TagLine` reads a tagged report line, `PremiseGroups` and `PremiseVerdicts` the premise check's, `ParseVerdict` the manager's.
- **The engine.** `New(st, fx, hooks)` builds an `Engine`; `Run(main)` runs the host's procedure on the main track under the engine's lock and returns the run's first outcome (`nil`, `ErrParked`, `ErrStopped` or an error). A `Track` is one line of work (`Head`, `Dir`, `Cur`): `Agent` dispatches an agent run once (memoized under `agent:<name>`, followed when it exists, past usage limits and API errors), `Resume`, `Settle` and `Failed` answer its reports, `Ask`, `AskNested` and `Policy` ask a question or answer it by policy, `HeadAt` memoizes HEAD. `Wait` lets go of the lock while a job runs; `Go` runs a function on a goroutine of its own, a lane's; `Each` runs one function on n forked tracks at once; `Drain` waits for every goroutine the engine started.
- **Hooks** are the host's parts: `Save`, `Asked` (the story a question belongs to and whether it counts), `Note`, `QuestionAt`, `CheckTree`, `Judge` and `Replayed` (never called on a forked track), `Stepped`.
- **Replay.** A step's result is memoized under a key, so a restarted engine submits nothing twice: `Recall` reads a key, `Remember` writes it and saves, `Next` names the next attempt at a prefix.
