# Push a session's branch on every commit (ADEVT-1161)

## Why

A session's commits stay on loom's host until someone presses Push. Weaver's mirror never sees them, so its pull requests (ADEVT-1126) can't show a branch's diff, and `kill` deletes the only copy of the branch (`branch -D`). ADEVT-1146 settles that sessions push every commit with a plain `git push` and report what they pushed. Weaver then requests a mirror sync when the pushed head changes (ADEVT-1168) and shows a push status instead of its Push button (ADEVT-1169).

Today's push (`GitWorktree.PushChanges`, `session/git/worktree_git.go`) doesn't fit automatic use:

- it commits every uncommitted change as `[loom] update from …` with `--no-verify`;
- it pushes with `gh repo sync`, falling back to `git push -u origin`;
- it opens the branch's page in a browser on loom's host.

## Goals, non-goals, anti-goals

- **Goals.**
  - In a workspace that turns it on, a session's new commits reach origin within seconds.
  - The session object says what was last pushed and why the last push failed.
  - `push` pushes the current head on demand, the same way, from the TUI, the phone and Weaver.
- **Non-goals.**
  - Showing the push state in the TUI's list or preview. Weaver and the phone read it from the session object, and a TUI row can come later.
  - Pushing anything but the session's own branch, or to a remote other than `origin`.
  - Deleting a branch from origin. `kill` keeps deleting only the local branch, and the merge agent deletes origin's copy after a land (ADEVT-1164).
  - The Lua API's `wt:push(msg, open?)`. It keeps today's commit-and-`gh` behaviour, since scripts outside loom call it.
- **Anti-goals.**
  - A force push, or any rewrite of origin's branch. A rewrite invalidates a commit someone reviewed.
  - A commit loom wrote for the agent, landing on a branch under review.
  - A push of the workspace's base branch (`main`). The epic keeps local commits on main off origin.
  - A push that waits forever on a credential prompt, or one that stalls the model's loop.
  - A credential from a remote URL leaking into the session object.

## Decisions (owner, 2026-12-14)

1. **Push-on-commit is a workspace setting, off by default.** It is `push_on_commit` in the workspace's own `config.json`, with a Settings row. Nothing is published until the owner turns it on for a repository. A workspace with no remote simply leaves it off.
2. **`push` pushes existing commits only, everywhere.**
   - The TUI's `p`, the phone's Push and Weaver's `POST …/push` all push what is committed, through the same per-session pusher as the automatic push.
   - There is no commit first, no `gh` and no browser.
   - The kill warnings change from "push first to keep them" to "commit first".

## Approaches

- **Push from the model, off the health tick (picked).** The tick already reads every running session's head every 3 s (ADEVT-912). When the head differs from what was pushed, the model spawns a background job running `git push`, and the job's result updates the session's push state on the loop.
- **A git hook in each worktree** (`post-commit` or `reference-transaction`). It would run as the agent, in the agent's environment, and couldn't report back to the daemon. It also misses a hand commit made while the session is paused, and the item rules hooks out.
- **A poller of its own**, like the issue watcher. It would repeat the head read the tick already makes, one more git process per session per cadence.
- **Through loom's work queue.** That queue is for builds and tests. A push would wait behind someone's compile, and its lifetime belongs to the queue, not the session.

## Design

### The setting

`config.Settings` gains `PushOnCommit *bool` (`push_on_commit`, omitted when nil). It is read with a locked getter in the style of `GetWatchEnabled`, and nil means off.

- It lives in a workspace's own `<repo>/.loom/config.json`. In global mode, a global session reads the global config's.
- The TUI's Settings (`S`) gains a **Push on Commit** row that toggles it for the current workspace. It is saved through `SaveSettings` like the other per-workspace fields.
- Turning it on takes effect at the next tick. Turning it off lets a push in flight finish and starts no new automatic one; push now still works.

### Which sessions push automatically

At each tick's delivery (after `deliverHealth`, on the loop, where `Instance.Head` holds the probe's read), the model considers every loaded session whose workspace has `push_on_commit` on. A session pushes automatically when all of these hold:

- it is started, not a workspace terminal, not busy (Loading or Deleting) and not `Recoverable`;
- its head is known and differs from its pushed head;
- its head is not its base commit (`GitWorktree.GetBaseCommitSHA`): a branch with no commits of its own isn't pushed;
- no push of it is in flight;
- it is not backing off: either its last attempt didn't fail, or the head differs from the one that failed, or the backoff has run out.

Paused sessions are included. The probe reads each paused session's head once (`pausedWithoutHead`), so a session paused with unpushed commits pushes once. A commit made by hand while it is paused is pushed once its head is next read, at the resume.

At most four automatic pushes run at once, model-wide. The rest wait for the next tick or the next push's delivery. *(My call: after a daemon restart, every session's pushed head is unknown, and twenty sessions would otherwise open twenty SSH connections to GitHub in the same second.)*

### The push itself

The push is a new git function with no worktree dependency, for example `git.PushBranch(repoPath, branch, sha string) error`. It runs in the repository (`GitWorktree.GetRepoPath`), so a paused session pushes too. It is built with `internalexec.GitCommand`.

- The command is `git push --porcelain origin <sha>:refs/heads/<branch>`.
  - The source is the exact SHA the job read, so the pushed head is exactly what was pushed.
  - It never runs a bare `git push`, which would follow whatever upstream the branch has: one tracking `origin/main` would push to main.
  - There is no `--force`, no `--no-verify` (a `pre-push` hook runs), and no `gh`.
- After a successful push, if `branch.<branch>.remote` and `branch.<branch>.merge` aren't already `origin` and `refs/heads/<branch>`, it sets them with `git config`, as `-u` would. That way `git status` in the worktree compares with origin's copy.
- The environment gains `GIT_TERMINAL_PROMPT=0`, and the push is bounded by `gitNetworkTimeout` (30 s), so git's own credential prompt fails fast.
  - An SSH passphrase prompt on `/dev/tty`, where the daemon has one, is left to the timeout. `GIT_SSH_COMMAND` isn't overridden, since that would drop the user's `core.sshCommand`.
  - The command sets `WaitDelay`, so a timed-out push returns even while `ssh`, git's child, still holds the output pipe. A test pins it. *(My call.)*
- The 30 s also bounds a `pre-push` hook. A hook that runs tests or a build would fail every automatic push, and `USAGE.md` says so. Neither loom nor weaver has one today. *(My call: accept and document.)*
- The job reads the branch tip itself (`BranchTip`), so a push started by push now uses the current head, not the tick's.
- **Never the base branch.** Before pushing, the job resolves the workspace's base, as `PrepareBranch` does: `ResolveBaseCommit` with the workspace's configured `base_branch`, captured at build, and any `origin/` dropped.
  - If the session's branch is the base, the job refuses without pushing: "branch main is the workspace's base branch; loom never pushes it".
  - A base that can't be resolved also refuses: "can't tell the workspace's base branch: …". This fails closed.
  - The check is needed here because only the API refuses a session on the base. The TUI's branch picker and `loom session new --branch` don't.
- A failure returns git's own message, with three changes:
  - any `scheme://user:password@` or `scheme://token@` userinfo is stripped;
  - the message is cut to 1 KiB (`boundOutput`'s rule);
  - git's whole output goes to `serve.log` under `subsystem=core`, `push.failed`.

### One push at a time per session

The model keeps a push state per session, keyed by `InstanceID` and dropped when the instance leaves the model (`removeEverywhere`). It holds:

- whether a push is in flight;
- the pushed head and when it was pushed;
- the last error, when it happened, and the head it failed on;
- the failure count, for backoff;
- the requests waiting on push now.

Jobs capture repository, branch and SHA at build, and read no model state.

- **A success** sets the pushed head and its time, clears the error and resets the backoff.
- **A failure** records the error, its time and the head it failed on. The next automatic try waits 30 s, doubling with each consecutive failure up to 30 min. A different head retries at once. *(The intervals are my call.)*
- **A head that moved during the push** is pushed straight after the delivery, without waiting for the next tick: delivery compares `Instance.Head` with the head just pushed. A head moved after the job read it but before the tick re-read it is caught by the next tick, within 3 s.
- An automatic push expedites nothing. Push now still expedites the GitHub poll (`ExpediteGitHub`), as today, so the PR badge follows.
- Push state is kept in memory only. After a daemon restart, the first tick pushes every eligible session again; a push origin already has is a no-op. Weaver compares the pushed head with the one it stored, so the head going `""` and back to the same SHA asks for no sync.

### Push now

`Core.Push(id, req)` keeps its name and wire, and becomes push now.

- `admit` refuses it as today: a workspace terminal, a busy session.
- A session on the base branch is refused by the job's check above, as the `Reply`'s error.
- It works whether or not `push_on_commit` is on, and on a paused session.
- It ignores the backoff and the four-push cap, but not the one-at-a-time rule. If a push of the session is in flight, the request waits for it. When that push is delivered, one fresh push (reading the tip then) runs and answers every request waiting.
- Its result goes through the same delivery as an automatic push, so the session's push state follows either way.
- The `Reply` gains `Pushed`, the branch and the full SHA pushed. A failure is the `Reply`'s error, and a notice as today.
- `pushInst`'s commit and `PushChanges` call go. `PushChanges` stays for the Lua API alone.

### The session object

`core.InstanceView` gains a `Push` value. The web layer's `sessionJSON` carries it as `push`. It is always present, never null, on `GET /api/v1/sessions/{id}`, the phone's stream and the integration stream:

```json
"push": {
  "auto": true,
  "head": "<full sha, or \"\" if never pushed since the daemon started>",
  "at": "<RFC 3339, \"\" with no head>",
  "error": "<the latest attempt's error, \"\" once a push succeeds>",
  "error_at": "<RFC 3339, \"\" with no error>"
}
```

`auto` is whether the session's workspace has `push_on_commit` on, so a reader can tell "off" from "not pushed yet". `head` changes only after a push has succeeded. The fields are added, never renamed, and are generated into `gen.ts`, `api.fields` and `docs/specs/web-api.md` (`go generate ./internal/web`). The wire's protocol reference is regenerated (`TestProtocolReference -update`).

### The route

`POST /api/v1/sessions/{id}/push` answers `{branch, head, notices}`, as `land` answers its own shape.

- A refusal or a failed push is 409 with the model's words, as `land`'s failures are.
- Past `replyWait` the answer is 202 `{"pending": true}` for a phone, and 503 for a token, as `land` does.
- Its doc says it pushes the session branch's committed tip to `origin` with a plain push, never committing, forcing or opening a browser.

### What else changes with it

- **The TUI.**
  - `p`'s confirmation becomes "Push branch '<branch>' to origin?".
  - Its help line becomes "Push the branch's commits to origin".
  - The kill confirmation's wording is checked for "push", and changed if it promises a commit.
- **Both phone apps** (`internal/web/static/js/session.mjs` and `internal/web/ui/src/commands/session.ts`, then the bundle under `internal/web/dist`):
  - the push sheet says it pushes the branch's commits and commits nothing;
  - the kill sheet says "Commit first to keep them".
- **The loom context** (`session/loom_context_worktree.md`).
  - "Only commits travel" drops the clause about push committing everything first.
  - One unconditional line covers push-on-commit. It says that in a workspace with push-on-commit on, loom pushes each commit to origin within seconds and never force-pushes. So the agent mustn't amend, rebase or reset a commit it has made. *(My call. A line shown only while the setting is on would reach only sessions launched after a toggle, since the file is read at launch. The running agents, the ones whose rewrites cause the non-fast-forward failures, would never see it. The advice is sound either way.)*
- **`USAGE.md`:**
  - the `p` row and "Push to Remote";
  - the phone's actions;
  - the integration section's `push` paragraph;
  - the config table (`push_on_commit`);
  - Settings.
- **`docs/specs/web-api.md`** is regenerated from the route docs.
- **Package docs.** `core/README.md` and `internal/web/README.md` are updated where they describe push.

## Failure cases

| Case | What happens |
|---|---|
| No `origin` remote | Every attempt fails with git's message, the error shows, and attempts back off to every 30 min. Turning the setting off stops them. |
| Branch rewritten (amend, rebase, reset) | git rejects it as non-fast-forward. The error shows. A new head retries at once and is rejected again until someone sorts origin's copy out by hand. Loom never forces. |
| Credentials missing or a prompt | Fails fast (`GIT_TERMINAL_PROMPT=0`) or at the 30 s timeout. The error shows. |
| A `pre-push` hook refuses, or runs past 30 s | The hook's output, or the timeout, is the error. Loom never skips it. |
| The session is killed mid-push | The push finishes, since the SHA's objects are still there. Its delivery finds no session and is dropped. origin keeps the branch, as ADEVT-1138 relies on. |
| The daemon stops mid-push | The job ends with the daemon. The next daemon pushes again at its first tick. |
| The session's branch is the base branch | Never pushed, automatically or by push now (409). The automatic pusher records the refusal as the push error and backs off. |

## Testing

- **git.** A real repository and a bare `origin` in temp dirs:
  - the push sends exactly the given SHA;
  - it sets the upstream once, and leaves a branch tracking `origin/main` tracking `origin/<branch>` instead;
  - a non-fast-forward is an error, and origin is unchanged;
  - a URL's userinfo never appears in the error.
- **core.** The pusher's rules, with a fake push behind a seam:
  - off by default, on with the setting;
  - one push at a time;
  - a head moved during a push is pushed at its delivery;
  - backoff, and a new head retrying at once;
  - the base branch and a branch at its base commit are never pushed;
  - at most four in flight;
  - push now waits for an in-flight push and answers with the fresh push;
  - push now ignores backoff and the setting;
  - the state is dropped on kill.
- **web.** The integration listener's tests:
  - `push` on `GET /api/v1/sessions/{id}` and on the integration stream's session event;
  - `POST …/push` answering `{branch, head, notices}`;
  - its 409 for a refusal;
  - another token's session is 404.
- **Contract and generated files.** `TestContract_FieldsOnlyGrow`, `TestContract_GeneratedFilesAreFresh`, `TestProtocolReference`, and `TestLoomContext_NamesRealSessionFlags` stay green.

## Left to the builder

- Where the push state lives (a core map by `InstanceID` is suggested, so the pusher's rules stay on the loop), and the seam the core tests push through.
- Whether the setting's getter lives on `config.Config` or is read from `Snapshot()`.
- The exact wording of the TUI and phone texts, within the meaning above.
