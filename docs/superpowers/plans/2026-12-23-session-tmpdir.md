# A Temp Directory per Session: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every session loom launches gets a disk-backed directory as its `TMPDIR` (and `CLAUDE_CODE_TMPDIR` for Claude), which loom removes when the session is killed.

**Architecture:** A new file `session/session_tmp.go` names, makes and removes the directory from the session's identity. `launchEnv` makes it at each real launch and `InstanceEnv` turns it into tmux session environment. The Claude temp-dir archive learns a second root, the session's own, and `Kill` removes the directory after the archives. The daemon's spawn drops a session's temp variables so a daemon started from a session's pane doesn't freeze them.

**Tech Stack:** Go, testify, the existing `session`, `session/claudetmp`, `config` and `internal/daemon` packages.

**Spec:** `docs/superpowers/specs/2026-12-23-session-tmpdir-design.md`

**Execution:** Native (inline), chosen by the owner; no pause between tasks.

## Global Constraints

- The directory is `<root>/<name>/`, mode 0700; `<root>` is `<global dir>/tmp`, or the global `config.json`'s `session_tmp_dir` (absolute, or opening with `~`), read at each launch. A value that can't be used is logged and the default kept.
- `<name>` is 12 lowercase hex characters derived from the workspace's canonical config dir, the title and the creation time. No `InstanceData` field is added: no schema change.
- `TMPDIR` for every program; `CLAUDE_CODE_TMPDIR` only for a Claude program (`IsClaudeProgram`).
- A directory that can't be made never fails a launch: the launch goes ahead without the variables, and a warning is logged.
- Every launch's environment still goes through `Instance.launchCommand` and `InstanceEnv`; `CLAUDE_CONFIG_DIR` stays the last entry.
- Claude's temp dirs are archived, never deleted. The removal's path is built from the session's identity, never read from a file, and anything that is not a direct child of the root is refused.
- No test touches the real `~/.loom` (`testenv.IsolateLoomDirs` is already in each package's `TestMain`). Builds and tests go through `loom job`. Commit by path, one commit per task, conventional commits.

## Review Focus

1. **A daemon started from a session's pane** (`loom job submit` when no daemon runs) inherits that session's `TMPDIR`, freezes it for its whole life, and loses its temp dir when that session is killed. Expected: the daemon never carries a session's temp variables. Test: `TestDaemonEnv_DropsASessionsTmpDir` (Task 1).
2. **A session launched before this change and killed after it** has its Claude dir in the shared root. Expected: it is archived as before. Test: `TestArchiveClaudeTemp_TakesBothRoots` (Task 2).
3. **A Claude run in another directory** (a `claude -p` an agent starts in a subfolder) leaves a second dir under the session's Claude root that `Locate` never names. Expected: the kill keeps Claude's root and removes the rest. Test: `TestKill_KeepsAClaudeRootThatStillHoldsADir` (Task 2).
4. **A read-only tree in the directory** (a Go module cache) refuses a plain `RemoveAll`. Expected: the kill still removes it. Test: `TestRemoveTmpDir_RemovesAReadOnlyTree` (Task 2).
5. **A path too long for a socket.** Tools put sockets under `TMPDIR`, and a socket path holds 108 bytes. Expected: the name stays 12 characters. Test: `TestSessionTmpDir_IsStableAndPerSession` asserts the name's shape (Task 1).

---

### Task 1: The directory and the launch environment

**Files:**
- Create: `session/session_tmp.go`, `session/session_tmp_test.go`
- Modify: `config/settings.go` (beside `ClaudeTmpArchiveDir`, and `ClaudeTmpArchiveRoot`), `config/settings_test.go` or the file that tests `ClaudeTmpArchiveRoot`
- Modify: `session/agent_restart.go` (`LaunchEnv`, `InstanceEnv`), `session/agent_restart_test.go`
- Modify: `session/instance.go` (`launchEnv`), `session/account_env_test.go`
- Modify: `internal/daemon/connect.go` (`spawn`), `internal/daemon/connect_test.go`

**Interfaces (produced):**

```go
// config
SessionTmpDir string `json:"session_tmp_dir,omitempty"`   // Settings field
func (s Settings) SessionTmpRoot() (string, error)        // "" when unset; as ClaudeTmpArchiveRoot

// session
const EnvSessionTmp = "LOOM_SESSION_TMP"
func SessionTmpRoot() string                                           // the setting, else <global dir>/tmp; "" when the global dir can't be found
func SessionTmpDir(configDir, title string, createdAt time.Time) string // <root>/<name>; "" when there is no root
func SessionTmpEnv(dir, program string) []string                       // nil for ""
func (i *Instance) sessionTmpDir() string                              // SessionTmpDir of i's identity, makes nothing
func (i *Instance) ensureSessionTmp() string                           // makes it (0700); "" and a warning when it can't
// LaunchEnv gains: TmpDir string

// internal/daemon
func daemonEnv(env []string) []string
```

`<name>` is the first 12 hex characters of the SHA-256 of `canonicalPath(configDir)`, a NUL, the title, a NUL and `createdAt.UnixNano()` in decimal.

`SessionTmpEnv` returns `TMPDIR=<dir>` and `LOOM_SESSION_TMP=<dir>`, then `CLAUDE_CODE_TMPDIR=<dir>` for a Claude program. `InstanceEnv` appends it before `ClaudeConfigDirEnv`.

`launchEnv(launching)` sets `env.TmpDir = i.ensureSessionTmp()` only when `launching`.

`daemonEnv` drops `LOOM_SESSION_TMP`, and each of `TMPDIR` and `CLAUDE_CODE_TMPDIR` whose value equals it; without the marker it returns `env` unchanged. `spawn` sets `cmd.Env = daemonEnv(os.Environ())`.

- [ ] **Step 1: Write the failing tests**

`config`: `TestSettings_SessionTmpRoot`: unset gives `""` and no error; `~/x` expands under the home dir; `rel/x` is an error.

`session/session_tmp_test.go`:
- `TestSessionTmpDir_IsStableAndPerSession`: the same identity gives the same path twice; a different title, creation time or config dir each gives another; `filepath.Dir(dir) == SessionTmpRoot()`; the base matches `^[0-9a-f]{12}$`; two spellings of one config dir (a symlink to it) give the same path.
- `TestSessionTmpRoot_FollowsTheSetting`: the default is `<LOOM_GLOBAL_DIR>/tmp`; with `session_tmp_dir` written to the global `config.json`, that directory; with a relative value, the default.
- `TestSessionTmpEnv`: `""` gives nil; `"aider"` gives `TMPDIR=/d` and `LOOM_SESSION_TMP=/d` only; `"claude --model opus"` adds `CLAUDE_CODE_TMPDIR=/d`.

`session/agent_restart_test.go`: `TestInstanceEnv_TheTmpDirComesBeforeTheConfigDir`: `InstanceEnv(LaunchEnv{Program: "claude", TmpDir: "/d", ClaudeConfigDir: "/acct"})` ends with `CLAUDE_CONFIG_DIR=/acct` and contains the three variables; `InstanceEnv(LaunchEnv{Program: "aider", TmpDir: "/d"})` equals `[]string{"TMPDIR=/d", "LOOM_SESSION_TMP=/d"}`.

`session/account_env_test.go`:
- `TestLaunchEnv_MakesTheTmpDirOnlyWhenLaunching`: `launchEnv(false)` leaves `TmpDir` empty and makes nothing; `launchEnv(true)` gives `SessionTmpDir(i.ConfigDir, i.Title, i.CreatedAt)`, which exists with mode 0700.
- `TestLaunchEnv_ATmpDirThatCannotBeMadeDoesNotBlockTheLaunch`: with `session_tmp_dir` naming a path below a regular file, `launchEnv(true)` returns no error and an empty `TmpDir`.
- `TestStart_LaunchesWithItsTmpDir`: on the fixture `TestStart_…` tests of that file use, `inst.TmuxSession().Env()` contains `TMPDIR=` + the session's dir.

`internal/daemon/connect_test.go`: `TestDaemonEnv_DropsASessionsTmpDir`: `{PATH=/bin, LOOM_SESSION_TMP=/d, TMPDIR=/d, CLAUDE_CODE_TMPDIR=/d}` gives `{PATH=/bin}`; with `TMPDIR=/mine` beside the marker, `TMPDIR=/mine` stays; with no marker the input comes back unchanged.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "tmpdir task 1 red" -- env CGO_ENABLED=0 go test ./config/ ./session/ ./internal/daemon/ -run 'SessionTmp|InstanceEnv|LaunchEnv_|Start_LaunchesWithItsTmpDir|DaemonEnv'`
Expected: build failures naming the missing symbols.

- [ ] **Step 3: Implement** the interfaces above. `SessionTmpRoot` rate-limits its warning as `configuredArchiveRoot` does (`log.NewEvery(time.Minute)`), under `log.For("session")`, message `session.tmp_dir_ignored`. `ensureSessionTmp` uses `os.MkdirAll(dir, 0o700)` and logs `session.tmp_dir_failed` with the title and the error.

- [ ] **Step 4: Run the packages' tests**

Run: `loom job run -d "tmpdir task 1 green" -- env CGO_ENABLED=0 go test ./config/... ./session/... ./internal/daemon/...`
Expected: PASS. `TestInstanceEnv_NonClaudeIsEmpty` and `TestInstanceEnv_ClaudeConfigDirComesLast` pass unchanged.

- [ ] **Step 5: Commit** `feat(session,config,daemon): give every launch a temp directory of its own`

### Task 2: Claude's temp dir, and the removal at a kill

**Files:**
- Modify: `session/claudetmp/locate.go` (`Root`), `session/claudetmp/archive.go` (`removeTree`), their tests
- Modify: `session/claude_tmp.go` (`archiveClaudeTemp`, `restoreClaudeTemp`), `session/claude_tmp_test.go`, `session/kill_lock_test.go` (the `archiveClaudeTempFn` stubs)
- Modify: `session/session_tmp.go`, `session/session_tmp_test.go`
- Modify: `session/instance.go` (`Kill`, `Pause`, both resume sites)

**Interfaces:**

Consumes Task 1's `sessionTmpDir`, `ensureSessionTmp`, `SessionTmpRoot`.

```go
// claudetmp
func RootIn(base string) (string, bool) // <base>/claude-<uid>, symlinks resolved, and whether it is a directory; Root() becomes RootIn of its chosen base
func RemoveTree(dir string) error       // removeTree, exported

// session
func archiveClaudeTemp(configDir, worktreePath, tmpDir, reason string)  // archiveClaudeTempFn has the same signature
func restoreClaudeTemp(configDir, worktreePath, tmpDir string) error
func removeTmpDir(root, dir string) (keptClaude bool, err error)
func (i *Instance) removeSessionTmp()
```

- `archiveClaudeTemp` archives the worktree's dir from the shared root (`claudetmp.Root()`) and then from `claudetmp.RootIn(tmpDir)` when `tmpDir` is set and that root differs, so the session's live dir is the one left parked.
- `restoreClaudeTemp` restores into `filepath.Join(tmpDir, "claude-<uid>")` when `tmpDir` is set, else into the shared root as today; its "already there" check reads that same root.
- `removeTmpDir` refuses (error, nothing removed) unless `root` is absolute and clean, `filepath.Dir(dir) == root` and the base matches `^[0-9a-f]{12}$`. It never follows a link: a `dir` that is a symlink is unlinked alone. When `<dir>/claude-<uid>` holds a directory whose name does not start with `.loom-trash-` or `.loom-restore-`, it removes every other entry of `dir`, keeps that root and answers `keptClaude`; otherwise it removes `dir` whole. Removal uses `claudetmp.RemoveTree`.
- `removeSessionTmp` calls `removeTmpDir(SessionTmpRoot(), i.sessionTmpDir())`, does nothing when there is no root or no directory, and logs `session.tmp_dir_removed`, `session.tmp_dir_kept_claude` or `session.tmp_dir_remove_failed`. It returns nothing: a kill that got this far is done.
- `Kill` passes `i.sessionTmpDir()` to the archive and calls `i.removeSessionTmp()` after `archiveChat`, for every instance (a workspace terminal too), and only on the path where nothing failed and the tree was not left. `Pause` passes `i.sessionTmpDir()` and removes nothing. Both resume sites pass `i.ensureSessionTmp()`.

- [ ] **Step 1: Write the failing tests**

`session/claudetmp`: `TestRootIn`: a base with no `claude-<uid>` answers the unresolved path and false; with one, the resolved path and true; `Root()` still follows `CLAUDE_CODE_TMPDIR`.

`session/session_tmp_test.go`:
- `TestRemoveTmpDir_RefusesWhatIsNotADirectChildOfTheRoot`: `dir == root`, a dir two levels down, a dir beside the root, a base that is not 12 hex characters and a relative root each return an error and leave a marker file in place.
- `TestRemoveTmpDir_UnlinksASymlinkAndLeavesItsTarget`.
- `TestRemoveTmpDir_RemovesAReadOnlyTree`: a subdirectory of mode 0500 holding a file.
- `TestRemoveTmpDir_KeepsAClaudeRootThatStillHoldsADir`: `claude-<uid>/x/` and a scratch file; after it, the scratch file is gone, `claude-<uid>/x/` is there and `keptClaude` is true. With only `claude-<uid>/.loom-trash-1/`, the whole dir goes.

`session/claude_tmp_test.go`, on the fixtures `TestKill_ArchivesClaudeTemp` and `TestPause_ArchivesClaudeTempAndResumeRestoresIt` use:
- `TestArchiveClaudeTemp_TakesBothRoots`: a dir for the worktree in the shared root and one in the session's root; after `archiveClaudeTemp`, neither is there, a zip is parked, and its manifest's content is the session root's.
- `TestRestoreClaudeTemp_RestoresIntoTheSessionsRoot`: with `tmpDir` set, the dir comes back under `<tmpDir>/claude-<uid>/` and the shared root holds none; with `""`, under the shared root.
- `TestKill_RemovesTheSessionsTmpDir`: a started session whose tmp dir holds a scratch file and its Claude dir; after `Kill`, the zip exists and the tmp dir does not.
- `TestKill_KeepsAClaudeRootThatStillHoldsADir`: the same with a second dir under Claude's root that names another cwd; after `Kill` that dir is there and the scratch file is not.
- `TestKill_AFailedKillKeepsTheTmpDir`: on the fixture of `TestKill_AnUnconfirmedSessionKeepsTheInstanceAndTheTempDir`, the tmp dir and its scratch file stay.
- `TestKill_AnArchiveThatFailedKeepsClaudesDir`: `claude_tmp_archive_dir` naming a missing directory; after `Kill`, the session's Claude dir is in place and the scratch file is gone.
- `TestPause_KeepsTheSessionsTmpDir`: after `Pause` the scratch file is there and the Claude dir is parked; after `Resume`, the Claude dir is back under the session's root.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "tmpdir task 2 red" -- env CGO_ENABLED=0 go test ./session/... -run 'RootIn|RemoveTmpDir|ArchiveClaudeTemp_|RestoreClaudeTemp_|Kill_|Pause_'`
Expected: build failures naming the missing symbols.

- [ ] **Step 3: Implement** the interfaces above, and update the three `archiveClaudeTempFn` stubs to the new signature.

- [ ] **Step 4: Run the package's tests**

Run: `loom job run -d "tmpdir task 2 green" -- env CGO_ENABLED=0 go test ./session/... ./core/...`
Expected: PASS.

- [ ] **Step 5: Commit** `feat(session): archive from a session's own temp root and remove it at a kill`

### Task 3: The context, the docs and the final gates

**Files:**
- Modify: `session/loom_context_worktree.md`, `session/loom_context_test.go`
- Modify: `USAGE.md` (the settings table and the Claude temp-dir section), `session/README.md`, `config/README.md`, `docs/ARCHITECTURE.md` (the persistent-state table and the launch environment)
- Create: `docs/claude/session-temp-dirs.md`; modify `docs/claude/INDEX.md`
- Modify: `session/CLAUDE.md`, `internal/daemon/CLAUDE.md`

The context's scratch line becomes exactly:

> - **Keep scratch files out of the worktree**, in the directory `$TMPDIR` names: loom gives this session one on disk, your scratchpad is inside it, `mktemp` uses it, and a kill removes it. Don't spell a path under `/tmp`, which may be held in RAM. The diff the user reviews for this session shows every untracked file that git doesn't ignore.

`session/CLAUDE.md` is at its 20,000-byte budget, so its rule goes into the existing "Archive Claude's temp dirs" rule, shortened to fit, with the detail in the new guide: what `removeTmpDir` refuses, why Claude's root is kept, the daemon-spawn trap and the two roots. `internal/daemon/CLAUDE.md` gains one rule: `spawn` builds the daemon's environment through `daemonEnv`, **Enforced** by `TestDaemonEnv_DropsASessionsTmpDir`.

- [ ] **Step 1: Write the failing test** `TestLoomContext_SaysWhereScratchGoes`: the written context contains "in the directory `$TMPDIR` names" and "Don't spell a path under `/tmp`", and no longer contains "in your scratchpad or a temp directory".
- [ ] **Step 2: Run it to see it fail**, then change the context file and run it green: `loom job run -d "tmpdir context" -- env CGO_ENABLED=0 go test ./session/ -run LoomContext`
- [ ] **Step 3: Write the docs and the rules.** Check the budgets' headroom with `loom job run -d "claudemd" -- go run ./tools/claudemd -v`.
- [ ] **Step 4: Final gates**, each through `loom job`:
  - `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` prints nothing (run directly: it compiles nothing);
  - `CGO_ENABLED=0 go vet ./...`;
  - `GOOS=windows CGO_ENABLED=0 go build ./...` and the same for `darwin`;
  - `CGO_ENABLED=0 go test -timeout 30m ./...`;
  - `go test -tags e2e ./e2e/...` (a launch and a kill changed).
- [ ] **Step 5: Commit** `docs(session,daemon): say where a session's scratch goes`
