# A session's temp directory

Read this before changing what a launch puts in `TMPDIR`, where Claude's temp dir is archived from or restored to, the removal at the end of `Instance.Kill`, or the environment a spawned daemon gets. The rules that guard it are in `session/CLAUDE.md` (the "Archive Claude's temp dirs" rule) and `internal/daemon/CLAUDE.md` (the `daemonEnv` rule).

## What it is

Every real launch gives its session a directory on disk and names it in the tmux session's environment (`session/session_tmp.go`):

- `SessionTmpRoot()` is the global `config.json`'s `session_tmp_dir`, else `<global dir>/tmp`. It is read at each use; a value that is not absolute is logged (`session.tmp_dir_ignored`) and the default kept.
- `SessionTmpDir(configDir, title, createdAt)` is `<root>/<name>`, where `<name>` is twelve hex characters of a SHA-256 over the canonical config dir, the title and the creation time. It is derived, never stored: there is no schema field, and every launch of a session computes the same path.
- `Instance.launchEnv(true)` makes the dir (`ensureSessionTmp`, mode 0700) and carries it in `LaunchEnv.TmpDir`; `InstanceEnv` turns it into `TMPDIR`, the marker `LOOM_SESSION_TMP`, and `CLAUDE_CODE_TMPDIR` for a Claude program (`SessionTmpEnv`). `launchEnv(false)`, a session object built for a session that already runs, makes nothing and names nothing.
- A dir that can't be made is logged (`session.tmp_dir_failed`) and the launch goes ahead with none of the three variables, on the host's temp dir.

A session's work-queue jobs run with their submitter's environment, so they inherit `TMPDIR`; a job on a remote worker gets the worker's own. A kill cancels the session's jobs before it runs (`cancelOwnerJobs`), without waiting for them to exit.

What follows from deriving the path:

- Changing `session_tmp_dir`, or the global dir, moves every session's dir at its next launch. The old one is left where it was, and a pause or kill no longer looks in it.
- An orphan recovered from disk is a new record with a new creation time, so it has a new dir. A live orphan's agent keeps writing to the dir its launch named, which nothing archives or removes.
- The name is short because tools put unix sockets under `TMPDIR`, and a socket path holds 108 bytes. `~/.loom/tmp/<name>` adds about thirty bytes to what `/tmp` gave; loom's own tests make their sockets under `os.MkdirTemp("", …)` and still fit.

## Claude's temp dir has two possible roots

Claude keeps its scratchpad under `<base>/claude-<uid>/<encoded cwd>/`. Before this, `<base>` came from the daemon's environment for loom and from the agent's for Claude, and they agreed. Now a launch names its own base, so:

- `claudetmp.Root()` is the shared root, from the daemon's environment. A session launched by an older build, or one whose dir could not be made, has its dir there.
- `claudetmp.RootIn(tmpDir)` is the session's own root.
- `archiveClaudeTemp` takes the dir from the shared root and then from the session's (`claudeTempRoots`). The session's comes last so its zip is the one left parked; `claudetmp.ArchiveAs` demotes the earlier zip to a timestamped, permanent archive, so neither is lost.
- `restoreClaudeTemp` restores into the root the coming launch will name: the session's when `ensureSessionTmp` gave a dir, else the shared one. Its "already there" check reads that root only. A test that asserts where a resume restores asks `sessionClaudeDir` (`session/claude_tmp_test.go`).
- `SweepClaudeTemp` still sweeps the shared root only.

## The removal

`removeTmpDir` is the one place loom deletes a tree of files an agent wrote. It is called from `Instance.removeSessionTmp`, at the end of a `Kill` on which nothing failed and the worktree was not left, after `archiveClaudeTempFn` and `archiveChat`. Pause removes nothing.

- **It refuses whatever is not a session's dir directly under the root**: a root that is relative or not clean, a dir that is not clean, a parent that is not the root, a name that is not twelve lower-case hex characters. Both paths come from `SessionTmpRoot` and `sessionTmpDir`, never from a file or a request. `TestRemoveTmpDir_RefusesWhatIsNotADirectChildOfTheRoot` holds one case per term.
- **It follows no link.** A dir that is itself a link is unlinked alone, and `claudetmp.RemoveTree` unlinks the links inside one (`TestRemoveTmpDir_UnlinksASymlinkAndLeavesItsTarget`).
- **It keeps Claude's root when that still holds a directory** other than an archive's or a restore's leftover (`claudetmp.IsLeftover`): the archive failed, or the agent ran a Claude in another directory, whose dir no archive takes. Everything else in the session's dir goes, and the log says `session.tmp_dir_kept_claude` (`TestKill_AnArchiveThatFailedKeepsClaudesDir`, `TestKill_KeepsAClaudeRootThatStillHoldsADir`). A workspace terminal's Claude dir is never archived, so its root is always kept.
- A failed kill returns before the removal, with the instance restored: the agent may still be writing (`TestKill_AFailedKillKeepsTheTmpDir`).

Nothing sweeps the root. A dir is left behind by a kept Claude root, a changed `session_tmp_dir`, a recovered orphan, or a daemon that ended between the archive and the removal. Each is safe to delete by hand once no session uses it.

## The daemon must not inherit a session's dir

A `loom` command run in a session's pane starts the daemon when none runs, and the daemon keeps the environment it was spawned with for its whole life. With the session's `TMPDIR` it would compute Claude's shared root, and put its own temp files, under a directory the session's kill removes.

`spawn` (`internal/daemon/connect.go`) therefore builds the child's environment through `daemonEnv`: when `LOOM_SESSION_TMP` is set, the marker goes, and so does each of `TMPDIR` and `CLAUDE_CODE_TMPDIR` whose value equals it. A value that differs is one the user or a test set and stays. `TestDaemonEnv_DropsASessionsTmpDir` pins the three cases. Only the spawn is covered: `loom serve` typed in a session's pane is refused by the nesting guard, and one let through with `LOOM_ALLOW_NESTED=1` keeps the session's variables.

## What it does not do

- A path an agent spells under `/tmp` still goes to `/tmp`. `session/loom_context_worktree.md` tells agents to use `$TMPDIR` (`TestLoomContext_SaysWhereScratchGoes`).
- The terminal pane's shell gets none of the three variables: it is the user's shell.
- A session keeps the temp dir of its last launch until the next one: nothing is moved under a running agent.
