# Feedback batch 6: honest start times, and no long job cut to one core

**Status:** proposed 2026-12-23. **Items:** ADEVT-1927 (a refused estimate), ADEVT-1928 (a long command stuck at one core), ADEVT-1929 (a start promised in a minute, for hours). **Builds on:** batch 3, which changes how a waiting job is followed.

## Why

- **1929.** `loom job list` said `starts ~1m` for half an hour. Every start time comes from one simulation of the queue (`sched/forecast.go`). There, a job past its usual end is always given one more minute. That is true just after the usual end and wrong soon after: once a job is a minute past its usual time, it ends within two more minutes in only 19% of the samples. The worst case is a job with no usual time of its own. It counts as the host's median, 67 seconds here, and from then on it is always "about to end".
- **A second fault makes the same times jump.** The simulation takes the CPU pressure of this moment and keeps it for the whole future. No job may start beside another while the pressure is high, so the forecast then runs the queue one job at a time. Four lists taken 20 seconds apart put the last waiting job at 9 hours, 43 minutes, 9 hours and 3 hours.
- **1928.** Loom gives a job the cores that its last runs kept busy. A long command that mostly waits keeps 0.8 of a core or less busy, so its next run gets one core, and `go test` then runs one package at a time. Two commands went from about 160 seconds to about 500 that way on 22 December. The way out was to be exploring: trying more cores while the host is idle. It never happens here: at 331 of 332 starts another job was waiting.
- **1927.** Both reported refusals are fixed: estimates with too many cores by `7359a88e`, a `like` made of punctuation by `d0801c26`. Of 65 estimates since, none was refused.

The figures are from this host's queue, 18 to 23 December.

## Goals

- A start time is shown only when loom has a basis for it. Otherwise the list names a job that it hangs on.
- A long command's own runs don't cut it to a single core before loom has seen it run with one and with more.

## Non-goals

- A better guess at when an overrunning job ends. The candidates were right within a factor of two for about 40% of the samples, too few to print.
- Any change to what starts when. Admission uses the same "one more minute" for memory (`predictRunning`). It decides real starts, so it needs an item and a replay of its own.
- The hold that a waiting `--exclusive` job puts on the others. It is deliberate.
- Start times in `submit`, `run`, `wait`, `flow wait` or on the phone. They promise no time today. An agent reads what `run` prints only once it has ended.

## Constraints

- `Forecast`, `ForecastGreedy`, `Size` and the new helpers are pure functions of their arguments, and stay so: the model calls them on its loop. `sched`, `core` and `internal/cli` have no room for new rules, so the new one goes to `docs/claude/the-work-queue.md` under the next free number.
- No protocol bump: `JobView` gains one optional field, and `docs/specs/protocol.md` is regenerated.
- The view is built at every sample while clients watch. On a queue of 100 waiting jobs and 8 past their time, the new forecast may take at most three times what today's takes. A benchmark shows it.

## ADEVT-1929: no start time behind a job past its time

### When a job is past its time

A running job is **past its time** once it has run for its usual time and one minute more, not counting time it was paused or lent. Its usual time is what the forecast uses now: its own runs, else its family's, else the agent's estimate, else the host's median.

Until then nothing changes: it is expected to end at its usual end, or a minute from now when that has just passed. That minute also keeps the text from flickering for the many jobs that run a few seconds over.

### What the simulation does

1. **Without them.** Jobs past their time stay running. Known ends are played out as today. Every start found here is shown as a time. It is an estimate as before: if an overrunner ends sooner, the job may start sooner, or a larger job ahead of it may take the room first.
2. **With them, one at a time.** If jobs still wait, one job past its time is ended without moving the clock, and the known ends that follow are played out again. This repeats until no job that can start is waiting, or none is left to end. A job that starts in this part gets no time, only names.

The one to end is the first, oldest start first, whose end alone lets a waiting job start. When there is none, it is the oldest that claims cores or memory or holds a lock, and failing that the oldest. Without this order, a flow run's engine that has run for hours and holds nothing would be named on every row.

**Which names.** A job that starts when an overrunner is ended names that one, together with any ended just before it that let nothing start. A job that starts at the end of a job that the simulation itself started takes over that job's names. So two overrunners that hold back different jobs are named each on its own rows. The names can be incomplete when a job needs several ends at different moments. The text stays true: it says that the named job runs over, not that it alone is in the way.

**The reported case.** Job 25268, usually 3 minutes, has run for half an hour. The exclusive job 25286 waits for the host to empty, and five jobs wait behind it.

1. Nothing starts while 25268 runs, and there are no known ends.
2. 25268 is ended: 25286 starts and names it.
3. The known ends are played out: 25286 ends, the five start, and they take over its name. All six rows name 25268.

This is with the starvation limit at 10 minutes, as in the report. With the 60 minutes set on this host, small jobs still pass the exclusive one for its first hour, so those that fit beside 25268 keep their time.

A simulation that stops at its bounds (24 hours, 1,000 steps) names nobody, as today.

### Two faults of the greedy forecast to fix with it

- **CPU pressure is left out of the simulation,** as the memory ladder's hold-off already is: both pass in seconds. This comes first, as a commit of its own. A job that nothing else holds would then read `starts now` beside `CPU busy (pressure 37%)`. So a job whose start comes out as this moment while it has a reason to wait shows the reason alone.
- **A job past its time keeps its memory.** Its prediction ends a minute from now, or where its curve ends, and counts nothing after that. The forecast works on a copy in which that job's last level lasts, as a paused job's does. The original map is left alone, because admission and the view's totals read it too.

### What is shown

`JobView` gains `StartsBehind`, the IDs of those jobs. It is never set together with `StartsAt`. One function in `core` makes the text, so that the list and the work view agree:

| Behind | Text |
|---|---|
| one, with runs of its own | `no start time (job 12 runs past its usual ~3m)` |
| one, with its family's or the agent's figure | `no start time (job 12 runs past the ~3m expected)` |
| one, with no figure | `no start time (job 12 has no usual time)` |
| two | `no start time (jobs 12 and 15 run longer than expected)` |
| more | `no start time (jobs 12, 15 and 2 more run longer than expected)` |

It stands where `starts ~1m` stands, before the reason to wait: `no start time (job 25268 runs past its usual ~3m) · waits for the host to empty`.

Unchanged: a job that is parked, being sized, over the caps, without room, or behind a job you paused shows neither a time nor a name. An older client shows the reason alone.

### What it costs

Many rows lose their time. On this host some job was past its time for about two thirds of the time that anything ran. Times that remain can still be far off deep in the queue, because a waiting job with no usual time still counts as 67 seconds once the simulation starts it.

## ADEVT-1928: a long command isn't given one core on a guess

In `Size`, where a command's own runs set its cores: when the result would be one core, the median of those runs took two minutes or more, and they don't include both a run at one core and a run at two or more, the claim is **two cores**. Memory is worked out for two cores as it is today, from the peaks on record.

| The command's runs so far | Today | Then |
|---|---|---|
| one core only, half of it busy, 5 minutes | 1 | 2 |
| four cores, 0.75 busy, 3 minutes | 1 | 2 |
| four and two cores, both 0.7 busy, 3 minutes | 1 | 2 |
| one and two cores, no faster at two | 1 | 1 |
| any of these, under 2 minutes | 1 | 1 |
| `--cpus 1` | 1 | 1 |

- It applies only when the default claim has two cores or more. A family's runs or an agent's estimate never trigger it.
- The memory claim isn't doubled for the trial, though exploring does that. In 16 of 20 commands that ran at both widths, the peak at two cores was within the margin that loom adds anyway, and a doubled claim can leave a job with no room at all.
- `loom job` texts that announce `explores 2 cores` say so only when that is more than the claim.
- The claim is what the agent is shown for this command, and a similar new command may take it over. That is a gain: one of the cuts on record spread to another command in this way.
- The two minutes are measured at whatever width the command ran. One that takes 100 seconds at four cores is still cut to one.
- **The cost:** a long command that truly needs one core, and never ran with one, keeps one spare core in its claim. One settled at one core gets two again for a run once its last ten runs no longer include a wider one. In about 470 repeated runs on record the rule would have acted 2 to 4 times.
- Two earlier designs (7 and 8 November) refused to raise a claim without a measurement. This is a narrow exception. Exploring was to provide that measurement, and it doesn't run on a busy host.

It doesn't help a command that always fails at one core, for instance on Go's own 10-minute limit: a failed run teaches nothing about cores. `-timeout` or `--cpus` stays the answer there.

## ADEVT-1927: nothing to build

The item closes with the two commits named above and one new test: an estimate that arrives while the queue is paused is refused, which no test pins today. An estimate over the memory cap stays an error. That has never happened, and cutting it to the cap would leave a job that no other job's end makes room for.

## Approaches considered

**1929.** (a) *No time, and name the job* (chosen). (b) *A better guess:* smaller, but wrong more often than right, and it names nobody. (c) *Keep the time and add a warning:* keeps the false number, and an agent reads the number.

**1928.** (a) *The rule above* (chosen). (b) *Close it:* the cost on record is two slow runs, about 11 minutes. (c) *The trial as filed,* only for commands that have run at one core alone: it would delay the cut by one run, not prevent it. (d) *Explore while others wait:* breaks the rule that nothing is lent while a job waits.

## Tests

- **Past its time:** each side of the usual end and of the minute; paused and lent time left out; own, family's, estimated and no figure.
- **Simulation:** the reported case as a table, with the starvation limit at 10 and at 60 minutes, each with its own expected rows; the same with an agent past its time whose account another agent waits for, where the six still name 25268 alone; an overrunner that is in nobody's way, whose neighbours keep their times; two that must both end; an engine older than the real one, never named; a chain; an agent slot; the bounds; never a time and names together.
- **Greedy:** pressure at the limit changes no time, with and without an overrunner; a job that waits for memory behind an overrunner, with a flat prediction and with a curve that has ended; admission's own predictions unchanged after a forecast.
- **Texts:** each row of the table, in the list and in the work view.
- **Sizing:** each row of the table above, each condition checked with a mutant; a family's long one-core runs trigger nothing; the memory claim isn't doubled.
- **Speed:** the benchmark named under Constraints.
- **After the merge:** the first list from a daemon that runs this shows how many rows lost their time. The figure goes into the epic's run log and stops nothing.

## Left to the builder

The shape of the simulation's code, the name of the text function and where it lives in `core`, and how the forecast hands back the names.
