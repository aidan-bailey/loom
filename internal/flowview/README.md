# internal/flowview

The flow visualisation's reader (spec `docs/superpowers/specs/2026-11-09-flow-visualisation-design.md`). It turns a worktree's flow files into plain values for the phone's flow tab, its fleet chip and its Flows screen. It holds no model and no UI, writes nothing, and runs no process but git (through `internalexec.GitCommand`); `core` calls it on job goroutines.

## What a flow is

A plan file, or a spec on its way to one. In a worktree the flows are the plans in the branch's own files (`branchFiles`: `git log --first-parent --no-merges --name-only <base>..HEAD` and `git status`) that hold the `plan_join` marker or a `**Spec:**` line, the plans the state dir's run states name, and each `specs/*-design.md` in the branch's files that no plan names or mentions (a flow in design). A flow's pipeline records are `<state>/pipelines/*.json`, read with `flowpipe.List`: each plan's summary carries the chosen record and the engine states that name it, and a record that fails to load is a summary of its own, which `Detail` returns with no stages and `ReadDoc` refuses.

Each stage (design, spec, draft, run, record) is read from what it leaves behind (`stagesOf`): the committed spec and plan, the drafts dir (`<paths.drafts, else .flow/drafts>/<stem>/`, its story drafts and its STATE.md), the plan's `**Design stage:**` line, the run states (`<paths.state, else <git-dir>/flow>/runs/*.json`), the draft states (`…/drafts/*.json`, which also say which engine a flow shows: the run state or the draft state that started later, `Summary.Kind`), the supervisor's state file (`agent-reports/supervisor-<stem>.md`), and the record (`<records>/<key>/<YYYY-MM-DD>-<stem without its date>.md`, `<key>` as `RepoKey` gives it).

## Files

| File | Holds |
|---|---|
| `find.go` | `Summary` (a parked run's question rides it as `OpenQuestion`, its state file's mtime as `RunWritten`, `Kind` saying whether those are a run's or a draft's; the pipeline fields `Pipeline`, `PipelinePath`, `PipelineDraft`, `PipelineRun`, `EnginePipeline`, `PipelineErr` and `GateText`), `Find`, `gather` (one look at a worktree), the run and draft states (`readRuns`, `readDraftStates`), the spec, supervisor, drafts and record lookups |
| `pipeline.go` | `StateDir`, `gateText`, `unreadablePipeline`, `pickRecord`: the worktree's pipeline records |
| `thread.go` | `ThreadEntry` and the discussion of a parked question on its `Summary` (`Thread`, and `Discuss`: a spec and turns left): each turn's owner message, then its reply read from the turn's agent record (`Replying` while its record runs, with its agent `Job` for core to judge, the report's prose and options once it ended, the options kept only when the question's answer takes them, a long reply cut at `replyMax` with its report's path, `Failed` with the record's reason otherwise); the turns' files' newest mtime (`threadMod`) moves the summary's `Updated`, since a reply lands in them alone |
| `stages.go` | the stage, state, status and document names; `Stage`, `stagesOf`, `furthest`, `statusOf` |
| `detail.go` | `FlowDetail`, `StoryView`, `StepView`, `GateLine`, `OtherRun`, the cells (`CellTodo` … `CellSkipped`), `Detail` and the board (`board`, `agentStep`, `gateStep`, `cells`) |
| `history.go` | `PastRun`, `History`: the records' headers, their `agent-costs` totals and their final rows' USD |
| `docs.go` | `Doc`, `DocLimit`, `ReadDoc` and `docPath`: the documents a flow opens (`drafts-state` is `flowdraft.StateDoc` of the newest draft state, else the drafts dir's STATE.md) |
| `costs.go` | `Priced` (`loom flow costs <kind> --json`, run or draft), `DesignCost`, `Costs`, `Comparison`, `CostsOf`: sums by story, agent and role, the models with no price (the design session's, the run's or draft's, and those the plan's Design stage line names after its figure, together, sorted, each once), the whole flow, the projection (none for a draft) and the comparison |
| `plan.go` | `planHeader`, `parsePlan`, `skeletonOf`, `phaseOf`, `readCapped`; the patterns copied from `check_plan.py` and `plan_join.py`; code fences are read by `flowcore.OutsideFences`, `check_plan.py`'s rule |
| `paths.go` | `profilePaths` (a reader of `paths.state` and `paths.drafts` only), `stateDir`, `draftsDir`, `gitOut`, `gitRaw` |
| `branch.go` | `branchFiles`, `headTree` |
| `key.go` | `RepoKey` |

## Tests

Fixtures are real git repositories in temp dirs, with run states, agent and gate records written through `flowrun`'s own `Save`, `SaveAgent` and `SaveGate`. `TestFind_TheStages` walks the stage table row by row, `TestDetail_TheBoard` a parked run's cells and steps, `TestHistory_ReadsEachRecord` an engine and a supervised record, and `TestFind_LeavesTheWorktreeAsItWas` that a look changes nothing.
