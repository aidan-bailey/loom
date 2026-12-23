# Feedback batch 2: commands that touch your repositories

Epic ADEVT-1894, batch 2: ADEVT-1900, 1901, 1902 and 1903. Status: approved 2026-12-22, with the three choices as written.

## Why

| Item | Today | Who it hurts |
|---|---|---|
| 1900 | killing a session deletes its uncommitted files, and the commits only its branch holds, without a word | anyone who kills a session too early |
| 1901 | nothing in loom lands a session on the local base branch except a route no screen calls, so agents merge by hand in the main checkout | anyone who asks an agent to "merge it" |
| 1902 | in a fork, the issue watcher reads, comments on and closes issues and PRs of `upstream`, because `gh` prefers that remote | fork owners, and the upstream project |
| 1903 | on a loom that is too old, the triage skill reads a failed scan as a hit or as clean | whoever triages feedback |

## Goals

- A kill never deletes work that isn't kept somewhere, and says where it is.
- Landing a session is one command, with the checks the integration route already has.
- The watcher and its sessions act on origin's repository or not at all.

## Non-goals

- `loom reset` stays as it is: it says that work is lost and needs `--force`.
- Ignored files (`.env`, `target/`) aren't kept by a kill. The notice says so.
- No restore command and no list of killed work in the TUI or the phone: git's own commands do it, and USAGE.md gives them.
- No button that lands a session in the TUI or the web app.
- PR badges and the issue picker stay on gh's default repository. They only read, and a fork's PRs live upstream.
- `loom feedback <unknown>` still exits 0 with help, as every parent command does. That is a change to all of them, for another day.
- The finishing-a-development-branch skill keeps its raw git merge: `flow/superpowers` takes only mechanical changes. The session context tells agents to use the command instead.

## Constraints

- `session/CLAUDE.md`, `internal/cli/CLAUDE.md`, `core/CLAUDE.md` and `app/CLAUDE.md` have 0 to 71 bytes left. New rules go in `session/git/CLAUDE.md` and `docs/claude/issue-watcher.md`.
- No `rpc.Protocol` bump: new fields are optional.
- `git.FastForwardBase` stays the one way a base branch moves, shared by the web route and the land queue.
- The classic web app's text stays as it is until cutover.

## ADEVT-1900: a kill keeps the work

**What is kept.** After the agent and its terminal shell are closed, and before anything is deleted, `Instance.Kill` puts the work under a private ref, `refs/loom/killed/<branch>-<UTC time>`:

| The worktree | What the kill does |
|---|---|
| clean, and nothing would be lost with it | as today, no notice |
| clean, with commits nothing else holds | keeps those commits under the ref |
| uncommitted changes | keeps a snapshot of staged, unstaged and untracked files, whose first parent is HEAD |
| the snapshot fails or would be incomplete | **leaves the worktree and the branch**, and says why |
| git times out, a path can't be read, or git rejects a tree whose own files say it is a worktree of this repository (`linkedWorktreeOf`) | **leaves the worktree and the branch**, and says why |
| gone from disk, or a directory git truly disowns | as today, after keeping the commits |

**Which commits.** Two can be lost: the worktree's HEAD, and the tip of the session's branch when the kill deletes that branch. They differ after a detached HEAD, a stopped rebase, or an agent that switched branches. Each is checked against every other branch, remote branch, tag and killed ref, and gets a ref of its own when none holds it; a snapshot already covers HEAD. A branch the session didn't create (checked out at its start, or recovered from an orphan) survives the kill, so its tip needs none. When git can't answer the check, the commit is kept.

The kill succeeds in every row. Its notice starts with the ref, because the TUI cuts the line: `kept x's uncommitted work as refs/loom/killed/dev-x-20261222T170000Z (ignored files are not kept)`. The CLI and the web app show the restore command too:

    git worktree add --detach <path> <ref>^1 && git -C <path> stash apply --index <ref>

It leaves the current checkout alone, where `git stash branch` would switch it, and works when the branch still exists or a new session has taken its name. Kept commits are restored with `git branch <new name> <ref>`. The daemon logs each ref with its SHA, so an integration caller whose request timed out can still find it.

**The snapshot** has a stash commit's shape but is built by hand, since git's own `stash create` fails on some trees:

- A scratch index seeded from the real one with its modification time kept, as `remote/snapshot.go` does. A new time can hide a same-size edit.
- The index side is the real index's tree, or HEAD's when a merge conflict is open. `add -A --sparse`, one five-minute deadline, a fixed identity.
- `status` always runs with `--untracked-files=normal --ignore-submodules=none`: a user's own setting can make a dirty tree read as clean. `probeWorktreeDirty`, which decides whether a leftover tree is auto-deleted at load, gets the same flags.
- One retry when a file vanishes under it, since the session's queued jobs may still be stopping.

**Incomplete** means something nested in the tree holds work the snapshot can't. Checked on a clean tree too:

- **Submodules and embedded repositories** (every gitlink, committed or new, and every embedded repository git doesn't ignore): each must be clean, with its HEAD, its local branches and any stash on a remote branch or tag of its own. A submodule that was never initialised is complete.
- **Other worktrees of this repository** registered under this one, ignored directories included (`.claude/worktrees/…`): each must be clean, and one on a detached HEAD must hold no commit that nothing else holds.

Repositories inside other ignored directories (`node_modules`, `target`) aren't looked at. They go with the rest of the ignored files.

**A limit of 1 GiB** of changed files, above which the tree is left on disk. A snapshot writes the files into the repository for as long as it is kept.

**Kept for 30 days.** A kill that keeps something also deletes killed refs older than that, by the time in their name, and logs each.

**A left tree** comes back as a Recoverable row the next time its workspace loads. Today that load deletes any leftover tree that reads clean, and several of these do (a submodule with unpushed commits, a tree git was too slow to answer for). So the kill leaves a marker beside the tree, as the title is kept, and a marked tree is always offered for review, never deleted by itself. The marker goes with the tree. Killing that row again leaves it again, so the notice names `git worktree remove --force <path>`. The rest of the kill is skipped for it: Claude's files aren't archived and its instructions stay, since a recovered session reads them. If the agent's tmux session couldn't be closed, the kill fails as today, but now deletes nothing.

**An older build's paused stash** moves to the same kind of ref before its entry is dropped, if it is still in the list.

**Names.** Slashes in the branch become dashes, long names are cut, and a second kill in the same second gets a suffix. A retried kill reuses its ref.

**Other ways.** *The stash list:* found by habit, but any `git stash pop` in another worktree takes the entry into the wrong tree, and entries can only be removed by position. *Leaving every dirty tree on disk:* no copy is made, but trees pile up and keep their branch busy. *Refusing to kill a dirty session:* safest, but the watcher and the phone kill sessions with nobody there to clean up. The private ref's costs: `git push --mirror` sends it, `git log --all` shows it, and it needs the notice or USAGE.md to be found.

> **Decided by the owner (1):** a kill keeps commits that nothing else holds, as well as uncommitted files. The cost is a notice after, for example, a squash merge.

## ADEVT-1901: `loom session land <title>`

`loom session land <title> [--head <sha>] [--id N]` fast-forwards this machine's copy of the workspace's base branch to the session's branch, through the `Core.Land` the integration API already uses. It pushes nothing. The worktree must be clean and the branch must contain the base.

| Case | Says | Exit |
|---|---|---|
| landed | `Landed "alpha" on main at <sha> in ws-a (nothing was pushed)` | 0 |
| already there | `"alpha" is already on main in ws-a; nothing changed` | 0 |
| refused | the daemon's own reason | 1 |
| a missing or short `--head` | what to pass | 2 |

- **An agent may land a session, its own included, when the user asks.** Inside loom, `--head` with the full SHA is required, so that only the commit it tested can land. Inside loom means any of the variables `loom flow approve` checks, or a `loom_*` or `claudesquad_*` tmux session around the process: Aider, Codex and a Claude without loom's mod get no variable. A tmux that doesn't answer counts as inside. The help and the session context say to note the SHA when testing and pass it as it is: `--head "$(git rev-parse HEAD)"` would name whatever is newest.
- It is refused in a flow agent, a flow engine and a command the daemon runs, where nobody asked. Flow's git guard refuses it to developer subagents, as it does `git push`.
- It isn't in the launch's allow rules, so Claude's permission mode still asks.
- `loom session list --json` gains `head`, so that a session can name another's commit.
- With an older daemon that may ignore `--head`, the command refuses and sends nothing.
- Where the land queue is on, one line says that local main now holds commits origin lacks.
- The daemon logs each landing. Today nothing records that the base branch moved.
- `commit or push them first` becomes `commit them first`: loom's push no longer commits.

**A bug in every landing today:** a file your main checkout ignores (a local `.env`) is overwritten without a word when the branch tracks that path. `FastForwardBase` will pass `--no-overwrite-ignore`, so git refuses and names the file. This covers the web route and the land queue as well.

**Other ways.** *Refusing inside loom, as `loom flow approve` does:* agents would fall back to raw git in the main checkout, which skips every check. *Documentation only:* no screen can land a session, so there is nothing to point at.

> **Decided by the owner (2):** an agent may land a session when the user asks, with the exact commit named.

## ADEVT-1902: the watcher acts on origin

**Every poll** asks gh which repository it would use, and compares it with origin's owner and name, ignoring case, and with its host when origin is an http(s) URL. When they differ it asks gh about origin's name too, since a renamed repository answers with its new name and isn't a fault.

- **They match:** every gh command the watcher runs about a repository names it with `-R`. The one that asks who is logged in names the host instead.
- **They don't, or gh can't say:** the watcher decides nothing that round. `loom watch status` shows the fault and its fix: `gh repo set-default origin`, run in the repository. It clears by itself at the next poll.

The check protects the sessions too: they run plain `gh issue view` and `gh pr create`, which follow the same default. `-R` protects the watcher if the default changes between the check and a write.

**Moving to another repository.** The watcher knows issues by number alone, so after the switch upstream's issue 12 would count as origin's, and a session for it could be killed. So `watch.json` records the repository. When it differs, the watcher stops and names the sessions still open for the old one. Once none is left, it sets the old memory aside as a file of its own and starts afresh. A rename only updates the name.

**An installation from before this change** has memory and perhaps sessions, but no recorded repository, and adopting origin for them is the very fault above. So:

- While gh's default isn't origin, the watcher records what gh answers now, since that is where its memory came from. It is the only thing it writes in that state.
- Otherwise the first poll that matches records origin. If the repository has another GitHub remote, and there is memory or an open watcher session, it stops first and names them: it can't tell which repository they belong to. `loom watch on` then confirms origin.

**Also:**

- `loom watch status` and a dry run print the repository.
- The nudge for a changed issue gives its URL, not only its number.
- An error no longer quotes origin's URL, which can hold a token. A name with an `@` in it is refused.
- The hook still gets `owner/name`.

Not covered: a `GH_REPO` variable in the daemon's environment doesn't move the watcher, but could move a session's own gh.

**Other ways.** *Parse origin and pass `-R`, no check:* the watcher would be right and its sessions still wrong, and loom would need its own rules for ssh aliases and Enterprise hosts, which gh has. *The check alone:* it trusts the default not to change before a write. *A warning:* see below.

> **Decided by the owner (3):** the watcher stops when gh's default isn't origin. In a fork kept on upstream on purpose, `set-default` also moves the PR badges, the issue picker and the owner's own `gh pr create` to origin.

## ADEVT-1903: the triage skill checks loom first

`SKILL.md` gains a first step that stops before anything is drafted:

- `loom feedback scan --help` must show a repeatable `--thread`, and `loom feedback publish --help` must show `--through`. The text is matched, not the exit code, because an unknown subcommand prints help and exits 0.
- `loom feedback list` must work. If it says the daemon is older than this loom, the owner decides whether to go on.
- Exit 1 from the scan counts as a hit only with `line:column` output.
- The repository comes from origin, never from gh's default: the fault of 1902 in the skill.

**Thread 50** (the scan flagged the workspace's own name) doesn't reproduce. A test pins that both spellings of a linked workspace path are its own. No code changes.

## Tests

Each new test must fail without its change, and each guard is pinned on both sides.

- **1900:** one test for each row of the table. Untracked files under `status.showUntrackedFiles=no`; staged then edited; a same-size edit in the index's own tick; an open merge conflict; a sparse checkout; a nested repository with and without commits, already committed or not; a dirty submodule; a dirty nested worktree, and a clean one on a detached HEAD; HEAD on another commit than the branch; a branch the session didn't create; a tree git rejects, with and without its own files vouching for it; a timed-out git; a failed close; the size limit; two kills in one second; a retried kill; a branch name of 240 characters. A left tree that reads clean is Recoverable at the next load and isn't auto-deleted; one with no marker still is. The older stash moves, and an unlisted one doesn't. Expiry deletes only old killed refs. The restore command, run as printed, gives the files and commits back.
- **1901:** lands; already there; each refusal leaves the base where it was; a moved branch; a title's prefix; each launch variable; a loom tmux session with no variable; a short SHA; an older daemon; an interrupt during a slow hook; the ignored file, through the command, the route and the queue.
- **1902:** every gh command about a repository ends in `-R`, and an empty repository reaches none; match, mismatch, rename, case, host, ssh alias, no origin; a token in the URL appears in no error; a repository change with and without open sessions; memory and sessions from before this change, with one remote, with two, and after a mismatch. The e2e stub learns `gh repo view`.
- **1903:** both directions of the linked path. The skill's text has no test.

The gate is batch 1's, plus the end-to-end suite, since kills, landings and the watcher change. Four of its tests already fail on main and are compared by name.

## Order

1902, then 1903, which leans on the same rule; 1900; then 1901, which edits some of the same files as 1900. Each item has its own commits under its own ID.

## Left to the builder

Names and signatures, the exact wording beyond the texts quoted here, where the snapshot's helpers live, and the docs that follow: USAGE.md, `docs/specs/watch.md`, `docs/claude/kill-and-pause.md`, `docs/claude/issue-watcher.md`, the package READMEs, the kill prompts in the TUI, CLI and web app, and the session context's fragments.
