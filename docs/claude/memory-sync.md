# Memory sync with Weaver

For a Loom session whose repository is a Weaver repository, Claude's auto-memory directory is a directory Loom manages: filled from Weaver before Claude starts, and pushed back to Weaver within seconds of every change. Read this before changing how a launch gets its memory dir, the `PostToolUse` hook, or the daemon's syncer. The design is [`../superpowers/specs/2026-12-04-loom-memory-sync-design.md`](../superpowers/specs/2026-12-04-loom-memory-sync-design.md); the package facts are in [`../../memsync/README.md`](../../memsync/README.md).

## The pieces

| Piece | Where |
|---|---|
| The syncer (one worker goroutine in the daemon: mapping, load, poll, push), the Weaver client, the state files | `memsync/` |
| A stub Weaver with failure switches, for tests | `memsync/weavertest/` |
| The Weaver connection (`weaver.json`), the model's `ConnectWeaver`, `DisconnectWeaver` and `ReportMemoryWrite` | `core/weaver.go` |
| `PUT` and `DELETE /api/v1/weaver`, on the integration listener and, as every `integration: true` route, on the owner-paired phone listener | `internal/web/weaver.go` |
| The seam: `session.MemorySync`, registered process-wide with `session.SetMemorySync`; `prepareHooks` asks it per launch (`memoryForLaunch`) | `session/memory_sync.go`, `session/subagent_hooks.go` |
| The `PostToolUse` entry, registered only by `hooks.PrepareMemory` | `session/hooks/hooks.go` |
| `loom memory hook`, the entry's hidden command | `internal/cli/memory.go` |
| fakeagent's `write PATH TEXT` and its matcher-aware hooks | `tools/fakeagent/` |
| The end-to-end test and the opt-in real-Claude test | `e2e/memory_test.go`, `session/claude_memory_sync_realclaude_test.go` |

`memsync` imports no `core`, UI or `session` code (only the pure `session/claudetmp`); `session` reaches the syncer only through its own interface.

## The managed dir and its state

- The dir is `<global dir>/memory/<repository id>/`, one per Weaver repository and shared by every Loom session of it, handed to Claude symlink-resolved so its writes need no permission.
- Beside it, outside the dir so Claude never sees them: `<global dir>/memory/<repository id>.json` (the remote it was mapped from, whether the one-time import is decided, and per path the sha256 Loom and Weaver last agreed on) and `<global dir>/memory/paths.json` (a repository's physical root to its Weaver ID, so a launch while Weaver is down still finds the dir).
- `<global dir>/weaver.json` (mode 0600) holds Weaver's URL and key. Neither the key nor its hash is ever logged, shown or put in an error.

## What a launch does

1. No Weaver connection stored: the launch is as it was before, with no warning.
2. The syncer maps the session's repository: every `git remote -v` fetch URL, normalised as Weaver's `vcs.Normalize` does, against Weaver's repository list. Several repositories of one URL are told apart by the workspace's name; two remotes naming different repositories, or no match, map to nothing, and the launch is as before.
3. A mapped launch gets the managed dir as `autoMemoryDirectory`, over the user's own setting and over `accountMemoryDir`'s answer, plus the `PostToolUse` hook.
4. A start or resume (the model's jobs, off its loop) waits up to 5 s for the load; every other launch (a restart from the loop's tick, a reconcile, the workspace terminal) gets the dir as it is and a background load. A load finished in the last 10 s is reused.
5. The load pushes what is pending, fetches, imports once, writes each live Weaver file, writes Weaver's index as MEMORY.md, and removes local files Weaver deleted whose sha is the agreed one.

A repository with no remote Weaver knows, or a session that gets no hooks, behaves as before; the second also warns (`<title>: memory not synced with Weaver: <reason>`).

## What is never pushed

- Root MEMORY.md (Weaver generates it), by any path.
- A file whose sha equals the agreed one: launch-time writes, the echo of what Weaver sent, a write that changed nothing.
- Anything failing Weaver's path rules: more than 255 bytes or 4 segments, a segment off `^[A-Za-z0-9_][A-Za-z0-9._-]*$`, a name not ending `.md`, hidden and temp files.
- A hook payload is never written to disk: it carries the tool's whole input and output.

## How a write reaches Weaver

- **The hook.** `PostToolUse` on `Write|Edit`, async, 10 s timeout, runs `loom memory hook --launch <id> --dir <dir>`. It reads all of stdin (draining past 16 MiB), takes `tool_input.file_path`, `cwd` and `agent_type`, drops the rest, and calls the running daemon with the path relative to the dir. It never starts or joins a daemon and always exits 0. The daemon attributes the write: the workspace's registered name, the session title, and agent `claude` (or the subagent's type).
- **The poll.** Every second the syncer walks each managed dir, hashing only what moved. A change under 2 s old waits, so the hook's attributed report arrives first. A change nobody reported is pushed as agent `loom-watcher` with no session, and an agreed path gone from disk is deleted in Weaver.

## Failures

| Weaver says | What the syncer does |
|---|---|
| Down, a timeout, 5xx or 429 | Backs the repository off (1 s doubling to 60 s); a load stops and the launch warns `(unreachable); using the local copy` |
| 401 | One warning per connection; pushes stop until a new connection is stored; nothing is dropped, the poll finds the changes again |
| A bare 404 | Drops the mapping once a fresh list also lacks the repository; its sessions then launch as unmapped |
| Any other 4xx | Warns once per path and content, and doesn't retry until the file changes |

An unreadable state file leaves that repository unsynced, with a warning. A Weaver that doesn't report `ever_written` gets no import and no decision, with one warning.

## Trying it by hand

Tests use the stub, not a real Weaver. In a test, `weavertest.New(t)` serves the routes; `AddRepo` registers the repository (its `URL` is `memsync.NormalizeRemote` of the session's remote), `SetFile` seeds a file, `Requests` records each call with its metadata, and `SetDown`, `SetHang`, `SetUnauthorized`, `RefusePath`, `OmitEverWritten` and `SetPageSize` switch the failures on. Against a loomdev sandbox (never the real daemon): turn the integration API on and mint a token (`loom integration enable --listen 127.0.0.1:<port>`, `loom integration token add weaver`), then `PUT /api/v1/weaver` with `{"url": "<stub URL>", "api_key": "<weavertest.Key>"}` and the token as a bearer. `loom integration status` shows the Weaver line. `TestE2E_MemorySyncWithWeaver` (`e2e/memory_test.go`) does exactly this.

## Traps

- **The opt-in real-Claude tests pin what the unit tests assume.** `TestRealClaude_AccountMemoryDir` pins the account memory key and the unprompted write in the resolved dir; `TestRealClaude_MemoryHookFiresUnprompted` pins that Claude runs the `PostToolUse` hook for a write in the managed dir with no permission prompt. Both need `LOOM_TEST_REAL_CLAUDE=1`.
- **`PostToolUse` is registered for mapped launches only.** The 2026-09-23 hook design left it out of the settings; `hooks.PrepareMemory` now adds it, and only when handed a `MemoryHook`. An unmapped launch's settings must stay as they were, byte for byte.
- **A toy repository's local origin maps to nothing.** `NormalizeRemote` refuses a filesystem path, so the e2e test sets the sandbox repository's origin to an https URL first.
- **The load is reused for 10 s.** A test that expects the second launch to meet Weaver down must wait that out, or it reads the first load's result.
- **fakeagent can't evaluate Claude's matcher regexes.** It runs a hook whose matcher holds anything but letters, digits, `_` and `|`; a matcher that depends on a regex's meaning is only tested by the opt-in real-Claude tests.
- **A real-Claude test runs as the default account.** The test binary's `CLAUDE_CONFIG_DIR` is an empty temp dir (Claude is logged out there), so the test launches Claude with `env -u CLAUDE_CONFIG_DIR`, on a private tmux server.
