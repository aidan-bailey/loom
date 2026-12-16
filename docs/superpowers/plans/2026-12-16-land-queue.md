# Land Queue and Merge Agent (Routine Path) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A per-workspace queue in the daemon that lands a reviewed commit as a `--no-ff` merge on origin's main once the repository's checks pass, with no LLM and never red.

**Architecture:** A pure package `landq` holds the checks file's parser, the queue file and the rule table (`Observe`, `Decide`, `Begin`, `Apply`). `core/landq*.go` is the I/O around it: a 15 s cadence on the health tick that fetches, snapshots, asks `Decide` for one action, runs it (git off the loop, jobs on it) and records the result with `Apply`. `session/git` gains the merge, the one push of the base, the leased branch delete and `Land`'s fast-forward as a shared function.

**Tech Stack:** Go (`go.mod`'s version), testify, real git in tests, the work queue's shim re-exec for real jobs (`sched.TestRunner()`), cobra for the CLI.

**Spec:** [`docs/superpowers/specs/2026-12-15-land-queue-design.md`](../specs/2026-12-15-land-queue-design.md). Read it whole before any task; this plan names what the spec left to the builder and does not repeat its tables.

**Packages (the owner's preference):** six tasks, each one implementer, one review, one commit. Steps inside a task are checkpoints, not commits. Tasks 1 and 3 are independent; 2 needs 1; 4 needs 1–3; 5 needs 4; 6 needs all.

## Global Constraints

- Every commit message starts `[ADEVT-1164]`, is a conventional commit scoped by package (`landq`, `git`, `core`, `cli`, `config`, `docs`), and is made with explicit paths (`git commit -- <paths>`); never `-a`, `git add -A` or `.`.
- Anything that compiles runs through loom's work queue: `loom job run -d "<what>" -- env CGO_ENABLED=0 go test ./landq/` (Bash `run_in_background`). Formatters, git and searches run directly. Never run `./loom`, `go run .` or `loom serve`.
- Scratch files stay outside the worktree.
- Git subprocesses are built only with `internalexec.GitCommand` (`TestNoRawGitGhExec`). No push carries `--force`, `-f` or `--no-verify`; the one lease is `DeleteRemoteBranch`'s `--force-with-lease=<ref>:<sha>`.
- `landq` imports nothing from `core`, `session` or `os/exec`. Its only file I/O is `LoadQueue` and `SaveQueue`.
- `loom-land.json` is read only with `git.ShowFile` at a SHA of origin's base (or, for rule 12's validity check alone, at the merge commit). Never from a working tree, never from the branch.
- Never edit `core/rpc/methods_gen.go` or `docs/specs/protocol.md` by hand: `go generate ./core/rpc`, then `go test ./core/rpc -run TestProtocolReference -update`.
- The root, `core/` and `internal/cli/` `CLAUDE.md` files are at their byte budgets (within 61 bytes): do not add to them. New rules go in `landq/CLAUDE.md`, `session/git/CLAUDE.md` and `docs/claude/land-queue.md`.
- No test touches the real `~/.loom`, daemon or tmux server; a package whose tests reach `config` calls `testenv.IsolateLoomDirs` from `TestMain`.
- Test names say the behaviour (`TestX_DoesYWhenZ`), as the neighbouring files do. Pin both sides of every guard.
- Gate for every task: `gofmt -l` on the changed files prints nothing, `CGO_ENABLED=0 go vet ./...` passes, and the task's packages' tests pass. Task 6 runs the full gates.

## Rulings beyond the spec

The spec left these open or the code contradicts it. Each is decided here; the owner reviews them with the plan.

1. **Job environment.** The spec says a check job "gets the daemon's environment", but the job shim builds a job's environment only from `Submit.Env`. The land queue passes `os.Environ()` less `config.EnvDaemonChild`, as `flowJob` does (`internal/cli/flow_conf.go`).
2. **No job timeout exists.** Rule 13 is a watchdog in `Decide`, from the run's start time. The queue keeps only 50 finished jobs, so `Observe` records a finished run the first tick it sees it, and a run whose job record is gone counts as failed (fail closed).
3. **The rule table is four pure functions.** `Observe` (job states into the entry), `Decide` (rules 1–9, 12–16 and 19), `Begin` (marks `merging` and `pushing` before the action runs) and `Apply` (rules 10, 11, 17, 18 and the error count: what an action's result does to the entry). `Decide` takes no `Config`: the checks file's fault arrives in the snapshot, and a selected check's spec is stored on the entry.
4. **Rule 12 is two actions:** `select` (choose checks, sync their checkouts) and then one `run` per check. A submit that fails halfway then loses nothing.
5. **Rule 19 is checked before rules 4 and 5,** so a failed fetch or a bad checks file never holds up a landed entry's after-steps.
6. **After-steps that fail three times are recorded, not retried for ever:** the entry stays `landed` and its `owner_checkout` or `branch` result carries the error.
7. **`loom land-queue add` takes the full 40-character SHA.**
8. **Lint check.** `.claude/flow.toml` records that the golangci-lint CI pins can't run on this host. `script/land-lint.sh` is gofmt plus `go vet`, as the flow's final gate is; CI's golangci-lint still runs after the push.
9. **Race check.** `script/land-race.sh` wraps the spec's `go test -race` command, setting `CGO_ENABLED=1` and `CC=clang` where gcc is absent, since a check's `command` carries no environment.
10. **Bounds:** finished entries 14 days and 200; 50 notes an entry; cadence 15 s; a fetch at most once a minute while checks run; `loom-land.json` at most 64 KiB.
11. **Checked on loom's host (spec, "Still to check"):** the checkout has no installed hook and no `core.hooksPath`, so no `post-merge` runs in the land checkout.

## Review Focus

Inputs the spec implies and no acceptance criterion names. Each has its test in the task that owns the code.

1. A check that cannot be submitted (admission paused, or a program not on the daemon's `PATH`): the entry stops as `failed` after three tries and nothing is pushed. Task 4, `TestLandQueue_ACheckThatCannotBeSubmittedStopsTheEntryAndPushesNothing`.
2. A commit that can't be found (its session was killed and its branch is gone from origin): `failed`, with that reason, and later entries land. Task 4, `TestLandQueue_ACommitThatCannotBeFoundFailsAndTheNextLands`.
3. A check job whose record the work queue dropped before the tick saw it finish: a failed run, never a pass. Task 2, `TestObserve_ARunWhoseJobIsGoneIsAFailedRun`.
4. A branch name with a quote or 250 characters: the merge subject carries it whole and unquoted by a shell, and the job description is cut to the queue's 200. Task 1, `TestMergeMessages_CarryAnyBranchNameAsOneArgument`; Task 4, `TestLandqSubmit_CutsTheDescriptionToTheQueuesLimit`.
5. The owner's local main ahead of origin while checked out nowhere: left alone and counted, never moved back, never pushed. Task 3, `TestFastForwardBase_ARefAheadOfTheTargetIsLeftAndCounted`.

---

### Task 1: `landq` — the checks file, globs and the queue file

**Files:**
- Create: `landq/config.go`, `landq/glob.go`, `landq/queue.go`, `landq/message.go`, `landq/doc.go`
- Create: `landq/CLAUDE.md`, `landq/README.md`
- Test: `landq/main_test.go` (copy `watch/main_test.go`), `landq/config_test.go`, `landq/glob_test.go`, `landq/queue_test.go`, `landq/message_test.go`

**Interfaces:**
- Consumes: `config.AtomicWriteFile` (as `watch.SaveMemory` uses it).
- Produces:

```go
// config.go
const ConfigFile = "loom-land.json"

type Config struct {
	Version int
	Checks  []Check
}

// Check keeps the file's keys as its JSON tags: the queue file stores a
// selected check whole.
type Check struct {
	Name           string   `json:"name"`
	Command        []string `json:"command"`
	Mem            int      `json:"mem"`
	CPUs           int      `json:"cpus,omitempty"`
	Locks          []string `json:"locks,omitempty"`
	Timeout        Duration `json:"timeout"`
	When           When     `json:"when,omitzero"`
	FailurePattern string   `json:"failure_pattern,omitempty"`
}

type When struct {
	Paths       []string `json:"paths,omitempty"`
	PathsIgnore []string `json:"paths_ignore,omitempty"`
}

// Duration is a time.Duration whose JSON is a Go duration string ("45m").
type Duration time.Duration

func ParseConfig(data []byte) (Config, error)
func (c Config) Select(changed []string) (selected []Check, skipped []string)
func FailedTests(log []string, pattern string) []string

// glob.go
func ValidGlob(pattern string) error
func MatchPath(pattern, path string) bool

// message.go: the values of the merge's -m arguments, subject first.
func MergeMessages(e Entry) []string
```

```go
// queue.go
const QueueFile = "land-queue.json"

var ErrQueueNewer = errors.New("land-queue.json is from a newer loom")

type State string

const (
	Queued    State = "queued"
	Merging   State = "merging"
	Checking  State = "checking"
	Pushing   State = "pushing"
	Landed    State = "landed"
	Conflict  State = "conflict"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

type RunState string

const (
	RunWaiting RunState = "waiting" // held or queued in the work queue
	RunRunning RunState = "running"
	RunPassed  RunState = "passed"
	RunFailed  RunState = "failed"
)

type Queue struct {
	Version int     `json:"version"`
	NextID  int64   `json:"next_id"`
	Entries []Entry `json:"entries"`
	// unknown top-level keys are kept and written back, as watch.Memory's are
}

type Entry struct {
	ID          int64           `json:"id"`
	Order       int64           `json:"order"`
	Commit      string          `json:"commit"`
	Branch      string          `json:"branch"`
	Key         string          `json:"key,omitempty"`
	PullRequest string          `json:"pull_request,omitempty"`
	Packet      json.RawMessage `json:"packet,omitempty"`
	PacketSize  int             `json:"packet_size,omitempty"`
	Owner       string          `json:"owner,omitempty"`
	AddedAt     time.Time       `json:"added_at"`

	State       State  `json:"state"`
	Base        string `json:"base,omitempty"`
	Merge       string `json:"merge,omitempty"`
	Restarts    int    `json:"restarts,omitempty"`
	Errors      int    `json:"errors,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	CancelAsked bool   `json:"cancel_asked,omitempty"`

	Selected bool       `json:"selected,omitempty"`
	Checks   []CheckRun `json:"checks,omitempty"`
	Skipped  []string   `json:"skipped,omitempty"`

	StopReason    string          `json:"stop_reason,omitempty"`
	StopDetail    string          `json:"stop_detail,omitempty"`
	LandedAt      time.Time       `json:"landed_at,omitzero"`
	EndedAt       time.Time       `json:"ended_at,omitzero"`
	OwnerCheckout *CheckoutResult `json:"owner_checkout,omitempty"`
	BranchResult  *BranchResult   `json:"branch_result,omitempty"`
	Notes         []Note          `json:"notes,omitempty"`
}

type CheckRun struct {
	Check
	Runs        []Run    `json:"runs,omitempty"` // one per attempt, at most two
	FirstTail   []string `json:"first_tail,omitempty"`
	FailedTests []string `json:"failed_tests,omitempty"`
}

type Run struct {
	Job      int64     `json:"job"`
	Merge    string    `json:"merge"` // the merge commit this run checked
	State    RunState  `json:"state"`
	Exit     int       `json:"exit,omitempty"`
	Why      string    `json:"why,omitempty"` // "failed (exit 1)", "was lost", "timed out"
	TimedOut bool      `json:"timed_out,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Ended    time.Time `json:"ended,omitzero"`
}

// Outcome: fast_forwarded, ref_moved, up_to_date, behind, diverged, busy,
// no_local_branch, error. N counts lands behind or commits diverged.
type CheckoutResult struct {
	Outcome string `json:"outcome"`
	N       int    `json:"n,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type BranchResult struct {
	Deleted bool   `json:"deleted"`
	Why     string `json:"why,omitempty"`
}

type Note struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

type Add struct {
	Commit      string          `json:"commit"`
	Branch      string          `json:"branch"`
	Key         string          `json:"key,omitempty"`
	PullRequest string          `json:"pull_request,omitempty"`
	Owner       string          `json:"owner,omitempty"`
	Packet      json.RawMessage `json:"packet,omitempty"`
}

func LoadQueue(path string) (Queue, error)
func SaveQueue(path string, q Queue) error
func (q Queue) Clone() Queue
func (q Queue) Find(id int64) (Entry, bool)
func (q Queue) Active() (Entry, bool) // merging, checking, pushing, or landed with an after-step pending
func (q Queue) Next() (Entry, bool)   // the queued entry with the lowest Order
func (q *Queue) Add(a Add, now time.Time) (e Entry, existing bool, err error)
func (q *Queue) Retry(id int64, now time.Time) error
func (q *Queue) Cancel(id int64, now time.Time) error
func (q *Queue) Prune(now time.Time)
func (e Entry) Finished() bool // cancelled, or landed with both after-steps recorded
func (e Entry) Tip() string    // Merge, or Base for a commit that was already on main
func (e *Entry) AddNote(now time.Time, text string) // keeps the last 50
```

- [ ] **Step 1: Write the failing tests for the checks file** (`landq/config_test.go`)

A table test `TestParseConfig_AnyFaultInvalidatesTheWholeFile`: each case is a file and the substring its error must hold, and every case asserts the returned `Config` is zero. Cases, with the spec's bounds:
- an unknown top-level key and an unknown key inside a check (`"unknown field"`);
- `version` missing, `version: 2`;
- `checks` missing, empty, 21 checks, two checks named alike;
- `name` missing, `"Race"`, 33 characters, `"a_b"`;
- `command` missing, `[]`, 33 strings, an empty first string;
- `mem` missing, 0, 65;
- `cpus: 0` when present, `cpus: 257`;
- `locks` with 9 names, a lock of 65 characters;
- `timeout: "30s"`, `"5h"`, `"soon"`;
- `when: {}`, `when` with both `paths` and `paths_ignore`, an empty glob, a glob starting `/`;
- `failure_pattern` that doesn't compile, with no capture group, with two;
- a file of 64 KiB + 1 byte, an empty file, two JSON objects.

`TestParseConfig_AppliesTheDefaults`: a check with only `name`, `command`, `mem` has `Timeout == Duration(60*time.Minute)`, `CPUs == 0`, and is selected by any path list.

`TestParseConfig_TheSpecsExampleParses`: the spec's loom file, byte for byte, gives five checks; `race` has `Timeout` 45m.

`TestSelect_RunsByWhen`:

```go
cfg := mustParse(t, `{"version":1,"checks":[
  {"name":"always","command":["true"],"mem":1},
  {"name":"web","command":["true"],"mem":1,"when":{"paths":["internal/web/ui/**"]}},
  {"name":"code","command":["true"],"mem":1,"when":{"paths_ignore":["docs/**","**/*.md"]}}]}`)
sel, skip := cfg.Select([]string{"docs/a.md", "README.md"})
assert.Equal(t, []string{"always"}, names(sel))
assert.Equal(t, []string{"web", "code"}, skip)
sel, _ = cfg.Select([]string{"docs/a.md", "core/x.go"})
assert.Equal(t, []string{"always", "code"}, names(sel)) // paths_ignore: runs unless every path matches
sel, _ = cfg.Select(nil)
assert.Equal(t, []string{"always"}, names(sel)) // no changed path: only unconditional checks
```

`TestFailedTests_NamesWhatThePatternCaptures`: with pattern `^\s*--- FAIL: (\S+)`, lines `"--- FAIL: TestA (0.01s)"`, `"    --- FAIL: TestA/sub (0.00s)"`, `"ok"`, `"--- FAIL: TestA (0.01s)"` give `["TestA", "TestA/sub"]`; 25 distinct failures give the first 20; an empty pattern gives nil.

- [ ] **Step 2: Write the failing glob table** (`landq/glob_test.go`)

`TestMatchPath`: pattern, path, want.

| pattern | path | want |
|---|---|---|
| `flow/**` | `flow/lib/test.sh` | true |
| `flow/**` | `flow` | false |
| `flow/**` | `flowx/a` | false |
| `**/*.md` | `README.md` | true |
| `**/*.md` | `docs/a/b.md` | true |
| `*.md` | `docs/a.md` | false |
| `docs/*` | `docs/a/b.md` | false |
| `a/**/z` | `a/z` | true |
| `a/**/z` | `a/b/c/z` | true |
| `internal/web/ui/**` | `internal/web/ui/src/a b.ts` | true |
| `go.mod` | `go.mod` | true |
| `go.mod` | `x/go.mod` | false |

`**` is a whole segment matching zero or more segments; `*` matches within one segment; there is no `?`, class or escape. `ValidGlob` refuses an empty pattern, a leading `/`, a `**` that is not a whole segment (`a**`), and more than 256 bytes.

- [ ] **Step 3: Write the failing queue tests** (`landq/queue_test.go`)

- `TestLoadQueue_NoFileIsAnEmptyQueue`: version 1, `NextID` 1, no entries, nothing written.
- `TestLoadQueue_AFileItCannotReadIsAnErrorAndIsLeftAlone`: cases garbage bytes, `{"version":0}`, `{"version":2}` (the last `errors.Is(err, ErrQueueNewer)`); each asserts the file's bytes are unchanged afterwards.
- `TestSaveQueue_KeepsUnknownTopLevelKeys`: load `{"version":1,"next_id":3,"entries":[],"future":{"a":1}}`, save, and the file still holds `"future":{"a":1}`.
- `TestSaveQueue_RoundTripsAnEntryWithItsChecksAndPacket`.
- `TestAdd_Validates`: refuses a commit that is not 40 lower-case hex; an empty branch; a key not matching `^[A-Z][A-Z0-9]*-[0-9]+$` (`"adevt-1"`, `"ADEVT-"`); a packet of 256 KiB + 1; a packet that is not JSON; a `pull_request` or `owner` over 512 bytes. A refusal adds nothing and spends no ID.
- `TestAdd_ACommitWithALiveOrLandedEntryGetsThatEntryBack`: for an existing entry in each of `queued`, `checking`, `conflict`, `failed`, `landed`, a second `Add` of its commit returns `existing == true` and the same ID; for `cancelled` it returns a new entry.
- `TestAdd_OrdersByArrival`, and `PacketSize` is the packet's length.
- `TestRetry_PutsAStoppedEntryAtTheFront`: entries 1 (`failed`, with `Merge`, `Checks`, `Restarts` 2, `Errors` 1, `StopReason`), 2 and 3 (`queued`). After `Retry(1)`: `Next()` is entry 1, its state is `queued`, and `Base`, `Merge`, `Checks`, `Selected`, `Skipped`, `Restarts`, `Errors`, `LastError`, `StopReason`, `StopDetail` are zero. `Retry` of a `queued`, `checking`, `landed` or unknown entry is an error naming the state.
- `TestCancel_EndsAWaitingOrStoppedEntryAtOnceAndAsksForTheActiveOne`: `queued`, `conflict` and `failed` become `cancelled` with `EndedAt`; `merging`, `checking` and `pushing` keep their state and get `CancelAsked`; `landed` and `cancelled` are errors.
- `TestPrune_DropsFinishedEntriesPast14DaysOrBeyond200`: a `landed` entry with both results and `EndedAt` 15 days old goes; one 13 days old stays; of 205 finished entries the 5 oldest go; a `failed` entry 30 days old stays (it is not finished); a `landed` entry with no `BranchResult` stays.
- `TestAddNote_KeepsTheLast50`.
- `TestActiveAndNext`: `Active` finds a `landed` entry whose `OwnerCheckout` or `BranchResult` is nil and no entry that is finished; `Next` skips `conflict` and `failed`.

- [ ] **Step 4: Write the failing merge-message tests** (`landq/message_test.go`)

```go
func TestMergeMessages_SubjectAndTrailers(t *testing.T) {
	e := Entry{Key: "ADEVT-1164", Branch: "aidanb/land-queue", PullRequest: "weaver:pr/42"}
	assert.Equal(t, []string{
		"[ADEVT-1164] Merge branch 'aidanb/land-queue'",
		"Landed-by: loom land queue\nPull-request: weaver:pr/42",
	}, MergeMessages(e))
	e.Key, e.PullRequest = "", ""
	assert.Equal(t, []string{"Merge branch 'aidanb/land-queue'", "Landed-by: loom land queue"}, MergeMessages(e))
}
```

The trailers are one `-m` value, so git writes them as one paragraph and `git interpret-trailers --parse` reads both. `TestMergeMessages_CarryAnyBranchNameAsOneArgument`: a branch `it's"x` and one of 250 characters appear whole in the subject.

- [ ] **Step 5: Run the tests; they fail to compile**

Run: `loom job run -d "landq tests (red)" -- env CGO_ENABLED=0 go test ./landq/`
Expected: FAIL, undefined `ParseConfig`, `MatchPath`, `LoadQueue`.

- [ ] **Step 6: Implement `config.go`, `glob.go`, `queue.go`, `message.go`**

- `ParseConfig` follows `watch.ParseConfig`: a raw struct of pointers, `DisallowUnknownFields`, one object only, every error names the key (`checks[2].mem: …`).
- `LoadQueue` and `SaveQueue` follow `watch.LoadMemory` and `watch.SaveMemory` (version read first, `MkdirAll` 0700, `config.AtomicWriteFile`).
- `Retry` sets `Order` to one less than the lowest `Order` in the queue.
- `Add`'s validation order is the test's; an entry's first note is `"added"`.

- [ ] **Step 7: Write `landq/CLAUDE.md` and `landq/README.md`**

`CLAUDE.md` in the root file's rule shape, with these rules (Task 2 adds the rule table's):
- Any fault in `loom-land.json` invalidates the whole file, with an error naming the key. **Enforced** by `TestParseConfig_AnyFaultInvalidatesTheWholeFile`.
- A `land-queue.json` that won't load, or that a newer loom wrote, is an error and is never written. **Enforced** by `TestLoadQueue_AFileItCannotReadIsAnErrorAndIsLeftAlone`.
- Unknown top-level keys of the queue file are written back. **Enforced** by `TestSaveQueue_KeepsUnknownTopLevelKeys`.

Pointers: the README, the spec, and `docs/claude/land-queue.md` (Task 4 writes it). `README.md`: what the package is, a Files table, the entry's states.

- [ ] **Step 8: Run the gate**

Run: `gofmt -l landq/`, then `loom job run -d "landq + docs lint" -- env CGO_ENABLED=0 go test ./landq/ ./tools/claudemd/ .`
Expected: no gofmt output; PASS (the root package's `TestRepo_ClaudeMDStructure` accepts the new package's docs).

- [ ] **Step 9: Commit**

```bash
git add landq && git commit -m "[ADEVT-1164] feat(landq): the checks file, its globs and the queue file" -- landq
```

---

### Task 2: `landq` — the rule table

**Files:**
- Create: `landq/decide.go`, `landq/apply.go`
- Modify: `landq/CLAUDE.md`, `landq/README.md`
- Test: `landq/decide_test.go`, `landq/apply_test.go`, `landq/pure_test.go`

**Interfaces:**
- Consumes: Task 1's `Queue`, `Entry`, `CheckRun`, `Run`, `Check`, `CheckoutResult`, `BranchResult`.
- Produces:

```go
type Snapshot struct {
	Now           time.Time
	Enabled       bool   // the workspace's switch
	QueueErr      string // why the queue file did not load
	InFlight      bool   // an action is out
	FetchErr      string // this tick's fetch failed
	OriginBase    string // origin's base as fetched this tick; "" when no fetch ran
	ConfigErr     string // loom-land.json is missing or invalid at the last fetched base
	MergeOnOrigin bool   // the active entry's Merge is OriginBase or behind it
}

// JobObs is one work-queue job as a tick saw it. State is RunWaiting,
// RunRunning, RunPassed (exit 0) or RunFailed (any other end).
type JobObs struct {
	State   RunState
	Exit    int
	Why     string
	Started time.Time
	Ended   time.Time
}

type ActionKind string

const (
	ActWait         ActionKind = "wait"
	ActMerge        ActionKind = "merge"
	ActSelect       ActionKind = "select"
	ActRun          ActionKind = "run"
	ActTimeout      ActionKind = "timeout"
	ActPush         ActionKind = "push"
	ActLanded       ActionKind = "landed"
	ActRestart      ActionKind = "restart"
	ActStop         ActionKind = "stop"
	ActCancel       ActionKind = "cancel"
	ActFastForward  ActionKind = "fast_forward"
	ActDeleteBranch ActionKind = "delete_branch"
)

type Action struct {
	Kind    ActionKind `json:"kind"`
	Entry   int64      `json:"entry,omitempty"`
	Base    string     `json:"base,omitempty"`    // ActMerge
	Merge   string     `json:"merge,omitempty"`   // ActSelect, ActRun, ActPush
	Check   string     `json:"check,omitempty"`   // ActRun, ActTimeout
	Attempt int        `json:"attempt,omitempty"` // ActRun: 1 or 2
	Job     int64      `json:"job,omitempty"`     // ActTimeout
	State   State      `json:"state,omitempty"`   // ActStop: conflict or failed
	Reason  string     `json:"reason,omitempty"`  // ActWait, ActStop, ActLanded
}

type Result struct {
	Action Action
	Err    string // a timeout or network error: counted, three in a row stop the entry
	Busy   bool   // ActSelect: a job still runs in a check's checkout; nothing changes

	Merge     string   // ActMerge: the merge commit
	Already   bool     // ActMerge: the commit is already on origin's base
	Conflicts []string // ActMerge
	Refused   string   // ActMerge, ActPush: git's output for a refusal that is no conflict and no moved base

	Checks        []Check  // ActSelect
	Skipped       []string // ActSelect
	InvalidConfig string   // ActSelect: the merged tree's loom-land.json is invalid

	Job         int64    // ActRun
	FirstTail   []string // ActRun, attempt 2
	FailedTests []string // ActRun, attempt 2

	Moved    bool            // ActPush: rejected because origin's base moved
	Checkout *CheckoutResult // ActFastForward
	Branch   *BranchResult   // ActDeleteBranch
}

func WantsFetch(q Queue, lastFetch, now time.Time) bool
func Observe(q Queue, jobs map[int64]JobObs, now time.Time) Queue
func Decide(s Snapshot, q Queue) []Action
func Begin(q Queue, a Action, now time.Time) Queue
func Apply(q Queue, r Result, now time.Time) Queue
```

All five return a new `Queue` or a value and change nothing they are given (`q.Clone()` first).

- [ ] **Step 1: Write the failing `Decide` table** (`landq/decide_test.go`)

`TestDecide_TheFirstRuleThatMatchesDecides`, one or more cases per spec rule, each a snapshot, a queue built by small helpers (`queued(id)`, `checking(id, base, merge, runs…)`), and the exact `[]Action` expected. `e` is `q.Active()`, else `q.Next()`.

| Rule | Condition, in the types' terms | Expected |
|---|---|---|
| 1 | `!s.Enabled`, or `s.QueueErr != ""` | one `ActWait` with the reason (`"the land queue is off"`, or the queue error) |
| 2 | `s.InFlight` | nil |
| 3 | no `e` | nil |
| 19 | `e.State == Landed`, `OwnerCheckout == nil` | `ActFastForward` |
| 19 | `e.State == Landed`, `OwnerCheckout != nil`, `BranchResult == nil` | `ActDeleteBranch` |
| 19 | as above with `s.FetchErr` and `s.ConfigErr` set | the same action: after-steps wait for neither |
| 4 | `s.FetchErr != ""` | `ActWait`, reason holds the error |
| 5 | `s.ConfigErr != ""` | `ActWait`, reason holds the fault; no entry changes |
| 6 | `e.CancelAsked` | `ActCancel` |
| restart | `e.Merge != ""`, `s.MergeOnOrigin`, state `checking` or `pushing` | `ActLanded`, reason `"the push had already landed"` |
| 7 | state `checking` or `pushing`, `s.OriginBase != ""`, `!= e.Base` | `ActRestart` |
| 7 | state `checking`, `s.OriginBase == ""` (no fetch this tick) | not a restart |
| 8 | `e.Merge == ""`, `e.Restarts >= 5` | `ActStop{State: Failed, Reason: "origin's main kept moving"}` |
| 9 | `e.Merge == ""`, state `queued` or `merging`, `s.OriginBase != ""` | `ActMerge{Base: s.OriginBase}` |
| 9 | the same with `s.OriginBase == ""` | `ActWait`, `"origin's main has not been fetched"` |
| 12 | `checking`, `!e.Selected` | `ActSelect{Merge: e.Merge}` |
| 12 | a check with no run | `ActRun{Check, Attempt: 1, Merge: e.Merge}`, the first such check in order |
| 13 | a check's last run `RunRunning`, `!TimedOut`, `s.Now.Sub(Started) > Timeout` | `ActTimeout{Check, Job}` |
| 13 | the same run with `TimedOut` already set | not a second timeout |
| 14 | a check with one run, `RunFailed` | `ActRun{Check, Attempt: 2, Merge: e.Merge}` |
| 15 | a check with two runs, the second `RunFailed` | `ActStop{State: Failed, Reason: "check <name> failed twice"}` |
| 16 | `e.Selected`, every check's last run `RunPassed` with `Run.Merge == e.Merge`, `s.OriginBase == e.Base` | `ActPush{Merge: e.Merge}` |
| 16 | `e.Selected` with no checks | `ActPush` |
| 16 | all passed, `s.OriginBase == ""` | `ActWait` |
| — | a check still `RunWaiting` or `RunRunning` within its timeout, others passed | nil |

Rule 15 is looked for across every check before rule 14 is, and rule 13 before both, so one check's second failure stops the entry while another's retry is still owed.

Skip-ahead, as its own test `TestDecide_AStoppedEntryIsOutOfTheLine`: entries 1 (`conflict`), 2 (`failed`) and 3 (`queued`) with a fetched base give `ActMerge` for entry 3. And `TestDecide_OneEntryAtATime`: entry 1 `checking` with a run in flight and entry 2 `queued` give nil.

- [ ] **Step 2: Write the invariant test that it never lands red**

`TestDecide_PushesOnlyWhenEverySelectedChecksLastRunPassedOnThatMerge`: generate entries over the cross product of state (`checking`, `pushing`), `Selected` (true, false), and for two checks each of: no run; one run in each `RunState`; two runs with the second in each `RunState`; a passed run whose `Merge` is another SHA. For every combination, `Decide` returns `ActPush` if and only if `Selected` and each check's last run is `RunPassed` with `Run.Merge == e.Merge`. Use a fixed nested loop, no randomness.

- [ ] **Step 3: Write the failing `Observe`, `WantsFetch`, `Begin` and `Apply` tests** (`landq/apply_test.go`)

`Observe`:
- `TestObserve_RecordsAFinishedRunOnce`: a `RunRunning` run whose job is `RunPassed` with `Ended` becomes `RunPassed` with `Ended`, `Exit`; a later `Observe` with the job absent leaves it passed.
- `TestObserve_ARunWhoseJobIsGoneIsAFailedRun`: a run still `RunWaiting` or `RunRunning` whose job is not in the map becomes `RunFailed`, `Why: "the job's record is gone"`.
- `TestObserve_ATimedOutRunEndsFailedWhateverItsJobSays`: a run with `TimedOut` whose job reports `RunFailed` (cancelled) or `RunPassed` (it exited 0 as it was signalled) becomes `RunFailed`, `Why: "timed out"`.
- `TestObserve_LooksOnlyAtTheActiveEntry`, and it copies `Started` when the job starts.

`WantsFetch` (`TestWantsFetch`): false with no active or queued entry; false for a `landed` entry with after-steps pending; true for `queued`, `merging`, `pushing`; for `checking` true when every check's last run passed, otherwise true only when `now.Sub(lastFetch) >= time.Minute`.

`Begin`: `ActMerge` sets `State = Merging` and `Base = a.Base`; `ActPush` sets `Pushing`; any other kind changes nothing.

`Apply`, a table `TestApply_RecordsWhatTheActionFound`:

| Result | Entry afterwards |
|---|---|
| `ActMerge`, `Merge: "m1"` | `Checking`, `Merge == "m1"`, `Errors == 0` |
| `ActMerge`, `Already` | `Landed`, `LandedAt`, `Merge == ""`, note `"already on main"` (rule 9) |
| `ActMerge`, `Conflicts: ["a.go"]` | `Conflict`, `StopReason: "the merge conflicted"`, `StopDetail: "a.go"` (rule 10) |
| `ActMerge`, `Refused: "hook says no"` | `Failed`, `StopDetail` holds it (rule 11) |
| `ActSelect`, `Busy` | unchanged, `Errors` unchanged |
| `ActSelect`, `InvalidConfig: "checks[0].mem…"` | `Failed`, `StopReason: "the land leaves loom-land.json invalid"` (rule 12) |
| `ActSelect`, `Checks: [a, b]`, `Skipped: ["c"]` | `Selected`, two `CheckRun`s with no runs, `Skipped` |
| `ActSelect`, no checks | `Selected`, note `"no checks selected"` |
| `ActRun` attempt 1, `Job: 7` | that check gains `Run{Job: 7, Merge: action.Merge, State: RunWaiting}` |
| `ActRun` attempt 2, `Job: 9`, `FirstTail`, `FailedTests` | a second run; `FirstTail` and `FailedTests` stored, the latter cut to 20 |
| `ActTimeout` | that check's last run has `TimedOut` |
| `ActPush` ok | `Landed`, `LandedAt` |
| `ActPush`, `Moved` | as `ActRestart` (rule 17) |
| `ActPush`, `Refused` | `Failed`, `StopDetail` holds git's output (rule 18) |
| `ActLanded` | `Landed`, note with the reason |
| `ActRestart` | `Merging`, `Restarts + 1`, and `Base`, `Merge`, `Checks`, `Selected`, `Skipped` zero |
| `ActStop` | the action's `State`, `StopReason`, `EndedAt` unset (a stop is not finished) |
| `ActCancel` | `Cancelled`, `EndedAt` |
| `ActFastForward`, `Checkout` | `OwnerCheckout` set |
| `ActDeleteBranch`, `Branch` | `BranchResult` set, `EndedAt` set |

Errors (`TestApply_ThreeErrorsInARowStopTheEntry`): `Err` on `ActMerge` twice leaves the state and sets `Errors` 2 and `LastError`; a third makes it `Failed` with `StopDetail` the last error; a success between resets the count. `TestApply_AnAfterStepThatFailsThreeTimesIsRecordedAndTheEntryStaysLanded`: three `Err` results on `ActFastForward` give `OwnerCheckout{Outcome: "error", Detail: err}` and state `Landed`; likewise `ActDeleteBranch` gives `BranchResult{Deleted: false, Why: err}`.

Also: every `Apply` that stops, cancels or restarts an entry marks its unfinished runs `RunFailed`, `Why: "cancelled"`; a result naming an entry the queue no longer holds, or one whose `Action.Merge` is not the entry's `Merge` (a late result after a restart), changes nothing; every transition appends a note; `Apply` ends with `Prune`.

- [ ] **Step 4: Write the purity test** (`landq/pure_test.go`)

`TestLandqImportsNoIOBeyondTheQueueFile`: parse every non-test file of the package with `go/parser`; fail on an import of `os/exec`, `net`, `net/http`, or any path under `github.com/aidan-bailey/loom/` except `config`; fail when `decide.go` or `apply.go` imports `os`, `io` or `config`. Follow `docs/claude/adding-an-enforce-test.md` (a detection table of planted import lists, parsed from strings, pins the matcher).

- [ ] **Step 5: Run; the tests fail to compile**

Run: `loom job run -d "landq rule table (red)" -- env CGO_ENABLED=0 go test ./landq/`
Expected: FAIL, undefined `Decide`, `Apply`.

- [ ] **Step 6: Implement `decide.go` and `apply.go`**

`Decide` is one function with a `// rule N` comment at each case, in the table's order, as `watch/decide.go` is. `Apply` is a switch on `r.Action.Kind` with `// rule N` at 10, 11, 17 and 18.

- [ ] **Step 7: Add the rules to `landq/CLAUDE.md`, and the table's shape to the README**

- `Observe`, `Decide`, `Begin` and `Apply` do no I/O and change nothing they are given. **Enforced** by `TestLandqImportsNoIOBeyondTheQueueFile`.
- `Decide` returns a push only when every selected check's last run passed on that exact merge commit. **Enforced** by `TestDecide_PushesOnlyWhenEverySelectedChecksLastRunPassedOnThatMerge`.
- A run whose job can't be found is a failed run. **Enforced** by `TestObserve_ARunWhoseJobIsGoneIsAFailedRun`.
- A rule widened or reordered needs a failing case in `TestDecide_TheFirstRuleThatMatchesDecides` first. **Convention.**

- [ ] **Step 8: Run the gate, then commit**

Run: `gofmt -l landq/`, then `loom job run -d "landq + docs lint" -- env CGO_ENABLED=0 go test ./landq/ ./tools/claudemd/ .`
Expected: PASS.

```bash
git add landq && git commit -m "[ADEVT-1164] feat(landq): the land queue's rule table" -- landq
```

---

### Task 3: `session/git` — the merge, the push of the base, the leased delete and the shared fast-forward

**Files:**
- Create: `session/git/land_queue.go`
- Modify: `session/git/land.go` (the block from `path, err := g.checkoutOf(name)` to the function's end moves into `FastForwardBase`), `session/git/CLAUDE.md`, `session/README.md` (the `git` section)
- Test: `session/git/land_queue_test.go`, `session/git/push_enforce_test.go`

**Interfaces:**
- Consumes: the package's `runGitOutput`, `runGitCombined`, `resolveRef`, `isFullSHA`, `isAncestorIn`, `isBaseBranch`, `checkoutWith`, `branchBusyError`, `gitLandTimeout`, `gitPushTimeout`, `gitPushWaitDelay`, `redactURLs`, `boundTo`, `ErrTimeout`; the fixtures `pushRepo`, `newClone`, `newRepo`, `commitFile`, `runGit`, `revParse`.
- Produces:

```go
// Merged is what MergeNoFF found. Exactly one of SHA, Already, Conflicts
// and Refused is set when the error is nil.
type Merged struct {
	SHA       string   // the merge commit
	Already   bool     // commit is already reachable from base
	Conflicts []string // the conflicted paths; the merge was aborted
	Refused   string   // git's output for any other refusal (a hook, no identity)
}

// MergeNoFF syncs the detached worktree at checkout to base
// (SyncDetachedWorktree) and merges commit there with --no-ff, one -m per
// message. base and commit are full SHAs. An error is a failure to find
// out (a timeout, a checkout it could not sync), never a refusal.
func MergeNoFF(repoPath, checkout, base, commit string, messages []string, runner CommandRunner) (Merged, error)

func CommitExists(repoPath, sha string, runner CommandRunner) (bool, error)
func IsAncestor(repoPath, ancestor, descendant string, runner CommandRunner) (bool, error)
func ChangedPaths(repoPath, from, to string, runner CommandRunner) ([]string, error)

var ErrBaseMoved = errors.New("origin's base branch moved")

// PushRefusedError is a push origin answered and refused for a reason other
// than a moved base (a hook, permissions). Output is git's, URLs redacted.
type PushRefusedError struct{ Output string }

// PushBase pushes sha to origin's base branch: the one push of the base
// loom makes, and only the land queue calls it.
func PushBase(repoPath, base, sha string, runner CommandRunner) error

// DeleteRemoteBranch deletes origin's branch while it is still at sha.
// deleted false with a why is a branch kept ("moved to <sha>", "already
// gone"); an error is a failure to find out.
func DeleteRemoteBranch(repoPath, branch, sha, base string, runner CommandRunner) (deleted bool, why string, err error)

type FFOutcome string

const (
	FFForwarded FFOutcome = "fast_forwarded"  // the checkout was fast-forwarded
	FFRefMoved  FFOutcome = "ref_moved"       // checked out nowhere: the ref was moved
	FFUpToDate  FFOutcome = "up_to_date"      // local already holds target
	FFBehind    FFOutcome = "behind"          // dirty checkout: left alone
	FFDiverged  FFOutcome = "diverged"        // local holds commits target lacks
	FFBusy      FFOutcome = "busy"            // being rebased or bisected, or no longer checked out there
	FFNoLocal   FFOutcome = "no_local_branch" // the repository has no local base branch
)

type FastForward struct {
	Outcome FFOutcome
	Path    string // the checkout holding the branch, "" for none
	N       int    // FFBehind: first-parent commits behind; FFDiverged: commits target lacks
	Detail  string // FFBusy: why
	Head    string // the local branch's tip afterwards
}

// FastForwardBase moves the local branch name to target by fast-forward
// only, with Land's rules. from is the local tip the caller compared, ""
// to read it. Every outcome but FFForwarded and FFRefMoved changed nothing.
func FastForwardBase(repoPath, name, from, target string, runner CommandRunner) (FastForward, error)
```

- [ ] **Step 1: Write the failing tests** (`session/git/land_queue_test.go`), on real git

A fixture `landQueueRepo(t)` extends `pushRepo`: the clone, the bare origin, a branch `feat` with one commit pushed to origin, and `checkout := filepath.Join(clone, ".loom", "land-checkout")`.

`MergeNoFF`:
- `TestMergeNoFF_MakesAMergeCommitOfTheBaseAndTheCommit`: `rev-list --parents -n1 <SHA>` is `<SHA> <base> <commit>`; `log -1 --format=%s` is the first message; `interpret-trailers --parse` of the body lists `Landed-by: loom land queue`; the clone's own `HEAD`, `refs/heads/main` and worktree are unchanged.
- `TestMergeNoFF_ACommitAlreadyOnTheBaseIsAlready`: no commit made.
- `TestMergeNoFF_AConflictNamesThePathsAndLeavesNoMergeBehind`: `Conflicts == ["feat.txt"]`; afterwards `git -C checkout status --porcelain` is empty and there is no `MERGE_HEAD`.
- `TestMergeNoFF_AHookThatRefusesIsARefusalWithItsOutput`: an executable `commit-msg` hook in the clone's hooks dir printing `no thanks` and exiting 1 gives `Refused` containing `no thanks`, and no error. Skip on Windows.
- `TestMergeNoFF_NoIdentityIsARefusal`: with `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_SYSTEM=/dev/null` and `user.useConfigOnly=true` set in the clone, `Refused` is non-empty.
- `TestMergeNoFF_DiscardsAHalfDoneMergeFromBefore`: leave the checkout mid-conflict, call again with a clean commit, and it merges.
- `TestMergeNoFF_RunsWithNoEditorNoPromptAndNoNoVerify`: a recording runner (as `pushRecorder`) sees the merge command's args contain `--no-ff` and no `--no-verify`, and its env hold `GIT_EDITOR=:` and `GIT_TERMINAL_PROMPT=0`.

`PushBase`:
- `TestPushBase_PushesTheExactCommitToOriginsBase`: origin's `refs/heads/main` is the merge SHA; the clone's local `main` did not move.
- `TestPushBase_AMovedBaseIsErrBaseMovedAndOriginKeepsItsTip`: another clone pushes to main first; `errors.Is(err, ErrBaseMoved)`.
- `TestPushBase_AHookRefusalIsAPushRefusedError`: a `pre-receive` hook in the bare origin exiting 1; `errors.As` finds `*PushRefusedError`, and its `Output` carries no URL userinfo.
- `TestPushBase_AnUnreachableOriginIsNeitherOfThose`: origin's URL set to a path that does not exist; the error is not `ErrBaseMoved` and not a `*PushRefusedError`.
- `TestPushBase_RefusesAShaThatIsNotFullOrABranchThatIsNotTheBase`: `PushBase(clone, "feat", sha, nil)` is refused before any push.
- `TestPushBase_RunsWithNoPromptAndAWaitDelay`.

`DeleteRemoteBranch`:
- `TestDeleteRemoteBranch_DeletesABranchStillAtTheCommit`: `ls-remote --heads origin feat` is empty; the clone's local `feat` still exists.
- `TestDeleteRemoteBranch_KeepsABranchThatMoved`: push a second commit to origin's `feat`; `deleted` is false, `why` starts `moved to`, origin's `feat` is the second commit.
- `TestDeleteRemoteBranch_ABranchAlreadyGoneIsKeptAsGone`: `why == "already gone"`, no error.
- `TestDeleteRemoteBranch_NeverDeletesTheBase`: `branch == base` is an error and origin's main stands.
- `TestDeleteRemoteBranch_TheLeaseHoldsWhenTheBranchMovesAfterTheLook`: a runner that pushes to `feat` just before the delete command runs (as `movingRunner`); the branch is kept.

`FastForwardBase`:
- `TestFastForwardBase_FastForwardsACleanCheckout` (`FFForwarded`, `Head == target`).
- `TestFastForwardBase_MovesTheRefWhenCheckedOutNowhere` (`FFRefMoved`).
- `TestFastForwardBase_ADirtyCheckoutIsLeftAndCountsTheLandsBehind`: two merge commits ahead on first-parent give `FFBehind`, `N == 2`; the modified tracked file and `refs/heads/main` are untouched. An untracked file alone does not make it dirty.
- `TestFastForwardBase_ACheckoutWithItsOwnCommitsIsDivergedAndCounted` (`FFDiverged`, `N` is `rev-list --count target..local`).
- `TestFastForwardBase_ARefAheadOfTheTargetIsLeftAndCounted`: main checked out nowhere and two commits ahead of target; `FFDiverged`, `N == 2`, ref unmoved.
- `TestFastForwardBase_ABranchBeingRebasedIsBusy` (reuse `rebaseMainInTheCheckout`), `TestFastForwardBase_AlreadyThere` (`FFUpToDate`), `TestFastForwardBase_NoLocalBranch` (`FFNoLocal`).
- `TestFastForwardBase_StatusReadsTakeNoOptionalLocks`, as `TestLand_StatusReadsTakeNoOptionalLocks`.

`ChangedPaths`, `IsAncestor`, `CommitExists`: one test each, including that a git failure is an error and never a `false` or an empty list.

- [ ] **Step 2: Write the enforce tests** (`session/git/push_enforce_test.go`), per `docs/claude/adding-an-enforce-test.md`

- `TestNoPushIsForcedOrUnverified`: scan the repository's non-test, non-vendor Go files; for every call whose string-literal arguments include `"push"`, fail on a literal `--force`, `-f`, `--no-verify` or a bare `--force-with-lease`; a literal starting `--force-with-lease=` is allowed in `session/git/land_queue.go` only. Pin the matcher with a detection table of source strings.
- `TestOnlyTheLandQueueCallsPushBase`: the selector `PushBase` on the `session/git` import (resolve the alias per file) appears in no non-test file but `core/landq_actions.go`.

- [ ] **Step 3: Run; the new tests fail to compile, and every `TestLand_…` still passes**

Run: `loom job run -d "session/git tests (red)" -- env CGO_ENABLED=0 go test ./session/git/`
Expected: FAIL, undefined `MergeNoFF`, `PushBase`, `FastForwardBase`.

- [ ] **Step 4: Implement `land_queue.go`, and make `Land` call `FastForwardBase`**

- `MergeNoFF`: `IsAncestor(commit, base)` first; then `SyncDetachedWorktree`; then `merge --no-ff -m … <commit>` in the checkout under `gitLandTimeout`. On a failure: `diff --name-only --diff-filter=U` non-empty is a conflict, then `merge --abort`; empty is `Refused` with the combined output, bounded and redacted; a deadline is `ErrTimeout`.
- `PushBase`: `push --porcelain origin <sha>:refs/heads/<base>`, built and bounded as `PushBranch`'s push is. Classify by the porcelain ref line: a `!` line whose summary starts `[rejected]` is `ErrBaseMoved`; any other `!` line is `*PushRefusedError`; no ref line is a plain error. It verifies `base` with `isBaseBranch` and `sha` with `isFullSHA` first.
- `DeleteRemoteBranch`: `ls-remote --heads origin refs/heads/<branch>` first (absent: `"already gone"`; another SHA: `"moved to <12 chars>"`), then `push --porcelain --force-with-lease=refs/heads/<branch>:<sha> origin :refs/heads/<branch>`; a `!` line is a kept branch, `why` its summary.
- `FastForwardBase`: `Land`'s end, with its status reads under `noOptionalLocks`, `merge --ff-only --no-autostash <target>` under `gitLandTimeout`, and `update-ref refs/heads/<name> <target> <from>`.
- `Land` keeps every check before `checkoutOf` and maps an outcome back to the error it returned before (`FFBehind`: `"%s is checked out at %s with uncommitted changes"`; `FFBusy`: its detail). Not one assertion in `land_test.go` changes.

- [ ] **Step 5: Add the rules to `session/git/CLAUDE.md`** (under "Branches and sidecars"), and the functions to `session/README.md`'s `git` section

- Only `PushBase` pushes the base branch, and only the land queue calls it; `PushBranch` still refuses the base. **Enforced** by `TestOnlyTheLandQueueCallsPushBase` and `TestPushBranch_NeverPushesTheBaseBranch`.
- No push is forced or `--no-verify`; the one lease is `DeleteRemoteBranch`'s, which always names the commit. **Enforced** by `TestNoPushIsForcedOrUnverified` and `TestDeleteRemoteBranch_KeepsABranchThatMoved`.
- `FastForwardBase` keeps `Land`'s rules (fast-forward only, nothing changed on a refusal, exactly the SHA it was given), and `Land` calls it. **Enforced** by the `TestFastForwardBase_…` tests and the unchanged `TestLand_…` tests.
- `MergeNoFF` merges only in the land queue's own detached worktree, never `--no-verify`, and leaves no half-done merge. **Enforced** by `TestMergeNoFF_AConflictNamesThePathsAndLeavesNoMergeBehind` and `TestMergeNoFF_RunsWithNoEditorNoPromptAndNoNoVerify`.

- [ ] **Step 6: Run the gate, then commit**

Run: `gofmt -l session/git/`; `loom job run -d "session/git + enforce + docs" -- env CGO_ENABLED=0 go test ./session/... ./internal/exec/ ./tools/claudemd/ .`; `loom job run -d "windows build" -- env GOOS=windows CGO_ENABLED=0 go build ./...`
Expected: PASS; the build succeeds.

```bash
git add session/git/land_queue.go session/git/land_queue_test.go session/git/push_enforce_test.go
git commit -m "[ADEVT-1164] feat(git): the land queue's merge, push of the base, leased delete and shared fast-forward" -- session/git session/README.md
```

---

### Task 4: `core` — the land queue subsystem, and its switch in `config`

**Files:**
- Modify: `config/settings.go` (the field beside `PushOnCommit`, `Clone`, the accessors), `config/settings_test.go`
- Modify: `core/settings.go` (`SaveSettings` keeps the switch, beside the `Watch` line), `core/settings_test.go`
- Modify: `core/gate.go` (`gateLandQueue`, its `String()` case `"land_queue"`, its `gateIntervals` entry), `core/gate_test.go` (`TestGateIntervalsUseEachJobsInterval`)
- Modify: `core/workspace.go` (`landq *landqState`, beside `watch`), `core/tick.go` (`m.maybeLandQueue()` after `m.maybeWatch()`), `core/model.go` (`Deliver` cases)
- Create: `core/landq.go` (state, cadence, poll, snapshot, notices), `core/landq_actions.go` (one runner per action, the delivery)
- Create: `docs/claude/land-queue.md`; modify `docs/claude/INDEX.md`, `landq/CLAUDE.md` (the pointer), `core/README.md` (the files)
- Test: `core/landq_test.go`, `core/landq_actions_test.go`

**Interfaces:**
- Consumes: all of Tasks 1–3. From `core`: `m.submitJob(sched.Submit) (sched.JobID, string, error)`, `m.cancelJob(id, reason) error`, `m.queue.index(id)`, `m.queue.store.Jobs`, `m.queue.jobDir(id)`, `readLogTail(path, want)`, `endedHow(rec)`, `m.spawnBackground(job)`, `m.emit(Notice{…})`, `m.gate(kind)`, `m.gateDue`, `m.Loaded()`, `m.isLoadedWS(ws)`, `settingsDir(ws)`; the watcher's shape in `core/watch.go` (`watchFor`, `watchOf`, `maybeWatch`, `startWatchPoll`, `deliverWatch`).
- Produces (Task 5 calls these):

```go
// config
LandQueue *bool `json:"land_queue,omitempty"`
func (s Settings) LandQueueEnabled() bool
func (c *Config) GetLandQueueEnabled() bool

// core/landq.go
const landQueueInterval = 15 * time.Second

type landqState struct {
	path     string // <configDir>/land-queue.json
	q        landq.Queue
	loaded   bool
	loadErr  string
	base     string // the base branch's name, once a poll resolved it
	origin   string // origin's base at the last fetch
	fetchErr string
	cfgErr   string
	fetched  time.Time
	polling  bool
	acting   bool
	actions  []landq.Action // the last tick's decisions, for status
	noticed  string         // the wait reason last raised as a notice
}

func (m *Model) landqFor(ws *Workspace) *landqState // creates it and loads the queue file, on the loop
func (m *Model) landqOf(ws *Workspace) *landqState  // nil unless ws is served, has a repository and the switch is on
func (m *Model) landqSave(st *landqState) error     // SaveQueue; a failure is notified and returned
func (m *Model) landqKick()                         // expedite the gate and run maybeLandQueue
func (m *Model) maybeLandQueue() bool
```

- [ ] **Step 1: The setting, test first**

`TestSettings_LandQueueIsOffUntilSet` (copy `TestSettings_PushOnCommitIsOffUntilSet`'s three assertions for `land_queue`), a `LandQueue` case in `TestSettings_CloneSharesNothing`, and `TestSaveSettings_KeepsTheLandQueueSwitch` beside `TestSaveSettings_KeepsTheWatchSwitch`. Run them red, add the field, accessors, `Clone` line and the `SaveSettings` line, run them green.

- [ ] **Step 2: Write the rig and the failing land tests** (`core/landq_test.go`)

`newLandqRig(t, checks string)`:
- a bare origin and a clone on `main` (real git, identity set in the clone's config), with `loom-land.json` holding `checks` committed and pushed to origin's main;
- a model as `wqLiveModel` builds (`sched.TestRunner()`, a loaded job queue), and a workspace as `watchWorkspace` builds, with `LandQueue` on;
- `rig.branch(name, file, content) (sha string)`: a commit on a new branch off origin's main, pushed to origin;
- `rig.add(a landq.Add) int64`: `st.q.Add`, then `landqSave`;
- `rig.until(cond func(landq.Queue) bool)`: loops `m.landqKick()` and `wqPump`, 30 s deadline, as `wqWait`;
- `rig.entry(id)`, `rig.origin(ref) string`, `rig.notices() []string`.

Checks in tests are shell one-liners: `["sh","-c","exit 0"]` passes; `["sh","-c","echo '--- FAIL: TestFlaky (0.00s)'; test -f seen || { touch seen; exit 1; }"]` fails once and passes on retry (an untracked file survives in the check's checkout); `["sh","-c","echo '--- FAIL: TestRed'; exit 1"]` always fails.

Tests, each ending in the entry's state and what origin holds:
- `TestLandQueue_LandsAQueuedCommitAsANoFFMergeOnOrigin`: entry `{Key: "ADEVT-1", Branch: "feat", PullRequest: "pr/7"}`. Origin's main has two parents (the old main, the commit), subject `[ADEVT-1] Merge branch 'feat'`, trailers `Landed-by: loom land queue` and `Pull-request: pr/7`; the author is the clone's `user.name`. The entry is `landed` with `BranchResult.Deleted`, `OwnerCheckout.Outcome == "fast_forwarded"`; `ls-remote --heads origin feat` is empty; the clone's checked-out `main` is at the merge; one notice names the merge's short SHA.
- `TestLandQueue_NeverPushesWhenACheckFailsTwice`: origin's main is unchanged; the entry is `failed`, `StopReason == "check red failed twice"`; the check has two runs and a `FirstTail` holding `--- FAIL: TestRed`; origin's `feat` still exists; one notice gives the reason.
- `TestLandQueue_APassOnRetryLandsAndRecordsWhatFailedFirst`: `landed`; the check has two runs with different job IDs, `FirstTail` non-empty, `FailedTests == ["TestFlaky"]` with `failure_pattern` `^--- FAIL: (\S+)`; a check with no pattern records none.
- `TestLandQueue_AConflictStopsTheEntryAndALaterOneLands`: entry 1 conflicts with a commit pushed to origin's main after its branch was cut (`conflict`, `StopDetail` names the path), entry 2 lands past it.
- `TestLandQueue_OneEntryAtATime`: with a check gated on a file (`wqGated`), entry 2 stays `queued` while entry 1 is `checking`; releasing the gate lands 1, then 2, and origin's first-parent history holds both merges in that order.
- `TestLandQueue_MergesAgainWhenOriginMovesWhileChecksRun`: push to origin's main while the gated check runs; after the next fetch the entry's `Restarts` is 1, the first job ends `Cancelled`, and it lands on the new main. Shorten the once-a-minute fetch by setting `st.fetched` to the zero time.
- `TestLandQueue_APushRejectedBecauseOriginMovedMergesAgain`: an executor (as `movingRunner`, through the `landqExec` seam below) pushes to origin's main just before the base push; `Restarts` 1, then `landed`, and no check result of the first merge was used for the second.
- `TestLandQueue_EntriesAndRunningChecksSurviveARestart`: with the gated check running, build a second model over the same global dir and the same workspace (`wqRestart`'s way); release the gate; the second model lands the entry with the same job ID on record.
- `TestLandQueue_APushThatLandedBeforeACrashIsSeenAsLanded`: seed an entry `pushing` whose `Merge` is already origin's main; it becomes `landed` and the executor recorded no second push.
- `TestLandQueue_ADirtyOwnerCheckoutIsLeftAndReportedBehind` (`Outcome == "behind"`, `N == 1`, the notice says so) and `TestLandQueue_ADivergedOwnerCheckoutIsReportedAndItsCommitsAreNeverPushed` (origin's main holds no local-only commit).
- `TestLandQueue_ABranchThatMovedSinceIsKept`: push another commit to origin's `feat` while the check is gated; `BranchResult{Deleted: false}` with the reason, and the entry is still `landed`.
- `TestLandQueue_ReadsTheChecksFileFromOriginsMainNeverTheBranch`: origin's file has the always-failing check; the branch rewrites `loom-land.json` to a passing one. The entry fails on origin's check.
- `TestLandQueue_ALandThatLeavesTheChecksFileInvalidFails`: the branch makes `loom-land.json` `{}`; `failed`, `StopReason == "the land leaves loom-land.json invalid"`, nothing pushed.
- `TestLandQueue_NoCheckSelectedGoesStraightToThePush`: every check has `when.paths: ["never/**"]`; `landed`, `Skipped` lists them, a note says `no checks selected`.
- `TestLandQueue_ABadChecksFileWaitsStopsNoEntryAndNoticesOnce`: origin's file invalid; after three ticks the entry is still `queued`, `st.cfgErr` names the key, and exactly one notice was raised; fixing the file on origin lands it.
- `TestLandQueue_ABadQueueFileStopsTheQueueAndIsLeftAlone`: `land-queue.json` is `{"version":2}`; nothing is polled, the file's bytes are unchanged, `st.loadErr` says a newer loom wrote it, one notice.
- `TestLandQueue_SwitchedOffDoesNothingAndRunningChecksCarryOn`: switch off with a gated check running; no further action is taken, the job is still running; switching on again resumes and lands.
- `TestLandQueue_ACancelAskedOfTheActiveEntryCancelsItsChecks`: `q.Cancel` on a `checking` entry; it becomes `cancelled`, its job ends `Cancelled`, and the next entry lands.
- `TestLandQueue_ACommitThatCannotBeFoundFailsAndTheNextLands`: a 40-hex SHA no repository holds, branch absent from origin.
- `TestLandQueue_ACheckThatCannotBeSubmittedStopsTheEntryAndPushesNothing`: the check's command is `["no-such-program-xyz"]`; after three ticks `failed` with the submit's refusal in `StopDetail`.
- `TestLandQueue_ACheckJobCarriesItsClaimLocksAndTheDaemonsEnvironment`: for a check `{mem: 2, cpus: 3, locks: ["l1"]}`, the job's `sched.Record` has `Owner == 0`, `Claim.MemoryGB == 2`, `Claim.CPUs == 3`, `Locks == ["l1"]`, `Placement == ""`, `Cwd` the check's checkout under `.loom/land-checks/<name>`, `Key == fmt.Sprintf("landq:%d:%d:%s:%s:1", wsID, entryID, merge, name)`, `Description == "land ADEVT-1: <name>"`; its spec's `Env` holds `PATH` and no `LOOM_DAEMON_CHILD` (set that variable with `t.Setenv` first).
- `TestLandqSubmit_CutsTheDescriptionToTheQueuesLimit`: a 250-character branch and no key give a description of at most 200 characters that still ends `: <name>`.

Cadence and in-flight bits, as the watcher's tests of the same names:
- `TestMaybeLandQueue_PollsOnlyWorkspacesWithARepositoryAndTheQueueOn`
- `TestMaybeLandQueue_KeepsItsCadenceAndArmsNothingWithoutAJob`
- `TestLandqTick_OnePollAndOneActionAtATime` (a second tick while `st.polling` or `st.acting` spawns nothing; `bgJobs` has one entry and `out.Jobs` none)
- `TestTickInst_PollsTheLandQueue`
- `TestDeliverLandq_AResultForAWorkspaceSwitchedOffMidFlightRecordsNothing` (poll and action results both)
- `TestLandqTick_NoEntryMeansNoFetch`: an empty queue makes no `git fetch` (the recording executor saw none).

- [ ] **Step 3: Run; red**

Run: `loom job run -d "core landq tests (red)" -- env CGO_ENABLED=0 go test ./core/ -run 'LandQueue|Landq|LandQ'`
Expected: FAIL, undefined `landqState`, `maybeLandQueue`.

- [ ] **Step 4: Implement `core/landq.go`**

One tick for a workspace, on the loop:
1. `st := m.landqFor(ws)`; return if `st.polling || st.acting`. An unloaded queue is loaded again each tick; while `st.loadErr != ""` nothing else happens.
2. `Observe` with the jobs of the active entry's unfinished runs, read from `m.queue` (a `sched.Record` maps to `JobObs`: `Held`/`Queued` → `RunWaiting`, `Running` → `RunRunning`, `Done` → `RunPassed`, every other state → `RunFailed`, `Why` from `endedHow`). Save when it changed anything.
3. If `landq.WantsFetch(st.q, st.fetched, now)`: set `st.polling`, `spawnBackground` a poll job. The job resolves the base name as `watchPoll.syncBase` does, runs `git.FetchBranch`, reads `git.ShowFile(repo, sha, landq.ConfigFile)` (an `ErrNoSuchPath` is the fault `loom-land.json is missing on origin/<base>`) and `landq.ParseConfig`, and, given the active entry's merge, `git.IsAncestor(repo, merge, sha)`. Its delivery clears `st.polling`, drops the result unless `m.landqOf(ws) == st`, stores the facts and decides.
4. Otherwise decide at once, with `OriginBase` and `FetchErr` empty.
5. Deciding builds the `Snapshot`, keeps `Decide`'s actions in `st.actions`, raises the wait notice when its reason differs from `st.noticed`, and hands the first action that is not `ActWait` to Step 5's runner.

`maybeLandQueue` is `maybeWatch` with `GetLandQueueEnabled` and `gateLandQueue`. The executor seam is `m.landqExec()`, returning `m.ghExec` when set, as `watchExec` does.

Notices (`m.emit(Notice{Info: …})`), each starting `land queue (<workspace label>): `: an entry stopped, with its reason; an entry landed, with the merge's short SHA and, unless fast-forwarded, the checkout's result in words (`your checkout is 2 lands behind`); the queue waiting on a bad checks file or queue file, once per change of reason.

- [ ] **Step 5: Implement `core/landq_actions.go`**

`landqRun(ws, st, a)`: `st.q = landq.Begin(…)`, save, set `st.acting`, then by kind. Every off-loop part is a `spawnBackground` job that captured its paths, SHAs and executor on the loop and returns a `landqActionResult{ws, st, res landq.Result}`; an on-loop kind builds the result and calls the delivery directly.

| Kind | Off the loop | On the loop |
|---|---|---|
| `ActMerge` | `git.FetchBranch(repo, entry.Branch)` (its error is kept only if the commit is then missing), `git.CommitExists`, `git.MergeNoFF(repo, <configDir>/land-checkout, base, commit, landq.MergeMessages(entry))`. A missing commit after a fetch that worked is `Refused: "the commit can't be found"`; after a fetch that failed it is `Err`. | — |
| `ActSelect` | `ShowFile` and `ParseConfig` at `entry.Base`; `git.ChangedPaths(repo, base, merge)`; when they include `loom-land.json`, parse the merge's copy (`InvalidConfig` on a fault or a missing file); `Select`; `git.SyncDetachedWorktree(repo, <configDir>/land-checks/<name>, merge)` for each selected check | first: `Busy` when any unfinished job in `m.queue` has a `Cwd` under `<configDir>/land-checks/` |
| `ActRun` | attempt 2 only: `readLogTail(<jobDir of run 1>/output.log, 200)` and `landq.FailedTests`; a log that can't be read is an empty tail, not an error | in the delivery, before `Apply`: `m.submitJob` with `Placement: sched.PlaceLocal`, the claim, locks, key, description, `Cwd`, `Env`; a refusal is `Err` |
| `ActTimeout` | — | `m.cancelJob(job, "because its land check ran past its timeout")` |
| `ActPush` | `git.PushBase`: `ErrBaseMoved` → `Moved`; `*PushRefusedError` → `Refused`; any other error → `Err` | — |
| `ActFastForward` | `git.FastForwardBase(repo, base, "", entry.Tip())`, mapped to a `CheckoutResult` | — |
| `ActDeleteBranch` | `git.DeleteRemoteBranch(repo, branch, commit, base)` | — |
| `ActStop`, `ActCancel`, `ActRestart`, `ActLanded` | — | the result is the action |

The delivery (`deliverLandqAction`): clear `st.acting`; drop the result unless `m.landqOf(r.ws) == r.st`; `Apply`; cancel every job of a run the `Apply` marked cancelled (`m.cancelJob`, ignoring "has finished"); save; raise the notices the state change calls for; `m.landqKick()` only when `Apply` changed the queue.

- [ ] **Step 6: Run green**

Run: `loom job run -d "core landq tests" -- env CGO_ENABLED=0 go test ./core/ ./config/ -run 'LandQueue|Landq|Settings|GateIntervals'`
Expected: PASS.

- [ ] **Step 7: Write `docs/claude/land-queue.md` and index it**

The guide for changing `core/landq*.go` or `landq/`, in `docs/claude/issue-watcher.md`'s shape. Rules, each with its test from Step 2:
1. The poll and every git command run off the loop; a failed fetch or checks-file read gives no merge and no push that tick.
2. A result that lands after the workspace was switched off or unloaded records nothing.
3. One poll and one action in flight per workspace.
4. `Begin`'s state is saved before the action runs, and `Apply`'s before the next tick.
5. The model alone writes `land-queue.json`, and leaves one it could not load.
6. A check's checkout is synced only while no job runs in it.
7. Jobs are submitted and cancelled on the loop, through `submitJob` and `cancelJob` only; the land queue signals nothing itself.
8. The pushed commit is the one `Decide` named, which is the one the checks ran on.
9. `loom-land.json` is read only from origin's base at a fetched SHA, never from the branch or a working tree; the merge's copy is read only to refuse a land that leaves it invalid.

Traps: a job's environment is only what the submit carries; a finished job's record goes after 50 newer ones; `submitJob` may start the job before it returns; a merge made twice in one second on one base has the same SHA and so the same job key.

Add the row to `docs/claude/INDEX.md`, the pointer in `landq/CLAUDE.md`, and the two files to `core/README.md` where it lists the watcher's.

- [ ] **Step 8: Run the gate, then commit**

Run: `gofmt -l core/ config/`; `loom job run -d "core, config, docs" -- env CGO_ENABLED=0 go test -timeout 30m ./core/... ./config/ ./landq/ ./session/git/ ./tools/claudemd/ .`
Expected: PASS.

```bash
git add core/landq.go core/landq_actions.go core/landq_test.go core/landq_actions_test.go docs/claude/land-queue.md
git commit -m "[ADEVT-1164] feat(core,config): the land queue subsystem and its switch" -- core config docs/claude landq/CLAUDE.md
```

---

### Task 5: The Core requests and `loom land-queue`

**Files:**
- Modify: `core/iface.go`, `core/loop_core.go`, `core/events.go` (`Reply.LandQueue`), `core/events_json.go` (`replyJSON`, both directions), `core/workspace_view.go` (the view type)
- Create: `core/landq_requests.go`; test `core/landq_requests_test.go`
- Regenerate: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`
- Create: `internal/cli/land_queue.go`; test `internal/cli/land_queue_test.go`
- Modify: `main.go` (`rootCmd.AddCommand(cli.LandQueueCmd)` beside `cli.WatchCmd`), `internal/cli/README.md`

**Interfaces:**
- Consumes: Task 4's `landqFor`, `landqOf`, `landqSave`, `landqKick`, `landqState`; Task 1's `Queue.Add`, `Retry`, `Cancel`, `Find`, `ParseConfig`; `SetWatch` and `ReadWatch` as the model (`core/watch.go`), `internal/cli/watch.go` as the CLI's.
- Produces:

```go
// core/iface.go, after ReadWatch; plain requests (no rpc: comment).
// The land queue (spec 2026-12-15-land-queue): the workspace's switch,
// a read of the queue, and an entry added, retried or cancelled. Each
// answers with the Reply's LandQueue.
SetLandQueue(id WorkspaceID, on bool, req ReqID)
ReadLandQueue(id WorkspaceID, req ReqID)
AddLandQueue(id WorkspaceID, add landq.Add, req ReqID)
RetryLandQueue(id WorkspaceID, entry int64, req ReqID)
CancelLandQueue(id WorkspaceID, entry int64, req ReqID)

// core/workspace_view.go
type LandQueueView struct {
	On      bool           `json:"on"`
	Err     string         `json:"err,omitempty"`     // why the queue file did not load
	Waiting string         `json:"waiting,omitempty"` // why the queue waits: the fetch's or the checks file's fault
	Base    string         `json:"base,omitempty"`    // the base branch's name
	Active  int64          `json:"active,omitempty"`  // the active entry
	Entry   int64          `json:"entry,omitempty"`   // the entry an add, retry or cancel answered with
	Existed bool           `json:"existed,omitempty"` // AddLandQueue: the commit already had that entry
	Entries []landq.Entry  `json:"entries"`           // every entry, packets left out
	Actions []landq.Action `json:"actions,omitempty"` // the last tick's decisions
}
```

- [ ] **Step 1: Write the failing request tests** (`core/landq_requests_test.go`), with the rig of Task 4

- `TestSetLandQueue_WritesTheSwitchToTheWorkspaceConfig` and `TestSetLandQueue_RefusesWhatItCannotSwitch` (an unserved workspace, one with no repository), as the watcher's two.
- `TestReadLandQueue_AnswersTheQueueWithoutItsPackets`: an entry added with a 1 KiB packet reads back with `Packet == nil` and `PacketSize == 1024`; `On`, `Base`, `Active`.
- `TestReadLandQueue_AnOffWorkspaceStillAnswersItsEntries` (`On == false`, the entries of the file).
- `TestReadLandQueue_SaysWhyTheQueueWaits` (`Waiting` holds the checks file's fault; `Err` a bad queue file's).
- `TestAddLandQueue_AddsAndAsksForAnEarlyPoll`: the reply's `Entry` is the new ID, the file on disk holds it, and the entry lands with no further tick forced by the test beyond `wqPump`.
- `TestAddLandQueue_RefusesWhileOffABranchThatIsTheBaseOrAnInvalidBranchName`: three refusals (`errors.Is(reply.Err, ErrRefused)`), each naming its reason, and nothing added.
- `TestAddLandQueue_TheSameCommitGetsItsEntryBack` (`Existed`).
- `TestRetryLandQueue_PutsAStoppedEntryNext` and `TestCancelLandQueue_CancelsAQueuedEntryAtOnceAndTheActiveOneByTheRuleTable`.
- `TestLandQueueRequests_RefuseWhileTheQueueFileIsUnreadable`: add, retry and cancel are refused with the load error, and the file is untouched.
- A `LandQueue` case in `TestWire_EveryFieldSurvives`.

- [ ] **Step 2: Implement the requests**

- `SetLandQueue` is `SetWatch` with the field and, when switching on, `m.landqKick()`.
- `ReadLandQueue` answers at once from `landqFor(ws)`.
- `AddLandQueue` resolves the base branch's name off the loop when `st.base` is empty (a `m.spawn` job using `git.ResolveBaseCommit`, as `watchPoll.syncBase` names it, and `git check-ref-format` for the branch), then on delivery refuses or adds, saves, kicks and replies. Add its result type's case to `Deliver`.
- `RetryLandQueue` and `CancelLandQueue` mutate, save, kick and reply.
- Forward all five from `*Loop` with `l.do`.

- [ ] **Step 3: Regenerate the wire and its reference**

Run: `loom job run -d "generate rpc" -- sh -c 'go generate ./core/rpc && CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update'`
Then: `loom job run -d "core + rpc" -- env CGO_ENABLED=0 go test -timeout 30m ./core/...`
Expected: PASS, including `TestGenerated_IsFresh`, `TestMethods_CoverCore`, `TestLoopForwardsEachMethodToItsNamesake`, `TestCoreIsValueTyped`, `TestProtocolReference`. `rpc.Protocol` is not bumped: methods were only added.

- [ ] **Step 4: Write the failing CLI tests** (`internal/cli/land_queue_test.go`), with `watch_test.go`'s fixtures (`isolateWorkspaces`, `registered`, `serveDaemon`)

- `TestLandQueueOnOff_SwitchTheNamedWorkspace` (stdout `land-queue on: <label>`), and that `-w` and the working directory both pick the workspace.
- `TestLandQueueAdd_AddsAnEntryAndPrintsItsID`: `add <40-hex> --branch feat --key ADEVT-1 --pr pr/7 --packet <file>` prints `queued entry 1`; an existing commit prints `entry 1 already holds that commit`.
- `TestLandQueueAdd_RefusesAShortShaAMissingBranchAndAPacketFileItCannotRead`.
- `TestLandQueueList_PrintsOneLineAnEntry` (id, state, key or branch, the commit's first 12 characters) and `--json` is the view.
- `TestLandQueueShow_PrintsTheEntryItsChecksAndItsNotes`; an unknown ID is an error.
- `TestLandQueueRetryAndCancel_NameTheEntry`.
- `TestLandQueueStatus_SaysTheSwitchTheActiveEntryAndWhyItWaits`.
- `TestLandQueueCheck_ValidatesAFileWithoutADaemon`: no daemon is served; a valid file prints `<path>: ok, 5 checks` and exits 0; an invalid one prints the parser's error and returns `*ExitError{Code: 1}`; with no argument it reads `loom-land.json` at the root of the repository holding the working directory.

- [ ] **Step 5: Implement `internal/cli/land_queue.go`**

`var LandQueueCmd = newLandQueueCmd()`, a group `land-queue` with a persistent `-w/--workspace` flag and the nine subcommands of the spec's table; `list`, `show` and `status` take `--json`. Daemon commands use `withDaemon`, `resolveWorkspace` and `d.request`/`d.awaitReply` as `watch.go` does; `check` uses neither and reads the file with `os.ReadFile`. `--packet` reads its file as `newFlags.readPrompt` reads `--prompt-file`, without trimming.

- [ ] **Step 6: Run the gate, then commit**

Run: `gofmt -l core/ internal/cli/ main.go`; `loom job run -d "core, cli, root" -- env CGO_ENABLED=0 go test -timeout 30m ./core/... ./internal/cli/ .`
Expected: PASS.

```bash
git add core/landq_requests.go core/landq_requests_test.go internal/cli/land_queue.go internal/cli/land_queue_test.go
git commit -m "[ADEVT-1164] feat(core,rpc,cli): the land queue's requests and loom land-queue" -- core internal/cli main.go docs/specs/protocol.md
```

---

### Task 6: loom's own checks file, and the docs

**Files:**
- Create: `loom-land.json`, `script/land-race.sh`, `script/land-lint.sh`, `script/land-web.sh`
- Create: `docs/specs/land-queue.md`
- Modify: `USAGE.md`, `docs/ARCHITECTURE.md`
- Test: `landq/repo_config_test.go` (as `watch/repo_config_test.go`)

**Interfaces:**
- Consumes: `landq.ParseConfig`, `loom land-queue check`.
- Produces: the file ADEVT-1312 copies the schema from.

- [ ] **Step 1: Write the failing test that loom's own file is valid** (`landq/repo_config_test.go`)

`TestRepoConfig_LoomsOwnChecksFileParses`: find the repository root as `watch/repo_config_test.go` does (skip when there is none, as in the Nix sandbox), parse `loom-land.json`, and assert the check names are exactly `race`, `lint`, `docs`, `web`, `flow`; that `race`, `lint` and `docs` have no `when`; that `web` selects on `internal/web/ui/x.ts`, `internal/web/dist/a.js` and `tools/webshot/main.go` and not on `core/x.go`; that `flow` selects on `flow/lib/test.sh` only among those; and that every `command` naming a `script/…` or `flow/…` file names one that exists.

- [ ] **Step 2: Write the three scripts**

Each starts `#!/usr/bin/env bash`, `set -euo pipefail`, and a comment naming the workflow it mirrors. Each runs from the check's checkout root (the job's cwd).
- `script/land-race.sh`: `export CGO_ENABLED=1`; when `gcc` is not on `PATH` and `clang` is, `export CC=clang`; then `exec go test -race -count=1 -timeout 30m ./...`. Mirrors `.github/workflows/race.yml`.
- `script/land-lint.sh`: the gofmt listing over `git ls-files '*.go' | grep -v '^vendor/'` (a non-empty listing prints it and exits 1), then `CGO_ENABLED=0 go vet ./...`. Mirrors `.github/workflows/lint.yml`'s formatting check; its header says golangci-lint is left to CI and why (ruling 8).
- `script/land-web.sh`: `pnpm -C internal/web/ui install --frozen-lockfile`, `run check`, `run dist:check`, then for each of `iphone15 desktop desktop-narrow`, `CGO_ENABLED=0 go run ./tools/webshot -app next -device "$device" -out "$(mktemp -d)"`. Mirrors `.github/workflows/web.yml`.

- [ ] **Step 3: Write `loom-land.json`**

The spec's file, with `race`'s command `["bash", "script/land-race.sh"]` and `docs` as `["env", "CGO_ENABLED=0", "go", "test", "./tools/claudemd/"]`. Keep the spec's `mem` values for now; Step 4 replaces them.

- [ ] **Step 4: Run each check once through the work queue and set `mem` from what it used**

For each check: `loom job run -d "land check: <name>" --mem <the spec's value> -- <its command>`, from this worktree. Every one must pass on this branch. Read each job's peak memory with `loom job list --json` and set `mem` to the peak in GB rounded up, plus 1. Record the five peaks in the commit message.

- [ ] **Step 5: Validate the file with loom's own parser**

Run: `loom job run -d "landq repo config" -- env CGO_ENABLED=0 go test ./landq/ -run TestRepoConfig`
Expected: PASS.

- [ ] **Step 6: Write the docs**

- `docs/specs/land-queue.md`, the reference, with `docs/specs/watch.md`'s shape: Switching it on; `loom-land.json` (every key, its bounds, the globs, an example); What a land does (the seven steps, in the reader's terms); The states of an entry; Stops, retry and cancel; The owner's checkout; What is under `.loom/`; When something fails; What it calls.
- `USAGE.md`: a `### Land Reviewed Commits (the Land Queue)` section after the issue watcher's; a `### Land-queue Subcommands` table after `### Watch Subcommands`; a `land_queue` row beside `watch` in the options table (`Set it with loom land-queue on/off, not by hand`).
- `docs/ARCHITECTURE.md`: a row for `landq/` in the package table; a paragraph "The land queue." after the issue watcher's, naming `core/landq.go`, `core/landq_actions.go`, `gateLandQueue` and the four pure functions; rows for `loom-land.json`, `land-queue.json`, `land-checkout/` and `land-checks/` in the persistent-state table.
- `landq/README.md`: add loom's own file and the reference's link.

- [ ] **Step 7: Run the full gates**

Each through the work queue, as `.claude/flow.toml`'s `final` list has them:
- `loom job run -d "tests + cross builds" -- bash -c 'CGO_ENABLED=0 go test -timeout 30m ./... && for os in linux darwin; do for arch in amd64 arm64; do CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -o /dev/null . || exit 1; done; done'`
- `loom job run -d "race" -- bash script/land-race.sh`
- `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...`, and `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` prints nothing
- `loom job run -d "windows build" -- env GOOS=windows CGO_ENABLED=0 go build ./...`
- `loom job run -d "e2e" -- go test -tags e2e ./e2e/...` (the daemon gained a subsystem)

Expected: every one passes. golangci-lint was not run locally; say so in the summary.

- [ ] **Step 8: Commit**

```bash
git add loom-land.json script/land-race.sh script/land-lint.sh script/land-web.sh docs/specs/land-queue.md landq/repo_config_test.go
git commit -m "[ADEVT-1164] feat(landq),docs: loom's own checks file, and the land queue in the docs" -- loom-land.json script/land-race.sh script/land-lint.sh script/land-web.sh docs/specs/land-queue.md landq USAGE.md docs/ARCHITECTURE.md
```

---

## After the last task

- The whole-branch review, then `superpowers:finishing-a-development-branch`: open the pull request with `open_pull_request`, comment the summary on ADEVT-1164, and move it to Review.
- For ADEVT-1312: the schema is `docs/specs/land-queue.md`; `mem` is required on every check; the switch is `loom land-queue on`.
- For ADEVT-1165: the five `Core` requests and `LandQueueView` are what its routes wrap; `Entry.Owner` is stored and not yet enforced.
- For ADEVT-1166: a stopped entry keeps its `Merge` or its conflicted paths, its `Packet`, each check's `FirstTail` and `FailedTests`.
- Not switched on by this work: the owner runs `loom land-queue on` after the daemon is rebuilt, once `loom-land.json` is on origin's main.
