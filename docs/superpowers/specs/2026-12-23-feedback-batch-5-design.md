# Feedback batch 5: jobs that can't start, are frozen, or hit a full disk

**Status:** proposed 2026-12-23. **Items:** ADEVT-1930 (a job that can never start), ADEVT-1931 (a frozen job shown as running), ADEVT-1932 (a full disk). **Builds on:** `60b56577`, which already tells a job's owner after a minute that it has no room, and batches 3 and 4, which change the follower and the last lines of `submit`.

## Why

The queue knows things about a job that its submitter can't see:

- **1930.** A job larger than the host can hold waits for good. `60b56577` built the main part: such a job no longer blocks others, and after a minute its owner gets one message. Six owners got one today. Still missing: `submit` says nothing, and the list and the phone show a reason that reads like any other wait. `needs ~4 GB at its peak (forecast leaves 0)` ends by itself; `needs ~12 GB at its peak (the host leaves 10 with no job running)` doesn't. The advice is always `--mem`. That is wrong when the job wants too many cores, or when a job you paused keeps it out. It also does nothing for a command whose last runs loom has measured in full, three or more of them: loom then goes by those, whatever `--mem` says.
- **1931.** When memory is short, loom freezes jobs. `loom job list`, `loom flow wait` and the phone still call such a job `running`, and the phone offers a Pause button that the daemon refuses. The fault behind the report, a freeze that never ended, was fixed by `5fce0016`. But a freeze can still last for good without a word: when two jobs that gave their memory back keep each other out, when a job's own need has outgrown the host, or when memory stays neither short nor free. That costs more than the one job. While one is frozen for lack of memory, loom starts nothing else, and one that gave its memory back can keep every ordinary job waiting.
- **1932.** A build on a full disk dies with `No space left on device` and exit 101. That looks like the build's own failure, and a flow run sends an agent to fix code that is fine. Nothing in the queue reads free space.

## Goals

- Whoever waits for a job can tell a wait that ends by itself from one that doesn't, and reads the right way out.
- A job that loom has frozen says so, with the reason, wherever jobs are shown, and nobody finds out after an hour that it still is.
- A nearly full disk is announced before a build starts, and a build that died of one is named the host's failure.

## Non-goals

- Shrinking a claim so that it fits. Loom would overrule its own estimate with a guess, and the job would then run short of memory.
- Holding jobs while a disk is nearly full (see Approaches).
- The classic web app, which stays as it is until the new one replaces it.
- Telling a job's owner again when the room comes back.
- Lending spare cores while a job without room waits. Loom would lend memory by the caps just when the host has less than that, and another job was waiting at 331 of 332 starts anyway.
- Jobs that ran on a remote worker: this host's disks say nothing about them.
- A daemon that stops while it starts a job, a window of about 60 milliseconds, loses that job. That is real and rare: about one stop in a thousand on a busy day. The fix has cases of its own, so it goes into the run log and not into this batch.

## Constraints

- `sched`, `core`, `internal/cli`, `internal/web` and `app` have no room left in their `CLAUDE.md`. New rules go to `docs/claude/the-work-queue.md` under the next free numbers. Rule 20 there, on jobs with no room, is amended.
- New fields on the wire and in the web app's JSON are only added. No protocol bump. `docs/specs/protocol.md`, `api.fields`, `gen.ts` and the bundle are regenerated, the last three once for the batch.
- No disk and no log is read on the model's loop. The pass that settles jobs also runs there in one place (`reprobeHeld`), which reads neither. No read of a disk may hang a job or the daemon: a dead network mount blocks for ever.
- The last line of `submit` keeps saying where the result goes. Everything new comes before it.

## ADEVT-1930: no room, and the way out

**The fact carries its cause.** An admission pass already lists the jobs with no room. It now says why, as a kind, and the way out follows from it:

| Cause | Way out in the text |
|---|---|
| its claim needs more memory than the host has with no job running | if it needs less, cancel it and submit it again with a lower `--mem` |
| the same by its measured runs, which decide here | `--mem` won't change it: loom goes by its last runs. Free memory outside the queue, split the command, or have the owner start it from loom's work view |
| its claim is above a cap that was lowered after it was submitted | cancel it and submit it again with a lower `--mem` or `--cpus`, naming the claim and the cap |
| a job you paused holds the room | the owner has to resume job N |

**The minute stays.** Free memory goes up and down, so a job counts as unable to start only after a minute without a break, as today. A message at the first dip has agents cancel jobs that would have started seconds later.

**Where it shows after that minute:**

- **`loom job list`, the work view, the phone, `loom flow wait` and `loom job wait --for`:** the reason begins with `can't start:`, for example `can't start: needs ~12 GB at its peak (the host leaves 10 with no job running)`.
- **`run` and the message to the submitter:** as today, with the way out that fits the cause.
- **A job held behind it:** `after job 12, which can't start`.

**At `submit`** the line with the place in the queue gives the reason when the first pass finds no room, without advice: `job 14 queued (3rd in line, 4 running): needs ~12 GB at its peak (the host leaves 10 with no job running)`. That reaches only some jobs. One that the agent still has to size gets its size after `submit` has returned, and four of today's six lost their room more than an hour later. The message is what covers those.

**Jobs of a flow run.** A job that a run's agent submitted gets no message, as batch 4 says. That agent follows it with `loom job wait --for`, which now says it. A gate is different: the run waits for it without a limit, and nobody sees that. So the session that owns the run gets the message, with a text of its own: which gate of which run, why, and that the run waits until there is room. It doesn't advise a cancel, because the run doesn't know a job that was submitted by hand.

**Withdrawing a job.** The way out begins with a cancel, and Claude Code's safety check has refused `loom job cancel` to an agent, because the command takes any session's job. So there is a narrow form, `loom job cancel --own N`:

- The daemon refuses it for a job that another session submitted, for anything a flow run started (its engine, its agents, its gates), and from a plain shell. An owner's gate such as `loom flow cancel` can't be passed this way.
- An older daemon refuses it as well. It is sent as a kind of cancel that such a daemon doesn't know, not as a field that it would ignore.
- The flag takes no value, so `--own=false` is an error and not a way around the check.
- Loom's launch settings allow it to a session's agents without a question. The headless agents of a flow run have settings of their own, which stay as they are.
- They allow `loom job wait` too. It only follows a job and starts nothing, and since batch 4 every subagent waits by running it again and again, so in a permission mode that asks, each wait could stop at a question nobody answers. `loom job submit` and `loom job run` keep their question, because they run any command they are given.
- The texts and the session context name this form where the job has a session, and `loom job cancel N` elsewhere. That command stays as it is.

## ADEVT-1931: frozen is a state you can see

One function in `core` answers whether a job is frozen, why, and since when. Everything that shows jobs uses it:

| Frozen by | STATE in the list | WAITS FOR |
|---|---|---|
| loom, memory is short | `frozen` | `3m: memory is short, loom resumes it when there is room` |
| loom, it gave its memory back | `frozen` | `12m: gave its memory back, loom resumes it when it fits` |
| you | `paused` | `3m: paused by you` |

- A job that is slowed but not stopped stays `running`. So does one whose pause is still under way, or that is being cancelled. When two apply, giving memory back comes first, then your pause, then the memory shortage.
- **The work view** shows how long for all of them.
- **`run`, `wait`, `wait --for` and `loom flow wait`** say when a job is frozen, by whom, and when it goes on. `run` and `wait` say it today for loom's own freezes only.
- **The phone** gets the reason and the time on the job's screen and in the session's job lines, and no Pause button while loom holds the job.

**Frozen for too long.** After ten minutes in one freeze by loom, the session that submitted the job gets a message: how long, why it can't go on, and that it may be keeping other jobs from starting. The list shows the same reason from then on.

| What keeps it frozen | Way out in the message |
|---|---|
| other frozen jobs: it doesn't fit beside them | cancel one of them, which is enough, and submit it again |
| its own need, now larger than the host's room | memory freed outside the queue; or cancel it if the command can be split or isn't needed |
| memory that stays short | the same |
| the thaw itself fails | the error |
| jobs that are running | none, and no message: that ends by itself |

- **One at a time.** Every ten minutes at most one frozen job is reported, the one that has run the least first. Two jobs that keep each other out then don't both get cancelled. If the first is still there after ten more minutes, the second is reported.
- Gates and flow agents' jobs: as for a job with no room.
- Loom doesn't start such a job over by itself, because that would throw its work away.

A script that looks for `running` in the list's STATE column will no longer find frozen jobs there.

## ADEVT-1932: a full disk is the host's failure

### The warning

`submit` and `run` read the free space where the job will write, and warn on stderr when a disk is nearly full: under 5 GiB, or under a tenth of a disk smaller than 50 GiB, or out of inodes.

    loom: /tb has 2.1 GB free of 916 GB: a build may fail with "No space left on device"

- **Where a job writes:** its folder, that folder's `target` when it is a link, `CARGO_TARGET_DIR`, `GOCACHE`, `SCCACHE_DIR` and `TMPDIR` (or `/tmp`) from its environment, the home folder, and loom's own job folder. One line per disk.
- `loom job list` prints one line per nearly full disk above the table.
- A disk that can't be read within two seconds gives no warning. The warning never refuses a job.
- **Not seen:** what a wrapper sets later, a target folder set in Cargo's own configuration, the nix store, Docker's data. `USAGE.md` says so.
- Flow's gates get no warning, only the label below.

### The label

A failed job is called the host's failure only on two signs together: **its log ends with a disk-full error, and one of its disks was really short when it ended**: under 1 GiB, or a tenth of a disk smaller than 10 GiB, or out of inodes. One sign alone changes nothing. A test may print the error on purpose, and a disk may be low for days.

- **The free space is read by the job's own runner** (`loom job-shim`) right after the command ends, and stored with the exit code. It is exact in time, also when the daemon was down, and the daemon never touches a dead mount. The runner gives up after two seconds.
- **The log's end is read by the daemon** off the loop, once it has seen the job end and before it records the run: the last 200 lines within 64 KB. It looks for the texts of Rust, C, Go, Node, Python, SQLite, git and the shells, and skips Node's `System limit for number of file watchers`, which carries the same error code.
- The result is stored on the job's record, so every reader says the same, hours later too:

      job 14 failed in 1m56s (exit 101): the disk was full (/tb had 0.1 GB free), the host's fault and not the code's

  It names every disk of the job that was short, since loom can't always tell which one the error was about.

- It shows in the message, in the last line of `run` and `wait`, in the list, and in `loom flow wait`. A flow gate becomes `FAIL (infra)`, as for a busy port, so the run asks its manager and doesn't send a fixer. The exit code stays the job's own.
- Such a run teaches loom nothing about how long the command takes.

### When loom's own disk is full

The job folders can be on another disk than the build, as on this host. When that one is full, the runner can't write the exit code, and loom calls a finished job lost: `its runner died without a result (the host may have rebooted)`.

So the runner sets 64 KB aside in the job's folder before the command starts. When the exit code can't be written, it gives that up and tries again. The job then ends with its real exit code, and the label above applies. If that fails too, the job is lost as today, and the text names both possibilities: `its runner died without a result (the host may have rebooted, or the disk of loom's job folders was full)`.

## Approaches considered

**A nearly full disk.** (a) *Warn and label* (chosen). (b) *Hold jobs too:* large, since both ways of admitting jobs change. It would hold the very jobs that free space, and the many small ones that still fit. (c) *Only the label,* from the log text and the disk's state when someone reads the result: smaller, but readers would disagree, and one that looks an hour later compares the log with the wrong disk.

**No room.** (a) *Carry the cause and show it everywhere* (chosen). (b) *Change texts only:* a quarter of the size, but `submit` and the phone would have to guess from sentences.

**Frozen for too long.** (a) *Tell the submitter* (chosen): it can act at once. (b) *Start the job over by itself:* no one has to act, but it can throw away an hour's work, and the same shortage may freeze it again.

**Frozen.** (a) *One answer that every place uses* (chosen). (b) *The command line only:* the phone, which the report names, stays wrong. (c) *A new job state:* a frozen job still holds its lock, its memory and its claim, and older clients wouldn't know the state.

## Tests

- **No room:** each cause with its text, a command sized by its measured runs and one by its claim; a gate and a flow agent's job; `submit`'s line, and none for an ordinary wait or an unsized job; nothing says `can't start` before the minute; a break of one pass restarts it, as today; a held job behind it; messages in the queue's order.
- **`cancel --own`:** its own session's job, a subagent's job of that session, another session's, a flow run's engine, agent and gate, a plain shell and an older daemon (each refused, nothing changed); `--own=false`; the launch settings allow this form of `cancel` and no other, and `loom job wait`, but neither `submit` nor `run`.
- **Frozen:** each row of the table, and two at once; slowed, pausing and cancelling jobs; the phone's button; `loom flow wait`; the message after ten minutes, once per freeze, for each reason in the table; two jobs that keep each other out, where one message goes out and the second only ten minutes later; none for a job that went on after nine.
- **Disk:** every text and every look-alike; each limit from both sides; two folders on one disk; an unreadable and a hanging disk; both signs, each one alone, a cancelled job, exit 0 with the text in the log; a gate's verdict; no duration learned; two short disks; an exit code that is written only after the reserve is given up, and one that isn't written at all.
- **By hand, once:** a real `cargo build` and `go build` on a small disk that fills up.

## Order

1930 first, since 1931 uses its message. 1932 is independent and can be built beside them. The web contract and the bundle are regenerated once, at the end.

## Left to the builder

Names of fields, functions and kinds, where the texts live, and how the two existing readers of free space (`internal/cli` and `worker`) are replaced by one.
