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
| Environment | The worker installs Nix and direnv and runs the job's argv unchanged, so `direnv exec . …` gets the repo's own devshell. |
| Wire | Worker routes on the web layer: bearer-token auth, one WebSocket per worker for control, logs and results, and HTTP GET for bulk downloads. |

## Components

### Daemon side

- **Placement** (`sched`: `Record`, `Submit`). A build job's placement is local, remote-eligible, or running on worker *W*.
  - `submitJob` sets it from the workspace's opt-in and the `--local`/`--remote` flags.
  - The workspace opt-in is a `remote_jobs` field on the workspace's entry in `workspaces.json`, set with `loom workspace remote <name> on|off`. The same entry holds the workspace's `remote_env` and `remote_secret_patterns` lists (see Security). Part 1's recon confirms that an older build rewriting the file keeps these fields; if one would drop them, the settings move to a file that build leaves alone.
- **Worker registry** (`core/worker*.go`, owned by the model). For each worker:
  - its ID and launcher;
  - its state: joining, bootstrapping, idle, busy or draining;
  - its current job and attempt;
  - its build;
  - the repo heads it holds;
  - its session URL;
  - its age and when it was last seen.

  Enrollment tokens and worker credentials are stored hashed, as `core/web_store.go` stores phone tokens, so a launch and a running worker survive a daemon restart.
- **Launchers** (new package `remote/`). `Launcher.Launch(ctx, Enrollment) (sessionURL string, err error)`.
  - The first implementation is `claudeRoutine`: `POST https://api.anthropic.com/v1/claude_code/routines/<id>/fire` with the beta header `experimental-cc-routine-2026-04-01`. The body's `text` carries the daemon's configured origin and the enrollment token, and nothing else.
  - Config (`config.json`): `remote.launchers`, a list. Each entry has a kind, `routine_id`, `token_file` (a file of mode 0600 holding the routine's API token, which is never logged) and `max_workers` (default 1). Also `remote.remote_wait` (default 10m), `remote.idle_timeout` (default 15m), `remote.max_age` (default 4h) and `remote.job_cap` (default 90m).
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
  1. Update the repo's persistent checkout (`~/loom-work/<repo key>`) from the bundle: `git checkout --detach <commit>`, `git reset --hard`, `git clean -fd` (never `-x`, so ignored files such as `target/` stay warm), then apply the patch and the untracked files.
  2. Map the job's folder to the same path relative to the repo root.
  3. Run the argv unchanged, as `loomjob`, in its own process group. The environment is the allowlisted one plus the worker's own; parallelism hints come from the worker's `nproc`.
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
7. **Chains.** A dependent of a job that ran on W prefers W, since it may need what that job built: when W goes idle, it is offered its own prerequisites' dependents before any other job. If W is gone, the dependent runs wherever it can.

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

- **Enrollment tokens:** single-use, a 10-minute life, belong to one launch, stored hashed, and wrong attempts count toward a lockout, as pairing codes do. They're the only secret in the fire text, which the Claude transcript keeps.
- **A worker credential** belongs to one worker and is revoked when that worker leaves or reaches `max_age`. It can:
  - fetch the source of a job currently offered to that worker, checked against the attempt;
  - send that job's chunks and its exit;
  - keep its own channel alive.

  Nothing else: no sessions, no other jobs, no submitting jobs or controlling the queue, no browser route. Its worst case is reading the source of the jobs it's offered and reporting fake results for them; every notice names where a job ran.
- **Environment:** an allowlist, not the submitter's environment. It holds `CARGO_*`, `RUST*`, `NEXTEST_*` and `TERM`, the workspace's `remote_env` list, and any `--env NAME` given at submit. Everything else (`LOOM_*`, `ANTHROPIC_*`, `GH_TOKEN`, `SSH_AUTH_SOCK`, …) is left out by construction.
- **Source:** only opted-in workspaces, and `--remote` jobs, are shipped. If an untracked file in the snapshot matches a secret pattern, the job runs locally and says why. The patterns are `.env*`, `*.pem`, `*.key`, `id_*` and `credentials*`, plus the workspace's `remote_secret_patterns`.

## Sizing, learning and visibility

- **Claims:** a remote job claims nothing on the host while it's remote, as `sched.Unclaimed` jobs do: no caps, grants, borrowing, ladder, freezing or scope there. A job that falls back to local is sized at local admission as today. A worker runs one job at a time.
- **Learning:** a remote run's measurements are recorded under the host key `worker:<launcher>`, never in the host's own beliefs. The advisor agent and exploration ignore them.
- **Visibility:**
  - In the work view and on the phone, a remote job shows `on W` where a local job shows its claim, and a waiting one shows `waiting for worker (claude-routine, 3m of 10m)`.
  - `loom worker list`, and a workers row in the work view, show each worker's state, launcher, age, current job and session URL.
  - Every notice says where its job ran, and why, when it fell back to local.

## Testing

The repo's rules hold: fixtures go through the production path, both sides of every guard are pinned, and no test touches the real `~/.loom`, the daemon or the shared tmux server.

| Layer | Tests |
|---|---|
| `sched` | Placement: an opted-in workspace's build job, `--local`, `--remote`, and agent and run jobs never. Admission: offered to an idle worker or left for local, `remote_wait` expiring, locks held across local and remote, and a dependent's affinity to its prerequisite's worker. |
| `core` | Enrollment tokens: single use, expiry and lockout. The attempt check: a stale result refused and the current one accepted. A restart with a remote job running: no PID probe, the grace period, then requeue or `Lost`. Cancel, with the worker reachable and unreachable. The env allowlist: a secret variable absent from the offer and an allowlisted one present. A secret-pattern file sends the job local, and an ordinary untracked file ships. |
| `internal/web` | A bearer token refused on browser routes, the cookie refused on worker routes, and the Origin check skipped only on worker routes. The generated files are fresh. |
| `remote/` | The routine launcher against `httptest`: the request's shape and beta header, backoff on 429 and `Retry-After`, and the token absent from every log. |
| `worker/` | A real git repo in a temp dir: the checkout update keeps ignored `target/`, and the patch and untracked files apply. Streaming resumes from the acknowledged chunk. Cancel kills the process group. `job_cap` holds. |
| In-process end to end | The model and the web layer on `httptest`, with a real `worker` started by a fake launcher. `sh -c 'echo hi; exit 3'` in a temp repo yields the expected `output.log` and `exit.json`. A second run kills the worker mid-job. |
| `e2e` (`-tags e2e`) | A real daemon on isolated dirs and `loom worker --no-bootstrap` as a subprocess on localhost. |
| Acceptance (owner, manual) | The real routine on Prader: a cold prader-rs gate, a warm one, a cancel and a tunnel drop. |

The daemon side keeps `GOOS=windows CGO_ENABLED=0 go build ./...` passing; `worker/` builds only on Linux.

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
