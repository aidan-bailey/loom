# Loom Memory Sync with Weaver Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Loom-launched Claude session whose repository is a Weaver repository gets a Loom-managed `autoMemoryDirectory`, filled from Weaver at launch and pushed back to Weaver on every write (hook plus poll), with a one-time import into an empty store.

**Architecture:** A new top-level package `memsync` holds the Weaver client and one daemon-side syncer (a single worker goroutine for every mapped repository). `session.prepareHooks` asks the syncer, through a process-wide seam the daemon sets, for the managed dir; the hooks settings gain an async `PostToolUse` `Write|Edit` entry running `loom memory hook`, which reports the write to the daemon over a new `rpc:cast` Core method. Weaver pushes its URL and key to a new integration route, stored by the model in `weaver.json`.

**Tech Stack:** Go (`go.mod`'s version), `net/http`, cobra, testify, the existing core/rpc/web generators, `tools/fakeagent`, the `e2e` harness.

**Spec:** `docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md` (approved 2026-12-04). Executors read both; the spec wins on behaviour, this plan on names.

## Global Constraints

- Every build, test, vet or generate goes through loom's queue: `loom job run -d "<what>" -- <cmd>` (Bash `run_in_background`) or `loom job submit`. Go commands run with `CGO_ENABLED=0` (race: `CC=clang CGO_ENABLED=1 go test -race`). Never run `./loom` or `go run .`.
- Commit messages start `[ADEVT-86]`, then a conventional type and scope (`feat(memsync): …`), end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Stage by path; never `git add -A`, `.` or `commit -a`. Scratch files outside the worktree.
- Git only through `internalexec.GitCommand`; files the model owns written with `config.AtomicWriteFile`, mode 0600, dirs 0700.
- `memsync` imports no `core`, `session` (except the pure `session/claudetmp`), `app`, `ui` or `internal/web`; `session` reaches the syncer only through the `session.MemorySync` interface.
- Never log, publish or put in an error the Weaver API key. Never write a hook payload to disk.
- Weaver's path rules (copy exactly): ≤ 255 bytes, ≤ 4 `/`-separated segments, each `^[A-Za-z0-9_][A-Za-z0-9._-]*$`, ending `.md`; root `MEMORY.md` (any case) is never a topic file. Metadata strings ≤ 200 bytes.
- Values: launch wait 5 s; Weaver request timeout 5 s; poll every 1 s; settle 2 s; load reuse 10 s; repository list TTL 60 s; backoff 1 s doubling to 60 s; hook timeout 10 s; hook stdin cap 16 MiB; agents `claude`, `loom-watcher`, `loom-import`.
- Tests: testify; temp dirs; every package whose tests reach `config` calls `testenv.MustIsolateLoomDirs()` in `TestMain` (with `log.Initialize("", false)` / `log.Close()` as `session/session_test.go:11-22` does).
- The `CLAUDE.md` lint (`TestRepo_ClaudeMDStructure`) runs in `go test ./...`: a new package needs a `CLAUDE.md` in the same commit, and `session/CLAUDE.md` (≈19,757 of 20,000 bytes), `core/CLAUDE.md` and `internal/web/CLAUDE.md` have almost no headroom.

## Review Focus

1. **Remote spellings.** A repo whose remote is `git@GitHub.com:Acme/API.git` must map to Weaver's `https://github.com/Acme/API`; two remotes mapping to different Weaver repositories must not map at all. Pinned in Package A (`TestNormalizeRemote`) and Package B (`TestMapping_…`).
2. **Shared-dir overwrite.** Session B's launch load must not overwrite a file session A just edited and hasn't pushed yet; it pushes it instead. Pinned in Package B (`TestLoad_KeepsAnUnpushedLocalEditAndPushesIt`).
3. **Daemon restart.** Sessions restored after a daemon restart keep syncing: the poll starts at boot for every repository with a state file, and a report with an unknown launch ID still pushes. Pinned in Package B (`TestNew_PollsRepositoriesWithStateFromBoot`) and Package C (`TestReportMemoryWrite_UnknownLaunchStillPokesTheRepository`).
4. **A hanging Weaver, not a down one.** A start waits at most 5 s; a loop launch never waits. Pinned in Package B (`TestLaunch_WaitIsBoundedWhenWeaverHangs`, `TestLaunch_NoWaitUsesTheCachedMappingWithoutBlocking`).
5. **Names Weaver refuses, and subdirectories.** `topic/x.md` syncs; `.hidden.md`, `a b.md` and editor temp files are never pushed; a refused push is warned once and not retried until the content changes. Pinned in Package A (`TestValidPath`) and Package B (`TestPush_RefusedIsWarnedOnceAndNotRetriedUntilChanged`).

---

### Task 1 (Package A): `memsync` foundations (remote URLs, path rules, Weaver client, state files, stub Weaver)

**Files:**
- Create: `memsync/doc.go`, `memsync/remote.go`, `memsync/paths.go`, `memsync/weaver.go`, `memsync/state.go`, `memsync/CLAUDE.md`, `memsync/README.md`
- Create: `memsync/weavertest/stub.go`
- Test: `memsync/remote_test.go`, `memsync/paths_test.go`, `memsync/weaver_test.go`, `memsync/state_test.go`, `memsync/testmain_test.go`

**Interfaces:**
- Produces (package `memsync`):
  - `func NormalizeRemote(raw string) (string, error)`; `var ErrInvalidRemote error`. A port of Weaver's `api/internal/vcs/vcs.go:Normalize` (read it at `/tb/Source/Personal/weaver/api/internal/vcs/vcs.go`): returns `https://<host>/<path>`, lower-case host without `www.`, non-ssh port kept, trailing `/` and `.git` dropped, github.com cut to `owner/repo`, GitHub `owner/repo` shorthand accepted. Path case is kept; callers compare with `strings.EqualFold`.
  - `const IndexFile = "MEMORY.md"`; `func ValidPath(rel string) bool` (Weaver's rules above; false for root `MEMORY.md` in any case, true for `sub/MEMORY.md`).
  - `type Connection struct{ URL, APIKey string }`; `func ParseConnection(url, apiKey string) (Connection, error)`; `var ErrBadConnection error`. URL: absolute `http`/`https`, host required, trailing `/` trimmed, any other path, a query, a fragment or userinfo refused; key must start `wvk_`. Error text never quotes either value.
  - `type Repository struct{ ID string `json:"id"`; URL string `json:"url"`; NamespaceSlug string `json:"namespace_slug"`; LoomWorkspace string `json:"loom_workspace"` }`
  - `type File struct{ Path, Content, ContentHash string }`; `type Set struct{ Files []File; Index string; EverWritten *bool }` (nil when the response has no `ever_written`)
  - `type Meta struct{ Workspace string `json:"loom_workspace,omitempty"`; Session string `json:"loom_session,omitempty"`; Agent string `json:"agent,omitempty"` }`
  - `type Client struct{…}`; `func NewClient(conn Connection, hc *http.Client) *Client` (nil `hc` → a client with a 5 s timeout)
  - `func (c *Client) Repositories(ctx context.Context) ([]Repository, error)` — pages `GET /api/v1/repositories?limit=100&cursor=…` while `meta.has_more`, at most 50 pages.
  - `func (c *Client) Memories(ctx context.Context, repoID string) (Set, error)` — `GET /api/v1/repositories/{id}/memories`, body capped at 150 MiB.
  - `func (c *Client) PutFile(ctx context.Context, repoID, path, content string, meta Meta) error` — `PUT …/memories/file?path=` (query-escaped), body `{content, loom_workspace, loom_session, agent}`; 200 and 201 are success.
  - `func (c *Client) DeleteFile(ctx context.Context, repoID, path string, meta Meta) error` — 204 and 404 with `error_key` `memory_file_not_found` are success.
  - Metadata over 200 bytes is cut at a UTF-8 boundary by the client.
  - `type APIError struct{ Status int; Code, Key, Message string }` (from `{"error":{"code","error_key","message"}}`), `func (e *APIError) Error() string`.
  - `type Outcome int`; consts `Transient`, `Unauthorized`, `RepoGone`, `Refused`; `func Classify(err error) Outcome`: non-`APIError` (network, timeout, decode) → `Transient`; 5xx and 429 → `Transient`; 401 → `Unauthorized`; 404 with empty `Key` → `RepoGone`; other 4xx → `Refused`.
  - `func RepoDir(globalDir, repoID string) string` = `<globalDir>/memory/<repoID>`; `func validRepoID(id string) bool` (`^[0-9A-Fa-f-]{1,64}$`: an ID from Weaver never becomes a path otherwise).
  - `type repoState struct{ RepoID string `json:"repo_id"`; Remote string `json:"remote"`; ImportDecided bool `json:"import_decided"`; Agreed map[string]string `json:"agreed"` }` at `<globalDir>/memory/<repoID>.json`; `loadRepoState(globalDir, repoID string) (repoState, bool, error)` (false, nil when missing); `saveRepoState(globalDir string, s repoState) error`.
  - `type pathIndex map[string]string` (physical repository root → repo ID) at `<globalDir>/memory/paths.json`; `loadPathIndex(globalDir string) (pathIndex, error)`; `savePathIndex(globalDir string, p pathIndex) error`.
- Produces (package `memsync/weavertest`, test-only helper):
  - `const Key = "wvk_test"`; `type Request struct{ Method, Route, Path string; Meta memsync.Meta }` (`Route` e.g. `"PUT file"`, `Path` the `?path=`)
  - `func New(t testing.TB) *Stub` (an `httptest.Server`, closed on cleanup; requires `Bearer wvk_test`, else 401)
  - `(s *Stub) URL() string`, `AddRepo(r memsync.Repository)`, `RemoveRepo(id string)` (later calls → bare 404), `SetFile(repoID, path, content string)`, `Files(repoID string) map[string]string`, `Requests() []Request`, `SetDown(bool)` (every route 503), `SetHang(d time.Duration)` (every route sleeps d first), `SetUnauthorized(bool)`, `RefusePath(repoID, path, key string)` (PUT → 400 with that `error_key`), `OmitEverWritten(bool)`.
  - Behaviour: implements the four routes with Weaver's shapes (`{data:…}` envelopes, `meta.has_more` paging at a page size the test can lower with `SetPageSize(n int)`), refuses root `MEMORY.md` with 400 `memory_index_not_storable`, returns 200 for an unchanged PUT, 404 `memory_file_not_found` for a missing DELETE, `ever_written` true once any file was ever stored, and an index of `- [<path without .md>](<path>)` lines sorted by path.

- [ ] **A1: Write the failing tests**
  - `TestNormalizeRemote`: every valid case of Weaver's `TestNormalize` (`api/internal/vcs/vcs_test.go:10-45`) gives Weaver's output, plus `git@GitHub.com:Acme/API.git` → `https://github.com/Acme/API`; `TestNormalizeRemote_Invalid`: every case of Weaver's `TestNormalize_Invalid` → `errors.Is(err, ErrInvalidRemote)`.
  - `TestValidPath`: true for `a.md`, `topic/x.md`, `a/b/c/d.md`, `sub/MEMORY.md`, `_x.md`; false for `MEMORY.md`, `memory.MD`, `.hidden.md`, `a b.md`, `a.txt`, `/a.md`, `a//b.md`, `../a.md`, `a/b/c/d/e.md`, `a\b.md`, a 256-byte name.
  - `TestParseConnection`: `http://localhost:8080/` → URL `http://localhost:8080`; refuses `localhost:8080`, `ftp://x`, `http://x/api/v1`, `http://x?a=1`, `http://u:p@x`, key `abc`; `assert.NotContains(err.Error(), "wvk_")` and not the URL.
  - `TestClient_…` against `weavertest`: `RepositoriesPagesUntilDone` (page size 2, 5 repos → 5), `MemoriesDecodesTheSetAndTheFlag` (with and without `ever_written`: `Set.EverWritten` nil when omitted), `PutSendsContentAndMeta` (stub `Requests()` shows the meta), `DeleteTreatsNotFoundAsSuccess`, `MetaIsCutTo200Bytes`, `SendsTheBearerAndNeverEchoesIt` (the stub's 401 error string has no key).
  - `TestClassify`: table over status/key → outcome as specified, plus `context.DeadlineExceeded` → `Transient`.
  - `TestRepoState_RoundTripsAndIsPrivate` (mode 0600, dir 0700), `TestRepoState_MissingIsNotAnError`, `TestRepoState_UnreadableIsAnError`, `TestPathIndex_RoundTrips`, `TestValidRepoID` (`../x`, `a/b`, empty → false).
- [ ] **A2: Run them to see them fail** — `loom job run -d "memsync tests" -- env CGO_ENABLED=0 go test ./memsync/...` → FAIL (undefined).
- [ ] **A3: Implement** the files above. `memsync/CLAUDE.md` states this package's rules in the root `CLAUDE.md` rule shape: imports (no `core`/`session`/UI; `session/claudetmp` allowed), never log or return the key, never write a hook payload to disk, a Weaver repo ID becomes a path only through `validRepoID`, each **Enforced** by the test named or **Convention**. `memsync/README.md` gives the package's facts (files, the client, the state files' layout).
- [ ] **A4: Run** the package tests, then `go vet ./memsync/...` and `go run ./tools/claudemd` through the queue → PASS.
- [ ] **A5: Commit** `[ADEVT-86] feat(memsync): Weaver client, remote matching, path rules and sync state`, staging `memsync/`.

---

### Task 2 (Package B): the syncer (mapping, launch load, import, poll, push, reports, notices)

**Files:**
- Create: `memsync/syncer.go` (types, `New`, worker loop, public methods), `memsync/mapping.go`, `memsync/load.go`, `memsync/importer.go`, `memsync/poll.go`, `memsync/push.go`
- Modify: `memsync/CLAUDE.md`, `memsync/README.md`
- Test: `memsync/syncer_test.go`, `memsync/mapping_test.go`, `memsync/load_test.go`, `memsync/importer_test.go`, `memsync/poll_test.go`, `memsync/push_test.go`

**Interfaces:**
- Consumes: everything Package A produces.
- Produces:
  - `type Options struct{ GlobalDir string; Notify func(text string); WorkspaceName func(configDir string) string; Remotes func(ctx context.Context, repoPath string) ([]string, error); HTTP *http.Client; PollEvery, Settle time.Duration; Now func() time.Time }` — zero `Remotes` → fetch URLs from `git remote -v` via `internalexec.GitCommand`; zero durations → the Global Constraints values; `Notify` is called on a goroutine of its own and may block.
  - `func New(o Options) (*Syncer, error)` — creates `<GlobalDir>/memory` (0700), loads `paths.json` (an unreadable one is an error: fail closed), starts the one worker goroutine, and starts polling every repository that has a state file.
  - `func (s *Syncer) Close()` — stops the worker; safe to call twice.
  - `func (s *Syncer) SetConnection(conn *Connection)` — nil disconnects; a new connection clears the 401 latch.
  - `type LaunchRequest struct{ RepoPath, ConfigDir, ClaudeConfigDir, Title string; Wait time.Duration }`; `type LaunchResult struct{ Dir string }` (symlink-resolved managed dir; "" when not mapped)
  - `func (s *Syncer) Launch(req LaunchRequest) LaunchResult`
  - `func (s *Syncer) Hookless(req LaunchRequest, reason string)` — never blocks; warns only if the repository maps.
  - `type Attribution struct{ Workspace, Session, Agent string }`; `func (s *Syncer) Report(dir, rel string, a Attribution) error` — never blocks; `ErrNotManaged` for a dir that is not a managed dir.
  - consts `LaunchWait = 5 * time.Second`, `AgentClaude = "claude"`, `AgentWatcher = "loom-watcher"`, `AgentImport = "loom-import"`.

**Behaviour the tests pin** (spec sections "Mapping", "The watcher", "Pushing", "Load at launch", "One-time import", "Launch warnings"):
- All sync state (the agreed map, refused shas, backoff, notice dedupe, list cache) is owned by the worker goroutine; public methods talk to it over channels. `Launch` with `Wait == 0` and `Report` and `Hookless` only send (non-blocking; a full queue logs and drops, since the poll finds the change again) and read a mutex-guarded copy of the path index.
- `Launch`: no connection → `LaunchResult{}`, no notice. `Wait > 0` → the worker maps (remotes, cached list ≤ 60 s old, match, tiebreak on `LoomWorkspace == WorkspaceName(ConfigDir)`), persists `paths.json` and the state's `Remote`, then loads (reusing a load of that repository finished ≤ 10 s ago); `Launch` returns once both finish or `Wait` runs out, with the dir when the repository mapped (the persisted mapping when mapping itself ran out of time). `Wait == 0` → the persisted mapping's dir at once, plus a queued background map-and-load.
- Load order exactly as the spec's steps 1–5; `MEMORY.md` written from `Set.Index` and never pushed; files written by temp file and rename; empty subdirectories pruned, never the dir itself.
- Import sources in order: `autoMemoryDirectory` from `<config>/settings.json` (`~/` expanded), then `<config>/projects/<claudetmp.DirName(physical repo root)>/memory` (skipped when `DirName` truncates), where `<config>` is `ClaudeConfigDir`, else `$CLAUDE_CONFIG_DIR`, else `~/.claude`. `EverWritten == nil` → no import, not decided, one notice per daemon run.
- Notices (exact text, `<title>` the session title):
  - `"<title>: memory not synced with Weaver (unreachable); using the local copy"`
  - `"<title>: memory not synced with Weaver: <reason>"` (Hookless)
  - `"Weaver refused Loom's key; memory sync is paused until Weaver sends a new one"` (401, once per connection)
  - `"memory sync: Weaver no longer has repository <remote>; its sessions launch unsynced"` (bare 404)
  - `"memory sync: Weaver refused <path> (<error_key or status>); it will be pushed again when it changes"` (Refused, once per path and sha)
  - `"memory sync: Weaver doesn't report whether <remote> ever had memories; the one-time import waits for a Weaver that does"`
  - `"memory sync: <path> could not be written (<err>)"` (load step 4)
  - `"memory sync: <state file> can't be read; <remote> is not synced until it can"`

- [ ] **B1: Write the failing tests** (each against `weavertest`, temp dirs, an `Options.Remotes` fake, `PollEvery`/`Settle` lowered to milliseconds; a notice recorder for `Notify`):
  - Mapping: `TestMapping_MatchesAcrossRemoteSpellings`, `TestMapping_NoMatchIsUnmappedAndLogged`, `TestMapping_SeveralCandidatesUseTheWorkspaceTiebreak`, `TestMapping_StillAmbiguousIsUnmapped`, `TestMapping_TwoRemotesOnDifferentReposIsUnmapped`, `TestMapping_ListIsCachedFor60Seconds`.
  - Launch: `TestLaunch_NoConnectionChangesNothing` (result "", no dir created, no request), `TestLaunch_MappedReturnsTheResolvedDirWithWeaversFiles` (dir is `EvalSymlinks(RepoDir(...))`, holds the stub's files and `MEMORY.md` == the stub's index), `TestLaunch_WaitIsBoundedWhenWeaverHangs` (`SetHang(time.Minute)`, `Wait` 200 ms → returns within 1 s), `TestLaunch_NoWaitUsesTheCachedMappingWithoutBlocking` (persisted mapping, stub hanging: returns at once with the dir), `TestLaunch_UnreachableWarnsAndKeepsTheDisk`, `TestLaunch_ReusesALoadFinishedWithin10Seconds` (two launches → one `GET memories`).
  - Load: `TestLoad_PushesPendingLocalChangesFirst`, `TestLoad_KeepsAnUnpushedLocalEditAndPushesIt` (agreed sha differs from disk and from Weaver → disk kept, PUT sent), `TestLoad_RemovesAFileWeaverDeleted`, `TestLoad_KeepsANewLocalFileAndPushesIt`, `TestLoad_NeverPushesMemoryMD`, `TestLoad_AFileThatCannotBeWrittenWarnsAndTheRestLoads` (a dir named `a.md` on disk where Weaver has file `a.md`), `TestLoad_PrunesEmptySubdirectories`.
  - Import: `TestImport_EmptyAndNeverWrittenImportsOnce` (second launch: no PUT from `loom-import`), `TestImport_EmptyButWrittenDoesNotImport`, `TestImport_FlagAbsentSkipsAndWarnsOnce`, `TestImport_SourceOrder` (user setting beats projects dir), `TestImport_SkipsMemoryMDAndInvalidNames`, `TestImport_PartialFailureIsRetriedNextLaunch`, `TestImport_NeverChangesTheSourceDir`.
  - Poll: `TestPoll_PushesAChangeAfterItSettles` (agent `loom-watcher`, no session), `TestPoll_WaitsForAFreshChangeToSettle`, `TestPoll_PushesADeleteAndTreats404AsDone`, `TestPoll_IgnoresMemoryMDHiddenAndTempFiles`, `TestPoll_SyncsSubdirectories`, `TestNew_PollsRepositoriesWithStateFromBoot` (a state file written before `New` → a change is pushed with no `Launch`).
  - Push: `TestPush_SkipsWhatWeaverLastSent` (echo: no PUT after load), `TestPush_RefusedIsWarnedOnceAndNotRetriedUntilChanged`, `TestPush_UnauthorizedPausesUntilANewConnection`, `TestPush_RepoGoneDropsTheMapping`, `TestPush_TransientBacksOff` (requests spaced ≥ the doubled interval).
  - Report: `TestReport_PushesAtOnceWithItsAttribution`, `TestReport_UnmanagedDirIsRefused`, `TestReport_NeverBlocks` (worker stalled on a hanging stub; `Report` returns immediately).
  - Hookless: `TestHookless_WarnsOnlyForAMappedRepository`.
  - State: `TestState_UnreadableStateLeavesTheRepositoryUnsyncedAndWarns`.
- [ ] **B2: Run them to see them fail** — `loom job run -d "memsync syncer tests" -- env CGO_ENABLED=0 go test ./memsync/...` → FAIL.
- [ ] **B3: Implement** the syncer files. One goroutine owns the state; the worker selects over the request channel, the report channel and a poll ticker. Hash with `crypto/sha256`, hex-encoded, compared with Weaver's `content_hash`.
- [ ] **B4: Run** the package tests and `CC=clang CGO_ENABLED=1 go test -race ./memsync/...` through the queue → PASS, no race.
- [ ] **B5: Update** `memsync/CLAUDE.md` with the syncer's rules (one owner goroutine; `Launch(Wait 0)`, `Report` and `Hookless` never block; nothing local is deleted unless its sha equals the agreed one; `MEMORY.md` never pushed; import only on `EverWritten == false`), each naming its test; `memsync/README.md` with the syncer's facts. Run the claudemd lint.
- [ ] **B6: Commit** `[ADEVT-86] feat(memsync): the syncer — mapping, launch load, one-time import, poll and push`.

---

### Task 3 (Package C): daemon plumbing (weaver.json, Core methods, integration route, status line, boot wiring)

**Files:**
- Create: `core/weaver.go`, `core/weaver_test.go`, `core/loop_notify.go`, `internal/web/weaver.go`, `internal/web/weaver_test.go`, `internal/daemon/memsync.go`
- Modify: `core/iface.go`, `core/loop_core.go`, `core/web.go` (`IntegrationView`), `core/load.go` (`Boot`), `core/requests_test.go` (if a precondition case applies), `internal/web/routes.go`, `internal/web/routes_test.go:1178` (`TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse`), `internal/daemon/serve.go:121-128`, `internal/cli/integration.go` (status), generated: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`
- Procedures to follow step by step: `docs/claude/adding-a-core-method.md`, `docs/claude/web-layer.md` ("Adding an API route", "The integration listener")

**Interfaces:**
- Consumes: `memsync.Connection`, `memsync.ParseConnection`, `memsync.Attribution`, `memsync.AgentClaude`, `memsync.New`, `memsync.Options`, `(*memsync.Syncer).SetConnection/Report/Close`.
- Produces:
  - In `core/iface.go`:
    - `ConnectWeaver(url string, apiKey string) error` — request (no `rpc:` comment): validates with `memsync.ParseConnection` (invalid → an error wrapping `ErrRefused`, text quoting neither value), writes `<global dir>/weaver.json` (`{"url","api_key","connected_at"}`, 0600, `config.AtomicWriteFile`), publishes, and calls the syncer's `SetConnection`.
    - `DisconnectWeaver() error` — removes `weaver.json`, publishes, `SetConnection(nil)`.
    - `ReportMemoryWrite(launch string, dir string, path string, agent string) // rpc:cast` — finds the instance with `m.instByLaunch(launch)` (`core/mod.go:470`); attribution `Session` = its `Title`, `Workspace` = `m.holding(inst).Name()` (`core/workspaces.go:23`, `core/workspace.go:80`), `Agent` = `agent` or `memsync.AgentClaude` when empty; an unknown launch keeps only `Agent`; then `Report(dir, path, attr)` (an `ErrNotManaged` is logged at debug and dropped).
  - `type MemorySyncer interface{ SetConnection(*memsync.Connection); Report(dir, rel string, a memsync.Attribution) error }` in `core/weaver.go`; `func (m *Model) UseMemorySync(s MemorySyncer)` (not a Core method; called before `Boot`).
  - `Boot` loads `weaver.json` after `initWeb` (`core/load.go:219-234`): missing → none; unreadable or invalid → left alone, `IntegrationView.Error`-style text in the new `WeaverError` field, a notice, and no connection (fail closed).
  - `IntegrationView` gains `WeaverURL string`, `WeaverConnectedAt time.Time`, `WeaverError string` (never the key).
  - `func (l *Loop) NotifyInfo(text string)` in `core/loop_notify.go` (`l.do(func(m *Model){ m.notifyInfo(text) })`); not a Core method, so it stays out of `core/loop_core.go`.
  - Web: `type weaverBody struct{ URL string `json:"url"`; APIKey string `json:"api_key"` }`; `func (l *Layer) putWeaver(c *call, body weaverBody) (struct{}, error)`; `func (l *Layer) deleteWeaver(c *call, _ struct{}) (struct{}, error)`; routes `PUT /api/v1/weaver` (`log: "weaver"`, `client: "putWeaver"`, `ok: 204`, `integration: true`) and `DELETE /api/v1/weaver` (`log: "weaver"`, `client: "deleteWeaver"`, `ok: 204`, `integration: true`); doc text: "`{url, api_key}`: Weaver's origin (no path) and a `wvk_` Loom Agent key, which the daemon stores and uses for memory sync; 204, or 400 with a text that quotes neither value." / "Forgets Weaver's URL and key; memory sync stops. 204." An `ErrRefused` → 400; anything else → 500.
  - `internal/daemon/memsync.go`: `func startMemorySync(globalDir string, notify func(string)) *memsync.Syncer` (nil and a logged warning when `memsync.New` fails) and `func workspaceNameFor(configDir string) string` (`config.LoadWorkspaceRegistry()`, the workspace whose `config.WorkspaceConfigDir(ws)` equals `configDir`; "" otherwise).
  - `serve.go`, right after `session.SetModSocket` (`internal/daemon/serve.go:121`): `syncer := startMemorySync(o.GlobalDir, notify)` with `defer syncer.Close()` when non-nil, where `notify` posts through an `atomic.Pointer[core.Loop]` (`loop.NotifyInfo`) and only logs before the loop exists; `model.UseMemorySync(syncer)` before `model.Boot()`; store the loop pointer right after `core.Start(model)`. (Package D adds `session.SetMemorySync` here.)
  - `loom integration status` prints `Weaver: connected to <url> since <time>`, `Weaver: not connected`, or `Weaver: <WeaverError>`.

- [ ] **C1: Write the failing tests**
  - `core/weaver_test.go`: `TestConnectWeaver_StoresPublishesAndConnects` (file mode 0600, content round-trips, `IntegrationView.WeaverURL` set, fake syncer got the connection, the key absent from the view and from the log), `TestConnectWeaver_RefusesBadInputQuotingNothing` (`errors.Is(err, ErrRefused)`; no file written), `TestDisconnectWeaver_RemovesAndDisconnects`, `TestBoot_LoadsWeaverJSON`, `TestBoot_LeavesABadWeaverJSONAloneAndSaysSo`, `TestReportMemoryWrite_AttributesTheLaunchsSessionAndWorkspace`, `TestReportMemoryWrite_UnknownLaunchStillPokesTheRepository` (attribution `{Agent: "claude"}` only), `TestReportMemoryWrite_EmptyAgentIsClaude`, `TestReportMemoryWrite_NoSyncerIsANoOp`.
  - The parity and wire tests the Core-method procedure names (`TestLoopForwardsEachMethodToItsNamesake`, `TestGenerated_IsFresh`, `TestMethods_CoverCore`, `TestProtocolReference`, `TestWire_EveryFieldSurvives` for the new `IntegrationView` fields).
  - `internal/web/weaver_test.go`: `TestPutWeaver_ForwardsAValidConnection`, `TestPutWeaver_RefusesBadInputWith400QuotingNothing`, `TestDeleteWeaver_Disconnects`, `TestWeaverRoutes_ServeOnTheIntegrationListenerWithAToken` (and 401 without one), `TestPutWeaver_NeverLogsTheKey`; extend `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse` with both routes.
  - `internal/cli`: `TestIntegrationStatus_ShowsWeaver` (connected, not connected, error).
  - `internal/daemon`: `TestWorkspaceNameFor_FindsTheRegisteredName` (and "" for the global dir).
- [ ] **C2: Run them to see them fail** — `loom job run -d "core/web/cli/daemon tests" -- env CGO_ENABLED=0 go test ./core/... ./internal/web/... ./internal/cli/... ./internal/daemon/...` → FAIL.
- [ ] **C3: Implement**, following the two procedures' checklists in order (declare, implement, forward, `go generate ./core/rpc`, `go test ./core/rpc -run TestProtocolReference -update`, the route entry, `go generate ./internal/web`). No `rpc.Protocol` bump (methods only added). The phone app calls neither route (integration-only); webshot needs no fixture unless `TestContract_…` demands one.
- [ ] **C4: Run** the four packages' tests, `go vet ./...`, and the race run on `./core/... ./internal/web/...` through the queue → PASS.
- [ ] **C5: Commit** `[ADEVT-86] feat(core,web,serve): Weaver connection, memory-write reports and the daemon's syncer`, staging the files above plus the generated ones.

---

### Task 4 (Package D): launch wiring and the hook (hooks settings, session seam, prepareHooks, wait opt-in, `loom memory hook`)

**Files:**
- Create: `session/memory_sync.go`, `session/memory_sync_test.go`, `internal/cli/memory.go`, `internal/cli/memory_test.go`
- Modify: `session/hooks/hooks.go`, `session/hooks/hooks_test.go`, `session/subagent_hooks.go:174-226` (`prepareHooks`), `session/instance.go` (one private field), `core/ops.go:31-36` (`startInst`) and `core/ops.go:238-252` (`resumeIfLoadingInst`), `internal/cli/join.go` (`Dial`), `main.go:422-444` (attach `cli.MemoryCmd`, wire `cli.Dial`), `internal/daemon/serve.go` (`session.SetMemorySync`)

**Interfaces:**
- Consumes: `memsync.LaunchRequest`, `memsync.LaunchResult`, `memsync.LaunchWait`, `memsync.ValidPath`, `core.Core.ReportMemoryWrite`, `flowExecutable` (`session/claude_flow.go:25`), `dialDaemon(globalDir, false, true, rpc.RoleCLI)` (`daemon_client.go:279`).
- Produces:
  - `session/hooks`: `hookCommand` gains `Async bool `json:"async,omitempty"``; `const EventPostToolUse = "PostToolUse"` (not added to `HookEvents`); `type MemoryHook struct{ Exe, Dir string }`; `func MemoryHookCommand(exe, launchID, dir string) string` returning exactly `'<exe>' memory hook --launch <launchID> --dir '<dir>'`; `func PrepareMemory(dir, autoMemoryDir, brief, guardCommand string, mem *MemoryHook) (string, error)` — `PrepareGuarded` becomes a call to it with nil; the launch ID is minted before the settings are written (launch-id still written last); a non-nil `mem` adds the entry `{"matcher": "Write|Edit", "hooks": [{"type": "command", "command": MemoryHookCommand(...), "timeout": 10, "async": true}]}` under `PostToolUse`; `mem` with an `Exe` or `Dir` failing `SafePath` is an error. `SettingsJSON`'s signature is unchanged (no memory entry).
  - `session`: `type MemorySync interface{ Launch(memsync.LaunchRequest) memsync.LaunchResult; Hookless(memsync.LaunchRequest, string) }`; `func SetMemorySync(ms MemorySync)` (process-wide `atomic.Pointer`, nil clears; mirrors `SetModSocket`); `func (i *Instance) SetMemoryLoadWait(d time.Duration)` (stored under `i.mu`, consumed and reset to 0 by the next `prepareHooks`).
  - `prepareHooks`: for a Claude program with a `ConfigDir`, when a `MemorySync` is set, builds `memsync.LaunchRequest{RepoPath: i.Path, ConfigDir: i.ConfigDir, ClaudeConfigDir: claudeConfigDir, Title: i.Title, Wait: <consumed wait>}`. The three early returns (Windows, the program's own `--settings`, a `'` in the hooks path) call `Hookless(req, reason)` with reasons `"no Loom hooks on Windows"`, `"the program passes its own --settings"`, `"a single quote in the hooks folder path"`. On the hooked path, `Launch(req)`; a non-empty `Dir` replaces `accountMemoryDir`'s answer (the user's own setting is overridden) and, when `flowExecutable()` names a `SafePath` binary, adds `&hooks.MemoryHook{Exe: exe, Dir: res.Dir}` (else the dir alone, logged `memory_sync.no_hook`). An empty `Dir` leaves today's behaviour byte for byte.
  - `core/ops.go`: `startInst`'s job and `resumeIfLoadingInst`'s job call `inst.SetMemoryLoadWait(memsync.LaunchWait)` immediately before `inst.Start(true)` / `inst.Resume(saveFunc)`. No other call site waits.
  - `internal/cli/join.go`: `var Dial func() (*rpc.Client, error)` — dials the running daemon only; main wires it to `config.GetGlobalConfigDir()` + `dialDaemon(g, false, true, rpc.RoleCLI)` (closing nothing it didn't open).
  - `internal/cli/memory.go`: `var MemoryCmd` (`loom memory`, `Hidden: true`) with subcommand `hook --launch <id> --dir <dir>`; `func runMemoryHook(in io.Reader, launch, dir string, report func(dir, rel, agent string) error)` — reads at most 16 MiB of stdin then drains the rest to `io.Discard`; decodes only `cwd`, `agent_type`, `tool_input.file_path` and whether `tool_response` is a JSON string (a failed call: skip); a relative `file_path` is joined to `cwd`; skips unless `filepath.Rel(dir, path)` stays inside and `memsync.ValidPath(filepath.ToSlash(rel))`; then `report(dir, rel, agentType)`. The command's `RunE` always returns nil (exit 0), whatever `Dial` or `report` returned.

- [ ] **D1: Write the failing tests**
  - `session/hooks/hooks_test.go`: `TestPrepareMemory_RegistersAsyncPostToolUseOnWriteAndEdit` (decode the settings: the entry's matcher `Write|Edit`, `async` true, timeout 10, command == `MemoryHookCommand(exe, <launch-id file's content>, dir)`), `TestPrepareMemory_NilAddsNoPostToolUse` (and the recorder's entries unchanged against `PrepareGuarded`'s output), `TestPrepareMemory_RejectsAQuoteInExeOrDir`, `TestMemoryHookCommand_Shape`.
  - `session/memory_sync_test.go` (a fake `MemorySync` recording requests): `TestLaunchProgram_MappedSessionGetsTheSyncedDirOverTheUsersOwn` (account `settings.json` sets `autoMemoryDirectory`; the hooks settings carry the synced dir and the `PostToolUse` entry), `TestLaunchProgram_UnmappedSessionKeepsTodaysSettings` (settings equal those with no `MemorySync` set), `TestLaunchProgram_NoMemorySyncKeepsTodaysSettings`, `TestLaunchProgram_HooklessMappedLaunchCallsHookless` (own `--settings` case: `Hookless` got the reason, `Launch` not called), `TestLaunchProgram_NonClaudeProgramNeverAsks`, `TestLaunchProgram_WaitIsConsumedOnce` (first launch carries `LaunchWait`, the second 0), `TestLaunchProgram_UnnamableBinaryKeepsTheDirWithoutTheHook`.
  - `core`: `TestStartInst_WaitsForTheMemoryLoad` and `TestResume_WaitsForTheMemoryLoad` (the instance's next launch request carries `memsync.LaunchWait`, through a fake `MemorySync` set with `session.SetMemorySync` and cleared after).
  - `internal/cli/memory_test.go`: `TestRunMemoryHook_ReportsAWriteInsideTheDir` (agent from `agent_type`), `TestRunMemoryHook_RelativePathJoinsCwd`, `TestRunMemoryHook_IgnoresPathsOutsideTheDir`, `TestRunMemoryHook_IgnoresMemoryMDAndInvalidNames`, `TestRunMemoryHook_IgnoresAFailedCall`, `TestRunMemoryHook_DrainsAHugeInput` (20 MiB in: returns, reader fully consumed), `TestMemoryHookCmd_ExitsZeroWithNoDaemon` (`Dial` returns `daemon.ErrNoDaemon`: `Execute` returns nil), `TestMemoryHookCmd_NeverJoins` (`Join` set to a func that fails the test if called).
- [ ] **D2: Run them to see them fail** — `loom job run -d "hooks/session/cli/core tests" -- env CGO_ENABLED=0 go test ./session/... ./internal/cli/... ./core/...` → FAIL.
- [ ] **D3: Implement** the changes above, then add `session.SetMemorySync(syncer)` / deferred `session.SetMemorySync(nil)` in `serve.go` beside `SetModSocket` (only when the syncer is non-nil).
- [ ] **D4: Run** the packages' tests, the race run on `./session/... ./core/...`, `go vet ./...`, and `GOOS=windows CGO_ENABLED=0 go build ./...` through the queue → PASS.
- [ ] **D5: Commit** `[ADEVT-86] feat(session,hooks,cli): synced memory dir at launch and the PostToolUse memory hook`.

---

### Task 5 (Package E): end to end, real Claude, docs

**Files:**
- Modify: `tools/fakeagent/agent.go` (new command), `tools/fakeagent/hooks.go` (matchers), `tools/fakeagent/agent_test.go`, `tools/fakeagent/hooks_test.go`
- Create: `e2e/memory_test.go` (build tag `e2e`), `session/claude_memory_sync_realclaude_test.go`, `docs/claude/memory-sync.md`
- Modify: `docs/claude/INDEX.md`, `docs/ARCHITECTURE.md`, `USAGE.md`, `session/CLAUDE.md` (the `accountMemoryDir` rule under "Accounts and launching"), `session/hooks/CLAUDE.md`

**Interfaces:**
- Consumes: `weavertest`, `memsync.RepoDir`, `hooks.PrepareMemory`, `hooks.MemoryHook`, the `e2e` helpers (`newSandbox`, `startLoom`, `createSession`, `sendToAgent`, `runLoom`, `sb.WaitFor`, `uiTimeout`: `e2e/e2e_test.go:22-207`, `e2e/daemon_test.go:193`), the real-Claude harness in `session/claude_memory_realclaude_test.go:33-170`.
- Produces:
  - fakeagent stdin command `write PATH TEXT`: writes TEXT plus a newline to PATH (relative to its cwd unless absolute, creating parent dirs), then fires `PostToolUse` with `tool_name` `Write`, `tool_input` `{file_path: <absolute path>, content: TEXT}`, `tool_response` `{type: "create", filePath: <absolute path>}`, and prints `fakeagent wrote <path>`. `usage` lists it.
  - fakeagent hooks honour matchers for tool events: an entry with matcher `""` or `"*"` always runs; a matcher made only of `[A-Za-z0-9_|]` runs when the tool name equals one of its `|` parts; any other matcher runs as today (fakeagent can't evaluate Claude's JavaScript regexes).

- [ ] **E1: fakeagent tests first** — `TestWrite_WritesTheFileAndFiresPostToolUse` (payload fields as above), `TestHooks_MatcherSelectsByToolName` (`Write|Edit` runs for `Write`, not for `Bash`; `""` runs for both), `TestHooks_RegexMatcherStillRuns`. Run (`go test ./tools/fakeagent/...` via the queue) → FAIL; implement; → PASS.
- [ ] **E2: The e2e test** `TestE2E_MemorySyncWithWeaver` in `e2e/memory_test.go`:
  1. Sandbox `fake-claude`; read the toy repo's origin (`git remote get-url origin` in the sandbox repo; `internal/devsandbox/toyrepo.go:79` sets it); a `weavertest` stub with one repo (`URL`: `memsync.NormalizeRemote(origin)`, `LoomWorkspace`: `devsandbox.WorkspaceName`) holding `seed.md`.
  2. `runLoom … integration enable --listen 127.0.0.1:<free port>`, `… integration token add weaver`, then `PUT /api/v1/weaver` with the token, the stub's URL and `weavertest.Key` → 204.
  3. `createSession(t, sb, "mem")`; the session's hooks `settings.json` has `autoMemoryDirectory` == `EvalSymlinks(memsync.RepoDir(<sandbox global dir>, id))` and a `PostToolUse` entry; the dir holds `seed.md` and `MEMORY.md`.
  4. `sendToAgent(t, sb, "write <dir>/new.md hello")` → within 10 s the stub records `PUT file new.md` with `Meta{Workspace: devsandbox.WorkspaceName, Session: "mem", Agent: "claude"}`.
  5. Write `<dir>/outside.md` from the test → `PUT file outside.md` with agent `loom-watcher`; remove `<dir>/seed.md` → `DELETE file seed.md`.
  6. Over the whole test: no request with path `MEMORY.md`, and no `PUT seed.md` (the echo of what Weaver sent).
  7. `stub.SetDown(true)`; `createSession(t, sb, "mem-down")` starts, and `sb.WaitFor("memory not synced with Weaver (unreachable)", uiTimeout)`.
  8. `stub.SetDown(false)`; `stub.RemoveRepo(id)`; `createSession(t, sb, "plain")` → its settings have no `autoMemoryDirectory` and no `PostToolUse`.
  Run `loom job run -d "e2e memory" -- env CGO_ENABLED=0 go test -tags e2e ./e2e/ -run TestE2E_MemorySyncWithWeaver -v` → PASS. Prove it can fail: temporarily drop the `PostToolUse` entry in `PrepareMemory`, see step 4 fail on the missing `claude` attribution, restore it.
- [ ] **E3: The opt-in real-Claude test** `TestRealClaude_MemoryHookFiresUnprompted` (gate `LOOM_TEST_REAL_CLAUDE=1`; skips without `tmux`, `claude`, `git`): a temp repo, a physical temp memory dir outside `~/.claude`, `hooks.PrepareMemory(hooksDir, memDir, "", "", &hooks.MemoryHook{Exe: <a temp sh script that copies stdin to a record file>, Dir: memDir})`, Claude launched with `--settings` on a private tmux server (reuse the `start` pattern of `TestRealClaude_AccountMemoryDir`; the trust dialog needs `Down` then `Enter` when `❯ No, exit` is selected; the server's `base-index` may be 1, so target the session, not `:0`), the same "save an auto-memory file named probe.md" prompt. Assert: the screen never shows `Do you want to`; `memDir/probe.md` exists; the record holds `"tool_name":"Write"` and `tool_input.file_path == memDir/probe.md`. (A manual probe on Claude 2.1.334 on 2026-12-04 showed exactly this.) Run it once locally with the gate set and say in the report that it passed or why not.
- [ ] **E4: Docs**
  - `docs/claude/memory-sync.md`: the pieces and where each lives, the managed dir and state files, the load order, what is never pushed, the error outcomes, how to try it with the stub, and that `PostToolUse` is now registered for mapped launches only (superseding the 2026-09-23 hook design's "not registered"). Row in `docs/claude/INDEX.md`.
  - `docs/ARCHITECTURE.md`: a "Memory sync with Weaver" section (syncer in the daemon, `weaver.json`, `<global>/memory/`), and the new files in its persistent-state list.
  - `USAGE.md`: what a mapped session does, the integration routes `PUT`/`DELETE /api/v1/weaver`, the `loom integration status` line.
  - `session/CLAUDE.md`: amend the `accountMemoryDir` rule so mapped sessions get the synced dir over the user's own setting (**Enforced** by `TestLaunchProgram_MappedSessionGetsTheSyncedDirOverTheUsersOwn` and `TestLaunchProgram_UnmappedSessionKeepsTodaysSettings`), pointing to the guide; stay within 20,000 bytes by moving supporting text into the guide.
  - `session/hooks/CLAUDE.md`: a rule that `PostToolUse` is registered only through `PrepareMemory`, matcher `Write|Edit`, async, and that its command writes no payload to disk (**Enforced** by `TestPrepareMemory_RegistersAsyncPostToolUseOnWriteAndEdit`, `TestPrepareMemory_NilAddsNoPostToolUse`).
  - Run `go run ./tools/claudemd -v` through the queue → within budgets.
- [ ] **E5: Final gates** through the queue: `CGO_ENABLED=0 go test -timeout 30m ./...`; `CC=clang CGO_ENABLED=1 go test -race ./...`; `CGO_ENABLED=0 go vet ./...`; `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` empty; `GOOS=windows CGO_ENABLED=0 go build ./...`; `go test -tags e2e ./e2e/...`. Report golangci-lint as skipped (the dev shell's v2 rejects the repo config).
- [ ] **E6: Commit** `[ADEVT-86] test(e2e,fakeagent),docs: memory sync end to end, real-Claude hook test, guides and rules`.
