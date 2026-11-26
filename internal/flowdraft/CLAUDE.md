# internal/flowdraft

Flow's draft engine (flow pipeline part 2): drafts a supervised plan from its committed spec and skeleton through headless flow agents, asking the headless `flow:manager` each judgement and parking the draft for the owner only when the manager can't answer; the draft's state (`State`, `<state>/drafts/<id>.json`) and its findings. Every side effect goes through `Effects`, which `internal/cli` implements over the daemon. Full reference in [`README.md`](README.md).

## Rules when modifying this package

- **Number a finding only through `State.addFinding`, which counts per id prefix.** A hand-built id repeats one, and the findings files, the manager's `SETTLED:` and `CLOSE:` lines and a fixer's `UNAPPLIED:` line name findings by id, so a repeat settles the wrong finding, silently. **Enforced** for the per-prefix counting by `TestAddFinding_NumbersBySource` and `TestAddFinding_ADottedStoryIdKeepsItsOwnCount`; **Convention** for the allocator being the only caller that builds an id (a repeated id settles the wrong finding).
- **Keep `flowcore.Common` embedded in `State` with no tag.** The flow tools read the state file's `id`, `start`, `end`, `agents` and `stories` keys as a run state's, and a named field nests the common keys under another key, silently. **Enforced** by `TestSave_WritesCommonFlat`.
- **Read a state only through `Load`, which refuses another schema or a file that does not decode, and write it whole through `Save` (`config.AtomicWriteFile`).** A half-read or half-written state resumes a draft from the wrong step. **Enforced** by `TestLoad_RefusesWhatItCannotRead` and `TestSaveLoad_RoundTrips`.

## Pointers

- [`../flowcore/CLAUDE.md`](../flowcore/CLAUDE.md) — the engine, the memo and the judge this package drives.
- [`../flowrun/CLAUDE.md`](../flowrun/CLAUDE.md) — the run engine, whose procedure this one mirrors.
- [`../../flow/CLAUDE.md`](../../flow/CLAUDE.md) — the agents and the tools the engine drives.
- [`../../docs/ARCHITECTURE.md`](../../docs/ARCHITECTURE.md) — where this package sits.
