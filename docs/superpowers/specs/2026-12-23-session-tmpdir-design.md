# A temp directory of its own for every session

Approved by the owner on 2026-12-23, in the session "resource utilisation".

## Why

On 2026-12-23 fresco's job queue stood still on memory: 62 jobs queued, waits of 3 to 7 hours, half the cores idle. One cause was `/tmp`, a 16 GB tmpfs holding 8.3 GB of the sessions' scratch (copies of a repository, Node and Playwright caches, `nix-shell.*` dirs, Claude's own temp dirs), with the zram swap behind it full. Nothing cleans it: 4,492 of its 10,500 entries were more than a day old.

The sessions use `/tmp` because nothing offers them anything else. Loom's context tells each one to keep scratch "in your scratchpad or a temp directory"; Claude's scratchpad is `/tmp/claude-<uid>/…`, `TMPDIR` is unset in a session's pane, and nothing says that `/tmp` is RAM.

## Goals

- A session's scratch lands on disk without the session doing anything: what `mktemp`, Node, nix-shell, Playwright and Claude Code choose by default.
- A session's jobs use the same directory.
- A killed session's scratch is removed with it.
- The context names the directory, so an agent that spells a path spells that one.

## Non-goals

- Moving what is in `/tmp` today, or a running session's scratch: the change takes effect at a session's next launch.
- Catching a path an agent types as a literal `/tmp/…`. Only the context's wording reaches those.
- A quota, or a report of each session's use.
- A sweep of directories whose session is gone without a kill (a daemon that died mid-kill, a record deleted by hand). A follow-up.
- The terminal pane's shells, which the TUI starts.

## Anti-goals

- A scratchpad lost. Claude's temp dir is archived exactly as today before anything is removed.
- A launch that fails because the directory can't be made.
- A removal that can reach anything but a session's own directory.

## Approaches

1. **A directory per session, owned by loom (chosen).** Loom makes it, puts it in the launch environment, and removes it at the kill. Scratch is on disk, and it ends with its session.
2. **One disk directory for every session** (`TMPDIR=<one dir>`). Simpler, but leftovers pile up on disk as they do in RAM today, and nothing says whose they are.
3. **Put `/tmp` on disk in the host's configuration.** One line and no loom change, but it helps only that host, needs a reboot, and cleans nothing. Still worth doing on fresco; it is not this change.
4. **A private `/tmp` mount for each session's pane**, which would also catch literal `/tmp/…` paths. Rejected: a session's jobs run under the daemon, outside the mount, and could not read the scripts the session wrote.

## Design

**The directory.** `<root>/<name>/`, mode 0700.

- `<root>` is `<global dir>/tmp` (`~/.loom/tmp`), or the global `config.json`'s `session_tmp_dir` when set: an absolute path or one opening with `~`, read at each launch as `claude_tmp_archive_dir` is. A value that can't be used is logged and the default kept.
- `<name>` is short and derived from the session's identity (its workspace's config dir, its title and its creation time), so a relaunch, a pause and a resume all find the same directory, and two sessions never share one. Keep the whole path short: tools put sockets under `TMPDIR`, and a socket path holds 108 bytes.

**The launch.** Every real launch (a start, a restart, a crash restart, a resume that relaunches) makes the directory if it is missing and adds to the tmux session's environment:

- `TMPDIR=<dir>` for every program;
- `CLAUDE_CODE_TMPDIR=<dir>` for a Claude program.

A workspace terminal gets one too. When the directory can't be made, the launch goes ahead without either variable, as today, and the failure is logged.

**The daemon's own environment** (found while planning). A `loom` command run in a session's pane starts the daemon when none runs, and the daemon keeps the environment it was spawned with for its whole life. So the launch also sets a marker, `LOOM_SESSION_TMP=<dir>`, and the spawn drops the marker and each of `TMPDIR` and `CLAUDE_CODE_TMPDIR` that equals it: a daemon never carries a session's temp directory, which a kill would remove under it.

**Jobs.** Nothing to build: a job runs with its submitter's environment (`spec.json`), so it inherits the session's `TMPDIR`; a job on a remote worker gets the worker's own. A kill cancels the session's jobs (`cancelOwnerJobs`), so none outlives the directory.

**Claude's temp dir.** With `CLAUDE_CODE_TMPDIR` set, Claude's root for that session is `<dir>/claude-<uid>`, no longer the one `claudetmp.Root()` computes from the daemon's environment.

- Pause and Kill archive the session's Claude dir from its own root and from the shared root, whichever hold one (a session launched before this change has it in the shared root).
- Resume restores into the root its launch will use.
- The orphan sweep of the shared root is unchanged.
- A session relaunched without a pause keeps its old dir in the shared root until its next pause or kill archives it; nothing is moved under a running agent.

**Kill.** Once a kill has succeeded and the scratchpad and chat archives have run, loom removes the session's directory. If the scratchpad archive failed, Claude's dir is still there: loom removes everything else in the directory, leaves that, and logs it. Pause keeps the directory.

The removal's path is built from the session's identity and the root, never read from a file, and it refuses anything that is not a direct child of the root.

**The context.** `session/loom_context_worktree.md` says where scratch goes: the directory `$TMPDIR` names, which loom gives the session on disk and removes when the session is killed, with the scratchpad inside it, and not a path spelled under `/tmp`, which may be held in RAM.

**Docs.** `USAGE.md` (the setting, and where scratch lives), `session/README.md`, `config/README.md`, `docs/ARCHITECTURE.md` (the `tmp/` row and the two variables), and a rule in `session/CLAUDE.md` for the removal and the launch environment.

## Left to the builder

- The exact form of `<name>` and where the helper lives.
- Whether the directory is made in `launchEnv` or `launchCommand`; every launch must pass through it once.
- How the archive and restore functions take a session's root (a parameter, or a list of roots).
- The tests: both sides of each guard (a Claude and a non-Claude program, a directory that can't be made, a kill that failed, an archive that failed), and the removal's refusal of a path outside the root.

## What it does not fix

About 2.7 GB of the 8.3 GB was tool-chosen and moves with the variables. The rest was paths the agents typed as `/tmp/…`, which move only as far as the context's wording persuades them. The claims a job passes with `--mem`, the waiter jobs and the queue's order are separate work.
