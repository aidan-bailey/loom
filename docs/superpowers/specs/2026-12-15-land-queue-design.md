# Loom: land queue and merge agent, the routine path

**Item:** ADEVT-1164 · **Parent:** ADEVT-1146 (decisions 2, 3, 7 and 9, and its Proposed rules) · **Repository:** aidan-bailey/loom · **Design:** 2026-12-15, approved by the owner

## Why
Agent work will land through Weaver pull requests (ADEVT-1126), and their Merge needs somewhere to put the approved commit. That somewhere is a per-repository queue that:
- merges the commit on the latest origin main;
- runs the repository's checks;
- pushes.

It never works in the owner's checkout, and the routine path uses no LLM. Today's `land` does none of this: it fast-forwards local main only, pushes nothing, and needs a live session.

## Goals
- Land a queued commit as a `--no-ff` merge commit on origin's main once its checks pass. Never land red.
- Land one entry at a time per repository. A stopped entry doesn't hold up the line.
- An entry pins a repository and a commit, not a session, and survives a session close and a daemon restart.
- Fast-forward the owner's checkout when it's clean. Otherwise report how far behind or how diverged it is.
- Retry a failing check once. A pass on retry is recorded, with the tests that failed first.
- Delete the branch from origin after landing.
- Make the routine path's decisions a pure rule table, as `watch/decide.go` is.
- Settle `loom-land.json`'s name and schema, so that ADEVT-1312 can write Weaver's.

## Non-goals
- The integration routes (ADEVT-1165). This item builds the Core requests those routes wrap, and a CLI on top of them.
- The LLM step, stepping aside while a fix waits for approval, `rerere`, and flaky-test bugs (all ADEVT-1166). Until ADEVT-1166 ships, entries stop as "conflict" or "failed".
- Weaver's checks file (ADEVT-1312).
- A TUI or web view of the queue, batching, a conflict pre-check (ADEVT-1146 decision 5), and checks on remote workers.
- The mirror sync after a land, which is Weaver's job (ADEVT-1146 decision 6).

## Constraints found in the code
- **Main can't be checked out twice.** Git won't check out main in two worktrees, so the merge runs on a detached HEAD in the merge agent's own worktree.
- **`git.PushBranch` refuses the base branch** ("loom never pushes it"). Pushing main is a new, separate function, and only the land queue calls it.
- **`GitWorktree.Land` belongs to a session.** It's a method on a session's worktree, and it fast-forwards to that session branch's tip. Its rules in `session/git/CLAUDE.md` must be shared, not copied:
  - fast-forward only;
  - change nothing on a refusal;
  - merge exactly the SHA it compared.
- **The daemon's jobs have no owner.** A job the daemon submits has none (no `$LOOM_LAUNCH`, owner 0), so the entry records its job IDs. A submit's `Key` is deduplicated per owner, and every ownerless job shares owner 0, so keys are namespaced.
- **Finished job directories are deleted after a while,** so the entry keeps the log tails it needs.
- **Weaver's `.githooks/commit-msg` rejects `Co-Authored-By`.** Other trailers pass.
- **Hooks run on the merge.**
  - `git merge` without `--no-verify` runs `pre-merge-commit` and `commit-msg`.
  - It also runs `post-merge` after a clean merge. The land checkout shares the repository's hooks, so an owner's `post-merge` hook also runs there once per land. *(This `post-merge` behaviour is from memory of githooks(5). The docs lookup didn't return that section.)*
- **No glob library.** loom vendors none that supports `**`.
- **The checks are slow.** On loom, `go test -race ./...` runs past 10 min (`internal/cli` alone takes about 10, per `race.yml`). Weaver's E2E takes 6–11 min, including its lock wait.

## Approaches
| | How it works | Verdict |
|---|---|---|
| **A. Tick and rule table** | A snapshot each tick, a pure `Decide`, and one step at a time run as a job. The watcher's shape. | **Picked.** It's the only one that meets the rule-table criterion and survives a restart without a second path. |
| B. One job per land | One long job runs steps 1–7 and records its progress. | Least code, but the rule table shrinks to helpers, and resuming after a restart is a separate path. |
| C. Events on the loop | Each finished step or job calls a pure `Next(entry, event)`. | Needs hooks into the job queue, plus A's snapshot for events missed while the daemon was down. |

## Decisions (owner, 2026-12-15)
1. **ADEVT-1146's Proposed rules are confirmed:**
   - the routine path is deterministic;
   - it never lands red;
   - one land at a time per repository, apart from skip-ahead;
   - pushes are plain, never forced;
   - a branch is deleted from origin only after it lands. Refined here: only while it's still at the landed commit.
2. **Switch.** A per-workspace `land_queue` setting in `.loom/config.json` (`Settings.LandQueue *bool`; nil means off), set with `loom land-queue on|off`, like `watch` and `push_on_commit`. The queue also needs a valid `loom-land.json` on origin's main.
3. **Checks file.** `loom-land.json` at the repository root, with the schema below.
4. **Isolation.** A land's checks run in parallel, each in its own detached checkout at the merge commit. A shared checkout lets checks disturb each other: Weaver's E2E image build copies `web/` while `test-web` rewrites it. Running one at a time takes the sum of their times.
5. **Authorship.** The owner's git identity, as git resolves it on loom's host, authors the merge commit. The message carries the trailers `Landed-by: loom land queue` and `Pull-request: <ref>`.
6. **Naming flaky tests.** Each check can have an optional `failure_pattern`, which names the tests that failed first when its retry passes.
7. **Stops.** An entry that stops as "conflict" or "failed" stays stopped until it's retried or cancelled. A retried entry goes next. A stopped entry is out of the line, so later entries land past it, which gives the skip-ahead rule.
8. **Architecture.** Approach A.

## Design

### Components
| Unit | Where | What it does |
|---|---|---|
| `landq` | New package, pure. It imports nothing from `core`. | `ParseConfig` for `loom-land.json`. `Queue`, `LoadQueue` and `SaveQueue`. `Decide(Snapshot, Queue, Config) []Action`. Glob matching (`MatchPaths`). `FailedTests(log, pattern)`. The merge message. |
| Land queue subsystem | `core/landq*.go` | A cadence on the health tick (about 15 s) for each served workspace that's switched on, whether a client has it open or not. It has at most one poll in flight and at most one action in flight (the watcher's in-flight bits). A delivery records the action's result in the entry, saves the queue and asks for an early poll. |
| Git helpers | `session/git` | `FastForwardBase`: the end of `Land` moved into its own function, which `Land` then calls. `PushBase`: the one push of the base branch. `DeleteRemoteBranch`: a delete under a lease. Reused as they are: `FetchBranch`, `ShowFile`, `SyncDetachedWorktree`. |
| Setting | `config` | `LandQueue *bool` (`land_queue`), `LandQueueEnabled()`, `GetLandQueueEnabled()` |
| Requests and CLI | `core`, `internal/cli` | `loom land-queue on/off/add/list/show/retry/cancel/status/check`. ADEVT-1165's routes wrap the same requests. |

### Files
| Path | What |
|---|---|
| `loom-land.json` | Tracked at the root. Read only with `git show origin/<base>:loom-land.json`, at the SHA fetched for the land. |
| `.loom/land-queue.json` | The queue: versioned and written atomically by the model only. A file that won't load, or that a newer loom wrote, is left alone, and the queue stops for that workspace with the reason in `status`. This is `watch.json`'s rule. |
| `.loom/land-checkout/` | The merge's detached worktree, outside `worktrees/`, so orphan discovery never walks it |
| `.loom/land-checks/<name>/` | One detached worktree per check, kept between lands. Untracked files survive, so caches such as `node_modules` do too. |

### `loom-land.json`, version 1
The file is parsed strictly, as `loom-watch.json` is: an unknown key, a missing required key or an out-of-bounds value invalidates the whole file, with an error naming the key.

| Key | Required | Meaning and bounds |
|---|---|---|
| `version` | yes | 1 |
| `checks` | yes | 1–20 checks, with unique names |
| `name` | yes | `[a-z0-9-]`, at most 32 characters |
| `command` | yes | argv, program first, 1–32 strings. Runs in the check's own checkout. No shell unless the command names one. |
| `mem` | yes | Whole GB, 1–64: the job's memory claim. It's required because a command with no job history gets loom's 6 GB default, which can wait forever on a small host. |
| `cpus` | no | The CPU claim. Default: the job queue's. |
| `locks` | no | Named locks held while the check runs |
| `timeout` | no | Running time, not queued time. Default 60m, bounds 1m–4h. |
| `when` | no | Omitted: every land. `{"paths": [globs]}`: runs when any changed path matches. `{"paths_ignore": [globs]}`: runs unless every changed path matches. Exactly one of the two. |
| `failure_pattern` | no | An RE2 regex with exactly one capture group, the test name |

- **Changed paths** are `git diff --name-only <base> <merge>`, where base is origin's main as fetched.
- **Globs:** `*` matches within one path segment, and `**` matches across segments.
- **No selected checks:** a land whose changes select no check goes straight to the push, and records "no checks selected".

**loom's own file** (this item):
- `race`: `go test -race -count=1 -timeout 30m ./...`, timeout 45m, `failure_pattern` `^\s*--- FAIL: (\S+)`.
- `lint`: `script/land-lint.sh`, which mirrors `lint.yml`'s golangci-lint and gofmt.
- `docs`: `go test ./tools/claudemd/`, on every land, because `docs.yml` runs on every push.
- `web`: `script/land-web.sh`, which mirrors `web.yml`, when `internal/web/ui/**`, `internal/web/dist/**` or `tools/webshot/**` change.
- `flow`: `flow/lib/test.sh`, when `flow/**` changes.
- The `mem` values are measured by the builder.

```json
{
  "version": 1,
  "checks": [
    { "name": "race",
      "command": ["go", "test", "-race", "-count=1", "-timeout", "30m", "./..."],
      "mem": 4, "timeout": "45m",
      "failure_pattern": "^\\s*--- FAIL: (\\S+)" },
    { "name": "lint", "command": ["bash", "script/land-lint.sh"], "mem": 3 },
    { "name": "docs", "command": ["go", "test", "./tools/claudemd/"], "mem": 2 },
    { "name": "web", "command": ["bash", "script/land-web.sh"], "mem": 4,
      "when": { "paths": ["internal/web/ui/**", "internal/web/dist/**", "tools/webshot/**"] } },
    { "name": "flow", "command": ["bash", "flow/lib/test.sh"], "mem": 2,
      "when": { "paths": ["flow/**"] } }
  ]
}
```

### An entry
| Group | Fields |
|---|---|
| Identity | `id`, `order`, `commit` (full SHA), `branch` (not the base) |
| What the adder sends | `key` (`KEY-N`, optional, matching `^[A-Z][A-Z0-9]*-[0-9]+$`), `pull_request` (optional opaque reference), `packet` (optional opaque JSON up to 256 KiB, stored for ADEVT-1166), `owner` (opaque; ADEVT-1165 enforces it), `added_at` |
| Progress | `state`, `base` (origin main SHA), `merge` (SHA), `restarts` |
| Checks | `checks[]`: name, job IDs, attempt, state, exit code, duration, first run's log tail (200 lines) and `failed_tests` (at most 20). Also `skipped` (check names). |
| Outcome | `stop_reason` and detail (conflicted paths, hook output), `landed_at`, `owner_checkout` (fast-forwarded, behind N lands, diverged by N commits, ref moved, or busy with the reason), `branch` result (deleted, or kept with the reason), `notes` (a bounded event log) |

- **States:** `queued` → `merging` → `checking` → `pushing` → `landed`. Stops: `conflict` and `failed`. Also `cancelled`.
- **Finished entries** are kept for 14 days, at most 200 of them, so ADEVT-1165's routes can read them.

### The rule table
One workspace per tick. The first rule that matches decides.

- **The active entry** is the one in `merging`, `checking` or `pushing`, or a `landed` entry whose after-steps are still pending.
- **The next entry**, when nothing is active, is the queued entry with the lowest `order`.

| # | The merge agent sees | It does |
|---|---|---|
| 1 | The switch is off, or the queue file didn't load | Nothing. Running check jobs carry on, and `status` says why. |
| 2 | An action in flight | Nothing |
| 3 | No active entry and none queued | Nothing, and no fetch |
| 4 | The fetch of origin's main failed | Waits, and `status` names the error |
| 5 | `loom-land.json` is missing or invalid on origin's main | Waits, and `status` names the fault. No entry stops. |
| 6 | A cancel was asked for the active entry | Cancels its check jobs. The entry → `cancelled`. |
| 7 | The active entry is `checking`, and origin's main has moved off its base | Cancels its check jobs and goes back to rule 9 on the new main (`restarts` + 1) |
| 8 | `restarts` has reached 5 | Stops it as `failed` ("origin's main kept moving") |
| 9 | The active or next entry has no merge on the current main | **Merge** (step 2). A commit already on origin's main → `landed` ("already on main"), with no push. |
| 10 | The merge conflicted | Stops it as `conflict`, with the conflicted paths |
| 11 | A hook refused the merge, or the commit can't be found | Stops it as `failed`, with the hook's output or the reason |
| 12 | Merged, with checks not started | **Select and submit** (step 4). If the land changes `loom-land.json` and the merged tree's copy is invalid, stops it as `failed`. |
| 13 | A check has run past its `timeout` | Cancels the job, which counts as a failed run |
| 14 | A check's first run failed | Keeps its log tail and named tests, and submits its retry |
| 15 | A check's retry failed | Cancels the other checks, and stops it as `failed`, naming the check |
| 16 | Every selected check passed, or none was selected | **Push** (step 5) |
| 17 | The push was rejected because origin's main moved | Back to rule 9 on the new main (`restarts` + 1) |
| 18 | The push was refused otherwise (a hook, permissions) | Stops it as `failed`, with git's output |
| 19 | Landed, with after-steps pending | **Owner's checkout** (step 6), then **branch** (step 7), then the landed notice |

- **Errors.** A timeout or network error on any action is retried on the next tick. Three in a row stop the entry as `failed`, with the last error.
- **Fetching.** Origin's main is fetched before rules 9 and 16, and at most once a minute while checks run.

### The steps
1. **Fetch.** `FetchBranch(repo, base)`. The fetched SHA is the land's base, and the checks file is read at that SHA.
2. **Merge.**
   - Fetch the entry's branch, so a commit whose session was killed is still reachable. Then require the commit object (`cat-file -e`).
   - `SyncDetachedWorktree(land-checkout, base)`. This also discards a merge a crash left half done.
   - Run `git merge --no-ff -m "[KEY-N] Merge branch '<branch>'" -m "Landed-by: loom land queue" [-m "Pull-request: <ref>"] <commit>`, with `GIT_EDITOR=:` and no terminal prompt. Never `--no-verify`.
   - With no key, the subject is `Merge branch '<branch>'`. If git has no identity, the merge fails, and its message says why.
3. **Conflict.** Record `git diff --name-only --diff-filter=U`, then `git merge --abort`. The merge commit, or the conflict, stays recorded for ADEVT-1166.
4. **Checks.**
   - Select checks by `when` against the changed paths.
   - For each selected check:
     - first make sure no job of that check is still running;
     - `SyncDetachedWorktree(land-checks/<name>, merge)`;
     - submit a job with: owner 0, `Placement` local, the claim from `mem`/`cpus`, the `locks`, cwd at the check's checkout, the description `land <KEY-N|branch>: <check>`, and the key `landq:<workspace>:<entry>:<merge>:<check>:<attempt>`.
   - A retry is a new job in the same checkout.
   - A pass on retry records the check, both job IDs, the first run's log tail, and the names `failure_pattern` found, or "tests not named".
   - Every job gets the daemon's environment. A check that needs a dev shell names it in its `command`.
5. **Push.** `PushBase`: `git push --porcelain origin <merge>:refs/heads/<base>`, with `GIT_TERMINAL_PROMPT=0`. Never `--force`, never `--no-verify`. The commit pushed is the commit that was checked, and a plain push is accepted only as a fast-forward of the base it was merged on, so main never holds an untested tree.
6. **Owner's checkout.** `FastForwardBase(repo, base, merge)`, with `Land`'s rules:
   - **Checked out, clean** (tracked files, no optional locks) **and still on the base:** `merge --ff-only --no-autostash <merge>`.
   - **Dirty:** left alone, and recorded as "N lands behind" (`rev-list --count --first-parent local..merge`).
   - **Holds commits origin lacks:** left alone, and recorded as diverged, with the count. Those commits are never pushed.
   - **Checked out nowhere:** the ref is moved with a compare-and-swap `update-ref`, only as a fast-forward.
   - **Being rebased or bisected:** left alone, with that reason.
   - `Land` calls the same function.
7. **Branch.** `DeleteRemoteBranch`: `git push --porcelain --force-with-lease=refs/heads/<branch>:<commit> origin :refs/heads/<branch>`. The branch is deleted only while it's still at the landed commit. If push-on-commit has since pushed more, the lease fails, and the branch is kept, with the reason recorded. The session's local branch is never touched.

### Restart
Every action's result is saved before the next one starts, and the next snapshot finds where things stand:
- **A merge in flight** is redone; the sync discards what was half done.
- **Check jobs** survive a restart (the job queue adopts them), and the entry has their IDs. A submit whose reply was lost is answered by its key.
- **A push in flight:** if origin's main is at or past the merge, the entry is `landed`; otherwise the push runs again.

### Requests and CLI
| Command | What it does |
|---|---|
| `loom land-queue on` / `off` `[-w ws]` | Sets the switch |
| `loom land-queue add <commit> --branch <b> [--key KEY-N] [--pr <ref>] [--packet <file>]` | Adds an entry. It's refused while the switch is off, or when the branch is the base. A commit that already has a queued, active, stopped or landed entry gets that entry back, so a retry of the add is safe. A cancelled entry's commit gets a new one. |
| `list` and `show <id>` `[--json]` | The queue and one entry |
| `retry <id>` | A `conflict` or `failed` entry goes back to `queued`, at the front |
| `cancel <id>` | A queued entry is cancelled at once; the active one by rule 6 |
| `status` | The switch, config and fetch errors, the active entry and why the queue waits |
| `check [file]` | Validates a `loom-land.json` with loom's parser. By default it checks the working tree's file. |

### Notices
A loom notice is raised:
- when an entry stops, with the reason;
- when one lands, with the merge's short SHA and whether your checkout is behind or diverged;
- when the queue starts waiting on a bad checks file or a bad queue file, once per change.

### Rules for the CLAUDE.md files, each enforced by a test
- `landq`:
  - `Decide` does no I/O;
  - nothing is pushed unless every selected check's last run passed on that exact merge commit;
  - the checks file is read only from origin's main;
  - any fault in it invalidates the whole file.
- `session/git`:
  - only `PushBase` pushes the base branch, and only the land queue calls it;
  - pushes are never forced and never `--no-verify`;
  - `DeleteRemoteBranch` always takes the lease;
  - `FastForwardBase` keeps `Land`'s rules, and `Land` calls it.

### Docs
- `USAGE.md`: a "Land queue" section covering the switch, the file, the CLI, what a land does, and the files under `.loom/`.
- `docs/ARCHITECTURE.md`: the subsystem's paragraph, and rows for `loom-land.json`, `land-queue.json`, `land-checkout/` and `land-checks/`.
- `docs/specs/land-queue.md`: the file's reference, as `docs/specs/watch.md` is for the watcher.
- `landq/CLAUDE.md` and `README.md`, and the new rules in `session/git/CLAUDE.md`.

## Answers for ADEVT-1312
- **The file's name and schema:** as above. The switch is `loom land-queue on`.
- **Which paths count as code:** Weaver's call. `paths_ignore: ["docs/**", "**/*.md"]` mirrors `ci.yml`.
- **`mem` is required on every check.** The values are ADEVT-1312's. Only E2E's comes from decision 9 (`mem` 4, `locks: ["weaver-e2e"]`).
- **A docs-only land running `lint-docs`:** Weaver's call. The schema supports it.
- **How a bad edit is caught:** a land that leaves an invalid `loom-land.json` fails (rule 12), and `loom land-queue check` validates the file before then.

## Left to the builder
- The glob matcher: write a small one, or vendor one.
- The tick's exact cadence, and the early poll after a delivery.
- The `mem` values in loom's file, and `script/land-lint.sh` and `script/land-web.sh`, mirroring CI.
- The retention bounds, and the bound on `notes`.
- How to split the work into stories (Plan).

## Still to check, on loom's host
- Whether loom's checkout has a `.git/hooks/post-merge`. If it does, it also runs in `land-checkout/` once per land.
- Whether the daemon's environment has every tool loom's checks need: go, golangci-lint, pnpm and Chrome for webshot, Python and Node for flow, and make and Docker for Weaver's checks.
- Disk room for one checkout per check: five for Weaver.
