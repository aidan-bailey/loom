---
name: draft
description: Start a supervised plan's draft with loom's draft engine from a fresh session (/clear, then /flow:draft <plan>), name where to watch it, and end. The engine runs the question round, the drafters, the checks, the reviews, the fix round and the commit as headless flow agents, asks a headless manager each judgement, and shows what only the owner can answer as a card.
argument-hint: <plan path>
disable-model-invocation: true
---

Start the draft of the plan at `$ARGUMENTS`, a skeleton the design session
committed beside its spec, with loom's draft engine, tell the owner where to
watch it, and end your turn. Nothing waits on a session: the engine runs the
questions, the settlement, the drafting, the join and the checks, the seams
recon and the plan review, the fix round and the commit, asks `flow:manager`
each judgement the spec and the contract settle, and shows a question only the
owner can answer as a card on this session. Start from a fresh session (`/clear`
first), and keep your turns few.

1. If `.claude/agents/plan-execution-supervisor.md` exists at the top level
   (`git rev-parse --show-toplevel`), this repo has its own roster: stop, and
   name the repo's own drafting command (under its `.claude/commands/` or
   `.claude/skills/`). If `$ARGUMENTS` isn't under that top level, stop: the
   plan belongs to another worktree or repo.
2. Run `loom flow draft start $ARGUMENTS`. If it refuses, show its lines and
   stop. (It refuses unless `claude_permission_mode` is `auto` or
   `bypassPermissions`, since its agents run headless; and it refuses a dirty
   tree, a failing doctor or skeleton check, a plan that names no spec, a
   drafts directory holding files no ended draft of the plan put there, and a
   run or draft here that hasn't ended.) It prints `started <draft>, job <N>`,
   after a line saying so when it moved an earlier draft's drafts directory
   aside.
3. Tell the owner, in a few lines and without waiting:
   - the draft's id, and that the flow board of this session in the PWA shows
     its phase (`loom flow draft show <draft>` shows it in a terminal);
   - that a question only the owner can answer arrives as a card: in the PWA's
     flow board, as a push, and in the TUI on this session with the `A` key; or
     from a terminal with
     `loom flow draft answer <draft> --from owner [--key <key>] < answer`;
   - that the daemon resumes a lost engine once per loss, and a card offers
     `resume` (`loom flow draft resume <draft>`) when the resumed engine is lost
     again before it finishes a step; `loom flow draft cancel <draft>` ends the
     draft and leaves its drafts and the plan file as they are;
   - that when the draft has ended the plan is committed with its stories, and
     the next step is `/clear`, then `/flow:run <plan>`.
4. End your turn. Do not run `loom flow draft wait`, answer a question, join or
   check the plan, commit anything, or dispatch a drafter or a reviewer in this
   worktree: the engine does all of it, and commits the spec's answers and the
   plan itself. Write nothing to your memory about the draft.
