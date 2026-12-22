# The land queue

The land queue is a part of the loom daemon that lands a queued commit on origin's base branch. For each entry, one at a time per repository, it merges the commit onto the latest origin base in a checkout of its own, runs the repository's checks on that merge, pushes the merge if they all pass, fast-forwards your checkout and deletes the branch from origin. It never works in your checkout and never lands a red merge. A repository configures it with a tracked file, `loom-land.json`. This page is the reference for the file and for what a land does. [`USAGE.md`](../../USAGE.md) has the commands, [`docs/ARCHITECTURE.md`](../ARCHITECTURE.md) says where the queue sits in the daemon, and [`docs/superpowers/specs/2026-12-15-land-queue-design.md`](../superpowers/specs/2026-12-15-land-queue-design.md) is the design it was built from (where the two differ, this page describes the code).

## Switching it on

Nothing runs until you switch it on for a workspace:

```
loom land-queue on [-w <workspace>]       # default: the current repository's workspace
loom land-queue off [-w <workspace>]
loom land-queue status [-w <workspace>] [--json]
```

The switch is stored in the workspace's own config (`<repo>/.loom/config.json`, the `land_queue` field; absent means off). The queue runs for every served workspace that is switched on, whether or not a client has the workspace open. `off` stops the queue: entries stay where they are, a check job that is running carries on, and the entry picks its job up again when the switch goes back on. Adding an entry is refused while the switch is off. The queue also needs a valid `loom-land.json` on origin's base branch, or it waits.

`status` prints the switch, the queue file's fault if it has one, the base branch, the active entry, why the queue waits and the entry counts by state. It shows one reason at a time: the last tick's wait reason if it had one, else the failed fetch of origin's base, else the checks file's fault. `--json` prints the whole view, entries included (packets left out; each entry's `packet_size` stays).

## `loom-land.json`

The file is tracked at the repository root and is always read with `git show` at the SHA of origin's base that the tick fetched (and, for one validity check only, at the merge commit: see "What a land does", step 3), never from a working tree or from the branch being landed. A branch that edits the file changes nothing about its own land.

```json
{
  "version": 1,
  "checks": [
    { "name": "race",
      "command": ["bash", "script/land-race.sh"],
      "mem": 3, "timeout": "45m",
      "failure_pattern": "^\\s*--- FAIL: (\\S+)" },
    { "name": "lint", "command": ["bash", "script/land-lint.sh"], "mem": 2 },
    { "name": "docs", "command": ["env", "CGO_ENABLED=0", "go", "test", "./tools/claudemd/"], "mem": 2 },
    { "name": "web", "command": ["bash", "script/land-web.sh"], "mem": 4,
      "when": { "paths": ["internal/web/ui/**", "internal/web/dist/**", "tools/webshot/**"] } },
    { "name": "flow", "command": ["bash", "flow/lib/test.sh"], "mem": 2,
      "when": { "paths": ["flow/**"] } }
  ]
}
```

That is loom's own file. Its `mem` values are each check's measured peak in GB, rounded up, plus 1, except `web`'s: that is the design's value (4), kept because webshot could not run on the host the others were measured on, so its measured run reached only the pnpm steps. Validate a file with `loom land-queue check [file]`, which uses the queue's own parser and, with no file, reads the repository's.

| Key | Required | Meaning and bounds |
|---|---|---|
| `version` | yes | Must be `1`. |
| `checks` | yes | 1 to 20 checks, each with a unique `name`. |
| `checks[].name` | yes | 1 to 32 characters of `a-z`, `0-9` and `-`. |
| `checks[].command` | yes | The argv, program first: 1 to 32 strings, the first non-empty, none holding a NUL. It runs in the check's own checkout, with no shell unless the command names one. |
| `checks[].mem` | yes | The job's memory claim in whole GB, 1 to 64. Required because a command with no job history gets loom's 6 GB default, which can wait for ever on a small host. |
| `checks[].cpus` | no | The CPU claim, 1 to 256. Default: the work queue's own sizing. |
| `checks[].locks` | no | Up to 8 named locks held while the check runs, each 1 to 64 characters with no control character. Jobs naming one lock take turns. |
| `checks[].timeout` | no | How long the job may run (running time, not queued time), a Go duration string, 1 minute to 4 hours. Default `"60m"`. |
| `checks[].when` | no | Which lands run the check (below). Omitted: every land. |
| `checks[].failure_pattern` | no | An RE2 regular expression with exactly one capture group, the test name. It names the tests that failed first when a retry passes. |

Durations are Go duration strings (`"45m"`). The file is read strictly: an unknown key, a missing required key, a value out of bounds, a bad regular expression, anything after the JSON object, or a file over 64 KiB invalidates the whole file, with an error naming the key (`checks[2].mem: …`). The queue then waits and says so; no entry stops for it.

**`when`** holds exactly one of two keys, each 1 to 64 globs:

- `{"paths": [globs]}` runs the check when any changed path matches a glob.
- `{"paths_ignore": [globs]}` runs the check unless every changed path matches a glob.

A land with no changed path (an empty diff) runs only the checks that have no `when`: a `paths` check and a `paths_ignore` check both stay out. The **changed paths** are `git diff --name-only <base> <merge>`, where `<base>` is origin's base as fetched and `<merge>` is the merge commit. A glob is relative to the repository root and written with `/`. `*` matches any run of characters within one path segment. A segment of `**` matches zero or more whole segments, except at the end of a glob, where it matches one or more: `flow/**` is everything under `flow/` and not `flow` itself. There is no `?`, character class or escape; every other character matches itself. A glob is 1 to 256 bytes, does not start with `/`, has no empty segment (`flow/` and `a//b` are refused: write `flow/**`), no `.` or `..` segment, and no `**` that is not a whole segment (`a**` is refused). Each of these could never match a changed path, so a `paths` check holding one would never run. `paths_ignore: ["docs/**", "**/*.md"]` is the usual way to skip a check for a docs-only land.

A land whose changes select no check goes straight to the push, and records "no checks selected".

## What a land does

The queue lands one entry at a time. For the next entry (the lowest-order queued one) it does these in order, each step's result saved before the next starts:

1. **Fetch.** `git fetch origin <base>`. The fetched SHA is the land's base, and the checks file is read at it.
2. **Merge.** It fetches the entry's branch (so a commit whose session was killed is still reachable) and requires the commit to exist. It then syncs `.loom/land-checkout/`, a detached worktree, to the base (which discards a merge a crash left half done) and runs `git merge --no-ff` of the commit there, with `GIT_EDITOR=:` and no terminal prompt, never `--no-verify`. The message is `[KEY-N] Merge branch '<branch>'` (without the `[KEY-N] ` when the entry has no key) and a paragraph of trailers, `Landed-by: loom land queue` and, when the entry has a pull request, `Pull-request: <ref>`. The author is the git identity git resolves on loom's host; with none, the merge fails and git's message says why. A commit already on origin's base is `landed` ("already on main"), with no push.
3. **Select and run the checks.** First, when the land changes `loom-land.json`, the merge's copy must exist and parse, or the entry stops as `failed`. It reads `loom-land.json` at the base SHA (it keeps each selected check whole on the entry, so a later edit never changes a land in flight), picks the checks whose `when` fits the changed paths, syncs each selected check's own detached checkout, `.loom/land-checks/<name>/`, to the merge commit, and submits each check as a job in the host's work queue. A check's checkout is kept between lands, so untracked files such as `node_modules` stay. A checkout is synced only while no job runs in it. The checks run in parallel, each with its `mem`, `cpus` and `locks` as its claim and the description `land <KEY-N or branch>: <check>`. A job has no owner session and gets the daemon's environment (less its `LOOM_DAEMON_CHILD`), so a check that needs a dev shell names it in its `command`.
4. **Retry once.** A check whose first run fails is run again, in the same checkout. Its first run's last 200 log lines and the test names `failure_pattern` finds in them (at most 20) are kept on the entry. A check that passes on its retry is recorded as passed with both runs (their job IDs), and the entry keeps the names of the tests that failed first; with no pattern, or one that matches nothing, there are none to name. A check that fails twice stops the entry. A check past its `timeout` is cancelled, and that counts as a failed run.
5. **Push.** When every selected check's last run passed on this exact merge commit, `git push origin <merge>:refs/heads/<base>` with `GIT_TERMINAL_PROMPT=0`. The push is plain: never `--force`, never `--no-verify`, and git accepts it only as a fast-forward of the base the merge was made on, so the base never holds an untested tree. A push rejected because origin's base moved sends the entry back to step 2 on the new base.
6. **Your checkout.** The local base branch is moved to the merge, with the rules of `Land` (the session land): it is fast-forwarded only when it is checked out, clean (tracked files) and still on the base; left alone with the count of lands behind when it has uncommitted changes; left alone as diverged, with the count, when it holds commits origin lacks (those are never pushed); left alone with the reason when it is being rebased, bisected or has been switched away; and, when checked out nowhere, its ref is moved with a compare-and-swap that fails unless it is a fast-forward.
7. **The branch.** `git push --force-with-lease=refs/heads/<branch>:<commit> origin :refs/heads/<branch>` deletes the branch from origin only while it is still at the landed commit. If push-on-commit has pushed more since, the lease fails and the branch is kept, with the reason recorded. The session's local branch is never touched.

If origin's base moves while the checks run, the checks are cancelled and the entry merges again on the new base, at most 5 times (`restarts`) before it stops as failed. Origin's base is fetched before a merge and before a push, and at most once a minute while checks run.

Two things the queue never does: it never pushes the merge unless every selected check passed on it, and it never reads `loom-land.json` from your working tree.

## The states of an entry

| State | Meaning |
|---|---|
| `queued` | Waiting in line, ordered by `order` (the add order, or the front after a retry). |
| `merging` | Step 2 is running. |
| `checking` | The merge exists; the checks are being selected, run and retried. |
| `pushing` | The push is running. |
| `landed` | The merge is on origin's base. The entry stays active until the owner's checkout and the branch results are recorded, and finished after. |
| `conflict` | The merge conflicted. `stop_reason` is "the merge conflicted", and the detail names the conflicted paths. |
| `failed` | A stop, with the reason (below). |
| `cancelled` | Cancelled. An end. |

`conflict` and `failed` are stops, not ends: the entry waits, out of the line, until it is retried or cancelled, and later entries land past it. A finished entry (`landed` with both after-steps recorded, or `cancelled`) is kept for 14 days and at most 200 are kept. An entry's `notes` are a log of at most 50 lines, newest kept.

Each entry also records: its `id`; `commit` (the full SHA) and `branch`; `key`, `pull_request`, `packet` (opaque JSON up to 256 KiB, kept for the merge agent and left out of the views) and `owner` (opaque, stored and not yet enforced); its `base` and `merge` SHAs and `restarts`; its `checks` (each with its runs: job ID, merge, state, exit code, why; the first run's `first_tail` and `failed_tests`) and `skipped` checks; the `stop_reason` and `stop_detail`; `owner_checkout` (`fast_forwarded`, `ref_moved`, `up_to_date`, `behind` N lands, `diverged` N commits, `busy` with the reason, `no_local_branch` or `error`) and `branch_result` (deleted, or kept with the reason).

A stop's reasons: "the merge conflicted" (conflict); "the merge was refused" with the hook's or git's output (a `pre-merge-commit` or `commit-msg` hook refused it, or the commit could not be found); "check `<name>` failed twice"; "origin's main kept moving" (5 restarts); "the push was refused" with git's output (a hook or permissions); "the land leaves loom-land.json invalid" (the merge's own copy of the file does not parse, which keeps a bad edit off the base); and "`<action>` failed three times" (below).

## Stops, retry and cancel

- `loom land-queue retry <id>` puts a `conflict` or `failed` entry back to `queued`, at the front of the line, with its base, merge, checks and counts cleared: it starts again from the base as it is.
- `loom land-queue cancel <id>` cancels a queued, `conflict` or `failed` entry at once. For the `merging`, `checking` or `pushing` entry it asks the queue to stop: the entry's check jobs are cancelled and it becomes `cancelled` on the next tick, or when its action returns. That cancel waits while the switch is off, the fetch of origin's main fails or `loom-land.json` on origin's main is invalid. A `pushing` entry is cancelled only on a tick whose fetch found its merge not on origin's main; one whose push reached origin is `landed` instead, since its merge is on main whatever was asked.
- `loom land-queue add <commit> --branch <b>` takes the commit's full 40-character SHA. A commit that already has an entry in any state but `cancelled` gets that entry back, so repeating an add is safe; a cancelled entry's commit gets a new one. An add is refused when the switch is off, the branch is the base branch or not a valid branch name, the key is not `KEY-N` (`^[A-Z][A-Z0-9]*-[0-9]+$`), the pull request reference holds a control character (a newline would add trailers to the merge's message), or the packet is not valid JSON or is over 256 KiB.
- **Errors.** A timeout or other error on an action is retried on the next tick (15 seconds later). Three in a row stop the entry as `failed`, with the last error. An after-step (your checkout, the branch) that fails three times is not retried for ever: the entry stays `landed` and its `owner_checkout` or `branch_result` carries the error.
- A job that has been lost (its record gone before the queue saw its end) counts as a failed run, never a pass.

## The owner's checkout

The queue pushes a merge your checkout does not have, so afterwards it brings your local base branch up, as `Land` does for a session, and says what it did. When it can not fast-forward, nothing is lost and nothing is pushed from your side: a dirty checkout is "N lands behind" (`rev-list --count --first-parent local..merge`), a checkout holding commits origin lacks is "diverged by N commits", and a branch checked out where a rebase or bisect is running, or switched away since the listing, is left with that reason. A file of yours, untracked or ignored, at a path the merge tracks is never overwritten: git refuses and names it, and the entry's `owner_checkout` carries that error once the tries are used up. The land's notice says which.

## What is under `.loom/`

| Path | What |
|---|---|
| `land-queue.json` | The queue: versioned, written atomically by the daemon's model only. A file that does not load, or that a newer loom wrote, is left alone, and the queue stops for that workspace with the reason in `status`. |
| `land-checkout/` | The merge's detached worktree. Outside `worktrees/`, so orphan discovery never walks it. |
| `land-checks/<name>/` | One detached worktree per check, kept between lands. |

`loom-land.json` itself is tracked at the repository root, not under `.loom/`.

## When something fails

- **A failed fetch of origin's base:** no merge and no push that tick; `status` names the error and the queue waits. A landed entry's after-steps still run.
- **A missing or invalid `loom-land.json` on origin's base:** the queue waits, `status` names the fault, and no entry stops. A land whose merge leaves the file invalid fails instead of reaching the base ("What a land does", step 3).
- **A queue file that does not load:** the queue is stopped for the workspace, the file is left as it is, and `status` shows `Queue file: …`.
- **A daemon restart loses nothing.** A merge in flight is redone (the sync discards what was half done). Check jobs survive a restart and the entry has their IDs. A push whose result was never saved is found by comparing the merge with origin's base: at or past the merge, the entry is `landed`; otherwise the push runs again.
- **Notices.** A loom notice is raised when an entry stops (with the reason), when one lands (with the merge's short SHA and whether your checkout is behind or diverged), and when the queue starts waiting on a fault, once for each change of the fault.

## What it calls

Every call runs off the daemon's main loop. Git calls have timeouts (8 seconds for local reads, 30 seconds for network calls, 5 minutes for a merge or fast-forward).

| Call | When |
|---|---|
| `git fetch origin <base>` | before a merge or a push, and at most once a minute while checks run; never for an empty queue |
| `git show <sha>:loom-land.json` | each tick that fetches, at the fetched SHA; again at the entry's base to select checks, and at the merge commit when a land changes the file |
| `git fetch origin <branch>`, `git cat-file -e <commit>` | the merge |
| `git merge --no-ff`, `git merge --abort` | the merge in `land-checkout/` |
| `git diff --name-only <base> <merge>` | selecting checks |
| the work queue's submit, for each check | one job per selected check and attempt |
| `git push origin <merge>:refs/heads/<base>` | the push (`session/git.PushBase`, the only push of a base branch) |
| `git merge --ff-only --no-overwrite-ignore`, or `git update-ref` | your checkout |
| `git push --force-with-lease=… origin :refs/heads/<branch>` | the branch's deletion |

The poll runs every 15 seconds for each workspace that is switched on, and an action's delivery asks for another at once.
