# Feedback batch 4: who gets woken by a result

**Status:** waiting for approval, with one choice marked below. **Items:** ADEVT-1924 (a job's result reaches the wrong conversation), ADEVT-1925 (a delegated controller sleeps), ADEVT-1926 (a subagent sleeps through its job). **Builds on:** batch 3 (`2026-12-23-feedback-batch-3-design.md`), which changes the same follower and the same last lines.

## Why

Agents start jobs and other agents, end their turn, and count on being woken. Three things break that:

- **The result goes to the wrong place.** Of 466 results of subagents' jobs, 116 (25%) went to the session's main conversation, which starts a turn it has no use for, while the subagent sleeps. In 91 of 106 such jobs the subagent had already ended its turn. One session made 82 of the 116; without it, about one in five still went wrong since 20 December. Results of a flow run's headless agents land there too: rare, but every time.
- **A named agent isn't a subagent.** With Claude Code's agent teams on, an agent dispatched with a name is a "teammate". Its end wakes only the main session, never a controller that is itself a subagent. It also starts without the skills its definition preloads: 0 of 1,536 named implementers had their test-driven-development skill, 64 of 64 unnamed ones did.
- **A subagent that ends its turn has reported.** Claude Code hands its last words to whoever dispatched it. When the job's message then wakes it, it reports a second time. Checked live on 23 December: a subagent that submitted a job and ended its turn reported at once, then again after the message.
- **Loom's own advice puts agents to sleep.** It tells everyone to follow a job with a background command. Nothing wakes a teammate when that command ends: 64 ended while a teammate slept, and none woke it. In 28 cases something else did, after a median of 58 minutes.

The counts are from this host's transcripts, 18 November to 23 December, Claude Code 2.1.318 to 2.1.355.

## Goals

- A job's result reaches the agent that submitted it, or the submission says at once that it won't.
- No agent's job starts a turn in the main conversation unless loom truly can't tell whose it is.
- Every kind of agent has one way of waiting that always works, and no agent reports while its job still runs.

## Non-goals

- Suppressing the message for an agent that has already seen the result (see 1926).
- Waking a sleeping teammate when a background command of its own ends. That is Claude Code's.
- Turning agent teams off. It is the user's setting.
- Any change to the Bash commands agents write: Claude checks permission rules against the changed command, so its allow rules stop matching.
- A change to `loom flow wait` or to how flow's own gates wait. They send no messages and work.

## Constraints

- The rules of `docs/claude/the-work-queue.md`: 7, 10, 11 and 16 are about messages and need amending. Rule 10 says "only on one exact match", and stays that strict.
- `flow/CLAUDE.md`: keep upstream's wording where nothing is specialised, and list every change in `UPSTREAM.md`.
- `flow/superpowers/skills/subagent-driven-development/SKILL.md` has 128 characters left of its 16,000. The brief a subagent gets has a cap of 10,000 characters, and about 2,000 are left.
- `internal/cli/CLAUDE.md`, `session/CLAUDE.md`, `core/CLAUDE.md` and `sched/CLAUDE.md` are full. A rule that changes there replaces its old text. New ones go to `docs/claude/the-work-queue.md` and `session/claudemod/CLAUDE.md`.
- New fields on the wire are optional: an older CLI or daemon behaves as today.

## ADEVT-1924: a result goes to whoever submitted the job

### Agents that take no messages

Two kinds can't be woken by one: a flow run's headless agents, and agents that a Claude Code workflow runs. Their jobs get no message, and the submission says so:

    job 16 queued (3rd in line, 4 running)
    no message comes to this agent: follow job 16 before you finish, with loom job wait 16 --for 170

- **A flow agent** is told by its environment, in the CLI: `LOOM_FLOW_AGENT` or `LOOM_FLOW_RUN` is set. The engine sets the first for every agent, one started by hand included, and a gate or job inherits them. `LOOM_JOB` or `LOOM_LAUNCH` alone says nothing, so a person's shell and the jobs they start keep their messages.
- **A workflow's agent** is told by the daemon. Claude keeps its transcript under `subagents/workflows/`. Today such an agent reads `its result comes back to this subagent`, then the send fails and the result goes to the main conversation (4 of 4).
- An interrupted `loom job run` or `loom job wait` asks for no message on behalf of a job whose submitter takes none, and its last line leaves that half out. The daemon refuses it by what it recorded at the submission, so `NotifyJob` stays as it is.
- The daemon that a client starts no longer inherits the client's flow and job variables. Today one started from a flow agent's command could hand them to every session.

### Which subagent submitted it

**Today** loom compares the job's arguments with the text of the Bash calls in flight. The shell has expanded them by then, so `loom job submit -- $D/gate.sh` never matches: 105 of the 116. The other 11 submitted several jobs from one shell function, which uses up the one match a call has.

**Instead** the CLI sends the Bash command it runs in, exactly as Claude gave it to the shell. Claude's shell is an ancestor of `loom job`, and its command line holds that text. The daemon looks for the same text among the calls the mod reported:

| The text equals | The result goes to |
|---|---|
| the calls of one agent, or only the main conversation's | that agent, or the main conversation |
| the calls of several agents | the main conversation, and the submission says so |
| no call | the same |
| (the CLI found no text) | today's comparison, with the calls in flight |

**Only a call that was running when the shell started counts**, with 2 s to spare on each side. The CLI also sends how long ago its shell started, and the daemon knows when each call began and ended. So two agents that run the same command one after the other are told apart, and only the same command started by two agents at the same moment is not.

- A text that equals no call never falls back to today's comparison. That could only name an agent that did *not* submit it.
- Calls that have ended are kept for an hour, since a background call ends for the mod the moment it starts, before its `loom job run` has submitted anything. That is why such runs never find their agent today. When the list of calls is full, ended ones go first.
- How many jobs one call submits no longer matters.
- The text serves this comparison only: it isn't stored, logged or sent to a worker.
- A hook of the user's that rewrites a Bash command gives a text that equals no call. Those jobs go to the main conversation, and the submission says so.
- `session/claudemod/CLAUDE.md` says that Claude skips the mod in a run that a job's message started. That is no longer so: in the live check, the job submitted after waking was matched to its subagent. The sentence goes, with the Claude version it was checked on (2.1.355).
- Linux only. Elsewhere the CLI finds no text and today's comparison stays, with the clearer line below. The same goes for a sandbox that hides the processes, or a future Claude Code that starts its shell differently.

### A chain with jobs of several agents

Today a job that ends well sends no message when another waits on it (`--after`): its result goes with the later job's. The later job can be another agent's, or one that sends no message, and then the first agent never hears.

**A result goes with a later job's message only if that message goes to the same agent.** Otherwise the job sends its own when it ends. When a failure cancels the jobs after it, the same rule holds: each agent with a cancelled job in the chain that asked for a message gets one. Batch 3's lines about the earlier jobs stay in every message, so an agent may read of a job it has already heard of.

### What the submission says last

Agents often keep only the last line (`… | tail -1`), so everything they need stands in it:

| | Last line |
|---|---|
| a subagent submitted it | `job 16's result comes back to this subagent (ab91bd4): stay in your turn until then, with loom job wait 16 --for 170` |
| the main conversation did | `job 16's result comes to this session` |
| loom can't tell | `job 16's result comes to this session's main conversation: loom can't tell which agent submitted it, so a subagent follows it with loom job wait 16 --for 170` |
| the agent takes no messages | `no message comes to this agent: follow job 16 before you finish, with loom job wait 16 --for 170` |
| the session's loom mod isn't connected | `no message can come now: this session's loom mod isn't connected; follow job 16 with loom job wait 16 --for 170` |
| no session, or `--no-notify` | as today |

The mod can come back before the job ends, and the message is then sent as today.

`loom job wait`'s last line after an interrupt says "to whoever submitted it" in batch 3. That is wrong for a job loom couldn't place, so it becomes `to the subagent that submitted it (ab91bd4)`, or `to the main conversation of the session that submitted it`.

**Other ways.** *A token in the environment of each Bash call:* Claude Code has no place for one; the variables a mod sets are shared by all calls. *Match the `-d` text:* two agents can use the same one. *Only the clearer line:* the subagent then has to wait by itself every fourth time. *Refuse a flow agent's submit:* breaks scripts that submit inside a gate.

## ADEVT-1925: implementers without names

Loom's copy of the superpowers skill names its implementers `task-3-impl`. That was loom's own edit, and it goes, for the main session's runs too. Upstream's words come back: record the agent's ID from the dispatch result, and resume it by that ID.

- **IDs work where names don't.** By ID, 278 of 279 messages from a main session and 14 of 14 from a subagent resumed the agent, and 6 of 6 after a restart. By name after a restart: 0 of 4.
- **The rule, with its reason,** in `SKILL.md`: `Give no dispatch a name: with agent teams on, a named agent loses its skills and wakes only the main session.` The controller agent's own text repeats it, since a compaction may cut the skill.
- **An implementer that reports only that it waits for a job has not reported.** `handling-reports.md` gains: don't review its work, and don't dispatch in its place. Its job's message wakes it, and it reports again. A controller that is itself a subagent waits for that job in its own turn, with `loom job wait N --for 170`.
- **The ledger** gets `Task 3: implementer <ID>` at the dispatch. `fix-loop.md` resumes that ID in rounds 1 to 3. If it can't, it dispatches a fresh implementer with the brief, the report file and the findings, as upstream does.
- **`resuming.md`** gains: a task whose last line is its implementer's ID may not have reported. Read its report file and `git log` before dispatching it again.
- **Flow's dispatch guide** already warns against naming a dispatcher. It gains the same rule for every dispatch.
- `UPSTREAM.md` says what differs now.

What the main session loses: the agent list shows an ID and the agent's type instead of `task-3-impl`. The description still says "Task 3: …", in loom's phone app too. The main session was not at risk of sleeping; it gains the preloaded skills, and implementers that wake when their own background commands end.

**Other ways.** *Name them in the main session only:* two contradicting rules in one skill, and those implementers stay without their skills. *A name and the ID:* the name itself does the harm.

> **For you to decide (1):** may the readable names go from the main session's runs too? I propose yes. No unnamed implementer has run under a main session on this host yet, so that half rests on Claude Code's documentation and on other agent types.

## ADEVT-1926: waiting that always works

### `loom job wait N --for SECONDS`

It waits at most that long, counted from the start of the command.

- **The job has ended by then:** it prints the end of the log and the log's path, and exits with the job's own code. `--tail` sets the number of lines (20, 0 to 200, as for a submission). Agents pipe nearly every wait to shorten the output, and a pipe hides the exit code, so this removes the reason to.
- **It hasn't:** it prints only, on stderr, `loom: job 14 hasn't ended after 170 s: queued (3rd in line). Go on with loom job wait 14 --for 170`, and exits 75, as `loom flow wait` does. The line tells it from a job whose own code is 75.
- It asks for no message, neither at the end of its time nor when it is interrupted: the submission has settled that. Plain `loom job wait` still asks when interrupted. Today agents bound the wait with `timeout 170 loom job wait N` (1,132 times), and the kill makes the follower ask for a second copy of the result.
- **The daemon is away at the end of the time:** 75 too, with `loom: job 14 may still be running: the loom daemon is away. Go on with loom job wait 14 --for 170`. The next call connects anew and gives 125 if it can't, so nobody waits forever on a daemon that is gone.
- A value that isn't a whole number of seconds from 1 to 3600 is refused with 125, before anything else.
- Without `--for` nothing changes.

### What loom tells a subagent

The brief every subagent gets (`session/loom_context_subagent.md`) gains:

    ## Waiting for a job

    - **Stay in your turn until the job has ended:** `loom job wait N --for 170`, with Bash's `timeout` at 180000, and again for as long as it says that the job hasn't ended or may still be running. It prints the end of the log itself, so don't pipe it.
    - **Never end your turn to wait**, neither for a job nor for a command in the background, yours or one that Claude Code moved there. Your last words go to whoever dispatched you as your report, and the end of a background command may not wake you.
    - **A `[loom] job N` message tells you nothing new** when a wait has shown you that job's end. If it wakes you after your report, answer in one line that nothing has changed.

- **Why not let the message wake it.** That works for a teammate, and for a subagent of the main session it costs an early report. For a subagent of a subagent it is worse: Claude Code makes a dispatcher whose agents are all asleep hand back in the middle of its work. Flow's guides forbid it already, and an agent can't tell which of these it is. One rule for all of them can't be applied wrongly.
- **What it costs.** About 21 calls for each hour of waiting, each of which reads the agent's context from the cache again. Of 1,726 jobs since 20 December, 575 waited more than 170 s in line. Flow's agents wait this way today.
- The `timeout` matters. Without one Claude Code moves a call to the background after two minutes, and 51 of the 64 commands that ended unheard had got there that way. Three minutes is its limit for a subagent's foreground call.
- The text for every session (`loom_context_shared.md`) keeps `loom job run` in the background, "in the main conversation", and points a subagent to the brief.
- Texts that say a Bash timeout ends the follower are corrected: it moves the command to the background, where it goes on. They are in the shared context, in `loom job run`'s help and in two comments.

**The duplicate is accepted.** An agent that waits in its turn also gets the message, nearly always in the same turn. If it has just reported, the message wakes it and its dispatcher hears a second, one-line report. Leaving the message out could be done only by guessing that the wait was read, and a wrong guess leaves an agent asleep.

**Other ways.** *Only the text, with `loom flow wait`:* it doesn't print the output, and is a flow command. *`--for` on `loom job run` too:* one more way to do the same, and an agent far back in line couldn't change its mind and take the message instead. *Loom wakes the teammate itself when its background command ends:* every agent that Claude does wake would hear twice.

## Tests

Beside unit tests for each table row:

- One test runs the real CLI under a shell started the way Claude starts one, with a `$VAR`, a function that submits twice, a here document and a background call, and checks which agent the daemon chose. Without it the CLI could stop finding the text, and every other test would still pass.
- The same command by two agents, one after the other, and at the same moment; a background call whose job is submitted a minute later; a shell older than every call.
- A chain of two agents' jobs, done and failed: each agent hears of its own job once.
- Recorded command lines of Claude's shell, with today's preamble (which holds an `eval` of its own), and with `CLAUDE_CODE_SHELL_PREFIX`.
- A wrong text never names another agent whose call has the same arguments.
- The brief's 170 is below both its `timeout` and `loom flow wait`'s own cap, and the brief quotes the submission's line as the CLI prints it.
- No shipped skill, reference or agent tells anyone to name a dispatch.
- Once, by hand, with real agents: a teammate, an unnamed subagent and a workflow's agent each wait for a job of 5 minutes with nothing but the brief and report once, after its end, and a delegated controller runs a plan of two tasks to its end without a message from the main session.

## Order

1. ADEVT-1924, since the brief depends on a last line that is true.
2. ADEVT-1926.
3. ADEVT-1925. All three ship in one release: an unnamed implementer that ended its turn to wait would report early, and 1926's text tells it not to.

## Left to the builder

- How the CLI finds Claude's shell among its ancestors and reads the text. The research has a working way (`CLAUDE_PID`, then the word after `eval`), which gave the exact command in every call tried.
- Where the daemon looks for a workflow's agent, as long as an agent it can't find is treated as today.
- Recording at the submission that a job's submitter takes no messages, in a way that an older build doesn't lose or misread.
- Whether feedback notes, which use the same comparison, take the new one too.
