# Per-session instructions (ADEVT-1553)

## Intent

Weaver gives a session agent its rules ("never merge yourself") in the first
prompt. A long session compacts and the rule survives only as a summary. Loom
must hold a text for one session's whole life, in its system prompt, on every
launch. This is loom's half of item 6 of the loom agents groundwork
(ADEVT-950, ADEVT-951); Weaver's half is ADEVT-1554 and waits on the
`launch-defaults` field named here.

## Goals

- `POST /api/v1/sessions` takes an optional `instructions` (text).
- The text is in the session's system prompt on every launch: the start, a
  resume after a pause, a restart and a crash recovery.
- It applies whether the workspace's loom-context switch is on or off.
- It is removed with the session.
- `GET /api/v1/launch-defaults` answers `instructions: true` when a create
  in that workspace would take the field.

## Non-goals

- The instructions do not reach subagents (`subagentBrief` is unchanged), as
  the Weaver spec assumes.
- No way to read or change a session's instructions after the create.
- No `--instructions` on `loom session new` and nothing in the TUI or the
  PWA. `core.NewInstance` carries the field, so either can be added later.
- A user's own `--append-system-prompt-file` in a workspace's program still
  displaces loom's context, as it does today (see Finding). Only the comment
  that says otherwise is corrected.

## Anti-goal

A session that runs without its instructions and says nothing. Every failure
to supply them stops the launch.

## Finding: two prompt files do not coexist

Claude Code 2.1.345, `claude -p` with two `--append-system-prompt-file`
flags: the last one wins and the first is dropped without a word. (A file and
an inline `--append-system-prompt` did coexist, but a 64 KiB inline argument
through tmux's shell is not something to build on.) A missing file stops
Claude at once: `Error: Append system prompt file not found: <path>`.

So a session with instructions gets one composed file, and loom's own context
flag is left off that launch.

## Approaches

Where the claim "this session has instructions" lives:

1. **Stored program**, as the MCP config: the flag for the session's file
   sits in the stored program string. No schema bump, and a downgraded loom
   still launches with the flag. The claim is a flag in a string, and
   anything that rebuilds the program must re-add it.
2. **A new stored field** (chosen by the owner): schema 10, an explicit
   field on the record, the text in a file. Survives any rewrite of the
   program and reads plainly. Costs the migration, the `workspace migrate`
   mirror and its fixture. A downgraded loom cannot decode the record, so it
   keeps it untouched and shows the session nowhere until the newer loom
   returns: it never launches it without its instructions.
3. **The text in `state.json`**: no side file, but up to 64 KiB per session
   rewritten on every save.

## Design

### The create (`internal/web`)

- `createBody` gains `Instructions string` (`json:"instructions,omitempty"`).
  Trailing whitespace is trimmed, as the prompt's is; empty after the trim is
  a create without instructions.
- 400 for: over `maxPromptBytes` (64 KiB, the same constant) as
  `instructions: want at most N bytes`; invalid UTF-8 or a NUL byte; a
  workspace whose program is not Claude, as
  `instructions: the workspace's program is not Claude`.
- The text is never logged and never put in a notice or an error.
- `launchDefaultsJSON` gains `Instructions bool` (`json:"instructions"`):
  true exactly when the workspace's program is Claude. An older loom omits
  it, which Weaver reads as false.
- Regenerate `gen.ts`, `docs/specs/web-api.md` and `api.fields`
  (`go generate ./internal/web`), and the route's `doc` text.

### The model (`core`)

- `NewInstance` gains `Instructions string`. `createWS`, for a non-empty one:
  - refuses as it refuses MCP servers (`mcpCreateRefusal`'s checks, shared):
    not Claude, no config dir, a latched or write-refusing workspace, or a
    title whose files another record or a failed start's unfinished removal
    holds. Texts are fixed and start `instructions:`;
  - writes the instructions file before `ws.add`, so no save records the
    field without its file; a failed write refuses the create;
  - sets the instance's field.
- A failed start removes the files as it removes the MCP config
  (`RemoveUnstartedMCPConfig`'s rule and the `mcpHeld` reservation, extended
  to the instructions path).
- The load's sweep (`core/load.go`) removes instruction files no record of
  the workspace claims and whose tmux session is not running, as
  `SweepMCPConfigs` does; preserved and undecodable records keep theirs
  (`claimTitles`).

### The record and the files (`session`)

- `InstanceData` gains `Instructions bool` (`json:"instructions,omitempty"`),
  schema 10. The 9→10 step sets nothing: false is right for every existing
  record. Carried by `Snapshot` and `FromInstanceData`, with a round-trip
  test, and mirrored in `cmd/workspace_migrate.go` and its fixture.
- Files, under `<configDir>/instructions/`, mode 0600 in a 0700 directory,
  written atomically, named as the MCP config is (`hooksFolderName(title)`):
  - `<name>.md`: the text as the create gave it. The source of truth,
    written once.
  - `<name>.prompt.md`: what Claude is pointed at. Derived, rewritten at
    every launch.
- A new file `session/instructions.go` holds the paths, the write, the
  compose, the removal and the sweep, shaped as `session/mcp_config.go`.
- An orphan recovered from disk (`InstanceDataFromOrphan`) sets the field
  when its `<name>.md` exists, so a recovered session keeps its rules.

### The launch (`session`, `Instance.launchProgram`)

For an instance whose field is set and whose program is Claude, in place of
`loomContextProgram`:

1. Read `<name>.md`.
2. Compose `<name>.prompt.md`: loom's context file for this session
   (`loomContextPath`, when the switch is on and the file exists), a blank
   line, then the instructions, unwrapped. With the switch off it is the
   instructions alone.
3. Give the program one `--append-system-prompt-file '<name>.prompt.md'`
   through the adapter, and not loom's own context flag.

Composing at launch means a loom upgrade's new context prose, or a change of
the switch, reaches the session at its next launch, as it does for every
other session.

Fail closed: when the read or the write fails, the launch still names
`<name>.prompt.md` after removing it, so Claude refuses to start with its
"file not found" error and the start, resume or restart fails as any launch
whose agent exits does; loom logs the cause (the path, never the text).
`launchProgram` keeps its signature. A program that is no longer Claude (a
changed workspace program) launches without instructions, as it launches
without loom's context; the create refused that case, so only a later edit
of the program reaches it.

Every launch goes through `launchCommand` (the start, `Start(false)`'s
reattach, the relaunch in `session/instance.go`, the restart in
`session/subagent_hooks.go`), so the four launches the item names are one
change. A reattach (`launching` false) runs no program and composes nothing.

### The kill

`Kill` removes both files last, where it removes the MCP config and under the
same condition (nothing failed, and no session started elsewhere holds the
name). A pause keeps them.

### Comments corrected

`session/agent/claude.go` and `session/agent/adapter.go` say a user's
`--append-system-prompt-file` and loom's "coexist". They do not; the comments
say what happens.

## Testing

- `internal/web`: the create passes the text through; the three 400s; a
  create without the field builds the same `NewInstance` as before;
  `launch-defaults` true for Claude and false otherwise; the contract tests.
- `core`: the refusals; the file exists before the record is saved; a failed
  start and the sweep remove it; the sweep spares a claimed one.
- `session`: schema round trip and the migrate case; compose with the switch
  on and off; the launch program carries exactly one prompt-file flag, the
  composed one, on a first start, a resume and a restart; an instance without
  the field launches exactly as today (both sides of the guard); a missing
  source file leaves the flag naming a missing file; kill removes both files
  and pause keeps them.
- Live, through the `loom-dev` sandbox: create a session with instructions
  holding a marker word, ask for it, pause and resume, ask again, `/compact`,
  ask again.

## Left to the builder

- Function names and how much of `mcp_config.go`'s sweep and reservation is
  shared rather than repeated.
- Whether the web layer or core validates UTF-8 and NUL (the web layer must
  answer the 400; core must not trust it).
