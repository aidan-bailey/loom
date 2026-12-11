# Interrupt a session's running turn (ADEVT-615)

## Intent

Weaver's agent chat needs a Stop (ADEVT-608, built in Weaver as ADEVT-617). Loom can send to a session, answer an ask, pause and kill it, but nothing ends the agent's current turn and leaves the session running. This adds that: the turn ends, the work done so far stays, the session stays alive and takes the next message, and messages already waiting are delivered next. ADEVT-616's `now` send mode (a message delivered and the turn interrupted) builds on it.

## Goals

- `POST /api/v1/sessions/{id}/interrupt` on the integration listener, flagged `spec.integration`, in the generated API reference.
- `loom session interrupt <title>`, so sessions can stop each other the same way.
- With no turn running, nothing changes and the answer says so; calling twice is safe.
- Refused while an ask or dialog is open: the person answers it instead.
- The session object and stream show that the turn ended by an interrupt.

## Non-goals

- A TUI key, a Lua function or a button in loom's phone app (the route is on the phone listener too, as every table route is, with no UI).
- Stopping shell commands the turn had running (below).
- A marker in Claude's transcript.
- The send modes and the list of undelivered messages (ADEVT-616).

## Anti-goals

- Never type Esc (or anything) into the pane to interrupt.
- Never interrupt with an ask open, and never fall back to pasting.

## What the spike found (Claude Code 2.1.337, real Claude, the mod's harness)

Two throwaway runs of `internal/modserver`'s real-Claude harness, outside the repo, compared the mod calling `$.turn.abort({turnId})` with Esc pressed in the pane:

| | Mod abort | Esc in the pane |
|---|---|---|
| Turn ends | ~0.25 s; `turn.complete` with `reason: 'aborted'` | ~0.25 s |
| A message queued behind the turn | runs next, as its own turn (1.5–3 s later) | dropped by Claude ("removed from the queue before it ran") |
| The next message loom sends | delivered | dropped ("the session was stopped and nobody has sent input since") until someone types in the terminal |
| A foreground shell command it was running | moved to the background, keeps running; its tool result reads "Command running in background with ID …", and when it ends Claude starts a turn on its own (a task notification) | killed; the model is told to stop and wait |
| Transcript | no interruption marker | `[Request interrupted by user for tool use]` |
| Claude's `Stop` settings hook | does not fire | does not fire |
| An open `AskUserQuestion` dialog | closed ("Interrupted · no answer saved"), but the mod never closed the ask it held, so loom still shows it | not tried |
| No turn running | the mod knows (`mainTurn` unset) and calls nothing | not tried |
| Subagents | the Agent tool runs every subagent in the background here, so the main turn ends as it launches one; an interrupt while the subagent works answers `idle`, and the subagent finishes (33 s later in the run) and its result starts a main turn on its own | not tried |

The validator (`claude plugin validate`) accepts a module that calls `$.turn.abort`.

## Approaches

1. **The loom mod calls `$.turn.abort` (chosen).** The daemon puts an interrupt in the launch's mod outbox; the mod aborts its tracked main-loop turn and reports whether one ran. Waiting messages keep flowing, the outcome is exact, and it goes through the same channel as every other delivery. Running shell commands carry on in the background, and no marker reaches the transcript.
2. **Press Esc in the pane.** The real Esc, with its marker and killed command, but Claude then drops what loom queued and refuses every loom message until a person types in the terminal, so Weaver's next message would fail; a second Esc on an idle prompt can open the rewind menu; and loom can't tell whether a turn ran. Ruled out.

Aidan chose, on 2026-12-11: accept and document that running commands finish in the background; show the interrupt through loom's own record rather than a transcript marker; and when only background work runs (subagents, shells), accept that Stop cuts nothing and say so in the answer.

## Design

### The request

A new `core.Core` request, `Interrupt(id InstanceID, req ReqID)` (no line comment in `core/iface.go`, as `Send`), served by `Model.Interrupt`. Its answer is a `Reply` with a new field `Interrupted bool`: true when a turn was cut, false when none was running. A new `requestOp`, `opInterrupt` ("interrupt"), shares `opSend`'s precondition (started, not Paused).

`Model.Interrupt` refuses, in this order, each with its own words (refusals match `ErrRefused`):

1. `admit` (no such session, not started, Paused).
2. A Loading session (starting, resuming or pausing), as `Send` refuses it.
3. A program other than Claude.
4. A launch whose mod is not live (`modLink.live != modLive`, pending included), naming `noModReason`'s causes; and a live mod whose hello did not say it can interrupt (an older mod: "pause and resume it to relaunch it with a loom mod that can"). `Interrupt` carries no origin, so its refusals have one wording for the CLI and the web alike, naming no `loom` command and no terminal to attach to (my call: an origin argument would widen the `Core` signature for wording alone). `noModReason`'s send-specific text ("loom session send reaches only Claude", "attach and type instead") is not reused as it stands.
5. An open ask the mod holds (`len(l.asks) > 0`, a subagent's included), or a session whose status is Prompting (a dialog the mod does not hold, such as an unpaired permission): "it is asking something: answer that instead". An abort closes Claude's question dialog without closing loom's ask, so this is a refusal, not a courtesy.

Otherwise it appends an interrupt to the outbox (`modMessage` with a new `interrupt bool`, its own random ID, the request) and pokes the poll. Behind messages already in the outbox, so a send followed by an interrupt delivers the message next: what ADEVT-616's `now` needs.

The Reply comes when the mod reports the outcome, not when it takes the interrupt. Unlike a send's, the interrupt's `queued` report only moves it from the outbox to `turning`.

### The mod protocol

- `ModHello` gains `Interrupt bool` (`json:"interrupt,omitempty"`): the mod can interrupt. An older mod sends none and is never handed an interrupt (it would submit one as an empty prompt).
- `ModMessage` gains `Interrupt bool` (`json:"interrupt,omitempty"`).
- No version bump: an older mod is never sent the field, and the server decodes a newer mod's hello leniently, as when `Agents` was added.
- The module (`session/claudemod/mod/hooks/register.ts`) handles an interrupt before its other kinds: reports `queued`; then `complete` with `reason: 'idle'` when `mainTurn` is unset; else calls `$.turn.abort({ turnId: mainTurn })` and reports `complete` with `reason: 'aborted'` and the turn ID, or `failed` with the rejection's text. It never retries or judges; the model decides.
- `$.turn` joins the module's allowed reach (the rule in `session/claudemod/CLAUDE.md` and `allowedCalls` in `TestRealClaude_ValidatesTheMod`), and the hello says `interrupt: true`.

### Settling the outcome

- `complete`/`aborted`: Reply `{Interrupted: true}`, and the instance's last interrupt time is set to now.
- `complete`/`idle`: Reply `{Interrupted: false}`. Nothing else changes. When the instance's subagent list (`InstanceView.Subagents`) holds an agent that is not idle, the Reply carries a notice saying no turn was running and that background work is still going and will report when it finishes (loom's status reads Running for such a session, so the person needs to know why Stop did nothing).
- An interrupt's `complete` and `failed` are settled on their own path: never through `modComplete`'s `Answered`, and never through `modFailed`'s fallback (which would hand an outbox message to `withoutMod`).
- `failed`: refuse the request with Claude's words ("Claude would not interrupt the turn: …"). Its only known cause is a turn that ended between the mod's check and the call, which the mod's turn hooks make a very narrow window.
- A link that ends or is given up (`endLink`, `modGone`, the daemon's stop) with an interrupt still in the outbox or awaiting its outcome refuses it ("the session stopped before the interrupt reached it", in `endLink`'s words). It is never pasted and never replayed on a later launch.
- A sender waiting on the cut turn (`send --wait`) already gets `Answered` with `Reason: "aborted"`.

### The record

`InstanceView.Interrupted time.Time`: when loom last interrupted the session's turn; zero for none. Kept in the model's memory per instance, cleared when the session relaunches, not written to `state.json`. The web session object gains `interrupted_at` (RFC 3339, omitted when zero), so the stream carries it with the session's next update and `GET /api/v1/sessions/{id}` returns it. Weaver places its "interrupted" note in the conversation by that time.

Status: the abort fires no `Stop` hook, as Esc fires none. Loom's status comes back from Running through the roster (`claude agents --json`, every `rosterInterval`), as it does after an Esc today; a message waiting behind the turn starts its own turn at once anyway. No new status source.

### The route

`POST /api/v1/sessions/{id}/interrupt`, one entry of `Layer.routes()` with `integration: true`, `log: "interrupt"`, `client: "interrupt"`, no body (as pause takes none). It needs the Reply's `Interrupted`, so it goes through the call path that returns the Reply, not `call.act`, which keeps only the notices. It answers 200 `{interrupted, notices}`; 409 with the model's words for a refusal; 404 for a session the token didn't create, as every `{id}` route; 503 for a stopping daemon, or for a token when the outcome takes longer than `replyWait`. Its doc says that it cuts the main turn only: shell commands that turn was running, and subagents (which run in the background), carry on, and Claude reports each when it finishes, in a turn a later interrupt can cut. Regenerate with `go generate ./internal/web`; the new route and field are additions only.

### The CLI

`loom session interrupt <title>` in `internal/cli`, beside `send`, with `-w`. It prints `interrupted <title>'s turn` or `<title> had no turn running; nothing changed`, exits 0 for both and 1 for a refusal, with the model's words on stderr. An interrupt of the wait (Ctrl-C) says whether the daemon had already taken the request. The loom-context prompt (`session/loom_context_sessions.md`) lists it with pause, resume and kill, and its guidance becomes "Interrupt, kill, pause or resume a session only when the user asks". It goes on no per-launch allow list, as pause, resume and kill don't. `USAGE.md` describes it.

## Tests

- core: each refusal (the list above, with the open-ask and Prompting cases on both sides); `aborted`, `idle` and `failed` mapped to their Replies; the record set only on `aborted`; an interrupt queued behind a send keeps its place; `endLink` and `modGone` refuse a pending interrupt; an older mod's link is refused. The new `Core` method's generated wire and state-view cases (`core/CLAUDE.md`'s task for adding a `Core` method).
- modserver: an interrupt message reaches the inbox as `interrupt: true`.
- claudemod: `TestModule_SpeaksThisProtocol` pins the hello's `interrupt: true`.
- web: the route, its statuses and the 404 for another token's session; `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse`; the generated reference fresh.
- cli: both outputs, a refusal's exit code.
- Opt-in real Claude (`LOOM_TEST_REAL_CLAUDE=1`): `TestRealClaude_InterruptsATurn` in `internal/modserver`: a turn running a foreground command is aborted (`aborted`), a message queued behind it runs next, an interrupt with no turn reports `idle`.

## Known behaviour, documented rather than fixed

- Shell commands the turn was running finish in the background, and Claude starts a turn to report each one.
- Subagents run in the background, so an interrupt while only they work answers "no turn running" (with the notice above); each one's result starts a turn a later interrupt can cut.
- Loom shows Running until its next roster poll after an abort with nothing queued.
- The mod's `idle` rests on the turns its own module instance saw start. A module reloaded in the middle of a turn would answer `idle` while the turn runs. The mod is written once per launch and loads before the first turn, so this needs a hand-edited module; accepted, not cross-checked (my call).
- The open-ask check runs when the request arrives. A question dialog that opens in the milliseconds before the mod's abort is closed by Claude while loom's ask stays open (the spike's finding).
- Separate from this work: after a person presses Esc in a session's terminal, Claude drops what loom had queued and refuses loom's messages until someone types there. That already affects `loom session send` and the phone; it should get an item of its own.

## Left to the builder

- Where the per-instance record lives (on the instance's mod link or beside it), as long as a relaunch clears it and `ViewForTest` carries it.
- The exact refusal wording, within the existing web and CLI wording rules (a web refusal names no `loom` command).
- Whether `Reply.Interrupted` stays a bool or becomes a small struct.
