# Remote job workers

**Status:** design approved by the owner, 2026-11-28.

## Goal

Run the work queue's build jobs on machines other than the daemon's host, so a heavy gate (prader-rs's takes 40–68 min on a loaded fresco and peaks at 12–16.5 GB) stops competing with the agents for the host's memory.
A worker is a `loom worker` process on another machine that dials out to the daemon, takes jobs one after another, and reports each job's log and exit code back into the queue as if it had run locally.
This epic launches workers in Claude Code cloud sessions through a Claude routine; the launcher is an interface, and a Fly Machines launcher is a later epic.

Out of scope: agent sessions on workers (jobs only), agent jobs (`KindAgent`) and flow run jobs (`KindRun`) going remote, Windows and macOS workers, and any launcher other than the Claude routine.

## Evidence

Two spikes ran prader-rs's test gate off-host.

- **Claude Code cloud, 2026-11-28** (scripts in the owner's `/tmp/claude-cloud-spike/`, results on prader-rs branch `spike/cloud-gate-results-2`).
  - The VM: 4 vCPU, 15 GiB, no swap, 59 GB free disk, root, Postgres 16.15.
  - The run: CI's nextest job, cold, `CARGO_BUILD_JOBS=3`, no sccache. The build took 1139 s and peaked at 7.0 GB; the tests took 822 s and peaked at 3.0 GB; about 33 min in all.
  - 18,711 of 18,715 tests passed. Three of the four failures came from running as root (the tests rely on chmod), and one from Postgres 16 (it needs 17's `transaction_timeout`).
  - Setup took 20 s. A `setsid nohup` process outlived the tool's time limits by over 30 min.
  - A private git dependency resolves only when its repository is attached to the session; attaching it mid-run needed the owner's approval.
  - `claude --cloud` needs a TTY and can't choose an Anthropic-hosted environment, and `-p … --cloud <id>` returns no reply.
- **Fly.io, 2026-11-27** (its spec was lost with its branch; facts from the owner's notes). On a performance-8x with 16 GB, a warm Nix store and a warm `target/` on one volume, the full `verify-affected.sh` gate passed in 1221 s.

What the design takes from them: 4 cores and 16 GB carry the gate; a warm `target/` is most of the speed; the Nix devshell, running as non-root, removes the environment failures; every remote run needs a hard cap.

## Decisions

| Question | Decision |
|---|---|
| Which jobs go remote | A workspace opts in; every build job (kind `""`) submitted from it is then remote-eligible. `loom job submit --local` keeps one local; `--remote` asks for a worker even when the workspace hasn't opted in. Agent and run jobs are never eligible. |
| When | Only when a worker takes the job within `remote_wait`; otherwise it runs locally and says so. |
| Who starts workers | Loom, on demand, through a launcher. The first launcher fires a Claude routine. |
| Worker lifetime | A worker takes jobs one after another and leaves after an idle timeout or at a maximum age. |
| Source | The daemon ships it over the tunnel: a git bundle of the job's commit, incremental against the heads the worker holds, plus the uncommitted diff and untracked files. Nothing is pushed to GitHub. |
| Environment | The worker installs Nix and direnv and runs the job's argv under `direnv exec <folder>` when direnv is installed and the checkout has an `.envrc`, otherwise unchanged, so a bare `cargo …` gets the repo's own devshell (the owner, 2026-11-28: agents submit bare `cargo nextest …`, which resolves locally only through the submitter's devshell `PATH`). |
| Wire | Worker routes on the web layer: bearer-token auth, one WebSocket per worker for control, logs and results, and HTTP GET for bulk downloads. |

## Components

### Daemon side

- **Placement** (`sched`: `Record`, `Submit`). A build job's placement is local, remote-eligible, or running on worker *W*.
  - `submitJob` sets it from the workspace's opt-in and the `--local`/`--remote` flags.
  - The workspace opt-in, with the workspace's `remote_env` and `remote_secret_patterns` lists, lives in `remote.json` (see Mechanics and limits), keyed by the workspace's canonical path, and is set with `loom workspace remote <name> on|off`. It is not in `workspaces.json`: the registry round-trips through typed structs with no catch-all (`config/workspace.go`), so an older build rewriting it would drop the fields.
- **Worker registry** (`core/worker*.go`, owned by the model). For each worker:
  - its ID and launcher;
  - its state: joining, bootstrapping, idle, busy or draining;
  - its current job and attempt;
  - its build;
  - the repo heads it holds;
  - its session URL;
  - its age and when it was last seen.

  Enrollment tokens and worker credentials are stored hashed in `remote.json`, as `core/web_store.go` stores phone tokens in `web.json`, so a launch and a running worker survive a daemon restart.
- **Launchers** (new package `remote/`). `Launcher.Launch(ctx, Enrollment) (sessionURL string, err error)`.
  - The first implementation is `claudeRoutine`: `POST https://api.anthropic.com/v1/claude_code/routines/<id>/fire` with the beta header `experimental-cc-routine-2026-04-01`. The body's `text` carries the daemon's configured origin and the enrollment token, and nothing else.
  - Config, from part 2: the launchers (each with a kind, `routine_id`, `token_file`, a file of mode 0600 holding the routine's API token, which is never logged, and `max_workers`, default 1) and `remote_wait` (default 10m). Part 2 settles which file holds them. Part 1 fixes the worker timings as constants (see Mechanics and limits); part 2 may make them settings.
- **Worker routes** (`internal/web/worker*.go`, all under `/api/v1/worker/`):
  - `POST join`: an enrollment token for a worker credential.
  - `GET connect`: the WebSocket control channel.
  - `GET jobs/{job}/source?attempt=N`: the bundle and the patch.
  - `GET binary`: the daemon's own executable.

  These routes accept only `Authorization: Bearer`, and they skip the browser Origin check. The browser routes refuse a bearer token, and the worker routes refuse the cookie. `binary` accepts an unspent enrollment token as well as a credential. The routes go in `Layer.routes()`, with the generated `api.fields`, `docs/specs/web-api.md` and `gen.ts` refreshed by `go generate ./internal/web`.
- **New `Core` methods** back the routes, so the model stays the one owner of the queue. They're added through `core/iface.go` and `go generate ./core/rpc`, per `docs/claude/adding-a-core-method.md`.

### The worker (`loom worker`, new package `worker/`, Linux only)

- **Bootstrap**, on first start. It installs Nix (with flakes) and direnv if they're missing, creates the unprivileged user `loomjob`, and runs `direnv allow` in each checkout. `--no-bootstrap` skips this, for tests and for machines already set up.
- **Join** with the enrollment token, then hold the control channel open.
- **Each offer:**
  1. Update the repo's persistent checkout (`~/loom-work/<repo key>`) from the bundle: `git checkout --force --detach <commit>`, `git reset --hard`, `git clean -fd` (never `-x`, so ignored files such as `target/` stay warm), then apply the patch and the untracked files. Every git command here runs as `loomjob`, never as root.
  2. Map the job's folder to the same path relative to the job's worktree top.
  3. Run the argv as `loomjob`, in its own process group: under `direnv exec <folder>` when direnv is installed and the checkout has an `.envrc`, otherwise unchanged. The environment is the allowlisted one plus the worker's own; parallelism hints come from the worker's `nproc`, added where the offer carries none, as `sched.Hints` keeps a job's own value locally.
  4. Stream output as numbered chunks, saving them to disk until the daemon acknowledges them.
  5. Report the exit code, peak RSS, CPU-seconds and wall time.
- **Leave** after `idle_timeout` with no offer, at `max_age`, on low disk, or when the daemon says its build is stale. It finishes the current job first.

The worker process stays root, to bootstrap and to hold its credential; jobs run as `loomjob`, which can't read the credential.

### The routine

The owner creates it once in claude.ai, on the "Prader" environment, with every repository its jobs need attached (prader-rs and magnetite).
`loom worker routine-prompt` prints its fixed prompt: download `<origin>/api/v1/worker/binary` with the token from the fire text, run `loom worker --join <token>` detached, and keep the session open, polling in the background, until the worker exits.
Loom needs this binary to be static; `flake.nix` sets `CGO_ENABLED = "0"`, and part 1 checks it on the release build.

## A job's path

1. **Submit.** `submitJob` runs as today and also records the placement. No snapshot is taken yet: like a local start, a remote job runs the tree as it is when it's dispatched.
2. **Admission.** Each pass offers remote-eligible jobs to idle workers first, in queue order. `--after` holds still apply. Named locks are honoured across local and remote alike.
3. **Launch.** If no worker is idle, no launch is in flight and the launcher is under `max_workers`, the daemon mints a single-use enrollment token (10-minute life) and calls the launcher. The job waits up to `remote_wait`, then joins local admission as normal; its notice says `ran locally: no worker took it within 10m (claude-routine)`. A worker that joins later takes the next eligible job.
4. **Offer and snapshot.** An idle worker gets an offer carrying:
   - the job's ID and attempt;
   - the argv;
   - the folder, relative to the repo root;
   - the allowlisted environment;
   - the commit.

   When the worker accepts, the job is *running on W*, and the daemon snapshots `HEAD`, the uncommitted diff and the untracked files that aren't ignored.
5. **Run.** Chunks are appended to the job's own `output.log`, so `ReadJobLog`, the TUI, the phone and `[loom] job N` notices need no change.
6. **Exit.** The daemon writes `exit.json` as the shim does, and the notice adds `on worker W (claude-routine)`.
7. **Chains.** A dependent of a job that ran on W prefers W, since it may need what that job built: when W goes idle, it is offered its own prerequisites' dependents before any other job. If W is gone, the dependent runs wherever it can. A dependent of a job that ran locally runs locally, with the note `its prerequisite ran locally`, since the snapshot never ships the ignored build output it may need (the owner, 2026-11-28).

## Failures

| Failure | Handling |
|---|---|
| The launch call fails (an HTTP error, or the cap is hit) | Waiting jobs fall back to local at once, with the reason. The launcher backs off for 10 min, or for its `Retry-After`. |
| No worker within `remote_wait` | The job runs locally. The enrollment token expires, and a late join with it is refused. |
| Bootstrap fails | The worker reports the reason and exits. The launcher is marked unhealthy, and waiting jobs fall back to local. |
| The tunnel drops | The worker keeps running and saves its output. It reconnects with its credential and resumes from the last acknowledged chunk. Grace period: 3 min. |
| A worker is lost mid-job | Past the grace period, the job is requeued locally as the next attempt, under the queue's rule: not `--no-requeue`, and `Requeues < MaxRequeues`. Otherwise it ends `Lost` with the reason. |
| A stale result | Refused. Results are accepted only for the job's current attempt. |
| The daemon restarts | Remote jobs persist as *running on W*. They are never probed as local PIDs; they wait out the grace period for their worker to reconnect, then are treated as lost. |
| Cancel | Sent over the channel. The worker sends SIGTERM to the process group, then SIGKILL, with the local grace. An unreachable worker's job is marked cancelled after the grace period. |
| A job runs too long | The worker enforces `job_cap`. The daemon treats a job as lost at `job_cap` plus the grace period. |
| Snapshot or bundle fails | The job runs locally, with the reason. |
| The worker runs low on disk | The job fails with its own error. The worker reports the low disk, drains and leaves. |
| The daemon is upgraded | A worker on the older build gets no new offers. It finishes its job and exits. |

## Security

- **Enrollment tokens:** single-use, a 10-minute life, belong to one launch, stored hashed. A wrong token is refused and logged and voids nothing: a token is 32 random bytes, so a lockout would guard nothing and would let anyone who reaches the open join route void the owner's pending token (the owner, 2026-11-28). They're the only secret in the fire text, which the Claude transcript keeps.
- **A worker credential** belongs to one worker and is revoked when that worker leaves or reaches `max_age`. It can:
  - fetch the source of a job currently offered to that worker, checked against the attempt;
  - send that job's chunks and its exit;
  - keep its own channel alive.

  Nothing else: no sessions, no other jobs, no submitting jobs or controlling the queue, no browser route. Its worst case is reading the source of the jobs it's offered and reporting fake results for them; every notice names where a job ran.
- **Environment:** an allowlist, not the submitter's environment. It holds `CARGO_*`, `RUST*`, `NEXTEST_*` and `TERM`, the workspace's `remote_env` list, and any `--env NAME` given at submit. Everything else (`LOOM_*`, `ANTHROPIC_*`, `GH_TOKEN`, `SSH_AUTH_SOCK`, …) is left out by construction. The prefixes leave out names that carry a host path or tool: those ending `_HOME`, `_DIR`, `_PATH`, `_WRAPPER`, `_LINKER` or `_RUNNER`, and `RUSTC`, `RUSTDOC`, `CARGO`, `CARGO_BUILD_RUSTC`, `CARGO_BUILD_RUSTDOC` and `RUSTUP_TOOLCHAIN`, which would point a worker at fresco's paths and tools (`CARGO_HOME`, `CARGO_TARGET_DIR`, `RUSTUP_HOME`, `RUSTC_WRAPPER=sccache`). A `remote_env` or `--env` name still passes one of them by name (the owner, 2026-11-28). They also leave out Cargo's credentials and its other host settings, names ending `_TOKEN` or `_ROOT` and names starting `CARGO_REGISTRY_`, `CARGO_REGISTRIES_` or `CARGO_HTTP_` (a proxy URL may carry a password), so a registry token never ships (settled while drafting part 1, 2026-11-28, from "left out by construction").
- **Source:** only opted-in workspaces, and `--remote` jobs, are shipped. This holds when the job is dispatched, not only at submit: a job made remote-eligible by its workspace's opt-in (not by `--remote`) whose workspace no longer has remote jobs on, or is no longer registered, runs locally, with the note `its workspace no longer has remote jobs on` (settled during part 1's run, 2026-11-29). If an untracked file in the snapshot matches a secret pattern, the job runs locally and says why. The patterns are `.env*`, `*.pem`, `*.key`, `id_*` and `credentials*`, plus the workspace's `remote_secret_patterns`.

## Sizing, learning and visibility

- **Claims:** a remote job claims nothing on the host while it's remote, as `sched.Unclaimed` jobs do: no caps, grants, borrowing, ladder, freezing or scope there. A job that falls back to local is sized at local admission as today. A worker runs one job at a time.
- **Learning:** beliefs have no host key today (they are keyed by signature alone). Part 1 records nothing from a remote run: `recordRun` skips it, so fresco's beliefs stay fresco's. Part 3 adds the `worker:<launcher>` store for remote runs; the advisor agent and exploration ignore them.
- **Visibility:**
  - In the work view and on the phone, a remote job shows `on W` where a local job shows its claim, and a waiting one shows `waiting for worker (claude-routine, 3m of 10m)`.
  - `loom worker list`, and a workers row in the work view, show each worker's state, launcher, age, current job and session URL.
  - Every notice says where its job ran, and why, when it fell back to local.

## Testing

The repo's rules hold: fixtures go through the production path, both sides of every guard are pinned, and no test touches the real `~/.loom`, the daemon or the shared tmux server.

| Layer | Tests |
|---|---|
| `sched` | Placement: an opted-in workspace's build job, `--local`, `--remote`, and agent and run jobs never. Admission: offered to an idle worker or left for local, `remote_wait` expiring, locks held across local and remote, and a dependent's affinity to its prerequisite's worker. |
| `core` | Enrollment tokens: single use and expiry, and a wrong token voiding nothing. The attempt check: a stale result refused and the current one accepted. A restart with a remote job running: no PID probe, the grace period, then requeue or `Lost`. Cancel, with the worker reachable and unreachable. The env allowlist: a secret variable absent from the offer and an allowlisted one present. A secret-pattern file sends the job local, and an ordinary untracked file ships. |
| `internal/web` | A bearer token refused on browser routes, the cookie refused on worker routes, and the Origin check skipped only on worker routes. The generated files are fresh. |
| `remote/` | The routine launcher against `httptest`: the request's shape and beta header, backoff on 429 and `Retry-After`, and the token absent from every log. |
| `worker/` | A real git repo in a temp dir: the checkout update keeps ignored `target/`, and the patch and untracked files apply. Streaming resumes from the acknowledged chunk. Cancel kills the process group. `job_cap` holds. |
| In-process end to end | The model and the web layer on `httptest`, with a real `worker` started by a fake launcher. `sh -c 'echo hi; exit 3'` in a temp repo yields the expected `output.log` and `exit.json`. A second run kills the worker mid-job. |
| `e2e` (`-tags e2e`) | A real daemon on isolated dirs and `loom worker --no-bootstrap` as a subprocess on localhost. |
| Acceptance (owner, manual) | The real routine on Prader: a cold prader-rs gate, a warm one, a cancel and a tunnel drop. |

The daemon side keeps `GOOS=windows CGO_ENABLED=0 go build ./...` passing; `worker/` builds only on Linux.

## Mechanics and limits

Settled for part 1. A number here is a constant in part 1.

**Files.**
- `<globalDir>/remote.json`, mode 0600, written only by the model through `config.AtomicWriteFile`. It holds a `version` (1), the workspaces' settings keyed by canonical path (`remote_jobs`, `remote_env`, `secret_patterns`), the pending enrollments and the workers (each as a SHA-256 of its token, never the token). A newer version is refused and left untouched, as `web.json`'s is: remote placement then refuses with `remote.json is from a newer loom` and every job runs locally. A file left alone for any other reason (a value that fails validation) is treated the same way, failing closed since its secret patterns are unknown: every build job runs locally, with the warning `remote.json is left alone: <why>; running locally` (settled during part 1's run, 2026-11-29). A file that fails to parse is quarantined by the config rule.
- A remote job's snapshot is written to `<job dir>/source/<attempt>/`, one directory per attempt so a requeued attempt never writes over files an earlier one is still writing or serving: `head.bundle` (absent when the worker already holds the commit) and `changes.patch`.

**Snapshot.** Taken from the job's checkout when the job is dispatched:
1. List the untracked files that aren't ignored (`git ls-files --others --exclude-standard -z`). If one matches a secret pattern (by base name, `path.Match`), the job runs locally. The check runs again over every file the temp index of step 3 adds relative to `HEAD` before the patch is written, so a staged new file, or one created after the listing, is checked too.
2. Bundle `HEAD` against the commit the worker holds for the repo: `git bundle create head.bundle HEAD ^<have>`. If the worker already holds `HEAD`, or `HEAD` is an ancestor of the commit it holds (`git merge-base --is-ancestor`), no bundle; if the repo doesn't know the commit it holds, a full bundle of `HEAD`.
3. Before anything is hashed, add up the sizes of the untracked files step 1 listed and of the modified tracked files; past the patch cap the job runs locally. Then patch the uncommitted and untracked changes through a temporary index under `source/<attempt>/` (`GIT_INDEX_FILE`, seeded with a copy of the checkout's index, which keeps its stat data, or with `git read-tree HEAD` when it has none, then `git add -A` and `git diff --cached --binary HEAD`). The checkout's own index is only read, never written or refreshed (sizes come from `git diff-index`, never porcelain `git diff`), and the bundle's `HEAD` must be the commit the snapshot resolved.

(Step 1's second check, steps 2 and 3's extra cases, the per-attempt directory, and the worker checkouts' repo key, step order and job user below were settled while drafting part 1, 2026-11-28.)

All git calls go through `internalexec.GitCommand`. The snapshot runs as a background job with a 5-minute timeout. A bundle over 2 GiB, a patch over 256 MiB or a timeout sends the job local, with the reason.

**Worker checkouts.** `<work dir>/<repo key>`, where the repo key is the repo root's base name, a dash, and the first 8 hex digits of the SHA-256 of its canonical path. The repo root is the main worktree's top (the parent of `FindRepo`'s common dir), so every session worktree of one repo shares one worker checkout and its warm `target/`; the offer's folder is relative to the job's own worktree top. The worker keeps `refs/loom/last` at the last commit it ran, so `git gc` keeps it, and reports it in its hello as the commit it holds. Applying a snapshot runs, in order, every git command as the job user (a root git in a checkout `loomjob` can write would run `loomjob`'s `.git/config`):
1. `git fetch <bundle> HEAD`, when there's a bundle;
2. `git checkout --force --detach <commit>` (the last job's patch and build leave tracked files dirty);
3. `git reset --hard`;
4. `git clean -fd`;
5. `git apply --binary changes.patch`, when the patch isn't empty;
6. `git update-ref refs/loom/last <commit>`;
7. `direnv allow`.

**Dispatch.** Each admission pass, before local admission:
- A remote-eligible job that is queued and ready, and not blocked by a lock, goes to an idle worker in queue order. A dependent goes first to the worker its prerequisite ran on, when that worker is idle.
- With no idle worker, the job's placement becomes local, its note reads `no worker was idle`, and local admission takes it in the same pass.

A picked job is set running on the worker with its attempt unchanged, the snapshot is taken, and then the offer is sent. The worker answers `accepted` at once, then `started` when the process starts, or `refused` with a reason. A job not accepted within 30 s, or refused before `started`, goes back to queued as local, with the reason, without counting a requeue. Preparing (downloads, checkout, `direnv allow`) is capped at 15 min by the worker, which refuses the job past it.

**The connection.**
- One WebSocket per worker, JSON text frames of at most 1 MiB, each a `wire.Frame`.
- Pings every 20 s, with 10 s to answer, as the terminal does. The worker's first frame is its hello, within 10 s.
- A second connection from the same worker replaces the first. At most 8 workers are connected at once.
- Log chunks carry at most 256 KiB of output at a byte offset. The daemon appends a chunk at the offset it expects and acknowledges the new length, ignores bytes it already holds, and refuses a gap.
- The worker spools output to disk (at most 1 GiB a job; past that it kills the job, with the error `the log spool is full`) and resends from the last acknowledgement after a reconnect.
- Reconnects back off from 1 s, doubling to 30 s.

**Orders to a worker** (offer, cancel, drain) are events the model publishes to the web layer's connection only. Each is idempotent, keyed by job and attempt. On every connect the model answers with the worker's current assignment, so an order lost while it was disconnected is sent again.

**Timings.**

| Constant | Value |
|---|---|
| Grace before a disconnected worker is lost | 3 min |
| A remote job's cap | 90 min (the daemon's deadline: cap plus grace) |
| Worker idle timeout | 15 min |
| Worker maximum age | 4 h (its credential expires with it; no offer goes to a worker with less than the whole path of its life left (the snapshot's timeout, the accept wait, the prepare cap, the job cap and the grace period), so its last job ends in time: the owner, 2026-11-28) |
| Cancel escalation (SIGTERM to SIGKILL) | 10 s |
| Low disk (drain at idle) | under 5 GiB free on the work dir's filesystem |

**Tokens.**
- Enrollment tokens and credentials are 32 random bytes, base64url.
- At most 4 enrollments are pending at once, and each lives 10 minutes.
- A wrong token is refused (401) and voids nothing; there is no lockout (the owner, 2026-11-28).
- At most 8 workers are enrolled at once. A worker disconnected past the grace period is revoked, since it kills its job and exits at that point, so a worker killed without a word doesn't hold a slot for 4 h (settled while drafting part 1, 2026-11-28).
- `loom worker enroll` refuses while the web layer has no origin configured, since the worker needs it.

**Bounds on input.**
- At most 64 `remote_env` names, each a valid environment-variable name.
- At most 64 secret patterns, each at most 256 bytes and valid for `filepath.Match`.
- `--env` takes names, never values.

**The binary.**
- `GET /api/v1/worker/binary` serves `/proc/self/exe`, the running build even if the file on disk has been replaced.
- A daemon not on Linux answers 501.
- A join whose `arch` (GOOS/GOARCH) differs from the daemon's is refused (`this daemon serves linux/amd64 workers`).

**Bootstrap** (the worker as root, unless `--no-bootstrap`, which runs jobs as the invoking user with no installs):
1. Create the user `loomjob`.
2. Create `/nix` owned by it.
3. Install Nix single-user as `loomjob` from `https://nixos.org/nix/install` (`--no-daemon`), with `nix-command flakes` enabled in its `nix.conf`.
4. Install direnv with `nix profile install nixpkgs#direnv`.

Steps already done are skipped. The whole bootstrap has a 20-minute cap. The worker joins and connects before it bootstraps, since its enrollment token lives 10 minutes and the bootstrap up to 20: it sends its hello, then `state` bootstrapping, and takes no offer until it sends `state` idle (settled while drafting part 1, 2026-11-28). A failure is reported to the daemon as `bootstrap failed: <reason>`, its `leaving` reason, and the worker exits 1. Without root and without `--no-bootstrap`, the worker refuses to start: `run as root, or pass --no-bootstrap`.

**A job's environment on the worker:**
- the base: `HOME`, `USER`, `LOGNAME` and `SHELL` of the job user, a `PATH` with the Nix profile first, `LANG=C.UTF-8` and `TMPDIR`;
- then the allowlisted entries from the offer;
- then loom's parallelism hints for the worker's own CPU count, where the offer carries none of them (a submitter's own `RUST_TEST_THREADS=1` is kept, as it is locally).

It's built explicitly, never from the worker's environment.

**Not in part 1:**
- launchers and `remote_wait` (part 2);
- `on W` and fallback lines in notices, `loom worker list` and the work-view rows (part 3; part 1 records the reason in the job's `RemoteNote`);
- pausing a remote job, which `stepJobControls` refuses with `a job on a worker can't be paused`.

**Downgrade.** `jobs.json` keeps its version. An older build drops the new fields from it and treats a running remote job, which has no `run.lock`, as lost: the job ends, nothing is reported as passing, and the old build never touches `remote.json`.

## Delivery

An epic of 3 parts, each a plan merged to main before the next part is designed.

1. **Part 1: the worker protocol, launched by hand.**
   - Placement and the workspace opt-in.
   - The worker registry, enrollment tokens and credentials.
   - The worker routes and their `Core` methods.
   - The env allowlist and secret-file check, the snapshot and the incremental bundle.
   - Every failure path above except the launcher's.
   - `loom worker --join` with the Nix bootstrap.
   - `loom worker enroll`, which prints a single-use token for a worker the owner starts by hand.
   - With no launcher yet, a remote-eligible job goes to an idle connected worker, and otherwise runs locally at once, with no wait.
2. **Part 2: the Claude routine launcher.**
   - The `Launcher` interface and `claudeRoutine`.
   - `remote_wait` and the fall back to local.
   - `max_workers`, backoff and unhealthy launchers.
   - `loom worker routine-prompt`.
3. **Part 3: visibility and learning.**
   - `loom worker list`.
   - The work-view and phone rows.
   - The `on W` and fallback lines in notices.
   - The `worker:<launcher>` host key for learned claims.
