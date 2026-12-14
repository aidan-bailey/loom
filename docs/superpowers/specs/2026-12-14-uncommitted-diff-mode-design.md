# An uncommitted-only mode for a session's diff (ADEVT-1162)

## Why

ADEVT-1146 has sessions push every commit, and Weaver shows a branch's committed diff from its mirror. The Agents workspace's Changes view (ADEVT-685, reworked by ADEVT-1169) then needs only what the agent has not committed yet. `GET /api/v1/sessions/{id}/diff` answers the worktree against the session's base commit, committed and uncommitted together.

## Goals, non-goals, anti-goals

- **Goals.** A mode of `GET …/diff` that diffs the worktree, untracked files included, against the session branch's head, still answering `head`. Without the mode, the route answers as today.
- **Non-goals.** The TUI's diff pane and the cached diff stats, which keep diffing against the base. A separate route.
- **Anti-goals.** An older loom answering the full diff where Weaver asked for the uncommitted part, with nothing in the answer to say so. Changes shown on a commit other than the `head` reported.

## Approaches

- **A query parameter on the route, carried into `ReadDiff` (picked).** One code path from route to git; the item asks for a mode of this route.
- A separate route (`…/diff/uncommitted`): a second entry in the table and the generated client for the same answer.
- A new `Core` method: an older daemon would answer `unsupported`, but the only caller is the daemon's own web layer, always the same build, so it buys nothing over a parameter.

Approved by the owner on 2026-12-14.

## Design

- **The query.** `against`: `base` (the default when absent or empty) or `head`; any other value is 400. A typed string (`diffAgainst`) listed in `unions()`.
- **Head mode.** `ReviewPatch` reads the branch tip first, as today, then diffs the worktree against that exact SHA, not `HEAD`, so a commit made between the reads shows in the patch on top of the reported head, never hidden by a newer one. The diff runs through `prepareProbe` on the private index, so untracked files show as added. Head mode needs no base commit.
- **The answer.** `{base, head, against, files}`. `base` keeps its meaning, the session's base commit, in both modes. `against` says what the files were diffed against (`base` or `head`); an older loom's answer has no such field, which tells Weaver it got the full diff (an older loom ignores the unknown parameter).
- **The limits.** The same `SplitPatch`: 1 MiB of lines, 5,000 lines a file, 2,000 bytes a line, and the `omitted` mark.
- **The wire.** `ReadDiff(id, against, req)` gains an optional parameter, a `git.DiffAgainst`. `core/rpc/rpc.go` counts an added optional field compatible, so `rpc.Protocol` stays. `Instance.ReadPatch`, `GitWorktree.ReviewPatch` and `GitWorktree.Patch` take it; `git.Patch` gains `Against`.
- **Docs.** The route's doc in `internal/web/routes.go`, regenerated into `docs/specs/web-api.md` and `gen.ts`.

## Left to the builder

The names of the Go identifiers, and the tests' shape: at the git level (head mode leaves out committed changes and keeps staged, unstaged and untracked ones, with `head` the tip), and at the route (the parameter picks the mode, a bad value is 400, no parameter answers as today).
