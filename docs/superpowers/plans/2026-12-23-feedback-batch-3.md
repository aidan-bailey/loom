# Feedback batch 3 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A follower of a job survives a daemon restart, a chain's message accounts for every job in it, and a job that has left the list can still be read or is said to be gone.

**Architecture:** The daemon decides which finished jobs stay listed with one pure function, and writes each one that leaves to `<job dir>/record.json` off its loop before the list drops it. The CLI looks a job up in the daemon's list and then in that file. The follower keeps one `jobFollower` for its whole life and replaces only its client after a loss, through `Dial`, never `Join`.

**Tech Stack:** Go per `go.mod` (testify, cobra 1.x, pflag 1.0.6). No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-23-feedback-batch-3-design.md`

## Global Constraints

- **Commit messages** start with the sub-item's ID in brackets, then a conventional subject: `[ADEVT-1921] fix(core): …`. End each with a `Co-Authored-By:` line naming the model that wrote it, `<noreply@anthropic.com>`.
- **Commit by path** (`git add <paths>`, `git commit -- <paths>`), never `-a`, `git add -A` or `.`. Never amend, rebase, reset or stash. Stay on the branch.
- **Never run loom** (`./loom`, `go run .`, `loom serve`), and never touch the shared tmux server. Scratch files stay outside the worktree.
- **Everything that compiles or runs tests goes through the queue:** `loom job run -d "<what>" -- <cmd>` (exit 125 is loom's own, not the command's). Go tests run as `env CGO_ENABLED=0 go test …`.
- **Every new test must fail without its change**, and every guard is pinned on both sides: the case it spares and the ordinary case it must still act on.
- **Never edit generated files by hand:** `core/rpc/methods_gen.go`, `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`).
- **No `rpc.Protocol` bump.** `QueueView` gains one field. `state.json` isn't touched, and `jobs.json` gets no field an older build would lose.
- **Exit codes stay as they are:** `run` and `wait` 125 for "couldn't follow", `logs` 1, `loom flow wait` 70.
- **The model's loop does no disk work for this:** records are written, and folders stripped and trimmed, in background jobs (`spawnBackground`).
- **Nothing in the follow submits.** The job is submitted once, before the follow begins.
- **CLAUDE.md files:** `internal/cli` has 2 bytes left, `core` 61, `sched` 71. An amended rule there is made room for by cutting words. New rules go in `docs/claude/the-work-queue.md`, under the number the task gives.
- **Exact texts** the spec or a task fixes are matched to the character.
- **Platform:** after touching files, sockets or process control, `GOOS=windows CGO_ENABLED=0 go build ./...`.

## Review Focus

1. **A job's folder that someone deleted by hand:** the job still leaves the list, instead of staying for ever and being tried again at every job's end. (Task 2)
2. **One log larger than 500 MB:** that result alone goes, and the other 499 stay. (Task 2)
3. **A follower on a daemon that restarts twice within a minute, or while the job is still held:** one job, each line once, its own exit code. (Task 3)
4. **An open log whose job is requeued between the view and the open:** no line lost from the attempt the follower was reading, and none printed twice. (Task 3)
5. **A command newer than the daemon (inside loom an older one is used as it is):** `wait`, `logs` and the gates say nothing false about a job the old daemon dropped. (Task 4)

## Order

Tasks 1, 2 and 3 are independent and can be built side by side, each in a checkout of its own. They land as 1, 2, 3. Tasks 4 and 5 need all three and can again be built side by side. Expected conflicts: `retainFinished` (Tasks 1 and 2), and `docs/claude/the-work-queue.md` (all), where both sides are kept.

---

### Task 1: A chain's jobs are kept, and its message names them (ADEVT-1921)

**Files:**
- Create: `core/queue_retain.go` (`droppable`), `core/job_chain.go` (`JobViewOf`, `ChainLines`)
- Modify: `core/queue.go` (`retainFinished`), `core/queue_notice.go` (`sendNotice`, `buildNoticeJob`, `composeNotice`), `core/queue_view.go` (`queueJobView`), `internal/cli/job.go` (`resultRoute`)
- Docs: `docs/claude/the-work-queue.md` (rules 4 and 11 where they now differ, new rule 21), `USAGE.md` ("After another job", and the `keep_finished` row), `core/README.md` (the two files)
- Test: `core/queue_retain_test.go`, `core/job_chain_test.go` (new), `core/queue_chain_test.go`, `core/queue_notice_test.go`, `core/queue_watch_test.go`, `internal/cli/job_test.go`

**Interfaces:**
- Produces:

```go
// droppable is the IDs of the finished jobs retention lets go, oldest end first; nil for keep <= 0.
func droppable(jobs []sched.Record, keep int) []sched.JobID
const chainKept = 20 // links a kept or unfinished job holds the finished jobs before it

// JobViewOf is the part of a job's view that its record alone gives; dir is the jobs directory.
func JobViewOf(dir string, r sched.Record) JobView

// ChainLines is one line for each job whose result was folded into v's, nearest first.
// job finds a job by ID.
func ChainLines(v JobView, job func(sched.JobID) (JobView, bool)) []string
const chainListed = 20
```

`queueJobView` starts from `JobViewOf`. `composeNotice` and `buildNoticeJob` gain `chain []string` after `head`.

- [ ] **Step 1: Write the failing tests for `droppable`** in `core/queue_retain_test.go`, a table over records built with `wqEnded`, `wqHeld` and `wqRunning`, each with `keep` 1:
  - rule 1: three finished, no chain: the two oldest go, oldest first. The same with equal `Ended`: store order.
  - rule 2: an old job with `Notify`, an owner and `NoticeNone` stays. With `NoticeSent`, `NoticeCarried` or `NoticeUndelivered`, no owner, or `Notify` false, it goes.
  - rule 3: an old finished job stays while a held, a queued or a running job names it in `After`; while the newest finished job does; and two links up (3 after 2 after 1, 3 kept by rule 1 keeps both). It goes when the only job after it goes.
  - rule 3 is no root: a job kept only by rule 3 doesn't start a walk of its own. A chain of 23 finished jobs keeps the newest and the 20 before it, and drops the first two.
  - jobs kept by rules 2 and 3 don't count against `keep`; an unfinished job is never named.
  - a cycle in `After` (a hand-edited file) ends.
- [ ] **Step 2: Run them.** `env CGO_ENABLED=0 go test ./core -run TestDroppable`. Expected: FAIL, undefined.
- [ ] **Step 3: Implement `droppable`** and have `retainFinished` drop exactly what it names. Its pause guard, `doomed`, `moved` and the save order stay.
- [ ] **Step 4: Add to `core/queue_watch_test.go`** `TestJobQueue_AFirstJobOutlivesFiftyOthersWhileItsFollowersWait`: job 1 done, jobs 2 and 3 held or queued after it with admission paused by a cap, 50 later jobs ended, default `keep_finished`. After `afterSettle` and a pump, job 1 is still listed; once 2 and 3 have ended and 50 more have, it is not. (It asserts on the list alone: Task 2 changes what becomes of the folder.)
- [ ] **Step 5: Write the failing tests for `ChainLines`** in `core/job_chain_test.go`. Exact lines, with `dir` `/jobs`:

```
Job 15 "run tests" was done in 9m12s. Log: /jobs/15/output.log
Job 14 "build tests" was done in 3m10s. Log: /jobs/14/output.log
Job 14, which came before it, is no longer listed.
The jobs before job 5 aren't listed.
```

  - 16 after 15 after 14, each released: the first two lines. 14 missing: the first and the third, and nothing after the gap.
  - A job is listed only when the one after it was held and then released (`Ready.After(Submitted)`). One submitted after its prerequisite had ended lists nothing, and ends the walk of a longer chain there without a line.
  - A job cancelled while it was held lists nothing. A requeued one (`Attempt` 1) lists what it did before.
  - 25 released links under job 25: 20 lines (24 down to 5), then the last line above. Exactly 20: no such line.
- [ ] **Step 6: Implement** `JobViewOf` and `ChainLines`, then `sendNotice`: the lines are those of the record whose log is shown (`logOf`), read on the loop, and passed to `buildNoticeJob`. `composeNotice` writes them after the head and the port line, just above `Log:`, and also when there is no log.
- [ ] **Step 7: Messages end to end** in `core/queue_chain_test.go`, through `wqChainOwner` and `ModInbox`:
  - Extend `TestJobQueue_AChainThatSucceedsSendsOneMessage`: the whole text, whose first line is unchanged and whose next line is job 1's.
  - `TestJobQueue_AChainsMessageNamesItsJobsWhateverTheEnd`: a released job 2 that is done, failed (exit 1), killed by a signal, cancelled while running, cancelled while queued, lost, and could not start. Each message has job 1's line once, just above `Log:`, or last when there is no log.
  - `TestJobQueue_AChainsLinesFollowThePortHint`: a failed job 2 whose log says `address already in use`: head, port line, job 1's line, `Log:`.
  - `TestJobQueue_AQuietRootsBranchMessageNamesTheRootsChain`: 1 done, 2 (no message wanted) released and failed, 3 held after 2: job 3's message shows job 1's line beside job 2's log.
- [ ] **Step 8: `resultRoute`** names the job: `job 16's result comes to this session` and `job 16's result comes back to this subagent (ab91bd4)`. The other texts stay. Change `TestResultRoute`.
- [ ] **Step 9: Docs.** Rule 21 of the work-queue guide: the three keeping rules, why the walk starts only at unfinished jobs and rules 1 and 2, and where the chain's lines stand and why there; *Silent* and *Enforced by* as the other rules have them. `USAGE.md`: "One message reports a chain" says what the message lists, and that a chain's jobs stay until it is reported.
- [ ] **Step 10: Run** `env CGO_ENABLED=0 go test ./core ./internal/cli` and `go vet ./core ./internal/cli`. Expected: PASS.
- [ ] **Step 11: Commit** as `[ADEVT-1921] fix(core): …`, one commit per change that stands alone (retention; the message; the CLI line).

---

### Task 2: Results outlive the list (ADEVT-1922, the daemon's half)

**Files:**
- Create: `sched/kept.go`, `core/queue_kept.go` (the index, the write, its delivery, strip and trim, `missing`)
- Modify: `core/queue.go` (`queueState`, `loadQueue`, `saveQueue`, `retainFinished`, `removeJobDirsJob` goes), `core/model.go` (the result's delivery), `core/queue_chain.go` (`prerequisiteOf`), `core/queue_ops.go` (`cancelJob`, `moveJobToFront`, `notifyJob`), `core/queue_control.go`, `core/queue_view.go` (`QueueView.NextID`), `sched/files.go` (the shared path guard), `internal/web/jobs.go` (the comment on `keep_finished`)
- Docs: `sched/CLAUDE.md` (the only-removal rule), `sched/README.md` (:14, :89, the table under "On disk"), `core/README.md`, `docs/ARCHITECTURE.md` (its two lines on the jobs directory), `docs/claude/the-work-queue.md` (rule 4, new rule 22), `USAGE.md` ("Files", and a new bullet "**Results.**" after "Following"); `docs/specs/protocol.md` regenerated
- Test: `sched/kept_test.go`, `sched/files_test.go`, `core/queue_kept_test.go`, `core/queue_watch_test.go`, `core/queue_chain_test.go`

**Interfaces:**
- Produces, in `sched`:

```go
const ResultFile = "record.json"
const (
	KeepResults      = 500
	KeepResultsBytes = 500 << 20
)

// Kept is a job's result kept on disk after the job left the list.
type Kept struct {
	Record  Record
	Bytes   int64 // of its log and record.json
	Unclean bool  // the folder holds more than those two: a strip was cut short
}

func WriteResult(dir string, r Record) (Kept, error)                 // refuses a job that hasn't ended
func ReadResult(dir string, id JobID) (Record, error)                // absent: wraps fs.ErrNotExist
func LoadResults(dir string, listed func(JobID) bool) ([]Kept, error) // every folder with a record.json and no listed job
func StripJobDir(dir string, id JobID) error                         // leaves output.log and record.json

func NoJobText(id JobID) string   // there is no job 99999
func GoneJobText(id JobID) string // job 14 is no longer kept: its record and log are gone, and this says nothing of how it ended
```

- Produces, in `core`: `QueueView.NextID sched.JobID` (0 when `jobs.json` didn't load), and `(q *queueState) missing(id sched.JobID) error`.
- `record.json` is `{"version": 1, "record": {…}}`, written with `saveJSON`. A newer version, another ID than the folder's or an unfinished state is an error for `ReadResult`, and `LoadResults` leaves such a folder alone, uncounted.

- [ ] **Step 1: Write the failing tests** in `sched/kept_test.go`: a round trip (every field of a filled record, mode 0600); each refusal of `ReadResult`; a missing folder makes `WriteResult` fail wrapping `fs.ErrNotExist`; `LoadResults` skips a listed job, a folder with no `record.json`, a name that is no job ID and a broken file, and marks `Unclean`; `StripJobDir` removes `spec.json`, `run.lock`, `started.json`, `exit.json`, `attempt-1/` and `source/`, keeps the two files, refuses a folder with no `record.json`, a folder that is a link and every `dir` and ID `RemoveJobDir` refuses, and removes a link inside the folder without following it.
- [ ] **Step 2: Implement `sched/kept.go`.** `StripJobDir` shares `RemoveJobDir`'s path guard. Rename `TestSched_RemoveAllIsOnlyInRemoveJobDir` to `TestSched_RemoveAllIsOnlyInTheTwoRemovals`, expecting `files.go:RemoveJobDir` and `kept.go:StripJobDir`, and amend the rule in `sched/CLAUDE.md` within its budget.
- [ ] **Step 3: Write the failing tests for the hand-over** in `core/queue_kept_test.go`:
  - `TestJobQueue_AJobLeavesTheListOnceItsResultIsWritten`: with `keep_finished` 1, after `afterSettle` and before the pump the old job is still listed; after it, it has left the list and `jobs.json`, its folder holds exactly the two files, and `ReadResult` gives its record.
  - A result that can't be written (a directory in `record.json`'s place): the job stays listed, one warning, and the next `afterSettle` tries again and succeeds once the directory is gone.
  - A folder deleted by hand: the job leaves the list, and `missing` says it is gone.
  - A job that gained a follower (`--after`) while its result was being written stays listed.
  - Two `afterSettle` calls before the pump write each result once.
  - Change the three `TestJobQueue_Retention…` tests on purpose: a dropped job's folder is now stripped, not gone. The one with an unwritable `jobs.json` proves that nothing is stripped until the shorter list is saved.
- [ ] **Step 4: Implement.** `retainFinished` marks what it lets go as being written and spawns one background job for them all. Its delivery drops those written, or whose folder is missing, that may still go, adds them to the index, and saves. A successful `saveQueue` spawns one job that strips what left and removes what the trim lets go (`RemoveJobDir`). The index (`map[sched.JobID]sched.Kept`) lives in memory; the loop never reads a result.
- [ ] **Step 5: The trim,** a pure function over the index, tested by table: at most 500 results; at most 500 MB; oldest `Ended` out first, by ID when equal; a result that alone is over 500 MB goes first and takes no other with it. (This last is the plan's own call: oldest first, taken literally, would empty the folder for one log.)
- [ ] **Step 6: Boot.** `loadQueue` reads the index with `LoadResults` once `jobs.json` has loaded, and spawns the strip of the unclean ones and the trim. Tests, each on a directory left by hand in the state of a stop between two steps: result written, job still listed (nothing stripped, retention goes on as usual); list saved, strip not done (stripped at boot); strip half done; trim not done. Also: `jobs.json` missing with a running job's folder and one finished folder without `record.json` (neither touched), and `jobs.json` unreadable (no folder touched, no index).
- [ ] **Step 7: What the daemon says.** `missing(id)`: an ID below 1 or not below `NextID` gives `NoJobText`; a kept one `job 14 has finished`; any other `GoneJobText`. `cancelJob`, `moveJobToFront`, `notifyJob` and `controlJob` answer with it. `prerequisiteOf` answers for a kept job: today's owner refusal; `job 14 was done, and has left the list since: submit without --after`; or today's `job 14 failed (exit 101), so a job after it would never run`. For a gone one: `job 14 is no longer kept, so loom can't tell whether it succeeded: submit without --after if you know it did`. One table test holds each cell.
- [ ] **Step 8: `QueueView.NextID`,** and regenerate the protocol reference. Test: it is the store's counter, and 0 after a failed load.
- [ ] **Step 9: Docs.** Rule 22: the write, the drop and the strip in that order and why; that only a folder with a `record.json` and no listed job is ever touched; the limits; *Silent*, *Enforced by*. `USAGE.md`'s "Results." bullet says what is kept, for how long, that `loom job wait 14` and `loom job logs 14` read it, that logs stay on disk longer than the list, and the three things a command can say of a job that isn't listed.
- [ ] **Step 10: Run** `env CGO_ENABLED=0 go test ./sched/... ./core/... ./internal/cli ./internal/web`, `go vet` on them, `go run ./tools/claudemd -v` and the Windows build. Expected: PASS.
- [ ] **Step 11: Commit** as `[ADEVT-1922] feat(sched): …` and `[ADEVT-1922] feat(core): …`.

---

### Task 3: A follower carries on across a restart (ADEVT-1920)

**Files:**
- Create: `internal/cli/job_rejoin.go` (the outage, the dial), `internal/cli/job_output.go` (the open log), `e2e/job_rejoin_test.go`
- Modify: `internal/cli/job_follow.go` (`jobFollower`, `run`, `follow`, `logs`, `newJobRunCmd`, `newJobWaitCmd`, the lost-daemon texts), `internal/cli/rejoin.go` (the clock and pauses shared), `internal/cli/join.go` (`withDaemon`, `Dial`'s comment)
- Docs: `internal/cli/CLAUDE.md` (the rules "Follow a job in one loop" and "Exit with the job's own code", by cutting words), `internal/cli/README.md` (:75-79), `docs/claude/the-work-queue.md` (new rule 23, the exit-code trap), `USAGE.md` ("Following", "Daemon restarts"), `e2e/CLAUDE.md` (the file list)
- Test: `internal/cli/job_rejoin_test.go`, `internal/cli/job_output_test.go` (new), `internal/cli/job_test.go`, `internal/cli/flow_rejoin_test.go` (the helper)

**Interfaces:**
- Produces:

```go
// outage is the clock of one loss of the daemon and its growing pauses (rejoinFirst, doubled up to rejoinMax).
type outage struct{ … }

// reach gets d a new client after a loss, only by Dial, and closes the old one. It ends with
// *outOfReachError at the bound (rejoinFor), *rpc.MismatchError, or the context's error.
func (d *client) reach(o *outage) error

var sameOutage = 30 * time.Second // a connection lost again within this is the same outage

// jobOutput is a job's log, held open with its place in it.
type jobOutput struct{ … }
func (o *jobOutput) copy(path string) error          // what the open file gained; opens path when none is open
func (o *jobOutput) nextAttempt() error              // the rest of the open file; the next copy opens the path again
```

- `follow` takes the submission of a `run` (nil for `wait`), so that waiting for the job's first view and `refuseIgnoredLocks` happen inside the one loop, on whichever client is current.
- `restartableDaemon` also replaces `Dial`, and counts joins and dials apart.

- [ ] **Step 1: Write the failing tests for `jobOutput`:** what a file gained, once each; an offset to start from (`logs --tail`); no file yet; `nextAttempt` after a rename prints the renamed file's rest, then the new file from its start; when the path already holds the file that is open (`os.SameFile`: the job was requeued between the view and the first open), it goes on from its place and prints nothing twice; a new attempt with no log yet.
- [ ] **Step 2: Implement `jobOutput`,** and use it in the follower and in `logs`. The follower prints the rest of the open file before it says `job 14 requeued: …`.
- [ ] **Step 3: Move the clock and pauses out of `rejoin`** into `outage`, with `rejoin`'s behaviour as it is: its tests pass unchanged.
- [ ] **Step 4: Write the failing tests for the follow** in `internal/cli/job_rejoin_test.go`, with `restartableDaemon`:
  - A running job that prints numbered lines across a stop and start, by `run`, by `wait` and by `logs -f`: every line once, its own exit code (7), one start (a marker file with one line). stderr holds exactly one of each:

```
loom: lost the loom daemon (<cause>); trying for up to 10m0s to follow job 1 again
loom: reached the loom daemon again after 4s; following job 1
```

  - A queued and a held job across the same.
  - A loss before the submission's answer: still `the job may be queued`, 125, and no second job. A loss after the answer and before the first view (`queueBlind` with `cutAtReply`): followed to its own code.
  - `--lock` on a daemon that ignores locks, whose first view comes only after a rejoin: the job is cancelled and said so.
  - A requeue during the outage, and one without: the old attempt's last lines once, the new attempt's once.
  - The bound (`rejoinFor` cut): `run` and `wait` exit 125 and `logs -f` 1, with `the loom daemon has been out of reach for`, the cause and `job 1 may still be running (loom job wait 1 follows it again)`.
  - A daemon that takes every connection and drops it: the two lines are printed once, and the bound still ends it. With `sameOutage` at 0 each loss is a new outage.
  - Another protocol on the dial (`*rpc.MismatchError`): at once, 125, saying that the two can't talk and that `loom job wait 1`, run again, follows the job.
  - An interrupt during a pause and during a dial that hangs: at once, the signal's code, and `job 1 may still be running; no message was asked for: the loom daemon is away (loom job wait 1 follows it again)`. The hung dial's client is closed when it comes.
  - No test joins twice: after the first connection only `Dial` is called.
- [ ] **Step 5: Implement.** One loop around `jobFollower.run`; a `*lostDaemonError` goes to `reach`, which replaces `d.Client` in place; `withDaemon` closes and drains whichever client `c` holds at the end. The look's order is: events, view, the interrupt (unless the view shows the job ended), the requeue, the copy, the report. While away nothing is copied. With `Dial` nil the loss is final.
- [ ] **Step 6: `loom job wait` that can't connect at first** exits 125, saying why and `loom job wait 14 tries again`. A malformed ID still exits 1. Test both.
- [ ] **Step 7: Change on purpose** `TestJobRun_LosingTheDaemonBeforeTheJobsViewSaysTheJobContinues` and `TestJobWait_LosingTheDaemonSaysTheJobContinues` to the text at the bound. In `TestJobRun_AnInterruptAsksForAMessageWhenTheJobHasAnOwner` signal only once the job runs.
- [ ] **Step 8: The e2e test** `TestE2E_Job_AFollowerCarriesOnUnderANewerDaemon`, on the model of `TestE2E_Flow_AWaitCarriesOnUnderANewerDaemon`: an older build's `job run` of a job that writes numbered lines, outlasts the upgrade and exits 7, with a `job wait` on it beside; a newer build's `job list` replaces the daemon; both followers keep their PID and their executable, print every line once and exit 7; the marker file has one line. Then `loom serve stop` under a follower with nobody to start a daemon: no daemon runs while it waits, and an interrupt ends it with 143 or 130.
- [ ] **Step 9: Docs.** Rule 23: only `Dial` after a loss and why (an old build brought back in the middle of an update), submit once, one outage's clock, the open file across a requeue; *Silent*, *Enforced by*.
- [ ] **Step 10: Run** `env CGO_ENABLED=0 go test ./internal/cli`, the same under `CC=clang CGO_ENABLED=1 go test -race -run 'Job|Rejoin'`, `go test -tags e2e ./e2e -run TestE2E_Job_`, `go run ./tools/claudemd -v` and the Windows build. Expected: PASS.
- [ ] **Step 11: Commit** as `[ADEVT-1920] fix(cli): …`, the open log and the rejoin apart.

---

### Task 4: One lookup reads kept results, and `run --after` tells the chain (ADEVT-1922, ADEVT-1921)

**Files:**
- Create: `internal/cli/job_lookup.go`, `internal/cli/job_lookup_test.go`
- Modify: `internal/cli/job_follow.go` (`run`'s missing job, `logs`, `noJobError`, `report`), `internal/cli/flow_wait.go` (`waitStep`, `jobWithin`), `internal/cli/flow_gates.go` (`advance`, `cascadedFrom`, `pendingStatus`), `internal/cli/flow_agent.go` (`waitAgent`, `settleAgent`), `internal/cli/flow_run_fx.go` (:152, :161), `internal/cli/flow_discuss.go` (:235)
- Docs: `docs/claude/the-work-queue.md` (rules 21 and 22), `internal/cli/README.md`, `USAGE.md`'s flow section where it quotes `no longer knows`
- Test: also `internal/cli/flow_wait_test.go`, `internal/cli/flow_gates_test.go`, `internal/cli/flow_agent_test.go`, `internal/cli/job_test.go`

**Interfaces:**
- Consumes: `sched.ReadResult`, `NoJobText`, `GoneJobText`, `core.JobViewOf`, `core.ChainLines`, `QueueView.NextID`, `QueueView.Dir`; Task 3's one loop and `jobOutput`.
- Produces:

```go
// findJob is job id from the daemon's list, else from the result kept in its folder.
// Its error is a *noJobError, whose text says which kind of missing the job is.
func (d *client) findJob(id sched.JobID) (core.JobView, error)
```

`jobWithin` returns that error's text with `known` false; `settleAgent` takes it as the reason.

- [ ] **Step 1: Write the failing tests for `findJob`:** listed; kept (its state, exit, times and `LogPath`); never issued; gone; an older daemon's view (`NextID` 0): issued when the list holds a higher ID, else `NoJobText`; a list that didn't load (`NextID` 0, `Paused` set, no jobs): the reason itself, `loom can't tell what became of job 14: jobs.json could not be loaded: …`; a `record.json` that can't be read: gone's text is not used, the fault is said.
- [ ] **Step 2: Implement `findJob`,** and use it wherever the files above took a job missing from the list as unknown. `awaitJob`, `chainCut`, `liveEngine` and the engines' own texts stay as they are. `runFX.follow` looks in the folder before it waits for a view.
- [ ] **Step 3: Each command on a kept result,** through a daemon with `keep_finished` 1 and a job that left the list: `job wait` prints the whole log, the outcome line, and exits 0, 7 or 137; `job logs`, `--tail 2` and `-f`; `flow wait wait` copies the output and says `done <label> exit 7`; a gate that passed is PASS, one that failed is FAIL with its exit, and a gate cancelled by a failed one that has left the list is SKIPPED naming it; a flow agent's report is read.
- [ ] **Step 4: A follower whose job left the list while it was away:** it prints the rest of the log and exits with the job's own code; with the folder gone it exits 125 with the gone text, never 0.
- [ ] **Step 5: Never issued and gone,** for `wait` (125), `logs` (1), `flow wait` (70, `lost job-99: there is no job 99`), a gate (`FAIL (infra)`, `there is no job 99`) and an agent. This changes `flow_wait_test.go:100` and `flow_gates_test.go:479` on purpose.
- [ ] **Step 6: Commit** `[ADEVT-1922] feat(cli): …`.
- [ ] **Step 7: Write the failing test for `run --after`:** `loom job run --after 1 -- …` writes `loom: Job 1 "build" was done in …. Log: …` once on stderr, at the first view that shows its own job released or ended: for a job seen queued after its release, one that started and ended between two looks, one cancelled while queued after its release, and one requeued later (still once). `job wait` on the same job prints none, and neither does a `run --after` a job that had already ended.
- [ ] **Step 8: Implement** in the follower, with `core.ChainLines` over `findJob`.
- [ ] **Step 9: Docs,** then run `env CGO_ENABLED=0 go test ./internal/cli ./core` and `go vet ./internal/cli`. Expected: PASS.
- [ ] **Step 10: Commit** `[ADEVT-1921] feat(cli): …`.

---

### Task 5: The last line, the help and `--mem 4G` (ADEVT-1923)

**Files:**
- Modify: `internal/cli/job_follow.go` (`interrupted`, `continuesLine`, `askForMessage`, the help of `run` and `wait`), `internal/cli/job.go` (`claimFlags`, the help of `cancel`), `session/loom_context_shared.md` (:7)
- Docs: `internal/cli/CLAUDE.md` (the rule "Let an interrupt end the follower", by cutting words), `USAGE.md` ("Claims", "Owner and messages", and the claim flags under "Job Subcommands"), `docs/claude/the-work-queue.md` (rule 23, a sentence), `internal/cli/README.md` (the `job wait` row)
- Test: `internal/cli/job_test.go`, `internal/cli/loom_context_test.go` where the sentence is pinned

**Interfaces:**
- Consumes: Task 3's loop: the interrupt is looked at before the copy, and the line for a daemon that is away exists.
- Produces: `func parseGB(s string) (int, error)`, and one pure function that gives the last line from the view, whether a message was taken, and whether the command is `run`.

- [ ] **Step 1: Write the failing table test for the last line,** with every text of the spec's table:

```
job 14 is still queued; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)
job 14 is still held; …the same
job 14 is queued again; …the same
job 14 continues; a message will bring its result (loom job wait 14 follows it again)
job 14 is still queued; a message will bring its result to whoever submitted it (loom job wait 14 follows it again)
job 14 continues; a message will bring its result to whoever submitted it (loom job wait 14 follows it again)
job 14 is still queued; a message will bring its result to this subagent (ab91bd4) (loom job wait 14 follows it again, loom job cancel 14 cancels it)
job 14 is still queued (loom job wait 14 follows it again, loom job cancel 14 cancels it)
job 14 continues (loom job wait 14 follows it again)
```

  The first four and the seventh are `run`'s, the fifth and sixth `wait`'s, the last two `run`'s with no message taken. A job not seen yet reads as running. `is queued again` is a queued view with `Attempt` above 0.
- [ ] **Step 2: Implement it** in place of `continuesLine`, and read the state again after `askForMessage`. A job that ended meanwhile gives its outcome line.
- [ ] **Step 3: The order.** Tests: an interrupt while the job writes and stdout's reader is gone still asks for the message and says so; an interrupt that finds the view already ended gives the job's own code; a `run` interrupted while its job is queued behind another, and while held, through a real daemon.
- [ ] **Step 4: Write the failing table test for `parseGB`:** `4`, `4G`, `4g`, `4GB`, `4gb`, `4GiB`, `4gib` and `+4` are 4, `010` is 10; ``, `0`, `-1`, `1.5`, `4M`, `4T`, `4 G`, `0x4`, `1_000`, `G`, `4GG` and a number past an int are refused with `--mem is "1.5": it must be whole GB, at least 1, as 4 or 4G`.
- [ ] **Step 5: Implement:** `--mem` is taken as text (its type reads `GB` in the help) and checked in `claim`, so that pflag's own `invalid argument` line never shows. `run` with a refused one exits 125, `submit` 1. `--cpus` stays as it is.
- [ ] **Step 6: Help and context.** The context's sentence becomes, to the character: ``A timeout, an interrupt or stopping its background task ends the follower, never the job: `loom job wait N` follows it again, `loom job cancel N` cancels it.`` The help of `run` and `wait` says the same in plain words, and names a restart as something they follow through. The help of `cancel` says that jobs held after the cancelled one are cancelled with it, and that it takes any session's job, so cancel only your own. Tests hold the three helps and the context sentence.
- [ ] **Step 7: Docs,** then run `env CGO_ENABLED=0 go test ./internal/cli ./session` and `go run ./tools/claudemd -v`. Expected: PASS.
- [ ] **Step 8: Commit** as `[ADEVT-1923] fix(cli): …`, `--mem` apart from the last line.
