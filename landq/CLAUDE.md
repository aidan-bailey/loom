# landq

The land queue's logic: the `loom-land.json` checks file and its globs, the `land-queue.json` queue file and the merge's message. It holds no model state: `core` imports it, so it imports nothing from `core`, `session` or `os/exec`, and its only file I/O is `LoadQueue` and `SaveQueue`. Facts in [`README.md`](README.md).

## Rules when modifying this package

- **Treat any fault in `loom-land.json` as the whole file's (`ParseConfig`): an unknown key, a missing required key, a value outside its bound, a version other than 1, a second JSON object or more than 64 KiB return an error naming the key (`checks[2].mem: …`) and a zero `Config`, never a default for the bad value.** A silently defaulted check runs the land on settings nobody wrote, so a land passes (or stops) on a check that is not the one in the file. **Enforced** by `TestParseConfig_AnyFaultInvalidatesTheWholeFile`.
- **Refuse a `land-queue.json` that can't be read or decoded, has no version, or that a newer loom wrote (`LoadQueue` returns an error, wrapping `ErrQueueNewer` for the last), and never write over it.** The file holds the order, the retry counts and each entry's merge commit; acting without them lands a commit twice or out of order, and a newer loom's records are lost by the first save. **Enforced** by `TestLoadQueue_AFileItCannotReadIsAnErrorAndIsLeftAlone`.
- **Write the queue file's unknown top-level keys back unchanged (`SaveQueue`), and carry them through `Queue.Clone`.** A newer loom's keys the file's version didn't bump for are dropped by the next save otherwise, with no error. **Enforced** by `TestSaveQueue_KeepsUnknownTopLevelKeys`.
- **Keep the package pure: no import of `core`, `session` or `os/exec`, and no file I/O beyond `LoadQueue` and `SaveQueue`.** `core` imports this package, so an import back is a cycle, and a process or a read from here would run outside the loop that owns the queue's state. **Convention**: the build fails on a cycle with `core`, and nothing fails on an `os/exec` import.

## Pointers

- [`README.md`](README.md) — the files, the entry's states and what each holds.
- [`../docs/superpowers/specs/2026-12-15-land-queue-design.md`](../docs/superpowers/specs/2026-12-15-land-queue-design.md) — the design the package implements.
