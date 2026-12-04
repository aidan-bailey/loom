# memsync

The foundations of Loom's memory sync with Weaver ([spec](../docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md)): a repository's Claude memory directory is kept in step with Weaver's memory store, one managed directory per Weaver repository. This package holds what the syncer stands on and imports no model, UI or session code.

## Files

- `doc.go` — the package comment.
- `remote.go` — `NormalizeRemote` (a port of Weaver's `vcs.Normalize`: `https://<lower-case host without www.>/<path>`, non-ssh port kept, trailing `/` and `.git` dropped, github.com cut to `owner/repo`, `owner/repo` shorthand accepted; path case kept, so callers compare with `strings.EqualFold`) and `ErrInvalidRemote`.
- `paths.go` — `IndexFile` (MEMORY.md) and `ValidPath`: at most 255 bytes and 4 segments, each `^[A-Za-z0-9_][A-Za-z0-9._-]*$`, ending `.md`; root MEMORY.md in any case is refused, sub/MEMORY.md is fine.
- `weaver.go` — `Connection` and `ParseConnection`, the `Client`, its types (`Repository`, `File`, `Set`, `Meta`), `APIError` and `Classify`.
- `state.go` — `RepoDir`, `validRepoID`, the per-repository record and the path index.
- `weavertest/stub.go` — the stub Weaver for tests.

## The client

`NewClient(conn, hc)` sends `Authorization: Bearer <key>` (a nil `hc` is a client with a 5 s timeout). Replies are `{data: …}`; errors are `{"error":{"code","error_key","message"}}` and become `*APIError`.

| Call | Route | Notes |
|---|---|---|
| `Repositories` | `GET /api/v1/repositories?limit=100&cursor=` | follows `meta.has_more`; more than 50 pages is an error |
| `Memories` | `GET /api/v1/repositories/{id}/memories` | body capped at 150 MiB; `Set.EverWritten` is nil when the reply has no `ever_written` |
| `PutFile` | `PUT …/memories/file?path=` | body `{content, loom_workspace, loom_session, agent}`; 200 and 201 succeed |
| `DeleteFile` | `DELETE …/memories/file?path=` | 204, or 404 `memory_file_not_found`, succeeds |

`Meta` fields over 200 bytes are cut at a UTF-8 boundary. `Classify(err)` gives an `Outcome`: a non-`APIError`, a 5xx or a 429 is `Transient`; 401 is `Unauthorized`; a 404 with no `error_key` is `RepoGone` (a repository the key cannot see); any other 4xx is `Refused`. `ParseConnection` accepts an absolute `http`/`https` URL with a host and nothing else (a trailing `/` is trimmed) and a key starting `wvk_`; its errors never quote either.

## State files

Under `<globalDir>/memory/`, directory 0700, files 0600, written with `config.AtomicWriteFile`:

- `<repoID>.json` — `{repo_id, remote, import_decided, agreed}`: `agreed` maps a path to the content hash both sides last held. A missing file is "no state"; an unreadable one is an error.
- `paths.json` — a map from a repository's physical root to its Weaver repository ID.
- `<repoID>/` — the managed memory directory (`RepoDir`). A repository ID becomes a path only after `validRepoID` (`^[0-9A-Fa-f-]{1,64}$`).

## weavertest

`weavertest.New(t)` starts an `httptest` Weaver that requires `Bearer wvk_test` (`weavertest.Key`) and implements the four routes with Weaver's shapes: paged list (`SetPageSize`), root MEMORY.md refused with 400 `memory_index_not_storable`, 200 for an unchanged PUT, 404 `memory_file_not_found` for a missing DELETE, `ever_written` once any file was stored, and an index of `- [<path without .md>](<path>)` lines sorted by path. Switches: `SetDown` (503), `SetHang`, `SetUnauthorized`, `RemoveRepo` (a bare 404), `RefusePath`, `OmitEverWritten`. `Requests()` records each request with its writer metadata. A package that imports it tests in its external `_test` package.
