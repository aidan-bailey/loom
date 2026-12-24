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

- Changing `session_tmp_dir`, or the global dir, moves every session's dir at its next launch. The old one is left where it was, and a pause or kill no longer looks in it: a session running across the change keeps writing under the old root, and its scratchpad stays there, unarchived. Change the setting with no session running (a paused one is fine: its scratchpad is parked in the archive).
- An orphan recovered from disk is a new record with a new creation time, so it has a new dir. Its Claude's files are still under the old one, found by the worktree they are named after: a relaunch moves them in (`adoptClaudeTemp`, from `recoveryLaunch`), and a pause or kill archives them from wherever they lie (`claudeTempRoots`). The rest of the old dir is nobody's and stays.
- The name is short because tools put unix sockets under `TMPDIR`, and a socket path holds 108 bytes. `~/.loom/tmp/<name>` adds about thirty bytes to what `/tmp` gave; loom's own tests make their sockets under `os.MkdirTemp("", …)` and still fit.

## Claude's temp dir has two possible roots

Claude keeps its scratchpad under `<base>/claude-<uid>/<encoded cwd>/`. Before this, `<base>` came from the daemon's environment for loom and from the agent's for Claude, and they agreed. Now a launch names its own base, so:

- `claudetmp.Root()` is the shared root, from the daemon's environment. A session launched by an older build, or one whose dir could not be made, has its dir there.
- `claudetmp.RootIn(tmpDir)` is the session's own root.
- `archiveClaudeTemp` takes the dir from the shared root, then from the root under every other session's temp dir (`sessionClaudeRoots`), then from the session's own (`claudeTempRoots`). A worktree's path is one session's alone, so a dir named after it is that session's wherever it lies (`TestArchiveClaudeTemp_TakesTheDirUnderAnotherSessionsTmpDir`). The session's own comes last so its zip is the one left parked; `claudetmp.ArchiveAs` demotes an earlier zip to a timestamped, permanent archive, so none is lost.
- `restoreClaudeTemp` restores into the root the coming launch will name: the session's when `ensureSessionTmp` gave a dir, else the shared one. Its "already there" check reads that root only. A test that asserts where a resume restores asks `sessionClaudeDir` (`session/claude_tmp_test.go`).
- `SweepClaudeTemp` sweeps the shared root and the root under every session's temp dir, by the same checks, so the Claude files of a session whose record is gone (a reset, a daemon that died mid-kill) are archived a day after they go quiet (`TestSweepClaudeTemp_TakesAGoneSessionsDirFromItsTmpDir`). It archives; it removes no session's temp dir.

## The removal

`removeTmpDir` is the one place loom deletes a tree of files an agent wrote. It is called from `Instance.removeSessionTmp`, at the end of a `Kill` on which nothing failed and the worktree was not left (`TestKill_ATreeItLeavesKeepsTheTmpDir`), after `archiveClaudeTempFn` and `archiveChat`. Pause removes nothing.

- **It refuses whatever is not a session's dir directly under the root**: a root that is relative or not clean, a dir that is not clean, a parent that is not the root, a name that is not twelve lower-case hex characters. Both paths come from `SessionTmpRoot` and `sessionTmpDir`, never from a file or a request. `TestRemoveTmpDir_RefusesWhatIsNotADirectChildOfTheRoot` holds one case per term.
- **It follows no link.** A dir that is itself a link is unlinked alone, and `claudetmp.RemoveTree` unlinks the links inside one (`TestRemoveTmpDir_UnlinksASymlinkAndLeavesItsTarget`).
- **It deletes nothing on the kill's path.** The dir is renamed to a `.loom-trash-` tombstone under the root (`claudetmp.Tombstone`), which takes the session's name away at once, and `removeTmpTrash` deletes the tombstone in a goroutine: the tree can be gigabytes, and a job the kill just cancelled may still be writing to it, which makes a delete fail. A tombstone whose delete failed (`session.tmp_trash_kept`) or was cut short by a stop is removed by the next sweep once it is an hour old (`TestRemoveTmpDir_MovesTheDirAsideAndDeletesItBehind`, `TestSweepClaudeTemp_ReapsOldTmpDirTombstones`). A test that must see the delete swaps `removeTmpTrash` (`inlineTmpTrash`, `tmpTrash`).
- **It keeps Claude's root when that still holds a directory named after a working directory**, which Claude's encoding of an absolute path starts with `-`: the archive failed, or the agent ran a Claude in another directory, whose dir no archive takes. Everything else in the session's dir goes, and the log says `session.tmp_dir_kept_claude` (`TestKill_AnArchiveThatFailedKeepsClaudesDir`, `TestKill_KeepsAClaudeRootThatStillHoldsADir`). The rule is positive on purpose: every Claude keeps directories of its own in that root (`bundled-skills`, `bash-edit-diff`, a `fswatch-probe-…` per file watch), so "any directory" kept the root at nearly every kill (`TestRemoveTmpDir_ClaudesOwnHousekeepingIsNoSessionsDir`).
- A failed kill returns before the removal, with the instance restored: the agent may still be writing (`TestKill_AFailedKillKeepsTheTmpDir`).

Nothing removes a session's dir but its own kill. A dir is left behind by a kept Claude root, a changed `session_tmp_dir`, a recovered orphan's first record, a start that failed before its worktree was made (an empty dir), a daemon that ended between the archive and the removal, and by `loom reset`, which deletes the records and calls no `Kill`. No record names such a dir, and the name alone does not say whose it was, so loom leaves it. Before deleting one by hand, check that no running agent names it in `TMPDIR` and that its `claude-<uid>` holds no directory starting with `-`: that one is a scratchpad no archive has taken yet (the sweep takes it a day after it goes quiet).

## The daemon must not inherit a session's dir

A `loom` command run in a session's pane starts the daemon when none runs, and the daemon keeps the environment it was spawned with for its whole life. With the session's `TMPDIR` it would compute Claude's shared root, and put its own temp files, under a directory the session's kill removes.

`spawn` (`internal/daemon/connect.go`) therefore runs the command `serveCommand` builds, whose environment comes through `daemonEnv`, which also drops the client's own flow and job marks (`clientMarks`): when `LOOM_SESSION_TMP` is set, the marker goes, and so does each of `TMPDIR`, `TMP`, `TEMP`, `TEMPDIR` and `CLAUDE_CODE_TMPDIR` that names the marked dir or a directory beneath it. Beneath matters: `nix develop` entered in a session makes a directory of its own under the session's and points all four at it, and it goes with the session at the kill. A value anywhere else is one the user or a test set and stays. `TestDaemonEnv_DropsASessionsTmpDir` pins each case and `TestServeCommand_DropsASessionsTmpDir` the command. Only the spawn is covered: `loom serve` typed in a session's pane is refused by the nesting guard, and one let through with `LOOM_ALLOW_NESTED=1` keeps the session's variables.

## What it does not do

- A path an agent spells under `/tmp` still goes to `/tmp`. `session/loom_context_worktree.md` tells agents to use `$TMPDIR` (`TestLoomContext_SaysWhereScratchGoes`).
- The terminal pane's shell gets none of the three variables: it is the user's shell.
- A session keeps the temp dir of its last launch until the next one: nothing is moved under a running agent.
- A sandboxed Bash command of Claude's may run with a short `$TMPDIR` of Claude's own under the system default, which Claude's env-vars reference says it substitutes when the override's path is long; an unsandboxed one inherits the launch's. Claude refuses to start (exit 1) on a `claude-<uid>` it does not own, cannot read or finds to be a link, so whatever makes that root for it (`claudetmp.Restore`) makes a real directory of the user's, mode 0700.
- Loom's own tests run under it whenever a session runs them: `t.TempDir()` is `TMPDIR` plus the test's name, so a test that needs a short path (a socket, a Claude dir name under its 200 characters) makes its own with `os.MkdirTemp("", …)` and a two-letter prefix, as `TestSweepClaudeTemp_NeverTakesATruncatedName` does. Run a suite under a 35-byte `TMPDIR` before trusting that it passes inside a session.
- A sync costs what the disk charges. Under a `/tmp` held in RAM an `fsync` is free; under a session's temp dir it is a disk write, so a test that saves through `config.AtomicWriteFile` (two syncs a save) in a loop runs at the disk's sync speed. `internal/flowdraft`'s restart tests did, and went from 16 seconds to a 30-minute timeout; their fake now writes `Save`'s bytes unsynced (`fakeFX.Save`). Give such a fake the encoder, not the durable write, and keep one test on the durable path (`TestSaveLoad_RoundTrips`). The same holds for whatever a session runs: `session_tmp_dir` belongs on the disk that syncs fastest.
