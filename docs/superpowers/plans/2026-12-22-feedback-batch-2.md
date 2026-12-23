# Feedback batch 2 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A kill never deletes work without keeping it, one command lands a session, and the issue watcher acts on origin's repository or not at all.

**Architecture:** The kill's safety net is a new file in `session/git` that puts work under `refs/loom/killed/` before `Instance.Kill` cleans up, plus a marker that keeps a left tree from being auto-deleted. The watcher asks gh for its default repository on every poll, compares it with origin, passes `-R` on every call and records the repository in `watch.json`. `loom session land` is a CLI client of the existing `Core.Land`.

**Tech Stack:** Go per `go.mod` (testify, cobra), git 2.55 and gh 2.102 as subprocesses, Python 3 standard library in `flow/lib`, React and TypeScript in `internal/web/ui` (vitest).

**Spec:** `docs/superpowers/specs/2026-12-22-feedback-batch-2-design.md`

## Global Constraints

- **Commit messages** start with the sub-item's ID in brackets, then a conventional subject: `[ADEVT-1902] fix(core): …`. End each with a `Co-Authored-By:` line naming the model that wrote it, `<noreply@anthropic.com>`.
- **Commit by path** (`git add <paths>`, `git commit -- <paths>`), never `-a`, `git add -A` or `.`. Never amend, rebase, reset or stash. Stay on the branch.
- **Never run loom** (`./loom`, `go run .`, `loom serve`), and never touch the shared tmux server. Tests that need tmux use a private server. Scratch files stay outside the worktree.
- **Everything that compiles or runs tests goes through the queue:** `loom job run -d "<what>" -- <cmd>` (exit 125 is loom's own, not the command's). Go tests run as `env CGO_ENABLED=0 go test …`.
- **Every new test must fail without its change**, and every guard is pinned on both sides: the case it spares and the ordinary case it must still act on.
- **Subprocesses:** git and gh only through `internalexec.GitCommand`/`GhCommand`, tmux only through `tmux.Command`. Tests never touch the real `~/.loom`, daemon or tmux server.
- **Never edit generated files by hand:** `core/rpc/methods_gen.go`, `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`), `docs/specs/web-api.md`, `internal/web/api.fields`, `internal/web/ui/src/api/gen.ts`, `internal/web/dist/` (built with `pnpm -C internal/web/ui run build`), `CHANGELOG.md`.
- **`rpc.Protocol` stays as it is.** New fields are optional.
- **CLAUDE.md files:** `session/`, `internal/cli/`, `core/`, `app/` and the root have no room. New rules go only in `session/git/CLAUDE.md` (at most 1,200 bytes a line) and `docs/claude/issue-watcher.md`. Facts go in READMEs.
- **`git.FastForwardBase` stays the one way a base branch moves.** The classic web app (`internal/web/static/`) stays as it is.
- **After touching syscalls or process control:** `GOOS=windows CGO_ENABLED=0 go build ./...`.
- **Exact texts** the spec or a task fixes are matched to the character.

## Review Focus

1. **A worktree path or branch name with a space or a quote in it:** the restore and removal commands in the notice still work when pasted into a shell. (Task 4)
2. **A repository with a slow or failing `pre-commit`, a required signing key or a clean filter:** a kill's snapshot runs no hook, asks for no key, and a filter that fails leaves the tree. (Task 3)
3. **The base branch checked out nowhere:** `loom session land` still moves it, and says so the same way. (Task 5)
4. **origin given as `ssh://git@host:2222/owner/name.git/` or with different letter case:** it matches gh's answer. (Task 1)
5. **The watcher switched off and on again while a repository change waits:** turning it on confirms only what it was asked about, and never deletes memory. (Task 1)

## Order

Tasks 1, 2, 3 and 5 are independent and can be built side by side. Task 4 needs Task 3. Each side-by-side build has a checkout of its own. On the branch they land as 1, 2, 3, 4, 5. Tasks 4 and 5 both edit `session/loom_context_sessions.md`, `internal/cli/session.go`, `USAGE.md` and `session/README.md`: expect one conflict in the first, and keep both bullets.

---

### Task 1: The watcher acts on origin (ADEVT-1902)

**Files:**
- Modify: `session/github/watch.go` (`WatchPRs` :191, `WatchIssues` :295, `ViewWatchIssue` :322, `Viewer` :337, `FailedJobLogs` :373, `ClosePR` :404, `CommentIssue` :414, `AddLabel` :426)
- Create: `core/watch_repo.go` (origin's identity, the check, its fault texts, the loop's half of a repository change)
- Modify: `core/watch_poll.go` (`watchPollRequest` :52, `watchResult` :85, `watchRequest` :153, `readGit` :233, `loadSlug` :352, `repoSlug` :374, `readGitHub` :393, the hook input :549), `core/watch.go` (`watchState` :24, `applyWatchFacts` :126, `deliverWatch` :190, `watchViewFrom` :320, `SetWatch` :468), `core/watch_actions.go`, `core/watch_start.go:63`
- Modify: `watch/memory.go`, `watch/nudge.go` (about :120), `core/workspace_view.go` (`WatchView`), `internal/cli/watch.go`
- Modify: `e2e/testdata/gh-watch-stub.sh`
- Docs: `docs/specs/watch.md` (:126, the call table :203-218 and its count of gh calls, `watch.json`'s fields), `USAGE.md` (the watcher's section, about :1210), `docs/claude/issue-watcher.md`, `docs/ARCHITECTURE.md:71`, `session/README.md` or `watch/README.md` where they list the functions; `docs/specs/protocol.md` regenerated
- Test: `session/github/watch_test.go`, `core/watch_repo_test.go` (new), `core/watch_poll_test.go`, `core/watch_actions_test.go`, `core/watch_requests_test.go`, `watch/memory_test.go`, `watch/nudge_test.go`, `internal/cli/watch_test.go`

**Interfaces:**
- Produces, in `session/github` (a `repo` is always gh's `HOST/OWNER/NAME`):

```go
func DefaultRepo(ctx context.Context, repoDir, name string, r internalexec.Executor) (string, error)
func WatchPRs(ctx context.Context, repoDir, repo string, r internalexec.Executor) ([]WatchPR, error)
func WatchIssues(ctx context.Context, repoDir, repo, label string, r internalexec.Executor) ([]WatchIssue, error)
func ViewWatchIssue(ctx context.Context, repoDir, repo string, number int, r internalexec.Executor) (WatchIssue, error)
func Viewer(ctx context.Context, repoDir, host string, r internalexec.Executor) (string, error)
func FailedJobLogs(ctx context.Context, repoDir, repo string, jobID int64, lines int, r internalexec.Executor) (string, error)
func ClosePR(ctx context.Context, repoDir, repo string, number int, comment string, r internalexec.Executor) error
func CommentIssue(ctx context.Context, repoDir, repo string, number int, body string, r internalexec.Executor) error
func AddLabel(ctx context.Context, repoDir, repo string, number int, name string, r internalexec.Executor) error
```

- Produces, in `watch`: `Memory.Repo string` (`json:"repo"`), `(Memory) Empty() bool` (no PRs and no issues), `SetAsideMemory(path, repo string, now time.Time) (string, error)`.
- Produces, in `core`: `WatchView.Repo string` (`json:"repo"`), empty until known.

Four commits: the gh calls (Steps 1 and 2), the check (3 to 5), the change of repository (6 to 8), the rest (9 and 10). Each builds and passes.

- [ ] **Step 1: Write the failing gh tests** in `session/github/watch_test.go`.
  - `TestWatchCalls_NameTheRepositoryLast`: for each of the seven repository functions, every argv recorded ends in `-R`, `github.com/o/r` (all three calls of `AddLabel`, with the label missing).
  - `TestWatchCalls_RefuseAnUnnamedRepository`: with repo `""`, `"-o/r"` and `"noslash"`, each returns an error and the executor saw no command.
  - `TestDefaultRepo`: runs `gh repo view --json url --jq .url` for `""` and `gh repo view github.com/o/r --json url --jq .url` for a name. Answers: `https://github.com/Me/Fork\n` gives `github.com/Me/Fork`; `https://ghe.example.com/o/r` gives `ghe.example.com/o/r`; empty output, `https://github.com/o`, `https://github.com/o/r/x` and `git@github.com:o/r` are errors.
  - `Viewer`'s argv holds `--hostname github.com`; with host `""` it holds no `--hostname`.

- [ ] **Step 2: Implement.** One helper appends `-R repo` after checking it. `core`'s callers pass a value that Step 5 supplies; until then, `watchPoll` calls `DefaultRepo("")` once at the start of `readGitHub` and uses that. The model's writes (`watchClosePR`, `watchEscalate`, `watchEscalateLabel`, `watchSend`) capture `st.repo` at dispatch, on the loop. `st.repo` becomes `HOST/OWNER/NAME`; one function `hookRepo(repo string) string` strips the host for `watch.HookInput.Repo` in both places. Teach three stubs the `repo view` answer, `https://github.com/<owner/name of the repository's origin at that moment>`: `watchRig.answer`, `e2e/testdata/gh-watch-stub.sh` and the script in `watchableRepo` (`internal/cli/watch_test.go`). `DefaultRepo` adds the trimmed stderr of an `*exec.ExitError` to its error, as `exitErrorWithStderr` in `account/auth.go` does; so do the new `git remote` reads. `wactModel` sets `st.repo = "github.com/o/r"`.

- [ ] **Step 3: Write the failing tests of origin's identity**, table `TestParseOrigin` in `core/watch_repo_test.go`, over `parseOrigin(url string) (host, slug string)`:

| URL | host | slug |
|---|---|---|
| `git@github.com:Me/Fork.git` | `""` | `Me/Fork` |
| `ssh://git@ssh.example.com:2222/me/fork.git/` | `""` | `me/fork` |
| `github-work:me/fork` | `""` | `me/fork` |
| `https://github.com/me/fork` | `github.com` | `me/fork` |
| `https://user:tok@www.github.com:443/me/fork.git` | `github.com` | `me/fork` |
| `https://user:tok@github.com/acme` | `""` | `""` |
| `/srv/git/fork.git`, `../fork`, `file:///srv/git/fork` | `""` | the last two parts, or `""` when there is one (gh settles invented names) |
| `""` | `""` | `""` |

  A slug with a part containing `@` is refused. `TestRepoSlug` moves to this table.

  Beside it, `TestNetworkRemote` over `networkRemote(url string) bool`, since an ssh URL and a local path both have no host here: true for `ssh://`, `git://`, `http://`, `https://` and the scp form (a colon before the first slash, after more than one character); false for paths, `file://` and `C:/x`.

- [ ] **Step 4: Write the failing tests of the check**, through a whole poll with the rig, counting the gh calls. **No test sets origin itself to a network URL**: every poll fetches origin with the real git. `watchRig` gains an override for the answer of `git remote get-url origin` (a URL, or an error); every other git command goes through, and the `repo view` answer follows the same value. The fakes fail with an `*exec.ExitError` whose words are in `Stderr`, as the real gh and git do.

| Test | gh's default | origin | Expect |
|---|---|---|---|
| `TestWatchRepo_AMatchReadsThatRepository` | `github.com/me/fork` | `git@github.com:Me/Fork.git` | decides; one `repo view`; `api user` names `--hostname github.com`, and every other later call ends in `-R github.com/me/fork` |
| `TestWatchRepo_AnotherDefaultDecidesNothing` | `github.com/up/loom` (and `me/loom` answers itself) | `me/loom` | fault; no `pr list`, no `issue list`, no hook run |
| `TestWatchRepo_ARenameIsNoFault` | `github.com/me/new`, for `""` and for the old name | `me/old` | decides, with `-R github.com/me/new` |
| `TestWatchRepo_AnotherHostIsAnotherRepository` | `github.com/me/fork` | `https://ghe.example.com/me/fork` | fault |
| `TestWatchRepo_AnSSHAliasIsNoFault` | `github.com/me/fork` | `github-work:me/fork` | decides |
| `TestWatchRepo_GhCannotSay` | exits 1 with `no git remotes found` | `me/fork` | fault that ends with gh's words |
| `TestWatchRepo_NoOrigin` | anything | the read fails | fault with git's words, no gh call |
| `TestWatchRepo_NoFaultQuotesOriginsURL` | exits 1; then another default | `https://user:s3cret@github.com/acme` and `https://user:s3cret@github.com/me/fork` | no error, view or log line contains `s3cret` or `@` |
| `TestWatchRepo_AFaultClearsByItself` | another default, then origin's | | the second poll decides |

  Fault texts, exact but for names and paths:
  - another default: ``gh's default repository here is github.com/up/loom, not origin's me/loom: run `gh repo set-default origin` in /repo``, followed by ` (asking gh about me/loom failed: <gh's words>)` when the second lookup failed;
  - gh can't say: ``gh can't say which repository it works on here: run `gh repo set-default origin` in /repo (<gh's words>)``;
  - origin unreadable or unnamed: `origin remote: <git's words>` and `origin's URL does not name an owner/name`.

- [ ] **Step 5: Implement the check** as the first step of `readGitHub`: compare owner and name ignoring case, and host too when origin's URL is http(s) (user, port and a leading `www.` dropped). When they differ, ask `DefaultRepo` about `<host>/<origin's slug>` (origin's host when known, else the default's) and accept when both answers are the same repository. `readGit` reads origin's URL on every poll; the slug cache and its hook condition go. The result's `repo` is gh's answer, and every later read uses it. A verdict other than "ok" ends the poll before any PR or issue read and before the hook. Change `TestWatchPoll_OriginsSlugIsReadOnlyForAHook` to say that origin is read on every poll.

- [ ] **Step 6: Write the failing memory tests** in `watch/memory_test.go`: `Repo` survives a save and a load; an empty `Repo` writes no key; `version` stays 1; an unknown key beside it survives. `TestSetAsideMemory`: `watch.json` becomes `watch-up-loom-20261222T170000Z.json` beside it with the same bytes; a second one in the same second gets `-2` and overwrites nothing; a missing file is no error and returns `""`.

- [ ] **Step 7: Write the failing tests of a change of repository** in `core/watch_repo_test.go`. "Own session" is `watch.OwnSession`; "memory" is a non-empty one.

| Test | Recorded | gh and origin | State | Expect |
|---|---|---|---|---|
| `…_TheFirstMatchRecordsOrigin` | none | match, one remote | memory and an open own session | decides; `watch.json` holds the repository |
| `…_AnotherRemoteStopsAnUnrecordedWatcher` | none | match, `upstream` is `git@github.com:up/loom.git`, then `https://github.com/up/loom` | memory; then instead an own session; then neither | fault; fault; decides |
| `…_ALocalRemoteDoesNotCount` | none | match, a second remote at `/srv/x/y` | memory | decides |
| `…_SwitchingOnConfirmsOrigin` | none | match, `upstream` | memory; a poll; a dry run; then `SetWatch(on)` | faults twice, then decides and records |
| `…_SwitchingOnUnaskedConfirmsNothing` | none | match, `upstream` | watcher off; memory and an own session whose issue is closed on origin; `SetWatch(on)` before any poll | fault; nothing killed, nothing written; a second `SetWatch(on)` then decides |
| `…_ConfirmingDoesNotSkipOpenSessions` | `up/loom` | match; gh fails on `up/loom` | an own session; a poll; `SetWatch(on)` | the changed fault naming it; once the session is gone, it starts afresh with no second `SetWatch` |
| `…_TheOtherRemotesCannotBeRead` | none | match; `git remote -v` fails | memory | fault |
| `…_AMismatchRecordsWhereTheMemoryCameFrom` | none | default `up/loom` | memory | fault; `watch.json` gains `repo: github.com/up/loom` and changes in nothing else |
| `…_AMismatchLeavesARecordedNameAlone` | `me/fork` | default `up/loom` | memory | fault; `watch.json` unchanged |
| `…_AChangeWaitsForOpenSessions` | `up/loom` | match on `me/loom` | an own session `heal 12` | fault naming `heal 12` and both repositories; no `pr list`; nothing killed; memory unchanged |
| `…_AChangeWaitsForActionsInFlight` | `up/loom` | match | no session, an action in flight | fault; memory unchanged |
| `…_AChangeStartsAfresh` | `up/loom` | match | no session | the old memory is in its own file; fresh memory holds `me/loom`; the view names `me/loom`; the cached viewer and every issue's error are dropped; the next poll runs at once and decides |
| `…_AnEmptyMemoryIsNotSetAside` | `up/loom` | match | no session, empty memory | the name is replaced; no second file |
| `…_ARenameOnlyUpdatesTheName` | `me/old` | gh answers `me/new` for both | memory, an own session | decides; memory kept; name updated |
| `…_AnUnansweredOldNameWaits` | `up/loom` | match; gh fails on `up/loom` | no session | fault this round; after `SetWatch(on)`, treated as a change |
| `…_ADryRunChangesNothing` | each fault above, and a change with no open session | | | refused with the fault's text; `watch.json` and the model's state unchanged |
| `…_AStartReturnsAfterAFault` | `me/loom` | a start's job is out; then a mismatching poll | | no session is created; the issue's error is `nothing was started: <the fault>`; no resume failure is recorded; with no fault between, the session is created |

  Fault texts:
  - unrecorded: ``this repository also has the remote upstream (up/loom), and nothing records which one the watcher's memory and its sessions heal 12 belong to: run `loom watch on` to say origin (github.com/me/loom)`` (without `and its sessions …` when there are none);
  - changed: `the watcher worked on github.com/up/loom until now, and its sessions heal 12 are still open: finish or kill them, and it starts afresh on github.com/me/loom`;
  - changed, an action still running: `the watcher worked on github.com/up/loom until now, and an action there is still running: it starts afresh on github.com/me/loom when that ends`;
  - changed, nothing open: `the watcher worked on github.com/up/loom until now: it sets that memory aside and starts afresh on github.com/me/loom`;
  - an unanswered old name: ``the watcher worked on github.com/up/loom until now, and gh can't say whether github.com/me/loom is the same repository under a new name: <gh's words>; run `loom watch on` to go on with github.com/me/loom``.

- [ ] **Step 8: Implement the change of repository.**
  - **The request** carries the recorded name (`st.mem.Repo`; the loaded file's when the job loads it), whether the memory is empty, and the confirmed name. **The job** returns a verdict: ok, elsewhere, unsure or changed. It reads the other remotes only when nothing is recorded (`git remote -v`); one counts when `networkRemote` accepts its URL and its owner or name differs from origin's. A failed read is the round's fault, never "no other remotes".
  - **Every verdict but ok ends the round with a non-empty `err`**, built on the loop before the dry-run branch, from the model's sessions as they are now and the poll's own title template. Without it, a tick would decide on an empty snapshot and look healthy.
  - **All writes stay on the loop**, through `watch.SaveMemory`. On ok: record or rename when the name differs. On elsewhere, with nothing recorded: record gh's own answer. On changed, with no own session now and `len(st.inFlight) == 0`: set the old memory aside, save the fresh one, clear `st.repo`, `st.viewer`, `st.snap`, `st.actions` and `st.actErrs`, and expedite the poll gate. A failed write is the round's fault and leaves the old state. `st.repo` is written only by a round whose verdict is ok.
  - **Confirming answers a question that was shown.** A non-dry round that ends in the unrecorded or the unanswered-old-name fault sets `st.asked` to the name that its text offers; any other verdict clears it. `SetWatch(on=true)` sets `st.confirm = st.asked`. The job honours it only when it equals this poll's gh answer, and it never skips the wait for open sessions or actions in flight. Only a non-dry delivery clears it: when `mem.Repo` becomes that name, or when gh's answer is another repository.
  - **Late deliveries.** A start's result carries the repository it was decided for; `deliverWatchAction` refuses it when the last round ended in a repository fault or `st.repo` is no longer that repository. A label job that follows an already posted comment uses the repository that comment used.
  - A dry run writes and stores nothing.

- [ ] **Step 9: The rest.** `WatchView.Repo` is `st.repo`, else `mem.Repo`; extend `TestReply_TheWatchViewCrossesTheWire`, and regenerate `docs/specs/protocol.md`. `loom watch status` and a dry run print `Repository: github.com/me/fork` when it is set (test both, and that nothing is printed when it is empty). The nudge for a changed issue names the issue's URL, and its number when there is none (`watch/nudge_test.go:263`). `loom watch on`'s help says that it also confirms origin.

- [ ] **Step 10: Docs.** `docs/claude/issue-watcher.md` gains one rule: every gh command about a repository takes `-R` from the poll's checked answer, and a poll whose default isn't origin decides nothing; what breaks silently otherwise. Rule 1's list of captured inputs and "Files" follow. `docs/specs/watch.md`, `USAGE.md` and `docs/ARCHITECTURE.md` say how the repository is chosen, what each fault means, what `watch.json` records, and what happens after a move. State the gap: a `GH_REPO` in the daemon's environment doesn't move the watcher but can move a session's own gh.

- [ ] **Step 11: Run** `env CGO_ENABLED=0 go test ./session/github/ ./watch/ ./core/ ./core/rpc/ ./internal/cli/ ./tools/claudemd/` and `env CGO_ENABLED=0 go test -tags e2e -run TestE2E_Watch ./e2e/`. Expected: `ok` for each. (`TestE2E_Watch_StartsAndKillsByIssue` can time out at `e2e/watch_test.go:199` on a loaded host: rerun it alone before believing it.)

---

### Task 2: The triage skill checks loom first (ADEVT-1903)

**Files:**
- Modify: `.claude/skills/feedback-triage/SKILL.md`
- Test: `internal/cli/feedback_scan_test.go`

**Interfaces:** none.

Two commits: the test, the skill.

- [ ] **Step 1: Write `TestFeedbackScan_EitherSpellingOfTheOwnWorkspaceIsItsOwn`** in `internal/cli/feedback_scan_test.go` with the file's helpers. A repository `real/repo-a` and a symlink `link/repo-a` to it. Two cases: registered under the real path with the working directory under the link, and the other way round. In each, a draft that mentions `repo-a` and the workspace's name scans clean (exit 0), and a draft that names a second registered workspace still exits 1 with a `line:column` line. It passes today, so prove it by mutation: with `FindByPath` (`config/workspace.go:250-280`) comparing `absPath` instead of the canonical path one case fails, and with `ws.Path` instead of `CanonicalPath(ws.Path)` the other does. Restore the file and put both results in the report.

- [ ] **Step 2: Change the skill.** A new first preflight step, before anything is drafted, that stops when any check fails:
  1. `loom feedback scan --help | grep -q -- '--thread.*repeatable'` and `loom feedback publish --help | grep -q -- '--through'`. The text is matched because an unknown subcommand prints help and exits 0. If one fails: stop, and tell the owner that this loom is too old and which flag is missing.
  2. `loom feedback list` works. If it says the daemon is older than this loom, ask the owner whether to go on.

  In rule 2, and where section 2 step 5 and "Publishing" step 1 repeat it: exit 1 from the scan is a hit only when it printed a `line:column` location; any other failure stops the triage. `REPO` comes from origin: `git remote get-url origin | sed -E 's#/$##; s#\.git$##; s#^.*[:/]([^/:]+/[^/:]+)$#\1#'`, and the triage stops unless it has the form `<owner>/<name>`, because gh reads an empty name as its own default repository. Then `gh repo view "$REPO" …`, and `gh label create` takes `-R "$REPO"` like the skill's other gh calls. No `gh` call in the skill is left on gh's default repository: check each.

- [ ] **Step 3: Check the commands** without running loom's TUI or writing to GitHub: run the two `--help` greps with the installed `loom`, and the `sed` on `git@github.com:a/b.git`, `https://github.com/a/b`, `https://github.com/a/b.git/` and `ssh://git@github.com/a/b.git`; each gives `a/b`. An empty input must hit the new stop.

- [ ] **Step 4: Run** `env CGO_ENABLED=0 go test ./internal/cli/ -run TestFeedback` and `env CGO_ENABLED=0 go test ./tools/claudemd/`. Expected: `ok`.

---

### Task 3: Keep a worktree's work under a ref (ADEVT-1900, first half)

**Files:**
- Create: `session/git/killed.go` (`KeepWork`, `KeepStash`, the refs), `session/git/killed_snapshot.go` (the snapshot and the nested checks), `session/git/left_tree.go` (the marker)
- Modify: `session/git/worktree_ops.go` (`cleanup` :622, `removeTitleSidecar` :92, `CleanupWorktrees` :829, `RemoveTitleSidecar` :104)
- Modify: `session/orphan.go` (`OrphanCandidate` :24, `Disposition` :75, `probeWorktreeDirty` :118, `buildOrphanCandidate` :242)
- Modify: `session/README.md`
- Test: `session/git/killed_test.go`, `session/git/killed_snapshot_test.go`, `session/git/left_tree_test.go`, `session/orphan_test.go`, `session/orphan_removal_test.go`

**Interfaces:**
- Produces, in `session/git`:

```go
// KeptKind says what a killed ref holds.
type KeptKind int
const (
	KeptChanges KeptKind = iota // a stash-shaped snapshot: its first parent is the worktree's HEAD
	KeptCommits                 // a commit no other ref held
	KeptStash                   // the entry an older build's pause left on the stash list
	KeptAutostash               // edits a stopped rebase or merge had set aside
)
type KeptRef struct { Name, SHA string; Kind KeptKind }

// Kept is what KeepWork did. With Left set, the worktree and the branch must
// both stay: only for a tree that is on disk with its .git and that git does
// not disown. In every other case a failure, a timeout included, is
// BranchStays: the rest may go but the branch must not.
type Kept struct {
	Refs        []KeptRef
	Left        error
	BranchStays error
}

func (g *GitWorktree) KeepWork(now time.Time) Kept
func (g *GitWorktree) KeepStash(sha string, now time.Time) (ref KeptRef, listed bool, err error)
func (g *GitWorktree) CleanupKeepingBranch() error // Cleanup, without the branch delete

// LeftMark is what the marker beside a left tree records, so that the tree can
// be offered again even when git can't read it. Head is "" when unknown.
type LeftMark struct{ Why, Repo, Branch, Head string }
func MarkLeftTree(worktreePath string, m LeftMark) error
func ReadLeftMark(worktreePath string) (m LeftMark, left bool)
```

- Produces, in `session`: `OrphanCandidate.Left bool`; `Disposition` sends it to `DisposeReview`.

Three commits: the marker and the orphan probe (Steps 1 and 2), the refs and commits (3 and 4), the snapshot and its checks (5 to 7).

- [ ] **Step 1: Write the failing tests of the marker and the probe.**
  - `TestLeftMark`: `MarkLeftTree` writes `path + ".loom-left"` as JSON, and `ReadLeftMark` gives the same values back; a marker that can't be parsed still answers `left` true, with empty fields; no marker answers false. `Cleanup` and `CleanupWorktrees` remove it, and so does `session.RemoveOrphanWorktree` (that part in `session/orphan_removal_test.go`).
  - `TestDiscoverOrphans_ALeftTreeIsForReview` with real git: two clean worktrees, one marked. The marked one's `Disposition()` is `DisposeReview`, the other's `DisposeClean`. Then three marked trees that git's probe fails on, each still a candidate for review, with the marker's repository and branch: one on an unborn branch, one whose admin directory has an emptied `HEAD`, and one whose probe times out. The same trees without a marker are dropped, as today.
  - `TestProbeWorktreeDirty_SeesWhatASettingHides`: with `status.showUntrackedFiles=no`, a tree with a new file reads dirty; with `submodule.<name>.ignore=all`, a tree with a dirty submodule reads dirty; a clean tree still reads clean.

- [ ] **Step 2: Implement them.** The marker sits beside the tree like `.loom-title`, and goes wherever the title sidecar goes. `buildOrphanCandidate` doesn't drop a marked tree whose probe fails: it takes the repository, the branch and HEAD from the marker, and logs a Warn that names the path when the marker has no repository either. `probeWorktreeDirty` runs `status --porcelain --untracked-files=normal --ignore-submodules=none`.

- [ ] **Step 3: Write the failing tests of the commits**, with real repositories (`TestKeepWork_…`). `now` is fixed at 2026-12-22 17:00:00 UTC.

| Test | State | Expect |
|---|---|---|
| `NothingToKeep` | clean, branch at the base | `Kept{}`; no killed ref |
| `CommitsNothingElseHolds` | clean, branch `dev/x` two commits ahead; again with a tag also named `dev/x` at the base | one `KeptCommits`, `refs/loom/killed/dev-x-20261222T170000Z`, at the tip |
| `CommitsHeldElsewhere` | the tip on another branch, a remote branch, a tag, or an older killed ref (a table) | nothing kept |
| `ADetachedHead` | HEAD detached one commit past the branch, the branch one ahead of the base | HEAD's commit is kept, and the tip, which it contains, needs no ref |
| `HeadAndTipApart` | HEAD on another line than the branch, both unique | two refs, the second with the suffix `-2` |
| `ABranchTheSessionDidNotCreate` | `IsExistingBranch`, tip unique | nothing for the tip; a unique detached HEAD is still kept |
| `AnUnansweredCheckKeeps` | the `rev-list` fails (a runner built on `hookRunner`, `worktree_inspect_test.go:21`) | the commit is kept |
| `AnUnreadableTip` | `rev-parse` of the branch fails otherwise than with "no such ref": with an intact tree, and with none | `Left`; `BranchStays` |
| `AStoppedRebasesAutostash` | `rebase.autoStash=true`, a rebase stopped on a conflict, the conflict resolved and committed so that the tree reads clean; again with `MERGE_AUTOSTASH` | the set-aside edits are kept, as `KeptAutostash` |
| `AnAbsentTree`, `AGuttedTree` | gone from disk, or no `.git`: a unique tip; then a HEAD that was detached at a unique commit | the tip is kept; that commit is kept; `Left` is nil |
| `ADisownedTree` | its registration was pruned: git rejects it, its files don't vouch for it and `git worktree list` doesn't name it | the tip is kept; `Left` is nil |
| `ATreeItsOwnFilesVouchFor` | git rejects it, `linkedWorktreeOf` accepts it | `Left`; no ref |
| `ATreeGitStillLists` | git rejects it, but `git worktree list` names the path, or that list fails | `Left` |
| `AnUnbornBranch` | `git checkout --orphan`: with files; with an empty tree | `Left`; only the tip is looked at |
| `ATimedOutGit` | `InspectTree`'s git times out | `Left`, and `IsTimeout(Left)` |
| `AnUnreadablePath` | the path can't be stat'ed (a parent without `x`) | `Left` |
| `TheRepositoryIsGone` | the repository's path is gone | `Kept{}` |
| `ARefThatCannotBeMade` | `update-ref` fails: once with an intact tree, once with none | `Left`; `BranchStays` |
| `TwoInOneSecond` | the name is taken by another commit | the suffix `-2`, then `-3`; the first ref unchanged |
| `ARetry` | `KeepWork` twice on the same tree | the same ref both times, named both times; one ref in the repository |
| `ALongBranchName` | 240 characters, multi-byte at the cut | the ref is made; its last part is at most 240 bytes and valid UTF-8 |
| `AnExpiringRefHoldsNothing` | the tip is held only by a 31-day-old killed ref, and there is uncommitted work; then a retry whose own ref is 31 days old | the tip gets a new ref before the old one goes; a new ref, and no ref that is returned is gone |
| `ExpiryTakesOnlyOldKilledRefs` | killed refs dated 31 and 29 days ago, one with a suffix at 31 days, one whose name holds no time, `refs/loom/other` | with something kept, only the two at 31 days go, each logged at Info with its SHA; with nothing kept, none goes |
| `ASHA256Repository` | `git init --object-format=sha256` | commits are kept |

- [ ] **Step 4: Implement the commits.**
  - **The check:** `git rev-list -1 <sha> --not --exclude=<g.branchName> --branches --remotes --tags <the SHAs of the killed refs that are under 30 days old>`. The exclusion is the plain name, never git's shortened form (which is `heads/x` beside a tag `x`), and only for a branch the kill deletes. A killed ref that this call would expire holds nothing.
  - **What is checked:** first HEAD, then the branch's tip, so that a ref made for HEAD counts for the tip. For an absent or gutted tree, HEAD comes from its entry in the repository's `git worktree list --porcelain -z`, compared by resolved path. A tip is absent only when git answers that the ref doesn't exist (`rev-parse --verify --quiet`, exit 1).
  - **Set-aside edits:** `rebase-merge/autostash`, `rebase-apply/autostash` (through `rev-parse --git-path`) and `MERGE_AUTOSTASH` each name a commit that no ref holds. Each gets a killed ref of its own.
  - **Creating:** `update-ref <name> <sha> ""` (an empty old value means "must not exist" in both object formats). A name that is taken gets a suffix; another error is a failure. A ref of this branch under 30 days old that already points at the commit is reused and returned. The time in the name is UTC, `20060102T150405Z`; the branch part has `/` as `-` and is cut on a rune boundary so that the whole last part fits.
  - **Expiry** runs last, only when something was kept, and never takes a ref this call returned.
  - Log each ref at Info with its SHA (`log.For("git")`, event `kill.kept`). `KeepStash` puts the stash's commit under a ref only when `StashListed` finds it; it returns `listed` false otherwise, and never drops the entry itself.

- [ ] **Step 5: Write the failing tests of the snapshot.** "Restored" means: run, from the main checkout, `git worktree add --detach <dir> <ref>^1` and `git -C <dir> stash apply --index <ref>`, then compare files, modes and staged state.

| Test | State | Expect |
|---|---|---|
| `StagedUnstagedAndUntracked` | a staged edit, a further unstaged edit of the same file, a new file, a deleted file, an executable, a symlink | restored; HEAD's own commits too; the worktree's index and files are byte for byte as before |
| `UntrackedFilesHiddenBySetting` | `status.showUntrackedFiles=no`, one new file | kept |
| `ASameSizeEditInTheIndexsTick` | an edit of the same size and mtime as the index's | the new content is kept |
| `AnOpenMergeConflict` | unmerged entries, plus another edited file | kept: the marked-up file and the edit |
| `ASparseCheckout` | an untracked file outside the cone | kept |
| `ASplitIndex` | `core.splitIndex=true` | kept, and no new `sharedindex.*` appears |
| `IgnoredFilesOnly` | an ignored file, otherwise clean | nothing kept |
| `NoHookNoKeyNoIdentity` | failing `pre-commit`, `commit.gpgSign=true` with no key, no `user.*` set | kept, by a fixed identity |
| `AFailingCleanFilter` | a required filter that exits 1 | `Left`; nothing in the tree changed |
| `AFileThatVanishes` | the first `add` fails because a file went away | kept on the second try; a second failure is `Left` |
| `OverTheLimit`, `AtTheLimit` | changed files (one in a new directory, with a space in its name) one byte over the limit, and exactly at it (the limit is a package variable) | `Left`, naming the size; kept |
| `AnEmbeddedRepositoryWithCommits` | not ignored, untracked: HEAD on a remote branch of its own; then not; then on it, with a stash | kept; `Left` naming the path; `Left` |
| `ARepositoryAmongTrackedFiles` | `git init` and a commit inside a directory whose files the worktree tracks; the outer status is clean | `Left` |
| `AnEmbeddedRepositoryWithNoCommits` | | `Left` |
| `ACommittedGitlink` | the tree is clean: the embedded repository's commit is on no remote; on one; the directory is empty | `Left`; `Kept{}`; `Kept{}` |
| `ASubmodule` | initialised: dirty; clean with an unpushed commit; clean with an unpushed local branch; with a stash; clean and pushed | `Left` for the first four; not the last |
| `ASubmoduleWithoutItsTree` | the submodule is initialised with an unpushed commit, then `git rm` and a commit; the same, pushed | `Left`; not |
| `ANestedWorktree` | one under an ignored `.claude/worktrees/`, and again under a directory that isn't ignored: dirty; clean on an unpushed branch; clean and detached at a unique commit; clean and detached at the session's own unique HEAD; its directory gone | `Left`; not; `Left`; not; not |
| `ARepositoryUnderAnotherIgnoredDirectory` | `node_modules/x/.git` with a unique commit | not looked at |

- [ ] **Step 6: Implement the snapshot.** One deadline of five minutes covers all of `KeepWork`'s git after `InspectTree`. Every status is `--porcelain --untracked-files=normal --ignore-submodules=none`, and only says clean or dirty. Reads run under `GIT_OPTIONAL_LOCKS=0`. Parse stdout only, with `-z` wherever git offers it. The order:
  1. `InspectTree`, then the nested checks that need no snapshot.
  2. The size of the changed files, from `ls-files --others --exclude-standard -z` and `diff-index --name-only -z --no-renames HEAD --`, as `changedBytes` in `remote/snapshot.go` does (regular files, by `os.Lstat`).
  3. The scratch index in the system's temp directory, always removed: a copy of the real one with its modification time kept (as `seedIndex` in `remote/snapshot.go` does; `read-tree HEAD` when there is none). Every command that uses it gets `-c core.splitIndex=false`.
  4. The index side: `write-tree` of that copy, or HEAD's tree when `ls-files -u` prints anything. Then `add -A --sparse` and `write-tree`.
  5. The gitlinks of the new tree, by the rule below.
  6. The two `commit-tree`s, the second with parents HEAD and the index commit, in the shape `StashChanges` builds. Author, committer and dates are fixed by environment, with HEAD's commit date, so that a retry makes the same commit.

  **Other worktrees** of this repository come from `git worktree list --porcelain -z`, by resolved path under this one. Each on disk must be clean, and a detached one's HEAD goes through the check of Step 4, with this session's own HEAD and tip counted as held (this kill keeps both or leaves the tree). A gitlink that is one of them is judged by this rule only.

  **Nested repositories** are: every gitlink of HEAD and of the new tree with a `.git` on disk; a `.git` in any directory that holds a tracked file (the worktree's root excepted); the same inside each of those; and each git directory under the worktree's own `modules/` that none of them led to (commits only, run with `--git-dir=<dir> --work-tree=<dir>`, since its `core.worktree` points at nothing). One is complete when its status is empty and `rev-list -1 HEAD --branches --glob=refs/stas[h] --not --remotes --tags` in it answers with nothing. (The bracket matters: git appends `/*` to a glob without a wildcard, so `--glob=refs/stash` never sees the stash.) An answer that fails is "incomplete".

  `Left`'s text says which path and what it holds, for example `vendor/lib is a repository with commits that are on no remote branch or tag of its own`.

- [ ] **Step 7: Docs.** `session/README.md` describes the refs, the marker, the 30 days and the two things a nested check can't see: a commit that only a local tag of the nested repository marks, and edits git was told to hide (`assume-unchanged`, `skip-worktree`).

- [ ] **Step 8: Run** `env CGO_ENABLED=0 go test ./session/ ./session/git/ ./tools/claudemd/` and `sh -c 'GOOS=windows CGO_ENABLED=0 go build ./...'`. Expected: `ok`, and no output from the build.

---

### Task 4: The kill uses it (ADEVT-1900, second half)

**Files:**
- Modify: `session/instance.go` (`Kill` :1095, its doc comment)
- Modify: `app/intents.go:149-162`, `internal/cli/session.go:580`, `internal/web/ui/src/commands/session.ts:148-170` (`killBody`), and the rebuilt `internal/web/dist/`
- Modify: `session/loom_context_worktree.md` (the last bullet), `session/loom_context_sessions.md` (the kill line)
- Modify: `session/git/CLAUDE.md`
- Docs: `USAGE.md` (:326, about :853, :1327-1344, `session kill` in the table), `docs/specs/scripting.md` (`inst:kill`), `docs/claude/kill-and-pause.md`, `session/README.md`
- Test: `session/instance_kill_keep_test.go` (new), `session/instance_lifecycle_test.go:274`, `session/stash_notice_test.go:81`, `session/start_cleanup_test.go:112`, `session/claude_tmp_test.go:918-933`, `core/kill_lock_test.go:121`, `core/load_test.go` or the file that tests `reconcileOrphans`, `app` and `internal/cli` tests of the prompts, `internal/web/ui/src/commands/session.test.ts:250-292`

**Interfaces:**
- Consumes: everything Task 3 produces.

Two commits: the kill, then its prompts and docs with the web bundle.

- [ ] **Step 1: Write the failing tests of `Instance.Kill`** with real git (`newStartFixture`) and tmux faked:

| Test | Expect |
|---|---|
| `TestKill_KeepsUncommittedWork` | the error is a `Notice` that starts with `kept x's uncommitted work as refs/loom/killed/`, says `(ignored files are not kept)` and holds the restore command; tree and branch are gone; the command, run as printed with a directory for `<path>`, gives the files and commits back |
| `TestKill_KeepsCommits` | `kept x's commits as <ref>; get them back with: git branch <new name> <ref>` |
| `TestKill_WithNothingToKeepSaysNothing` | nil error; no killed ref |
| `TestKill_LeavesATreeItCannotKeep` | a nested repository with a unique commit: nil but for the Notice; tree, branch and title sidecar are there; the marker is there; Claude's temp dir and chats weren't archived; the MCP config and instructions files are there |
| `TestKill_ALeftTreeComesBack` (in `core`) | after that kill, loading the workspace gives a Recoverable row though the tree reads clean, and killing that row leaves the tree again; the same with a tree git rejects; the first tree without its marker is auto-cleaned |
| `TestKill_AFailedCloseDeletesNothing` | the agent's session can't be closed and tmux doesn't say it is gone: an error, no ref, tree, branch and hooks folder there, and a second `Kill` works |
| `TestKill_CommitsThatCannotBeKeptKeepTheBranch` | `BranchStays`: the branch is there, the Notice names it |
| `TestKill_AnOlderPausesStashMoves` | the entry is off the list and its commit under a killed ref; an unlisted one makes no ref; a ref that can't be made leaves the entry on the list and says so |
| `TestKill_CommandsSurviveASpaceInThePath` | the worktree's path holds a space and a quote: the printed removal command, run by `sh`, works |

  Change the existing tests the design overtakes (the five named under Test) to the new behaviour, and say in the report what each pinned before and pins now.

- [ ] **Step 2: Implement.** After the tmux close: if it failed (`errs` isn't empty), restore the instance and return the error before the hooks folder, the stash or git are touched. `closeOwnTerminal` still runs before `KeepWork`. Then `KeepStash` before `DropStash`, and `KeepWork`: with `Left`, call `MarkLeftTree` with the reason, repository, branch and HEAD, and skip `Cleanup`, both archive steps, `removeMCPConfig` and `removeInstructions`; with `BranchStays`, `CleanupKeepingBranch`; else `Cleanup` as today. A marker that can't be written is named in the Notice, because the next load could then delete the tree. A workspace terminal is untouched.

  Notice texts, one line each, the ref first; paths and names are quoted for a shell when they need it:
  - `kept x's uncommitted work as <ref> (ignored files are not kept); restore it with: git worktree add --detach <path> <ref>^1 && git -C <path> stash apply --index <ref>` (`<path>` stays literal, for the reader to fill in);
  - `kept x's commits as <ref>; get them back with: git branch <new name> <ref>`;
  - `kept x's paused stash as <ref>; …` and `kept the changes x's stopped rebase had set aside as <ref>; …` (`merge` for a merge), each with the restore command of the first;
  - `killed x, but left its worktree <path> and branch <branch>, because <why>: it comes back as recoverable the next time the workspace loads; to delete it for good: git worktree remove --force <path>`;
  - `killed x, but kept its branch <branch>, because its commits could not be put under a ref: <why>`.

- [ ] **Step 3: The prompts.** Write their failing tests first.
  - The CLI asks as today (`Kill session 'alpha' in ws-a? [y/N]`); `session kill`'s help says uncommitted work and commits nothing else holds are kept under `refs/loom/killed/` for 30 days.
  - `app/intents.go`: the discard text for a Recoverable row no longer says that uncommitted changes are lost; it says they are kept under a git ref.
  - `killBody`: `It force-removes worktree /work/login. Uncommitted changes, and commits on no other branch, are kept under a git ref for 30 days; ignored files are not.` (`the session's worktree` when none is recorded). The older pause's paragraph ends `…and its changes may be in a stash, which is kept the same way.` Rebuild `internal/web/dist/`; leave the classic app's text.
  - The two context prompts say what a kill keeps and that ignored files go. Keep them as short as they are.

- [ ] **Step 4: Docs.** One rule in `session/git/CLAUDE.md`: before a kill deletes a tree or a branch, `KeepWork` runs, and its `Left` and `BranchStays` are obeyed; never add a delete that skips it; what is lost silently otherwise; **Enforced** by the `TestKeepWork_…` tests and, in `session`, `TestKill_LeavesATreeItCannotKeep` and `TestKill_CommitsThatCannotBeKeptKeepTheBranch`. USAGE.md gets a short section, "Get back what a kill kept": listing (`git for-each-ref refs/loom/killed/`), both restore commands, deleting a ref, the 30 days, what isn't kept (ignored files, edits git was told to hide), the 1 GiB limit, left trees and how to delete one, and that `git push --mirror` sends the refs. Its kill, orphan and stash passages, `docs/specs/scripting.md` and `docs/claude/kill-and-pause.md` follow. Search the docs for other claims that a kill or a discard loses work: `git grep -niE "uncommitted|discard" -- '*.md' ':!docs/superpowers' ':!vendor'`.

- [ ] **Step 5: Run** `env CGO_ENABLED=0 go test ./session/... ./core/... ./app/... ./internal/cli/... ./internal/web/... ./tools/claudemd/`, `pnpm -C internal/web/ui run check` and `pnpm -C internal/web/ui run dist:check`. Expected: all pass.

---

### Task 5: `loom session land` (ADEVT-1901)

**Files:**
- Create: `internal/cli/session_land.go`
- Modify: `internal/cli/session.go` (the command list :30-52, `sessionJSON` :129), `internal/cli/join.go:353` (`request`), `internal/cli/land_queue.go:59` (`landQueueDo`)
- Modify: `session/git/worktree_ops.go:591` (`isFullSHA` exported as `IsFullSHA`, with its callers there, in `land_queue.go` and in `watch_checkout.go:150`), `internal/web/api.go:196,215` (uses it instead of its own copy), `session/git/land.go:70`, `session/git/land_queue.go` (the merge in `FastForwardBase`)
- Modify: `core/land.go` (the log line), `core/iface.go:85-89` (the comment)
- Modify: `flow/lib/git_guard.py`, `session/hooks/hooks_test.go:76`
- Modify: `session/loom_context_sessions.md`
- Docs: `USAGE.md` (:1112, the table :1500-1520), `internal/cli/README.md`, `internal/web/README.md:51`, `session/README.md`, `flow/README.md` or `flow/plugin/docs/dispatch.md` where the guard's list is given
- Test: `internal/cli/session_land_test.go` (new), `internal/cli/session_test.go`, `session/git/land_test.go`, `session/git/land_queue_test.go`, `core/land_test.go`, `internal/web/api_test.go`, `flow/lib/git_guard_test.py`

**Interfaces:**
- Produces: `git.IsFullSHA(s string) bool`; `func (d *client) requestReply(send func(core.ReqID)) (core.Reply, error)`, which `request` and `landQueueDo` use; `sessionJSON.Head string` (`json:"head"`).

Three commits: the ignored-file fix (Steps 1 and 2), the command (3 to 5), the guard, context and docs (6 and 7).

- [ ] **Step 1: Write the failing tests of the ignored file.** The main checkout is on the base and has an ignored `secret.env` with the owner's text; the session's branch tracks `secret.env`. Through `Land` (`session/git/land_test.go`), through `FastForwardBase` as the queue calls it (`land_queue_test.go`) and through the web route (`internal/web/api_test.go`): the landing is refused, the error names `secret.env`, the base's tip and the file are unchanged. The other side: with no such file, and with an ignored file the branch doesn't track, it lands.

- [ ] **Step 2: Implement:** `FastForwardBase`'s merge passes `--no-overwrite-ignore`. In the same commit, `commit or push them first` becomes `commit them first`, with its pins (`session/git/land_test.go:156,161,176`, `core/land_test.go:77`, `internal/web/api_test.go:2179`).

- [ ] **Step 3: Write the failing tests of the command** with `serveDaemonLive`, `liveWorkspace`, `fakeAgent` and `runSession`. `<sha>` is the full SHA; `clearLaunchVars` stands for "outside loom", and tests stub the tmux question through a package variable.

| Case | Expect |
|---|---|
| lands | stdout `Landed "alpha" on main at <sha> in ws-a (nothing was pushed)`, exit 0, the base at `<sha>` |
| the base is checked out nowhere; the base is called `trunk` | the same, with that name |
| the main checkout holds an ignored `secret.env` that the branch tracks | the daemon's reason naming `secret.env`, exit 1; the base and the file unchanged |
| again | `"alpha" is already on main in ws-a; nothing changed`, exit 0 |
| uncommitted files; the branch behind the base; `--head` of an earlier commit | the daemon's own reason, exit 1, the base where it was |
| the title `alph` | not found, exit 1 |
| two sessions titled alike, with `--id` | the one named |
| inside loom (a table: `LOOM_LAUNCH`; `$TMUX` with a session `loom_x`; with `claudesquad_x`; a tmux that doesn't answer; `LOOM_JOB`) with no `--head` | exit 2, nothing sent, and the text of Step 4 |
| `$TMUX` with a session `mine`; no `$TMUX` | lands with no `--head` |
| a short `--head`, and `--head ""`: inside loom and outside | exit 2, nothing sent |
| `LOOM_FLOW_AGENT`; `LOOM_FLOW_RUN`; `config.EnvDaemonChild`, each without `--head` and with a right one | exit 2, nothing sent, `nobody asked for this landing: …` both times |
| `serveDaemon` with `pausedRecords` (their view has no head), `OlderDaemon` naming an older daemon, with `--head` | Step 4's older-daemon text, exit 1, nothing sent |
| the same with `OlderDaemon` answering `""`; and a live session whose view has a head, with `OlderDaemon` naming one | the model's own refusal; lands |
| an interrupt while a `post-merge` hook sleeps | `stopped waiting: …` exit 1; the landing still finishes |
| the workspace's land queue is on: this landing moves the base; it was already there | one more line on stderr; none |
| `session list --json` | `head` holds the branch's tip (`TestSessionList_JSONFieldNames` gains it) |

- [ ] **Step 4: Implement `newSessionLandCmd(workspace *string) *cobra.Command`** in `session_land.go`: `land <title>`, `--head <sha>`, `--id <n>`. The checks that need no daemon run before the join and return `ExitError{Code: exitUsage}`, in this order: the three places where nobody asked, whatever the flags; the shape of a given `--head` (`c.Flags().Changed("head")`, so an empty value is refused too and never read as "any tip"); a missing `--head` inside loom. `<base>` in the texts is `Reply.Landing.Base`. Texts:
  - no `--head` inside loom: `inside loom, land names the commit to land: pass --head with the full SHA you tested (note it when you test; "$(git rev-parse HEAD)" names whatever is newest)`;
  - a short or odd `--head`: `--head takes a full commit SHA, not "abc123"` (`not ""` for an empty one);
  - a flow agent, a flow engine or a command of the daemon: `nobody asked for this landing: loom session land doesn't run in a flow agent, a flow run or a command the daemon runs`;
  - an older daemon: `the daemon is older than this loom and may ignore --head, so nothing was sent: <what OlderDaemon says>`;
  - an interrupt: `stopped waiting: the landing was sent and may still move the workspace's base branch`;
  - the land queue, only when this landing moved the base: `note: this workspace has a land queue, so <base> here now holds commits origin lacks, until they reach it`.

  Refuse an older daemon only when `--head` was given, the view's `Head` is empty and `OlderDaemon` is set and names one. The help says what is checked, that nothing is pushed, to note the SHA when testing, and that an error from the fast-forward itself (a slow hook) may come after the base moved.

- [ ] **Step 5: Log the landing** in `core/land.go`, at Info, when the base moved: event `session.landed` with the title, the base and the SHA; nothing when it was already there. Test both. The comment in `core/iface.go` names the command as a caller.

- [ ] **Step 6: The guard and the context.** `git_guard.py` refuses `loom session land` to the agents it refuses `git push` to, in every place that list is checked (`loom session land x`, `/path/loom session land x`, after `&&`, with `-w ws` before or after `land`), and lets `loom session list` and `loom session send` through. `hooks_test.go`'s list of commands that aren't pre-allowed gains `session land`; `loomAllow` stays as it is. `loom_context_sessions.md` gains a bullet: ``loom session land <title> --head <sha>`: fast-forwards the workspace's local base branch to a session's branch, your own included, instead of merging in the main checkout; nothing is pushed. Commit first, note the full SHA you tested and pass it as it is``; its last sentence becomes "Interrupt, kill, pause, resume or land a session only when the user asks."

- [ ] **Step 7: Docs.** USAGE.md's session table and the passage that says how to land; `internal/cli/README.md`'s file and request tables.

- [ ] **Step 8: Run** `env CGO_ENABLED=0 go test ./internal/cli/... ./session/... ./core/... ./internal/web/... ./tools/claudemd/`, `bash flow/lib/test.sh` and `env CGO_ENABLED=0 go vet ./...`. Expected: all pass, no `FAIL`.

---

## The batch's gate

After the closing review and with main merged in: the whole Go suite, race, vet, the Windows build, the CLAUDE.md lint, `flow/lib/test.sh`, the web check and dist check, `gofmt -l` on tracked files outside `vendor/`, and the end-to-end suite (`env CGO_ENABLED=0 go test -timeout 30m -tags e2e ./e2e/...`), whose four failures on main are compared by name. golangci-lint can't run here and is reported as skipped.
