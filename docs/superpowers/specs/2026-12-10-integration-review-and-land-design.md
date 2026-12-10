---
status: approved
date: 2026-12-10
item: ADEVT-526
---

# Reviewing and landing a session's work over the integration API

Weaver's Agents workspace shows only an agent's chat. What the agent changed, the plan it follows and its
build and test jobs are visible only in loom's TUI or phone app, and finished work reaches the work item as a
free-text comment naming a branch. Weaver's repository mirror can't fill the gap: it sees only refs pushed
upstream. This is loom's half (ADEVT-526); Weaver's half (ADEVT-527) relays these routes and draws Changes, Plan
and Jobs views with Push and Land actions.

Two parts:

1. Mount six routes loom already serves to its phone app on the integration listener.
2. A new route that lands a session's committed work on the workspace's base branch in the local repository
   (the landing-on-main decision).

## Goals, non-goals, anti-goals

- **Goal:** from Weaver, with an integration token, a caller can read a session's diff, flow board and flow
  documents and job logs, answer a flow's open question, push the session's branch, and land it on local main.
- **Non-goal:** opening a pull request. The owner chose local landing and left pull requests for later. Loom's
  GitHub poll already matches a PR to a session by head branch whoever opens it, so the session object's `pr`
  fills in once one exists.
- **Non-goal:** a TUI key or CLI command for landing. A `Core` request and the web route serve Weaver and the
  phone; the TUI and CLI can call the same request later.
- **Non-goal:** pushing the base branch after landing. Landing is local only, as the owner lands loom's own work
  today.
- **Anti-goal:** a landing that loses, overwrites or half-applies work: any refusal leaves both trees and every
  ref as they were.
- **Anti-goal:** a token reaching a session it did not create, or a file outside the session's flows.

## Approaches (landing on main)

| Approach | Trade-off | Picked |
|---|---|---|
| Push + pull request, no new loom route | No loom code; work lands through GitHub, not local main | no |
| **A loom route that lands locally** | Matches how loom's own work lands; a new `Core` request, and it touches the main checkout | **yes, by the owner** |
| A loom route that opens the PR (`gh pr create`) | Weaver needs no GitHub write token; a small `Core` addition | no, later |

Within local landing, when the base branch has moved since the session branched:

| Approach | Trade-off | Picked |
|---|---|---|
| **Fast-forward only: refuse "behind", the agent merges the base in** | One extra round trip when the base moved; conflicts are resolved in the session's worktree with its gates rerun, and the base's history is exactly the session's commits | **yes, by the owner** |
| Merge commit in the checkout | One step, but the merged result reaches main unbuilt and conflicts would surface in the main checkout | no |
| Rebase the session's branch | Linear history, but rewrites a running agent's branch and needs a force-push after a push | no |

The six existing routes have one sensible way to mount them (the `integration` flag the table already has).

## 1. The six routes

Set `integration: true` on these entries of `Layer.routes()` (`internal/web/routes.go`), and nothing else about
them changes:

- `GET /api/v1/sessions/{id}/diff`
- `GET /api/v1/sessions/{id}/flow`
- `GET /api/v1/sessions/{id}/flow/doc`
- `POST /api/v1/sessions/{id}/flow/answer`
- `GET /api/v1/sessions/{id}/jobs/{job}/log`
- `POST /api/v1/sessions/{id}/push`

Why each is safe for a token holder, which is the bar the integration listener sets:

- Each is an `{id}` route, so `integrationAuthed` answers 404 `no such session` unless the session's `CreatedBy`
  is the token's name, before the handler runs.
- `plan` selects one of the flows `flowview` gathers in the session's worktree (`flowOf` compares it against the
  gathered flows' paths); it is never opened as a path. `doc` names a document kind and `flowview.ReadDoc` builds
  the path itself.
- A job must be the session's (the model's 409 otherwise); a flow answer's run must be the session's.
- The handlers are already caller-neutral (`c.readSession`, `c.act`), so an integration caller gets 503
  `the request did not finish in time` where a phone gets 202, as on every flagged route.

What a caller needs to find what to ask for is already in `GET /api/v1/sessions/{id}`: `jobs` (each job's ID),
`flows` (each flow's `plan` path), `branch`, `pr` and `remote_url`.

Push is unchanged, and the docs say what it does: it commits every uncommitted change as
`[loom] update from '<title>' on <time>` (hooks skipped), pushes the branch, and runs `gh browse --branch` on the
daemon's host, which opens a browser tab there, as a phone push does today.

Still off the integration listener: merge, terminal, device and job-control routes, `GET /api/v1/flows` (it lists
every session's flows and would need its own `CreatedBy` filter), and flow resume and flow discuss.

## 2. Landing: `POST /api/v1/sessions/{id}/land`

A new request: `Core.Land(id InstanceID, req ReqID)` in `core/iface.go` (a request, no `rpc:` comment), its model
implementation, its `Loop` forwarder, the regenerated wire and protocol reference, following
`docs/claude/adding-a-core-method.md`. Adding a method doesn't bump `rpc.Protocol`. The web route is a new
`typed` table entry with `integration: true`, so `go generate ./internal/web` regenerates the app's client,
`api.fields` and `docs/specs/web-api.md`; the phone app draws nothing for it yet.

### What it does

It fast-forwards the workspace's base branch to the session branch's tip, in the session's own repository (the
one its worktree belongs to), and pushes nothing. The base branch is the one sessions are cut from: the
workspace's configured `base_branch` (`config.GetBaseBranch()`), else the auto-detected default (origin/HEAD,
then `main`, then `master`), resolved as `git.ResolveBaseCommit` resolves it, but only as a local branch
(`refs/heads/<name>`).

In order, as a job off the loop, every git call through `internalexec.GitCommand`:

1. **Base branch.** Resolve its name. If it exists only as `origin/<name>`, or the detection fell back to
   `HEAD`, refuse: `<repo> has no local base branch to land on`. When origin/HEAD names a branch that exists
   only on origin, that is a refusal too: never fall through to a local `main` or `master` that sessions were
   not cut from.
2. **Session worktree clean.** `git status --porcelain` in the session's worktree, untracked files included
   (the diff route shows untracked files, so what lands must be what the caller reviewed). Refuse when it lists
   anything: `<title> has N uncommitted files: commit or push them first`.
3. **Tips.** Read the session branch's tip and the base's tip (`git rev-parse` of the full refs). If the
   session's tip is still its recorded base commit, refuse: `the branch has no commits to land` (added while
   planning: without it, a session that never committed would answer `already: true` as if it had landed).
4. **Already landed.** If the session's tip is the base's tip or an ancestor of it, answer success with the
   base's tip and `already: true`, changing nothing. This makes a retry after a 503 safe.
5. **Fast-forward check.** If the base's tip is not an ancestor of the session's tip (`git merge-base
   --is-ancestor`), refuse: `<title> is behind <base>: merge <base> into the session first`.
6. **Where the base is checked out.** `git worktree list --porcelain`, the worktree whose `branch` is
   `refs/heads/<base>`:
   - **Checked out** (normally the main checkout): refuse when `git status --porcelain --untracked-files=no`
     there lists anything: `<base> is checked out at <path> with uncommitted changes`. Otherwise run
     `git merge --ff-only <session tip SHA>` in that worktree. The SHA, not the branch name, so exactly the
     checked commit lands. Git refuses on its own when the base moved meanwhile or an untracked file would be
     overwritten, and leaves the tree as it was. The repository's own `post-merge` hook runs, as it would when
     the owner fast-forwards by hand (the designer's call: push's `--no-verify` skips commit hooks of a commit
     loom writes, and landing writes no commit).
   - **Not checked out:** `git update-ref refs/heads/<base> <session tip> <base tip>`, a compare-and-swap that
     fails if anything moved the base meanwhile.
7. **Answer** the base branch's name and its new tip.

A refusal never relies on git's English message to decide anything (the checks above are by exit status and
loom's own reads); a failed `merge --ff-only` or `update-ref` is reported with git's output as the reason.

### Preconditions (`precondition`, `opLand`)

Refused for a workspace terminal, a busy session (Loading, Deleting), a session that has not started, and a
Paused or Recoverable one, as the diff read refuses them: an older loom's pause removed worktrees, and in a gutted
directory git answers for the enclosing repository, where the cleanliness check would read the wrong tree.
`opLand` joins the `opKill, opPause, opPush, opMergeInto, opMergeFrom` case for the first two, with a not-started
refusal as `opMergeInto` has and a Paused/Recoverable refusal of its own (the designer's call: refusing Paused
too, where push allows it, is the cost of never reading a gutted tree).

### Answer

`200 {base, head, already}`: the base branch's name, its tip after landing (a full SHA), and whether it was
already landed. 409 with the model's words for every refusal above; 404 for an unknown session (or another
token's); 503 for an integration caller and 202 for a phone when it runs past `replyWait`. A failure is also a
notice, as push's is; a success changes nothing published beyond what the next tick's parity read shows.

The result reaches the web layer as a `Reply` field (with its `replyJSON` wire form and its `deliverTracked`
copy), per the procedure's trap for requests that answer with data.

## 3. Docs and rules to change

- `docs/claude/web-layer.md`, "Flagging a route": the rule now names what stays off (merge, terminal, device,
  job control, `GET /api/v1/flows`, flow resume and discuss) instead of forbidding diff, flow and job routes,
  and says a mutating route goes on the listener only by the owner's decision.
  `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse` lists the new set (six plus land).
- `USAGE.md`, Integration API: the route count and list, and a bullet each for push (what it commits and that it
  opens a browser tab on the host) and land (what it refuses, local only).
- `internal/web/README.md`, `docs/ARCHITECTURE.md` where they enumerate the integration listener's routes.
- `docs/specs/web-api.md` is generated.
- The landing decision is written here and on ADEVT-526.

## Left to the builder

- The `Reply` field's name and the result type's shape, within the answer above.
- Where the landing git sequence lives (`session/git` beside `Merge` is the natural home, with the model
  supplying the base branch name from the workspace's config).
- The notice texts, within the meanings above.
- Tests: a real-git test per step's refusal and both success paths (checked out, not checked out), pinning that
  a refusal leaves both trees and refs unchanged; the precondition cases; the integration listener serving the
  six routes and land for an owned session and 404 for another token's; the flagged-set test.
