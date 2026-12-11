# Listing a session's slash commands — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `GET /api/v1/sessions/{id}/commands` on the integration listener lists the slash commands the session's own Claude offers, labelled by source and marked with whether loom runs each from a chat, from a list the loom mod keeps current.

**Architecture:** The loom mod already sends `$.command.list()` in its hello; it now sends descriptions and plugins too, and re-sends the list whenever it changes (each pump round and each turn's end) to a new mod endpoint, so the model's copy stays fresh for `send` and for the new `ReadCommands` request. `ReadCommands` labels each entry (project or user by finding its file) in a job and answers with a `Reply` field; the web layer serves it as a typed, integration-flagged read route.

**Tech Stack:** Go (core, internal/modserver, internal/web, session), the embedded TypeScript mod (`session/claudemod/mod/hooks/register.ts`), the generated web contract (`go generate ./internal/web`, Vite bundle).

**Spec:** `docs/superpowers/specs/2026-12-11-session-slash-commands-route-design.md` (read it with this plan; it argues the why).

## Global Constraints

- Every commit message starts `[ADEVT-624]`, then a conventional type and scope (`feat(core,modserver,claudemod): …`), and ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Stage and commit by path (`git add <paths>`, `git commit -- <paths>`); never `-a`, `git add -A` or `.`. Scratch files outside the worktree.
- Builds, tests and `go vet` go through loom's queue: `loom job run -d "<what>" -- env CGO_ENABLED=0 go test ./core/ -run '<pattern>'` (foreground, or `run_in_background`). Never run loom itself (`./loom`, `go run .`).
- Format only listed files: `gofmt -w <files>`; never `gofmt -w .`.
- Never hand-edit `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `docs/specs/web-api.md`, `internal/web/ui/src/api/gen.ts`, `internal/web/api.fields` or `internal/web/dist/`: regenerate them.
- No mod protocol bump: `claudemod.Version`, `MOD_VERSION` and `/v1` stay as they are.
- Limits: `maxModCommands` stays 2000; `maxCommandDescription = 300` (characters, cut by the mod and again by the model); a listed name is 1 to 256 bytes of valid UTF-8 with no control character; a plugin name at most 128 bytes.
- Fixed values: `source` ∈ `builtin | plugin | project | user | mcp`; `args` ∈ `none | optional | required`.
- Refusal texts, verbatim: `"this session's Claude has not listed its commands yet: try again in a moment"`, `"this session's loom mod has not said hello yet: try again in a moment"` (listing only), `"loom doesn't run an MCP server's prompt from a chat"`, `"loom can't send /<name> from a chat: its name has characters a reply can't carry"`, `"/reload-skills takes no arguments"`. Every text `commandRefusal` answers today stays byte-for-byte.
- The mod stays a carrier (no policy in TypeScript) and reaches nothing beyond `$.env`, `$.http`, `$.prompt`, `$.command`, `$.session`, `$.clock`, `$.ui.log`.

## Review Focus

- **A daemon restart before the mod's next hello:** the restarted daemon's link has no poller, and the mod's `/commands` post must be recorded, never answered 409 (a 409 stops the mod's pump for good). Pinned in Task 1.
- **A list past the mod socket's 1 MiB body cap:** 400, and the model keeps the list it had. Pinned in Task 1.
- **A plugin listing a name with a control character, invalid UTF-8 or over 256 bytes:** that entry is dropped from the listing and the rest kept. Pinned in Task 1.
- **A name listed twice (a built-in and a user skill, e.g. `code-review`):** both entries listed, both not runnable with the built-in's refusal, matching what `send` does. Pinned in Task 2.
- **A session whose account dir can't be resolved:** the route still answers 200, every `user` entry stays `user`. Pinned in Task 2.

---

### Task 1: The mod keeps the daemon's command list current

**Files:**
- Modify: `core/mod.go` (`ModCommand`, `modLink`, `ModHello`, `ModHost`), `core/mod_command.go` (`listedOf`, `recordCommands`, `ModCommands`), `core/loop_mod.go` (forwarder)
- Modify: `internal/modserver/server.go` (route, body type, handler)
- Modify: `session/claudemod/mod/hooks/register.ts`
- Test: `core/mod_command_test.go`, `internal/modserver/server_test.go` (`fakeHost`), `internal/modserver/realclaude_test.go` (`queueHost`, new real-Claude test)
- Docs: `session/claudemod/CLAUDE.md` (third intro paragraph), `session/claudemod/README.md`, `internal/modserver/CLAUDE.md` (intro's endpoint list), `internal/modserver/README.md`, `docs/superpowers/specs/2026-10-22-slash-commands-design.md` (Limits: a command gained after the hello)

**Interfaces:**
- Produces:
  - `type ModCommand struct { Name string \`json:"name"\`; Source string \`json:"source"\`; Description string \`json:"description,omitempty"\`; Plugin string \`json:"plugin,omitempty"\` }`
  - `modLink.listed []ModCommand` (Claude's order, bounded by `listedOf`), `modLink.listedAt time.Time`, beside the unchanged `modLink.commands map[string]bool`
  - `func (l *modLink) recordCommands(list []ModCommand)`: sets `commands = commandsOf(list)`, `listed = listedOf(list)`, `listedAt = time.Now()`; nil list gives nil `commands` and nil `listed`
  - `func listedOf(list []ModCommand) []ModCommand`
  - `ModHost.ModCommands(launch, poller string, commands []ModCommand) error`, on `*Model` and `*Loop`
  - mod endpoint `POST /v1/commands`, body `{launch, poller, commands}`

- [ ] **Step 1: Write the failing core tests** in `core/mod_command_test.go`:
  - `TestListedOf_KeepsWhatAListCanShow`: keeps `{Name: "plugin:github:github:AssignCodingAgent (MCP)", Source: "mcp"}` and a 256-byte name; drops a 257-byte name, `"bad\x01"`, `"\xff"`, `""`, and `Source: "elsewhere"`; cuts a 400-character description to 300 characters and a 200-byte plugin to 128 bytes (on a rune boundary); keeps order and duplicates; caps at `maxModCommands`; `listedOf(nil) == nil`.
  - `TestModCommands_ReplacesTheListSendJudgesBy`: `commandInst` (hello with `sessionCommands`); `/fresh` is refused `"this session's Claude has no /fresh command"`; `m.ModCommands("L1", "", append(sessionCommands, ModCommand{Name: "fresh", Source: "user"}))` returns nil; `m.Send(id, Message{Text: "/fresh", Origin: OriginWeb}, 5)` puts a message with `Command == "fresh"` in the inbox; the link's `listed` ends with `fresh` and `listedAt` is set.
  - `TestModCommands_RefusesAnotherPollerAndAnUnknownLaunch`: after `ModHello("L1", ModHello{Mod: 1, Poller: "p1", Commands: sessionCommands})`, `ModCommands("L1", "p0", …)` is `ErrModSuperseded` and `ModCommands("L9", "p1", …)` is `ErrModUnknownLaunch`; the list is unchanged after both.
  - `TestModCommands_BeforeAnyHelloIsRecorded`: `modInst` with no hello; `ModCommands("L1", "p1", sessionCommands)` is nil and `/hello` then sends as a command (Review Focus: a daemon restart).
  - `TestModHello_KeepsDescriptionsAndPlugins`: a hello with `{Name: "review:pr", Source: "plugin", Description: "Review a PR", Plugin: "review"}` leaves that entry in `listed`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core mod list tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestListedOf|TestModCommands|TestModHello_Keeps'`
Expected: FAIL (undefined: `listedOf`, `ModCommands`, fields).

- [ ] **Step 3: Implement** the produced core names. `ModHello` calls `l.recordCommands(h.Commands)` where it sets `l.commands` today. `ModCommands` resolves the link with `askLink(launch, poller)` (an unknown launch, then another poller than the recorded hello's; a post before any hello is accepted) and calls `recordCommands`; it changes no liveness. `*Loop.ModCommands` forwards through `l.modCall` as `ModCall`'s does.

- [ ] **Step 4: Run them to see them pass**, with the existing slash-command tests

Run: `loom job run -d "core mod tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestListedOf|TestModCommands|TestModHello|TestCommandsOf|TestSend_ASlashCommand|TestMod_'`
Expected: PASS.

- [ ] **Step 5: Write the failing modserver test** `TestCommands` in `internal/modserver/server_test.go`, after giving `fakeHost` a `ModCommands` that applies `askErr(launch, poller, "")` and appends the list to a `lists [][]core.ModCommand` field:
  - `post(t, c, api("/commands"), `{"launch":"L1","poller":"p","commands":[{"name":"fresh","source":"user","description":"d","plugin":""}]}`)` is 204 and `h.lists[0][0]` is `{Name: "fresh", Source: "user", Description: "d"}`;
  - launch `L9` is 404; poller `old` is 409;
  - a body of more than `maxBody` bytes is 400 and `h.lists` is unchanged (Review Focus: an oversized list).
  `queueHost` (realclaude_test.go) gets a `ModCommands` that replaces `h.commands` under its lock, so it still implements `core.ModHost`.

- [ ] **Step 6: Run it to see it fail**

Run: `loom job run -d "modserver tests" -- env CGO_ENABLED=0 go test ./internal/modserver/`
Expected: FAIL (404 for `/v1/commands`).

- [ ] **Step 7: Implement the route**: `mux.HandleFunc(route("POST", "/commands"), s.commands)`, a `commandsBody{Launch, Poller string; Commands []core.ModCommand}` decoded with `decode` and answered with `answer(w, s.host.ModCommands(…))`.

- [ ] **Step 8: Run modserver and core tests to see them pass**

Run: `loom job run -d "modserver+core" -- env CGO_ENABLED=0 go test ./internal/modserver/ ./core/`
Expected: PASS.

- [ ] **Step 9: Change the module** (`register.ts`), the module a carrier throughout:
  - `listCommands($): Promise<CommandEntry[] | undefined>`: `$.command.list()` mapped to `{name, source, description: c.description.slice(0, 300), plugin: c.plugin ?? ''}`, `undefined` (logged at debug) when the list fails.
  - The hello sends `commands: (await listCommands($)) ?? []`, and records the JSON it sent as the last list posted only when the list succeeded.
  - `refreshCommands($): Promise<void>`: chained on one module-level promise so posts go one at a time in order; lists, and when the list succeeded and its `JSON.stringify` differs from the last list posted, records it as posted (whatever the answer) and `POST /commands` with `{launch, poller: POLLER, commands}`. A 409 marks the instance superseded, and the pump stops for good at its next round as an inbox 409 stops it; a 404 or any other failure is logged at debug and ignored.
  - The pump awaits `refreshCommands($)` before each `GET /inbox`; the main loop's `turn.complete` (`e.agentId === undefined`) starts it with `void` after `next(e)` resolves, never awaiting it.

- [ ] **Step 10: Write the real-Claude test** `TestRealClaude_TheModKeepsItsCommandListCurrent` in `internal/modserver/realclaude_test.go` (opt-in, its own `startClaude`): the hello lists `clear` as `builtin` with a non-empty description; write `<work>/.claude/skills/loomprobe/SKILL.md` (frontmatter `name: loomprobe`, `description: loom probe skill`) and wait up to 60 s for `queueHost` to list `loomprobe`; write `<work>/.claude/commands/loomcmd.md` (frontmatter `description: loom probe command`), `host.queueCommand("r1", "reload-skills", "")`, wait for `r1`'s `complete`, then up to 60 s for `loomcmd` to be listed. Extend `TestRealClaude_ValidatesTheMod`'s pinned call list only if the validator reports a new call (it should not).

- [ ] **Step 11: Run the mod checks**

Run: `loom job run -d "claudemod tests" -- env CGO_ENABLED=0 go test ./session/claudemod/` (Expected: PASS), then the opt-in real-Claude runs: `loom job run -d "real claude mod" -- env CGO_ENABLED=0 LOOM_TEST_REAL_CLAUDE=1 go test ./session/claudemod/ ./internal/modserver/ -run RealClaude -timeout 30m`
Expected: PASS. If `reload-skills` is not listed by the installed Claude, report it as a blocker rather than weakening the test.

- [ ] **Step 12: Docs**: the endpoint and the hello's new fields in `internal/modserver/CLAUDE.md` (intro), both READMEs and `session/claudemod/CLAUDE.md`'s third paragraph ("the hello lists Claude's commands … and the module posts the list again whenever it changes"); the 2026-10-22 spec's Limits entry now reads that a command gained mid-session is listed within a poll round, a command file once Claude rescans. Run `loom job run -d "claudemd lint" -- env CGO_ENABLED=0 go test ./tools/claudemd/`.

- [ ] **Step 13: Commit**

```bash
gofmt -w core/mod.go core/mod_command.go core/loop_mod.go core/mod_command_test.go internal/modserver/server.go internal/modserver/server_test.go internal/modserver/realclaude_test.go
git add <every file above>
git commit -m "[ADEVT-624] feat(core,modserver,claudemod): keep the mod's command list current" -- <every file above>
```

### Task 2: `ReadCommands`: what a chat may run, labelled

**Files:**
- Modify: `core/mod_command.go` (`commandRule`, `commandRefusal`), `core/requests.go` (`opReadCommands`, `precondition`, `deliverTracked`, `outcome`), `core/model.go` (`Deliver` case), `core/events.go` (`Reply.Commands`), `core/events_json.go` (`replyJSON`), `core/iface.go`, `core/loop_core.go`, `core/seams.go`
- Create: `core/read_commands.go` (`ReadCommands`, `CommandsView`, `CommandEntry`, `commandsResult`, `readCommandsJob`, `labelCommands`)
- Modify: `session/claude_chat.go` (`ClaudeConfigDir`, `ChatDir` uses it)
- Generated: `core/rpc/methods_gen.go` (`go generate ./core/rpc`), `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`)
- Test: `core/mod_command_test.go`, `core/read_commands_test.go` (create), `core/requests_test.go`, `session/claude_chat_test.go`
- Docs: `core/README.md`, `USAGE.md` (the reply section near line 821 and `session send` near line 1458: `/reload-skills`, and "lists" in place of "listed when its loom mod said hello"), `docs/superpowers/specs/2026-10-22-slash-commands-design.md` (decision 1: the fourth built-in)

**Interfaces:**
- Consumes: Task 1's `modLink.listed`, `modLink.listedAt`, `modLink.commands`, `ModCommand`.
- Produces:
  - `func commandRule(name, source string, builtin bool) (args string, refusal string)`: args `"none"` (`clear`; `reload-skills` when `builtin`), `"required"` (`model`), else `"optional"`; refusal `""` for a name `commandName` passes that is `compact`, `clear`, `model`, a built-in `reload-skills`, or not a built-in; the built-in text `commandRefusal` uses today for any other built-in; for a name `commandName` fails, the MCP text when `source == "mcp"`, else the neutral text (Global Constraints).
  - `ReadCommands(id InstanceID, req ReqID)` in `core.Core` (a request: no `rpc:` comment)
  - `type CommandsView struct { Entries []CommandEntry; At time.Time }`
  - `type CommandEntry struct { Name, Description, Source, Plugin, Args string; Runnable bool; Refusal string }` (`Runnable == (Refusal == "")`)
  - `Reply.Commands CommandsView`
  - `func CommandsResultForTest(view CommandsView, err error) any` (core/seams.go), for Task 3's web test
  - `func (i *Instance) ClaudeConfigDir() (string, error)` (session)

- [ ] **Step 1: Write the failing rule tests** in `core/mod_command_test.go`:
  - `TestCommandRule`: table over `(name, source, builtin)` → `(args, refusal)`: `compact` optional ""; `clear` none ""; `model` required ""; `reload-skills` builtin none ""; `reload-skills` user optional ""; `exit` builtin optional with `"/exit is a built-in loom doesn't run from a reply: it may open a menu or end the session"`; `hello` user optional ""; `"github:Assign (MCP)"` mcp → the MCP text; `"a.b"` user → `"loom can't send /a.b from a chat: its name has characters a reply can't carry"`.
  - Add `{Name: "reload-skills", Source: "builtin"}` to `sessionCommands`; extend `TestSend_ASlashCommandRunsThroughTheMod` with `{OriginWeb, "/reload-skills", "reload-skills", ""}` and `TestSend_ASlashCommandIsRefusedByTheRules` with `{"reload-skills with arguments", "/reload-skills all", "", "/reload-skills takes no arguments", OriginWeb}`; a new `TestSend_ReloadSkillsNeedsTheList`: a hello whose list lacks it refuses `/reload-skills` with `"this session's Claude has no /reload-skills command"`, while `/compact` still runs unlisted as today.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core rule tests" -- env CGO_ENABLED=0 go test ./core/ -run 'TestCommandRule|TestSend_'`
Expected: FAIL.

- [ ] **Step 3: Implement `commandRule` and rewrite `commandRefusal` on it.** Order in `commandRefusal`: `--from`; the two no-list texts; a name other than `compact`, `clear`, `model` that the list doesn't name → "this session's Claude has no /<name> command"; `commandRule(name, "", builtin)`'s refusal; then the argument checks from its `args` (`none` with arguments → `"/<name> takes no arguments"`; `required` without → today's `/model` text).

- [ ] **Step 4: Run them to see them pass** (same command; the existing texts unchanged).

- [ ] **Step 5: Write the failing session test** `TestInstance_ClaudeConfigDir` in `session/claude_chat_test.go`: an instance on the default account answers `account.MainDir(account.Identity{})`; one on an unregistered account answers a `*MissingAccountError`; `ChatDir`'s existing tests stay green.

- [ ] **Step 6: Implement `ClaudeConfigDir`** with `ChatDir`'s resolution (`accountDir(i.Account())`, then `account.MainDir(account.Identity{})`, then an error "no Claude config dir"), and have `ChatDir` call it, keeping its error wrapping.

- [ ] **Step 7: Write the failing `ReadCommands` tests** in `core/read_commands_test.go`:
  - `TestLabelCommands`: temp `worktree`, `main` and `config` dirs. A `user` entry `release` with `worktree/.claude/commands/release.md` → `project`; `ship` with `worktree/.claude/skills/ship/SKILL.md` → `project`; `fe:button` with `worktree/.claude/commands/fe/button.md` → `project`; `shared` with both `worktree/.claude/commands/shared.md` and `config/commands/shared.md` → `user`; `mine` with `config/skills/mine/SKILL.md` → `user`; `borrowed`, when `worktree/.claude/skills` does not exist and `main/.claude/skills/borrowed/SKILL.md` does → `project`; `borrowed` again when `worktree/.claude/skills/` exists without it → `user`; with `configDir == ""` every `user` entry stays `user` (Review Focus); `builtin`, `plugin` and `mcp` entries keep their source and `Plugin`.
  - `TestReadCommands_AnswersTheListLabelledAndRuled`: `commandInst` plus a hello listing `{Name: "code-review", Source: "builtin"}` and `{Name: "code-review", Source: "user"}`; `m.ReadCommands(id, 5)`, run the job, deliver; the Reply's `Commands.Entries` are in hello order, `At` is the link's `listedAt`, and both `code-review` entries have `Runnable == false` with the built-in refusal (Review Focus).
  - `TestReadCommands_RunnableAgreesWithSend`: for every entry of `sessionCommands` as listed, `Send` of `"/"+name` (plus `" x"` when `Args == "required"`) is refused exactly when `!Runnable`, and with `Refusal`'s text when it is.
  - `TestReadCommands_RefusesWithoutAList`: no hello → `"list the commands of x: this session's loom mod has not said hello yet: try again in a moment"`; a hello with no `commands` (an older mod) → `"… this session's loom mod predates slash commands: pause and resume the session to update it"`; a hello with `[]` → `"… this session's Claude has not listed its commands yet: try again in a moment"`; each refusal `errors.Is(err, ErrRefused)` and spawns no job.
  - `TestReadCommands_LabelsStayUserWhenTheAccountIsUnknown`: an instance on an unregistered account still answers, its `user` entries `user`.
  - Cases in `TestRequests_RefuseWhatTheTUIRefuses`: `ReadCommands` of `term` ("list the commands of term: not allowed on a workspace terminal"), `aider` ("… the session does not run Claude"), `loading` ("… the session is busy (Loading)"), `paused` ("… the session is not running (Paused)"), `orphan` ("… the session is not running (Recoverable)"), `new` ("… the session has not started").

- [ ] **Step 8: Run them to see them fail**

Run: `loom job run -d "core read commands" -- env CGO_ENABLED=0 go test ./core/ -run 'TestLabelCommands|TestReadCommands|TestRequests_RefuseWhatTheTUIRefuses'`
Expected: FAIL.

- [ ] **Step 9: Implement `ReadCommands`** per the spec's "The model" section: `opReadCommands requestOp = "list the commands of"` with `opReadDiff`'s precondition plus `opReadTurns`' Claude check; after `admit`, `linkFor(inst)`: a `modAbsent` link refused with `webNoModReason(inst)`, then the three no-list texts; capture `slices.Clone(l.listed)`, `maps.Clone(l.commands)`, `l.listedAt`, `inst.GetWorktreePath()` and `inst.Path` on the loop; `m.spawn(m.track(req, id, readCommandsJob(…)))`. The job calls `inst.ClaudeConfigDir()` (an error leaves `configDir` empty), `labelCommands`, and rules each entry with `commandRule(e.Name, e.Source, commands[e.Name])`. Wire the result: `Reply.Commands`, its `replyJSON` field (both directions), `deliverTracked`, `outcome` and `Deliver` cases as `diffResult` has, `ReadCommands` in `core/iface.go`, its forwarder in `core/loop_core.go`, and `CommandsResultForTest` in `core/seams.go`.

- [ ] **Step 10: Regenerate the wire**

Run: `go generate ./core/rpc`, then `loom job run -d "protocol reference" -- env CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update`.

- [ ] **Step 11: Run core, rpc and session to see them pass**

Run: `loom job run -d "core rpc session" -- env CGO_ENABLED=0 go test ./core/... ./session/`
Expected: PASS (including `TestMethods_CoverCore`, `TestGenerated_IsFresh`, `TestLoopForwardsEachMethodToItsNamesake`, `TestCoreIsValueTyped`, `TestWire_EveryFieldSurvives`, `TestNoProductionCallsOfTestSeams`).

- [ ] **Step 12: Docs** (`core/README.md`, `USAGE.md`, the 2026-10-22 spec's decision 1), then commit:

```bash
gofmt -w <the Go files above>
git add <every file above, generated ones included>
git commit -m "[ADEVT-624] feat(core,session): list a session's commands, labelled and ruled, and let a reply run /reload-skills" -- <every file above>
```

### Task 3: The integration route

**Files:**
- Modify: `internal/web/reads.go` (`readCommands`, `commandsJSON`, `commandJSON`, `commandsJSONOf`), `internal/web/unions.go` (`commandSource`, `commandArgs`), `internal/web/routes.go` (the entry)
- Generated: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields` (`go generate ./internal/web`), `internal/web/dist/` (`pnpm -C internal/web/ui run build`)
- Test: `internal/web/reads_test.go`, `internal/web/api_test.go` (`recordingBackend`), `internal/web/routes_test.go`
- Docs: `internal/web/README.md` (the route among the integration routes)

**Interfaces:**
- Consumes: Task 2's `core.Core.ReadCommands`, `core.Reply.Commands`, `core.CommandsView`, `core.CommandEntry`, `core.CommandsResultForTest`.
- Produces: `GET /api/v1/sessions/{id}/commands`, client `commands`, log `commands`, 200 `{commands: [{name, description, source, plugin, args, runnable, refusal}], at}` (`at` RFC 3339 UTC; `commands` never `null`); unions `CommandSource` (`builtin`, `plugin`, `project`, `user`, `mcp`) and `CommandArgs` (`none`, `optional`, `required`).

- [ ] **Step 1: Write the failing web tests**:
  - `recordingBackend` gains `commands *core.CommandsView`: when set, `ReadCommands` spawns, through `b.Loop.SpawnForTest(…, false)`, a job answering `core.TrackedForTest(req, id, core.CommandsResultForTest(*b.commands, nil))`; when nil, it forwards to the loop.
  - `TestAPI_CommandsListsTheSessionsCommands` (reads_test.go): a view with `compact` (builtin, optional, runnable), `config` (builtin, refusal text), `flow:retro` (plugin `flow`) and `release` (project), `At` fixed; `env.readAnswer(".../commands")` is 200 with exactly that JSON (`assert.JSONEq`), and the action is logged as `commands` with `200 ok`.
  - `TestAPI_CommandsOfAPausedSessionIs409`: no fake; a Paused `apiInstance` answers 409 `"list the commands of resting: the session is not running (Paused)"`.
  - Add `"GET /api/v1/sessions/{id}/commands"` to `readOnly` in `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "web commands tests" -- env CGO_ENABLED=0 go test ./internal/web/ -run 'TestAPI_Commands|TestRoutes_'`
Expected: FAIL.

- [ ] **Step 3: Implement** the typed handler beside `readDiff` (`c.readSession()`, `c.read(func(req core.ReqID) { l.client.ReadCommands(id, req) })`, then `commandsJSONOf(reply.Commands)`), the two union types listed in `unions()`, and the route entry `typed(l, spec{method: http.MethodGet, path: "/api/v1/sessions/{id}/commands", integration: true, log: "commands", client: "commands", ok: http.StatusOK, doc: …}, l.readCommands)` after the diff route. The `doc` (at most 700 bytes) says: the commands the session's Claude offers, as its `/` lists them, kept current while it runs (a skill within a poll round, a command file once `/reload-skills` runs); the shape; `source` is Claude's with a user command found in the project as `project`; `runnable` false carries the reason a send is refused; a session not running, not Claude, or whose loom mod has not listed its commands is the model's 409.

- [ ] **Step 4: Regenerate and rebuild**

Run: `go generate ./internal/web`, then `loom job run -d "web bundle" -- pnpm -C internal/web/ui run build`, then `loom job run -d "web checks" -- sh -c 'pnpm -C internal/web/ui run typecheck && pnpm -C internal/web/ui run dist:check'`
Expected: both pass; `gen.ts` gains `commands`, `CommandSource`, `CommandArgs`.

- [ ] **Step 5: Run the web tests to see them pass**

Run: `loom job run -d "web tests" -- env CGO_ENABLED=0 go test ./internal/web/...`
Expected: PASS (including `TestContract_GeneratedFilesAreFresh`, `TestContract_FieldsOnlyGrow`, `TestRoutes_EveryRouteHasADoc`, `TestUnions_EveryFixedValueFieldIsTyped`).

- [ ] **Step 6: Docs** (`internal/web/README.md`), then the whole suite and vet:

Run: `loom job run -d "full suite" -- env CGO_ENABLED=0 go test -timeout 30m ./...` and `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...`
Expected: PASS. (golangci-lint is skipped locally, as the repo's CLAUDE.md allows; say so in the report.)

- [ ] **Step 7: Commit**

```bash
gofmt -w internal/web/reads.go internal/web/unions.go internal/web/routes.go internal/web/reads_test.go internal/web/api_test.go internal/web/routes_test.go
git add <every file above, generated ones and internal/web/dist included>
git commit -m "[ADEVT-624] feat(web): list a session's slash commands on the integration listener" -- <every file above>
```
