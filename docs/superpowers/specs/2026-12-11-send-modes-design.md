# Send modes, and a list of messages not yet delivered (ADEVT-616)

## Intent

Weaver's agent chat (epic ADEVT-608) wants three ways to send to a loom
session while its Claude works, and wants to see, cancel and hurry what it
sent and Claude has not read yet. Today `POST /api/v1/sessions/{id}/send` and
`loom session send` have one way (the message runs once the turn ends) and
the waiting messages are invisible. ADEVT-617 builds the chat on this.

| Mode | Meaning |
|---|---|
| `when_finished` | Today's behaviour, and the default: runs once the session is idle |
| `next_step` | Claude reads it at its next step of the running turn |
| `now` | The running turn is stopped and the message is what Claude reads next |

## Goals

- A `mode` on the send body and `--mode` on `loom session send`; no mode is
  `when_finished` and behaves as today.
- The session object (and so the phone's stream, which carries session
  objects) lists the undelivered messages: id, text, mode, when queued, and
  whether it is still held.
- A held message can be cancelled or promoted to `now`; one already handed to
  Claude cannot, and is refused 409.
- A message leaves the list when it reaches the transcript.
- The routes and fields are in the generated API reference.

## Non-goals

- Interrupting a turn on its own (ADEVT-615) and an event stream for
  integrations (ADEVT-619).
- Editing a held message (ADEVT-623).
- Modes for job notices, watcher nudges, first prompts, Lua's `send_prompt`
  and slash commands: they keep today's path.

## Anti-goals

- A message delivered twice, or a cancelled one delivered.
- A message stranded: held for ever, or read only at some later unrelated
  turn.
- Policy in the TypeScript mod (`session/claudemod`'s rule: it is a carrier;
  the Go side is where the tests are).

## How Claude's mod API constrains it

Read from the type file Claude writes beside the mod
(`.claude-plugin/types/claude-code/index.d.ts`):

- `$.prompt.submit` (what the mod uses today) puts the prompt in Claude's own
  queue; a plugin's prompt runs once the session is idle. Nothing takes a
  queued prompt back out, so a message the mod has submitted can't be
  cancelled.
- `$.turn.abort({ turnId })` cancels the main loop's running turn (the id its
  `turn.start` gave), stopping its tools.
- A `tool.call` hook can attach `context` to a tool's result: one reminder the
  model reads right after that result.
- `$.session.append` adds a user row read at the loop's next request, but on
  a turn that ends first it waits for some later turn and can't be withdrawn,
  so it can strand a message. Not used.

## Approaches (where a `when_finished` message waits)

1. **The daemon holds it (picked by Aidan).** The daemon keeps the message in
   the link's outbox and offers it to the mod only once the mod says the main
   turn has ended. Cancel and promote are state changes in the model.
2. The mod holds it and submits it at the turn's end; cancel and promote are
   messages to the mod, racing the turn's end, and policy moves into
   TypeScript.
3. No cancel: keep today's path and refuse every cancel and promote. Drops two
   acceptance criteria.

## Design

### The model (`core`)

- `core.Message` gains `Mode SendMode` (`""`, `when_finished`, `next_step`,
  `now`; `""` is `when_finished`). An unknown mode is refused. A non-default
  mode is refused for a slash command (it runs through Claude's command
  queue, once idle) and for any origin but `OriginWeb` and `OriginCLI`.
- The mod reports the main loop's turn state. Its hello says `turns: true`
  (it reports turns and takes modes) with `busy` and a `turn` sequence; each
  main-loop `turn.start` and `turn.complete` posts an event `{kind: "turn",
  busy, turn}`; each inbox poll carries `busy` and `turn` too. The link keeps
  the state with the highest sequence (a new poller's hello resets it), so a
  stale poll the server re-runs after a wake can't undo a newer event, and a
  lost event heals at the next poll (within the server's 24 s hold).
- **Held** = a `when_finished` web or CLI message in the outbox of a link whose
  mod reports turns and says busy. `ModInbox` leaves held messages out; when
  the link turns idle, it pokes the poll and they go. Everything else is
  offered as today. A link whose mod does not report turns (an older mod, or
  pending before its hello) offers `when_finished` at once, as today, and
  then nothing it holds is cancellable.
- **Reply:** a message that is held when enqueued gets its `Reply` at once
  (it can wait a whole turn; the web's request would time out). Any other
  message gets it on `queued`, as today. The `Reply` names the message
  (`Reply.Message`, its id). A sender already answered hears a later failure
  as a `Notice` on its request instead of a second `Reply`.
- `next_step` and `now` to a live mod that does not report turns are refused
  at once ("its loom mod predates send modes: pause and resume it to relaunch
  it with the new mod"); one enqueued while the mod is pending is refused at
  the first inbox poll that finds the mod can't take it.
- `now` is refused while the session holds an open ask (`l.asks`): stopping
  the turn would cancel the question the person has to answer. Same rule as
  ADEVT-615 proposes.
- The undelivered list (`InstanceView.Undelivered []UndeliveredView`: `ID`,
  `Text` (as the sender wrote it, before a CLI message's "From" line), `Mode`,
  `Queued` (time), `Held`) holds web and CLI messages, not slash commands,
  oldest first, from the outbox and from a new list of messages the mod
  reported `queued` but not yet `started`. A message leaves it on `started`
  (its turn began, or it was attached to a step: it is in the transcript),
  `failed`, `complete`, cancel, or the link ending.
- New requests (`core/iface.go`, each running `admit` with `opSend`'s
  precondition): `CancelMessage(id, msg, req)` takes a held message out of the
  outbox (its waiting CLI sender gets a `Notice` that it was cancelled);
  `PromoteMessage(id, msg, req)` sets a held message's mode to `now` (same
  open-ask refusal) and pokes the poll. Either is refused when the message
  is no longer held ("already handed to Claude") or unknown, both as
  refusals (`ErrRefused`, so 409 on the web: my call, matching every other
  refusal the layer maps).
- Only a held message can be cancelled or promoted (ADEVT-608's decision:
  "Only a held one can be cancelled"). A `next_step` message is handed to
  the mod at once, so it is never held; ADEVT-617 shows it without cancel.
- **A message that dies** (the link ends, the mod goes, Claude drops it, the
  mod can't submit it) stays in the list marked `Failed` with the reason for
  10 minutes, then drops off (Aidan's choice), so a client can tell a lost
  message from a delivered one. A cancelled one leaves at once.
- **A lost entry:** one the mod reported `queued` that a turn which started
  after it completed without carrying is settled as failed ("loom lost track
  of it": a reloaded mod's kept `next_step` message, say), and its `--wait`
  sender is told (my call). Claude carries every queued prompt in the next
  turn and the mod claims kept `next_step` messages at the latest at turn
  end, so a carried message is always `started` by then.
- Every change to the list or to `Held` (a busy flip included) wakes clients,
  past `Model.noWake` (my call).

### The mod (`session/claudemod`)

The carrier rule gets one stated exception (my call), written into
`session/claudemod/CLAUDE.md` with the change: Go decides the mode and
composes both texts; the mod decides only *when* a `next_step` message goes
(the next main-loop tool result, else the turn's end), since only it sees
tool calls settle. Holding it in Go would cost a socket round trip on every
tool call.

- `ModMessage` gains `mode` (`""`, `next_step`, `now`) and, for `next_step`,
  `context`: the text the model reads after a tool result, composed in Go
  (the web's: "The person sent this while you were working:" and the text;
  the CLI's: the signed text under "A message arrived while you were
  working:").
- `next_step` with a main turn running: report `queued`, keep the message in
  the module, and on the next main-loop `tool.call` that settles without a
  deny attach every kept message's `context` to its result and claim them for
  the running turn (reported `started`, then `complete` with the turn). Kept
  messages left when the main turn completes are submitted as prompts (their
  `text`, as the person's words where `asUser`), so none strands. With no
  main turn running it is submitted as today.
- `now` with a main turn running: the turn is stopped with ADEVT-615's
  interrupt, built once there (a core `Interrupt` request and a mod inbox
  message that calls `$.turn.abort` on the tracked main turn, behind its own
  hello capability flag); the daemon puts the interrupt in the outbox first
  and the `now` message after it, ADEVT-615's ordering. With no turn running
  the interrupt reports idle and the message runs as a plain submit. Released
  `when_finished` messages go out only on the idle event after the
  interrupt, and the mod's turn-end flush of kept `next_step` messages waits
  until the rest of that inbox batch (the `now` message's submit included) is
  submitted, so the `now` message is what Claude reads first. With no main
  turn it is submitted as today.
- Turn-state events and the hello's fields as above. The protocol stays `v1`:
  every addition is an optional field an older daemon or mod ignores.
- Known limit: a held `when_finished` message waits for the turn to end, but
  when Claude's own queue starts another turn at once (a job notice, flushed
  `next_step` messages), the message can be held again behind that turn.

### The web layer and the CLI

- `POST /api/v1/sessions/{id}/send` takes `{text, mode?}`, a mode outside the
  three is 400, and answers `{id, notices}`: `id` is the message's.
- New integration routes, flagged `spec.integration` like `send`:
  `POST /api/v1/sessions/{id}/messages/{msg}/cancel` and
  `POST /api/v1/sessions/{id}/messages/{msg}/now`, 200 with notices, 409 with
  the model's words when the message is not held, 404 for no such session.
- The session object gains `undelivered: [{id, text, mode, queued, held,
  failed?}]` (always a list). Generated files are regenerated (`go generate
  ./internal/web`).
- `loom session send --mode when_finished|next_step|now`. Its output is
  unchanged, and `--wait` works with every mode (a held message's sender
  waits through the turn it waits behind, as today).

## Left to the builder

- Names of the private fields and helpers, and the exact refusal words
  (plain, naming no `loom` command for the web's).
- Whether the turn sequence is a counter or a timestamp.

## Not verified

- How Claude orders `$.turn.abort` and a submit right after it, and whether a
  plugin's `context` on a tool result is stored in the transcript as the
  module expects: only the opt-in real-Claude tests
  (`LOOM_TEST_REAL_CLAUDE=1`) can show it.
