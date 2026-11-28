# Remote job workers, part 1: the worker protocol, launched by hand — Implementation Plan

> **For agentic workers:** this plan runs supervised: `/flow:draft` writes the stories from this skeleton, then `/flow:run` runs them story by story. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a `loom worker` on another Linux machine, started by hand with a token from `loom worker enroll`, dial out to the daemon over the web layer's tunnel, take the queue's remote-eligible build jobs one after another, run them in the repo's own devshell, and report each job's log and exit code back into the queue as if it had run locally. Nothing launches workers yet; an eligible job with no idle worker runs locally at once.

**Architecture:**
- **`sched`:** gains a job's placement, its worker and its note, plus a pure `PickRemote` that pairs queued jobs with idle workers.
- **`remote`:** a new package holding the wire frames (`remote/wire`), the env allowlist, the secret-file check, and the git snapshot that both the daemon takes and the worker applies.
- **The model:**
  - keeps the workspaces' remote settings, enrollments and workers in `remote.json`;
  - resolves placement at submit;
  - keeps its local machinery (supervision passes, ladder, holds, borrowing, controls, beliefs) off remote jobs;
  - dispatches to idle workers before local admission;
  - settles workers' reports and failures through new `Core` requests, sending its orders to workers as an event the web layer alone receives.
- **The web layer:** gains bearer-authenticated worker routes (join, binary, source) and one WebSocket per worker.
- **`worker`:** a new Linux-only package that bootstraps Nix and direnv, applies snapshots, runs jobs as `loomjob` in their own process groups, spools and streams output, and reconnects.

**Tech Stack:** Go (testify, `github.com/coder/websocket` v1.8.15, already vendored; git through `internalexec.GitCommand`); Nix single-user and direnv on the worker.

**Spec:** `docs/superpowers/specs/2026-11-28-remote-job-workers-design.md`

**Part:** 1 of 3

**Budget:** draft $98; run $50 (estimate 2026-11-28)

## File structure

`sched/`:
- `job.go` (changed: the new `Record` and `Submit` fields, `Remote`, the placement constants, `Validate`'s new refusals).
- `remote.go` (new: `RemotePick`, `PickRemote`).
- `files.go` (changed: the exported `WriteExit`).
- `*_test.go` beside each.

`remote/` (new package):
- `wire/wire.go` (new: the frames and the join bodies) and `wire/wire_test.go`.
- `env.go` (new: `Env`, `SecretFile`, `ValidPattern`, `DefaultSecretPatterns`, `RepoKey`) and `env_test.go`.
- `snapshot.go` (new: `Snapshot`, `TakeSnapshot`, `ApplySnapshot`, `HeldCommit`, the bounds, the errors) and `snapshot_test.go`.
- `CLAUDE.md` and `README.md` (new; `CLAUDE.md` covers `remote/wire` too).

The model (`core/`):
- `remote_store.go` (new: `remote.json`, its load, save and adopt) and `remote_store_test.go`.
- `worker_enroll.go` (new: enrollments, credentials, the `WebHost` methods, `EnrollWorker`) and `worker_enroll_test.go`.
- `remote_placement.go` (new: the workspace settings' requests, placement at submit) and `remote_placement_test.go`.
- `worker_dispatch.go` (new: the registry, dispatch, the snapshot job, offers, reports, chunks, exits) and `worker_dispatch_test.go`.
- `worker_tend.go` (new: grace, loss, caps, cancels, restarts, drains, expiry) and `worker_tend_test.go`.
- Changed:
  - `iface.go` and `loop_core.go` (the new methods and their forwarders);
  - `web_host.go` (the `WebHost` methods);
  - `events.go` and `events_json.go` (the `Reply` fields, the `WorkerOrder` event);
  - `queue.go`, `queue_ops.go`, `queue_admit.go`, `queue_watch.go`, `queue_ladder.go`, `queue_holds.go`, `queue_greedy.go`, `queue_control.go`, `queue_borrow.go` and `queue_beliefs.go` (placement, dispatch hooks, and the local machinery skipping remote jobs);
  - each one's test.
- `core/rpc/methods_gen.go` and `docs/specs/protocol.md` (regenerated, never edited).

The web layer (`internal/web/`):
- `worker_routes.go` (new: join, binary and source; `workerAuthed`) and `worker_routes_test.go`.
- `worker_conn.go` (new: one worker's connection) and `worker_conn_test.go`.
- `workers.go` (new: the connection set, orders from the event stream) and `workers_test.go`.
- Changed: `routes.go` (the spec's worker kind, the entries, `registerRoutes`), `server.go` (the guard's exemption), `web.go` (the part's start and stop), `routes_test.go` and `web_test.go` (the guard's tests).
- `api.fields`, `ui/src/api/gen.ts` and `docs/specs/web-api.md` (regenerated); `internal/web/dist/` (rebuilt if the generated client changes).

`worker/` (new package, Linux only):
- `worker.go` (new: `Options`, `ErrUnsupported`; all platforms).
- `run_linux.go` (new: `Run`, the connection loop).
- `job_linux.go` (new: one job's prepare, run, spool and cancel).
- `bootstrap_linux.go` (new: Nix, direnv, `loomjob`).
- `run_other.go` (new: `Run` returning `ErrUnsupported`).
- Tests beside each `_linux.go` file; `CLAUDE.md` and `README.md` (new).

The CLI:
- `internal/cli/worker.go` (new: `loom worker`, `loom worker enroll`) and `internal/cli/worker_test.go`.
- `internal/cli/job.go` (changed: `--local`, `--remote`, `--env`) and `internal/cli/workspace.go` (changed: `loom workspace remote`), with their tests.
- `main.go` (changed: registers `cli.WorkerCmd`).
- `session/loom_context_shared.md` (changed: the new job flags).

Elsewhere:
- `core/worker_e2e_test.go` (new: the in-process end to end).
- `e2e/worker_test.go` (new).
- The docs: `USAGE.md`, `docs/ARCHITECTURE.md`, `docs/specs/workspaces.md`, `docs/claude/remote-workers.md` (new) and `docs/claude/INDEX.md`, plus the `CLAUDE.md` and `README.md` files of `core`, `sched`, `internal/web` and `internal/cli`.

## Names contract

Every name one story defines and another uses. A story may add names of its own; a name another story needs and this section lacks goes back to the manager.

**Placement (Story 1)**, in `sched/`:

- `const PlaceLocal = "local"` and `const PlaceRemote = "remote"` (Story 1), in `sched/job.go`.
- `Record` gains, after `Key` (Story 1):
  - `Placement string` tagged `json:"placement,omitempty"`: `""` for local, or `PlaceRemote` for remote-eligible (waiting, or running on `Worker`).
  - `Worker string` tagged `json:"worker,omitempty"`: the worker running the job, or the one that ran it.
  - `RemoteNote string` tagged `json:"remote_note,omitempty"`: why a remote-eligible job ran locally.
  - `RemoteEnv []string` tagged `json:"remote_env,omitempty"`: the environment names its offer passes on, beyond the allowlist's prefixes.
- `Submit` gains `Placement string` tagged `json:"placement,omitempty"` (`""`, `PlaceLocal` or `PlaceRemote`) and `RemoteEnv []string` tagged `json:"remote_env,omitempty"` (Story 1).
- `const MaxRemoteEnv = 64` (Story 1).
- `func (r Record) Remote() bool` (Story 1): true when `r.Worker != ""` and `r.State == Running`, a job a worker holds now.
- `Submit.Validate` refuses (Story 1):
  - a placement other than the three, with `placement must be local or remote`;
  - `PlaceRemote` on an agent or run job, with `an agent or run job can't run on a worker`;
  - more than `MaxRemoteEnv` names, with `at most 64 --env names`;
  - a name that isn't a valid environment-variable name, with `--env takes a variable's name, not NAME=VALUE`.
- `requeueJob` keeps `Placement`, `RemoteNote` and `RemoteEnv` and resets `Worker` (Story 1), in `core/queue_ladder.go`, with `core/queue_ladder_test.go`'s field lists updated.
- `type RemotePick struct { Job JobID; Worker string }` (Story 1), in `sched/remote.go`.
- `func PickRemote(jobs []Record, idle []string) (picks []RemotePick, local []JobID)` (Story 1). It's pure. In `byOrder` it takes each `Queued` job with `Placement == PlaceRemote` that `LockBlock` doesn't block, honouring locks already taken by earlier picks. It gives each such job an idle worker: first the worker its `After` prerequisite ran on (`Record.Worker`), when that worker is idle, and otherwise the first idle worker left. When no idle worker is left, the job goes in `local` instead. `idle` is the worker IDs in the order to use them.
- `func WriteExit(jobDir string, e Exit) error` (Story 1), in `sched/files.go`: writes `exit.json` atomically, as the shim does.

**The remote package (Stories 2 and 3)**, in `remote/`:

- In `remote/wire/wire.go` (Story 2), dependency-free:
  - `const MaxFrame = 1 << 20` and `const MaxChunk = 256 << 10`.
  - The frame types, `const` strings: `TypeHello = "hello"`, `TypeState = "state"`, `TypeAccepted = "accepted"`, `TypeStarted = "started"`, `TypeRefused = "refused"`, `TypeChunk = "chunk"`, `TypeExit = "exit"`, `TypeLeaving = "leaving"` (from the worker), and `TypeWelcome = "welcome"`, `TypeOffer = "offer"`, `TypeAck = "ack"`, `TypeCancel = "cancel"`, `TypeDrain = "drain"` (from the daemon).
  - `type Frame struct` (Story 2), with `Type string` tagged `json:"type"` and one pointer field a type, each tagged `json:"<type>,omitempty"`:
    - `Hello *Hello`, `State *State`, `Accepted *JobRef`, `Started *JobRef`, `Refused *Refused`, `Chunk *Chunk`, `Exit *Exit`, `Leaving *Reason`;
    - `Welcome *Welcome`, `Offer *Offer`, `Ack *Ack`, `Cancel *JobRef`, `Drain *Reason`.
  - `type Hello struct` (Story 2):
    - `Build string`, `Arch string`, `CPUs int`, `MemBytes int64`, `DiskFreeBytes int64`;
    - `Heads []RepoHead`, tagged `heads,omitempty`;
    - `Held *Held`, tagged `held,omitempty`.
  - `type RepoHead struct { Repo string; Commit string }` (Story 2): a repo key and the commit the worker holds for it.
  - `type Held struct { Job int64; Attempt int; Offset int64; Done *Exit }` (Story 2): the job the worker runs or still has output for; `Offset` is the bytes of output it has spooled, and `Done` is the job's exit once it has ended.
  - `type State struct { State string; Reason string }` (Story 2), `State` one of `const StateBootstrapping = "bootstrapping"`, `StateIdle = "idle"`, `StateDraining = "draining"`.
  - `type JobRef struct { Job int64; Attempt int }` (Story 2).
  - `type Refused struct { Job int64; Attempt int; Reason string }` (Story 2).
  - `type Chunk struct { Job int64; Attempt int; Offset int64; Data []byte }` (Story 2): `Data` is base64 in JSON.
  - `type Exit struct { Job int64; Attempt int; Code int; Signal string; MaxRSSKB int64; CPUSeconds float64; WallSeconds float64; Error string }` (Story 2).
  - `type Reason struct { Reason string }` (Story 2).
  - `type Welcome struct { Worker string; IdleTimeoutSecs int; MaxAgeSecs int; JobCapSecs int }` (Story 2).
  - `type Offer struct { Job int64; Attempt int; Repo string; Commit string; Folder string; Argv []string; Env []string; Bundle bool }` (Story 2): `Folder` is the job's folder relative to the repo root ("" for the root), and `Bundle` is false when the worker already holds `Commit`.
  - `type Ack struct { Job int64; Attempt int; Offset int64 }` (Story 2).
  - `type JoinRequest struct { Token string; Build string; Arch string }` and `type JoinResponse struct { Worker string; Credential string }` (Story 2).
  - Every field is tagged in lower snake case (`mem_bytes`, `disk_free_bytes`, `idle_timeout_secs`, …) (Story 2).
  - `func (f Frame) Validate() error` (Story 2): the payload named by `Type` is set and no other is, `Chunk.Data` is at most `MaxChunk`, and offsets and attempts aren't negative. The error text starts `frame: `.
  - `func Encode(f Frame) ([]byte, error)` and `func Decode(b []byte) (Frame, error)` (Story 2): `Decode` refuses a payload over `MaxFrame`, unknown fields and an invalid frame.
- In `remote/env.go` (Story 2):
  - `func Env(env []string, names []string) []string`: keeps, in order, the `NAME=value` entries whose name starts with `CARGO_`, `RUST` or `NEXTEST_`, is `TERM`, or is in `names`; never any other.
  - `var DefaultSecretPatterns = []string{".env*", "*.pem", "*.key", "id_*", "credentials*"}`.
  - `const MaxPatterns = 64`.
  - `func ValidPattern(p string) error`: at most 256 bytes and valid for `filepath.Match`.
  - `func SecretFile(paths []string, patterns []string) (string, bool)`: the first path whose base name matches a pattern.
  - `func RepoKey(root string) string`: the root's base name, `-`, and the first 8 hex digits of the SHA-256 of `root`, which the caller has made canonical.
- In `remote/snapshot.go` (Story 3):
  - `const MaxBundleBytes = 2 << 30`, `const MaxPatchBytes = 256 << 20`.
  - `type Snapshot struct { Commit string; Bundle string; Patch string }`: `Bundle` is the bundle's path, or "" when `have` holds `Commit`; `Patch` is the patch's path, an empty file when nothing changed.
  - `type SecretFileError struct { Path string }`, whose `Error()` is `an untracked file looks like a secret: <path>`.
  - `var ErrTooBig = errors.New("the snapshot is too big to ship")`, wrapped with which part.
  - `func TakeSnapshot(ctx context.Context, checkout string, have string, patterns []string, outDir string) (Snapshot, error)`: the spec's three steps, in order, with the secret check first so nothing is written for a refused job; `have` is "" when the worker holds nothing.
  - `func ApplySnapshot(ctx context.Context, checkout string, s Snapshot) error`: the spec's checkout steps 1 to 6; it makes `checkout` with `git init` when absent. `direnv allow` is the worker's (Story 11).
  - `func HeldCommit(ctx context.Context, checkout string) (string, error)`: `refs/loom/last`, or "" when the checkout or the ref is absent.

**The model's remote store (Story 4)**, in `core/`:

- `const RemoteFile = "remote.json"` (Story 4); `remote.json`'s keys are `version`, `workspaces` (a map from canonical path to `{ remote_jobs, remote_env, secret_patterns }`), `enrollments` (each `{ id, token_sha256, created, expires }`) and `workers` (each `{ id, credential_sha256, enrolled, expires, build, arch }`) (Story 4).
- `type WorkerEnrollment struct { Token string; Expires time.Time; Origin string }` (Story 4); `Reply` gains `Enrollment WorkerEnrollment` (Story 4), set only on `EnrollWorker`'s success.
- The `core.Core` interface gains `EnrollWorker(req ReqID)` (Story 4), a request with no `rpc:` annotation; its refusals match `ErrRefused` with `set the web origin first: loom web origin <url>`, `4 enrollments are already pending` and `8 workers are already enrolled`.
- `WebHost` gains (Story 4):
  - `RedeemEnrollment(token string, build string, arch string) (worker string, credential string, err error)`, with the errors `ErrEnrollmentInvalid` (`the enrollment token is not valid`), `ErrEnrollmentLocked` (`too many wrong enrollment tokens; enroll again`) and `ErrWorkerArch` (`this daemon serves <goos>/<goarch> workers`);
  - `WorkerByCredential(hash [32]byte) (worker string, ok bool)`;
  - `EnrollmentPending(hash [32]byte) bool`.
- The constants (Story 4): `EnrollmentTTL = 10 * time.Minute`, `MaxPendingEnrollments = 4`, `EnrollmentMaxMisses = 5`, `MaxWorkers = 8`, `WorkerMaxAge = 4 * time.Hour`.
- `loom worker enroll` (Story 4) prints `Enrollment token (single use, expires <HH:MM>): <token>`, then `On the worker, as root: loom worker --daemon <origin> --join <token>`.

**Placement at submit (Story 5)**, in `core/`:

- `type WorkspaceRemote struct { On bool; Env []string; SecretPatterns []string }` (Story 5); `Reply` gains `WorkspaceRemote WorkspaceRemote` (Story 5).
- The `core.Core` interface gains (Story 5), requests with no `rpc:` annotation:
  - `SetWorkspaceRemote(name string, set WorkspaceRemote, req ReqID)`: an unknown name, too many names or patterns, and a bad name or pattern are refusals;
  - `GetWorkspaceRemote(name string, req ReqID)`.
- `submitJob` sets `Record.Placement` (Story 5):
  - `PlaceRemote` for a build job whose `Submit.Placement` is `PlaceRemote`;
  - `PlaceRemote` for a build job whose `Submit.Placement` is `""` and whose workspace (found by the registry's `FindByPath` on the job's folder, by canonical path) has `On`;
  - otherwise "".
  - `Record.RemoteEnv` is the union of the workspace's `Env` and `Submit.RemoteEnv`.
  - A newer `remote.json` gives "" with the warning `remote.json is from a newer loom; running locally`.
- The CLI (Story 5):
  - `loom job submit` and `loom job run` gain `--local`, `--remote` (mutually exclusive; `--local and --remote can't both be given`) and `--env NAME` (repeatable).
  - `loom workspace remote <name> [on|off] [--env NAME]... [--secret PATTERN]...`: with no `on` or `off` it prints `Remote jobs: on` or `Remote jobs: off`, then `Env: <names or none>` and `Secret patterns: <patterns or the defaults>`.

**Remote jobs beside the local machinery (Story 6):**

- `queuePassFor` leaves out every record with `Remote()` (Story 6), so no pass probes, samples, signals or settles a job a worker holds. Leaving it out of `refreshHolds`, `stepLadder`, borrowing and give-back, `greedyInputs` and `applyUsage` follows.
- `recordRun` records nothing for a record with `Worker != ""` (Story 6).
- `stepJobControls` refuses a pause of a `Remote()` job with `a job on a worker can't be paused` (Story 6), in `ControlErr`.
- `sched.Admit`, `AdmitGreedy` and `Grant` treat a `Remote()` job as claiming nothing (Story 6), as they treat `Unclaimed` kinds.

**Dispatch and reports (Story 7)**, in `core/worker_dispatch.go`:

- The `core.Core` interface gains (Story 7):
  - `WorkerConnected(worker string, hello wire.Hello, req ReqID)`, a request with no `rpc:` annotation;
  - `WorkerReport(worker string, frame wire.Frame, req ReqID)`, a request with no `rpc:` annotation;
  - `WorkerDisconnected(worker string)`, tagged `rpc:cast`.
- `Reply` gains `WorkerFrames []wire.Frame` (Story 7): the frames the web layer sends the worker after the request, in order.
- The event `WorkerOrder` (Story 7), `type WorkerOrder struct { Worker string; Frame wire.Frame }`, in `core/events.go`. It isn't a state event, so it's never coalesced; `forConn` (`core/rpc/route.go`) routes it only to a connection whose role is `rpc.RoleWeb`. It has no TUI applier, and the replica ignores it.
- `WebHost` gains `WorkerSource(worker string, job sched.JobID, attempt int, part string) (path string, err error)` (Story 7): `part` is `bundle` or `patch`. It's `ErrWorkerSource` (`no such source for this worker`) unless the job is running on that worker at that attempt and the part exists.
- `func (m *Model) dispatchRemote(now time.Time)` (Story 7): called first in `admitJobs`. It runs `sched.PickRemote` over the idle, connected workers. For each pick it sets the job `Running`, with `Started`, `Worker` and its attempt, and starts the snapshot job. Each job in `local` becomes `Placement = ""` with `RemoteNote = "no worker was idle"`.
- `WorkerConnected`'s reply (Story 7) is the `welcome` frame, then any assignment the worker should know about again. A worker whose build isn't `rpc.Build()` gets a `drain` frame after its `welcome`, with `the daemon was upgraded`.

**Failures (Story 8)**, in `core/worker_tend.go`:

- `func (m *Model) tendWorkers(now time.Time)` (Story 8): called from the queue's tick.
- The constants (Story 8): `WorkerGrace = 3 * time.Minute`, `RemoteJobCap = 90 * time.Minute`, `WorkerIdleTimeout = 15 * time.Minute`, `CancelEscalation = 10 * time.Second`, `OfferAcceptWait = 30 * time.Second`.
- The notes a job's `RemoteNote` or `Failure` takes (Story 8): `worker <id> was lost`, `worker <id> passed the 90m cap`, `worker <id> was unreachable when the job was cancelled`.

**The web routes (Story 9)**, in `internal/web/`:

- `spec` gains `worker bool` (Story 9): `registerRoutes` wraps such a route in `l.workerAuthed`, never `l.authed`.
- `func (l *Layer) workerAuthed(h deviceHandler) http.Handler` (Story 9): accepts only `Authorization: Bearer <credential>`, hashed as `tokenHash` hashes. It answers 401 `this worker is not enrolled` otherwise, refuses a request that carries the `__Host-loom` cookie with 400 `a worker route takes no cookie`, and passes the worker's ID as `device`.
- `guard` skips its Origin check, and only that, for a path under `/api/v1/worker/` (Story 9); `authed` refuses a bearer header with 400 `a browser route takes no bearer token` (Story 9).
- The routes (Story 9):
  - `POST /api/v1/worker/join`: open, `typed` over `wire.JoinRequest` and `wire.JoinResponse`, log `worker_join`, client `joinWorker`, ok 200; `ErrEnrollmentInvalid` is 401, `ErrEnrollmentLocked` 429, `ErrWorkerArch` 400.
  - `GET /api/v1/worker/binary`: a `page` entry, log `worker_binary`, client `workerBinary`, ok 200. It takes a credential or a pending enrollment token as its bearer, answers `application/octet-stream` from `/proc/self/exe`, and answers 501 `workers need a Linux daemon` elsewhere.
  - `GET /api/v1/worker/jobs/{job}/source?attempt=<n>&part=bundle|patch`: a `page` entry with `worker: true`, log `worker_source`, client `workerSource`, ok 200; `ErrWorkerSource` is 404.
- The log lines carry `worker` and never a token (Story 9).

**The worker connection (Story 10)**, in `internal/web/`:

- The route `GET /api/v1/worker/connect` (Story 10): a `page` entry with `worker: true`, log `worker_connect`, client `workerConnect`, ok 101.
- The bounds (Story 10): `workerFrameMax = wire.MaxFrame`, `workerHelloWait = 10 * time.Second`, `workerPingEvery = 20 * time.Second`, `workerPongWait = 10 * time.Second`, and at most `core.MaxWorkers` connections. A second connection from a worker ends the first with 4102.
- The endings (Story 10), close codes and reasons: 4101 `no hello`, 4102 `replaced by a newer connection`, 4103 `a frame loom does not understand`, 4104 `the worker's credential was revoked`, 4105 `the daemon is stopping`.

**The worker (Stories 11, 12 and 13)**, in `worker/`:

- `type Options struct { Daemon string; Token string; NoBootstrap bool; StateDir string; WorkDir string }` (Story 12), in `worker/worker.go`: the empty `StateDir` is `/var/lib/loom-worker` as root, otherwise `$XDG_STATE_HOME/loom-worker`; the empty `WorkDir` is the job user's `~/loom-work`.
- `var ErrUnsupported = errors.New("workers run only on Linux")` (Story 12).
- `func Run(ctx context.Context, o Options) error` (Story 12): joins, connects and serves until the worker leaves.
- `type jobUser struct { Name string; UID uint32; GID uint32; Home string }` (Story 13), with `func bootstrap(ctx context.Context, progress func(string)) (jobUser, error)` (Story 13) and `func currentUser() (jobUser, error)` (Story 13), the user for `--no-bootstrap`.
- `type jobRun struct` (opaque) (Story 11), with `func startJob(ctx context.Context, u jobUser, workDir string, spoolDir string, o wire.Offer, fetch func(part string, dst string) error) (*jobRun, error)` (Story 11). It returns a `jobRun` that holds:
  - `func (j *jobRun) Output(offset int64, max int) ([]byte, error)`;
  - `func (j *jobRun) Cancel()`;
  - `func (j *jobRun) Done() <-chan struct{}`;
  - `func (j *jobRun) Exit() wire.Exit`.
- The worker's constants (Story 11): `prepareCap = 15 * time.Minute`, `spoolCap = 1 << 30`, `cancelEscalation = 10 * time.Second`, `lowDisk = 5 << 30`.
- The CLI (Story 12): `loom worker --daemon <url> --join <token> [--no-bootstrap] [--state-dir <dir>] [--work-dir <dir>]`. It refuses `run as root, or pass --no-bootstrap`, and on a non-Linux host prints `ErrUnsupported`'s text and exits 1.

**Texts later stories quote** (a fixer leaves each unchanged, or reports the clash): `core/iface.go`, `core/loop_core.go`, `core/events.go`, `core/web_host.go`, `core/rpc/methods_gen.go` and `docs/specs/protocol.md` as each story leaves them for the next (Stories 4, 5, 7, 8); `internal/web/routes.go` as Story 9 leaves it (Story 10); `internal/cli/worker.go` as Story 4 leaves it (Story 12).

**For every story:**
- Each test's `Fails without:` line names a change to the code that the test, as written, really catches when run.
- A guard is pinned on both sides: the case it spares and the ordinary case it must still act on.
- No test touches the real `~/.loom`, daemon or tmux server, and a new package whose tests reach `config` has a `TestMain` calling `internal/testenv.IsolateLoomDirs`.
- Git runs only through `internalexec.GitCommand`.
- Platform code lives in `_linux.go`/`_unix.go` files, so `GOOS=windows CGO_ENABLED=0 go build ./...` passes.
- A new package gets its `CLAUDE.md` in the story that creates it, or `TestRepo_ClaudeMDStructure` fails the story's gate.
- Builds and test runs go through `loom job submit` or `loom job run`.

## Stories

- **Story 1** — Placement on jobs, and `PickRemote`.

  `Record` and `Submit` gain the placement, worker, note and env fields, with `Validate`'s refusals. `Record.Remote()` says whether a worker holds a job now. `requeueJob` keeps placement, note and env and resets the worker. The pure `PickRemote` pairs queued remote-eligible jobs with idle workers in queue order, honouring locks and a dependent's affinity, and lists those left for local. `WriteExit` makes the shim's exit writer available to the model.

  - **Developer:** intermediate-dev
  - **Files:** `sched/job.go`, `sched/job_test.go`, `sched/remote.go`, `sched/remote_test.go`, `sched/files.go`, `sched/files_test.go`, `core/queue_ladder.go`, `core/queue_ladder_test.go`
  - **Interfaces:** exposes the fields, `PlaceLocal`, `PlaceRemote`, `MaxRemoteEnv`, `Record.Remote`, `RemotePick`, `PickRemote` and `WriteExit` to Stories 5 to 8; uses none
  - **Verify:** `CGO_ENABLED=0 go test ./sched/ ./core/`
  - **Review:** deep
  - **Form:** full (the pick honours locks and order, and the requeue keeps or resets each field)
  - **Reading:** spec "Mechanics and limits" (Dispatch), "A job's path"; `sched/job.go:160-420`; `sched/admit.go:120-340`; `sched/files.go:15-190`; `core/queue_ladder.go:250-330`; `core/queue_ladder_test.go:280-320`; `sched/CLAUDE.md`

- **Story 2** — The wire frames and the env allowlist.

  `remote/wire` defines every frame a worker and the daemon exchange, the join bodies, and `Encode`, `Decode` and `Validate`, with the bounds. `remote/env.go` holds the env allowlist, the secret-file check, `ValidPattern` and `RepoKey`. Both are pure. The story creates `remote/CLAUDE.md` (its rules: `remote/wire` stays dependency-free, its JSON only grows, and `Env` is an allowlist) and `remote/README.md`.

  - **Developer:** junior-dev
  - **Files:** `remote/wire/wire.go`, `remote/wire/wire_test.go`, `remote/env.go`, `remote/env_test.go`, `remote/CLAUDE.md`, `remote/README.md`
  - **Interfaces:** exposes every `remote/wire` name and `Env`, `DefaultSecretPatterns`, `MaxPatterns`, `ValidPattern`, `SecretFile` and `RepoKey` to Stories 3 to 12; uses none
  - **Verify:** `CGO_ENABLED=0 go test ./remote/... ./tools/claudemd/`
  - **Review:** light (pure types and string filters with table tests)
  - **Form:** brief (routine types and filters; the contract fixes every name and field)
  - **Reading:** spec "Security", "Mechanics and limits" (The connection, Bounds on input, Worker checkouts); `tools/claudemd/lint.go:55-70,500-545`; `internal/exec/CLAUDE.md`

- **Story 3** — Snapshots: take one in the daemon, apply one on the worker.

  `TakeSnapshot` lists untracked files and refuses a secret one before writing anything. It bundles `HEAD` against the worker's held commit and writes the uncommitted and untracked changes as a binary patch through a temporary index, leaving the checkout's own index untouched, with the size caps. `ApplySnapshot` fetches, checks out, resets, cleans with `-fd` (never `-x`), applies and moves `refs/loom/last`. Tests use real git repos in temp dirs: a round trip where an ignored `target/` file survives, an incremental bundle against a held commit, no bundle when the commit is held, a secret file refused with nothing written, the real index unchanged, and the caps.

  - **Developer:** intermediate-dev
  - **Files:** `remote/snapshot.go`, `remote/snapshot_test.go`, `remote/README.md`
  - **Interfaces:** exposes `Snapshot`, `TakeSnapshot`, `ApplySnapshot`, `HeldCommit`, `SecretFileError`, `ErrTooBig`, `MaxBundleBytes` and `MaxPatchBytes` to Stories 7 and 11; uses Story 2's `SecretFile` and `remote/README.md` as Story 2 leaves it
  - **Verify:** `CGO_ENABLED=0 go test ./remote/...`
  - **Review:** deep
  - **Form:** full (git against a live checkout whose index other sessions share, and size bounds)
  - **Reading:** spec "Mechanics and limits" (Snapshot, Worker checkouts); `internal/exec/command.go`; `internal/exec/CLAUDE.md`; `session/git/CLAUDE.md`; `sched/repo.go:15-60`
  - **Drafts after:** Story 2

- **Story 4** — `remote.json`, enrollments and worker credentials.

  The model loads, adopts and saves `remote.json` as it does `web.json`: mode 0600, atomic writes, a newer version refused and left untouched, an unparseable file quarantined. `EnrollWorker` mints a single-use token, refusing as the contract says. The `WebHost` methods redeem a token for a worker and a credential (TTL, spent tokens, arch, the miss lockout, `MaxWorkers`) and look a worker up by credential hash in constant time. Credentials expire at `WorkerMaxAge`. `loom worker enroll` prints the token and the worker's command line.

  - **Developer:** intermediate-dev
  - **Files:** `core/remote_store.go`, `core/remote_store_test.go`, `core/worker_enroll.go`, `core/worker_enroll_test.go`, `core/iface.go`, `core/loop_core.go`, `core/web_host.go`, `core/events.go`, `core/events_json.go`, `core/model.go`, `core/rpc/methods_gen.go`, `core/rpc/client_test.go`, `docs/specs/protocol.md`, `internal/cli/worker.go`, `internal/cli/worker_test.go`
  - **Interfaces:** exposes `RemoteFile`, `WorkerEnrollment`, `Reply.Enrollment`, `Core.EnrollWorker`, the three `WebHost` methods, the errors, the constants and `internal/cli/worker.go` to Stories 5, 7, 9, 10 and 12; uses Story 2's `remote/wire` names
  - **Verify:** `CGO_ENABLED=0 go test ./core/ ./core/rpc/ ./internal/cli/`
  - **Review:** deep
  - **Form:** full (a store write with a version and a quarantine, single-use tokens, a lockout and constant-time lookups)
  - **Reading:** spec "Security", "Mechanics and limits" (Files, Tokens); `docs/claude/adding-a-core-method.md`; `core/web_store.go:20-420`; `core/web_host.go:20-260`; `core/web.go:100-130,270-380`; `core/events.go:205-260`; `core/CLAUDE.md`; `config/CLAUDE.md`; `internal/cli/web.go`
  - **Drafts after:** Story 2

- **Story 5** — Workspace opt-in and placement at submit.

  `SetWorkspaceRemote` and `GetWorkspaceRemote` keep a workspace's setting in `remote.json` by canonical path, with the bounds. `submitJob` resolves each build job's placement and its env names. `loom job submit` and `loom job run` gain `--local`, `--remote` and `--env`, and `loom workspace remote` sets and shows the setting. `session/loom_context_shared.md` names the new flags, which its tests require.

  - **Developer:** intermediate-dev
  - **Files:** `core/remote_placement.go`, `core/remote_placement_test.go`, `core/queue_ops.go`, `core/queue_ops_test.go`, `core/iface.go`, `core/loop_core.go`, `core/events.go`, `core/events_json.go`, `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `internal/cli/job.go`, `internal/cli/job_test.go`, `internal/cli/workspace.go`, `internal/cli/workspace_test.go`, `session/loom_context_shared.md`
  - **Interfaces:** exposes `WorkspaceRemote`, `Reply.WorkspaceRemote`, the two Core methods and the placement rules to Stories 7 and 14; uses Story 1's fields, Story 2's `ValidPattern`, `MaxPatterns` and `DefaultSecretPatterns`, Story 4's store, and the files Story 4 leaves
  - **Verify:** `CGO_ENABLED=0 go test ./core/ ./core/rpc/ ./internal/cli/ ./session/`
  - **Review:** deep
  - **Form:** full (a store write, and a placement decision every build job passes through)
  - **Reading:** spec "Decisions", "Components" (Placement), "Mechanics and limits" (Bounds on input); `core/queue_ops.go:20-200`; `config/workspace.go:10-30,240-270`; `internal/cli/job.go:90-140,200-270`; `internal/cli/workspace.go:20-60,120-140,230-245`; `internal/cli/CLAUDE.md`
  - **Drafts after:** Story 4

- **Story 6** — The local machinery leaves remote jobs alone.

  A job a worker holds has no `run.lock`, so today's supervision pass would settle it as gone. Every pass and step that probes, samples, signals, ladders, borrows, holds or sizes running jobs leaves out `Remote()` records. Beliefs record nothing from a remote run, a pause of a remote job is refused, and admission and grants treat a remote job as claiming nothing. Each site gets a test with a running remote record and no lock file, pinned beside a local record the site still acts on.

  - **Developer:** intermediate-dev
  - **Files:** `core/queue_watch.go`, `core/queue_watch_test.go`, `core/queue_holds.go`, `core/queue_ladder.go`, `core/queue_greedy.go`, `core/queue_control.go`, `core/queue_control_test.go`, `core/queue_borrow.go`, `core/queue_beliefs.go`, `core/queue_beliefs_test.go`, `core/queue_test.go`, `sched/admit.go`, `sched/greedy.go`, `sched/grant.go`, `sched/borrow.go`, `sched/admit_test.go`
  - **Interfaces:** exposes the skips to Stories 7 and 8; uses Story 1's `Record.Remote` and fields
  - **Verify:** `CGO_ENABLED=0 go test ./sched/ ./core/`
  - **Review:** deep
  - **Form:** full (every site that would kill, lose or resize a job it can't see)
  - **Reading:** spec "Sizing, learning and visibility", "Mechanics and limits" (Not in part 1); `core/queue_watch.go:170-380,455-680`; `core/queue_holds.go`; `core/queue_ladder.go:25-80,195-210`; `core/queue_greedy.go:30-80`; `core/queue_control.go:200-260`; `core/queue_beliefs.go:240-280`; `sched/borrow.go`; `sched/grant.go:100-120`; `core/queue_test.go:25-60,200-230,800-840`
  - **Drafts after:** Story 1

- **Story 7** — Dispatch, offers and reports.

  The model's registry holds the connected workers and their state. `dispatchRemote` runs first in each admission pass: picks become running on a worker, the snapshot runs as a background job, and then the offer goes out as a `WorkerOrder`; jobs with no idle worker fall to local. `WorkerConnected` answers with the welcome and the worker's assignment, plus a drain for a stale build. `WorkerReport` handles each frame:
  - `accepted` and `started` are noted;
  - `refused` and a failed snapshot send the job back to queued as local, with its note and without a requeue;
  - a chunk is appended at its offset (duplicates ignored, gaps refused) and acknowledged;
  - `exit` writes `exit.json` through `sched.WriteExit` and settles the job as a local end does;
  - `state` idle offers the next job;
  - `leaving` drops the worker.

  `WorkerSource` serves only the current attempt's parts to its own worker.

  - **Developer:** intermediate-dev
  - **Files:** `core/worker_dispatch.go`, `core/worker_dispatch_test.go`, `core/queue_admit.go`, `core/queue_admit_test.go`, `core/iface.go`, `core/loop_core.go`, `core/web_host.go`, `core/events.go`, `core/events_json.go`, `core/rpc/route.go`, `core/rpc/route_test.go`, `core/rpc/methods_gen.go`, `core/rpc/wire_test.go`, `docs/specs/protocol.md`
  - **Interfaces:** exposes the three Core methods, `Reply.WorkerFrames`, `WorkerOrder`, `WebHost.WorkerSource`, `ErrWorkerSource` and `dispatchRemote` to Stories 8, 9, 10 and 14; uses Stories 1 to 6
  - **Verify:** `CGO_ENABLED=0 go test ./core/ ./core/rpc/`
  - **Review:** deep
  - **Form:** full (queue state changes from outside reports, attempt fencing, and file appends at offsets)
  - **Reading:** spec "A job's path", "Mechanics and limits" (Dispatch, The connection, Orders); `docs/claude/adding-a-core-method.md`; `core/queue_admit.go:55-360`; `core/queue_watch.go:40-120,455-670`; `core/queue_notice.go:35-80`; `core/queue_chain.go:100-160`; `core/events.go:205-260`; `core/CLAUDE.md`; `core/rpc/CLAUDE.md`
  - **Drafts after:** Story 6

- **Story 8** — Workers' failures.

  `tendWorkers` runs on the queue's tick:
  - **A worker disconnected past `WorkerGrace`** is lost. Its job is requeued locally as the next attempt under the queue's rule (not `--no-requeue`, and `Requeues < MaxRequeues`), and otherwise ends `Lost` with the note.
  - **A job past `RemoteJobCap` plus the grace period** is treated the same way.
  - **An offer not accepted within `OfferAcceptWait`** goes back to queued, as local.
  - **Cancelling a remote job** sends a `cancel` order. An unreachable worker's job is marked cancelled after the grace period, and its later reports are refused with a `cancel` frame.
  - **After a restart,** remote jobs wait out the grace period for their workers to reconnect.
  - **Expired and leaving workers** lose their credentials.
  - **A report for a stale attempt** is answered with `cancel`.

  - **Developer:** intermediate-dev
  - **Files:** `core/worker_tend.go`, `core/worker_tend_test.go`, `core/worker_dispatch.go`, `core/queue_ops.go`, `core/queue_watch.go`, `core/queue.go`, `core/queue_test.go`
  - **Interfaces:** exposes `tendWorkers`, the constants and the notes to Stories 9, 10 and 14; uses Story 7's registry and methods, and the files Story 7 leaves
  - **Verify:** `CGO_ENABLED=0 go test ./core/`
  - **Review:** deep
  - **Form:** full (timers that lose, requeue or cancel jobs, and a restart's grace)
  - **Reading:** spec "Failures", "Mechanics and limits" (Timings, Dispatch); `core/queue_ops.go:195-245`; `core/queue_watch.go:15-40,170-200,350-380,625-670`; `core/queue_ladder.go:250-330`; `core/queue.go:280-320,510-530`; `core/queue_test.go:800-840`
  - **Drafts after:** Story 7

- **Story 9** — Worker routes: join, binary, source.

  The route table gains the worker kind. `workerAuthed` accepts only the bearer credential and refuses the cookie, while `authed` refuses a bearer header. `guard` skips only its Origin check under `/api/v1/worker/`. Join is open and redeems its token. Binary streams `/proc/self/exe` to a credential or a pending enrollment token. Source streams the part `WorkerSource` names. The route tests that assumed every closed route was cookie-authed learn the worker kind, with both sides pinned. The generated files are refreshed.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/worker_routes.go`, `internal/web/worker_routes_test.go`, `internal/web/routes.go`, `internal/web/routes_test.go`, `internal/web/server.go`, `internal/web/web_test.go`, `internal/web/auth.go`, `internal/web/auth_test.go`, `internal/web/contract.go`, `internal/web/api.fields`, `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/dist/`
  - **Interfaces:** exposes `spec.worker`, `workerAuthed` and the three routes to Stories 10 and 14; uses Story 4's `WebHost` methods and errors and Story 7's `WorkerSource`
  - **Verify:** `CGO_ENABLED=0 go test ./internal/web/...`
  - **Review:** deep
  - **Form:** full (authentication, a guard exemption and file streams)
  - **Reading:** spec "Security", "Mechanics and limits" (The binary, Tokens); `internal/web/routes.go:20-60,165-260,265-395`; `internal/web/auth.go`; `internal/web/server.go:15-20,95-215`; `internal/web/routes_test.go:540-580`; `internal/web/contract.go`; `internal/web/CLAUDE.md`; `docs/claude/web-layer.md`
  - **Drafts after:** Story 7

- **Story 10** — The worker's WebSocket.

  `GET /api/v1/worker/connect` upgrades for a credential. It counts a slot first and replaces an older connection from the same worker. It needs a hello within the wait, sends `WorkerConnected`'s frames, then reads frames: each is decoded and validated, then sent as a `WorkerReport`, whose reply frames go back to the worker. The layer's worker set routes each `WorkerOrder` from the event stream to its worker's connection, dropping it when there's none. Pings, the endings and `WorkerDisconnected` follow the terminal's patterns. A revoked credential ends the connection.

  - **Developer:** intermediate-dev
  - **Files:** `internal/web/worker_conn.go`, `internal/web/worker_conn_test.go`, `internal/web/workers.go`, `internal/web/workers_test.go`, `internal/web/routes.go`, `internal/web/web.go`, `internal/web/stream.go`, `internal/web/api.fields`, `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/dist/`
  - **Interfaces:** exposes the connect route, the bounds and the endings to Stories 12 and 14; uses Story 2's `wire`, Story 7's methods and `WorkerOrder`, Story 8's revocation, and `internal/web/routes.go` as Story 9 leaves it
  - **Verify:** `CGO_ENABLED=0 go test ./internal/web/...`
  - **Review:** deep
  - **Form:** full (a long-lived connection, its goroutines, slots and endings)
  - **Reading:** spec "Mechanics and limits" (The connection, Orders); `internal/web/terminal.go:300-420`; `internal/web/terminal_conn.go`; `internal/web/web.go`; `internal/web/stream.go`; `internal/web/CLAUDE.md`; `docs/claude/web-layer.md` ("Adding a WebSocket route")
  - **Drafts after:** Story 9

- **Story 11** — One job on the worker.

  `startJob` prepares the job:
  1. under `prepareCap`, fetches the parts through the callback it's given;
  2. applies the snapshot with `remote.ApplySnapshot` in the repo's checkout;
  3. runs `direnv allow` as the job user.

  It then runs the argv as the job user in the mapped folder and its own process group, with the environment the spec lists: built explicitly, plus `sched.Hints` for the worker's CPUs. Output is spooled to disk under `spoolCap` and read back from any offset. Cancel sends SIGTERM to the group, then SIGKILL after `cancelEscalation`. `RemoteJobCap` is enforced. The exit carries the code, signal, rusage peak RSS, CPU-seconds and wall time. Tests run real processes as the current user.

  - **Developer:** intermediate-dev
  - **Files:** `worker/job_linux.go`, `worker/job_linux_test.go`, `worker/worker.go`, `worker/CLAUDE.md`, `worker/README.md`, `worker/testmain_test.go`
  - **Interfaces:** exposes `jobUser`, `jobRun`, `startJob` and the worker's constants to Stories 12 and 13; uses Story 2's `wire.Offer` and `wire.Exit` and Story 3's `ApplySnapshot`
  - **Verify:** `CGO_ENABLED=0 go test ./worker/ ./tools/claudemd/`
  - **Review:** deep
  - **Form:** full (process-group signals with `syscall.Kill(`, an environment built without `os.Environ()`, and a disk spool with a cap)
  - **Reading:** spec "Mechanics and limits" (Worker checkouts, A job's environment, Timings); `sched/shim_unix.go:40-140,270-340`; `sched/hints.go`; `internal/daemon/CLAUDE.md`; `internal/exec/CLAUDE.md`
  - **Drafts after:** Story 3

- **Story 12** — The worker's connection loop and `loom worker`.

  `Run` works through the worker's life:
  1. Joins over HTTPS, keeping the credential in the state dir with mode 0600.
  2. Connects the WebSocket and sends a hello with its held commits and any held job.
  3. Applies `welcome`, then serves `offer` (answering `accepted`, then `started` or `refused`), `ack` (sending more output), `cancel` and `drain`.
  4. Reconnects with backoff, resuming output from the last ack. It kills its job and exits when the grace period runs out.
  5. Leaves on the idle timeout, at its maximum age, on low disk, or after a drain once its job is done.

  `loom worker` parses the flags, refuses without root unless `--no-bootstrap` is given, and calls `Run`. Elsewhere `Run` returns `ErrUnsupported`. Tests run `Run` against an `httptest` server speaking the frames.

  - **Developer:** intermediate-dev
  - **Files:** `worker/run_linux.go`, `worker/run_linux_test.go`, `worker/run_other.go`, `worker/worker.go`, `internal/cli/worker.go`, `internal/cli/worker_test.go`, `main.go`
  - **Interfaces:** exposes `Options`, `Run`, `ErrUnsupported` and the `loom worker` flags to Stories 14 and 15; uses Stories 2, 10 and 11, and `internal/cli/worker.go` as Story 4 leaves it
  - **Verify:** `CGO_ENABLED=0 go test ./worker/ ./internal/cli/ && GOOS=windows CGO_ENABLED=0 go build ./...`
  - **Review:** deep
  - **Form:** full (reconnection, resume by offset, and a credential on disk)
  - **Reading:** spec "Mechanics and limits" (The connection, Timings, Tokens); `internal/web/terminal_conn.go:170-260,570-700`; `internal/cli/join.go:30-90`; `main.go:420-445`
  - **Drafts after:** Story 11

- **Story 13** — Bootstrap: Nix, direnv and `loomjob`.

  `bootstrap` creates `loomjob`, then creates `/nix` owned by it. It installs Nix single-user as `loomjob` with flakes enabled, and installs direnv into its profile. It skips each step already done and holds the whole thing to the 20-minute cap. Each step reports progress, and a failure is the `bootstrap failed: <reason>` text the worker sends. `currentUser` serves `--no-bootstrap`. `Run` calls `bootstrap` before joining, unless `NoBootstrap` is set. Tests drive the steps through a command seam, never touching the machine's users or `/nix`.

  - **Developer:** intermediate-dev
  - **Files:** `worker/bootstrap_linux.go`, `worker/bootstrap_linux_test.go`, `worker/run_linux.go`, `worker/README.md`
  - **Interfaces:** exposes `bootstrap` and `currentUser` to Story 12's `Run`; uses Story 11's `jobUser` and `worker/run_linux.go` as Story 12 leaves it
  - **Verify:** `CGO_ENABLED=0 go test ./worker/`
  - **Review:** deep
  - **Form:** full (a root process creating a user and installing software from the network, with a cap)
  - **Reading:** spec "Mechanics and limits" (Bootstrap); the Fly spike's notes in spec "Evidence"
  - **Drafts after:** Story 12

- **Story 14** — End to end.

  An in-process test puts the model and the web layer on `httptest`. A real `worker.Run` with `--no-bootstrap` runs against a temp git repo whose workspace has remote jobs on. It covers four runs:
  - `sh -c 'echo hi; exit 3'` produces the expected `output.log` and `exit.json`;
  - a dependent goes to the same worker;
  - killing the worker mid-job requeues the job locally;
  - a cancel ends the remote process.

  An e2e test (`-tags e2e`) enrolls a worker in a sandbox with `loom web` on a free loopback port, runs `loom worker --no-bootstrap` as a subprocess and kills it in cleanup, and runs one job through it.

  - **Developer:** intermediate-dev
  - **Files:** `core/worker_e2e_test.go`, `e2e/worker_test.go`
  - **Interfaces:** uses every story's names; exposes none
  - **Verify:** `CGO_ENABLED=0 go test ./core/ -run TestWorker && go test -tags e2e ./e2e/ -run TestWorker`
  - **Review:** deep
  - **Form:** brief (tests of behaviour the earlier stories built; each test by name with what it asserts)
  - **Reading:** spec "Testing"; `e2e/e2e_test.go:20-100`; `e2e/web_test.go:140-240`; `e2e/job_test.go:15-60`; `e2e/CLAUDE.md`
  - **Drafts after:** Story 10, Story 12

- **Story 15** — Docs and rules.

  `USAGE.md` gains `loom worker`, `loom worker enroll`, `loom workspace remote` and the job flags. `docs/ARCHITECTURE.md` gains the worker's place, `remote.json`, and the events and routes. `docs/specs/workspaces.md` says where the remote setting lives and why. `docs/claude/remote-workers.md` is a new guide (how to enroll and run a worker by hand, and the traps: no `run.lock`, the requeue field list, the guard exemption), listed in `docs/claude/INDEX.md`. The `core`, `sched`, `internal/web` and `internal/cli` `CLAUDE.md` files gain the rules the stories made, within their budgets, each naming its test, and the READMEs gain the facts.

  - **Developer:** junior-dev
  - **Files:** `USAGE.md`, `docs/ARCHITECTURE.md`, `docs/specs/workspaces.md`, `docs/claude/remote-workers.md`, `docs/claude/INDEX.md`, `core/CLAUDE.md`, `core/README.md`, `sched/CLAUDE.md`, `sched/README.md`, `internal/web/CLAUDE.md`, `internal/web/README.md`, `internal/cli/CLAUDE.md`, `remote/CLAUDE.md`, `worker/CLAUDE.md`
  - **Interfaces:** uses every story's names; exposes none
  - **Verify:** `CGO_ENABLED=0 go test ./tools/claudemd/ && go run ./tools/claudemd -v`
  - **Review:** light (docs only)
  - **Form:** brief (docs)
  - **Reading:** spec in full; `CLAUDE.md` "Conventions for CLAUDE.md files"; `docs/claude/INDEX.md`
  - **Drafts after:** Story 14

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
