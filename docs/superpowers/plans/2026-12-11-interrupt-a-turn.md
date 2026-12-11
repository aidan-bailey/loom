# Interrupt a Session's Running Turn: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Loom can end a session's running Claude turn as Esc would. The turn stops, its work stays, the session stays alive and messages already waiting run next. This is reachable from `POST /api/v1/sessions/{id}/interrupt` (integration listener) and `loom session interrupt <title>`.

**Architecture:** A new `core.Core` request, `Interrupt`, puts an interrupt into the session's loom-mod outbox, behind any messages already there. The mod (`register.ts`) calls `$.turn.abort` on the main-loop turn it tracks and reports `aborted`, `idle` or `failed`. The model settles the request's `Reply` from that report, and records when it last cut a turn on the instance's view. The web route and the CLI command are thin clients of the request.

**Tech Stack:**
- Go: the core model, the generated RPC wire, the web layer and the cobra CLI.
- TypeScript: the Claude function-hook plugin `session/claudemod/mod/hooks/register.ts`.
- testify.

**Spec:** `docs/superpowers/specs/2026-12-11-interrupt-a-turn-design.md` (approved 2026-12-11). Read it before any task.

## Global Constraints

- Every commit message starts with `[ADEVT-615]`, then a conventional type and scope (`feat(core): …`). It ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Stage and commit by explicit path (`git add <paths>`, `git commit -- <paths>`), never with `-a`, `git add -A` or `.`.
- Run builds, tests, `go generate` and `go vet` through loom's queue:
  - `loom job run -d "<what>" -- <cmd>` with Bash's `run_in_background` when you need the output;
  - or `loom job submit`.
  - Pipelines go through `sh -c '…'`.
  - Only `gofmt`, git, searches and reading run directly.
- Tests run with `CGO_ENABLED=0`.
- Never hand-edit generated files. Regenerate them instead:
  - `core/rpc/methods_gen.go`: `go generate ./core/rpc`;
  - `docs/specs/protocol.md`: `go test ./core/rpc -run TestProtocolReference -update`;
  - `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md` and `internal/web/api.fields`: `go generate ./internal/web`.
- No mod protocol bump. `claudemod.Version`, `MOD_VERSION`, the manifest and `/v<n>` stay as they are. Both new JSON fields are `omitempty` and additive.
- No `rpc.Protocol` bump, since this only adds a method.
- The web JSON only grows. Add, never rename or remove.
- A refusal the web shows names no `loom` command. The interrupt's refusals have one wording for every client.
- Never type into the pane, and never paste an interrupt. An interrupt the mod can't take is refused, never handed to `withoutMod`.
- Scratch files stay outside the worktree.
- Format with `gofmt -w` on the files you touched, never `gofmt -w .`.

## Review Focus

1. **An outcome arriving for an interrupt whose `queued` report was lost.** The interrupt is still in the outbox, and the requester must still get exactly one Reply. Owner: Task 1 (`TestInterrupt_AnOutcomeWhoseQueuedReportWasLostStillSettles`).
2. **The inbox handing out an interrupt again after the mod ran it.** This happens when its report was lost. The mod must not abort a second time, since that would cut the next message's turn. Owners:
   - Task 2's `interrupted` map: it reports the stored outcome again;
   - Task 1: a repeated outcome after settling sends no second Reply.
3. **The link ending while the interrupt waits.** This covers a pause, a relaunch, a silent mod and the daemon's stop, whether the interrupt is still in the outbox, offered, or awaiting its outcome. The requester gets one refusal and never waits forever. Owner: Task 1 (`TestInterrupt_AnEndedLinkRefusesItsInterrupt`, `TestInterrupt_AModThatGoesAwayRefusesItsInterrupt`).
4. **A mod answering an outcome this daemon doesn't know** (a newer mod's `reason`). This fails closed as a refusal, never as success. Owner: Task 1 (`TestInterrupt_AnUnknownOutcomeIsRefused`).
5. **An open ask that belongs to a subagent** (a subagent's permission prompt). It refuses the interrupt like a main-loop ask, because an abort would close Claude's dialog and leave loom's ask open. Owner: Task 1 (a case of `TestInterrupt_Refusals`).

---

### Task 1: The `Interrupt` request in core, the mod protocol fields, and the record

**Files:**
- Create: `core/mod_interrupt.go`, `core/mod_interrupt_test.go`
- Modify:
  - `core/iface.go` (the `Core` interface, next to `Send`);
  - `core/loop_core.go` (forwarder);
  - `core/requests.go` (`opInterrupt`, `precondition`);
  - `core/mod.go` (`ModHello`, `ModMessage`, `modMessage`, `modLink`, `ModHello()`, `ModInbox`, `ModEvents`, `modQueued`, `endLink`, `endTurns`, `modGone`);
  - `core/events.go` (`Reply.Interrupted` and its doc comment);
  - `core/events_json.go` (`replyJSON`, both directions);
  - `core/view.go` (`InstanceView.Interrupted`);
  - `core/views.go` (`viewOf`);
  - `core/requests_test.go` (parity cases);
  - `core/README.md`;
  - `docs/ARCHITECTURE.md` (the loom mod paragraph: one sentence);
  - `internal/modserver/server_test.go`.
- Generated: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`

**Interfaces:**
- Produces (later tasks rely on exactly these):
  - `Core.Interrupt(id InstanceID, req ReqID)`: a request with no `rpc:` line comment, served by `(*Model).Interrupt`, forwarded by `(*Loop).Interrupt`, and generated as `(*rpc.Client).Interrupt`.
  - `Reply.Interrupted bool`: true when a turn was cut; false on every other reply, including a "no turn running" success.
  - `InstanceView.Interrupted time.Time`: when loom last cut this session's turn, or zero.
  - `ModHello.Interrupt bool` with tag `json:"interrupt,omitempty"`: the mod can interrupt.
  - `ModMessage.Interrupt bool` with tag `json:"interrupt,omitempty"`: this message is an interrupt, and its `Text` is `""`.
  - The outcome contract the mod reports for an interrupt message:
    - `queued`, then
    - `complete` with `Reason: "aborted"` and `TurnID` set, or `complete` with `Reason: "idle"`, or `failed` with `Error`.
  - On "idle" with a working subagent, the model emits `Notice{Req: req, Info: …}` before the Reply.
  - `func interruptRefusal(inst *session.Instance, l *modLink) string` in `core/mod_interrupt.go`: the open-ask-or-Prompting rule (`len(l.asks) > 0 || inst.GetStatus() == session.Prompting`). It returns `it is asking something: answer that instead`, or `""` when neither holds. `Interrupt` wraps it as `interrupt <t>: …`. ADEVT-616's `now` send mode calls it too, so keep the name and signature. `modLink.canInterrupt` (the hello's `Interrupt`) is the capability ADEVT-616 checks.

The refusal and outcome words (the spec leaves wording to the builder; these are the decision, used verbatim by Tasks 3 and 4's tests). `<t>` is `inst.Title` and `<prog>` is `programName(inst.Program())`:

| Case | Error text |
|---|---|
| precondition: not started / Paused | `interrupt <t>: the session has not started` / `interrupt <t>: the session is paused` |
| Loading | `interrupt <t>: the session is busy (starting, resuming or pausing): interrupt again once it runs` |
| not Claude | `interrupt <t>: it runs <prog>, not Claude: only a Claude session's turn can be interrupted` |
| no mod: `session.ModSocket() == ""` | `interrupt <t>: this loom daemon serves no loom mod, so it cannot interrupt a turn` |
| no mod: `inst.Launches() == 0` | `interrupt <t>: it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod` |
| no mod: launch set but not hooked | `interrupt <t>: it runs without loom's hooks, so it has no loom mod` |
| no mod: link pending | `interrupt <t>: its loom mod has not said hello yet (the session is still starting): interrupt again once it runs` |
| no mod: link absent (otherwise) | `interrupt <t>: its Claude runs without the loom mod (an older Claude, or the mod did not load)` |
| live mod without `ModHello.Interrupt` | `interrupt <t>: its loom mod is older than this daemon and cannot interrupt a turn: pause and resume it to relaunch it with a loom mod that can` |
| open ask, or status Prompting | `interrupt <t>: it is asking something: answer that instead` |
| outcome `failed` | `interrupt <t>: Claude would not interrupt the turn: <ev.Error>` |
| outcome `complete` with another reason | `interrupt <t>: the loom mod answered "<reason>", which this daemon does not know` |
| `endLink`, still in the outbox | `interrupt <t>: <why> before the interrupt reached it` |
| `endLink`/`modGone`, awaiting its outcome (in `turning`) | `interrupt <t>: <why> before Claude said whether a turn was cut` |
| `modGone`, never offered | `interrupt <t>: <took> before the interrupt reached it` |
| `modGone`, offered | `interrupt <t>: <took> after it took the interrupt, which may or may not have cut the turn` |
| idle notice (Info, not an error) | `<t> had no turn running; its subagents are still working and will report when they finish` |

Every refusal goes through `m.refuse(req, id, err)`, so it matches `ErrRefused`. The no-mod rows are checked in the table's order (socket, then launches, then hooks, then pending, then absent), as `noModReason` orders its own. `noModReason`'s and `webNoModReason`'s send-specific words are not reused.

- [ ] **Step 1: Write the failing tests** in `core/mod_interrupt_test.go`. Use the fixtures of `core/mod_test.go`:
  - `withMod(t)`, `modInst(t, m, "x")` (a Claude session on launch `L1`) and `m.ModHello("L1", ModHello{Mod: 1, Interrupt: true})`;
  - `replies(m.Drain())`, `noticeFor`, and `answers`;
  - `questionAsk`/`permissionAsk` from `core/asks_test.go`;
  - `explorerResult("L1", true)` from `core/hook_scan_test.go`, delivered as a `hookScanResults`, for a working subagent;
  - for another program, the fixture `TestSend_ACLIMessageToAnotherProgramIsRefusedByName` uses.

  Tests:
  - `TestInterrupt_Refusals`, a table. Each case calls `m.Interrupt(id, 5)` and asserts one Reply whose `Err` matches `ErrRefused` with exactly the table's text, and that `ModInbox("L1", "")` hands out nothing. Cases:
    - Loading;
    - another program;
    - a pending link (no hello yet);
    - an absent link (`m.modTick` past `modGrace`);
    - a live link whose hello lacks `Interrupt`;
    - an open question ask;
    - an open subagent permission ask (`permissionAsk("p1", "agent-1")`);
    - status Prompting with no ask (`inst.TransitionTo(session.Prompting)`).

    The other side of the guards: a live, capable link with status Running and no ask gets no Reply yet, and the inbox hands out one `ModMessage` with `Interrupt: true` and `Text: ""`.

    Build each no-mod row's fixture as `TestMod_ARefusalSaysWhyTheLaunchHasNoMod` builds `noModReason`'s, so each case reaches its own row. A test instance this process never launched has `Launches() == 0` and would read that row first.
  - `TestInterrupt_AnAbortedTurnRepliesInterruptedAndRecordsWhen`:
    - After `queued` there is still no Reply.
    - Then `complete` with `Reason: "aborted"` and `TurnID: "t1"` gives `[]Reply{{Req: 5, ID: id, Interrupted: true}}`.
    - `m.viewOf(inst).Interrupted` is within a second of now.
    - A second identical `complete` sends no second Reply.
  - `TestInterrupt_NoTurnRepliesNotInterruptedAndRecordsNothing`: `complete` with `Reason: "idle"` gives `Reply{Req: 5, ID: id}`, no Notice for req 5, and `viewOf(inst).Interrupted.IsZero()`.
  - `TestInterrupt_NoTurnWithASubagentWorkingSaysSo`: with `explorerResult` delivered first, "idle" gives a `Notice{Req: 5, Info: "x had no turn running; its subagents are still working and will report when they finish"}`, and it comes before the Reply in `out.Events`.
  - `TestInterrupt_AFailedAbortIsRefusedInClaudesWords`: `failed` with `Error: "no such turn"` gives a refusal with text `interrupt x: Claude would not interrupt the turn: no such turn`. Nothing is pasted (no job spawned), and `Interrupted` stays zero.
  - `TestInterrupt_AnUnknownOutcomeIsRefused`: `complete` with `Reason: "later"` gives a refusal with the table's text.
  - `TestInterrupt_QueuesBehindASend`:
    - `m.Send(id, Message{Text: "hi", Origin: OriginCLI}, 4)` then `m.Interrupt(id, 5)`: the inbox hands out the send first and the interrupt second.
    - The send's `queued` replies to req 4 at once (a plain `Reply{Req: 4, ID: id}`), while req 5 waits for its outcome.
  - `TestInterrupt_AnOutcomeWhoseQueuedReportWasLostStillSettles`: an "aborted" `complete` with no `queued` before it settles from the outbox with `Interrupted: true`, and the outbox is empty after it.
  - `TestInterrupt_AnEndedLinkRefusesItsInterrupt`: drive `endLink` through a paused session, as `TestMod_AStoppedSessionRefusesWhatItHeld` does:
    - one interrupt still in the outbox, refused "… before the interrupt reached it";
    - one awaiting its outcome after `queued`, refused "… before Claude said whether a turn was cut".

    Each gets exactly one Reply with `Err`, and no `Notice`.
  - `TestInterrupt_AModThatGoesAwayRefusesItsInterrupt`: through `modTick` past `ModPollTimeout` and through `m.ModsStop()`, check the three `modGone` rows:
    - never offered;
    - offered (after an inbox poll);
    - in `turning`.

    Each is refused once. `ModsStop`'s text carries `modsStoppedWhy`.
  - `TestInterrupt_ARelaunchClearsTheRecord`: after an "aborted" outcome on `relaunchableInst`'s first launch, relaunch it as `TestMod_ARelaunchEndsTheOldLaunchsLink` does. `viewOf(inst).Interrupted` is zero on the new launch.

  Add two cases to `TestRequests_RefuseWhatTheTUIRefuses` (`core/requests_test.go`), next to the send cases:
  - `{"interrupt an unstarted session", … f.m.Interrupt(f.id["new"], 1) …, "interrupt new: the session has not started"}`;
  - its paused twin: `"interrupt paused: the session is paused"`.

  In `internal/modserver/server_test.go`, add `TestInbox_AnInterruptCarriesItsFlag`: a `fakeHost` holding `core.ModMessage{ID: "i1", Interrupt: true}`. `GET /inbox` gives a body whose raw JSON contains `"interrupt":true` and no `"text"` other than `""`. `TestHello` gains one hello with `"interrupt":true`, which reaches the host as `ModHello{…, Interrupt: true}`.

- [ ] **Step 2: Run them to see them fail to compile.** Run `loom job run -d "core interrupt tests" -- sh -c 'CGO_ENABLED=0 go test ./core/ -run "Interrupt|Requests_RefuseWhatTheTUIRefuses"'`. Expected: build failure, `m.Interrupt undefined`.

- [ ] **Step 3: Implement.**
  - `core/requests.go`: add `opInterrupt requestOp = "interrupt"`, and join it to the `case opSend, opAnswer:` gate (started, not Paused).
  - `core/mod.go`:
    - `ModHello.Interrupt` and `ModMessage.Interrupt`, each with a doc comment in the style of `Agents`/`Agent` ("false from an older mod, which is never handed an interrupt").
    - `modMessage.interrupt bool`. `modLink.canInterrupt bool` is the recorded hello's `Interrupt`, set in `(*Model).ModHello` beside `l.agents`. `modLink.interrupted time.Time` is when the mod last reported a turn cut on this launch's link; a new link (relaunch) starts zero.
    - `ModInbox` copies `Interrupt: msg.interrupt` into each `ModMessage`.
    - `modQueued`: for `msg.interrupt`, put the message in `l.turning` and return, with no Reply. Do this before the other origin branches.
    - `ModEvents`: on `complete` and `failed`, call `m.interruptOutcome(inst, l, ev)` first, and skip `modComplete`/`modFailed` when it returns true.
    - `endLink` and `modGone` handle an outbox interrupt by `m.refuseInterrupt`, using the table's rows, never `undelivered` or `withoutMod`.
    - `endTurns` refuses an interrupt in `turning` (Reply with `Err`) instead of emitting a `Notice`, since its Reply is still owed.
  - `core/mod_interrupt.go`:
    - `func (m *Model) Interrupt(id InstanceID, req ReqID)`: refusals in the table's order. Otherwise `m.enqueue(inst, &modMessage{interrupt: true, req: req})`, with no origin.
    - `func interruptNoModReason(inst *session.Instance, l *modLink) string`: the no-mod rows.
    - `func (l *modLink) interruptOf(id string) *modMessage`: removes and returns the interrupt `id` names, from `turning` or else the outbox. It returns nil, and removes nothing, when `id` names no interrupt.
    - `func (m *Model) interruptOutcome(inst *session.Instance, l *modLink, ev ModEvent) bool`:
      - "aborted" sets `l.interrupted = time.Now()` and replies `Interrupted: true`;
      - "idle" emits the notice when any `inst.Subagents()` entry has `!Idle`, then replies;
      - "failed" and an unknown reason refuse with the table's text.
    - `func (m *Model) refuseInterrupt(inst *session.Instance, msg *modMessage, why string)`.
    - `func (m *Model) interruptedAt(inst *session.Instance) time.Time`: nil-safe, reading `m.mods[inst]`. `ViewForTest`'s bare model has a nil `mods`, so a nil map read must stay safe.
  - `core/views.go`: `v.Interrupted = m.interruptedAt(inst)`.
  - `core/view.go`: `InstanceView.Interrupted time.Time`, with a doc comment ("in memory only: zero after a relaunch or a daemon restart, and never in `state.json`").
  - `core/events.go`: `Reply.Interrupted bool`, and name it in `Reply`'s doc comment beside `Landing`.
  - `core/events_json.go`: add `Interrupted bool` to `replyJSON` and to both `MarshalJSON` and `UnmarshalJSON`.
  - `core/iface.go`: `Interrupt(id InstanceID, req ReqID)` after `Send`, with no line comment.
  - `core/loop_core.go`: a forwarder calling only `l.m.Interrupt`, in the file's existing pattern.

- [ ] **Step 4: Regenerate the wire and the protocol reference.** Run `loom job run -d "regen rpc" -- sh -c 'go generate ./core/rpc && CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update'`. Expected: `core/rpc/methods_gen.go` gains `(*Client).Interrupt`, and `docs/specs/protocol.md` gains the method.

- [ ] **Step 5: Run the packages.** Run `loom job run -d "core, rpc, modserver tests" -- sh -c 'CGO_ENABLED=0 go test ./core/... ./internal/modserver/... ./ui/... ./app/...'`. Expected: PASS. This includes:
  - `TestWire_EveryFieldSurvives` (`Reply.Interrupted`, `InstanceView.Interrupted`);
  - `TestGenerated_IsFresh`, `TestMethods_CoverCore`, `TestLoopForwardsEachMethodToItsNamesake`, `TestCoreIsValueTyped` and `TestProtocolReference`;
  - `./ui/...` and `./app/...`, which catch a `ViewForTest` nil dereference.

- [ ] **Step 6: Docs.**
  - `core/README.md`: add `mod_interrupt.go` to the `mod.go` row; add `Interrupt` to the list of lifecycle requests (one clause: "through the session's loom mod, answered when the mod reports the outcome, `Reply.Interrupted`"); add `Interrupted` to the `Reply` fields list.
  - `docs/ARCHITECTURE.md`'s "The loom mod" paragraph: one sentence saying `Core.Interrupt` reaches the mod the same way and the mod aborts its tracked main-loop turn (`$.turn.abort`).

- [ ] **Step 7: Format and commit.**

```bash
gofmt -w core/mod_interrupt.go core/mod_interrupt_test.go core/mod.go core/requests.go core/requests_test.go core/events.go core/events_json.go core/view.go core/views.go core/iface.go core/loop_core.go internal/modserver/server_test.go
git add core/mod_interrupt.go core/mod_interrupt_test.go core/mod.go core/requests.go core/requests_test.go core/events.go core/events_json.go core/view.go core/views.go core/iface.go core/loop_core.go core/rpc/methods_gen.go docs/specs/protocol.md core/README.md docs/ARCHITECTURE.md internal/modserver/server_test.go
git commit -m "[ADEVT-615] feat(core): interrupt a session's running turn through its loom mod" -- <the same paths>
```

---

### Task 2: The mod aborts its turn (`register.ts`)

**Files:**
- Modify:
  - `session/claudemod/mod/hooks/register.ts`;
  - `session/claudemod/claudemod_test.go` (`TestModule_SpeaksThisProtocol`);
  - `session/claudemod/realclaude_test.go` (`allowedCalls`);
  - `session/claudemod/CLAUDE.md` (the reach rule);
  - `internal/modserver/realclaude_test.go`.

**Interfaces:**
- Consumes: the JSON `interrupt` on an inbox message (Task 1's `ModMessage.Interrupt`), and the outcome contract in Task 1's Interfaces.
- Produces: the hello says `interrupt: true`.

- [ ] **Step 1: Write the failing pin.** In `TestModule_SpeaksThisProtocol`, add `assert.Contains(t, src, "interrupt: true", "the hello says the module can interrupt a turn")`. In `realclaude_test.go`, add `"$.turn.abort": true` to `allowedCalls`.

- [ ] **Step 2: Run it to see it fail.** Run `loom job run -d "claudemod tests" -- sh -c 'CGO_ENABLED=0 go test ./session/claudemod/'`. Expected: FAIL on the new assertion.

- [ ] **Step 3: Implement in `register.ts`.**
  - `Message` gains `interrupt?: boolean`.
  - The hello's body gains `interrupt: true` after `agents: true`.
  - The pump's dispatch becomes `m.interrupt ? interrupt($, m) : m.command ? run($, m) : m.agent ? sendToAgent($, m) : submit($, m)`.
  - Add the function below. It is the spike's `abortTurn` plus a guard: an interrupt the inbox hands out again (its report was lost) reports the stored outcome and never aborts twice, since a second abort would cut the turn of the message that runs next. The bound reuses `KEEP_SUBMITTED`. Queued and the outcome go in one post, in order.

```ts
// interrupted keeps each interrupt's outcome by ID, oldest first, so one the
// daemon offers again (its report was lost) is reported again, never run
// twice: a second abort would cut the turn of the message that runs next.
const interrupted = new Map<string, ModEvent>()

// interrupt aborts the running main-loop turn ($.turn.abort) as the daemon
// asks: complete 'aborted' with the turn, complete 'idle' when none runs, or
// failed with Claude's words. It judges nothing: the daemon words each.
async function interrupt($: EngineInterface, m: Message) {
  let outcome = interrupted.get(m.id)
  if (outcome === undefined) {
    const t = mainTurn
    if (t === undefined) outcome = { kind: 'complete', id: m.id, reason: 'idle' }
    else {
      try {
        await $.turn.abort({ turnId: t })
        outcome = { kind: 'complete', id: m.id, turnId: t, reason: 'aborted' }
      } catch (err) {
        outcome = { kind: 'failed', id: m.id, turnId: t, error: String(err) }
      }
    }
    interrupted.set(m.id, outcome)
    if (interrupted.size > KEEP_SUBMITTED) interrupted.delete(interrupted.keys().next().value as string)
  }
  await report($, [{ kind: 'queued', id: m.id }, outcome])
}
```

  Update the module's header comment where it lists what the daemon hands out, in one sentence.

- [ ] **Step 4: Update `session/claudemod/CLAUDE.md`'s reach rule.**
  - Its list becomes `$.env`, `$.http`, `$.prompt`, `$.command`, `$.session`, `$.turn.abort`, `$.clock` and `$.ui.log`.
  - Its first clause adds "and abort a turn only as the daemon hands it an interrupt (`ModMessage.Interrupt`)".
  - Extend the `TestModule_SpeaksThisProtocol` mention in the job-call rule to "and the hello's `agents: true` and `interrupt: true`".

  Check the budget with `go run ./tools/claudemd -v`, which reads files only and may run directly.

- [ ] **Step 5: Add the opt-in real-Claude test** `TestRealClaude_InterruptsATurn` in `internal/modserver/realclaude_test.go`. Add a `queueHost` helper, `func (h *queueHost) queueInterrupt(id string)`, which adds `core.ModMessage{ID: id, Interrupt: true}`. Record the hello's `Interrupt` on the host (`h.interrupt = hello.Interrupt`). The test follows the spike's case A2, using `startClaudeWith` with `{"permissions":{"allow":["Bash"]}}`:
  1. `require` that the hello said `Interrupt`.
  2. `queueAsUser("m1", …)` with a foreground `timeout 40 tail -f /dev/null; echo WAITA` command. Wait until it is running (started, not done, and the screen shows the command).
  3. Queue `m2` ("Reply with exactly the word QUEUED."), and wait for its `queued`.
  4. `queueInterrupt("a1")`. Within 30 s, `a1` reports `complete` with `Reason "aborted"` and a non-empty `TurnID`.
  5. `m2` completes within 90 s.
  6. `queueInterrupt("a2")` with no turn running: `complete` with `Reason "idle"` within 30 s.

  It skips without `LOOM_TEST_REAL_CLAUDE=1`, as its neighbours do.

- [ ] **Step 6: Run the real-Claude tests once.** These cost money; the owner ran the spike's equivalents. Run `loom job run -d "real claude: mod" -- sh -c 'LOOM_TEST_REAL_CLAUDE=1 CGO_ENABLED=0 go test ./session/claudemod/ ./internal/modserver/ -run "RealClaude_(ValidatesTheMod|InterruptsATurn)" -v -timeout 15m'`. Expected: PASS. `TestRealClaude_ValidatesTheMod` is the only type-check the module gets. If `claude` is not installed, report SKIP plainly; never claim it passed.

- [ ] **Step 7: Commit.**

```bash
git add session/claudemod/mod/hooks/register.ts session/claudemod/claudemod_test.go session/claudemod/realclaude_test.go session/claudemod/CLAUDE.md internal/modserver/realclaude_test.go
git commit -m "[ADEVT-615] feat(claudemod): the loom mod aborts its running turn on the daemon's interrupt" -- <the same paths>
```

---

### Task 3: `POST /api/v1/sessions/{id}/interrupt` and `interrupted_at`

**Files:**
- Modify:
  - `internal/web/api.go` (the handler and response type, beside `landSession`);
  - `internal/web/routes.go` (the table entry, after `/land`);
  - `internal/web/fleet.go` (`sessionJSON.InterruptedAt`, `sessionOf`);
  - `internal/web/api_test.go` (`recordingBackend.Interrupt` and the route test);
  - `internal/web/integration_test.go`;
  - `internal/web/fleet_test.go`;
  - `internal/web/routes_test.go` (the integration-flag list).
- Generated: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`

**Interfaces:**
- Consumes: `Core.Interrupt`, `Reply.Interrupted`, `InstanceView.Interrupted`, and the refusal text `interrupt <t>: the session has not started` (Task 1).
- Produces:
  - `type interruptedJSON struct { Interrupted bool `json:"interrupted"`; Notices []noticeJSON `json:"notices"` }`;
  - `func (l *Layer) interruptSession(c *call, _ struct{}) (interruptedJSON, error)`;
  - `sessionJSON.InterruptedAt string `json:"interrupted_at,omitempty"``: RFC 3339, UTC.

- [ ] **Step 1: Write the failing tests.**
  - `api_test.go`: give `recordingBackend` an `interrupted []core.InstanceID` field. Its `Interrupt` method records the ID under `b.mu`, then calls `b.Loop.Interrupt`, as `Send` does.
  - `TestAPI_InterruptAsksTheModelAndAnswersItsRefusal`, with `apiInstance(t, "idle", session.Running)`, which has never started. `POST /api/v1/sessions/<id>/interrupt` with no body gives:
    - 409;
    - `apiErrorOf` equal to `interrupt idle: the session has not started`;
    - `env.rb.interrupted` equal to `[]core.InstanceID{id}`;
    - a logged action named `interrupt` for that session.
  - `integration_test.go`: `TestIntegration_InterruptReachesOnlyTheCreatorsSession`. Use `TestIntegration_TheChatsRoutesReachOnlyTheCreatorsSession`'s fixture (`owned("mine", "weaver")`, `"theirs"`, `"phones"`) and its token, with a POST built by `httptest.NewRequest(http.MethodPost, …)` carrying the bearer:
    - `theirs` and `phones` are 404 `no such session`, and `env.rb.interrupted` stays empty;
    - `mine` reaches the model: 409 with `interrupt mine: the session has not started`, and `env.rb.interrupted` holds its ID.
  - `fleet_test.go`: `TestSessionOf_CarriesWhenLoomLastInterruptedTheTurn`:
    - `sessionOf(1, core.InstanceView{ID: 7, Interrupted: time.Date(2026, 12, 11, 9, 30, 0, 0, time.FixedZone("x", 7200))})` has `InterruptedAt == "2026-12-11T07:30:00Z"`;
    - a zero `Interrupted` marshals with no `interrupted_at` key.
  - `routes_test.go`: add `"POST /api/v1/sessions/{id}/interrupt": true` to `want` in `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse`.

- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "web interrupt tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/web/ -run "Interrupt|SessionOf|TheIntegrationFlag"'`. Expected: FAIL (no route; the field is undefined).

- [ ] **Step 3: Implement.**
  - `interruptSession` follows `landSession`: `c.session()`, then `c.request(func(req core.ReqID) { l.client.Interrupt(id, req) })`, then `interruptedJSON{Interrupted: reply.Interrupted, Notices: notes}`. `c.request` already puts a request's `Notice{Info}` among `notes` and maps a refusal to 409, `errPending` to 202 for a phone and 503 for a token, and a stopping daemon to 503.
  - In `sessionOf`, set `InterruptedAt` from `v.Interrupted.UTC().Format(time.RFC3339)` when it is non-zero. Give the field a doc comment: "when loom last interrupted the session's turn; left out for none; memory only, so absent after a relaunch or a daemon restart".
  - The table entry:

    ```go
    typed(l, spec{method: http.MethodPost, path: "/api/v1/sessions/{id}/interrupt", integration: true, log: "interrupt", client: "interrupt", ok: http.StatusOK, doc: …}, l.interruptSession)
    ```

    Write the `doc` from this text. Keep it within 700 bytes (`TestRoutes_EveryRouteHasADoc`), shortening the wording if needed:

    > Interrupts the session's running turn through its loom mod, as Esc would: the work so far stays and messages already waiting run next. `{interrupted, notices}`, `interrupted` false when no turn was running (nothing changes). It cuts the main turn only: shell commands that turn ran and subagents carry on and report in later turns. 409 with the model's words while an ask or dialog is open, or for a session not running Claude or without a live loom mod; past N s it is 202 `{"pending": true}` for a phone and 503 for a token.

    Build N with `strconv.Itoa(int(replyWait/time.Second))`, as `/land`'s doc does.

- [ ] **Step 4: Regenerate.** Run `loom job run -d "web generate + tests" -- sh -c 'go generate ./internal/web && CGO_ENABLED=0 go test ./internal/web/...'`. Expected: PASS, including:
  - `TestContract_GeneratedFilesAreFresh`;
  - `TestContract_FieldsOnlyGrow`, which only gains lines (the route, `interrupted`, `interrupted_at`);
  - `TestRoutes_EveryRouteHasADoc`.

  The regeneration rewrites `gen.ts`, `web-api.md` and `api.fields`. `interrupted_at` is optional in `gen.ts` (omitempty), so no fixture changes.

- [ ] **Step 5: Format and commit.**

```bash
gofmt -w internal/web/api.go internal/web/routes.go internal/web/fleet.go internal/web/api_test.go internal/web/integration_test.go internal/web/fleet_test.go internal/web/routes_test.go
git add internal/web/api.go internal/web/routes.go internal/web/fleet.go internal/web/api_test.go internal/web/integration_test.go internal/web/fleet_test.go internal/web/routes_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields
git commit -m "[ADEVT-615] feat(web): POST /sessions/{id}/interrupt on the integration listener, and interrupted_at" -- <the same paths>
```

The internal/web suite has no session with a live mod, so the route's 200 body is not driven there. Task 4's CLI tests carry the same `Reply.Interrupted` over the real wire, through a daemon with a played mod.

---

### Task 4: `loom session interrupt <title>`, the loom context and `USAGE.md`

**Files:**
- Modify:
  - `internal/cli/session.go` (the command, registered after `send`, and its wait);
  - `internal/cli/join.go` (`awaitInterrupt`, beside `awaitSend`);
  - `internal/cli/session_test.go`;
  - `internal/cli/README.md` (the `join.go` row and a `session interrupt` row);
  - `session/loom_context_sessions.md`;
  - `USAGE.md` (the Session Subcommands table, after `session send`).

**Interfaces:**
- Consumes:
  - `(*rpc.Client).Interrupt(id, req)`;
  - `Reply.Interrupted`;
  - `Notice{Req, Info}` on an idle answer;
  - Task 1's refusal texts.
- Produces:
  - `func newSessionInterruptCmd(workspace *string) *cobra.Command`;
  - `func (c *client) awaitInterrupt(req core.ReqID) (core.Reply, error)`: one loop over events, as `awaitSend`'s. It ends on the `Reply` naming `req`, writes a `Notice{Req: req}`'s `Info` to `errOut` as `loom: <info>`, and returns `ctx`'s error on an interrupt of the wait.

- [ ] **Step 1: Write the failing tests** in `internal/cli/session_test.go`.
  - Factor `modSession` into `modSessionWith(t, hello core.ModHello)`; `modSession` calls it with `core.ModHello{Mod: 1}`.
  - Add `playInterrupt(t, host core.ModHost, launch, reason string)`, shaped as `playMod`. It answers the first inbox message, which it requires to have `Interrupt: true`, with `queued` then `complete` with `Reason: reason` (and `TurnID: "t1"` for "aborted").
  - Tests:
    - `TestSessionInterrupt_SaysTheTurnWasCut`: with `modSessionWith(t, core.ModHello{Mod: 1, Interrupt: true})` and `playInterrupt(…, "aborted")`, running `interrupt alpha -w ws-a` returns no error and stdout `Interrupted the turn of "alpha" in ws-a\n`.
    - `TestSessionInterrupt_SaysWhenNoTurnRan`: with "idle", there is no error and stdout is `"alpha" in ws-a had no turn running; nothing changed\n`.
    - `TestSessionInterrupt_ARefusalFailsWithTheModelsWords`: with `modSession(t)` (a hello without `Interrupt`), the error contains `cannot interrupt a turn: pause and resume it`, and stdout is empty.
    - `TestSessionInterrupt_AnInterruptOfTheWaitSaysItWasSent`: no mod plays. Cancel the command's context as `TestSessionSend_AnInterruptAfterQueuedSaysItWasDelivered` does. The error is `stopped waiting: the interrupt was sent to "alpha" and may still cut its turn`.

- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "cli interrupt tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/cli/ -run "SessionInterrupt|LoomContext"'`. Expected: FAIL (unknown command "interrupt").

- [ ] **Step 3: Implement.**
  - `newSessionInterruptCmd`:
    - `Use: "interrupt <title>"`, `cobra.ExactArgs(1)`, an `--id` flag as `newSessionOpCmd` has.
    - `Short: "Interrupt a session's running turn, as Esc would: its work stays, and waiting messages run next"`.
    - `Long` adds that only the main turn is cut (running shell commands and subagents carry on and report later), and that it is refused while the session asks something.
    - `loomErrors(c)`, and `signal.NotifyContext(…, os.Interrupt)` as `send` has.
    - `findSession`, then `d.Interrupt(s.ID, sessionReq)`, then `d.awaitInterrupt(sessionReq)`.
    - Map `context.Canceled` to the Ctrl-C text above. A Reply's `Err` is returned as the error (exit 1). `Interrupted` picks between the two stdout lines; both exit 0.
  - Register the command in `newSessionCmd` after `newSessionSendCmd`.

- [ ] **Step 4: The loom context and the docs.**
  - `session/loom_context_sessions.md`: the `pause/resume/kill` bullet becomes:

    > `loom session interrupt <title>`, `loom session pause <title>`, `loom session resume <title>` and `loom session kill <title> -y`, which removes that session's worktree and deletes the branch loom made for it, with whatever was never merged or pushed; interrupt ends its running turn as Esc would, and messages waiting for it run next.

    The guidance line's last sentence becomes "Interrupt, kill, pause or resume a session only when the user asks." Add the command to no per-launch allow list.
  - `USAGE.md`: a row after `session send`:

    > `session interrupt <title> [--id <n>]` — End the session's running turn through the loom mod, as Esc would: its work stays, the session stays up, and messages already waiting run next. Prints whether a turn was cut; with none running nothing changes. Only the main turn stops: shell commands it was running finish in the background and subagents carry on, each reporting in a later turn (a notice says so when only subagents are working). Refused while the session asks something (answer it instead), for another agent than Claude, and for a session without a live loom mod or with one too old to interrupt (pause and resume it). Ctrl-C stops waiting; the interrupt may still land.
  - `internal/cli/README.md`: add `awaitInterrupt` to the `join.go` row, and a `session interrupt` row: "`Interrupt` and a wait for its `Reply` (`awaitInterrupt`), printing whether a turn was cut".

- [ ] **Step 5: Run.** Run `loom job run -d "cli + session tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/cli/ ./session/'`. Expected: PASS, including `TestLoomContext_NamesRealSessionFlags`, which now sees `loom session interrupt`.

- [ ] **Step 6: Format and commit.**

```bash
gofmt -w internal/cli/session.go internal/cli/join.go internal/cli/session_test.go
git add internal/cli/session.go internal/cli/join.go internal/cli/session_test.go internal/cli/README.md session/loom_context_sessions.md USAGE.md
git commit -m "[ADEVT-615] feat(cli): loom session interrupt <title>" -- <the same paths>
```

---

### Final gates (after Task 4, before the whole-branch review)

- [ ] `loom job run -d "full suite" -- sh -c 'CGO_ENABLED=0 go test -timeout 30m ./...'`. Expected: PASS.
- [ ] `loom job run -d "race" -- sh -c 'CC=clang CGO_ENABLED=1 go test -race ./core/... ./internal/web/... ./internal/cli/... ./internal/modserver/...'`. Expected: PASS.
- [ ] `loom job run -d "vet" -- sh -c 'CGO_ENABLED=0 go vet ./...'`. Expected: no output. golangci-lint is skipped locally, per CLAUDE.md.
- [ ] `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')`. Expected: no output.
- [ ] `go run ./tools/claudemd -v`. Expected: within budget, and no broken references.
