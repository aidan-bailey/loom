# landq

The land queue's logic, with no state of its own: `core` imports this package ([design](../docs/superpowers/specs/2026-12-15-land-queue-design.md)). The rules for changing it are in [`CLAUDE.md`](CLAUDE.md); the reference for `loom-land.json`, an entry's states and what a land does is [`docs/specs/land-queue.md`](../docs/specs/land-queue.md).

## Files

| File | Holds |
|---|---|
| `config.go` | `ConfigFile` (`loom-land.json`, read only from origin's base branch), `Config`, `Check`, `When`, `Duration` (a Go duration string in JSON), `ParseConfig` (decoded strictly, every default and bound applied, one error naming the key for any fault), `Config.Select` (which checks a land runs, from its changed paths) and `FailedTests` (the names a check's `failure_pattern` captures from its log, at most 20) |
| `glob.go` | `ValidGlob` and `MatchPath`: `*` within one segment, `**` as a whole segment of zero or more segments (one or more at the end, so `flow/**` is not `flow`); no `?`, class or escape; no empty, `.` or `..` segment |
| `queue.go` | `QueueFile` (`land-queue.json` under the workspace's config dir), `Queue`, `Entry`, `State`, `CheckRun`, `Run`, `RunState`, `CheckoutResult`, `BranchResult`, `Note`, `Add`, `LoadQueue`, `SaveQueue`, `ErrQueueNewer`, and the methods `Clone`, `Find`, `Active`, `Next`, `Add`, `Retry`, `Cancel`, `Prune`, `Entry.Finished`, `Entry.Tip` and `Entry.AddNote` |
| `decide.go` | The rule table's input and output types (`Snapshot`, `JobObs`, `Action` and its `ActionKind`s, `Result`), `WantsFetch` and `Decide`: rules 1 to 9 and 12 to 16 and 19 of the spec, the first match deciding, at most one action besides waits |
| `apply.go` | `Observe` (the work queue's jobs into the active entry's runs), `Begin` (marks `merging` and `pushing` before the action runs) and `Apply` (what an action's result does to its entry: rules 10, 11, 17 and 18, the error count, and `Prune`) |
| `message.go` | `MergeMessages`: the values of the merge's `-m` arguments, the subject and one paragraph of trailers |
| `doc.go` | the package comment |
| `repo_config_test.go` | `TestRepoConfig_LoomsOwnChecksFileParses`: loom's own `loom-land.json` at the repository root parses, with the five checks `race`, `lint`, `docs`, `web` and `flow`, and every `script/` or `flow/` file its commands name exists |

## The rule table

Four pure functions, with the model doing the I/O between them: each tick it runs `Observe` on the jobs it saw, builds a `Snapshot` (fetching origin's base when `WantsFetch` says so), calls `Decide`, then `Begin`, runs the action and calls `Apply` with its `Result`. All four return a new `Queue` or value and change nothing they are given.

- A check is submitted in two steps, `select` (choose the checks, sync their checkouts) and one `run` per check, so a submit that fails halfway loses nothing. A result for a `select`, `run` or `push` of a merge commit the entry no longer has changes nothing.
- Three errors in a row on an entry's action stop it as `failed` (`<kind> failed three times`); an after-step (`fast_forward`, `delete_branch`) that fails three times is recorded in the entry's `owner_checkout` or `branch_result` as an error and the entry stays `landed`.
- A stop (`conflict`, `failed`) cancels the entry's unfinished runs and leaves `ended_at` unset; a cancel sets it.

## An entry's states

`queued` → `merging` → `checking` → `pushing` → `landed`. `conflict` and `failed` are stops: the entry waits there, out of the line, until `Retry` puts it at the front or `Cancel` ends it. `cancelled` is an end, and an active entry (`merging`, `checking`, `pushing`) is asked to stop with `CancelAsked` instead. A `landed` entry is active until its two after-steps (the owner's checkout and the branch) are recorded, and finished after; finished entries are pruned after 14 days, keeping at most 200.

`Add` of a commit that already has an entry in any state but `cancelled` returns that entry. A selected check is stored whole on the entry, so a later edit of `loom-land.json` never changes a land in flight.

## Loom's own checks file

`loom-land.json` at the repository root is loom's own, and the example the schema is copied from. `race`, `lint` and `docs` run on every land; `web` runs when `internal/web/ui/**`, `internal/web/dist/**` or `tools/webshot/**` change, and `flow` when `flow/**` changes. Three checks are scripts that mirror a CI workflow, run from the check's checkout root: `script/land-race.sh` (`.github/workflows/race.yml`: `go test -race`, with `CGO_ENABLED=1` and `CC=clang` where gcc is absent, since a check's `command` carries no environment), `script/land-lint.sh` (the formatting step of `.github/workflows/lint.yml`, then `go vet`; golangci-lint is left to CI because the dev shell's v2 rejects the repo's config) and `script/land-web.sh` (`.github/workflows/web.yml`: pnpm's frozen install, `check`, `dist:check`, and webshot at `iphone15`, `desktop` and `desktop-narrow`). Each check's `mem` is its measured peak in GB, rounded up, plus 1, except `web`'s: that is the design's value (4), kept because webshot could not run on the measuring host, so its run reached only the pnpm steps.
