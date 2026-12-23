# Feedback batch 3: following a job, and keeping its result

Epic ADEVT-1894, batch 3: ADEVT-1920, 1921, 1922 and 1923. Status: waiting for approval, with two choices marked below.

## Why

| Item | Today | Who it hurts |
|---|---|---|
| 1920 | every daemon restart ends every `loom job run` and `loom job wait` with exit 125, while the job goes on | agents take 125 for their command's own failure and run it again |
| 1921 | the first job of an `--after` pair sends no message of its own, and once 50 later jobs have ended its record and log are deleted, even while its follower still waits | agents rerun a build or gate to learn whether it passed |
| 1922 | `loom job wait 14` says `there is no job 14` for a job that ended an hour ago, as it does for a wrong ID | one agent reported a job that had passed as "dropped before it started" |
| 1923 | the last line of an interrupted `loom job run` doesn't say how to cancel a job that is still queued, and `--mem 4G` is refused with a parse error | agents that stop a follower and leave its job in line |

Measured on this host: 13 restarts in six weeks, each 1.3 to 4.9 s without a daemon. On a busy day 50 jobs end in 15 to 35 minutes. Of 162 followers that ran and whose message could be read, 20 did not name the job they ran after.

## Goals

- A daemon restart is a pause in a follower's output, not its end.
- A chain's message accounts for every job in the chain, and names each one's log.
- A command asked about a job that is gone says so, and never lets the reader take it for a job that did not run.
- A follower's last line says what state the job is in and what can be done with it.

## Non-goals

- The flow commands (`loom flow wait`, gates, agents) keep their own way of rejoining. They gain only the lookup of ADEVT-1922.
- A submission is never sent twice. When the daemon is lost between the submission and its answer, `run` still exits 125 and says the job may be queued.
- A follower that is killed outright (SIGKILL, or a closed pipe) still asks for no message. Fixing that needs a new request to the daemon.
- `--cpus` stays as it is: it has no unit to get wrong.
- `keep_finished` stays at 50.
- The phone's job screen keeps its own text for a job that has left the list.

## Constraints

- `internal/cli/CLAUDE.md` has 2 bytes left, `core/CLAUDE.md` 61, `sched/CLAUDE.md` 71. The first one's rules on following a job (one loop, exit codes, interrupts) are amended by cutting words, and what is new goes in `docs/claude/the-work-queue.md`.
- No `rpc.Protocol` bump: `QueueView` gains one field, and `docs/specs/protocol.md` is regenerated.
- `state.json` isn't touched. `jobs.json` gets no field an older build would lose.
- Exit codes stay as they are: `run` and `wait` 125 for "couldn't follow", `logs` 1, `loom flow wait` 70.
- `--mem` still takes every decimal number it takes today.
- `sched/CLAUDE.md`'s rule that `RemoveJobDir` is the only removal, and the test that holds it, gain the one new function that strips a kept folder.
- The model's loop does no disk work for this: records are written, and folders stripped and trimmed, in background jobs.

## ADEVT-1920: a follower carries on across a restart

**What happens.** When the connection goes, `run`, `wait` and `logs -f` keep their place and try to reach the daemon again, 2 s after the loss and then at growing pauses up to 30 s. They print two lines, on stderr:

    loom: lost the loom daemon (<cause>); trying for up to 10m0s to follow job 14 again
    loom: reached the loom daemon again after 4s; following job 14

**It only dials.** After a loss a follower never starts or replaces a daemon. It accepts a newer build that speaks the same protocol, which is what all 13 restarts brought. A daemon with another protocol ends it at once with 125, saying that the two can't talk and that `loom job wait 14`, run again, follows the job. The first connection is made as today.

**The bound is 10 minutes for each outage.** Then `run` and `wait` exit 125, and `logs -f` 1, with the cause and `job 14 may still be running (loom job wait 14 follows it again)`. A connection lost again within 30 s counts as the same outage: its clock goes on and no further line is printed, so a daemon that drops every connection can't be followed forever.

**The job is submitted once.** The follow begins after the submission is answered, and nothing in it submits.

**Each line is printed once.** The follower reads the job's own log file, and now keeps it open, with its place in it.

- While away it copies nothing, and catches up when it is back.
- When it finds that the job was requeued, it first prints the rest of the file it has open, which the daemon has renamed, and then opens the new attempt's. Today it opens the log by name at each look, so a requeue in between loses the old attempt's last lines and can print some of the new one's twice. 22 of 503 job starts in one evening were followed by a requeue. An attempt that began and ended while the follower was away is not printed.

**The job has left the list when the follower is back.** It then reads the job's kept result (ADEVT-1922): it prints the rest of the log and exits with the job's own code. Without one it exits 125, never 0, with the text for a job that is gone.

**An interrupt while away** ends the follower at once with 130, 143 or 129.

**`loom job wait` that can't connect at first** exits 1 today, which reads as the job's own exit code. It becomes 125, with how to try again.

**In the code.** One loop in `internal/cli/job_follow.go` around everything after the submission, with one follower whose client is replaced. It shares the outage clock and pauses with `rejoin.go`. The flow commands' loop stays its own: it joins, re-executes a newer build and may start a daemon, and a re-executed `job run` would submit again.

**Other ways.** *Use the flow commands' rejoin:* submits twice, as above. *Read the outcome from the job's folder without a daemon:* the file there isn't the outcome, since the daemon may requeue a job that was killed for memory.

> **For you to decide (1):** after a crash, or a `loom serve stop` with no TUI open, nobody starts a daemon. I propose that a follower never does, so it waits out the 10 minutes and exits 125. Starting one could bring an old build back in the middle of an update.

## ADEVT-1921: a chain's jobs are kept, and its message names them

**What is kept.** A finished job stays while any of these holds:

1. it is among the newest `keep_finished` (50), as today;
2. it is waiting for its own message to be sent or given up;
3. a waiting or running job, or one kept by rule 1 or 2, comes after it in a chain, up to 20 links down.

Jobs kept by rules 2 and 3 don't count against the 50, and go when their reason does. The longest chains are flow's own gate runs, 13 jobs on this host and 16 in one profile. The bound stops a habit of always naming the last job from keeping everything.

**What the message says.** Its first line stays as it is. Just above the job's own `Log:` line comes one line for each job whose result was folded into this one, nearest first:

    [loom] job 16 "bench" finished: exit 0 after 40s (2s in the queue, after job 15 "run tests", done in 9m12s).
    It peaked at 6.1 GB on a 2 GB claim: …
    Job 15 "run tests" was done in 9m12s. Log: /home/…/.loom/jobs/15/output.log
    Job 14 "build tests" was done in 3m10s. Log: /home/…/.loom/jobs/14/output.log
    Log: /home/…/.loom/jobs/16/output.log (12 lines). Last 12 lines:

- The lines come with every end: done, failed, killed, cancelled, lost, or never started. Today four of these don't mention the earlier job at all.
- A job that had already finished when its follower was submitted is not listed: it sent its own message.
- They stand there because the lines before them ("It peaked at …", "Its log says a port was already in use", "Jobs 2 and 3, which waited on it, were cancelled") mean the message's own job.
- When a failed job sends no message of its own and one of the jobs it cancelled reports it, the lines are those of the failed job's chain, beside the log they already show.
- `loom job run --after 14` sends no message, so nobody hears of job 14 today. It prints the same lines once, on stderr, as soon as it sees its own job released or ended.
- At most 20 jobs are listed, then `The jobs before job 5 aren't listed.` A gap is said, not skipped: `Job 14, which came before it, is no longer listed.`
- `loom job submit` names the job in its last line (`job 16's result comes to this session`), so that a pair's two submissions can be told apart.

**Other ways.** *Keep only the job directly before:* a finished chain of three loses its first. *Copy a summary to the follower's record:* the log still goes, and an older build drops the field.

## ADEVT-1922: "no longer kept" is not "never existed"

**Results are kept longer.** When a job leaves the list, its folder stays with two files, its log and a `record.json` of how it ended. The rest is deleted: `spec.json` holds the submitter's environment, and `source/` can hold uncommitted work. The newest 500 such results are kept, up to 500 MB in all, oldest out first.

- `record.json` is written first, and only then does the job leave the list. If it can't be written, on a full disk for example, the job stays listed, the log says why, and the next job that ends tries again.
- The daemon trims the results whenever a job leaves the list, and once at its start. It touches only a folder that has a `record.json` and no job in the list, and strips it if a crash left the rest behind.
- 500 results are about 4 hours of a busy day and 7 of a usual one, and about 16 MB. Of the 18 jobs agents asked for in vain, this covers 17.
- `loom job list`, the TUI and the phone don't show them, so no client receives more.

**Who reads them.** One lookup in the CLI, first the daemon's list and then the folder, serves `loom job wait`, `loom job logs`, `loom flow wait`, and flow's gates and agents. So `loom job wait 14` prints the log and exits with the job's own code, and a gate that passed counts as passed. They connect to the daemon first, as today.

**What a command says of a job that isn't in the list.** The daemon already saves the next ID it will give out, so an ID below it was issued. The queue view gains that number.

| The job | The commands above | `cancel`, `move` and the others that act on a job | `--after 14` |
|---|---|---|---|
| never issued | `there is no job 99999`, as today | the same | the same |
| its result is kept | the result | `job 14 has finished` | done: `job 14 was done, and has left the list since: submit without --after`; any other end, or another owner: today's refusals, such as `job 14 failed (exit 101), so a job after it would never run` |
| gone | `job 14 is no longer kept: its record and log are gone, and this says nothing of how it ended` | the same | `job 14 is no longer kept, so loom can't tell whether it succeeded: submit without --after if you know it did` |

- `--after` doesn't take a kept job, because a remote worker could then run the new job without the build that is on this host.
- With a daemon from before this change the CLI takes an ID as issued when the view holds a higher one.
- When `jobs.json` could not be loaded, the list is empty and says nothing about any job. The commands then give that reason instead.
- `loom flow wait` and the gates now say `there is no job 99` for an ID never issued, where two tests hold them to `the queue no longer knows job 99`.

> **For you to decide (2):** keep these results, or change only the text? I propose to keep them: the better text stops a wrong conclusion, but the agent still has to run the job again. The cost is that logs stay on disk for hours instead of about half an hour, readable by you alone as today. Raising `keep_finished` instead needs no code, but every kept record is sent to every client each time the queue changes, about 570 KB a time at 300.

## ADEVT-1923: the last line, and `--mem 4G`

**The last line of an interrupted follower** names the state, and `run` names the cancel while the job waits:

| The job | `loom job run` | `loom job wait` |
|---|---|---|
| queued, or held (`still held`) | `job 14 is still queued; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)` | `job 14 is still queued; a message will bring its result to whoever submitted it (loom job wait 14 follows it again)` |
| requeued | the same with `is queued again` | the same with `is queued again` |
| running, or not seen yet | as today: `job 14 continues; a message will bring its result (loom job wait 14 follows it again)` | `job 14 continues; a message will bring its result to whoever submitted it (…)` |
| the daemon is away | `job 14 may still be running; no message was asked for: the loom daemon is away (loom job wait 14 follows it again)` | the same |

- `run`'s line still says `to this subagent (ab91bd4)` where a subagent submitted the job.
- `wait` doesn't name the cancel, which departs from the item: it can follow another session's job, and the CLI can't tell whose it is. For the same reason it no longer says that the message comes to the reader.
- When no message was asked for, or the job has no owner, that half is left out, as today.
- The state is read again after the daemon has taken the request for a message, since that can take 2 s.
- The request goes out before any more output is copied, unless the job is already seen to have ended: then its own outcome and code stand. Today a stopped `loom job run … | tail` can die on the closed pipe first, and nobody hears of the job again.

**The help and the context.** An agent that stops a background follower never sees its last line, so the text it does have must say it. The session context's sentence becomes: "A timeout, an interrupt or stopping its background task ends the follower, never the job: `loom job wait N` follows it again, `loom job cancel N` cancels it." The help of `run` and `wait` says the same. The help of `cancel` adds that jobs held after the cancelled one are cancelled with it, and that it takes any session's job, so cancel only your own.

**`--mem`** takes whole GB, alone or with `G`, `GB` or `GiB` in any case. The rest is refused in one line: `--mem is "1.5": it must be whole GB, at least 1, as 4 or 4G`. A `run` that is refused exits 125, as for `--mem 0` today. The flag parser also took `010` as 8, and `0x4` and `1_000`: `010` is now 10, and the other two are refused.

## Tests

- **1920:** queued and running jobs followed across a restart to their own exit code, each numbered line printed once and the job started once; a loss at each step after the submission; a requeue with and without an outage; the bound; a daemon that drops every connection; another protocol; an interrupt during a pause and during a dial that hangs; no daemon ever started. End to end: an older build's follower while a newer build replaces the daemon.
- **1921:** each keeping rule with the list at 1; one first job with several followers that outlives 50 others; a finished chain of three; a chain longer than 20; the message for every kind of end, with and without a port clash; a `run --after`.
- **1922:** each cell of the table, an older daemon's view and a list that didn't load; a kept result read by each command of the lookup; both limits; a record that can't be written; a stop between each two steps; that `spec.json` and `source/` are gone, and that no folder of a listed job is touched when `jobs.json` is missing.
- **1923:** the table above, each accepted and refused spelling of `--mem`, and the help and context texts.

## Order

The daemon's half (1921, 1922) and the follower (1920) can be built side by side. The lookup joins them, then comes 1923's last line, which rewrites the code 1920 moves. `--mem` depends on nothing. The unmerged branch `aidanb/queue-fix` touches five of the same files; whoever merges second resolves small conflicts.

## Left to the builder

The names of the new types and files, how `rejoin.go` is split, where the lookup lives, how the daemon knows which results it keeps without reading the disk on its loop, and the wording of log lines.
