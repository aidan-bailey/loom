# memsync

Keeps a repository's Claude memory directory in step with Weaver's memory store: Weaver's remote-URL normalisation, its memory path rules, the client for its four routes, the sync-state files under `<globalDir>/memory/`, and the stub Weaver tests use (`weavertest`). Full reference in [`README.md`](README.md).

## Rules when modifying this package

- **Import no `core`, `session` (the pure `session/claudetmp` excepted), `app`, `ui`, `script` or `internal/web`.** The model owns sessions and calls the syncer; an import the other way makes a cycle and lets this package reach model state from a Weaver reply's goroutine. **Convention** — the cycle shows at build time, a reach into a held model object does not.
- **Never log, return in an error, publish or write to disk the Weaver API key, and never quote the Weaver URL or a git remote in an error.** The key opens every memory of its user, and a remote can carry a credential. **Enforced** for the client by `TestClient_SendsTheBearerAndNeverEchoesIt` and `TestClient_DownAndHangAreTransient`, for the connection by `TestParseConnection`, for remotes by `TestNormalizeRemote_InvalidNeverQuotesTheInput`; **Convention** for a new error.
- **Write a hook's payload nowhere.** A hook's stdin holds the session's prompts and transcript path, and a copy on disk outlives the session unreviewed. **Convention** — nothing fails; the payload just persists in a file.
- **Turn a Weaver repository ID into a path only through `validRepoID` (`RepoDir`'s callers, `loadRepoState`, `saveRepoState`).** The ID is the server's text; a `../` in it would write the managed directory, or a record, outside `<globalDir>/memory/`. **Enforced** by `TestValidRepoID` and `TestRepoState_RefusesAnIDThatIsNotSafeAsAPath`; **Convention** for a new path built from an ID.
- **Keep `ValidPath` and `NormalizeRemote` the same as Weaver's rules (`api/internal/service/memory_rules.go`, `api/internal/vcs/vcs.go`).** A path Loom pushes that Weaver refuses is a refused push forever, and a remote normalised differently never finds its repository, silently syncing nothing. **Enforced** by `TestValidPath` and `TestNormalizeRemote` (Weaver's own cases); a change in Weaver is unguarded.
- **Read the state files only through `loadRepoState` and `loadPathIndex`, and treat an error as "do not touch the directory".** A corrupt record read as empty would make the next sync re-import or re-delete files Weaver already holds. **Enforced** by `TestRepoState_UnreadableIsAnError` and `TestPathIndex_UnreadableIsAnError`.
- **Write state only through `saveRepoState` and `savePathIndex` (`config.AtomicWriteFile`, files 0600, directory 0700).** A torn record is unreadable and an open mode shares the sync record with other users. **Enforced** by `TestRepoState_RoundTripsAndIsPrivate` and `TestPathIndex_RoundTrips`.
- **Classify every client error with `Classify` before acting; treat a non-`APIError` as `Transient`, never as `Refused`.** A refused push is not retried, so a timeout read as a refusal drops the push for good. **Enforced** by `TestClassify`.
- **Return an incomplete repository list as an error, never as the pages read so far.** A repository missing from a truncated list looks unmapped and its sessions run unsynced with no message. **Enforced** by `TestClient_RepositoriesGivesUpAfterFiftyPages`.
- **Put every test that uses `weavertest` in the external `memsync_test` package.** `weavertest` imports `memsync`, so an in-package test using it is an import cycle; white-box tests of unexported state stay in `memsync`, and `testmain_test.go` isolates the loom dirs for both. **Enforced** by the build.

## Pointers

- [`README.md`](README.md) — the files, the client's calls and the state files' layout.
- [`../docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md`](../docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md) — the design, Weaver's API as built and the test plan.
