# internal/flowpipe

The flow pipeline's record (`<state>/pipelines/<id>.json`): its states, bounds, ids, launch id, flow copy and card keys, and `Move`, the rule that moves it from the engine states that name it. Only the daemon writes a record. Full reference in [`README.md`](README.md).

## Rules when modifying this package

- **Write a record only from the daemon, from a job, one write at a time per pipeline: a new record through `Create`, an existing one through `Save`; the CLI and the board only read.** Two writers lose a move, silently, and a second writer of a new record replaces the first's. **Enforced** for the new record by `TestCreate_RefusesAnExistingFile` and `TestCreate_OneOfTwoWritersWins`; **Convention** for the rest.
- **Make the engine-driven moves only through `Move`, which sets a move's fields together and is idempotent; a gate word writes only what `Move` does not (the launch, a failure, the cancel, a dismissal).** A state set by hand skips `Outcome` and the times, and a replay after a lost write then moves again, silently. **Enforced** by `TestMove_FromTheDraftState` and `TestMove_FromTheRunState`.
- **Read a record only through `Load` and write it only through `Save` (a new one through `Create`); a `Newer` record is shown and never rewritten.** A downgrade must not drop a newer loom's fields, and a hand-read record skips the id, state and size checks, silently. **Enforced** by `TestSave_RefusesBadRecords` and `TestLoad_ANewerRecordLoads`.
- **Take an id only from `NextID` and write the new record through `Create`, which refuses an id another writer took meanwhile (`NextID` reserves nothing).** A record removed by a send-back leaves its engine's states naming the id, and a reused id would adopt them, silently. **Enforced** by `TestNextID_SkipsIdsEngineStatesName`.
- **Remove a flow copy only through `RemoveCopy`.** A path built from a stored id or a symlinked parent once deleted real content elsewhere. **Enforced** by `TestRemoveCopy_RefusesWhatIsNotTheCopy` and `TestRemoveCopy_FollowsNoLinkOut`.

## Pointers

- [`../flowcore/CLAUDE.md`](../flowcore/CLAUDE.md) — the statuses `Move` reads.
- [`../../docs/ARCHITECTURE.md`](../../docs/ARCHITECTURE.md) — where this package sits.
