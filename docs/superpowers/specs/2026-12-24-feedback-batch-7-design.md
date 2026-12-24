# Feedback batch 7: a flow run goes on after a failure or a stop

**Status:** proposed 2026-12-24. **Items:** ADEVT-1905 (a failed agent's commits park the retry), ADEVT-1906 (so do its uncommitted files), ADEVT-1907 (a stopped run can't be reopened). **Builds on:** nothing in batches 5 and 6. **Replaces** the first commit of PR #27, which is ported by hand.

## Why

A flow run asks the owner things it could know, and forgets paid work when it is stopped. The figures come from the 97 records of the run engine on this host.

- **1905.** The run takes over an agent's commits only when the agent reports that it is done. After any other end, the retry finds commits that the engine never recorded and parks as `tree-moved`. The owner answers `continue`, and that answer is lost as soon as the retry fails too. `tree-moved` was asked 19 times. 12 of those came right after a failed or blocked agent, and all 12 were answered `continue`.
- **1906.** In 4 of the 12 the agent had also left files uncommitted. `continue` refuses such a tree. The owner has to commit half-done work or throw it away.
- **1907.** `stop` is final. A run stopped in Story 2 of 8 was started again from Story 1: $6.22 and an hour's work done twice. Two of the three runs that were stopped or cancelled were started again that way.

Three faults in the same code would make these fixes unsafe, so they are part of the batch:

- **Someone else's commits can slip in unasked.** When loom commits an answer, a plan edit or generated files, it takes that commit as the run's head, with everything below it. Code that you committed in the meantime then counts as the story's. No gate may have run on it, and a changed plan isn't read again.
- **A cancelled gate run counts as passed.** The result starts at "passed" and looks only for failing steps.
- **A retry that builds nothing can pass as done,** when the only new commits are the ones in which loom records an answer.

## Goals

- A failed or blocked agent's commits and files go to its next attempt without a question, as long as loom can tell that they may be the agent's.
- Anything else on the branch or in the tree is still asked about, and the question names it.
- A stopped or cancelled run goes on from where it ended. Finished steps are neither run nor paid for again.

## Non-goals

- Telling who changed something while an agent was working. Nothing can. The review reads it all.
- An agent that reports done, with commits, and leaves files uncommitted. It parks as today. 3 of the 7 dirty trees had no failed agent before them, and nobody knows who left the files. This goes to the run log.
- Reopening a run that is done, or one whose session was killed. Its state goes with the worktree.
- Starting a run from Story N, or an answer that says "this story is already built". Reopening covers the reported case and knows which stories are done.
- Keeping an ended run's record right when loom dies between ending the run and writing the record. That gap exists today.

## Constraints

- Every decision of the engine comes from saved results, so that a restarted engine takes the same path. Each reading below is saved once, under the name of the step it belongs to.
- A run saved by an older build goes on under this one, and the other way round. No new schema number. The mixed cases are in a table below.
- The engine deletes nothing, commits nobody's files but the generated ones it commits today, and never removes a lock file of git's.
- `internal/cli/CLAUDE.md` and `core/CLAUDE.md` are full. New rules go to `internal/flowcore`, `internal/flowrun`, `internal/flowpipe` and `docs/claude/flow-agent-jobs.md`. The rule in `internal/cli` that lists who may change a run's state gains "or an ended run".

## Two rules for all of it

**1. The run's head moves only over commits that the engine can name.** Those are an agent's, by the times of its jobs (below), and loom's own: the spec, the plan, the run's record and generated files. Before loom makes a commit of its own, it compares the branch with the head it recorded. If anything else came in between, it still commits, but the head stays where it was, and the next look at the tree asks.

**2. The engine looks at the tree before every new step:** before each agent, and before each gate run, which it doesn't do today. For an agent it looks before it writes the brief. A review's brief then names the range that you agreed to with `continue`, and not the one from before.

When the engine takes plan commits over, it reads the stories again, as it does after a manager's edit. A plan that fails its check is asked about.

## ADEVT-1905: the agent's commits

**After every end of a developer, a fixer or a doc writer,** and not only after "done", the engine takes the commits the agent made. It does this once, after the one automatic resume at the turn limit, and before it asks anything.

**Which commits.** An agent that was resumed after a question, a usage limit, an API error or its turn limit has several jobs, each with a start and an end. The engine walks the new commits from the recorded head. A commit made during one of the jobs is the agent's. A spec, plan or record commit of loom's in between is let through. The walk stops at the first other one, and what is left over is asked about as `tree-moved`. When the recorded head is no longer part of the branch, nothing is taken.

| The agent's jobs | What is taken |
|---|---|
| ended, with times | the commits made during them |
| the last one lost, because the host went down | everything since that job's start, since loom has no end time; at most up to the end of the run, when it was cancelled later (see the choice below) |
| none ever started: refused, or cancelled while it waited | nothing; there is nothing of the agent's |
| not known: a report saved by an older build, or a record that is gone | for "done", everything, as today; otherwise nothing: one `tree-moved` question, whose `continue` then holds |

- The times are saved in the agent's own record when it ends, since loom keeps only the last 500 jobs.
- Git's times are whole seconds. Both sides are compared at that precision.

**`continue` holds.** The head that an answer took is applied on every later pass, also when the attempt it was given for has ended.

**The retry is told.** Its brief names the commits of the attempt before it and how that attempt ended. A story's note in the record says the same.

**What counts as built.** "Done with no commits" is judged by the commits that touch more than the spec, the plan and the run's record.

## ADEVT-1906: the agent's files

**After a failed attempt the engine notes what it left:** each changed file with its git state and a hash of its content. A failed attempt is any that leads to another one, "done with no commits" included. Only developers, fixers and doc writers hand files on. A reviewer that leaves a file still parks.

**The next attempt starts over these files,** and only this one:

- Every changed file in the tree must be on the list, with the same content. One strange or changed file parks the run.
- A file that is gone from the tree is fine.
- An attempt that never ran passes the list on to the one after it.
- The list ends when the attempt does. If that one fails too, a new list is made, which holds the old files as well.

**What is never handed on.** The run parks and says why:

- the plan or the spec among the changed files. That is asked about at once, before the manager or you are asked about the failure, because the commit of an answer would take the agent's edit along;
- a conflict, or a merge, rebase, cherry-pick, revert or bisect that isn't finished, even when `git status` shows nothing;
- git's `index.lock`, still there after a few seconds;
- a changed submodule, a repository inside the tree, a pipe, a socket or a device;
- a file changed after the agent's last job ended, by the file's own time;
- more than 200 files, or more than 64 MB.

**The brief of the retry says:** these files are from the attempt before you, and they are yours now. Read them first, keep what is right, undo what is plainly wrong, and commit what you keep. If a change doesn't look like this story's work, leave it and report BLOCKED with its path. It lists up to 50 files.

**The questions name files and commits.** `agent-failed` and `blocked` list what was left. `tree-moved` lists the commits and files that aren't the run's.

**`continue` compares by path.** It means "go on from the tree as it stands", so it accepts any file on the list, also one that you have edited since. It refuses files that aren't on the list, and everything under "never handed on" but the file time. On a lane's question it looks at the lane's worktree. Today it looks at the session's.

**An answer that brings a plan edit** no longer needs a clean tree for the stories to be read again, only a clean plan and spec.

**Limits, written down:** when loom reads the tree late, after a lost engine, a file moved into place keeps its old time and a deleted one has none. Both count as the agent's.

## ADEVT-1907: reopen a run

### A run started by hand

`loom flow run resume RUN` reopens a stopped or cancelled run. It says which question or step the run goes back to, and which commits came in since it ended.

1. **It checks:** the run is named (`resume` alone never reopens, and neither does the daemon's own `--auto`); it is not done; no other run or draft is live in this worktree; the run's last head is still part of the branch (it is saved in the state from now on; for an older run it is the one of the last question or finished story); the shell has a flow root and a permission mode, as for `start`; the caller isn't an agent of a flow.
2. **It forgets the stop:** every answer that is `stop`, with the spec commit and the head saved for it. There can be two, when a hook refused the commit that recorded the first. The list of answers in the record keeps them.
3. **It forgets readings that are out of date:** those from before a manager's attempt that never ended, so that your edits since then aren't taken for the manager's, and those behind a question about what a manager's step left in the tree.
4. **It clears the end, and queues the engine** as `resume` does today. If saving fails, that job is cancelled.

The engine then walks its saved steps, which costs nothing, and arrives where it was:

| The run ended | What happens |
|---|---|
| `stop` at a question | the same question again, with no agent and no manager |
| `stop` at `tree-moved` | the tree is looked at again; when it is right by now, there is no question |
| cancelled while a question was open | the same question |
| cancelled while an agent worked | the agent counts as failed: the manager decides, and the run may go on without you |
| cancelled while gates ran | the gates run again, with no question, once the tree has been looked at |
| cancelled in a manager's step | its question comes to you |

**Commits and edits made since then** are asked about as `tree-moved`, by the two rules above. An agent that went on working after a `stop` in a lane is followed as after any restart, and only the commits from its own jobs are taken.

**The record** is written again at the second end, into the same file, with a line per reopening. Its copy is committed again under a subject of its own ("… again (reopened 1)"), since today's check for the old subject would keep the old record. The commit of a run's own record no longer counts as somebody else's.

**The spec.** `stop` is no longer written into it, for drafts too: it is no design decision, and a later run's manager would read it as one. What older builds wrote stays, and the new answer goes below it.

**The board and the cards** show the run that is live before a newer one that has ended. When a later run of the same plan exists, `resume` says so and goes on.

**Who may.** Anyone who may start, answer and cancel such a run today, a session's agent included. The record names the session.

### A pipeline's run

The owner reopens it: with the word `reopen` on the ended card, beside `done`, on the TUI and the phone, or with `loom flow reopen PLAN`. Like the other gates, the command refuses inside a session. `loom flow run resume` on such a run names it.

- Only a pipeline that ended with its run stopped or cancelled takes it. One that ended in its draft, or that you cancelled at a gate, stays ended.
- The daemon checks what `resume` checks, and that no other pipeline is live in the worktree. It writes the flow copy again, sets the record back to running, saves it, and only then resumes the run. While it does, no look may remove the copy.
- If the daemon dies in between, the next look ends the record again, and `reopen` works again.
- After `done` the card is gone. The command still works.
- It doesn't pause the design session, as `start` doesn't.

### The words

- The text of `stop` says that the run can be reopened, and how. So do the end notice and `loom flow run cancel`.
- `resume` on a run that is done says that there is nothing to reopen.

## A cancelled gate run

It is no result. The engine starts the gates again under the next name. A cancelled result that an older build has already saved as passed stays as it is.

## Mixed builds

| | Older build, then this one | This one, then an older build |
|---|---|---|
| Commits | one `tree-moved`, then `continue` holds | parks as today, or takes in what lies below loom's own commits, as today |
| Files | parks as today; `continue` needs a clean tree | the same |
| Reopening | works; commits made since the stop are asked about | the run is an ordinary running one; the second record is not written, and the first stays |
| Gates | a saved "passed" stays | a cancelled run reads as passed, as today |

## Approaches considered

**Commits.** (a) *Take them by the job's time* (chosen). (b) *Take whatever is there,* as PR #27 does: some 60 lines less, but your commits made while an engine was lost become the story's without a word. (c) *Skip the tree check for a retry:* it would never see a stranger's commit.

**Files.** (a) *Hand them to the retry* (chosen). (b) *The engine commits them:* hooks refuse half-done work, and a workspace that pushes on commit would publish it. (c) *A new answer word that commits them:* the owner still answers a second question each time.

**Reopening.** (a) *Go on with the saved run* (chosen). (b) *Start from Story N:* the user has to know which stories are done, and the last review would miss them. (c) *Accept "already built" as an answer:* helps stories built by hand, but each one still costs a developer's run.

## Choices for the owner

1. **Pipelines too?** Proposed: yes. Supervised plans run as pipelines, so without it the feature misses its main use. It costs changes in two more packages and a word on the ended card. No pipeline run was stopped so far.
2. **After the host went down,** loom can't tell when the agent ended. Proposed: what is on the branch and in the tree when the engine comes back counts as the agent's, and the question and the brief say that the end is unknown. The engine comes back with the daemon, so this is about what you do in that worktree between the crash and loom's next start. The other way leaves you to clear the tree by hand after every such crash: 2 of the 4 cases with files were one.
3. **A copy of the files before the retry?** Proposed: no. The retry may undo what is plainly wrong, and an edit of yours made while the agent worked could be among it. A copy costs about 60 lines, and puts large untracked files into the repository. In the recorded cases I saw no sign of an edit of yours.

## Tests

- **The two rules:** your commit, and separately your uncommitted edit, below each of loom's four commits, before gates, before gates that run again after a cancel, before a review and before the final one, with `accept` at the final gates; the review's brief then names your commit; a plan commit that moves the stories' lines, and one that fails the check.
- **Commits:** a developer, a fixer, the final fixer, a doc writer and a laned developer, each failed and BLOCKED after commits; a junior passed on to the next tier; the turn limit; `continue` across a retry; a commit before the start, after the end, between two jobs and in the first second; a spec commit between two jobs; a rewritten branch; a lost job, a refused one, a refused resume after commits, one cancelled in the queue, one with no time; an agent that is done, with your commit after its end.
- **Built or not:** a developer done with only recording commits; one done after its predecessor's commits.
- **Files:** the retry of each writing role; one strange file, one changed; the plan or the spec among them, with an answer to record; each line of "never handed on"; a reviewer that left a file; a developer that is done and leaves files; an attempt that never ran in between; the list used once; the same brief as today when nothing was left; `continue` for the session and for a lane, with a listed file edited since; names with a newline and names that aren't UTF-8.
- **Reopening:** each question that takes `stop`: stop, reopen, the same question, no new agent, gate or manager; then `retry` to the end. Each row of the table; two stops in one run; each refusal; the answer in the spec and the head after it; a commit made since the stop, with an owner's answer in a run with a spec, on top of an agent that ended done after the stop, and in a run cancelled after the host went down; a run whose finished stories were reset away; an agent whose jobs have left the list; the record written once more, and a crash after its commit; a failed save.
- **Pipelines:** only the two outcomes; the copy is there before the engine starts, and no look removes it; a crash at each save; the word on both cards.
- **The gate:** a cancelled run is no pass, at the reader and through a run.
- **A restart at every save** for each new step, alone and in a pair of lanes. States from an older build for each row of the mixed table.
- **By hand, once, in a sandbox:** a real run whose developer is cancelled after a commit with a file left over, stopped, reopened and finished.

## Order

1. The cancelled gate run, a commit of its own.
2. The two rules, then 1905.
3. 1906.
4. 1907 for runs started by hand, then for pipelines.

## Left to the builder

Names of fields, memos and functions; where the walk over the commits lives; the exact texts; how the draft engine, which shares the agent step but checks no head, is kept as it is. A look at the tree that is asked for before the gates and again before the agent that follows costs one `git status` each.
