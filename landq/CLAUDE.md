# landq

The land queue's logic: the `loom-land.json` checks file and its globs, the `land-queue.json` queue file and the merge's message. It holds no model state: `core` imports it, so it imports nothing from `core`, `session` or `os/exec`, and its only file I/O is `LoadQueue` and `SaveQueue`. Facts in [`README.md`](README.md).

## Rules when modifying this package

- **Treat any fault in `loom-land.json` as the whole file's (`ParseConfig`): an unknown key, a missing required key, a value outside its bound, a version other than 1, a second JSON object or more than 64 KiB return an error naming the key (`checks[2].mem: …`) and a zero `Config`, never a default for the bad value.** A silently defaulted check runs the land on settings nobody wrote, so a land passes (or stops) on a check that is not the one in the file. **Enforced** by `TestParseConfig_AnyFaultInvalidatesTheWholeFile`.
- **Refuse a `land-queue.json` that can't be read or decoded, has no version, or that a newer loom wrote (`LoadQueue` returns an error, wrapping `ErrQueueNewer` for the last), and never write over it.** The file holds the order, the retry counts and each entry's merge commit; acting without them lands a commit twice or out of order, and a newer loom's records are lost by the first save. **Enforced** by `TestLoadQueue_AFileItCannotReadIsAnErrorAndIsLeftAlone`.
- **Write the queue file's unknown top-level keys back unchanged (`SaveQueue`), and carry them through `Queue.Clone`.** A newer loom's keys the file's version didn't bump for are dropped by the next save otherwise, with no error. **Enforced** by `TestSaveQueue_KeepsUnknownTopLevelKeys`.
- **Keep the package pure: no import of `core`, `session`, `os/exec`, `net` or any loom package but `config`, and no file I/O beyond `LoadQueue` and `SaveQueue` (`queue.go`); `decide.go` and `apply.go` import no `os`, `io` or `config`.** `core` imports this package, so an import back is a cycle, and a process, a read or a request from here runs outside the loop that owns the queue's state. **Enforced** by `TestLandqImportsNoIOBeyondTheQueueFile`, which sees imports and not calls: a call through an allowed package passes it.
- **`Observe`, `Decide`, `Begin` and `Apply` do no I/O and change nothing they are given (each clones the queue first).** A mutation of the caller's queue races the model's loop, which saves and serves its own copy. **Enforced** for the imports by the test above; **Convention** for the aliasing (the cases of `TestDecide_TheFirstRuleThatMatchesDecides` compare the queue after the call, so a mutation there fails).
- **`Decide` returns a push only when the entry is selected and every selected check's last run passed on that exact merge commit.** A push of a tree no check saw lands red on main, with no error. **Enforced** by `TestDecide_PushesOnlyWhenEverySelectedChecksLastRunPassedOnThatMerge`.
- **Treat a run whose job can't be found as a failed run (`Observe`).** A finished job leaves the work queue's list once enough others have ended, `Observe` is given that list and not the results kept after it, and a run left `running` for ever holds the land checking for ever; reading a lost job as a pass would land untested code. **Enforced** by `TestObserve_ARunWhoseJobIsGoneIsAFailedRun`.
- **Put a widened or reordered rule's failing case in `TestDecide_TheFirstRuleThatMatchesDecides` first.** The first matching rule decides, so a rule moved above another silently changes which action every tick takes. **Convention**: a reorder that no case covers changes behaviour and every test still passes.

## Pointers

- [`README.md`](README.md) — the files, the entry's states and what each holds.
- [`../docs/claude/land-queue.md`](../docs/claude/land-queue.md) — the rules for the model's side (`core/landq*.go`), which drives this package.
- [`../docs/superpowers/specs/2026-12-15-land-queue-design.md`](../docs/superpowers/specs/2026-12-15-land-queue-design.md) — the design the package implements.
