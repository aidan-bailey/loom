---
status: approved
date: 2026-12-03
---

# Close a session from Weaver and export its chats

Weaver (ADEVT-34, its side ADEVT-40) wants a "close session" action on a work item: loom ends the session,
and Weaver archives the session's chats against the item so they can be read after the session is gone.
This is loom's side (ADEVT-39): what the integration listener must offer so Weaver can do that.

## Intent

Weaver's Agent tab shows a live session's conversation through loom's turns route, with a renderer ported
from loom's app (`web/src/components/agent/AgentConversation.tsx` in Weaver). Once a session is killed its
record is gone, every `{id}` route answers 404, and the conversation can no longer be read: the chats live
only in Claude's project dir (deleted by Claude a month after the last write) and in loom's chat archive zip,
which no route serves. Weaver needs to take a copy before the session goes: a copy it can show with the
renderer it already has, and a complete one for the record.

## Goals, non-goals, anti-goals

- **Goals.** Weaver can close a session it created; before it does, it can read every conversation and
  subagent of the session as turns JSON, and download the raw chats as a zip.
- **Non-goals.** No new close semantics: close is the existing kill. No record of a closed session is kept
  for Weaver; no retrieval after the kill. No Weaver code (ADEVT-40). No change to the phone app.
- **Anti-goals.** A response that buffers a whole chat history in the daemon's memory (one session's project
  dir here holds 611 conversations and 1.2 GB). A route that lets a token read a session it did not create.
  Anything that moves, edits or deletes Claude's files.

## Constraints

- Every new route is flagged `spec.integration`, so `integrationAuthed` checks the token and the session's
  `CreatedBy` before the handler runs; the phone listener serves the same routes behind `authed`.
- The app's JSON only grows (`TestContract_FieldsOnlyGrow`); the generated files (`gen.ts`,
  `docs/specs/web-api.md`, `internal/web/api.fields`) come from `go generate ./internal/web`, and the app
  bundle is rebuilt because it holds `gen.ts`'s `api` object.
- New `Core` requests follow `docs/claude/adding-a-core-method.md`. Adding methods and optional fields needs
  no `rpc.Protocol` bump (`core/rpc/rpc.go`).
- A `Job` reads no model state; the model's reads of Claude's files run in jobs, as `ReadTurns` does.
- Chats are copied, never moved or edited, and every chat archive path comes from `ClaudeChatArchiveDir`
  (`session/CLAUDE.md`).

## Approaches

Chosen with the owner on 2026-12-03.

| Question | Options | Chosen |
|---|---|---|
| What "close" does | (a) the existing kill as it is; (b) a close that refuses a dirty tree or unpushed commits unless forced | **(a)**: close is `POST /api/v1/sessions/{id}/kill`, already on the integration listener |
| When Weaver gets the chats | **Export, then kill**: new read routes, Weaver fetches and then kills; **close keeps a receipt**: a close route that remembers the chat zip until Weaver fetches it; **kill returns the chats** | **Export, then kill**: no new stored state, every step retryable, a crash mid-way leaves the session alive. The receipt costs a persisted record type and lifetime rules; returning chats in the kill's response loses them with the session if the response is lost, and lifecycle calls from an integration caller turn 503 after `replyWait` |
| Format | turns JSON; the raw transcripts as a zip; both | **Both**: turns JSON for Weaver's renderer, the zip for the complete record (it holds what the turns view drops and what Claude's cleanup deleted) |

## Weaver's close sequence (the contract)

All on the integration listener, with the token that created the session.

1. `POST /api/v1/sessions/{id}/pause`, unless its `status` is already `Paused` or `Recoverable` (Pause refuses
   a Recoverable session, whose agent is dead, with a 409; Kill accepts it). The agent stops, so nothing is
   written after the copy; Pause also refreshes loom's chat archive. A 503 means the pause is still running:
   poll `GET /api/v1/sessions/{id}` until `status` is `Paused`.
2. `GET /api/v1/sessions/{id}/chats`: the index of every conversation and subagent transcript.
3. For each conversation, `GET /api/v1/sessions/{id}/turns?of=<conversation>` and then `&before=<earlier>`
   until `earlier` is null; for each subagent, the same with `&agent=<agent>` added.
4. `GET /api/v1/sessions/{id}/chats/archive`: the zip. A 504 means the snapshot is still being written: retry
   after at least 30 s.
5. `POST /api/v1/sessions/{id}/kill`.

Each step reads or changes nothing Weaver has not already copied, so Weaver can retry from any step; a session
Weaver never killed is still in loom with its chats.

## 1. The index: `GET /api/v1/sessions/{id}/chats`

Answers `chatsJSON`:

```json
{
  "conversations": [
    {"id": "0c2e09a6-…", "entrypoint": "cli", "current": true,
     "started": "2026-12-03T08:01:02Z", "updated": "2026-12-03T09:40:00Z", "bytes": 31260000}
  ],
  "agents": [
    {"id": "ad317605489c29a51", "conversation": "0c2e09a6-…", "type": "general-purpose",
     "description": "…", "state": "finished", "started": "2026-12-03T08:10:00Z", "bytes": 1200000}
  ]
}
```

- **What it lists.** Every `<uuid>.jsonl` directly in the session's Claude project dir, and every
  `<uuid>/subagents/agent-<id>.jsonl` under it, read from the live files.
- **`entrypoint`** is Claude's own value from the file's first record that carries one (`cli` for an
  interactive session, `sdk-cli` for a headless `claude -p` run such as flow's agents), `""` when none does.
  Most of a flow-heavy session's conversations are `sdk-cli`; Weaver can show `cli` ones first.
- **`current`** marks the conversation the session's launch named (`Instance.ClaudeSession`).
- **`started`** is the first record's timestamp (zero when it has none), **`updated`** the file's mtime,
  **`bytes`** its size. An agent's `type`, `description` and `state` come from its sidecar as
  `transcript.AgentInfo` reads them.
- **Order.** Conversations and agents by `started`, then by `id`.
- **The project dir** is the dir of the transcript the launch named when that dir exists, else the dir under
  the account's `projects/` that the worktree path encodes to (`claudetmp.Locate`), the same lookup Pause and
  Kill archive from (`session/claude_chat.go:chatDir`, which becomes an `Instance` method both use).
- **Nothing found.** No transcript recorded and no dir that the worktree encodes to (the account's
  `projects/` missing, ENOENT, counts as none): 200 with both lists empty, since the session never wrote a
  chat. Several dirs match, or `projects/` or the dir cannot be read for any other reason: refused with the
  model's text (409), since an empty answer would let Weaver kill a session whose chats it never copied.
  `claudetmp.Locate` answers only a bool today, so it gains a variant that tells none from several from a
  failed read.

## 2. Reading any conversation: `of` on the turns route

`GET /api/v1/sessions/{id}/turns` gains an optional query field `of`: the conversation to read, an `id` from
the index. Without it the route reads the current conversation as today. With it, `transcript.Query.Of` names
the file `<project dir>/<of>.jsonl`; `agent` then reads that conversation's subagent
(`<project dir>/<of>/subagents/agent-<agent>.jsonl`). Paging (`before`, `after`), the page bounds and the JSON
are unchanged.

- `of` must be a Claude session ID, a lowercase UUID (`8-4-4-4-12` hex), checked by a new
  `transcript.ValidConversationID` in the web layer (400) and again in the model, so it can never name a path
  outside the project dir. One that names no file in the project dir is
  refused (409, the model's text), as a missing transcript is today.
- `of` works when the launch named no transcript, as long as the project dir is found as section 1 finds it.

## 3. The zip: `GET /api/v1/sessions/{id}/chats/archive`

A download, not JSON: loom's chat archive zip of the session (`claudetmp.Snapshot` of the project dir, the
file Pause and Kill write), refreshed first, as `application/zip` with
`Content-Disposition: attachment; filename="<archive name>.zip"`.

- **Refresh.** The model snapshots the project dir with reason `export` (`archiveClaudeChat`), which writes
  nothing when nothing changed since the last snapshot (after a pause, nothing has), and answers with the
  zip's path. A snapshot keeps every entry an earlier one held, so the zip also holds transcripts Claude's
  cleanup has since deleted.
- **Serving.** The web layer opens the file and streams it with `serveFile` (`http.ServeContent`, so a
  `Range` request resumes a download), as the worker source route streams a path `WorkerSource` names. The
  open file is what is served: a later snapshot renaming a new zip into place does not disturb it.
- **Nothing to export.** No project dir found: refused (409) with the model's text. A snapshot that fails:
  refused with its error.
- **Slow first snapshot.** A large, never-snapshotted dir can take longer than `replyWait` (30 s): the route
  answers 504 and the job finishes on its own, so a retry finds the zip written and answers at once.
- **Overlapping exports** are not coalesced *(my call)*: each `ExportChats`
  starts its own snapshot job, and two at once each write their own partial file and rename it into place,
  so the zip is right either way. The cost is duplicate work, only when Weaver skipped the pause (which
  already snapshots) and retried a 504 sooner than the 30 s the contract asks.

## 4. Model and wire

- `Core.ReadChats(id InstanceID, req ReqID)`: a request (no line comment), admitted as `opReadChats`
  (`"read the chats of"`), whose job lists the project dir; `Reply.Chats` (`transcript.Index`) carries the
  answer.
- `Core.ExportChats(id InstanceID, req ReqID)`: a request admitted as `opExportChats`
  (`"export the chats of"`), whose job snapshots and answers `Reply.ChatArchive` (`ChatArchive{Path, Name
  string; Bytes int64}`).
- `transcript.Query` gains `Of string`; `Model.ReadTurns` resolves the path from it.
- Both new ops share `opReadTurns`'s precondition: refused on a workspace terminal and on a session whose
  program is not Claude; every status is allowed, Paused included.
- The project dir and the files are read in the job, never on the loop.

## 5. Routes and docs

- The three routes (`chats`, `chats/archive`, and `turns` already) carry `integration: true`.
  `TestRoutes_TheIntegrationFlagIsOnTheSevenAndNothingMutatingElse` (`internal/web/routes_test.go`) lists the
  flagged set and asserts no flagged entry is a `page`; it gains the two routes, its page assertion allows
  `chats/archive` alone (a read-only download, not an HTML page) *(my call)*, and since the set is no
  longer seven its name changes, with the rule in `internal/web/CLAUDE.md` that names it and the "flag only
  safe routes" paragraph of `docs/claude/web-layer.md`.
- **CLAUDE.md budgets.** `internal/web/CLAUDE.md` (19,984 of 20,000 bytes) and `core/CLAUDE.md` (19,965) have
  no room: a rename or a new rule there is paid for in the same edit by moving supporting sentences into
  `docs/claude/web-layer.md` or another guide, never by raising a budget.
- `chats` is a `typed` entry answering `chatsJSON`; `chats/archive` is a `page` entry (a download, as
  `worker/binary` is) whose doc says so.
- `go generate ./internal/web`; rebuild the app bundle; `internal/web/README.md`, `core/README.md` and
  `docs/claude/web-layer.md` ("the seven") updated.
- Every log line names the action (`chats`, `chats_archive`) and never a transcript's content.

## 6. Tests

- Index: conversations and agents listed with their fields and order; `entrypoint` from the first record that
  has one; `current` on the launch's; no dir is an empty answer; two matching dirs and an unreadable dir are
  refusals.
- Turns `of`: another conversation's pages and its subagent's; a malformed `of` is 400, an unknown one 409;
  without `of` the route answers as before.
- Archive: the zip streamed with its headers and `Range`; a second export with nothing changed writes no new
  zip; no project dir is 409; the snapshot's path comes from `ClaudeChatArchiveDir` (a configured
  `claude_tmp_archive_dir` included).
- Integration: the new routes answer the creating token and 404 another token's or a phone's session; the
  flagged-set test.
- The precondition: a workspace terminal and a non-Claude session refused for both new requests; a paused
  session served.

## Left to the builder

File placement within `session/transcript`, `session` and `core`; the names of the JSON types beyond those
fixed here; how `Locate`'s "none" is told from "several" (a variant returning a count is fine).
