# internal/flowpipe

The flow pipeline's record and the rule that moves it (spec [`docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`](../../docs/superpowers/specs/2026-11-25-flow-pipeline-design.md), T1, T5 and T12). A pipeline carries one plan from the design session's submit, through the first gate (approve the skeleton and budget), the draft engine, the second gate (start the run) and the run engine, to its end. The package imports `config` (`AtomicWriteFile`) and `internal/flowcore` (the statuses) and none of the engines, so `flowview`, `flowdraft`, `flowrun` and `core` can import it.

## The model

- **The record** lives at `<state>/pipelines/<id>.json`, in the worktree's flow state dir beside `runs` and `drafts` (`Dir`, `Path`). Every time in it is an RFC 3339 UTC string.
  - Identity: `Schema`, `ID`, `State`.
  - What it carries: `Plan` and `Spec` (repo-relative), `Part`, `Budget`.
  - Whose it is: `Session` (the design session's `InstanceID`), `Title`, `Account`.
  - The engines: `Launch` (set at the first approve), `Draft` and `Run` (the engines' ids).
  - Times: `Submitted`, `Approved`, `DraftedAt`, `Started`, `EndedAt`.
  - The end and the last gate action: `Outcome`, `Dismissed`, `Failure`.
  - What the first gate shows: `Stories` (`Entry`: id, title, tier, form) and `Estimate`.
- **States**, in order: `submitted`, `drafting`, `drafted`, `running`, `ended`, `cancelled`. `Live` is every state but the last two. A record of a newer `Schema` (`Newer`) loads for its cards and is never written.
- **Bounds** (`MaxRecord` 256 KiB, `MaxEstimate` 16 KiB, `MaxNote` 48 KiB): `Load` refuses a bigger file, and `Save` and `Create` refuse a bigger estimate or encoding. A worktree has one live pipeline.
- **Writes.** `Create` writes a new record: a temporary file linked to the path with `os.Link`, which refuses an existing name, so two writers that took one id never replace each other's record. `Save` writes an existing record: a temporary file renamed over it (`config.AtomicWriteFile`). Both refuse a record `Load` would refuse, and write nothing then.
- **Ids.** `PlainID` is the rule (ASCII letters, digits, `.`, `_`, `-`, no leading dot); an id equals its file's stem. `NextID(stateDir, stem)` gives `stem`, `stem-2`, …, skipping every id a file of `pipelines` holds, readable or not, and every `pipeline` an engine state under `runs` and `drafts` names, so an id a removed record once gave an engine is never given again. It reserves nothing.
- **The launch id** is `pipeline:<session>:<id>` (`LaunchOf`, `ParseLaunch`): the session's `InstanceID` makes it unique across the daemon, where an id is unique only in its worktree.
- **The flow copy** is `<git-dir>/loom-flow/<id>` (`CopyDir`; `IsCopyDir` tells a flow root of that shape from a session's). `RemoveCopy` removes it, through an `os.Root` opened on the resolved git dir, and only after proving its parent is `loom-flow` directly under it.
- **Card keys**: `gate:<id>:<state>` (`GateKey`), `ended:<id>` (`EndedKey`) and `pipeline:<path>` for an unreadable record (`UnreadableKey`, a card's key and never a word's); `ParseKey` reads the first two.
- **Words**: `approve`, `start`, `cancel`, `done` (`Word*`).
- **`Move(r, draft, run, now)`** applies the engine-driven moves until none applies, and changes only `r`, never the disk: `submitted` with a draft state → `drafting` (`Draft`, and `Approved` when empty); `drafting` with the draft `done` → `drafted`, `stopped` or `cancelled` → `ended` (`Outcome` `draft <status>`); `drafted` with a run state → `running` (`Run`, `Started`); `running` with the run ended → `ended` (`Outcome` `run <status>`). Every move clears `Failure`. A `drafting` record with no draft state, and a `running` one with no run state, is `ErrEngineGone`.

## Who uses it

`internal/flowview` reads the records with the engine states and builds the cards' summaries; `loom flow pipelines` lists them from the CLI; the daemon (`core`) is the only writer, from jobs, one write at a time per pipeline, and moves a record with `Move` on each flow look.

## Tests

`TestCreate_OneOfTwoWritersWins`, `TestSave_RefusesBadRecords`, `TestNextID_SkipsIdsEngineStatesName`, `TestRemoveCopy_FollowsNoLinkOut`, `TestMove_FromTheDraftState` and `TestMove_FromTheRunState` pin the rules in [`CLAUDE.md`](CLAUDE.md).
