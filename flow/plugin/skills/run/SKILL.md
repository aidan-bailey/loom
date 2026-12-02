---
name: run
description: Start a plan's run with loom's run engine from a fresh session (/clear, then /flow:run <plan>), name where to watch it, and end. The engine drives every story through headless flow agents and gates, asks a headless manager each question it would park on, and shows what only the owner can answer as a card the owner answers from the PWA, the TUI or the CLI. It writes the run's record itself.
argument-hint: <plan path>
disable-model-invocation: true
---

Start the run of the plan at `$ARGUMENTS` with loom's run engine, tell the
owner where to watch it, and end your turn. Nothing waits on a session: the
engine asks `flow:manager` each question it would park on, and a question only
the owner can answer is a card on this session. Start from a fresh session
(`/clear` first), and keep your turns few.

1. Run `loom flow run start $ARGUMENTS`. If it refuses, show its lines and
   stop. (It refuses unless `claude_permission_mode` is `auto` or
   `bypassPermissions`, since its agents run headless; and it refuses a dirty
   tree, a failing doctor or check-plan, and a run here that hasn't ended.) It
   prints `started <run>, job <N>`.
2. Tell the owner, in a few lines and without waiting:
   - the run's id, and that the flow board of this session in the PWA shows it
     (`loom flow run show <run>` shows it in a terminal);
   - that the engine answers what the spec settles, and a question only the
     owner can answer arrives as a card: in the PWA's flow board, as a push,
     and in the TUI on this session with the `A` key; or from a terminal with
     `loom flow run answer <run> --from owner [--key <key>] < answer`;
   - that the daemon resumes a lost engine once per loss, and a card offers
     `resume` (`loom flow run resume <run>`) when the resumed engine is lost
     again before it finishes a step; `loom flow run cancel <run>` ends the run
     and writes its record.
3. When the plan has a `**Part:** N of M` line with N below M, add what comes
   next: when the run has ended, merge this part to main, then start a design
   session for part N+1 from the spec's `## Delivery` section (the Epics
   section of `loom flow path docs/design-session.md`).
4. End your turn. Do not run `loom flow run wait`, answer a question, commit
   anything, or start a developer or verifier in this worktree: the engine
   does all of it, and commits the spec's answers, the plan's edits and the
   record's copy itself. Write nothing to your memory about the run: its
   record, and the doc passes' lessons in the repo, hold what is worth keeping.
