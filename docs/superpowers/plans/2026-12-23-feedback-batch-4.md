# Feedback batch 4 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A job's result reaches the agent that submitted it or the submission says it won't, and every kind of agent has one way of waiting that always works.

**Architecture:** The CLI sends the Bash command it runs in, read from Claude's shell among its ancestors, and the daemon compares it for equality with the calls the loom mod reported. The daemon answers a submission with the route its result will take, and the CLI words it. `loom job wait N --for S` is the one follower run with a deadline and no output until the end. The rest is text that agents read.

**Tech Stack:** Go per `go.mod` (testify, cobra, pflag). No new dependency. The mod's TypeScript doesn't change.

**Spec:** `docs/superpowers/specs/2026-12-23-feedback-batch-4-design.md`

## Global Constraints

- **Commit messages** start with the sub-item's ID in brackets, then a conventional subject: `[ADEVT-1924] feat(core): …`. End each with a `Co-Authored-By:` line naming the model that wrote it, `<noreply@anthropic.com>`.
- **Commit by path** (`git add <paths>`, `git commit -- <paths>`), never `-a`, `git add -A` or `.`. Never amend, rebase, reset or stash on the branch.
- **Never run loom** (`./loom`, `go run .`, `loom serve`), and never touch the shared tmux server. Scratch files stay outside the worktree.
- **Everything that compiles or runs tests goes through the queue:** `loom job run -d "<what>" -- <cmd>`. Go tests run as `env CGO_ENABLED=0 go test …`.
- **Every new test must fail without its change**, and every guard is pinned on both sides: the case it spares and the ordinary case it must still act on.
- **Never edit generated files by hand:** `core/rpc/methods_gen.go`, `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`).
- **No `rpc.Protocol` bump.** New fields on the wire are optional: an older CLI or daemon behaves as today.
- **Never change a Bash command an agent wrote**, and never match by guess: a job gets a subagent only on one exact match.
- **The caller's text** serves the comparison only: it isn't stored, logged or sent to a worker.
- **CLAUDE.md files:** `internal/cli`, `session`, `core` and `sched` are full. A rule that changes there replaces its old text. New rule text goes to `docs/claude/the-work-queue.md` and `session/claudemod/CLAUDE.md`.
- **`flow/superpowers`:** upstream's wording stays where nothing is specialised, every change is listed in `UPSTREAM.md`, and `SKILL.md` stays under 16,000 characters.
- **Exact texts** the spec or a task fixes are matched to the character.
- **Platform:** `/proc` is read in a `_linux.go` file only, with a stub for the rest. `GOOS=windows` and `GOOS=darwin CGO_ENABLED=0 go build ./...` hold.

## Review Focus

1. **The CLI stops finding Claude's shell** (a new Claude Code, a sandbox): nothing names a wrong agent, and the last line says that loom can't tell. (Tasks 1 and 2)
2. **A daemon restarted since the calls were reported:** its list of calls is empty, so a text equals none: the main conversation, said so, and never an older rule's guess. (Task 1)
3. **A client newer than the daemon** (inside loom an older one is used as it is): no route in the answer gives today's lines, and a flow agent's job still sends no message. (Task 2)
4. **`loom job wait N --for S` on a job that ends at the bound, or that had ended and left the list:** its end and its own exit code, not 75. (Task 3)
5. **A session that runs no Claude, or runs without the mod:** the submission says that no message can come now, and exits 0. (Tasks 1 and 2)

## Order

Task 1's first commit holds the types alone. Tasks 2 and 3 can start from it, each in a checkout of its own; Task 4 needs nothing. They land as 1, 2, 3, 4. Expected conflicts: `internal/cli/job_follow.go` (Tasks 2 and 3) and `docs/claude/the-work-queue.md` (Tasks 1 to 3), where both sides are kept.

---

### Task 1: The daemon finds who submitted a job, and says where its result goes (ADEVT-1924)

**Files:**
- Modify: `sched/job.go` (`Submit`, `Caller`, `NoticeUnwanted`), `core/events.go` (`Reply.Route`), `core/mod_calls.go` (kept calls, the match), `core/queue_ops.go` (`submitJob`, `notifyJob`), `core/queue_chain.go` (`settleChain`, `sendCascadeNotices`), `core/queue_noroom.go` (`tellNoRoom`), `session/subagent/meta.go` (`WorkflowAgent`)
- Docs: `docs/claude/the-work-queue.md` (rules 7, 10, 11, 16 and 20 where they now differ), `session/claudemod/CLAUDE.md`, `core/README.md`, `docs/specs/protocol.md` (generated)
- Test: `core/mod_calls_test.go`, `core/queue_chain_test.go`, `core/queue_notice_test.go`, `sched/job_test.go`, `session/subagent/meta_test.go`

**Interfaces, all committed first (Step 1):**

```go
// sched
type Caller struct {
	Command string `json:"command"` // the Bash command, as Claude gave it to its shell
	AgeMS   int64  `json:"age_ms"`  // how long ago that shell started
}
// Submit gains
Caller     *Caller `json:"caller,omitempty"`      // nil: the CLI found no such shell
NoMessages bool    `json:"no_messages,omitempty"` // the submitter can't be woken by a message: none is ever sent for this job
// Notice gains
NoticeUnwanted Notice = "unwanted" // its submitter takes no messages

// core: where a submission's result goes; "" from an older daemon, or when no message was asked for
type JobRoute string
const (
	RouteAgent   JobRoute = "agent"   // back to the subagent in the view's Agent
	RouteMain    JobRoute = "main"    // to the main conversation, which submitted it
	RouteUnknown JobRoute = "unknown" // to the main conversation, since loom can't tell who did
	RouteNone    JobRoute = "none"    // nowhere: the submitter takes no messages
	RouteNoMod   JobRoute = "no-mod"  // nowhere now: the session's mod isn't connected
)
// Reply gains
Route JobRoute

// session/subagent: whether agentID is one a Claude Code workflow runs:
// <SubagentsDir>/workflows/<run>/agent-<id>.jsonl or .meta.json exists.
func WorkflowAgent(transcriptPath, agentID string) bool
```

- [ ] **Step 1: The types,** with `Submit.Validate` refusing a caller's command over 256 KiB or a negative age, `docs/specs/protocol.md` regenerated, and nothing reading them yet. Run `env CGO_ENABLED=0 go test ./sched ./core/rpc`. Commit `[ADEVT-1924] feat(sched): let a submission say which Bash command it came from`.
- [ ] **Step 2: Write the failing tests for the match,** beside `TestSubmit_TakesItsAgentFromTheOneCallThatMadeIt`, each on the job's `Agent` and the reply's `Route`:
  - an expanded argument (`-- $D/gate.sh`) with an equal text: that agent, `agent`; the main conversation's call: `main`;
  - one call that submits three times through a function: all three;
  - equal texts of two agents running at once: none, `unknown`; one after the other, with the shell's age pointing at either: that one;
  - a text that equals no call while another agent's call holds the same argv: none, `unknown`;
  - an ended call matches a shell that started while it ran, 2 s on either side, and not one that started 3 s after it ended or 3 s before it began;
  - an ended call older than an hour is gone; a full list drops ended calls first, then the oldest;
  - no text: today's comparison, which sees no ended call; found gives `agent` or `main`, else `unknown`.
- [ ] **Step 3: Implement.** `ModCall` marks a call ended instead of deleting it. One function answers who submitted, `submitter(launch string, s sched.Submit, now time.Time) (agent string, route JobRoute, spend *reportedCall)`; a match by text spends no use. `attribution` stays for the comparison without a text and for feedback notes, and skips ended calls. The cap goes to 256.
- [ ] **Step 4: Write the failing tests for agents that take no messages:** a submission with `NoMessages` and one whose matched agent is a workflow's (`WorkflowAgent`, over a transcript folder built on disk) are saved with `Notify` false, `Notice` `unwanted` and the why `the agent that submitted it takes no messages`; the route is `none`; the end, a requeue and the no-room advice send nothing; `notifyJob` refuses with `the agent that submitted job 14 takes no messages`; a record written so and read back by `sched.LoadStore` keeps it. An agent whose files can't be found is a plain subagent. The other side: `LOOM_FLOW_RUN` in `Env` without `NoMessages` still sends (a gate job's owner may ask).
- [ ] **Step 5: Implement.** The route is decided in this order: `none`, `no-mod` (no live mod on the launch's link), then the match. It is empty when no message was asked for and the submitter takes some.
- [ ] **Step 6: Write the failing tests for chains.** Done: job 1 of agent A, then 2 of A: carried; 2 of B, or 2 that sends none: 1 sends its own at its end; released 2 (A) and 3 (B): carried by 2 alone, and `NoticeWhy` names only 2. A failure of 1 (A) that cancels 2 (B), 3 (A) and 4 (B) down one chain: one message to A, from 1, and one to B, from 2, which carries 4. With one agent for all, today's messages, byte for byte.
- [ ] **Step 7: Implement:** a result is carried only by a job it released or cancelled whose message goes to the same owner and agent.
- [ ] **Step 8: Docs.** Rule 10 is rewritten for the match by text (keeping its last half on the path at the hand-over); 7, 11, 16 and 20 get their clause. In `session/claudemod/CLAUDE.md` the sentence that Claude skips the module's hooks in a run a send resumed goes, and `Checked on Claude Code 2.1.355: the hooks run there too.` replaces it.
- [ ] **Step 9: Run** `env CGO_ENABLED=0 go test ./core/... ./sched/... ./session/... ./tools/claudemd/...`, `go vet` on them and both cross builds. Commit `[ADEVT-1924] fix(core): send a job's result to the agent whose Bash command submitted it`, with the chain rule as a commit of its own.

---

### Task 2: The CLI says whose command it is, and who will hear (ADEVT-1924)

**Files:**
- Create: `internal/cli/job_caller_linux.go`, `internal/cli/job_caller_other.go`, `internal/cli/job_caller_linux_test.go`
- Modify: `internal/cli/job.go` (`submission`, `submitJob`, `resultRoute`), `internal/cli/job_follow.go` (`interrupted` and its line), `internal/daemon/connect.go` (`spawn`), `internal/testenv/testenv.go`, `internal/devsandbox/sandbox.go` (`hostLinks`)
- Docs: `USAGE.md` ("Owner and messages", and the `submit` example's output), `internal/cli/README.md`, `internal/cli/CLAUDE.md` (the rule "Let an interrupt end the follower", same length)
- Test: `internal/cli/job_test.go`, `internal/daemon/connect_test.go`, `internal/testenv/testenv_test.go`

**Interfaces:**
- Consumes: Task 1's types.
- Produces:

```go
// bashCaller is the Bash command of Claude's this process runs in, read from
// the shell Claude started for it; nil when there is none to be sure of.
func bashCaller() *sched.Caller
// callerIn is the word after the shell script's own `eval`, unquoted; "" and
// false for a script it can't read to the letter.
func callerIn(script string) (string, bool)
// inFlow reports whether this process descends from a flow run's agent or
// engine: LOOM_FLOW_AGENT or LOOM_FLOW_RUN is set and not empty.
func inFlow() bool
```

- [ ] **Step 1: Write the failing tests for `callerIn`,** on recorded scripts in `testdata/` with the user's paths and names taken out: today's whole preamble, which holds a quoted `'eval'` of its own; with and without ` < /dev/null` after the word; a command with `'"'"'`, a here document, non-ASCII text, leading spaces and trailing newlines. Refused: no `eval`, one inside quotes only (`CLAUDE_CODE_SHELL_PREFIX` wraps the script in one more word), an unclosed quote, an expansion in the word.
- [ ] **Step 2: Implement `callerIn`:** walk the script's top-level words, quotes respected; the command is the word after an unquoted `eval` that follows `&&`.
- [ ] **Step 3: Write the failing tests for `bashCaller`,** over a fake `/proc` root: Claude's shell as parent, grandparent and ten levels up; `CLAUDE_PID` unset, not a number, or no ancestor (a job's child inherits it); a process name with spaces and parentheses in `stat`; the shell's age from its start and `/proc/uptime`.
- [ ] **Step 4: Implement it.** It walks from its own process to the direct child of `CLAUDE_PID` and reads that one's last argument. Any surprise gives nil.
- [ ] **Step 5: Write the failing test that joins both halves:** the real command, run as a process under `sh -c "<preamble> && eval '<command>' && pwd -P"` with `CLAUDE_PID` naming the shell's parent, against a daemon whose calls were reported for two agents. Cases: `$VAR` in the arguments, a function that submits twice, a here document, a background call whose report has ended, and a second shell that runs another agent's text. Assert the job's `Agent` in the daemon's view.
- [ ] **Step 6: `submission`** sets `Caller`, and in a flow `NoMessages` with `Notify` false.
- [ ] **Step 7: Write the failing table test for `submit`'s last line,** with the text of each route:

```
job 16's result comes back to this subagent (ab91bd4): stay in your turn until then, with loom job wait 16 --for 170
job 16's result comes to this session
job 16's result comes to this session's main conversation: loom can't tell which agent submitted it, so a subagent follows it with loom job wait 16 --for 170
no message comes to this agent: follow job 16 before you finish, with loom job wait 16 --for 170
no message can come now: this session's loom mod isn't connected; follow job 16 with loom job wait 16 --for 170
```

  A plain shell and `--no-notify` stay as they are, `--no-notify` inside a flow included. An empty route gives today's two lines. The line is the last on stdout in each case, with a warning, a held job and a job that has already ended too.
- [ ] **Step 8: Implement it.** `submitJob` returns the reply's route beside the ID.
- [ ] **Step 9: The interrupted follower.** Tests: in a flow, and for a view whose notice is `unwanted`, no `NotifyJob` goes out and the line is the one without a message; `wait`'s line ends `to the subagent that submitted it (ab91bd4)`, or `to the main conversation of the session that submitted it`, in place of `to whoever submitted it`. `run`'s lines stay.
- [ ] **Step 10: The daemon a client starts.** A test on the command `spawn` builds: `LOOM_FLOW_AGENT`, `LOOM_FLOW_RUN`, `LOOM_FLOW_PLAN`, `LOOM_JOB`, `LOOM_JOB_CPUS`, `LOOM_LAUNCH` and `LOOM_MOD_SOCKET` are gone, and every other variable is kept, `LOOM_GLOBAL_DIR`, `LOOM_HOME` and `LOOM_TMUX_SOCKET` among them. `testenv` and `devsandbox` clear the two flow marks as they clear `LOOM_JOB`.
- [ ] **Step 11: Docs,** then run `env CGO_ENABLED=0 go test ./internal/... ./tools/claudemd/...`, vet and both cross builds. Commits: `[ADEVT-1924] feat(cli): send the Bash command a job is submitted from`, `[ADEVT-1924] fix(cli): say who will hear of a job, and ask for no message a flow agent can't get`, `[ADEVT-1924] fix(daemon): start the daemon without the client's flow and job variables`.

---

### Task 3: A wait that fits in a turn, and what agents are told (ADEVT-1926)

**Files:**
- Modify: `internal/cli/job_follow.go` (`newJobWaitCmd`, the follower), `internal/cli/job_rejoin.go` (the outage's deadline and silence), `core/queue_notice.go` (the log's part of a message, exported), `session/loom_context_subagent.md`, `session/loom_context_shared.md` (:6, :7), `internal/cli/job_unix_test.go` (a comment)
- Docs: `docs/claude/the-work-queue.md` (the trap "Exit codes outside a job's own"), `USAGE.md` ("Following"), `internal/cli/README.md`, `internal/cli/CLAUDE.md` (`A Bash timeout sends SIGTERM` becomes `A stopped call sends SIGTERM`)
- Test: `internal/cli/job_test.go`, `internal/cli/job_rejoin_test.go`, `internal/cli/loom_context_test.go`, `session/loom_context_test.go`

**Interfaces:**
- Consumes: batch 3's `findJob`, `runAcrossOutages`, `standing` and its last lines; Task 1's types; Task 2's `inFlow` isn't needed.
- Produces: `core.LogEnd(logPath string, tail int) string`, the `Log: … Last 20 lines:` part of a message as it is today, which `composeNotice` uses too.

- [ ] **Step 1: Write the failing tests for `loom job wait 14 --for S`,** each through a real daemon with a bound of one second:
  - queued, held and running: nothing on stdout, exit 75, and on stderr only `loom: job 14 hasn't ended after 1 s: queued (3rd in line). Go on with loom job wait 14 --for 1` (with `standing`'s words for the rest);
  - ended before the bound, before the command, and exactly at the bound: stdout holds `core.LogEnd`, stderr the outcome line, and the exit is the job's own (0, 7, 137, 125 for a lost one), a job whose own code is 75 included;
  - a job that left the list (batch 3's kept result), one with no log, one never issued (125 and its text);
  - `--tail 2` and `--tail 0`;
  - the daemon away at the bound: 75 and `loom: job 14 may still be running: the loom daemon is away. Go on with loom job wait 14 --for 1`; away and back before the bound: no line about it; a bound over ten minutes isn't cut short by `rejoinFor`;
  - an interrupt: 130, 143 or 129, no `NotifyJob`, and the line without a message;
  - refused before anything else, with 125: `--for is "0": it must be whole seconds from 1 to 3600`, the same for ``, `-1`, `1.5`, `2m`, `170s` and `3601`; `--tail is 201: it must be 0–200`; `--tail` alone: `--tail goes with --for: loom job logs 14 --tail 20 prints the end of a log`.
- [ ] **Step 2: Implement.** The time counts from the command's start. It is the same follower with a deadline, no output of its own, and no progress or outage lines. `loom job wait 14` without the flag is unchanged.
- [ ] **Step 3: The help** of `wait` says what `--for` prints and exits with, and that 170 with Bash's `timeout` at 180000 fits a subagent's call. The help of `run` stops calling a Bash timeout an interrupt, as do the two comments (`job_follow.go`, `job_unix_test.go`).
- [ ] **Step 4: The brief.** `session/loom_context_subagent.md` gains, to the character, the section `## Waiting for a job` of the spec. Tests: every subagent's cut has it and the main prompt doesn't; its 170 is below its 180000 ms and equal to `waitCap`; the flags it names exist; the largest brief stays under 10,000 characters.
- [ ] **Step 5: The shared context.** In :6 the clause `, which gets it even after it has finished and so can end its turn` goes. :7 begins `**Or follow it:** in the main conversation, ` and ends: ``An interrupt or stopping its background task ends the follower, never the job: `loom job wait N` follows it again, `loom job cancel N` cancels it. A Bash timeout can move the follower to the background, where it goes on. A subagent waits as its own context says.`` The tests that pin the old sentence move to the new one.
- [ ] **Step 6: Docs,** then run `env CGO_ENABLED=0 go test ./internal/cli ./core ./session/... ./tools/claudemd/...` and vet. Commits: `[ADEVT-1926] feat(cli): wait for a job for a bounded time`, `[ADEVT-1926] fix(session): tell a subagent how to wait for a job`.

---

### Task 4: No dispatch gets a name (ADEVT-1925)

**Files:**
- Modify: `flow/superpowers/skills/subagent-driven-development/SKILL.md` (:170), its `references/fix-loop.md` (:23-29), `references/handling-reports.md`, `references/resuming.md`, `flow/superpowers/agents/sdd-controller.md`, `flow/superpowers/UPSTREAM.md` (items 6 and 9), `flow/plugin/docs/dispatch.md` ("A named agent is a teammate")
- Test: `flow/superpowers_test.go`

- [ ] **Step 1: Write the failing tests:** `TestSuperpowers_NoDispatchIsNamed`: no shipped skill, reference, agent or flow guide holds `task-<N>-impl` or tells a dispatch to take a name, and `SKILL.md`, `sdd-controller.md` and `dispatch.md` each hold the rule. `TestSuperpowers_FixLoopResumesTheLedgersAgent`: `SKILL.md`, `fix-loop.md` and `resuming.md` use one ledger form, `Task <N>: implementer <ID>`, and `fix-loop.md` keeps the fresh implementer as its fallback.
- [ ] **Step 2: The texts.** `SKILL.md`, in place of its two lines (15,980 characters in all):

```
- Give no dispatch a name: with agent teams on, a named agent loses its skills
  and wakes only the main session. Ledger the implementer's agent ID from the
  dispatch result (`Task <N>: implementer <ID>`) — fix-loop rounds 1-3 resume
  this agent.
```

  `fix-loop.md`, rounds 1 to 3:

```
**Rounds 1-3 — resume the original implementer.** Send it the open findings
verbatim with SendMessage, to the agent ID the ledger records. Its context is
intact: it knows the task, the code, and its own choices. If that ID can't be
resumed (the ledger is from another session), dispatch a fresh implementer
carrying the brief path, the report-file path, and the findings — the report
file is the persistent memory either way.
```

  and in rounds 4-5, ``named `task-<N>-impl-r<R>` in the ledger`` becomes ``ledgered as `Task <N>: implementer <ID> (round <R>)` ``. `handling-reports.md`, a paragraph of its own before **NEEDS_CONTEXT**:

```
**Only waiting for a job:** An implementer that reports only that it waits for a job has not reported. Don't review its work, and don't dispatch in its place: its job's message wakes it, and it reports again. If you are a subagent yourself, wait for that job in your own turn, with `loom job wait N --for 170`, again for as long as it says that the job hasn't ended.
```

  `resuming.md`, before "A ledger whose first line names a different plan file": ``A task whose last line is its implementer's ID may not have reported: read its report file and `git log` before you dispatch it again.`` `sdd-controller.md`, after "per that skill's Model Selection": ``Give none of them a name: with agent teams on, a named agent's end never reaches you, and you would sleep until someone messages you.`` `dispatch.md`: ``Give no dispatch a name: a teammate also starts without the skills its definition preloads (`flow:habits` for the developers), and nothing wakes it when a background command of its own ends.``
- [ ] **Step 3: `UPSTREAM.md`** items 6 and 9 say what differs from upstream now, and why.
- [ ] **Step 4: Run** `env CGO_ENABLED=0 go test ./flow/... ./tools/claudemd/...` and `bash flow/lib/test.sh`. Commit `[ADEVT-1925] fix(flow): give no dispatched agent a name`.

---

## After the tasks

The spec's check by hand runs once before the merge, on a sandboxed dev build (the `loom-dev` skill), never on the user's daemon: a teammate, an unnamed subagent and a workflow's agent each wait for a job of five minutes with nothing but the brief and report once, after its end; and a delegated controller runs a plan of two tasks to its end without a message from the main session. The controller of this plan runs it, since a subagent can't stand in for a session. What it finds goes into the closing review's fixes.
