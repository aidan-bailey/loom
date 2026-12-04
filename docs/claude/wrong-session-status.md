# Triaging a wrong session status

**Symptom:** a session shows "working" (Running) or "Your turn" (Ready) while Claude is plainly doing the other, in the TUI, the phone or Weaver's Agent tab.

**Cause, usually:** one of the two sources the daemon merges (hook events and the `claude agents --json` roster, newest observation wins, `session/claude_state.go`) told it something untrue, and nothing newer has said otherwise. The roster is polled every 3 s, so a wrong roster answer keeps beating a right `Stop` for as long as it stays wrong.

## 1. Which status, and which label

- `loom session list -w <workspace> --json` gives the daemon's `status` and `status_since`. A `status_since` that lines up with no turn boundary points at the roster.
- The phone and Weaver show a group, not the status (`groupOf`, `internal/web/fleet.go`): "working" is Running, Loading or Deleting, **or Ready with a `waiting` stop verdict**. Check the verdict before blaming the status.

## 2. Gather what each source said

1. **The roster now:** `CLAUDE_CONFIG_DIR=<account dir> claude agents --json` (the default account: no variable). Compare each entry's `status` with the `status` of the same session's `<config dir>/sessions/<pid>.json`. The file is richer: Claude Code 2.1.334 writes `shell` there (idle, a background shell still running) and the CLI reports it as `busy`. `QueryClaudeRosterEnv` reads that case back as idle; a new file status the CLI folds the same way would need the same treatment.
2. **The hook events:** `<repo>/.loom/hooks/<folder>/events/*.ev`, named `<unix ns>-<pid>.ev`, raw payloads. The last parent `Stop` (no `agent_id`) and its `background_tasks` say what loom heard at the turn's end; only a running `subagent` task keeps a `Stop` at Running (`runningSubagent`).
3. **The stop verdicts:** `~/.loom/attention/calls.jsonl`, keyed by the session's instance ID (find it in `serve.log`'s `web.action … session=<id>` lines). A verdict is queued only for a `Stop` that left the session Ready (`deliverHookScan`), so a `Stop` in the events folder with no verdict means a newer observation beat it, unless the classifier was off (`attentionOff`).
4. **The transcript:** `<config dir>/projects/<key>/<session id>.jsonl` and its `subagents/`; a killed session's stays until Claude's month-long cleanup. A background shell's `<task-notification>` names its `tool-use-id`; grep `subagents/*.jsonl` for it when the parent never launched it (a teammate's shell outlives the teammate's turn).
5. **The daemon:** `~/.loom/logs/serve.log` (`msg=recovery` lines mark restarts, `mod.ask*` lines the questions).

## 3. Read it

- Roster `busy`, session file `shell`, transcript idle: a background shell the roster counts as work. Fixed for `shell` in `session/claude_roster.go`; look for a new file status if it recurs.
- A `Stop` with no verdict and the status stuck: a roster answer stamped after the `Stop` won, then the roster went silent (`rosterSilent` voids only the roster's own observation, and with no opinion left nothing in the daemon moves the status).
- A wrong Prompting after an answered question: the roster had no entry for the worktree (`joinRecordedPaths`, symlinked paths).
