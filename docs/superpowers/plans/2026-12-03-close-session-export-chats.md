# Close a session from Weaver and export its chats: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Weaver can read every conversation of a session it created as turns JSON and download its raw chats as a zip, before it kills the session.

**Architecture:** `session/transcript` lists a Claude project dir (`List`) and the turns query gains `Of`; `session` finds the session's project dir strictly (`Instance.ChatDir`) and refreshes its chat archive on request (`Instance.ExportChat`); `core` adds two read requests (`ReadChats`, `ExportChats`) answered from jobs; `internal/web` adds `GET /sessions/{id}/chats` (JSON) and `GET /sessions/{id}/chats/archive` (a streamed zip), and `of` on the turns route, all on the integration listener.

**Tech Stack:** Go (CGO off), testify, the generated wire (`go generate ./core/rpc`) and web contract (`go generate ./internal/web`), the React app bundle (`pnpm -C internal/web/ui run build`).

**Spec:** `docs/superpowers/specs/2026-12-03-close-session-export-chats-design.md`

## Global Constraints

- Every commit message starts with `[ADEVT-39]`; commit by path (`git commit -- <paths>`), never `-a`.
- Heavy work (go test of more than one package, go vet, generators that compile, pnpm builds) goes through `loom job run`/`loom job submit`.
- Claude's files are only read: never moved, edited or deleted; every chat archive path comes from `ClaudeChatArchiveDir`.
- A `Job` reads no model state; files are read in jobs, never on the loop.
- The app's JSON only grows; generated files are regenerated, never hand-edited.
- No `rpc.Protocol` bump: methods and optional fields are added only.
- `internal/web/CLAUDE.md` (19,984/20,000 bytes) and `core/CLAUDE.md` (19,965/20,000) gain nothing net: text moves to `docs/claude/` to pay for any edit.

## Review Focus

1. **`of` that is not a session ID** (`../x`, `a/b`, an absolute path, upper-case UUID): 400 at the web layer and refused by the model, never a file outside the project dir. Test in Task 3 and Task 4.
2. **Another token's or a phone's session** on `chats` and `chats/archive`: 404 `no such session` on the integration listener. Test in Task 4.
3. **A conversation whose first line is longer than the head budget, or that holds no timestamp:** listed with `started` zero and `entrypoint` `""`, no error. Test in Task 1.
4. **No project dir** (the session never wrote a chat): `chats` answers empty lists, `chats/archive` is 409. Test in Task 2 and Task 4.
5. **A `Range` download of the zip:** 206 with the requested bytes, so Weaver can resume. Test in Task 4.

---

### Task 1: `transcript.List`, `ValidConversationID` and `Query.Of`

**Files:**
- Create: `session/transcript/index.go`, `session/transcript/index_test.go`
- Modify: `session/transcript/transcript.go` (the `Query` struct)

**Interfaces:**
- Produces:
  - `func ValidConversationID(id string) bool`: true for a lowercase UUID, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`.
  - `Query.Of string`: "the conversation to read, an `Index` ID; the caller resolves its path (core), `Read` ignores it."
  - `type Index struct { Conversations []ConversationFile; Agents []AgentFile }`
  - `type ConversationFile struct { ID, Entrypoint string; Current bool; Started, Updated time.Time; Bytes int64 }`
  - `type AgentFile struct { AgentInfo; Conversation string; Bytes int64 }`
  - `func List(dir, current string) (Index, error)`

- [ ] **Step 1: Write the failing tests** in `index_test.go`:
  - `TestValidConversationID`: true for `6f1e0c2a-2a4b-4c55-9d1e-0b6c2f3a4d5e`; false for `""`, `../x`, `a/b`, `/abs`, the same UUID upper-cased, one with a `.jsonl` suffix.
  - `TestList_ListsConversationsAndAgents`: a dir with two `<uuid>.jsonl` (first lines `{"type":"mode",…}` without timestamp, then a record with `"timestamp":"2026-12-03T08:00:00.000Z","entrypoint":"cli"`; the other `sdk-cli` and an earlier timestamp), one subagent `<uuid>/subagents/agent-a1.jsonl` with a sidecar `agent-a1.meta.json` (`{"agentType":"general-purpose","description":"look"}`), a non-UUID `notes.jsonl`, and a `tool-results/` dir. Asserts: two conversations ordered by `Started`, `Entrypoint` `sdk-cli` then `cli`, `Current` only on the `current` argument's ID, `Bytes` equal to the file sizes, `Updated` the mtime; one agent with `Conversation`, `Type` `general-purpose`, `Description` `look`, `Bytes`; nothing for `notes.jsonl` or `tool-results`.
  - `TestList_AHeadPastTheBudgetHasNoStartOrEntrypoint`: a conversation whose first line is longer than `headBudget` (set small through a test seam like `scanBudget`): listed, `Started` zero, `Entrypoint` `""`, no error.
  - `TestList_AnUnreadableDirIsAnError`: `List` of a path that does not exist returns an error.
- [ ] **Step 2: Run** `loom job run -d "transcript tests" -- env CGO_ENABLED=0 go test ./session/transcript/ -run 'TestValidConversationID|TestList_'`. Expected: FAIL (undefined: `List`, `ValidConversationID`).
- [ ] **Step 3: Implement** in `index.go`. `List` reads `dir` (`os.ReadDir`; its error returned wrapped), takes every regular `<id>.jsonl` with `ValidConversationID(id)`, and for each the regular `agent-<id>.jsonl` files of `subagent.SubagentsDir(<dir>/<id>.jsonl)` with `subagent.ValidAgentID`; agent fields from `agentInfo(path, id, f, size)`. A conversation's `Started` and `Entrypoint` come from `head(r io.ReaderAt, size int64) (time.Time, string)`: lines from the start, at most `headBudget` (var, `1 << 20`) bytes read, a line over `lineLimit` skipped, each line unmarshalled into `struct{ Timestamp time.Time; Entrypoint string }`, the first non-zero of each kept, stopping once both are found. Sort conversations and agents by `Started`, then `ID`. Add `Of` to `Query` with its doc comment.
- [ ] **Step 4: Run** the Step 2 command. Expected: PASS.
- [ ] **Step 5: Commit** `[ADEVT-39] feat(transcript): list a project dir's conversations and agents; Query.Of`.

### Task 2: `Instance.ChatDir` and `Instance.ExportChat`

**Files:**
- Modify: `session/claudetmp/locate.go` (add `Find`, `Locate` on top of it), `session/claude_chat.go`
- Test: `session/claudetmp/locate_test.go`, `session/claude_chat_test.go`

**Interfaces:**
- Consumes: nothing from Task 1.
- Produces:
  - `func Find(root, worktreePath string) (dir string, matches int, err error)` in `claudetmp`: `err` for a `ReadDir` failure other than `fs.ErrNotExist`; a missing root is `("", 0, nil)`; `dir` set only when `matches == 1`. `Locate` becomes `d, n, err := Find(…); return d, err == nil && n == 1`.
  - `func (i *Instance) ChatDir() (string, error)`: the dir of `ClaudeSession()`'s transcript when that dir exists, else `Find` under `claudeProjectsDir(i.Account())` for `i.GetWorktreePath()`; `("", nil)` when none; an error naming the session for several matches or a failed read.
  - `type ChatArchive struct { Path, Name string; Bytes int64 }` in `session`.
  - `func (i *Instance) ExportChat() (ChatArchive, error)`: `ChatDir()`; none is the error `"<title> has no chats to export"`; else `archiveClaudeChatFn(i.ConfigDir, dir, i.GetWorktreePath(), "export")`, then the zip's path (`chatArchivePath(configDir, src)`, the computation `archiveClaudeChat` uses, factored out), its base name and `Lstat` size.

- [ ] **Step 1: Write the failing tests:**
  - `TestFind_TellsNoneFromSeveralFromAFailedRead` (`locate_test.go`): a missing root `(…, 0, nil)`; one match `(dir, 1, nil)`; two dirs matching `Names(wt)` (the plain and the resolved spelling) `("", 2, nil)`; a root that is a file: an error.
  - `TestChatDir_FromTheTranscriptOrTheWorktree`: with `withChat` the transcript's dir; without a transcript path, the dir `chatFor` wrote; with no chat at all `("", nil)`; with the transcript's dir removed, the worktree's encoding.
  - `TestChatDir_SeveralMatchesIsAnError`.
  - `TestExportChat_SnapshotsAndNamesTheZip`: after `withChat`, `ExportChat()` returns a path under `ClaudeChatArchiveDir(inst.ConfigDir)`, `Name` its base, `Bytes` its size; the zip's manifest reason is `export`; a second call returns the same path and writes no new zip (mtime unchanged).
  - `TestExportChat_NoChatsIsAnError`: error text `has no chats to export`.
  - `TestExportChat_IntoTheConfiguredDir`: with `claude_tmp_archive_dir` set as `TestPause_SnapshotsTheChatIntoTheConfiguredDir` sets it, the path is under that dir.
- [ ] **Step 2: Run** `loom job run -d "chat dir tests" -- env CGO_ENABLED=0 go test ./session/ ./session/claudetmp/ -run 'TestFind_|TestChatDir_|TestExportChat_|TestKill_|TestPause_Snapshots|TestLocate'`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** `Find` and `Locate` in `locate.go`; `chatArchivePath`, `ChatArchive`, `ChatDir` and `ExportChat` in `claude_chat.go`. `chatDir` stays for Pause and Kill (best effort), now calling `Find` through `Locate` unchanged in behaviour.
- [ ] **Step 4: Run** the Step 2 command. Expected: PASS, the existing `TestKill_…`/`TestPause_Snapshots…` included.
- [ ] **Step 5: Commit** `[ADEVT-39] feat(session): find a session's chat dir strictly and export its chat archive`.

### Task 3: `Core.ReadChats`, `Core.ExportChats` and `ReadTurns` with `Of`

**Files:**
- Modify: `core/iface.go`, `core/loop_core.go`, `core/reads.go`, `core/requests.go`, `core/events.go` (Reply), `core/model.go` (Deliver's reply-only list)
- Generated: `core/rpc/methods_gen.go` (`go generate ./core/rpc`), `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`)
- Test: `core/reads_test.go`, `core/requests_test.go`

**Interfaces:**
- Consumes: `transcript.List`, `transcript.Index`, `transcript.ValidConversationID`, `Query.Of` (Task 1); `Instance.ChatDir`, `Instance.ExportChat`, `session.ChatArchive` (Task 2).
- Produces:
  - `ReadChats(id InstanceID, req ReqID)` and `ExportChats(id InstanceID, req ReqID)` on `Core` (requests, no line comment), documented beside `ReadTurns`.
  - `Reply.Chats transcript.Index` and `Reply.ChatArchive session.ChatArchive`.
  - ops `opReadChats = "read the chats of"`, `opExportChats = "export the chats of"`, in `precondition`'s `case opReadTurns, opReadChats, opExportChats:`.

- [ ] **Step 1: Write the failing tests** in `core/reads_test.go` (fixtures as `transcriptInst`):
  - `TestReadChats_RepliesWithTheIndex`: a project dir with the current conversation and one other; the Reply's `Chats.Conversations` has both, `Current` on `readsConv`.
  - `TestReadChats_NoChatDirIsAnEmptyIndex` and `TestReadChats_AnAmbiguousChatDirIsRefused` (Reply `Err` non-nil, `Chats` empty).
  - `TestReadTurns_OfReadsAnotherConversation`: `Query{Of: other}` answers the other file's turns, `Turns.Conversation == other`; with `Agent` set, that conversation's subagent.
  - `TestReadTurns_OfThatIsNoConversationIDIsRefused`: `Of: "../x"` refused on the loop (no job spawned).
  - `TestReadTurns_OfWorksWithoutARecordedTranscript`: an instance with no `ClaudeTranscriptPath` whose worktree encodes to a dir: served.
  - `TestExportChats_RepliesWithTheArchive`: `ChatArchive.Path` exists, `Bytes > 0`.
  - In `core/requests_test.go`, cases for `opReadChats` and `opExportChats` in `TestRequests_RefuseWhatTheTUIRefuses`: a workspace terminal and a non-Claude program refused; a Paused session admitted.
- [ ] **Step 2: Run** `loom job run -d "core read tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestReadChats_|TestReadTurns_|TestExportChats_|TestRequests_'`. Expected: FAIL (undefined methods).
- [ ] **Step 3: Implement** in `core/reads.go`: `ReadChats` admits, captures `inst` and the recorded conversation, spawns `m.track(req, id, readChatsJob(inst, current))` whose job calls `inst.ChatDir()` then `transcript.List(dir, current)` (no dir: empty `Index`); `ExportChats` spawns a job calling `inst.ExportChat()`; results `chatsResult{index, err}` and `chatArchiveResult{archive, err}` added to `outcome`, `deliverTracked` and `Deliver`'s reply-only case. `ReadTurns`: with `query.Of == ""` unchanged; else refuse on the loop when `!transcript.ValidConversationID(query.Of)`, and spawn a job that resolves the dir (`ChatDir`, which prefers the recorded transcript's), refuses `""` with `"<title> has no chats"`, and reads `transcript.Read(filepath.Join(dir, query.Of+".jsonl"), query.Of, query)`. Forwarders in `core/loop_core.go`. Then `go generate ./core/rpc` and the protocol reference update.
- [ ] **Step 4: Run** the Step 2 command, then `loom job run -d "rpc tests" -- env CGO_ENABLED=0 go test ./core/rpc/`. Expected: PASS (`TestGenerated_IsFresh`, `TestMethods_CoverCore`, `TestProtocolReference`, `TestLoopForwardsEachMethodToItsNamesake` included).
- [ ] **Step 5: Commit** `[ADEVT-39] feat(core,rpc): ReadChats, ExportChats and ReadTurns of any conversation`.

### Task 4: The web routes

**Files:**
- Modify: `internal/web/reads.go` (`turnsParams.Of`, `chatsJSON`, handlers), `internal/web/routes.go`, `internal/web/worker_routes.go` (`serveFile` takes a content type)
- Generated: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields` (`go generate ./internal/web`); `internal/web/dist/**` (`pnpm -C internal/web/ui run build`)
- Test: `internal/web/reads_test.go`, `internal/web/routes_test.go`, `internal/web/integration_test.go`

**Interfaces:**
- Consumes: `Core.ReadChats`, `Core.ExportChats`, `Reply.Chats`, `Reply.ChatArchive`, `Query.Of`, `transcript.ValidConversationID` (Tasks 1–3).
- Produces (the wire Weaver reads):
  - `chatsJSON{Conversations []chatConversationJSON "conversations"; Agents []chatAgentJSON "agents"}`, both lists never null.
  - `chatConversationJSON{ID "id", Entrypoint "entrypoint", Current "current", Started "started", Updated "updated", Bytes "bytes"}`, times through `stamp`.
  - `chatAgentJSON{ID "id", Conversation "conversation", Type "type", Description "description", Teammate "teammate", State agentPageState "state", Started "started", Missing "missing", Bytes "bytes"}`.
  - Routes: `typed` `GET /api/v1/sessions/{id}/chats` (`log: "chats"`, `client: "chats"`, `integration: true`); `page` `GET /api/v1/sessions/{id}/chats/archive` (`log: "chats_archive"`, `client: "chatsArchive"`, `integration: true`), its doc saying "A download, not a page"; `turnsParams.Of string \`query:"of"\``.
  - `serveFile(w, r, a, name, contentType string, f *os.File)`.

- [ ] **Step 1: Write the failing tests:**
  - `TestAPI_ChatsListsTheSessionsConversations` (JSON fields and order, logged as `chats`), `TestAPI_ChatsOfASessionWithNoChatsIsEmptyLists` (`{"conversations":[],"agents":[]}`).
  - `TestAPI_TurnsOfReadsAnotherConversation`; `TestAPI_TurnsOfThatIsNoConversationIDIs400` for `../x`, `A…` upper-case, `a/b`, with no job reaching the model.
  - `TestAPI_ChatsArchiveStreamsTheZip`: 200, `Content-Type: application/zip`, `Content-Disposition: attachment; filename="<name>.zip"`, the body the file's bytes; with `Range: bytes=0-9`, 206 and 10 bytes; no chats: 409 JSON with the model's text.
  - In `integration_test.go`: the creating token reaches `chats` and `chats/archive`; another token's session and a phone's are 404 `no such session`.
  - In `routes_test.go`: rename `TestRoutes_TheIntegrationFlagIsOnTheSevenAndNothingMutatingElse` to `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse`; add both routes to its read-only set; its page assertion allows `GET /api/v1/sessions/{id}/chats/archive` only.
- [ ] **Step 2: Run** `loom job run -d "web route tests" -- env CGO_ENABLED=0 go test ./internal/web/ -run 'TestAPI_Chats|TestAPI_TurnsOf|TestRoutes_|TestIntegration'`. Expected: FAIL.
- [ ] **Step 3: Implement** `readChats(c *call, _ struct{}) (chatsJSON, error)` through `c.read`; `readChatsArchive(w, r, device)` as `readMockup` does (`readSession`, `readAnswering` with `l.refuse` for JSON refusals), then `os.Open(reply.ChatArchive.Path)` (a vanished file: 409 `the chat archive could not be read`), the `Content-Disposition` header, and `serveFile` with `application/zip`; the worker callers pass `application/octet-stream`. `readTurns` checks `p.Of` with `transcript.ValidConversationID` (400 `of "<value>": not a conversation id`) and passes it as `Query.Of`. Route entries with docs per the spec. Then `go generate ./internal/web`, `loom job run -d "ui deps" -- pnpm -C internal/web/ui install --frozen-lockfile` (the worktree has no `node_modules`), and `loom job run -d "ui build" -- pnpm -C internal/web/ui run build`.
- [ ] **Step 4: Run** `loom job run -d "web tests" -- env CGO_ENABLED=0 go test ./internal/web/...` and `loom job run -d "web dist check" -- pnpm -C internal/web/ui run dist:check`. Expected: PASS (`TestContract_FieldsOnlyGrow`, `TestContract_GeneratedFilesAreFresh` included).
- [ ] **Step 5: Commit** `[ADEVT-39] feat(web): chats index and archive routes, turns of any conversation, on the integration listener`, then `[ADEVT-39] build(web): rebuild the app bundle`.

### Task 5: Docs and the full gates

**Files:**
- Modify: `internal/web/CLAUDE.md` (the renamed test, paid for by moving a sentence to `docs/claude/web-layer.md`), `docs/claude/web-layer.md` ("the seven", the flagged set, the archive page exception), `internal/web/README.md` (routes), `core/README.md` (the two requests), `session/README.md` (`ChatDir`, `ExportChat`), `docs/ARCHITECTURE.md` only if it lists integration routes.

- [ ] **Step 1: Edit the docs**; check budgets with `go run ./tools/claudemd -v`.
- [ ] **Step 2: Run the gates:** `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` (empty); `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...`; `loom job run -d "full suite" -- env CGO_ENABLED=0 go test -timeout 30m ./...`; `loom job run -d "race" -- env CC=clang CGO_ENABLED=1 go test -race ./core/... ./internal/web/... ./session/...`. Expected: all PASS; golangci-lint skipped (the machine's v2 rejects the repo config), said so in the report.
- [ ] **Step 3: Commit** `[ADEVT-39] docs: the chats routes and the integration listener's flagged set`.
- [ ] **Step 4: Whole-branch review** by one fresh reviewer, fixes committed.
- [ ] **Step 5: Comment on ADEVT-39** with the contract (the spec's "Weaver's close sequence" and section 1–3 shapes), the branch, and the commits.
