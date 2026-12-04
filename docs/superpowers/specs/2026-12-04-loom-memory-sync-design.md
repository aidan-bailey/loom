---
status: approved
item: ADEVT-86
epic: ADEVT-18
---

# Loom memory sync and loading at launch (ADEVT-86)

## Intent

Weaver is becoming the source of truth for each repository's Claude Code memory (epic
ADEVT-18; the store and its API are ADEVT-85, merged in Weaver). This is the Loom half:
for a Loom session whose repository is a Weaver repository, Claude's auto-memory
directory becomes a directory Loom manages. Loom fills it from Weaver before Claude
starts and pushes every change Claude, or anyone, makes in it back to Weaver within
seconds. Claude keeps its native recall (it loads `MEMORY.md` and reads topic files on
demand); only where the files come from and go to changes. Later steps of the epic (the
audit page, curation, search) depend on Weaver actually receiving every memory write.

## Goals

- A Loom-launched Claude session whose repository's git remote matches a Weaver
  repository the Loom Agent user can see launches with `autoMemoryDirectory` pointing at
  that repository's Loom-managed dir, even when the user's own settings set another dir.
- At launch the dir holds Weaver's generated `MEMORY.md` and every live topic file.
- Every topic-file write or delete in the dir reaches Weaver within seconds, recorded
  with the Loom workspace, session and agent where Loom knows them.
- A repository's first synced launch imports the memories Claude used before into an
  empty store, once, and never again after the store is emptied on purpose.
- Weaver being down, misconfigured or unreachable never stops or delays a launch by
  more than a short bound; the user sees a warning.

## Non-goals

- Pulling Weaver edits into a running session's dir. Edits made in Weaver reach a
  machine at the next launch of a session of that repository.
- Sessions outside Loom (they keep Claude's default dir) and non-Claude programs.
- Syncing a session that gets no Loom hooks (Windows, a program that passes its own
  `--settings`, a `'` in the hooks path): it launches as today, with a warning.
- Handling a store path that is both a file and a directory (`a.md` and `a.md/b.md`):
  Weaver refuses it under ADEVT-99; Loom only logs and warns.
- A UI in the TUI or phone for memories. Launch warnings use the existing notice.

## Anti-goals

- Pushing `MEMORY.md`, or pushing back a file exactly as Weaver sent it (echo loops,
  noise versions).
- Deleting a local topic file that holds a change Weaver hasn't received.
- Writing a hook payload to disk: a `PostToolUse` payload carries the tool's whole
  input and output.
- Blocking the model's loop on a network call.
- Changing anything for a session whose repository isn't in Weaver.

## Constraints

- Loom's rules (root and package `CLAUDE.md`): the daemon's model owns state; fail
  closed; act on identity (launch ID, repository ID), never a guess; nothing silently
  lost; git through `internalexec.GitCommand`; no test touches the real `~/.loom`,
  daemon or tmux server.
- Every hook command reads its whole input and exits 0 (`session/hooks`).
- Claude exempts memory writes from permission prompts only under the dir's own
  spelling, and also checks the symlink-resolved path, so the managed dir is handed to
  Claude symlink-resolved (the account-memory fix, `accountMemoryDir`).
- Weaver's memory API as built (ADEVT-85): routes under
  `/api/v1/repositories/{repoId}/memories`; `Authorization: Bearer wvk_…`; `PUT
  /file?path=` body `{content, loom_workspace, loom_session, agent}` (metadata ≤ 200
  bytes each) → 201 created / 200 unchanged; `DELETE /file?path=` (same optional
  metadata) → 204, 404 `memory_file_not_found` when already gone; `GET /` →
  `{data:{files:[{path, version, version_id, content, content_hash, author,
  updated_at}], index, index_truncated}}`; errors `{"error":{"code", "error_key"?,
  "message"}}`, and a repository the caller can't see is a bare 404 with no `error_key`.
  Paths: ≤ 255 bytes, ≤ 4 `/`-separated segments, each `^[A-Za-z0-9_][A-Za-z0-9._-]*$`,
  ending `.md`; root `MEMORY.md` (any case) refused; content UTF-8 ≤ 256 KiB; ≤ 500 live
  files.
- Weaver's repository list, `GET /api/v1/repositories` (paged: `limit` ≤ 100, `cursor`,
  `meta.has_more`), returns each repository's `id`, `url`, `namespace_slug` and
  `loom_workspace`. `url` is stored normalised by Weaver's `vcs.Normalize`
  (`api/internal/vcs/vcs.go`): `https://<lower-case host without www.>/<path>` with no
  trailing `/` or `.git`, `owner/repo` only for github.com. One URL can exist in several
  namespaces.

## Decisions made with the owner (2026-12-04)

| Decision | Choice |
|---|---|
| Repository mapping | Match the git remote URL (work item). |
| A user's own `autoMemoryDirectory` | Override it for mapped Loom sessions (work item). |
| Existing memories | One-time import into an empty store (work item). |
| Telling "never had memories" from "emptied on purpose" | **Weaver flag**: `GET /memories` gains a field saying whether the repository ever had a memory file, deleted ones included. Needs a Weaver change (below). Picked over a Loom-side marker (re-imports after lost Loom state or on a second host) and over both. |
| Scope of the managed dir | **One per repository**, shared by every Loom session of it, as Claude's own dir is shared by every worktree today. Picked over one per session (exact attribution, but running sessions don't see each other's memories). |
| How Loom gets Weaver's URL and key | **Weaver pushes them** to a new route on Loom's integration API. Picked over a `loom weaver connect` CLI and over daemon env vars. Needs a Weaver change (below). |
| How the hook reaches the syncer | **Daemon RPC**: the hook runs a `loom` subcommand that calls a new daemon method; the syncer pushes at once. Picked over a note file in the hooks folder (no protocol change, ≤ 1 s later) and over the hook calling Weaver itself (every hook reads the key; two writers race on the sync record). |

## Approaches considered

For the push path (the one the owner picked is first):

1. **Hook → daemon RPC → per-repository syncer in the daemon, plus a polling watcher.**
   One owner for the Weaver key, the HTTP calls and the record of what Weaver has. Costs
   a new `core.Core` method and its generated wire.
2. **Hook drops a note file (path, agent, time) in the session's hooks folder; the
   syncer reads notes each tick.** No protocol change; notes survive a daemon restart.
   Up to a tick of extra latency.
3. **The hook pushes to Weaver itself.** Least daemon code, but every hook process reads
   the key and races the daemon's watcher on the sync record.

Also considered and dropped: carrying the write over the loom mod's socket (the mod runs
on Claude's early-access plugin API that nothing in CI exercises, and its rules keep it a
carrier with no file access); an fsnotify watcher (a new vendored dependency, a watch per
subdirectory, overflow handling, and a periodic rescan still needed; the dirs hold tens of
small files, so a stat poll is cheaper to get right).

## Design

### Pieces

- **A Weaver client** (Loom → Weaver): list repositories, get the memory set, put and
  delete a file. Bearer `wvk_…` key; a short per-request timeout (my call: 5 s).
- **A syncer** in the daemon, one worker goroutine serving every mapped repository
  (the codebase keeps goroutines few). It owns, per repository: the managed dir, the
  sync record, the poll, the push queue and the launch-time load.
- **A seam into `session`**: the daemon registers the syncer process-wide (as it does
  the mod socket with `session.SetModSocket`), and `prepareHooks` asks it, per launch,
  for the memory dir to hand Claude, the hook to register and any warning. `session`
  reaches the syncer only through an interface it declares (`session.MemorySync`),
  using the syncer package's plain request and result types; the syncer package
  imports nothing from `session` or `core`. (Amended by the plan: three Core methods,
  `ConnectWeaver`, `DisconnectWeaver` and `ReportMemoryWrite`.)
- **`loom memory hook`**: the `PostToolUse` hook's command.
- **Two new `core.Core` methods**: one the hook calls to report a memory write, one the
  integration route calls to store Weaver's URL and key (procedure:
  `docs/claude/adding-a-core-method.md`).
- **A new integration route** on Loom's integration listener for Weaver to push its URL
  and key (procedure: `docs/claude/web-layer.md`).

### Weaver connection (URL and key)

- Integration route `PUT /api/v1/weaver` (integration listener only, behind the
  integration bearer token; my call on the path), body `{"url": "<Weaver API base>",
  "api_key": "wvk_…"}`. `url` is Weaver's origin (scheme, host and optional port, as
  Weaver's `LOOM_AGENT_WEAVER_URL` holds it, e.g. `http://localhost:8080`); Loom appends
  `/api/v1/…` itself. A trailing `/` is trimmed; any other path, a query or a fragment
  is refused. `api_key` must start `wvk_`. 204 on success; 400 with a message that
  quotes neither value otherwise.
  `DELETE /api/v1/weaver` forgets them (204).
- The model stores them in a new file in the global config dir (my call: `weaver.json`,
  mode 0600, written atomically like the model's other files), and hands them to the
  syncer. Neither the key nor its hash is ever logged.
- `loom integration status` gains one line: whether Weaver has connected, its URL and
  when (my call: so the owner can check the push arrived without reading logs).
- With no connection stored, every launch behaves exactly as today, with no warning
  (logged once per daemon run).

### Mapping a session to a Weaver repository

- The repository's remotes come from `git remote -v` in the session's repository (fetch
  URLs). Each is normalised the way Weaver's `vcs.Normalize` does (scp-style, ssh and
  https forms; lower-case host; `www.` dropped; trailing `/` and `.git` stripped;
  non-ssh port kept; github.com cut to `owner/repo`) and compared case-insensitively with
  each Weaver repository's `url`. The Go port carries a table test built from Weaver's
  own `Normalize` cases.
- Candidates are every Weaver repository matching any remote. More than one: keep those
  whose `loom_workspace` equals the session's workspace name; still more than one, or
  several remotes matching different repositories → **not mapped**, and the log names
  the candidates (fail closed: never guess a repository). None → not mapped, logged
  ("no Weaver repository the Loom Agent can see has remote …").
- The repository list is cached in the syncer (my call: refreshed when older than 60 s
  at a launch). A mapping found is persisted in the sync state (below), so a launch while
  Weaver is down still uses the managed dir of a repository synced before. A repository
  never mapped launches as today when Weaver is down.
- An unmapped session behaves exactly as today: `accountMemoryDir` decides its dir.

### The managed dir

- `<global config dir>/memory/<repository id>/`, created 0700, handed to Claude
  symlink-resolved (`filepath.EvalSymlinks` of the created dir), so writes in it don't
  prompt. One dir per Weaver repository, shared by every Loom session mapped to it.
- For a mapped session `prepareHooks` puts this dir in the hooks settings'
  `autoMemoryDirectory`, overriding the user's own setting and skipping
  `accountMemoryDir`. The `session/CLAUDE.md` rule that forbids overriding the user's
  setting is amended to carve out mapped sessions, and a test pins both sides (mapped:
  overridden; unmapped with the user's own setting: still deferred to).
- Sync state per repository beside the dir (my call: `<global config dir>/memory/<repository
  id>.json`, outside the dir so Claude never sees it): the remote URL it was mapped
  from, whether the import has been decided, and per path the sha256 Loom and Weaver
  last agreed on ("agreed": what Weaver sent at a load, or what a push Weaver accepted
  carried). A state file that can't be read is left alone and that repository isn't
  synced until it can be (fail closed; nothing silently lost), with a warning.

### The hook (push path)

- The hooks settings of a mapped launch gain one entry: `PostToolUse`, matcher
  `Write|Edit`, `async: true`, a timeout (my call: 10 s), command
  `'<loom binary>' memory hook --launch <launch id> --dir '<managed dir>'`. The binary
  is the daemon's own (as for flow's guard); the launch ID is minted before the settings
  are written; the dir must pass `hooks.SafePath`. The recorder's matcher-free entries
  are unchanged. `PostToolUse` stays out of `HookEvents`.
- `loom memory hook` reads its whole stdin in memory (draining anything past a cap; my
  call: 16 MiB), takes `tool_input.file_path`, `cwd` and `agent_type`, and drops
  everything else unread. A relative path is joined to `cwd`. A path that is not inside
  `--dir`, is root `MEMORY.md`, or fails Weaver's path rules ends the hook with no
  daemon call. A failed tool call (`tool_response` a string) is ignored. Otherwise it
  calls the daemon's new method with the launch ID, the managed dir, the path relative
  to it and the agent. It only dials the daemon already running: it never starts, joins
  or replaces one (`cli.Join`'s spawn and `replaceGuard` stay out of it). It always
  exits 0, including when no daemon runs or the daemon refuses.
- The daemon accepts only a dir it manages, which names the repository. It maps the
  launch ID to its instance and hands the syncer the path with attribution:
  `loom_workspace` = the workspace's registered name (the name `loom session list` shows
  and Weaver's create request sends), `loom_session` = the session title, `agent` =
  `claude` for the main thread or the subagent's `agent_type` (my call). A launch ID no
  instance holds (a restored instance before its first hook scan adopts its ID, or a
  launch already replaced) still pokes that repository, attributed by agent alone. The
  syncer pushes the file at once if its sha differs from the agreed one.

### The watcher (poll)

- The syncer polls the dir of every repository with a sync state file, from the
  daemon's boot (so sessions restored after a daemon restart keep syncing without a
  launch) and of each repository from its first mapped launch, every second (my call),
  for the rest of the run, while a Weaver connection is stored: a walk of the dir comparing size
  and mtime, hashing only what moved. It ignores root `MEMORY.md`, anything that fails
  Weaver's path rules (hidden files, temp files, non-`.md`) and directories.
- A change whose mtime is under 2 s old waits for a later tick (my call): it lets the
  async hook's attributed report arrive first, and a Bash `>` mid-write settle.
- A file whose sha differs from the agreed one is pushed with `agent` = `loom-watcher`
  and no `loom_session` (in a shared dir the watcher can't tell which session wrote it);
  `loom_workspace` is left empty for the same reason. An agreed path missing from disk is
  deleted in Weaver. Empty subdirectories left behind are removed (never the dir itself).

### Pushing

- A push sends the file's content; Weaver's 200 or 201 makes its sha the agreed one.
- A delete sends `DELETE /file?path=`; 204 or 404 `memory_file_not_found` both drop the
  path from the agreed set.
- A path whose sha equals the agreed one is never pushed: that covers launch-time
  writes, echoes, and a write that changed nothing.
- Root `MEMORY.md` is never pushed by any path.
- Failures:
  - network error, timeout or 5xx: retried by later ticks with backoff (my call: doubling
    from 1 s to 60 s per repository);
  - 401: Weaver no longer accepts the key. One warning per daemon run, and pushes stop
    until a new connection is stored; nothing is dropped, since the poll finds the
    changes again;
  - bare 404 (repository gone or no longer visible): the mapping is dropped, a warning,
    and that repository's sessions launch as unmapped until it maps again;
  - any other 4xx (validation, including whatever key ADEVT-99 adds; 403
    `memory_write_forbidden`; 409 `memory_file_limit_reached`): logged and warned once
    for that path and content, and not retried until the file changes again (the syncer
    remembers the refused sha).
- Last write wins per file, as Weaver orders them.

### Load at launch

Every mapped launch asks the syncer to load the repository. Only a launch the model
runs in a job, off its loop (a start, `startInst`, and a resume), waits for it, up to a
bound (my call: 5 s overall); past the bound the launch goes ahead with the dir as it is
and the load finishes in the background. Every other launch (restarts and crash
restarts from the loop's tick and reconcile, the workspace terminal) gets the dir as it
is and a background load. Waiting is opt-in per call site, so a launch path added later
never blocks the loop by default. A load of the same repository that finished in the
last 10 s is reused rather than run again (my call: `Restart` composes its command
twice). Loads of one repository are serialized with its pushes in the syncer, in this
order:

1. **Push what's pending**: local topic files whose sha differs from the agreed one
   (edits made while no daemon ran, or that a failed push left), and agreed paths missing
   from disk (deletes).
2. **Fetch** `GET /memories`.
3. **Import** (once): if `files` is empty and Weaver says the repository never had a
   memory file, run the import (below), then fetch again.
4. **Write** each live Weaver file into the dir, atomically (temp file and rename),
   unless the local copy differs from the agreed sha (an edit Weaver hasn't got: push it
   instead; last write wins); record Weaver's `content_hash` as agreed. Write Weaver's
   `index` as `MEMORY.md`.
5. **Remove** local topic files that aren't live in Weaver and whose sha equals the
   agreed one (deleted in Weaver). A local file with no agreed entry, or one that differs
   from it, is a change Weaver hasn't got and is kept (step 1 pushes it).

Claude may edit `MEMORY.md` during a session; that copy is never pushed and the next
load overwrites it with Weaver's index.

If Weaver can't be reached at step 1 or 2, the load stops there: the dir stays as it
is, and the session launches on it with a warning. A file that can't be written at step
4 (for instance a path that is both a file and a directory) is logged and warned, and
the rest of the load carries on.

### One-time import

- Runs only when Weaver's fetch says the store is empty **and** has never had a file
  (the new Weaver flag). After a successful import, or a store already non-empty, the
  sync state records the import as decided and Loom never imports for that repository
  again, whatever the flag later says.
- A response without the flag (a Weaver older than its half of this work) means
  "unknown": no import, nothing recorded as decided, and one warning per daemon run
  saying the import waits for a Weaver that reports it (fail closed: an emptied store
  is never refilled on a guess).
- The source is the dir Claude used before for this session's account and repository,
  first that exists: the user's own `autoMemoryDirectory` from the account's
  `settings.json` (`~/` expanded), else `accountMemoryDir`'s answer, else
  `<CLAUDE_CONFIG_DIR, or ~/.claude>/projects/<key>/memory/` with the key Claude
  computes (`claudetmp.DirName` of the physical repository root).
- Every topic file there that passes Weaver's path rules is pushed (attribution:
  `agent` = `loom-import`, the launching session's workspace and title); root
  `MEMORY.md` and anything else is skipped and logged. A file Weaver refuses is logged
  and skipped. The source dir is only read, never changed.
- If the import fails part-way (network), it isn't marked decided; the next launch
  runs it again, and files already pushed come back 200 unchanged.

### Launch warnings

A warning is a `core.Notice` (Info) naming the session, sent once per launch, plus a
log line. Cases:

- Weaver couldn't be reached at load: "<title>: memory not synced with Weaver
  (unreachable); using the local copy".
- A mapped repository's session got no Loom hooks (Windows, its own `--settings`, `'`
  in the path): "<title>: memory not synced with Weaver: <reason>". The mapping is
  looked up for these launches only to decide whether to warn; nothing else changes.
- A refused push, 401, lost mapping, unreadable state, or a file the load couldn't
  write, as above (once per cause per daemon run, not per tick).

### Weaver side (ADEVT-131)

1. `GET /api/v1/repositories/{repoId}/memories` gains `"ever_written": bool` (my call on
   the name): true when any `memory_files` row exists for the repository, deleted ones
   included.
2. When Loom is configured (`LOOM_URL`), Weaver mints a long-lived user API key for
   `LOOM_AGENT_USER` (read and write, named e.g. "loom memory sync", revoking the
   previous key of that name) and sends it with its API base
   (`LOOM_AGENT_WEAVER_URL`) to Loom's `PUT /api/v1/weaver`, using its integration
   token; at startup, retried with backoff until Loom answers 2xx.
3. ADEVT-99 (refusing a file/directory path conflict) stays its own item.

Loom's half is built and tested against a stub Weaver and doesn't wait on this; the
real end-to-end check does.

### Tests

- **Stub Weaver**: an `httptest` server implementing the repository list (paged), the
  memory routes and their error shapes, recording each request with its metadata, with
  switches for down, 401, bare 404, a refused path and `ever_written` (true, false,
  absent).
- **Unit**: URL normalisation table (from Weaver's cases); mapping (one match, none,
  several with a workspace tiebreak, several without, two remotes disagreeing); the
  path rules; the sync record (agreed sha skip, delete with 404, refused sha not
  retried, backoff); the load order (pending pushes first, local unpushed edit kept, a
  file deleted in Weaver removed, `MEMORY.md` written from the index and never pushed);
  the import (empty and never written → imported once; empty but written → not; source
  dir order; `MEMORY.md` skipped; flag absent → no import, not decided); the hook
  command (drains and exits 0 with no daemon and starts none, a path outside the dir
  makes no call, a relative path, a failed tool call); the daemon's handling of a
  report (an unknown launch ID still pokes the repository; a dir it doesn't manage is
  refused); the poll resuming at boot for a repository with a state file; which launch
  paths wait for the load (start and resume do, the loop's restarts don't);
  `SettingsJSON` (the `PostToolUse` entry only for mapped launches, `async`, the matcher,
  the recorder's entries unchanged); `prepareHooks` (mapped overrides the user's setting,
  unmapped defers as today, hookless mapped warns); the integration route (validation,
  the file's mode, nothing logged).
- **End to end with `tools/fakeagent`**: fakeagent learns to write a file and fire
  `PostToolUse` for it, honouring the matcher, the way Claude does. A sandboxed daemon
  with the stub Weaver: a mapped launch gets the dir and Weaver's files; a write appears
  in the stub with session and agent; a file changed and one deleted outside Claude are
  pushed by the poll; an unmapped launch matches today's settings byte for byte; Weaver
  down → launch succeeds with a notice.
- **Opt-in real Claude** (`LOOM_TEST_REAL_CLAUDE=1`): Claude, launched with the
  settings Loom writes for a mapped launch, saves a memory; the hook fires with that
  path, and no permission prompt appears.

## Left to the builder

- Package layout and names (a new package for the client and syncer is expected; it
  must not import UI, and `session` reaches it only through the seam).
- The two `core.Core` methods' names and kinds, the route's handler, and the wire
  regeneration, following the two procedures named above.
- How the start job hands the launch's warning to the model for the notice, how a call
  site opts in to waiting for the load (a `LaunchEnv` field or a parameter), and how the
  model hands the workspace's registered name through the seam.
- Fitting the rules into the `CLAUDE.md` size budgets (`session/CLAUDE.md`,
  `core/CLAUDE.md` and `internal/web/CLAUDE.md` are near their caps): a new
  `docs/claude/` guide for the syncer, with rules trimmed to point at it, rather than a
  raised budget. The new package needs its own `CLAUDE.md`.
- Docs: `docs/ARCHITECTURE.md` (the syncer, the managed dir, `weaver.json`), `USAGE.md`
  (what a mapped session does, the integration route), the package `CLAUDE.md` rules the
  work changes or adds (`session`, `session/hooks`), and a note superseding the hook
  design's "`PostToolUse` not registered".
