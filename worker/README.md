# worker

`loom worker`, the remote job worker: a process on another Linux machine that joins a daemon with a single-use token, takes the queue's remote-eligible build jobs one at a time, and reports each job's output and exit as if the job had run locally. The design is `docs/superpowers/specs/2026-11-28-remote-job-workers-design.md`.

## Files

- `worker.go` — the package doc, the limits, `Options`, `ErrUnsupported` and the daemon-address helpers every platform builds.
- `job_linux.go` — the job user and one running job: its environment, launch, cancel, settle and cap. Linux only.
- `spool_linux.go` — the capped output spool a job's pipe is copied into and the daemon's chunks are read back from. Linux only.
- `prepare_linux.go` — `startJob` and preparing a job: the offer's check, the snapshot's download and apply, direnv, and the job user's git. Linux only.
- `run_other.go` — `Run` off Linux: it returns `ErrUnsupported`.
- `run_linux.go` — `Run`, the worker's life: joining the daemon, the stored credential, the connection loop and the job it holds. Linux only.
- `bootstrap_linux.go` — `bootstrap`: the user `loomjob`, `/nix`, Nix and direnv. Linux only.

## Limits

| Constant | Value | Means |
|---|---|---|
| `prepareCap` | 15 min | preparing a job (the downloads, the checkout and `direnv allow`) may take this long, then the job is refused |
| `spoolCap` | 1 GiB | the most output a job may spool, then it is killed with `the log spool is full` |
| `cancelEscalation` | 10 s | a cancelled job has this long between SIGTERM and SIGKILL |
| `lowDisk` | 5 GiB | free space on the work directory's filesystem under which an idle worker drains and leaves |
| `reconnectGrace` | 3 min | the daemon retires a worker gone that long (`core.WorkerGrace`) and requeues its job; the worker's own limit before it kills its job and leaves is shorter by the time it needs to notice a lost connection (`graceLimit`) |

## The spool

A job's output is copied into `<spool dir>/output.log` (mode 0600, in a 0700 directory), which the connection loop reads back at any byte offset with `Output` until the daemon has acknowledged it. The spool stops taking bytes at its limit (`spoolCap`): the first bytes are kept, the rest are dropped while the pipe keeps draining, and the job is stopped with the reason `the log spool is full` (`the log spool failed: <error>` when a write fails). A spool that already exists is refused rather than appended to or truncated.

## A job's environment

The environment a job runs in is built explicitly (`jobEnv`), never from the worker's own, which holds its credential and tunnel settings: the job user's `HOME`, `USER`, `LOGNAME`, `SHELL` (always `/bin/sh`, since the passwd database's shell is not read), a `PATH` with the job user's Nix profile first, `LANG=C.UTF-8` and `TMPDIR=/tmp`; then the offer's entries, in order, so an entry that repeats a base name wins; then `sched.Hints` for this machine's CPUs, which fills in each hint the offer does not carry (`CARGO_BUILD_JOBS`, `RUST_TEST_THREADS`, `NEXTEST_TEST_THREADS`, `MAKEFLAGS`, `NIX_BUILD_CORES`, `CMAKE_BUILD_PARALLEL_LEVEL`, `GOFLAGS`, `SCCACHE_CLIENT_SIDE`) and sets `LOOM_JOB` and `LOOM_JOB_CPUS`, so a job's own `RUST_TEST_THREADS=1` holds here as it does locally. The command is found on that `PATH`. The job leads its own session and process group, and its stdout and stderr share one pipe into the spool, so their order is kept. A command that cannot start is a job that has ended with code 127 and the reason in `Exit().Error`.

## Ending a job

`Cancel` sends SIGTERM to the job's process group, then SIGKILL to the whole group `cancelEscalation` later, whether or not the leader has died of the SIGTERM, so a member that traps SIGTERM does not outlive the job. The group is signalled through `sched.SignalGroup` and only while the job's leader is unreaped: `waitUntilExited` waits for the leader to end without reaping it, `settle` then waits (after a stop) for the SIGKILL, or sends it (after a normal end, to whatever the job left running in its group), and only then is the leader reaped, after which nothing is signalled. A stopped job's exit is therefore published `cancelEscalation` after the stop. A process the job started in a session of its own (sccache's server) is outside the group and survives; the output pipe it holds is given `outputDrain` and then dropped. Only the first stop acts, and its reason, when it has one, becomes `Exit().Error`: `the log spool is full` when the spool's limit ended the job, and `the job passed the <cap> cap` (written `90m`, `30s` or a Go duration) when the cap did. A plain cancel has no reason, and its exit has the signal that ended the job, `SIGTERM` or `SIGKILL`.

## Preparing and starting a job

`startJob(ctx, u, stateDir, workDir, spoolDir, offer, jobCap, fetch)` blocks until the job's process has started and returns it; an error is the refusal, its text the reason. In order:

1. `validateOffer` refuses an offer with no command, a repo key that is not one path element, or a folder that is not inside the checkout.
2. Under `prepareCap`, it makes `workDir` (owned by the job user when absent), then downloads the snapshot's parts through `fetch(part, dst)` (`bundle`, when the offer says the worker lacks the commit, and `patch`) into `<spoolDir>.src`, a directory beside the spool that is made fresh (`Mkdir`: a path that already exists, a link included, refuses the job) and never lies under the work directory, which the job user writes. The job user can enter it, and the directories above it, but cannot list or write it. `allowTraverse` adds the execute bit for others only to the worker's own directories at or below the state dir; an ancestor above it that the job user cannot enter refuses the job, naming the directory, and is never changed; and nothing changes for the worker's own user. Each part is opened without following a link and made readable with `fchmod` on the open file. `remote.ApplySnapshot` then applies them in `<workDir>/<repo key>`, every git command run as the job user by `asJobUser`, with git found on the job user's `PATH`. The downloads are removed afterwards, each by name: after a cap or a cancel, once the abandoned fetch returns. `fetch` is given no context: `startJob` stops waiting for it when preparing ends, so it should bound its own time.
3. It checks the offer's folder is in the checkout, then, when `direnv` is on the job's `PATH` and the folder or a parent up to the checkout has an `.envrc`, runs `direnv allow` there as the job user. A failure is one line, `loom worker: direnv allow: <error>`, at the head of the output, and the job runs unchanged; success makes the job run under `direnv exec <folder>`.
4. It creates the spool in `spoolDir` (which the caller removes), launches the job, and arms the cap, counted from the call, so preparing is part of it. A `jobCap` of zero is no cap.

`ctx` bounds preparing only: its cancellation refuses the job (`preparing was cancelled`, wrapping `context.Canceled`), `prepareCap` too (`preparing took longer than 15m0s`, wrapping `context.DeadlineExceeded`), and a running job ends by `Cancel`, the cap or the spool's limit.

## Tests

The tests run the test binary itself as the job: `TestMain` runs a helper (`runHelper`) when `WORKER_TEST_HELPER` names a mode, and the offer's `Env` carries it into the job, so no test depends on `sleep`, `cat` or the machine's `PATH`. A fake `direnv` in the job user's Nix profile stands in for the real one, and the tests lower the limits (`prepareLimit`, `spoolLimit`, `escalateAfter`) through their variables; a test that cancels a job and waits for its end lowers `escalateAfter`, since a stopped job's exit comes that long after the stop. Running as another user needs root, so only the credential and the environment built for it are tested. The `allowTraverse` tests that act for another user's IDs skip (`skipIfClosedAbove`) when a directory above the temp dir is closed to others, as `/run/user/<uid>` is and the Nix sandbox's `/build` probably is: `allowTraverse` walks to `/` and refuses such a directory, so no such user could reach the temp dir.

## Options

`loom worker` gives `Run` an `Options`: the daemon's address (`Daemon`), the single-use token (`Token`), `NoBootstrap`, the state directory and the work directory, and the build string (`Build`), which the worker sends when it joins and in its hello so that the daemon can drain a worker of another build. An empty `StateDir` is `/var/lib/loom-worker` as root, otherwise `$XDG_STATE_HOME/loom-worker`; an empty `WorkDir` is `~/loom-work` of the job user. `daemonURL` takes the address as an http or https URL, and the WebSocket is dialled at `ws` for `http` and `wss` for `https` (`connectURL`).

## Joining and the state directory

`Run` first makes the state directory (mode 0700) and takes an exclusive lock on `worker.lock` in it, held until `Run` returns: a second worker on the same directory is refused, since the next step would clear the first one's spools. It then removes the spools an earlier worker left, since a restarted worker holds no job. It then looks for the credential there, in `credential-<hash of the daemon's address>.json`: the worker's ID and credential for this daemon, with the daemon's address, so a worker that joins one daemon leaves another's credential as it was. A file that can't be parsed, or that names another daemon, is an error that leaves it alone. Without a stored credential, `Run` needs the token: it posts it with the build and the architecture to `POST /api/v1/worker/join`, and keeps the answer at mode 0600. A job's output spools to `spool/<job>-<attempt>/output.log` under the state directory until the daemon has settled the job. The snapshot's parts are downloaded by the worker, as root when it bootstraps, into a directory `startJob` made that the job user can't write; each is created there anew (`O_CREATE|O_EXCL|O_NOFOLLOW`) and left owned by the worker, which `startJob` makes readable to the job user.

The hello carries the machine's facts (build, architecture, CPUs, memory, free disk), the commit held for each checkout in the work directory (`refs/loom/last`, read as the job user, which the daemon bundles against; none while no job user is known, and the scan is cut off after 5 s, well inside the 10 s the daemon waits for a hello), and `Held`, the job the worker still has: its output offset and, once it has ended, its exit.

## The connection

`Run` dials `GET /api/v1/worker/connect` at `ws` for an `http` daemon and `wss` for `https`, with `Authorization: Bearer <credential>` and no cookie. One loop (`session.run`) owns every write and all the worker's state; a reader goroutine decodes the daemon's frames into a channel, skipping one it can't decode, and a pinger pings every 20 s and ends the connection when no pong comes in 10 s. The loop sends the hello, then `state` bootstrapping, and starts getting the job user on a goroutine (`resolveUser`, which `--no-bootstrap` makes the current user); progress becomes more `state` bootstrapping frames with the text as the reason, and once the user is known the worker sends `state` idle, taking no offer before that. A failure to get a user is sent as the `leaving` reason and returned. Whatever ends `Run`, that goroutine is ended first and waited for (`stopResolve`), which kills a bootstrap step's process group, so no step goes on installing as `loomjob` after `Run` has returned.

The daemon ends a connection with a close code. 4104 (the credential was revoked) and a 401 on the connect request end `Run` and remove the stored credential; 4102 (replaced by a newer connection) ends it and keeps the credential, which the other process uses; 4103 (a frame the daemon did not understand) ends it. Any other loss is a lost connection. A cancelled context ends `Run` with `ctx.Err()`, having sent nothing, and it wins over an error that lands with it. Whatever ends `Run`, the job it holds is killed first (`defer r.killJob()`).

`welcome` carries the limits (idle timeout, maximum age and job cap, in seconds), and `drain` makes an idle worker leave at once and a busy one leave when its job is done.

## Offers

The worker holds one job at a time (`heldJob`). On an `offer` it answers `accepted` at once and prepares the job on a goroutine: `startJob` downloads the snapshot's parts through `GET /api/v1/worker/jobs/<job>/source?attempt=<n>&part=bundle|patch` with the worker's credential, applies them and starts the process. The answer is `started`, or `refused` with the error's text (a refusal also sends the worker's state again, so the daemon knows it is idle). A second job is refused while the held one is running or preparing (`the worker still holds job N`); when the held one has finished, an offer for another job means the daemon has settled it (it offers only to a worker it has freed), so the worker drops the finished job and its spool and takes the offer. An offer for the held job is answered again without a second start.

Output is sent as `chunk` frames of at most 256 KiB, one at a time, each waiting for the daemon's `ack`, which says how much of the output the daemon holds; the next chunk starts there. Once the process has ended and every byte is acknowledged, the worker sends `exit`. The job and its spool stay until an `ack` with `Exit` set, a `cancel` for a finished job, an offer of another job, or the end of a preparation the daemon cancelled; the worker then sends `state` idle, except that the offer is simply answered `accepted`. A `cancel` for a running job stops it (SIGTERM, then SIGKILL), and its exit is reported like any other. Orders for another job or attempt than the held one are ignored.

## Reconnecting and leaving

A lost connection is retried after 1 s, doubling to 30 s (`backoffStart`, `backoffMax`). Each new connection starts with a hello that carries `Held`, the job the worker still has: its offset and, for a job that has ended, its exit. The worker then waits for the daemon's `ack` for that job and resumes from the offset in it; it resends `started` for a running job, and the exit for a finished one. If no ack comes within 2 s (`resumeWait`) it resumes from its own last acknowledgement.

When the daemon has been away for `graceLimit`, 2 min 15 s (the daemon's `reconnectGrace` of 3 min less the 45 s the worker may need to notice a lost connection and fail a dial, so the worker's job is dead before the daemon requeues it), counted from the last connection that got its `welcome`, the worker returns an error (`the daemon has been unreachable for 2m15s`), keeping its credential. A daemon that closes every connection before its welcome therefore does not keep the worker redialling for ever. Whatever ends `Run`, the job's group is killed first (`killJob`, deferred). A 401 or 403 on the connect request, and the close code 4104, mean the daemon no longer honours the credential: `Run` removes it and returns.

From `welcome` the worker takes its idle timeout, its maximum age (seconds left until its credential expires) and the job cap (which `startJob` enforces). An idle worker leaves when it has had no job for the idle timeout. At its maximum age, or when free disk on the work directory's filesystem falls under 5 GiB (checked every 5 s), it sends `state` draining, finishes the job it holds, and leaves once the daemon has settled it. A `drain` from the daemon does the same with the daemon's reason. Leaving is a `leaving` frame with the reason, a normal close, and the stored credential removed; `Run` returns nil. The daemon offers no job to a worker without the whole path of its life left: the snapshot's timeout, `OfferAcceptWait`, `RemotePrepareCap`, `RemoteJobCap` and `WorkerGrace`, so its last job ends in time.

## Bootstrap

`resolveUser` calls `bootstrap` when the worker runs as root without `--no-bootstrap`, once the worker is connected; with `--no-bootstrap` it takes `currentUser` and installs nothing. `bootstrap` runs five steps in order, each skipped when its result is already there, and sends each one's name through the progress callback (it reaches the daemon as a `state` bootstrapping reason):

| Step | Does | Done when |
|---|---|---|
| user | `useradd --create-home --user-group --shell /bin/sh loomjob` | the account exists and its home is a directory it owns; an account without one is a failure that names the home, and `useradd` is not run over it |
| `/nix` | `install -d -o <uid> -g <gid> -m 0755 /nix`; refuses a `/nix` that has contents and another owner | `/nix` is `loomjob`'s |
| Nix | as `loomjob`, downloads `https://nixos.org/nix/install` and runs it with `--no-daemon --no-channel-add --no-modify-profile` | `~loomjob/.nix-profile/bin/nix` exists |
| flakes | as `loomjob`, appends `experimental-features = nix-command flakes` to `~/.config/nix/nix.conf` | the file's last `experimental-features` line has both |
| direnv | as `loomjob`, `nix profile install nixpkgs#direnv` | `~loomjob/.nix-profile/bin/direnv` exists |

The whole bootstrap has a 20-minute cap (`bootstrapCap`); at it the running step's process group is killed and the error says which step. A failure's text is `bootstrap failed: <reason>`, with the failing step and the tail of its output; `Run` sends it as its `leaving` reason and returns it. Every command gets an explicit environment: `rootEnv` for `useradd` and `install`, and the job user's base environment for the rest. The tests run the steps against a fake `bootHost`, so they create no user and touch no `/nix`; the real thing is exercised only by running `loom worker` as root on a scratch machine.
