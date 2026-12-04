# memsync

Loom's memory sync with Weaver ([spec](../docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md)): a repository's Claude memory directory is kept in step with Weaver's memory store, one managed directory per Weaver repository, by one syncer in the daemon. The package imports no model, UI or session code (only the pure `session/claudetmp`).

## Files

- `doc.go` — the package comment.
- `remote.go` — `NormalizeRemote` (a port of Weaver's `vcs.Normalize`: `https://<lower-case host without www.>/<path>`, non-ssh port kept, trailing `/` and `.git` dropped, github.com cut to `owner/repo`, `owner/repo` shorthand accepted; path case kept, so callers compare with `strings.EqualFold`) and `ErrInvalidRemote`.
- `paths.go` — `IndexFile` (MEMORY.md) and `ValidPath`: at most 255 bytes and 4 segments, each `^[A-Za-z0-9_][A-Za-z0-9._-]*$`, ending `.md`; root MEMORY.md in any case is refused, sub/MEMORY.md is fine.
- `weaver.go` — `Connection` and `ParseConnection`, the `Client`, its types (`Repository`, `File`, `Set`, `Meta`), `APIError` and `Classify`.
- `state.go` — `RepoDir`, `validRepoID`, the per-repository record and the path index.
- `syncer.go` — `Syncer`, `Options`, `New`, `Close`, `SetConnection`, `Launch`/`LaunchRequest`/`LaunchResult`, `Hookless`, `Report`/`Attribution`/`ErrNotManaged`, the agent names and `LaunchWait`; the worker goroutine, its loop and its notices.
- `mapping.go` — `git remote -v` and matching a repository to Weaver's list.
- `load.go` — the launch-time load.
- `importer.go` — the one-time import and its source dir.
- `poll.go` — the poll's walk, the topic-file scan and pruning empty subdirectories.
- `push.go` — pushes, deletes, failure handling (refused, 401, repository gone, backoff).
- `dirid.go`, `dirid_unix.go`, `dirid_windows.go` — `checkDir`: whether a managed dir is missing or replaced (device and inode on Unix, none on Windows).
- `weavertest/stub.go` — the stub Weaver for tests.

## The client

`NewClient(conn, hc)` sends `Authorization: Bearer <key>` (a nil `hc` is a client with a 5 s timeout). Replies are `{data: …}`; errors are `{"error":{"code","error_key","message"}}` and become `*APIError`.

| Call | Route | Notes |
|---|---|---|
| `Repositories` | `GET /api/v1/repositories?limit=100&cursor=` | follows `meta.has_more`; more than 50 pages is an error |
| `Memories` | `GET /api/v1/repositories/{id}/memories` | body capped at 150 MiB; `Set.EverWritten` is nil when the reply has no `ever_written` |
| `PutFile` | `PUT …/memories/file?path=` | body `{content, loom_workspace, loom_session, agent}`; 200 and 201 succeed; content that isn't valid UTF-8 is never sent (a refused path, warned once per content) |
| `DeleteFile` | `DELETE …/memories/file?path=` | 204, or 404 `memory_file_not_found`, succeeds |

`Meta` fields over 200 bytes are cut at a UTF-8 boundary. `Classify(err)` gives an `Outcome`: a non-`APIError`, a 5xx or a 429 is `Transient`; 401 is `Unauthorized`; a 404 with no `error_key` is `RepoGone` (a repository the key cannot see); any other 4xx is `Refused`. `ParseConnection` accepts an absolute `http`/`https` URL with a host and nothing else (a trailing `/` is trimmed) and a key starting `wvk_`; its errors never quote either.

## State files

Under `<globalDir>/memory/`, directory 0700, files 0600, written with `config.AtomicWriteFile`:

- `<repoID>.json` — `{repo_id, remote, import_decided, import_started, agreed}`: `agreed` maps a path to the content hash (sha256, hex) both sides last held; `import_started` marks an import begun and not finished; `dir_id` is the managed dir's identity when `agreed` was last true of it. A missing file is "no state"; an unreadable one is an error.
- `paths.json` — a map from a repository's physical root to its Weaver repository ID.
- `<repoID>/` — the managed memory directory (`RepoDir`). A repository ID becomes a path only after `validRepoID` (`^[0-9A-Fa-f-]{1,64}$`).

## The syncer

`New(Options)` creates `<GlobalDir>/memory` (0700), reads `paths.json` (an unreadable one fails `New`), reads every `<repoID>.json` (an unreadable one is warned about and that repository left unsynced), and starts one worker goroutine. The worker owns all sync state: the connection, the repository list cache, the mapping, each repository's record, refused shas, backoff and which notices were shown. The methods talk to it over two buffered channels (jobs: launches and hookless lookups; reports) and read a mutex-guarded copy of the mapping; `Launch` with `Wait == 0`, `Hookless` and `Report` never block (a full queue logs and drops: the poll finds the change). `Notify` is called on a goroutine of its own, since the daemon's waits on its event loop, which calls `Report`. `Close` cancels any Weaver request in flight.

| Value | |
|---|---|
| launch wait (`LaunchWait`), Weaver request timeout | 5 s |
| poll (`Options.PollEvery`), settle (`Options.Settle`) | 1 s, 2 s |
| load reuse, repository list cache | 10 s, 60 s |
| backoff | one poll interval doubling to 60 (1 s to 60 s by default) |
| agents | `claude` (`AgentClaude`), `loom-watcher` (`AgentWatcher`), `loom-import` (`AgentImport`) |

- **Mapping** (`Launch`, `Hookless`): the repository's fetch remotes (`Options.Remotes`, default `git remote -v`), normalised, against Weaver's list compared case-insensitively. Candidates of different URLs map to nothing; several of one URL keep the one whose `loom_workspace` is `WorkspaceName(ConfigDir)` (never an empty name) and map to nothing unless exactly one does. When the remotes or the list can't be had, the persisted mapping (`paths.json`, keyed by the symlink-resolved repository path) is used. A match is persisted with the record's `remote`; a definite miss forgets the path's old mapping. `Hookless` maps without persisting and only warns.
- **Launch**: no connection is `LaunchResult{}` and no request (one log line per daemon run). `Wait > 0` returns once the map and load finish or `Wait` runs out (then the persisted mapping); `Wait == 0` returns the persisted mapping's dir at once and queues the map and load. `Dir` is the managed dir, symlinks resolved.
- **Load** (a launch's; one finished ≤ 10 s ago is reused): push what's pending (files whose sha differs from the agreed one, deletes for agreed paths gone), fetch, import once, then write each live Weaver file by temp file and rename unless the local copy differs from both the agreed sha and Weaver's (an edit Weaver hasn't got: pushed instead), write MEMORY.md from Weaver's index, and remove local files Weaver no longer has only when their sha is the agreed one, pruning the directories that leaves empty. If Weaver can't be reached the load stops and the launch is warned. Only the worker creates a managed dir (`Launch` returns its path). Before anything reads it, `checkDir` compares it with the last look (`os.SameFile`, and the record's `dir_id`): a dir missing or replaced holds none of the agreed files, so the agreed set is forgotten, nothing is deleted in Weaver, and the next load refills it. On a replacement the agreed entries whose file is still on disk with the agreed content are kept (a device number that changed under the same dir, after a reboot, must not push every local file over Weaver's newer copies). A walk that finds every agreed file gone, two or more, is read the same way (a dir made again with the old inode number), with the notice below.
- **Import**: runs when the store is empty and `EverWritten` is false, or when an import started and didn't finish (then only the paths Weaver lacks are pushed); any non-empty store or finished import records it decided. `EverWritten == nil` gets no import and no decision. Source: the account's `autoMemoryDirectory` (`~/` expanded), else `<config>/projects/<claudetmp.DirName(physical root)>/memory` (none when the key is cut short), `<config>` being `ClaudeConfigDir`, else `$CLAUDE_CONFIG_DIR`, else `~/.claude`. Only read; refused, unreadable and invalidly named files are logged and skipped.
- **Poll**: every repository with a record, from boot, while a connection is stored and its backoff allows: a walk comparing size and mtime and hashing what moved; a change younger than `Settle` waits; pushes as `loom-watcher` with no session or workspace; agreed paths gone from disk are deleted in Weaver. A walk that fails, or a dir that doesn't exist, pushes nothing. Empty subdirectories unchanged for `Settle` are removed, never the dir itself.
- **Report**: a write in a managed dir (either spelling), pushed at once with its attribution unless its sha is the agreed or a refused one. A dir that isn't managed is `ErrNotManaged`.
- **Failures**: transient (network, timeout, 5xx, 429) backs the repository off; 401 pauses every call until a new `SetConnection`; a bare 404 drops the mapping only when a fresh list also lacks the repository (else transient); another 4xx remembers the refused sha until the content changes.

Notices (each also logged): `<title>: memory not synced with Weaver (unreachable); using the local copy` and `<title>: memory not synced with Weaver: <reason>` per launch; once per daemon run and cause: `Weaver refused Loom's key; memory sync is paused until Weaver sends a new one` (per connection), `memory sync: Weaver refused <path> (<error_key or status>); it will be pushed again when it changes` (per path and sha), `memory sync: Weaver doesn't report whether <remote> ever had memories; the one-time import waits for a Weaver that does`, `memory sync: <path> could not be written (<err>)`, `memory sync: <state file> can't be read; <remote> is not synced until it can` (the repository ID stands in for the remote at boot); `memory sync: every memory file in <dir> vanished at once; nothing was deleted in Weaver (delete them there instead)` (per repository); and `memory sync: Weaver no longer has repository <remote>; its sessions launch unsynced` when a mapping is dropped.

## weavertest

`weavertest.New(t)` starts an `httptest` Weaver that requires `Bearer wvk_test` (`weavertest.Key`) and implements the four routes with Weaver's shapes: paged list (`SetPageSize`), root MEMORY.md refused with 400 `memory_index_not_storable`, 200 for an unchanged PUT, 404 `memory_file_not_found` for a missing DELETE, `ever_written` once any file was stored, and an index of `- [<path without .md>](<path>)` lines sorted by path. Switches: `SetDown` (503), `SetHang`, `SetUnauthorized`, `RemoveRepo` (a bare 404), `RefusePath`, `OmitEverWritten`. `Requests()` records each request with its writer metadata. A package that imports it tests in its external `_test` package.
