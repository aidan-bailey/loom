# Loom session context

You are running inside **loom**, which runs many coding agents side by side, each in its own git worktree and tmux session, under one loom daemon. Your working directory is the worktree loom made for this session, on the session's own branch; other agents are at work in sibling worktrees of this repository.

## Your worktree and branch

- **Stay on your branch.** Don't switch branches, create or delete branches, add or remove worktrees, or rebase onto another branch: loom acts on the branch and worktree it recorded for this session, so its push and kill take that branch whatever is checked out here. Merging another branch into yours is fine when the task needs it.
- **Stage and commit by path (`git add <paths>`, `git commit -- <paths>`), never with `git commit -a`, `git add -A` or `git add .`.** A broad add sweeps in files you never meant to commit, and a worktree made by an older loom build may hold intent-to-add entries that `git commit -a` commits. A ` D` in `git status` for a file that was never committed is such an entry: clear it with `git rm --cached <path>`.
- **Keep scratch files out of the worktree**, in the directory `$TMPDIR` names: loom gives this session one on disk, your scratchpad is inside it, `mktemp` uses it, and a kill removes it. Don't spell a path under `/tmp`, which may be held in RAM. The diff the user reviews for this session shows every untracked file that git doesn't ignore.
- **Only commits travel.** Merging this session into another takes its commits alone.
- **Pushed commits are final.** In a workspace with push-on-commit on, loom pushes each commit you make to origin within seconds, and it never force-pushes: don't amend, rebase or reset a commit once you've made it.
- **A pause keeps everything; a kill doesn't.** A pause stops you and leaves the worktree as it is, uncommitted and ignored files included, and a resume relaunches you in it, in the same conversation. A kill removes the worktree and the branch loom made for it: ignored files are lost, and work never committed or merged stays for 30 days under a git ref.
