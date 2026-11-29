# worker

`loom worker`, the remote job worker: a process on another Linux machine that joins a daemon with a single-use token, takes the queue's remote-eligible build jobs one at a time, and reports each job's output and exit as if the job had run locally. The design is `docs/superpowers/specs/2026-11-28-remote-job-workers-design.md`.

## Files

- `worker.go` — the package doc and the limits every platform builds.
- `job_linux.go` — the job user, and one job: preparing it, running it, spooling its output and cancelling it. Linux only.

## Limits

| Constant | Value | Means |
|---|---|---|
| `prepareCap` | 15 min | preparing a job (the downloads, the checkout and `direnv allow`) may take this long, then the job is refused |
| `spoolCap` | 1 GiB | the most output a job may spool, then it is killed with `the log spool is full` |
| `cancelEscalation` | 10 s | a cancelled job has this long between SIGTERM and SIGKILL |
| `lowDisk` | 5 GiB | free space on the work directory's filesystem under which an idle worker drains and leaves |

## The spool

A job's output is copied into `<spool dir>/output.log` (mode 0600, in a 0700 directory), which the connection loop reads back at any byte offset with `Output` until the daemon has acknowledged it. The spool stops taking bytes at its limit (`spoolCap`): the first bytes are kept, the rest are dropped while the pipe keeps draining, and the job is stopped with the reason `the log spool is full` (`the log spool failed: <error>` when a write fails). A spool that already exists is refused rather than appended to or truncated.

## A job's environment

The environment a job runs in is built explicitly (`jobEnv`), never from the worker's own, which holds its credential and tunnel settings: the job user's `HOME`, `USER`, `LOGNAME`, `SHELL` (always `/bin/sh`, since the passwd database's shell is not read), a `PATH` with the job user's Nix profile first, `LANG=C.UTF-8` and `TMPDIR=/tmp`; then the offer's entries, in order, so an entry that repeats a base name wins; then `sched.Hints` for this machine's CPUs, which fills in each hint the offer does not carry (`CARGO_BUILD_JOBS`, `RUST_TEST_THREADS`, `NEXTEST_TEST_THREADS`, `MAKEFLAGS`, `NIX_BUILD_CORES`, `CMAKE_BUILD_PARALLEL_LEVEL`, `GOFLAGS`, `SCCACHE_CLIENT_SIDE`) and sets `LOOM_JOB`, so a job's own `RUST_TEST_THREADS=1` holds here as it does locally. The command is found on that `PATH`. The job leads its own session and process group, and its stdout and stderr share one pipe into the spool, so their order is kept. A command that cannot start is a job that has ended with code 127 and the reason in `Exit().Error`.

## Ending a job

`Cancel` sends SIGTERM to the job's process group, then SIGKILL to the whole group `cancelEscalation` later, whether or not the leader has died of the SIGTERM, so a member that traps SIGTERM does not outlive the job. The group is signalled through `sched.SignalGroup` and only while the job's leader is unreaped: `waitUntilExited` waits for the leader to end without reaping it, `settle` then waits (after a stop) for the SIGKILL, or sends it (after a normal end, to whatever the job left running in its group), and only then is the leader reaped, after which nothing is signalled. A stopped job's exit is therefore published `cancelEscalation` after the stop. A process the job started in a session of its own (sccache's server) is outside the group and survives; the output pipe it holds is given `outputDrain` and then dropped. Only the first stop acts, and its reason, when it has one, becomes `Exit().Error`: `the log spool is full` when the spool's limit ended the job, and `the job passed the <cap> cap` (written `90m`, `30s` or a Go duration) when the cap did. A plain cancel has no reason, and its exit has the signal that ended the job, `SIGTERM` or `SIGKILL`.
