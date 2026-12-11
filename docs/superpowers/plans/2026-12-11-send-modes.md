# Send modes and the undelivered list Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A `mode` on loom's sends (`when_finished`, `next_step`, `now`) and a per-session list of messages Claude has not read yet, with cancel for a held one (ADEVT-616).

**Architecture:** The daemon's model (`core/mod.go`) holds web and CLI `when_finished` messages in the link's outbox while the loom mod reports the main turn busy, and lists every web/CLI message from the outbox and from a new queued-not-started list on `InstanceView.Undelivered`. The mod (`register.ts`) reports turn state and delivers `next_step` messages as context on the next main-loop tool result. The web layer and `loom session send` expose the mode, the list and cancel. `now` (Task 5) is built on ADEVT-615's interrupt once its wire shape lands.

**Tech Stack:** Go (testify), TypeScript (Claude Code function-hook plugin, embedded), net/http.

**Spec:** `docs/superpowers/specs/2026-12-11-send-modes-design.md`

## Global Constraints

- Modes on the wire: `when_finished`, `next_step`, `now`; absent or `""` is `when_finished` and behaves exactly as today.
- Only `OriginWeb` and `OriginCLI` messages take a non-default mode, never a slash command; only they are listed, slash commands excluded.
- A failed listed message stays in the list with `Failed` set to its reason for 10 minutes (`failedKeep = 10 * time.Minute`), then drops off; a cancelled one leaves at once.
- A queued-not-started entry is settled as failed ("loom lost track of it") once a turn that started after it was queued has completed and 5 s passed (`lostAfter = 5 * time.Second`) without its `started`.
- Refusals are `ErrRefused` (web 409 with the model's words), including an unknown or no-longer-held message id; web refusals name no `loom` command.
- Every addition to the mod protocol is an optional JSON field: `claudemod.Version`, `MOD_VERSION` and the `/v1` path stay.
- JSON the app reads only grows; regenerate with `go generate ./internal/web`, `go generate ./core/rpc` and `go test ./core/rpc -run TestProtocolReference -update`, never by hand.
- Commit messages start with `[ADEVT-616]`, conventional type and scope (`feat(core): …`), end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; stage by path, never `-a`/`.`.
- Builds and tests go through `loom job run -d "<what>" -- <cmd>` (e.g. `loom job run -d "core tests" -- env CGO_ENABLED=0 go test ./core/ -run TestSend`), never run directly.

## Review Focus

1. A held message whose session is paused or killed while it waits: it must show `Failed` ("the session stopped before the message reached it"), never vanish and never be delivered later. Test in Task 2.
2. A mod reloaded mid-turn (new poller) while a `next_step` message is kept in the old instance: the entry must turn `Failed` after the next turn, not hang a `--wait` sender. Test in Task 2.
3. Turn state reports arriving out of order (a poll's `busy=1` with an older sequence after an idle event): held messages must still be released. Test in Task 1.
4. A message enqueued while the mod is still pending, whose hello then says busy: its sender must get its `Reply` at once, not wait out the turn (the web request would time out). Test in Task 1.
5. Cancel racing delivery: cancel after the inbox offered the message must be refused ("already handed to Claude") and the message must not be marked failed. Test in Task 2.

---

### Task 1: Turn state, holding and modes in the model

**Files:**
- Modify: `core/mod.go` (Message, Origin helpers, modMessage, modLink, ModHello, ModMessage, ModEvent, ModHost, Send, enqueue, ModHello, ModInbox, ModEvents, modQueued)
- Modify: `core/loop_mod.go` (Loop.ModTurn)
- Modify: `core/events.go` (Reply.Message)
- Modify: `internal/modserver/server.go` (inbox passes the poll's turn state)
- Test: `core/mod_test.go`, `internal/modserver/server_test.go`

**Interfaces:**
- Produces (used by Tasks 2-5):
  - `type SendMode string` with `SendWhenFinished SendMode = "when_finished"`, `SendNextStep SendMode = "next_step"`, `SendNow SendMode = "now"`; `Message.Mode SendMode`.
  - `Reply.Message string`: the message's id on a Send's Reply.
  - `ModHello.Turns bool` (`json:"turns,omitempty"`), `ModHello.Busy bool` (`json:"busy,omitempty"`), `ModHello.Turn int64` (`json:"turn,omitempty"`).
  - `ModMessage.Mode string` (`json:"mode,omitempty"`: `""` or `"next_step"`; Task 5 adds `"now"`), `ModMessage.Context string` (`json:"context,omitempty"`).
  - `ModEvent.Busy bool` (`json:"busy,omitempty"`), `ModEvent.Turn int64` (`json:"turn,omitempty"`), used with `Kind: "turn"`.
  - `ModHost.ModTurn(launch, poller string, busy bool, turn int64) error`; `(*Loop).ModTurn`, `(*Model).ModTurn`.
  - `modMessage` gains `mode SendMode`, `display string` (the text as the sender wrote it), `context string`, `queued time.Time`, `replied bool`, `listed bool`.
  - `modLink` gains `turns bool`, `busy bool`, `turn int64`, `turnStarts int`, `turnEnded time.Time`, `startsAtEnd int` (the `turnStarts` value when the last turn ended).
  - `(*modLink).held(msg *modMessage) bool`: `l.turns && l.busy && msg.listable() && msg.mode == SendWhenFinished-or-""`.
  - `(*modMessage).listable() bool`: origin is web or CLI and `command == ""`.
  - `(*Model).setTurn(inst *session.Instance, l *modLink, busy bool, turn int64)`: applies a report whose `turn` is above `l.turn` (a hello from a new poller resets `l.turn` first); an idle→busy flip increments `turnStarts`; a busy→idle flip records `turnEnded`/`startsAtEnd`, pokes the poll and sets `m.sendsMoved`.
  - `(*Model).replyHeld(inst *session.Instance, l *modLink)`: replies `Reply{ID, Message: msg.id}` to each held, unreplied outbox message and marks it `replied`.
  - `Model.sendsMoved bool`: wakes clients from `modCall` like `asksMoved` (Task 2 reads it too).

- [ ] **Step 1: Write the failing tests** in `core/mod_test.go`, using `withMod`, `modInst`, `cliMessage`/`webMessage` (set `display` and `queued` in those helpers) and the existing `replies(out)`:

```go
func TestSend_RefusesAModeItCannotTake(t *testing.T) {
	// cases: Mode "soon" (unknown), a slash command "/compact" with SendNextStep,
	// OriginScript with SendNextStep, SendNow (until Task 5: "not available yet"),
	// SendNextStep to a live mod whose hello lacks Turns.
	// each: one Reply with errors.Is(err, ErrRefused) and nothing in the outbox
}

func TestMod_AWhenFinishedMessageIsHeldWhileTheTurnRuns(t *testing.T) {
	// hello {Turns: true, Busy: true, Turn: 1}; m.Send web "hi" req 5
	// => Reply{Req: 5, ID: id, Message: <id>} at once; ModInbox returns no message
	// ModEvents [{Kind: "turn", Busy: false, Turn: 2}] => the held poll's channel closed;
	// ModInbox returns the message; its later "queued" report replies nothing more
}

func TestMod_ANextStepMessageGoesAtOnceWithItsContext(t *testing.T) {
	// busy link; web "hi" SendNextStep => ModInbox returns
	// ModMessage{ID, Text: "hi", AsUser: true, Mode: "next_step",
	//   Context: "The person sent this while you were working:\n\nhi"}
	// CLI "hi" From "a (workspace w)" => Context "A message arrived while you were working:\n\nFrom a (workspace w):\n\nhi"
	// Reply comes on "queued", as today
}

func TestMod_AnOlderModGetsWhenFinishedAtOnce(t *testing.T) {
	// hello {Mod: 1} (no Turns); web "hi" => offered at once, Reply on "queued"
	// equal to Reply{Req, ID, Message: id}
}

func TestMod_ANextStepMessageAPendingModCannotTakeIsRefusedAtThePoll(t *testing.T) {
	// enqueue next_step before any hello; hello {Mod: 1}; ModInbox => empty,
	// Reply with ErrRefused naming that the mod predates send modes
}

func TestMod_AHelloThatSaysBusyRepliesToWhatItHolds(t *testing.T) {
	// enqueue web "hi" while pending; hello {Turns: true, Busy: true, Turn: 1}
	// => Reply{Req, ID, Message} in the next drain, message not offered
}

func TestMod_AStaleTurnReportDoesNotHoldAgain(t *testing.T) {
	// hello busy Turn 1; held message; ModTurn(L1, "", false, 3) releases it;
	// ModTurn(L1, "", true, 2) (stale) => still offered by ModInbox
}
```

And in `internal/modserver/server_test.go`:

```go
func TestInbox_PassesThePollsTurnStateFirst(t *testing.T) {
	// GET /v<n>/inbox?launch=L&poller=P&busy=1&turn=7 => the fake host saw
	// ModTurn("L", "P", true, 7) before ModInbox; a poll without turn= calls no ModTurn;
	// ModTurn's ErrModSuperseded answers 409 and calls no ModInbox
}
```

Fix the existing tests that compare whole `Reply` values (`TestMod_AMessageWaitsForItsModAndRepliesWhenQueued` and others) to expect `Message: msgs[0].ID`, and the fake `ModHost` in `internal/modserver` to implement `ModTurn`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core+modserver tests" -- env CGO_ENABLED=0 go test ./core/ ./internal/modserver/ -run 'TestSend_|TestMod_|TestInbox_'`
Expected: build failure (undefined `SendMode`, `ModTurn`, `Reply.Message`).

- [ ] **Step 3: Implement**

- `Send`: normalize `""` to `SendWhenFinished`; refuse an unknown mode, a non-default mode for a command or for any origin but web/CLI, `SendNow` with `"now is not available yet"` (Task 5 lifts it), and `SendNextStep` when `m.linkFor(inst)` is live without `turns` (web words: "its loom mod predates send modes: pause and resume it to relaunch it with the new mod"). Fill `display` (`msg.Text`), `context` (web: `"The person sent this while you were working:\n\n" + text`; CLI: `"A message arrived while you were working:\n\n" + composed`) and `queued`.
- `enqueue`: set `listed` for a listable message put in the outbox; call `replyHeld`.
- `ModHello`: record `turns`; when the poller differs from the recorded one reset `l.turn = 0`; then `setTurn(…, h.Busy, h.Turn)` when `h.Turns`; call `replyHeld`.
- `ModInbox`: skip `l.held(msg)` messages (not offered, `offered` stays false); a listable non-default-mode message on a link without `turns` is taken out and refused (`undelivered`, so it is never pasted); carry `Mode` and `Context` for `next_step`.
- `ModEvents`: `"turn"` calls `setTurn`. `modQueued`: reply only when `!msg.replied`, always with `Message: msg.id`.
- `ModTurn` (model and loop): looks the launch up as `ModInbox` does (`ErrModUnknownLaunch`, `ErrModSuperseded` for another poller), then `setTurn` and `replyHeld`.
- `modCall` wakes on `m.sendsMoved` as on `asksMoved`, clearing it.
- `internal/modserver.inbox`: when the query has `turn`, call `ModTurn(launch, poller, busy == "1", turn)` first and answer its error as `answer` does; a `turn` that does not parse as int64 is 400.
- Update `Send`'s and `ModHost`'s doc comments for the modes.

- [ ] **Step 4: Run the tests and see them pass**

Run: `loom job run -d "core+modserver tests" -- env CGO_ENABLED=0 go test ./core/ ./internal/modserver/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add core/mod.go core/loop_mod.go core/events.go core/mod_test.go internal/modserver/server.go internal/modserver/server_test.go
git commit -m "[ADEVT-616] feat(core,modserver): send modes, turn state and held messages" -- core/mod.go core/loop_mod.go core/events.go core/mod_test.go internal/modserver/server.go internal/modserver/server_test.go
```

---

### Task 2: The undelivered list, failures, and cancel

**Files:**
- Create: `core/sends.go` (the list, failure records, lost-entry settling, `CancelMessage`)
- Modify: `core/mod.go` (modLink.unstarted, modQueued/started/complete/failed, withoutMod/undelivered/endLink/modGone route a listed message through `sendFailed`, modTick settles)
- Modify: `core/view.go`, `core/views.go` (`InstanceView.Undelivered`, `viewOf`, its clone), `core/iface.go`, `core/requests.go` (`opCancelMessage`), `core/loop_core.go`
- Regenerate: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`
- Test: `core/sends_test.go`, `core/requests_test.go` (refusal cases), `core/state_views_test.go` (clone fixture)

**Interfaces:**
- Consumes: Task 1's `modMessage` fields, `modLink` turn fields, `listable`, `held`, `sendsMoved`.
- Produces:
  - `type UndeliveredView struct { ID string; Text string; Mode SendMode; Queued time.Time; Held bool; Failed string }`; `InstanceView.Undelivered []UndeliveredView` (oldest first, nil for none).
  - `Core.CancelMessage(id InstanceID, msg string, req ReqID)` (a request: no line comment in `core/iface.go`).
  - `(*Model).sendFailed(inst *session.Instance, msg *modMessage, err error)`: records a failed entry for a `listed` message (keyed by `InstanceID` on the model, so it outlives the link), then answers its sender: a `Notice{Req, Err}` when `replied`, else `refuse`.
  - `modLink.unstarted []*modMessage`: listed messages reported `queued`, not yet `started`.

- [ ] **Step 1: Write the failing tests** in `core/sends_test.go`:

```go
func TestUndelivered_ListsAMessageUntilItsTurnStarts(t *testing.T) {
	// web "hi" next_step on a busy link => View.Undelivered == [{ID, Text: "hi",
	// Mode: SendNextStep, Queued: <set>, Held: false}] after enqueue, still after
	// "queued", empty after {Kind: "started", ID, TurnID: "t1"}
}

func TestUndelivered_AHeldMessageSaysHeld(t *testing.T) {
	// busy link, when_finished => Held true; idle turn report => Held false
}

func TestUndelivered_ASlashCommandAndAJobNoticeAreNotListed(t *testing.T) {}

func TestUndelivered_AStoppedSessionMarksWhatItHeldFailed(t *testing.T) {
	// held web message, inst paused, modTick => entry Failed "the session stopped before
	// the message reached it", a Notice for its replied request (no second Reply);
	// modTick 10 min + 1 s later => gone
}

func TestUndelivered_AnEntryNoTurnCarriedIsLost(t *testing.T) {
	// next_step queued (Turn 1 busy); turn reports idle 2, busy 3, idle 4 without
	// "started"; modTick 5 s later => Failed "loom lost track of it", and a --wait
	// sender (wait true, req 7) gets Notice{Req: 7, Err} ; before 5 s => still unfailed
}

func TestCancelMessage_TakesAHeldMessageOut(t *testing.T) {
	// held web message => CancelMessage(id, msgID, 9) => Reply{Req: 9, ID}; list empty;
	// ModInbox after an idle report returns nothing; a wait sender gets
	// Notice "the message was cancelled before it was delivered"
}

func TestCancelMessage_RefusesWhatIsNoLongerHeld(t *testing.T) {
	// offered message (ModInbox took it), an unknown id => ErrRefused, the list unchanged,
	// the offered one not marked failed
}
```

Add `CancelMessage` refusal cases (unknown session, paused session) to `TestRequests_RefuseWhatTheTUIRefuses` and `TestRequests_RefusalsMatchErrRefused`, and `Undelivered` to the `TestModelView_CloneKeepsEveryField` fixture.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestUndelivered_|TestCancelMessage_|TestRequests_|TestModelView_'`
Expected: build failure (undefined `Undelivered`, `CancelMessage`).

- [ ] **Step 3: Implement**

- `modQueued`: a listed message moves to `l.unstarted` (with `l.turnStarts` at that moment kept on the message as `queuedAt int`). `"started"` and `"complete"` drop it from `unstarted`; `modFailed` routes through `sendFailed`.
- Every refusal of a listed web/CLI message in `withoutMod`, `undelivered`, `endLink`, `modGone` and `modFailed` goes through `sendFailed`; `endLink`/`modGone` also fail what is in `unstarted` (never pasting it). Each sets `sendsMoved`.
- `modTick`: settle as lost each `unstarted` entry with `queuedAt < l.startsAtEnd` once `now.Sub(l.turnEnded) >= lostAfter`; drop failed entries older than `failedKeep`; clear `m.noWake` when either changed anything.
- `CancelMessage`: `admit(opCancelMessage, …)` with `opSend`'s precondition; refuse when no link holds a message by that id in its outbox or it is not `held`; else remove it, set `sendsMoved`, tell a waiting sender by `Notice`, `reply`.
- `viewOf` fills `Undelivered` from the link's outbox, `unstarted` and the failed records, oldest first by `queued`; the clone deep-copies it.
- `go generate ./core/rpc`, then `go test ./core/rpc -run TestProtocolReference -update`. Follow `docs/claude/adding-a-core-method.md` for the forwarding and replica cases it names.

- [ ] **Step 4: Run the tests and see them pass**

Run: `loom job run -d "core+rpc tests" -- env CGO_ENABLED=0 go test ./core/...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git commit -m "[ADEVT-616] feat(core,rpc): list undelivered messages, keep failed ones, cancel a held one" -- core/sends.go core/sends_test.go core/mod.go core/view.go core/views.go core/iface.go core/requests.go core/loop_core.go core/requests_test.go core/state_views_test.go core/rpc/methods_gen.go docs/specs/protocol.md
```

(`git add` the new files first.)

---

### Task 3: The mod reports turns and delivers `next_step`

**Files:**
- Modify: `session/claudemod/mod/hooks/register.ts`
- Modify: `session/claudemod/CLAUDE.md` (the carrier rule's stated exception), `session/claudemod/claudemod_test.go` (`TestModule_SpeaksThisProtocol`)

**Interfaces:**
- Consumes: Task 1's wire fields (`turns`, `busy`, `turn` on the hello, poll query `busy`/`turn`, event `{kind: "turn", busy, turn}`, `ModMessage.mode`/`context`).

- [ ] **Step 1: Extend `TestModule_SpeaksThisProtocol`** to require in the module's source: `turns: true`, `kind: 'turn'`, `&busy=`, `&turn=`, `'next_step'` and `context:`.

- [ ] **Step 2: Run it to see it fail**

Run: `loom job run -d "claudemod tests" -- env CGO_ENABLED=0 go test ./session/claudemod/`
Expected: FAIL naming the missing strings.

- [ ] **Step 3: Implement in `register.ts`**

- `turnSeq` (a number) incremented on each main-loop transition; `busy` is `mainTurn !== undefined`. The hello sends `turns: true, busy, turn: turnSeq`; each inbox GET appends `&busy=${busy ? 1 : 0}&turn=${turnSeq}`; the main-loop `turn.start` (after `mainTurn` is set) and `turn.complete` (after it is cleared) post `{ kind: 'turn', id: '', busy, turn: turnSeq }` through `report` (not awaited).
- `Message` gains `mode?: string; context?: string`. In `pump`, a `next_step` message with a main turn running is reported `queued` (marked in `submitted`) and kept in `steps: Message[]`; with none it goes to `submit` as today.
- The generic `tool.call` hook: after `next(e)` settles without a `deny`, for a main-loop call (`agentId === undefined`) with `steps` non-empty, return the result with `context: [...(r.context ?? []), ...kept.map(m => m.context)]` and `claim($, mainTurn, kept)`.
- The main-loop `turn.complete`: after its existing reports, each kept message left in `steps` goes to a submit path that skips the `submitted` check and the `queued` report (already sent) and claims as `submit` does.
- Header comment and the CLAUDE.md package intro: the module now also reports the main turn's state and delivers `next_step` messages. Reword the carrier rule to state its one exception: "Go decides the mode and composes both texts; the module decides only when a `next_step` message goes (the next main-loop tool result, else the turn's end), since only it sees tool calls settle."

- [ ] **Step 4: Run the test, and the opt-in real-Claude run if `claude` is installed**

Run: `loom job run -d "claudemod tests" -- env CGO_ENABLED=0 go test ./session/claudemod/`
Expected: PASS.
Run: `loom job run -d "real claude mod" -- env CGO_ENABLED=0 LOOM_TEST_REAL_CLAUDE=1 go test ./session/claudemod/ ./internal/modserver/ -run RealClaude`
Expected: PASS (it validates the module against Claude's checker); report its output either way.

- [ ] **Step 5: Commit**

```bash
git commit -m "[ADEVT-616] feat(claudemod): report the main turn's state and deliver next_step messages at the next tool result" -- session/claudemod/mod/hooks/register.ts session/claudemod/CLAUDE.md session/claudemod/claudemod_test.go
```

---

### Task 4: The web layer and the CLI

**Files:**
- Modify: `internal/web/api.go` (sendBody, sendReply, sendJSON), `internal/web/routes.go` (send's doc, new messages route), `internal/web/fleet.go` (sessionJSON.Undelivered), `internal/web/unions.go` (`sendMode`), create `internal/web/messages.go` (the action handler)
- Modify: `internal/cli/session.go` (`--mode`), `USAGE.md` (the flag), `session/loom_context_*.md` only if they list `loom session send`'s flags
- Regenerate: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`
- Test: `internal/web/api_test.go`, `internal/web/integration_test.go`, `internal/web/fleet_test.go`, `internal/cli/session_test.go`

**Interfaces:**
- Consumes: `core.SendMode` and its constants, `Reply.Message`, `InstanceView.Undelivered`, `Core.CancelMessage` (`l.client.CancelMessage(id, msg, req)`).
- Produces:
  - `type sendMode string` listed in `unions()` as `{"SendMode", []string{"when_finished", "next_step", "now", ""}}`.
  - `sendBody{Text string; Mode sendMode json:"mode"}`; `sendJSON{ID string json:"id"; Notices []noticeJSON json:"notices"}`.
  - `undeliveredJSON{ID string json:"id"; Text string json:"text"; Mode sendMode json:"mode"; Queued string json:"queued"; Held bool json:"held"; Failed string json:"failed,omitempty"}`, `queued` formatted as `sessionJSON.Since` is.
  - Route `POST /api/v1/sessions/{id}/messages/{msg}/{action}`, `integration: true`, `log: "message_action"`, `client: "messageAction"`; actions map `cancel` (here) and `now` (Task 5); any other action 404 `no such action`.

- [ ] **Step 1: Write the failing tests**

```go
func TestAPI_SendTakesAModeAndAnswersTheMessagesID(t *testing.T) {
	// {"text":"hi"} => 200 {id: <16 hex>, notices: []} and the fake client saw
	// Message{Text: "hi", Origin: OriginWeb, Mode: ""}; {"text":"hi","mode":"next_step"}
	// => Mode SendNextStep; {"mode":"soon"} => 400 "mode: want when_finished, next_step or now"
}

func TestAPI_AMessageActionCancelsOrIsRefused(t *testing.T) {
	// POST …/messages/0123456789abcdef/cancel => 200 and CancelMessage(id, "0123456789abcdef");
	// a refusal => 409 with the model's words; action "drop" => 404; msg "XYZ" => 400
}

func TestFleet_ASessionListsItsUndeliveredMessages(t *testing.T) {
	// a view with Undelivered [{ID: "a1", Text: "hi", Mode: SendWhenFinished, Queued: t0, Held: true}]
	// => "undelivered": [{"id":"a1","text":"hi","mode":"when_finished","queued":<t0>,"held":true}];
	// none => "undelivered": []
}
```

In `internal/web/integration_test.go` add the messages route to `TestIntegrationMux_MountsOnlyTheFlaggedRoutesBehindTheBearer` and to the integration-flag list in `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse` (`internal/web/routes_test.go`), with another token's session answering 404. In `internal/cli/session_test.go`:

```go
func TestSessionSend_PassesTheMode(t *testing.T) {
	// --mode next_step => the Send carries SendNextStep; no flag => ""; --mode soon =>
	// error "--mode: want when_finished, next_step or now" before any request
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "web+cli tests" -- env CGO_ENABLED=0 go test ./internal/web/ ./internal/cli/ -run 'TestAPI_|TestFleet_|TestIntegration|TestRoutes_|TestSessionSend_'`
Expected: build failure or FAIL on the new tests.

- [ ] **Step 3: Implement** the handler, the session field (always a list) and the flag (`fl.StringVar(&mode, "mode", "", "When Claude reads it: when_finished (default: once the running turn ends), next_step (at its next step), now (the turn is stopped; not available yet)")`). The send route's doc names the three modes, the `id` and that only a held message (`held`) can be cancelled; the messages route's doc names its statuses. Then `go generate ./internal/web`.

- [ ] **Step 4: Run the web, CLI and contract tests**

Run: `loom job run -d "web+cli tests" -- env CGO_ENABLED=0 go test ./internal/web/... ./internal/cli/`
Expected: PASS, including `TestContract_FieldsOnlyGrow` and `TestContract_GeneratedFilesAreFresh`.

- [ ] **Step 5: Commit**

```bash
git commit -m "[ADEVT-616] feat(web,cli): send modes, the undelivered list on the session, cancel a held message" -- internal/web/api.go internal/web/routes.go internal/web/fleet.go internal/web/unions.go internal/web/messages.go internal/web/api_test.go internal/web/integration_test.go internal/web/routes_test.go internal/web/fleet_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields internal/cli/session.go internal/cli/session_test.go USAGE.md
```

---

### Task 5: `now`, on ADEVT-615's interrupt

**Blocked** until ADEVT-615's interrupt wire shape is settled (its `ModMessage` field, the event the mod reports back, its hello capability flag) and on `main`: merge `main` into this branch first.

**Files:**
- Modify: `core/mod.go` (Send lifts the `now` refusal), `core/sends.go` (`PromoteMessage`), `core/iface.go`, `core/requests.go` (`opPromoteMessage`), `session/claudemod/mod/hooks/register.ts`, `internal/web/messages.go` (`now` action), `internal/cli/session.go` (flag help)
- Regenerate as Tasks 2 and 4 do. Test: `core/sends_test.go`, `internal/web/api_test.go`

**Interfaces:**
- Consumes: ADEVT-615's interrupt message and capability flag; Tasks 1-4.
- Produces: `Core.PromoteMessage(id InstanceID, msg string, req ReqID)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSend_NowPutsTheMessageThenTheInterruptInTheOutbox(t *testing.T) {
	// busy link with Turns and 615's flag: web "stop that" SendNow => ModInbox returns
	// [ModMessage{Text: "stop that", AsUser: true, Mode: "now"}, <615's interrupt message>] in that order
}

func TestSend_NowIsRefusedWhileAnAskIsOpen(t *testing.T) {
	// an open ask on the link => ErrRefused "it is asking a question: answer it first";
	// the same for PromoteMessage
}

func TestPromoteMessage_SendsAHeldMessageNow(t *testing.T) {
	// held when_finished => PromoteMessage => Reply; it is offered with Mode "now" followed by
	// the interrupt; the list shows Mode SendNow, Held false; a non-held one is refused
}
```

Web: `TestAPI_AMessageActionCancelsOrIsRefused` gains the `now` action calling `PromoteMessage`.

- [ ] **Step 2: Run them to see them fail** (`loom job run -d "core tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestSend_Now|TestPromoteMessage_'`).

- [ ] **Step 3: Implement.** In the mod, a `now` message is submitted as today; the interrupt behind it does what ADEVT-615 built. Whether Claude needs the submit before or after the abort comes from ADEVT-615's spike: if after, the daemon orders the interrupt first instead, and the test's order follows. The mod's turn-end flush of kept `next_step` messages runs after the `now` message's submit. `now` to a mod without 615's flag is refused as `next_step` is to one without `turns`.

- [ ] **Step 4: Run the full suites**

Run: `loom job run -d "full tests" -- env CGO_ENABLED=0 go test -timeout 30m ./...`
Expected: PASS. Then the opt-in real-Claude run as in Task 3.

- [ ] **Step 5: Commit** with `[ADEVT-616] feat(core,claudemod,web): now mode on the session interrupt`.
