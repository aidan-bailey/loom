# Per-session Instructions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `POST /api/v1/sessions` takes `instructions`, loom puts the text in that session's system prompt on every launch, and `GET /api/v1/launch-defaults` answers `instructions: true`.

**Architecture:** The record gains a boolean (schema 10); the text is a 0600 file under `<configDir>/instructions/`. `Instance.launchProgram` composes loom's context and the text into one prompt file at each launch and points the single `--append-system-prompt-file` at it. Core writes the file at create and removes it as it removes the MCP config; the web layer validates and passes the text through.

**Tech Stack:** Go, testify; `go generate ./internal/web` for the generated API files.

**Spec:** `docs/superpowers/specs/2026-12-16-session-instructions-design.md`

## Global Constraints

- The text is never logged, never in an error, a notice or a refusal.
- Limit: `maxPromptBytes` (64 KiB), after trimming trailing ` \t\r\n`.
- Files `0600`, directory `0700`, written with `config.AtomicWriteFile`.
- Claude programs only (`session.IsClaudeProgram`).
- A session without the field launches byte for byte as today.
- Never edit `gen.ts`, `docs/specs/web-api.md`, `api.fields`, `docs/specs/protocol.md` by hand.
- Heavy commands (tests, vet, generate that compiles) go through `loom job`; `CGO_ENABLED=0`.
- Commits: `[ADEVT-1553] <type>(<scope>): …`, by explicit path.

## Review Focus

- A title with a `/` or a space: the file name is `hooksFolderName(title)`, one path segment (Task 1 test).
- A config dir holding a single quote cannot be quoted in the flag: the write refuses, as `WriteMCPConfig` does (Task 1 test).
- The switch on but the context file missing: compose is the instructions alone, not a failed launch (Task 1 test).
- A second create of a title while a failed start's removal is pending must not have its file deleted by that removal (Task 2 test, the `mcpHeld` reservation).
- Instructions that are only whitespace are a create without instructions, with no file and no field (Task 3 test).

---

### Task 1: The record, the files and the launch (`session`)

**Files:**
- Create: `session/instructions.go`, `session/instructions_test.go`
- Modify: `session/storage.go` (field, `CurrentSchemaVersion = 10`), `session/storage_migrate.go` (case 9), `session/instance.go` (private field, `Snapshot`, `FromInstanceData`, accessors, Kill, `failedStartCleanup`), `session/subagent_hooks.go` (`launchProgram`), `session/agent/claude.go` and `session/agent/adapter.go` (comments), `cmd/workspace_migrate.go` and `cmd/workspace_migrate_shape_test.go` (mirror, fixture), `session/storage_migrate_test.go`
- Docs: `session/README.md`, `session/CLAUDE.md` if a rule is earned (check `go run ./tools/claudemd -v` headroom first)

**Interfaces (produces):**
- `InstanceData.Instructions bool` — `json:"instructions,omitempty"`
- `func (i *Instance) HasInstructions() bool`, `func (i *Instance) SetInstructions(on bool)`
- `func InstructionsPath(configDir, title string) string` — `<configDir>/instructions/<hooksFolderName(title)>.md`
- `func InstructionsPromptPath(configDir, title string) string` — same stem, `.prompt.md`
- `func WriteInstructions(configDir, title, text string) error` — refuses an empty dir and a path `hooks.SafePath` refuses
- `func HasInstructionsFile(configDir, title string) bool`
- `func (i *Instance) RemoveUnstartedInstructions()` — `RemoveUnstartedMCPConfig`'s rule
- `func SweepInstructions(configDir string, claimedTitles map[string]bool, cmdExec internalexec.Executor)` — `SweepMCPConfigs`'s rule over both suffixes
- unexported: `(i *Instance) instructionsProgram(program string, isClaude bool) (string, bool)` used by `launchProgram`; `(i *Instance) removeInstructions()`

- [ ] **Step 1: Failing tests** in `session/instructions_test.go` and the migrate/round-trip tests:
  - `TestInstructions_PersistThroughInstanceData`: set, `ToInstanceData`, `FromInstanceData`, still set; `SchemaVersion == 10`.
  - `TestMigrate_V9ToV10_LeavesInstructionsOff`.
  - `TestWriteInstructions_ModesAndName`: title `"fix/a b"` gives one segment under `instructions/`, file `0600`, dir `0700`; a config dir containing `'` errors and writes nothing; `""` errors.
  - `TestLaunchProgram_InstructionsComposeOneFile`: switch on → program holds exactly one `--append-system-prompt-file`, naming `InstructionsPromptPath`, whose bytes are `<context file bytes>\n<text>`; switch off, or on with the context file missing → bytes are `<text>`.
  - `TestLaunchProgram_WithoutInstructionsIsUnchanged`: equals `loomContextProgram`'s result, and no `instructions/` dir appears.
  - `TestLaunchProgram_MissingInstructionsFileNamesAMissingPrompt`: source removed → flag still names the prompt path and that file does not exist (a stale one is removed).
  - `TestLaunchProgram_ReattachComposesNothing` (`launching` false).
  - `TestLaunchProgram_NonClaudeIgnoresInstructions`.
  - `TestKill_RemovesInstructions` and `TestPause_KeepsInstructions`, built as the existing MCP kill tests are; `TestSweepInstructions_SparesClaimedAndLive`.
- [ ] **Step 2:** `loom job run -d "session tests" -- env CGO_ENABLED=0 go test ./session/ ./cmd/ -run 'Instructions|Migrate|MigrationInstance'` → FAIL (undefined).
- [ ] **Step 3: Implement.** `launchProgram`: when `i.HasInstructions()` and `IsClaudeProgram(env.Program)`, and `launching`, call `instructionsProgram` in place of `loomContextProgram`; on `launching` false keep the flag pointing at the prompt path without rewriting. The flag is added with `BuildLoomContextCommand(program, promptPath)`. On a read or write failure: `os.Remove` the prompt file, log `instructions.compose_failed` with title and err (path errors only), still return the flagged program. Kill and `failedStartCleanup` call `removeInstructions` beside `removeMCPConfig`. Migrate case 9 stamps 10. Correct the two "coexist" comments: the last `--append-system-prompt-file` wins.
- [ ] **Step 4:** the same job → PASS; then `loom job run -d "session+cmd full" -- env CGO_ENABLED=0 go test ./session/... ./cmd/...` → PASS.
- [ ] **Step 5:** `gofmt -l` on changed files empty; commit `feat(session): per-session instructions file composed into the launch's system prompt`.

### Task 2: The create, the failed start and the sweep (`core`)

**Files:**
- Modify: `core/requests.go` (`NewInstance.Instructions`, `createWS`, refusal), `core/completions.go` and `core/model.go` (reservation), `core/ops.go` (`killUnstarted`, the unstarted discard), `core/load.go` (sweep, orphan field), `core/README.md`
- Test: `core/instructions_test.go`
- Regenerate if it changes: `go test ./core/rpc -run TestProtocolReference -update`

**Interfaces:**
- Consumes: Task 1's functions.
- Produces: `NewInstance.Instructions string`; refusal texts `instructions: the workspace's program is not Claude`, `instructions: the file could not be written` (`errInstructionsWrite`), `instructions: another session of the workspace holds this session's name` (`errInstructionsClash`), `instructions: want at most 65536 bytes and valid text` for a text core itself rejects (over 64 KiB, invalid UTF-8, a NUL). `session.MaxInstructionsBytes = 64 << 10` and `session.ValidateInstructions(text string) error` belong in Task 1's file; add them there.

- [ ] **Step 1: Failing tests** (`NewForTest`, real constructors):
  - `TestCreate_InstructionsWriteTheFileBeforeTheRecord`: after `createWS`, file holds the text, instance `HasInstructions()`.
  - `TestCreate_InstructionsRefusals`: non-Claude program, empty config dir, latched workspace, invalid text; each refused with its text and no file written.
  - `TestCreate_WithoutInstructionsWritesNothing`.
  - `TestDeliverStart_AFailedStartRemovesInstructionsAndReservesThePath`: a same-title create during the reservation is refused with `errInstructionsClash`; after `mcpReleased` it is taken.
  - `TestLoad_SweepsUnclaimedInstructions` and that a Recoverable orphan whose file exists has the field set.
- [ ] **Step 2:** `loom job run -d "core tests" -- env CGO_ENABLED=0 go test ./core/ -run 'Instructions'` → FAIL.
- [ ] **Step 3: Implement.** Share `mcpCreateRefusal`'s workspace checks through one helper taking the path and the two errors. Reserve both paths in `mcpHeld` (rename it `filesHeld`; `mcpReleased` carries `paths []string`). Write the file before `ws.add`, set the field after `applyLaunch`. In `reconcileOrphans`, set `data.Instructions = session.HasInstructionsFile(cfgDir, title)` on the orphan's data before the instance is built. Call `session.SweepInstructions` after `SweepMCPConfigs`.
- [ ] **Step 4:** `loom job run -d "core full" -- env CGO_ENABLED=0 go test ./core/...` → PASS.
- [ ] **Step 5:** commit `feat(core): a create's instructions are written, reserved, removed and swept as its MCP config is`.

### Task 3: The route and `launch-defaults` (`internal/web`)

**Files:**
- Modify: `internal/web/api.go` (`createBody`, `createSession`, `launchDefaultsJSON`, `launchDefaults`), `internal/web/routes.go` (the two `doc` texts), `tools/webshot` canned `launch-defaults.json` if the contract tests need it
- Generated: `go generate ./internal/web`
- Test: the package's existing API test file for create and launch-defaults

- [ ] **Step 1: Failing tests:**
  - `TestAPI_CreatePassesInstructionsThrough`: body `"instructions": "never merge\n\n"` → `NewInstance.Instructions == "never merge"`.
  - `TestAPI_CreateRefusesBadInstructions`: 65537 bytes → 400 `instructions: want at most 65536 bytes`; `"a\x00b"` → 400; non-Claude workspace → 400 `instructions: the workspace's program is not Claude`; 65536 bytes → accepted.
  - `TestAPI_CreateWithWhitespaceInstructionsIsACreateWithout`.
  - `TestAPI_LaunchDefaultsSaysInstructionsForClaudeOnly`: `true` for `claude`, `false` for `aider`.
  - Assert the answer's log line and error bodies never hold the text.
- [ ] **Step 2:** `loom job run -d "web tests" -- env CGO_ENABLED=0 go test ./internal/web/ -run 'Instructions|LaunchDefaults'` → FAIL.
- [ ] **Step 3: Implement**, then `loom job run -d "web generate" -- env CGO_ENABLED=0 go generate ./internal/web`.
- [ ] **Step 4:** `loom job run -d "all tests" -- env CGO_ENABLED=0 go test -timeout 30m ./...` and `loom job run -d vet -- env CGO_ENABLED=0 go vet ./...` → PASS (golangci-lint skipped locally, as the repo's CLAUDE.md allows).
- [ ] **Step 5:** commit `feat(web): instructions on session create, and launch-defaults says it is taken`.

### Task 4: Live check and docs

- [ ] **Step 1:** With the `loom-dev` skill, in a sandbox: create a session with instructions holding a marker word through the sandbox's `POST /api/v1/sessions` (or core directly if the sandbox has no integration token), ask for the word; pause, resume, ask; `/compact`, ask. Record the three answers for the PR.
- [ ] **Step 2:** `USAGE.md`/`docs/ARCHITECTURE.md` lines for the new directory under the config dir and the create field; `docs/claude/` note that two `--append-system-prompt-file` flags do not coexist (add to `docs/claude/INDEX.md`). Commit `docs: per-session instructions`.
- [ ] **Step 3:** Whole-branch review by one fresh reviewer; fix; PR.
