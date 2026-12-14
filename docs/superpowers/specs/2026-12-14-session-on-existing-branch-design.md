# Start a session on an existing branch (ADEVT-1138)

## Why

Weaver's pull requests (ADEVT-1126) outlive their sessions. When a reviewer asks for changes after a pull request's session has closed, ADEVT-1144 starts a new session on the pull request's branch. Loom's integration API can only cut a new branch, although core already starts sessions on existing branches for the TUI's branch picker, `loom session new --branch` and the issue watcher's resume (`core.NewInstance.Branch`).

## Goals, non-goals, anti-goals

- **Goals.** `POST /api/v1/sessions` takes an optional `branch`, local or on origin, and starts the session on it. `kill` keeps that branch. `land` accepts the session, and its diff is the whole branch against the workspace's base.
- **Non-goals.** A base named in the request: the workspace's base only for now, and a field can be added later without breaking anything. The checks below in the TUI or the CLI. ADEVT-1146's push-on-commit and land queue.
- **Anti-goals.** Starting silently on a stale or diverged copy of the branch. A 201 for a session whose start then fails because its branch is in use. A session committing straight to the workspace's base.

## Approaches

Three questions, each settled by the owner on 2026-12-14:

1. **Which base.** The workspace's base (picked) or one named in the request. `land` always fast-forwards the workspace's base, so a named base would make the diff disagree with what lands.
2. **Where the branch checks run.**
   - **In the create handler, before `Create` (picked).** Refusals come back on the create as 400, 409 or 502, as the watcher checks before its resume (`watchPrepareStart`). The cost: the request can wait about a minute for the fetch, and the TUI and CLI don't get the checks.
   - In core, as a new request that prepares and then creates: every client gets the checks, at the cost of a new `Core` method and wire change, and a reply that waits on the fetch.
   - In the session's start (`Setup`): no API change, but a refusal arrives after the 201 as a failed start, and the session just disappears.
3. **Which sessions get the new base.**
   - **Every new session on an existing branch (picked).** That covers the TUI picker, `loom session new --branch`, the watcher's resume, the API, and a new session that reuses a branch left behind under its name. The diff and `land` then agree whichever client started the session.
   - API sessions only: the TUI, the CLI and the watcher keep the branch tip as their base, and their `land` keeps refusing a branch with unmerged commits.

## Design

### The request

`createBody` gains `branch` (string, optional). An empty or absent `branch` cuts a new branch, as today. With one, the handler runs the checks below after its existing checks (workspace, title, room, writable) and before `Create`, then calls `Create` with `NewInstance.Branch` set. It is not trimmed: a name with spaces fails validation.

### The checks, in the create handler

1. **A valid name.** `git check-ref-format refs/heads/<branch>` passes and the name doesn't start with `-`. A leading `-` would reach `git worktree add` as an option. Otherwise 400, `branch: not a valid branch name`.
2. **Not the workspace's base.** The base is the branch `ResolveBaseCommit` resolves, with any `origin/` dropped. A session on the base itself would commit there without review. Answers 409. *(My call.)*
3. **Origin's copy, fetched.** If the repository has an `origin` remote, fetch `+refs/heads/<branch>:refs/remotes/origin/<branch>`, through `internalexec.GitCommand` (C locale).
   - If origin hasn't got the branch (git's `couldn't find remote ref`), only the local copy counts.
   - Any other failure is 502, `branch: the fetch of origin/<branch> failed (see serve.log)`. The full git error goes to the log, never into the response, since a remote URL can carry a credential. *(My call.)*
   - With no `origin` remote, there is no fetch.
4. **It exists.** If there is neither a local copy nor origin's: 400, `branch: no such branch locally or on origin`.
5. **Not checked out anywhere.** If `git worktree list --porcelain` lists `branch refs/heads/<branch>` in any worktree, the repository's own checkout included: 409, `branch <branch> is checked out at <path>`.
6. **The local copy against origin's**, when both exist:
   - **The same, or local ahead:** start on the local copy as it is. Its unpushed commits are kept.
   - **Local behind:** fast-forward the local ref to origin's with a compare-and-swap `update-ref refs/heads/<branch> <origin> <local>`. Nothing is lost, since step 5 found no worktree using it. *(My call.)*
   - **Diverged:** 409, `branch <branch> has diverged from origin/<branch> (local <sha12>, origin <sha12>)`.
   - With no local copy, the start's existing code makes a local branch tracking `origin/<branch>` (`setupFromExistingBranch`).

A check that passes and is then lost, for example another session checking the branch out first, fails at `git worktree add` in the start, as today. `CleanupFailedStart` keeps the branch.

The checks live in one `session/git` helper. It returns errors the handler maps to statuses, and it reuses `FetchBranch`, the local-ref check of `BranchExists` and the worktree-list parsing of `checkoutOf` where they fit.

### The base commit

In `setupFromExistingBranch`, a new session takes as its base commit `git merge-base <branch tip> <base tip>`. The base tip is `ResolveBaseCommit`'s, the commit a new branch would be cut from.

A new session here means the first Setup of a worktree built for one, not a rebuild or a resume. Setup reads this from `takeNewSessionSetup`. Today only `NewGitWorktreeFromSpec` sets the mark (`forNewSession`). `NewGitWorktreeFromBranch` must set it too: it is called only at a session's first start (`Instance.Start` with `selectedBranch`).

- **No common history** (merge-base exits 1 with no output): the base is the branch tip, as today, and `land` refuses the session as not cut from the base.
- **The base can't be resolved, or git fails:** the start fails, as a new-branch session's start does.
- **A rebuild or resume** keeps its stored base. `EnsureBaseCommit`'s fallback to `HEAD` for a record with no base stays.

The effects:
- The diff is the branch's whole change against the base, as GitHub shows a pull request.
- `land`'s "cut from the base" check passes.
- `land` refuses "behind the base" once the base has moved (merge it in first), as for any session.
- "No commits to land" covers a branch already on the base.
- The TUI's diff for a picked branch now shows the whole branch, where it used to show only the session's own edits. `USAGE.md` says so.

### `kill`

No change. A session on an existing branch keeps it: `Cleanup` deletes only a branch that is not `IsExistingBranch`, and a branch Setup made to track origin's counts as existing. A test pins this for a session created with `branch`.

### Docs

- The create route's `doc` in `internal/web/routes.go`, regenerated with `go generate ./internal/web` into `docs/specs/web-api.md`, `gen.ts` and `api.fields`.
- `USAGE.md`: the integration API's Create bullet, and the diff change for the TUI's branch picker and `--branch`.
- `session/git/README.md`, if it describes the base commit.

### Tests

- **The handler:** each refusal and its status; a valid `branch` reaches `Create` as `NewInstance.Branch`; no `branch` behaves as before.
- **The helper,** on temporary repositories with a bare origin: only on origin; local behind (fast-forwarded); local ahead; diverged; checked out in another worktree and in the root checkout; not on origin; no `origin` remote; an unreachable origin; the base branch.
- **Setup:** a new session on an existing branch gets the merge-base; a rebuild keeps its stored base; a branch with no common history gets its tip.
- **`land`:** it accepts a session started on a branch with unmerged commits, and `kill` keeps that branch.

## Left to the builder

The helper's name and error types, the order of checks 2 to 6, and whether to probe origin with `ls-remote` or classify the fetch's own error.
