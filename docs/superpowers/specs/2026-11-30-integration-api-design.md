---
status: approved
date: 2026-11-30
---

# Integration API: a bearer-token listener for server-to-server callers

Weaver, a self-hosted ticket tracker on the same machine, starts and drives loom sessions from work items. It
needs a server-to-server API: create a session in a named workspace with an MCP server in it, read the
session's state and turns, answer its asks, and send it text. This spec is loom's side. The HTTP contract is
section 1 of Weaver's spec (`docs/superpowers/specs/2026-11-30-loom-integration-design.md` on Weaver's
`aidanb/loom-integration` branch); this design keeps that contract exactly, and anything that would change
it goes to the Weaver session first.

## Decisions

| Topic | Decision |
|---|---|
| Transport | A second listener in `internal/web.Layer`, serving the existing `/api/v1` handlers. Not the daemon's unix socket (internal, versioned per build), not the phone listener (device cookie, Origin guard, loopback only). |
| Authentication | `Authorization: Bearer <token>` only. A device cookie on this listener is 400; a missing or unknown token is 401. |
| Bind address | Any IP literal and port, loopback or not (the Docker bridge, `172.17.0.1:7421`). The phone listener keeps `core.ValidateWebListen`'s loopback-only rule. |
| Token scope | A token reaches only the sessions it created. Every `{id}` route answers 404 for any other session, as for an unknown one. `GET /api/v1/workspaces` lists every workspace. |
| Ownership key | The token's name. Revoking a name and adding it again rotates the credential and keeps the sessions; a name revoked and never re-added leaves its sessions unreachable from the listener. |
| Routes | Only those flagged for the integration listener: the seven in the contract. Merge, diff, terminal, flow, jobs and device routes are not exposed. |
| MCP config | A 0600 file per session, passed to Claude as `--mcp-config`, never `--settings` (a program that passes `--settings` loses loom's hooks, `session/subagent_hooks.go`). |
| Storage | Settings and token hashes in `web.json`, beside the devices; the owner on the instance record in `state.json`. |
| Later | `GET /api/v1/sessions/{id}/stream` (SSE for one session). Not in this spec. |

## 1. Settings and tokens (model)

`web.json` gains an `integration` block, read and written by `core/web_store.go`:

- `listen`: the address, `""` when off.
- `rev`: bumped by every `ConfigureIntegration`; the layer rebinds when it changes.
- `tokens`: at most 16, each `{name, sha256, created, last_used}`.

`webFileVersion` stays 1 and the block is an additive field. An older build reads the file, ignores the
block and drops it on its next write (`core/web_store.go` writes only the fields it knows): after a downgrade
and back, the listener is off and the tokens are gone, so the owner re-enables and re-adds them. Bumping the
version instead would make an older build leave `web.json` alone with the phone web off, which costs more.

The model publishes the block in `WebView.Integration` (`IntegrationView{Listen, Serving, Addr, Error,
Tokens []IntegrationToken, Rev}`), with no hashes. `IntegrationToken` is `{Name, Created, LastUsed}`.

New `Core` requests, each added by `docs/claude` procedure for a `Core` method, with an `rpc.Protocol` bump:

- `ConfigureIntegration(listen string)`: validates with `core.ValidateIntegrationListen`, stores it and bumps
  `rev`. `""` turns the listener off.
- `AddIntegrationToken(name string) (token string, err error)`: 32 random bytes; the model keeps the SHA-256 of
  the raw bytes and returns their unpadded base64url once. A taken name or a 17th token is refused. Names
  follow device-name rules.
- `RevokeIntegrationToken(name string) error`: drops it; an unknown name is an error.

`core.WebHost` gains `IntegrationTokenByHash(hash [32]byte) (name string, ok bool)` and
`TouchIntegrationToken(name string)` (at most one write a minute, as `TouchDevice`), and
`IntegrationServing(addr string, err error)` for the layer's report.

`core.ValidateIntegrationListen(listen string) error` accepts an IP literal (v4 or v6, any address) and a port
from 1 to 65535, written as `net.JoinHostPort` writes them. A host name, a unix socket and a malformed port are
refused: a name could resolve to anything at bind time.

## 2. The listener (`internal/web`)

The layer applies `WebView.Integration` the way `applyWeb` applies the web settings, with its own `bind`
state, mutex and report, so the two listeners rebind independently. The integration listener runs whether
the phone web is on or off.

**Bind retry.** A bind that fails (the Docker bridge address not there yet, because the daemon started before
Docker) is retried every 30 s until it succeeds or the settings change, and each failure is reported through
`IntegrationServing` so `loom integration status` shows it. The phone listener's no-retry rule is unchanged.

**Guard.** The integration listener's guard sets the same security headers and caps the body at `maxBody`.
It checks no Host and no Origin: a browser never attaches a bearer token on its own, so neither DNS rebinding
nor a cross-site post can carry the credential.

**`integrationAuthed`.** Exactly one `Authorization` header under the `Bearer` scheme, whose token decodes to
32 bytes (`tokenHash`), looked up by hash through the host. A request with the device cookie is 400
(`an integration route takes no cookie`); no header, two headers, another scheme, a malformed token or an
unknown one is 401 (`this token is not valid`), never asked of the host when malformed. A good token is
touched and its name passed to the handler as the caller.

**Route flag.** `spec` gains `integration bool`. `mountRoutes` for the integration listener mounts only
flagged routes, each wrapped in `integrationAuthed`; the phone listener mounts every route as today, so a
flagged route is served on both, each with its own authentication. Flagged:

| Route | |
|---|---|
| `GET /api/v1/workspaces` | new |
| `POST /api/v1/sessions` | extended |
| `GET /api/v1/sessions/{id}` | new |
| `GET /api/v1/sessions/{id}/turns` | existing |
| `POST /api/v1/sessions/{id}/send` | existing |
| `POST /api/v1/sessions/{id}/asks/{ask}/answer` | existing |
| `POST /api/v1/sessions/{id}/pause`, `/resume`, `/kill` | existing |

**Caller.** `call` carries who is calling: a device (phone listener) or an integration token's name. The
request-reply machinery (`reqs.wait`, `settle`, late notices) keys on a string; an integration caller uses a
key no device name can take, so a late notice for it reaches no phone's stream and is dropped.

## 3. Ownership

`session.Instance` gains `CreatedBy string`, the integration token's name, saved in its `state.json` record
and carried in `InstanceView`. `core.NewInstance` gains `CreatedBy`; a create that arrives through
`integrationAuthed` sets it to the caller, and every other create leaves it empty.

On the integration listener, a route with `{id}` checks the session's `CreatedBy` against the caller before
the handler runs; a session that is unknown or not the caller's is 404 `no such session`. The phone listener
does no such check.

A downgrade to a build without the field, and back, can drop `CreatedBy` from a record that build rewrote.
That fails closed: the session becomes unreachable from the listener.

## 4. Routes

**`GET /api/v1/workspaces`** answers `[{name, label}]`: the registered workspaces the daemon serves (it serves
every registered one, `Model.Loaded`), in registry order, after a registry reload, as `resolveWorkspace` does
in `internal/cli/workspace.go`. The unnamed global workspace is left out, since a caller cannot name it.

**`POST /api/v1/sessions`.** `workspace` is tried as a workspace ID first, then as a registered name (reload,
then the served view for that name or for that entry's config dir, as `client.served` resolves it). Neither is
400 `workspace: no such workspace`, as today. New optional `mcp_servers` (section 5). The answer stays 201
`{id, notices}`.

**`GET /api/v1/sessions/{id}`** answers the `Session` object the stream carries for that session, built by
the same encoder. An unknown session is 404.

`internal/web/api.fields`, the generated route docs (`docs/specs/web-api.md`) and the generated app client
(`internal/web/ui/src/api/gen.ts`) are updated through their generators.

## 5. `mcp_servers`

Shape: `{<name>: {command, args?, env?}}`.

**Validation (400).** At most 8 servers; each name matches `[A-Za-z0-9_-]{1,64}`; `command` is non-empty and
at most 4 KiB; at most 64 args and 64 env entries; env keys match `[A-Za-z_][A-Za-z0-9_]*`. A workspace whose
program is not Claude (`session.IsClaudeProgram`) is 400 `mcp_servers: the workspace's program is not
Claude`. The error text names the field and never echoes a value.

**Carriage.** `core.NewInstance.MCPServers` carries the map over the daemon's socket. Nothing logs it: no
log line, notice or error includes a value from it.

**The file.** At create, before the start, the model writes
`<configDir>/mcp/<hooksFolderName(title)>.json` (dir 0700, file 0600, written to a temp file and renamed) as
Claude's MCP config:

```json
{"mcpServers": {"<name>": {"type": "stdio", "command": "...", "args": ["..."], "env": {"K": "V"}}}}
```

It adds `--mcp-config '<path>'` to the instance's `Program` through a new adapter method,
`ApplyMCPConfigFlag`, which inserts it after the program name as `ApplySettingsFlag` inserts `--settings`,
quoted the same way; a path that is not safe to quote (`hooks.SafePath`) refuses the create. `--mcp-config`
takes several values, so the flag must be followed by another flag or nothing, never a positional argument;
the insert position guarantees that. `Program` is saved, so resume and crash restarts launch with the flag,
and `launch.Parse` and the restart path keep it (tested).

**Lifetime.** Pause keeps the file. Kill, discard of a recoverable row, and workspace reset delete it. On load,
a file no instance of the workspace claims is swept, as `SweepSubagentHooks` sweeps hooks folders. A failed
write fails the create with a fixed message, and the map is not retried.

## 6. CLI (`internal/cli`)

- `loom integration enable --listen <addr>`: `ConfigureIntegration`, then waits for the listener to serve or
  report, as `loom web enable` waits. It warns when the address is not loopback, and warns more strongly for
  `0.0.0.0` or `::` (every interface, the LAN included).
- `loom integration disable`, `loom integration status` (listen, serving address or error, token names with
  created and last used).
- `loom integration token add <name>`: prints the token once, with a line saying it is not shown again.
- `loom integration token list [--json]`, `loom integration token revoke <name>`.

`USAGE.md` documents them.

## 7. Error handling

Fail closed throughout: a listener that cannot bind serves nothing and says why; a token the host cannot
find is 401; a session whose owner is unknown is 404; an MCP file that cannot be written fails the create
before the session starts. The integration listener's failure never touches the phone listener, and the
reverse.

## 8. Tests

- `integrationAuthed`: a good token names its caller; no header, two headers, another scheme, a malformed
  token and an unknown or revoked one are 401 (the malformed ones without asking the host); a device cookie
  is 400.
- `ValidateIntegrationListen` accepts `172.17.0.1:7421`, `127.0.0.1:7421` and `[::1]:7421`, and refuses a host
  name and a bad port; `ValidateWebListen` still refuses `172.17.0.1:7421`.
- The integration listener serves the flagged routes and 404s an unflagged one (`/merge`, `/terminal`); the
  phone listener still refuses a bearer on a browser route.
- Ownership: a session another token created, and one created from the phone, are 404 on every `{id}` route;
  the creator's token reaches it; revoke and re-add under the same name reaches it again.
- `GET /api/v1/workspaces` (global left out) and `GET /api/v1/sessions/{id}` (the stream's object; unknown 404).
- Create by workspace name and by ID; an unknown one is 400.
- `mcp_servers`: the file's mode, dir mode and content; the flag in `Program`, kept by `launch.Parse`, resume
  and restart; the file kept on pause and deleted on kill, discard and reset; an unclaimed file swept; a
  non-Claude workspace and each validation limit 400; no value from the map in the log.
- Bind retry: a failing bind is reported and retried, and serves once the address can be bound.
- The model: token add, list, revoke, the 16-token cap, hashes never in the view, `web.json` round trip.

## 9. Settled for the plan

Decisions a run would otherwise stop to ask about:

- **Token names** follow the device-name rules under their own wording: trimmed, 1 to 32 characters, valid
  UTF-8, no control character (`core.ValidateIntegrationTokenName`; errors start `token name:`).
- **Token errors** are sentinels: `core.ErrIntegrationTokenExists` (a taken name),
  `core.ErrTooManyIntegrationTokens` (a 17th), `core.ErrNoIntegrationToken` (revoke of an unknown name). Over
  the wire they arrive as text, and the CLI prints them as they come.
- **The caller key.** `call.device` holds `"\x00integration:" + name` for an integration caller. A device
  name can hold no control character, so no device can share that key. `callerToken(device)` recovers the
  name.
- **`CreatedBy` is a schema change.** `session.InstanceData.CreatedBy` (`created_by`, omitted when empty) bumps
  `CurrentSchemaVersion` from 8 to 9 with a no-op step in `session/storage_migrate.go:Migrate`, and updates the
  `workspace migrate` mirror and its fixture (`cmd/workspace_migrate_shape_test.go`).
- **Where `mcp_servers` is checked.** `session.ValidateMCPServers` holds the limits. The web layer calls it
  before the create (400), and the model's `createWS` calls it again and refuses the create (a backstop for a
  client that skipped the check; the web answers 409 for a model refusal, as for every create refusal).
- **Where the file is written.** `createWS`, on the loop, writes the file through `config.AtomicWriteFile`
  (perm 0600; the `mcp/` dir made 0700) before `ws.add`, and adds the flag to the composed `Program` after
  `applyLaunch`. A failed write refuses the create with `mcp_servers: the config file could not be written`.
  The file is small, and web.json is written on the loop the same way.
- **Deletion.** `Instance.Kill` deletes the file beside `removeSubagentHooks`, under the same rule: not while
  a session started elsewhere holds the name. A discarded recoverable row and a reset workspace leave theirs
  to the sweep, which runs at load in `core/load.go` beside `SweepSubagentHooks` and follows its rule: a file
  no record's title claims and whose tmux session is not running is removed, and nothing is removed when tmux
  cannot be asked. Files are removed with `os.Remove`, never `os.RemoveAll`.
- **The flag's adapter.** `agent.Adapter` gains `ApplyMCPConfigFlag(program, path string) string`. Claude's
  inserts `--mcp-config '<path>'` after `claude`, as its `ApplySettingsFlag` inserts `--settings`, and is
  idempotent. Every other adapter (aider, gemini, the default) returns the program unchanged.
- **`GET /api/v1/sessions/{id}`** answers what the stream's snapshot carries for that session: `sessionOf`
  with its jobs (`projection.withJobs`).
- **The integration listener's errors** are `an integration route takes no cookie` (400),
  `this token is not valid` (401) and `no such session` (404).
- **Protocol.** The three new `Core` methods bump `rpc.Protocol`. The fields added to `NewInstance`,
  `InstanceView` and `WebView` are optional on the wire.

## 10. Docs

`internal/web/CLAUDE.md` gains the integration listener's rules (bearer only through `integrationAuthed`;
only flagged routes; ownership checked before an `{id}` route runs), each with its enforcing test.
`docs/ARCHITECTURE.md` notes the second listener and the `mcp/` folder.

## Answers

- settle:1 (settle): Settle the skeleton after its question round. The questions files, one a story: - Story 1: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S1.md - Story 2: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S2.md - Story 3: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S3.md - Story 4: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S4.md - Story 5: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S5.md - Story 6: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S6.md The skeleton review, its findings numbered: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/findings/skeleton.md Report a SETTLED: or CLOSE: line for each of K1, K2, K3, K4, K5, K6, K7, K8. A SPLIT: line names every split the skeleton now holds, including one you made in an earlier round of this question. -- owner: K1: refuse in createWS, before the write, a create whose tmux name another record of the workspace already holds (keep the spec's path and title-based sweep). K7: retype createBody.Workspace to json.RawMessage taking a number or a string, with the one reviewed hand deletion of that api.fields line. Make a note of it: record in the spec (a Notes/Follow-ups entry) that this departs from internal/web/CLAUDE.md's "never retype" rule, why, and that the generated type becomes unknown. K8: answer an integration caller 503 with a fixed message instead of 202 {pending}, accepting the orphan for now. Make a note of it: record in the spec as a follow-up that a token-scoped GET /api/v1/sessions is to be raised with the Weaver session.
- settle:2 (settle): Settle the skeleton after its question round. The questions files, one a story: - Story 1: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S1.md - Story 2: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S2.md - Story 3: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S3.md - Story 4: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S4.md - Story 5: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S5.md - Story 6: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/questions/S6.md The skeleton review, its findings numbered: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/findings/skeleton.md Report a SETTLED: or CLOSE: line for each of K1, K2, K3, K4, K5, K6, K7, K8. A SPLIT: line names every split the skeleton now holds, including one you made in an earlier round of this question. -- manager: Notes and follow-ups from settling the skeleton (owner's decisions). (1) `createWS` refuses, before writing the MCP file, a create with `mcp_servers` whose tmux name another record of the workspace already holds, with `mcp_servers: another session of the workspace holds this session's name`; the file path and the title-based sweep stay as section 5 has them, and a create whose start fails removes its file in that failure's cleanup. (2) `createBody.Workspace` is retyped to `json.RawMessage`, taking a JSON number or a string, with one reviewed hand deletion of the `CreateBody.workspace?: number` line from `internal/web/api.fields`; this departs from `internal/web/CLAUDE.md`'s "never retype" rule because one field must take a workspace ID or a name while the installed app's numeric create keeps working, and the generated type becomes `unknown`. (3) An integration caller is answered 503 `the request did not finish in time` instead of 202 `{pending}`, since it has no stream for the outcome to follow on; the request is not cancelled, so a create that finishes later leaves a session its token owns and cannot find by ID, which is accepted for now. Follow-up: raise a token-scoped `GET /api/v1/sessions` with the Weaver session. (4) The integration bind retry runs as a timer in the layer's drain, `ConfigureIntegration` clears the layer's report on every `Rev` bump, the integration listener has its own serve so neither listener's failure stops the other, and `GET /api/v1/workspaces` answers a new type `workspaceEntryJSON`.
- entry:4:1 (plan-check, Story 4): The drafter of Story 4 reports entry lines that cannot hold: - Story 4 **Files**: add `internal/web/reqs.go`. The contract's "a late notice reaches no phone" needs a `callerToken` guard in `reqs.toHub`, because `hub.sendTo` keeps every notice for the phones' snapshots (task 4.2). - Story 4 **Files**: add `docs/claude/web-layer.md` as a fallback. `internal/web/CLAUDE.md` is at 19,875 of 20,000 bytes, so if the rule edits don't fit, supporting sentences move there (task 4.6). Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: Story 4 drops an integration caller's late notice in `reqs.toHub` (`internal/web/reqs.go`) through a `callerToken` guard, because `hub.sendTo` keeps every notice among the recent ones each phone's snapshot carries, so the caller key alone would not keep it from a phone; and where the integration listener's rules do not fit `internal/web/CLAUDE.md`'s 20,000-byte budget (19,875 used), their supporting sentences go to `docs/claude/web-layer.md`, never by raising the budget.
- entry:5:1 (plan-check, Story 5): The drafter of Story 5 reports entry lines that cannot hold: - Story 5 **Files**: also `internal/web/routes_test.go`: the exact-routes list (`TestRoutes_TheTableHoldsExactlyTheRoutesOfTheAPI`) and the read-route rows need the two new routes, or those tests fail. - Story 5 **Files**: `internal/web/api.fields` takes one hand deletion (`CreateBody.workspace?: number`), the settled retype exception, before `go generate`. - Story 5 **Files**: the contract's `[]workspaceEntryJSON` response can't be used as written. `TestRoutes_TypesAreNamed` refuses an unnamed response type, so I added `type workspaceListJSON []workspaceEntryJSON`; the wire is still an array. Story 6's docs are unaffected. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: `GET /api/v1/workspaces` answers the named type `workspaceListJSON` (`type workspaceListJSON []workspaceEntryJSON`) rather than an unnamed `[]workspaceEntryJSON`, because `TestRoutes_TypesAreNamed` in `internal/web/routes_test.go` refuses an unnamed route type; the wire is unchanged, a bare JSON array of `{name, label}`, so Weaver's contract holds.
- entry:6:1 (plan-check, Story 6): The drafter of Story 6 reports entry lines that cannot hold: - Interfaces: it says Story 6 uses `ValidateIntegrationListen`, but the CLI leaves validation to the model (the package rule for `loom web`). Only a test calls it, to compare the refusal text. - Files: `internal/cli/CLAUDE.md` has 34 bytes of its 20,000 budget left. Task 6.4 gives five exact edits that bring it to 19,998 bytes with the new rule, and the 2-byte margin means the developer must re-check with `go run ./tools/claudemd -v`. The edits also trim an unrelated rule's prose. - Files: Task 6.3 also edits `job_shim_test.go`, for `TestRootCmd_HasLoomIntegration`, which `Find`s the new command on `rootCmd`. Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed. -- manager: Story 6's `loom integration` commands do no validation of their own: they send the request and print the model's refusal, as `loom web` does, and `ValidateIntegrationListen` is called only by a CLI test comparing the refusal text; `main.go`'s registration is pinned by `TestRootCmd_HasLoomIntegration` in the root `job_shim_test.go`; and the `loom integration` rule goes into `internal/cli/CLAUDE.md` within its 20,000-byte budget (19,966 used), where shortening another rule's prose is allowed only if its instruction, reason and Enforced line stay, with supporting sentences moving to `docs/claude/web-layer.md` if it does not fit, never by raising the budget.
- spec:1:1:1 (design-finding, Story 1): The plan review of Story 1 found code that follows the spec or the entry, and the spec or entry is what is wrong (plan line 70, draft line 0): the contract's `IntegrationServing(addr string, err error)` has no revision, so a report the layer made for `Rev` N that the loop runs after a `ConfigureIntegration` bumped to N+1 (the drain's 30 s retry racing a second `enable`) lands after plan:64's clear, and Story 6's `integrationSettled` reports the old attempt's error for the new one; fix by passing the `Rev` the layer bound for (`IntegrationServing(rev, addr, err)`) and having the model drop a report whose rev is not `integration.rev`, pinned by a model test that reports for rev−1 after a bump and expects no change. Settle it as a design question: decide what the code must do, and write the decision where the story's drafter reads it (the names contract or the entry); its fixer is given your answer. -- manager: `WebHost.IntegrationServing` takes the revision the layer bound for, `IntegrationServing(rev uint64, addr string, err error)`, not section 1's two-argument form: a report queued for `Rev` N (the 30 s bind retry) can run on the loop after a `ConfigureIntegration` bumped to N+1 and its clear, so `loom integration enable` would print the old attempt's error for the new one; the model drops any report whose `rev` is not its current `Rev` (no field changed, nothing published), the layer passes the `Rev` it last applied on every report including its stop's, and a model test reporting for `Rev`−1 after a bump pins it.
- spec:5:1:1 (design-finding, Story 5): The plan review of Story 5 found code that follows the spec or the entry, and the spec or entry is what is wrong (plan line 923, draft line 76): the spec (§4) tries `workspace` as an ID first, and the plan applies that to decimal strings too, so a registered name made of digits (`"3"`, `"03"`, `"2026"`, all allowed since `WorkspaceRegistry.Add` checks only uniqueness) resolves to the workspace with that ID instead of the named one, landing an integration create (with its MCP secrets) in another repository; take a JSON number as an ID only and a JSON string as a name only, or refuse a string that matches both a name and a different workspace's ID, and add a test with a workspace named after another's ID Settle it as a design question: decide what the code must do, and write the decision where the story's drafter reads it (the names contract or the entry); its fixer is given your answer. -- manager: `POST /api/v1/sessions` resolves `workspace` by its JSON type, not section 4's "ID first, then name" applied to one value: a JSON number is a served workspace ID only and a JSON string is a registered name only, never read as an ID even when all digits, because `WorkspaceRegistry.Add` allows a name such as `"3"` and an ID-first reading of a string would land an integration create, with its MCP config, in the workspace that has that ID instead of the named one. Weaver's contract sends `workspace` as a name, so it holds, and the app's numeric create keeps working. A decimal string that names no workspace is 400 `workspace: no such workspace`, and a test with a workspace named after another's ID pins both directions.
- triage:1 (triage): Triage the findings of the draft before its fixers start: /tb/Source/Personal/loom/.loom/worktrees/aidanb/integration-api_18ecc764f6dfc073/.flow/drafts/2026-11-30-integration-api/findings/index.md lists them, numbered, each with its source, the stories it names and where it is (F1, F2, F3, F4, R1.1, R1.2, R3.1, R3.2, R3.3, R3.4, R3.5, R3.6, R4.1, R4.2, R4.3, R4.4, R4.5, R5.1, R5.2). Write each cross-story decision into the names contract. Name there each text a later story quotes from an earlier one (its "current" block): every fixer leaves a named text unchanged, so fixers working at once can't break a later story's quote. A finding that names a story's entry (marked entry) is yours: amend the entry. Report `CLOSE: <finding id>: <why it is wrong>` for each finding that is wrong; a finding of a draft you leave open goes to that story's fixer, and a draft an amendment of yours makes wrong needs a `FIX: <story id>: <what changed for it>` line. -- manager: Triage of the draft's findings (all upheld, none closed). (1) The MCP file's removal is fail closed and never deletes another create's file: a failed start removes its file unless its agent may still be running or tmux cannot answer (then the load's sweep takes it), the removal after `Kill` is skipped for an instance that was started, deleting a never-started instance removes its file, and a same-name create in the gap before a removal job reports keeps its file (the path stays reserved, or only the file this instance wrote is removed). (2) `ValidateMCPServers` checks names in sorted order, so its refusal text does not depend on map order. (3) The integration bind retries only a failed `net.Listen` or a listener that stopped by itself; an address `ValidateIntegrationListen` refuses is reported once and not retried until a new `Rev`. (4) The phone listener's own stop is reported through the drain or under `bindMu`, so it never lands after a later bind's `WebServing`. (5) A workspace name resolves to the served view whose canonical `ConfigDir` is the registry entry's, never to a view that merely carries the name, and `GET /api/v1/workspaces` lists by the same rule.
- open:R3.7 (open-finding, Story 3): This finding is still open after the fix round and the wave: R3.7 [review, Minor] Story 3 (draft line 129): `TestRemoveUnstartedMCPConfig`'s "unanswered" case has `probe` return an error other than "can't find session" and expects the file kept, but at REV `SessionLiveness` reads any plain error as `LivenessDead` (only a timed-out probe, an `exec.Error`/`PathError` or exit code -1 read Unknown: `session/tmux/session.go:650-657`), so the case removes the file under a correct implementation and invites loosening the liveness check; build the unanswered case as `TestStart_UnconfirmedDeathKeepsTheWorktree` does (`tmux.SetLivenessProbeTimeoutForTest(20ms)` and a probe that sleeps past it) `accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again. -- owner: Accept
- open:R3.8 (open-finding, Story 3): This finding is still open after the fix round and the wave: R3.8 [review, Minor] Story 3 (draft line 120): a failed start refused with `tmux.ErrSessionExists` because another workspace's session holds the name (config dirs are per workspace, tmux names are not) launched nothing, yet `RemoveUnstartedMCPConfig` reads that session as Alive and keeps the file, and the load's sweep also spares a file whose tmux name is alive, so the secret file stays on disk as long as the other session runs; remove the file in the failed-start path when the start error is `ErrSessionExists` (e.g. from `failedStartCleanup`, or by passing the start error to the removal) `accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again. -- owner: R3.8: fix it. In Story 3's failed-start path, delete the session's MCP config file when the start error is tmux.ErrSessionExists (another workspace's session holds the tmux name, so nothing launched and the file is ours to remove) — e.g. from failedStartCleanup, or by passing the start error to RemoveUnstartedMCPConfig. Add a test for that case.
- open:R4.6 (open-finding, Story 4): This finding is still open after the fix round and the wave: R4.6 [review, Important] Story 4 (draft line 124): `TestServe_ThePhonesOwnStopCannotOverwriteALaterBind` relies on a ConfigureWeb arriving over RPC, binding and reporting inside the nanosecond gap between the old `serve`'s `bindMu` release and its `l.report`, so it passes against the goroutine-report defect it names; make it deterministic: on a bare layer with the test acting as the drain, bind A, close A's `net.Listener`, receive the `phoneDown` from `l.phoneDown` and assert `scriptedHost` recorded no `WebServing` yet (the serve reported nothing itself), then bind B and run the drain's phoneDown case with the received value, asserting no report and `l.srv` still B's server. `accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again. -- owner: sounds good
- plan:1 (unresolved-findings, Story 1): Reviews of Story 1 found problems in the plan's own code: - The file structure gives no story core/README.md, which describes every web request and WebHost method in detail, so the integration requests and host methods are left out of it They also kept 1 Minor finding, which the final round fixes; their reports have the FINDING lines. -- manager: plan:1 (Story 1's review): accepted; no story's Files line names `core/README.md`, so the final round fixes it as Story 1's Minor finding: a paragraph on `ConfigureIntegration`, `AddIntegrationToken` and `RevokeIntegrationToken`, the integration block in `web.json`, and `IntegrationTokenByHash`, `TouchIntegrationToken` and `IntegrationServing` (which drops a report for a stale `Rev`) added to its `WebHost` list. It is a gap in the package's facts doc, not in the code, so it does not stop the run.
- plan:4 (unresolved-findings, Story 4): Reviews of Story 4 found problems in the plan's own code: - an integration caller's notices that settle sends to the stream (raised before a pending/503 request, beside a Reply error, or arriving later) are dropped in reqs.toHub with no log; a Kill/Resume stash SHA among them is lost silently, contrary to "Nothing silently lost"; at least log the dropped notice under subsystem=web They also kept 2 Minor findings, which the final round fixes; their reports have the FINDING lines. -- manager: plan:4 (Story 4's review): accepted. `reqs.toHub` still drops an integration caller's notices, both the late ones and those that `settle` sends to the stream before a 503 or beside a Reply error, so they reach no phone's stream or snapshot. It now also logs each dropped notice under `subsystem=web` with the token name and the notice's text. The reason is that a Kill's or Resume's notice can name a stash SHA that is the only record of the work, and the root rule "Nothing silently lost" and `internal/web/CLAUDE.md`'s stash-notice rule forbid losing it silently. A notice never holds a token or an `mcp_servers` value, so logging it is safe. The plan's names contract and Story 4's `toHub` task now say this, and the final round adds the log line to `internal/web/reqs.go` with Story 4's Minor findings. It does not stop the run.
- plan:6 (unresolved-findings, Story 6): Reviews of Story 6 found problems in the plan's own code: - Task 6.1's TestIntegrationEnable_PassesTheModelsRefusalOn uses localhost:7421, which warnExposure ignores because it doesn't parse, so the test's promised "fails without: a warning printed before the request is accepted" can't hold; it needs a refused address that parses, such as 0.0.0.0:0 -- manager: plan:6 (Story 6's review): accepted. `TestIntegrationEnable_PassesTheModelsRefusalOn` only tried `localhost:7421`, and `warnExposure` never warns for it because `netip.ParseAddrPort` can't parse it, so the test could not catch a warning printed before the model accepts the address. Task 6.1 now adds a second case, `0.0.0.0:0`. That address parses and is not loopback, so `warnExposure` would warn if called, but the model refuses it for its port. The case requires empty stderr and `Integration.Listen` still `""`. The final round adds this case to `internal/cli/integration_test.go` with Story 6's other findings. It is a gap in a test, not in the code, so it does not stop the run.
