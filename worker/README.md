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
