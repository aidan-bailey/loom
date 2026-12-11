# Listing a session's slash commands

**Date:** 2026-12-11
**Status:** Design, brainstormed with the user (Weaver ADEVT-624).
**Builds on:** [`2026-10-22-slash-commands-design.md`](2026-10-22-slash-commands-design.md),
whose rules decide what a reply may run.

## Intent

A message whose first word is `/name` runs that slash command in a loom
session (the 2026-10-22 design). Weaver's agent chat wants a `/` picker
(ADEVT-625, blocked by this), and nothing tells an API client which
commands a session has. This adds an integration route that lists them:
the session's own commands, as its Claude offers them, each marked with
whether loom runs it from a chat, so the picker never offers what `send`
would then refuse.

Acceptance (ADEVT-624):

1. The list for a session matches what typing `/` in its terminal offers.
2. A project command added in the session's worktree appears.
3. An integration token can list only for sessions it created.
4. The route is in loom's generated API reference.

## Findings this rests on

- The loom mod already asks the session's Claude for its commands:
  `$.command.list()` in its hello (`session/claudemod/mod/hooks/register.ts`,
  `commandList`). Claude returns, per command, `name`, `description` (the
  one line the typeahead shows), `source` (`builtin`, `plugin`, `user`,
  `mcp`) and `plugin` (which plugin added it, when the source is `plugin`
  and Claude knows), in the order the typeahead lists them (the mod API's
  `CommandInfo`, in the `.claude-plugin/types/claude-code/index.d.ts` Claude
  writes into each mod folder). The mod sends only `name` and `source`, and
  the model keeps only a name → built-in map (`modLink.commands`,
  `commandsOf` in `core/mod_command.go`).
- The list is taken once, at the hello. The 2026-10-22 design's Limits say
  so: a command the session gains later is refused by `send` until the mod
  says hello again (a pause and resume).
- Claude's `source` doesn't tell a project's command from the person's own:
  both are `user`. A skill is `plugin` or `user`.
- Claude watches `.claude/skills/` (the project's and `~/.claude/skills/`)
  and picks up a skill added mid-session within the session, but only a
  folder that existed when Claude started: a project `.claude/skills/`
  made mid-session is never read (found by Task 1's real-Claude run on
  Claude Code 2.1.337, whose debug log showed `project=[]`). A
  `.claude/commands/` file is not documented as watched; `/reload-skills`
  re-scans skill and command directories, and a restart does.
- In a git worktree with no `.claude/skills` (or `.claude/commands`) folder
  at its root, Claude loads the main checkout's instead (Claude Code's
  worktrees doc; skills need Claude Code 2.1.277 or later).
- The mod's inbox poll is held up to 24 s (`modserver.DefaultHold`), so the
  pump goes round at least that often while the session runs.
- `$.command.list()` carries no argument hint and no "terminal only" flag;
  a plugin's `command.describe` hook sees the hint, but only for commands
  the typeahead has listed, so neither is available on demand.

## Goals

- `GET /api/v1/sessions/{id}/commands` on the integration listener (and the
  phone's, as every flagged route is), creator-only, in the generated
  reference.
- The list is Claude's own, kept current while the session runs: a command
  Claude gains mid-session is listed, and runnable by `send`, within one
  poll round, and at the latest when the turn that added it ends.
- A command file added to the project mid-session can be brought in from a
  chat: `/reload-skills` joins the built-ins a reply may run (decided with
  the user), since Claude watches `.claude/skills/` but not
  `.claude/commands/`. Acceptance 2 then holds for a skill on its own
  when the worktree had a `.claude/skills/` folder at launch, and
  otherwise (a command file, or the first skill folder) once
  `/reload-skills` runs (from a chat or the terminal) or the session is
  paused and resumed.
- Each entry says where it comes from (built in, project, user, plugin,
  MCP) and whether loom runs it from a chat, by the very rules `send`
  applies.

## Non-goals

- A picker in loom's own phone app.
- Argument hints (Claude doesn't expose them on demand).
- Running more built-ins than `/reload-skills`, or MCP prompts, from a
  chat: the run rules stay the 2026-10-22 design's otherwise.
- A list for a session that isn't running (paused, not started): there is
  no Claude to ask, and `send` refuses those too.
- Telling a skill from a command file.

## Anti-goals

- A picker that offers a command `send` refuses, or refuses one it offers:
  the marking and the refusal must come from one function.
- Loom guessing the command set itself (a Go table of built-ins, reading
  plugin folders): it would drift from what `/` shows with each Claude
  release.
- Logic in the mod's TypeScript: it stays a carrier (`session/claudemod`'s
  rule).

## Constraints

- No mod protocol bump: the mod socket decodes leniently, so a field or an
  endpoint an older daemon doesn't know is ignored or 404, and an older mod
  simply never sends them (`session/claudemod`'s version rule).
- `internal/web`'s rules: a typed route in `Layer.routes()`, `integration:
  true`, `c.read` for a `Reply` that carries data, fixed-value strings typed
  and listed in `unions()`, JSON only ever added to, generated files
  regenerated, `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse`
  extended.
- A new `Core` request: `docs/claude/adding-a-core-method.md` (a request,
  no `rpc:` comment; `admit` and a `precondition` case; the wire
  regenerated).
- A `Job` reads no model state: the file checks run in a job on inputs
  captured on the loop.
- Fail closed: no list yet is a refusal with its reason, never an empty
  list that reads as "no commands".

## Approaches

Picked in the conversation:

1. **The mod keeps the daemon's copy current (picked).** The mod re-reads
   Claude's list on every pump round and at each turn's end, and sends it
   only when it changed; the route answers from the model's copy at once,
   and `send` judges by the same fresh list. Cost: a command Claude gains
   mid-session can take up to about 24 s to appear.
2. **Ask the mod per request.** The route asks the mod through its inbox
   and waits for its answer: exact at the moment of asking, but a new
   request/reply exchange with its own timeout, every picker open waits on
   the mod, and `send`'s list stays stale unless refreshed separately.
3. **Read the files from disk in Go.** Dropped: loom can't know a Claude
   version's built-ins, how plugins resolve or what MCP servers offer.

Source vocabulary, also picked: Claude's four, with `user` split into
`project` or `user` by finding the command's file (option B), over
reporting Claude's four as they are.

## Design

### The mod

- The hello's `commands` entries carry `description` and `plugin` beside
  `name` and `source`, from `$.command.list()`, the description cut to
  `maxCommandDescription` (300) characters.
- New mod endpoint `POST /v<n>/commands`, body `{launch, poller,
  commands}` (the same entries): 204 when recorded, 409 when another module
  instance holds the launch (as the inbox's), 404 for an unknown launch.
  An older daemon answers 404 for the route itself; the mod logs it at
  debug and goes on.
- The pump lists Claude's commands before each inbox poll and posts them
  when their JSON differs from the last list it posted, whatever that
  post's answer, so a list the daemon refuses (a body past `maxBody`) is not
  posted again until it changes. A 409 stops the pump for good, as the
  inbox's does. A failed `$.command.list()` posts nothing, so the daemon
  keeps the last good list (my call); the hello still sends `[]` for one,
  as today.
- The `turn.complete` hook does the same, without holding the turn: it
  starts the list-and-post and returns. The pump's and the hook's posts go
  one at a time (a promise chain), so an older list never lands after a
  newer one.

### The model (`core`)

- `ModCommand` gains `Description` and `Plugin`.
- `ModHost.ModCommands(launch, poller string, commands []ModCommand) error`
  (served by `internal/modserver`'s new route): `ErrModUnknownLaunch` for
  an unknown launch, `ErrModSuperseded` for a poller other than the
  recorded hello's (checked before anything changes, as `ModInbox` does);
  otherwise it records the list as the hello does. A post before any hello
  (no poller recorded yet) is recorded, as `askLink` accepts a call then
  (amended at planning: after a daemon restart the new link has no hello
  until the mod's next failed call, and a 409 there would stop the mod's
  pump for good). It changes nothing about the link's liveness.
- The link keeps, beside `commands` (the run rules' name map, unchanged in
  meaning), the listed entries in Claude's order (`listed`, bounded at
  `maxModCommands` entries) and when they were recorded (`listedAt`). The
  hello and `ModCommands` both set all three through one function.
- What the list keeps is looser than what runs: an entry is kept when its
  name is 1 to 256 bytes of valid UTF-8 with no control character (an MCP
  prompt's `server:prompt (MCP)` passes), its source is one of the four,
  its description is cut to `maxCommandDescription` and its plugin to 128
  bytes. `commandsOf` keeps its own stricter filter for running.
- One function decides, per listed name, what a chat may do with it:
  `commandRule(name string, builtin bool) (args argsRule, refusal string)`.
  `args` is `none` (`clear`, `reload-skills`), `optional` (`compact`, and
  every command not a built-in) or `required` (`model`); `refusal` is the text `send` answers
  for that name ("/<name> is a built-in loom doesn't run from a reply…").
  An entry whose name fails `commandName` is not runnable either (`send`
  takes such a text as a message): an `mcp` one says "loom doesn't run an
  MCP server's prompt from a chat", any other "loom can't send /<name>
  from a chat: its name has characters a reply can't carry" (my call). The
  rule is per name, as `send`'s is: a user skill sharing a built-in's name
  is listed twice, both entries with the built-in's refusal, because that
  is what `send` does with the name. `commandRefusal` is
  rewritten to call it, keeping every text and order it has today; its
  argument checks ("/clear takes no arguments", "/model needs a model
  name…") come from `args`.
- `reload-skills` joins `compact`, `clear` and `model` as a built-in a
  reply may run: it re-scans the skill and command folders and prints how
  many it found, opening no menu. It takes no arguments ("/reload-skills
  takes no arguments"), and like any command it runs only when the
  session's Claude lists it (an older Claude without it answers "this
  session's Claude has no /reload-skills command").
- New request `ReadCommands(id InstanceID, req ReqID)`:
  - `admit` with a new `opReadCommands` ("list the commands of"), whose
    precondition is `opSend`'s plus `send`'s own: not a workspace terminal,
    Claude the program, started, not Paused or Recoverable, not Loading.
  - The link (`linkFor`) must have a list: for a mod that predates slash
    commands `commandRefusal`'s text, for no hello yet "this session's loom
    mod has not said hello yet: try again in a moment" (`commandRefusal`'s
    says to send the command again, which a list has no command for); a
    launch with no mod at all is refused as `send` refuses it. An empty
    recorded list is refused too, "this session's Claude has not listed
    its commands yet: try again in a moment": a Claude always lists its
    built-ins, so an empty list is a failed listing, never "no commands"
    (my call). `send` keeps judging by it as today.
  - The precondition's wording for a session that isn't Claude is
    `opReadTurns`' ("the session does not run Claude").
  - It captures, on the loop, the listed entries, `listedAt`, the
    worktree's path and the main checkout's (`Instance.Path`), and spawns a
    job (`track`) that resolves the session's Claude config dir as
    `Instance.ChatDir` does (its account's dir, the default account's
    `account.MainDir` for none; amended at planning: loom keeps no record
    of the launch's own `CLAUDE_CONFIG_DIR` but tmux's, and the account
    path is the one the chats routes already trust), labels each entry and
    answers with the `Reply`'s new `Commands` field.
- The job's labels: `source` is Claude's, except that a `user` entry is
  `project` when its file is in the project and not the person's:
  - the person's: `<config dir>/skills/<name>/SKILL.md` or
    `<config dir>/commands/<path>.md`;
  - the project's: the same two under `<root>/.claude/`, where `<root>` is
    the worktree, or the main checkout for a kind (`skills`, `commands`)
    whose folder the worktree lacks at its root;
  - `<path>` is the name with each `:` as `/` (a command in a subfolder).
  The person's wins a tie, as Claude's precedence does. A failed `stat`
  other than "not found", or a config dir loom can't name, leaves the entry
  `user`: the label never claims `project` without having checked the
  person's own files (my call).
- The labelling is best-effort, and documented as such (my call). These
  fall to `user`: a skill whose frontmatter `name` differs from its folder,
  a `.claude` folder nested below the worktree's root, and a plugin's
  skill a project vendors in its own folder. Loom parses no frontmatter.
- `CommandsView` (the `Reply` field): `{Entries []CommandEntry, At
  time.Time}`, each entry `{Name, Description, Source, Plugin, Args,
  Runnable, Refusal}`, `Runnable` being `Refusal == ""`. Plain data, so
  `Core` stays value-typed.

### The route (`internal/web`)

`GET /api/v1/sessions/{id}/commands`, `integration: true`, log `commands`,
client `commands`, 200:

```json
{
  "commands": [
    {"name": "compact", "description": "Clear conversation history but keep a summary in context",
     "source": "builtin", "plugin": "", "args": "optional", "runnable": true, "refusal": ""},
    {"name": "config", "description": "Open config panel",
     "source": "builtin", "plugin": "", "args": "optional", "runnable": false,
     "refusal": "/config is a built-in loom doesn't run from a reply: it may open a menu or end the session"},
    {"name": "flow:retro", "description": "…", "source": "plugin", "plugin": "flow",
     "args": "optional", "runnable": true, "refusal": ""},
    {"name": "release", "description": "…", "source": "project", "plugin": "",
     "args": "optional", "runnable": true, "refusal": ""}
  ],
  "at": "2026-12-11T10:00:00Z"
}
```

- Entries in Claude's order; a name Claude lists twice is listed twice.
- `source` is the union `builtin | plugin | project | user | mcp`, `args`
  the union `none | optional | required`, both typed and in `unions()`.
- `at` is when the mod last reported the list (RFC 3339, UTC).
- A refusal is 409 with the model's text (paused, not Claude, no hello
  yet, an older mod); an unknown session, or one the token didn't create,
  is the integration listener's 404.
- The handler is `c.read`, beside `readDiff` in `internal/web/reads.go`.

### Docs

The `session/claudemod`, `internal/modserver`, `core` and `internal/web`
READMEs (the hello's fields, the new mod endpoint, the request, the
route); `session/claudemod/CLAUDE.md`'s description of the hello; the
2026-10-22 design's decision 1 (the fourth built-in) and its Limits entry
about a command gained after the hello (now within a poll round); the
phone reply box's placeholder and `USAGE.md`'s list of the built-ins a
reply runs, where they name them; `docs/specs/web-api.md`, `gen.ts`,
`api.fields` and `docs/specs/protocol.md` regenerated.

## Testing

- `core`, over the production path (`bootModel`, a started instance, its
  link's hello): a `ModCommands` post replaces the list and `send` then runs
  a command only it names; a superseded poller and an unknown launch change
  nothing; the list's bounds (entries, name, description, plugin);
  `ReadCommands`' refusals, each with the case it allows; for every listed
  entry, `Runnable` agrees with what `send` does with that name (with an
  argument for a `required` one, none for a `none` one); `/reload-skills`
  runs bare, is refused with an argument, and is refused when the list
  doesn't name it; the labels over a
  temp worktree, main checkout and config dir (a project command, a project
  skill, one in a subfolder, the main checkout's read-through, the person's
  winning a tie).
- `internal/modserver`: the route's 204, 409 and 404, and its body cap.
- `internal/web`: the route's shape and a refusal's 409 text, the
  integration flag test, `TestContract_GeneratedFilesAreFresh` after
  `go generate ./internal/web`.
- The opt-in real-Claude tests (`LOOM_TEST_REAL_CLAUDE=1`): the hello
  carries descriptions; a skill written into the worktree mid-session
  reaches the daemon's list within a poll round; a command file written
  mid-session reaches it after a `/reload-skills` sent through `send`; the validator's call list
  is unchanged (no new `$.` reach).

## Left to the builder

- Names: the link's fields, the job's result type, the TypeScript helpers.
- Where `commandRule` and the labelling live within `core`.
- Whether `internal/web` gives the route a webshot fixture (the phone app
  doesn't call it).
