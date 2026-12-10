# An event stream for integrations (ADEVT-619)

Short design, approved by the owner in the session on 2026-12-11.

## Intent

Weaver learns what a loom session is doing by polling: the open agent chat reads turns every 5 s and a worker reads session states every 30 s. Loom pushes events over `GET /api/v1/stream`, but only to a paired device. This adds a server-sent event stream on the integration listener so Weaver (ADEVT-620) can relay changes to the open agent chat within a second and drop its polls to a slow fallback.

## Goals

- An integration token receives events for the sessions it created, and nothing about any other session.
- A status change, an opened or closed ask, and a new or grown turn each produce an event within a second.
- A client that reconnects catches up without a gap.
- The route and its events are in the generated API reference (`docs/specs/web-api.md`).

## Non-goals

- The undelivered message list. It does not exist yet; ADEVT-616 builds it and adds its own event to this stream.
- Any change to the device stream (`GET /api/v1/stream`), its events or its snapshot.
- A stream for the phone app's conversation, which keeps its 5 s poll.
- Replay of missed events.

## Anti-goals

- A token learning that another caller's session exists, by an event, a count or a timing.
- A stream that holds the drain, or a watcher that costs anything while no stream is open.

## What exists today

- State and asks already reach the web layer's sinks as `core.ViewsChanged`, whose `InstanceView`s carry `Status`, `Asks` and `CreatedBy`; hook scans run every 250 ms and asks are event-driven.
- Nothing signals a transcript record written mid-turn. Loom learns only that a turn started (`UserPromptSubmit`) or ended (`Stop`).
- `GET /api/v1/sessions/{id}/turns?after=<turn id>` re-reads only the file's tail from that byte offset, and a turn's `id` never changes.
- `integrationMux` mounts only route-table entries flagged `spec.integration`, behind `integrationAuthed`; the device stream is mounted on the phone mux directly and is not in the table.
- The generator knows one events table (`streamEvents()`), with the device stream's path hard-coded in the reference's text.

## Approaches

1. **One stream per token, signals for turns, state carried (picked).** `GET /api/v1/integration/stream` covers every session the token created. Session state is small and already built, so its event carries it; a turn event says only where the transcript now ends, and the client reads `turns?after=`. Weaver holds one connection for both the chat and its state worker.
2. **One stream per session** (`GET /api/v1/sessions/{id}/stream`). Ownership comes free from `integrationAuthed`, but it costs a connection per open chat and leaves the 30 s state worker polling.
3. **Events carry the turns.** No second read, but a growing turn is rebuilt and resent on every write, the stream then needs the turns route's page limits and Markdown trees, and a reconnect still needs the read route.

The owner picked 1.

## Design

**Route.** `GET /api/v1/integration/stream`, mounted on the integration listener only, behind `integrationAuthed`; the phone listener does not serve it. It has no `{id}`, so the stream filters by `CreatedBy == <token name>` itself. HEAD is 405, as on the device stream.

**Events.**

| Event | Data | When |
|---|---|---|
| `snapshot` | `{build, sessions: [{session, turns}]}` | first, always |
| `session` | `{session, turns}` | a session of the token appears, or its state changes |
| `turns` | `{session, conversation, end}` | the session's transcript grew, or its conversation changed |
| `gone` | `{session}` | a session of the token is no longer there |
| `ping` | `{}` | every `pingEvery` (20 s) |
| `bye` | `{}` | the layer is stopping |

- `session` (inside `snapshot` and `session`) is the same `sessionJSON` the session route answers, so status, group, wait and asks arrive together and a client has one shape to parse.
- `turns` inside `snapshot` and `session` is the cursor `{conversation, end}`, or null for a session with no transcript; `end` is the transcript's size in bytes up to its last complete line.
- An ask opening or closing is a `session` event: the asks are in the session's state.

**Reconnect.** Nothing is replayed and no `Last-Event-ID` is read. The snapshot holds every owned session's state and cursor; a client compares them with what it holds, reads `turns?after=` for each session whose cursor moved, and drops sessions the snapshot no longer lists. Because each event carries whole state or an absolute offset, a missed event is repaired by the next one or by the snapshot.

**Turn detection** (my call). `core.InstanceView` gains the session's transcript path and conversation ID, which change only at `SessionStart`. The stream part runs one watcher goroutine that, every 250 ms, stats the transcript of each session some open stream owns, and sends `turns` when the size or the conversation differs from what it last sent. It stats nothing while no stream is open. It is not a sink: file I/O stays off the drain. The path never leaves the daemon; the JSON carries only the conversation ID and the offset.

**Limits.** At most 4 streams per token (the oldest ends when a fifth opens) and 16 in all, counted apart from the device stream's caps; a stream that falls `streamQueue` events behind is ended and reconnects. Each frame's write is bounded at `streamWriteTimeout`. A stream ends without a `bye` when its token is removed.

**Structure.** A new part, beside `hub`, in its own file (`internal/web/integration_stream.go`): a sink that keeps the owned sessions per token from `ViewsChanged`, plus the watcher. It reuses `sseFrame` and the frame-writing loop of `serveStream`, lifted into a shared function without changing what the device stream sends.

**Reference.** The contract gains a second events table for this stream; the generator writes it as its own section of `docs/specs/web-api.md` naming its route, as its own `gen.ts` interface, and as namespaced `api.fields` lines, leaving every existing line as it is.

## Tests

- Ownership: two tokens and a phone-made session; each stream's snapshot and events name only its token's sessions, and `gone`/`session` never fire for another's.
- Timing: a status change, an opened ask and an appended transcript record each reach the stream within a second (with the part's intervals at their real values in one test).
- Reconnect: change state and append to the transcript while no stream is open; the next snapshot's state and cursor show both.
- The device stream: its existing tests pass unchanged, and its events table and frames are as before.
- Auth: a cookie is 400, a bad bearer 401, the phone listener answers 404 for the path, a removed token's stream ends.
- The generated files are fresh and `TestContract_FieldsOnlyGrow` passes.

## Left to the builder

- The names of the new types and of the view's two fields.
- How the watcher learns a token was removed (the published token list, or the auth check at the ping tick).
