# landq

The land queue's logic, with no state of its own: `core` imports this package ([spec](../docs/superpowers/specs/2026-12-15-land-queue-design.md)). The rules for changing it are in [`CLAUDE.md`](CLAUDE.md).

## Files

| File | Holds |
|---|---|
| `config.go` | `ConfigFile` (`loom-land.json`, read only from origin's base branch), `Config`, `Check`, `When`, `Duration` (a Go duration string in JSON), `ParseConfig` (decoded strictly, every default and bound applied, one error naming the key for any fault), `Config.Select` (which checks a land runs, from its changed paths) and `FailedTests` (the names a check's `failure_pattern` captures from its log, at most 20) |
| `glob.go` | `ValidGlob` and `MatchPath`: `*` within one segment, `**` as a whole segment of zero or more segments (one or more at the end, so `flow/**` is not `flow`); no `?`, class or escape |
| `queue.go` | `QueueFile` (`land-queue.json` under the workspace's config dir), `Queue`, `Entry`, `State`, `CheckRun`, `Run`, `RunState`, `CheckoutResult`, `BranchResult`, `Note`, `Add`, `LoadQueue`, `SaveQueue`, `ErrQueueNewer`, and the methods `Clone`, `Find`, `Active`, `Next`, `Add`, `Retry`, `Cancel`, `Prune`, `Entry.Finished`, `Entry.Tip` and `Entry.AddNote` |
| `message.go` | `MergeMessages`: the values of the merge's `-m` arguments, the subject and one paragraph of trailers |
| `doc.go` | the package comment |

## An entry's states

`queued` → `merging` → `checking` → `pushing` → `landed`. `conflict` and `failed` are stops: the entry waits there, out of the line, until `Retry` puts it at the front or `Cancel` ends it. `cancelled` is an end, and an active entry (`merging`, `checking`, `pushing`) is asked to stop with `CancelAsked` instead. A `landed` entry is active until its two after-steps (the owner's checkout and the branch) are recorded, and finished after; finished entries are pruned after 14 days, keeping at most 200.

`Add` of a commit that already has an entry in any state but `cancelled` returns that entry. A selected check is stored whole on the entry, so a later edit of `loom-land.json` never changes a land in flight.
