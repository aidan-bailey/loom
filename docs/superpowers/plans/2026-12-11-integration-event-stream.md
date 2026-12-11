# Integration Event Stream Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `GET /api/v1/integration/stream` on the integration listener sends an integration token server-sent events about the sessions it created: state, asks and transcript growth.

**Architecture:** A new part of the web layer, `feed` (`internal/web/integration_stream.go`), is a sink that keeps its own `projection` and each session's owner and transcript from `core.ViewsChanged`, and fans `session`, `gone` and `turns` events out to per-token streams. A watcher goroutine of the part stats the transcripts of sessions with an open stream every 250 ms. The device stream's hub is untouched but for its frame-writing loop, which both share.

**Tech Stack:** Go, `net/http` SSE, testify; the web contract generator (`internal/web/internal/gen`).

**Spec:** `docs/superpowers/specs/2026-12-11-integration-event-stream-design.md`

## Global Constraints

- Every commit message starts `[ADEVT-619]`, conventional type and scope after it; commit with explicit `-- <paths>`.
- Builds and tests go through the work queue: `loom job run -d "<what>" -- env CGO_ENABLED=0 go test ...`.
- The device stream sends exactly what it sends today: `streamEvents()`, `snapshotJSON` and every existing `api.fields` line are unchanged.
- A sink (`apply`) never blocks and does no I/O, file stats included. Every goroutine the part starts defers `l.recoverPanic("feed")` first.
- A token never learns of a session whose `CreatedBy` is not its name.
- Values from the spec: path `GET /api/v1/integration/stream`; events `snapshot`, `session`, `turns`, `gone`, `ping`, `bye`; ping every `pingEvery`; watcher every 250 ms; at most 4 streams per token and 16 in all; queue `streamQueue`; write bound `streamWriteTimeout`.
- Never edit generated files by hand: `go generate ./internal/web`, `go generate ./core/rpc`, `go test ./core/rpc -run TestProtocolReference -update`.
- The transcript path never appears in any JSON the web layer sends.

## Review Focus

1. A session whose `CreatedBy` changes or whose workspace stops being served: its owner's streams get `gone`, and no other token hears anything.
2. A transcript that is missing, unreadable or shrinks (a `/clear` starts a new conversation file): no panic, no event for a failed stat, and a `turns` event with the new conversation when the path changes.
3. A stream opening while the watcher is mid-tick: the snapshot's cursor and the following `turns` events never skip a growth (Task 3's seeding rule).
4. A token removed and added again under the same name: the old streams end with no `bye` (compare `IntegrationToken.Created`, as the hub compares `paired`).
5. A slow reader: its stream is ended at `streamQueue` and the drain and the other streams are not held.

---

### Task 1: The view carries the transcript

**Files:**
- Modify: `core/view.go` (beside `CreatedBy`), `core/views.go` (`viewOf`)
- Test: `core/views_test.go` (or the file that tests `viewOf`)
- Regenerate if they change: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`

**Interfaces:**
- Produces: `InstanceView.Conversation string` (Claude's session ID, "" before the first `SessionStart`) and `InstanceView.TranscriptPath string`, both from `inst.ClaudeSession()`.

- [ ] **Step 1:** Write `TestViewOf_CarriesTheConversationAndItsTranscript`: an instance that applied a parent `SessionStart` (session ID `c0ffee…`, a transcript path) has both in its view; one that has not has both empty. Build the instance the way the neighbouring hook tests do.
- [ ] **Step 2:** Run `go test ./core -run TestViewOf_CarriesTheConversation`; expect a compile failure on the fields.
- [ ] **Step 3:** Add the fields and fill them in `viewOf`.
- [ ] **Step 4:** Run `go test ./core/... ./app/... ./ui/...`; regenerate the protocol reference if `TestProtocolReference` fails; fix any `ViewForTest` fallout (`docs/claude/testing-pitfalls.md`).
- [ ] **Step 5:** Commit `[ADEVT-619] feat(core): a session's view names its conversation and transcript`.

### Task 2: The stream part: snapshot, session, gone

**Files:**
- Create: `internal/web/integration_stream.go`, `internal/web/integration_stream_test.go`
- Modify: `internal/web/stream.go` (lift the write loop), `internal/web/web.go` (`startParts`, `stopParts`, the `Layer` field), `internal/web/integration.go` (`integrationMux`)
- Modify tests: `TestIntegrationMux_MountsOnlyTheFlaggedRoutesBehindTheBearer` if it counts paths

**Interfaces:**
- Consumes: Task 1's fields.
- Produces:
  - `func serveFrames(w http.ResponseWriter, r *http.Request, out <-chan sseFrame, done <-chan struct{}, bye func() bool, ping time.Duration)`: the body of `hub.serveStream` from the header writes on; `hub.serveStream` calls it.
  - Types (JSON): `feedCursorJSON{Conversation string "conversation"; End int64 "end"}`, `feedSessionJSON{Session sessionJSON "session"; Turns *feedCursorJSON "turns"}`, `feedSnapshotJSON{Build string "build"; Sessions []feedSessionJSON "sessions"}`, `feedGoneJSON{Session core.InstanceID "session"}`, `feedTurnsJSON{Session core.InstanceID "session"; Conversation string "conversation"; End int64 "end"}`.
  - `const maxFeedsPerToken = 4`, `maxFeeds = 16`, `feedWatchEvery = 250 * time.Millisecond`.
  - `type feed struct` with `newFeed(l *Layer) *feed`, `apply(evs []core.Event)`, `subscribe(token string) (*feedSub, error)`, `release(*feedSub)`, `serve(w, r, device string)`, `close()`; `Layer.feed *feed`.
  - `func integrationStreamEvents() []streamEvent` in table order `snapshot, session, turns, gone, ping, bye`.

**Behaviour the tests pin** (unit tests drive `feed.apply` with hand-built `core.WorkspacesChanged`/`ViewsChanged`/`ModelChanged`; route tests use `integrationEnv`, `ownedInstance`, `integrationDo` and `readFrames`):

- [ ] **Step 1: failing tests**
  - `TestFeed_StartsWithASnapshotOfTheTokensOwnSessions`: tokens `weaver` and `other`, sessions owned by each and one with `CreatedBy == ""`; `weaver`'s snapshot lists only its own, `sessions` is `[]` not null for a token with none, `build` is the layer's.
  - `TestFeed_AStateChangeIsASessionEventForItsOwnerOnly`: status to Prompting and an ask added to `weaver`'s session → one `session` event on `weaver`'s stream carrying the new status and ask; `other`'s stream gets none (`none(100ms)`).
  - `TestFeed_ANewSessionIsASessionEventAndARemovedOneIsGone`, including a workspace that stops being served and a `CreatedBy` that changes.
  - `TestFeed_AnUnchangedViewSendsNothing`.
  - `TestFeed_AFifthStreamEndsTheTokensOldestAndSixteenAreTheMost` (503 with `errStreamsFull`'s text).
  - `TestFeed_ARemovedTokenEndsItsStreamsWithNoBye`, and the same name added again (another `Created`) ends the old ones.
  - `TestFeed_AStreamThatCannotKeepUpIsEnded`.
  - `TestFeed_TheLayersCloseSendsBye`.
  - `TestIntegrationStream_NeedsABearerAndTakesGetOnly`: cookie 400, bad bearer 401, HEAD 405, and the phone listener answers 404 for the path.
  - `TestIntegrationStream_AStatusChangeAndAnAskArriveWithinASecond`: through `integrationEnv` with the part's real intervals; assert `frame.At` within 1 s of the change.
  - `TestIntegrationStreamEvents_EveryFrameTheFeedSendsIsInTheTable` (Task 3 extends it to `turns`).
- [ ] **Step 2:** Run `go test ./internal/web -run 'TestFeed_|TestIntegrationStream'`; expect compile failures.
- [ ] **Step 3: implement.**
  - `feed` holds under one mutex: a `*projection` fed `setWorkspaces`, `setViews`, `setQueue`; `owners map[core.InstanceID]feedOwner{token, conversation, path}` rebuilt per workspace from each `ViewsChanged`; `sent map[core.InstanceID]sessionJSON` (what streams were last told); `tokens map[string]time.Time` from `ModelChanged.View.Web.Integration.Tokens`; the subs.
  - `apply` updates state and wakes a flusher goroutine that waits `publishEvery` then diffs each owned session against `sent` with `reflect.DeepEqual`: a new or changed one is `session` to its token's subs, a vanished one `gone`. Model it on `hub.run`/`hub.flush`; do not share the hub's state.
  - `subscribe` refuses a closed part (`errHubClosed`) and a token `tokens` does not name (503, retried by the caller), applies the caps, queues the snapshot first.
  - `serve` is HEAD → 405, then `subscribe`, headers as `serveStream` minus the cookie, then `serveFrames`.
  - `integrationMux` mounts `GET /api/v1/integration/stream` behind `l.integrationAuthed`, passing `callerToken(device)`'s name to `feed.serve`.
  - Cursors (`Turns`) are null in this task.
- [ ] **Step 4:** Run `go test ./internal/web/...`; all green, the existing `TestStream_…` tests untouched and passing.
- [ ] **Step 5:** Commit `[ADEVT-619] feat(web): an event stream of a token's sessions on the integration listener`.

### Task 3: Transcript growth: the cursor and the turns event

**Files:**
- Modify: `internal/web/integration_stream.go`, `internal/web/integration_stream_test.go`

**Interfaces:**
- Produces: `feed.ends map[core.InstanceID]feedCursorJSON` (the cursor last told, per watched session); `feed.watchEvery time.Duration` and `feed.stat func(path string) (int64, error)` as test seams (default `os.Stat` size).

**The seeding rule (the algorithm tests cannot determine):**
1. The watcher, each `watchEvery`: under the lock, list `{id, conversation, path}` for sessions owned by a token with at least one sub and a non-empty path, and delete `ends` entries of every other session. Unlock, stat each. Lock again; for each stat that worked and whose `{conversation, size}` differs from `ends[id]`, store it and offer `turns` to the owner's subs. A failed stat changes nothing and sends nothing.
2. `subscribe`: under the lock, list the token's sessions with a path and no `ends` entry; unlock and stat them; lock again, store a stat only where `ends` still has no entry, then build the snapshot from `ends` and add the sub in that same critical section. A sub therefore starts from the cursor every later `turns` event is diffed against.
3. A `session` event's `turns` is `ends[id]`, null when absent.

- [ ] **Step 1: failing tests** (real files in `t.TempDir()`, views built by hand with `TranscriptPath`)
  - `TestFeed_TheSnapshotCarriesEachSessionsCursor`: a 120-byte transcript → `{conversation, end: 120}`; a session with no path → `turns: null`.
  - `TestFeed_AnAppendedRecordIsATurnsEventWithinASecond`: real `feedWatchEvery`; append a line, expect `turns` with the new size and `At` within 1 s.
  - `TestFeed_ANewConversationIsATurnsEvent`: the view's path and conversation change to a smaller file → `turns` with the new conversation and its size.
  - `TestFeed_AMissingTranscriptSendsNothingAndDoesNotEndTheStream`.
  - `TestFeed_NothingIsStattedWhileNoStreamIsOpen`: a counting `stat` seam stays at 0 with no sub, and at 0 for another token's sessions.
  - `TestFeed_AReconnectsSnapshotShowsWhatChangedMeanwhile`: close the stream, change the status and append to the file, open again: the snapshot has the new status and the new `end`.
  - `TestFeed_AStreamOpenedDuringATickMissesNoGrowth`: hold the `stat` seam mid-tick, subscribe, grow the file, release: snapshot `end` plus the `turns` events end at the file's size.
  - Extend `TestIntegrationStreamEvents_EveryFrameTheFeedSendsIsInTheTable` to see `turns`.
- [ ] **Step 2:** Run them; expect failures.
- [ ] **Step 3:** Implement the watcher goroutine (started by `newFeed`, stopped by `close`, `recoverPanic` first) and the rule above.
- [ ] **Step 4:** `go test ./internal/web/...` green; also `CC=clang CGO_ENABLED=1 go test -race ./internal/web -run 'TestFeed_|TestIntegrationStream|TestStream_'`.
- [ ] **Step 5:** Commit `[ADEVT-619] feat(web): the integration stream says when a session's transcript grows`.

### Task 4: The reference, the contract and the docs

**Files:**
- Modify: `internal/web/contract.go`, `internal/web/internal/gen/gen.go`, `internal/web/internal/gen/gen_test.go`
- Generated: `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/api.fields`, the UI bundle if `dist:check` needs it
- Docs: `internal/web/README.md` (stream section), `internal/web/CLAUDE.md` (one rule), `docs/claude/web-layer.md` (the integration listener section), `docs/ARCHITECTURE.md` if it lists the listener's routes

**Interfaces:**
- Produces: `ContractSpec.IntegrationEvents []ContractEvent`, filled from `integrationStreamEvents()`.

- [ ] **Step 1:** Failing generator tests: the docs output has `## Integration stream events` with the sentence "`GET /api/v1/integration/stream`, on the integration listener only, sends these server-sent events to an integration token about the sessions it created; the first is always `snapshot`." and one line per event; `gen.ts` has `export interface IntegrationStreamEvents`; `api.fields` has `event integration.<name> data=<ts>` for each of the six; every pre-existing `event …` line is byte-identical. Add `IntegrationStreamEvents` to `reserved`.
- [ ] **Step 2:** Run `go test ./internal/web/internal/gen/...`; expect failures.
- [ ] **Step 3:** Implement: walk the new events' types as answers, write the three outputs.
- [ ] **Step 4:** `go generate ./internal/web`; `go test ./internal/web/...` (`TestContract_GeneratedFilesAreFresh`, `TestContract_FieldsOnlyGrow`); `pnpm -C internal/web/ui run typecheck` and rebuild the bundle if `gen.ts`'s change requires it.
- [ ] **Step 5:** Docs. The package rule, in the repo's rule shape: the integration stream sends only sessions whose `CreatedBy` is the token's name, starts with a snapshot, replays nothing, stats transcripts only from the part's watcher and only for sessions with an open stream; **Enforced** by the Task 2 and 3 test names. Run `go run ./tools/claudemd -v` for the budget first.
- [ ] **Step 6:** Commit `[ADEVT-619] feat(web): the integration stream's events in the generated API reference` and `[ADEVT-619] docs(web): the integration stream`.

### Task 5: Gates

- [ ] `CGO_ENABLED=0 go test -timeout 30m ./...`
- [ ] `CC=clang CGO_ENABLED=1 go test -race ./internal/web/... ./core/...`
- [ ] `CGO_ENABLED=0 go vet ./...`, `gofmt -l` on tracked Go files, `GOOS=windows CGO_ENABLED=0 go build ./...`
- [ ] `go test -tags e2e ./e2e/...`
- [ ] One whole-branch review by a fresh reviewer; fix what it finds, each fix its own commit.
- [ ] Comment the summary and branch on ADEVT-619.
