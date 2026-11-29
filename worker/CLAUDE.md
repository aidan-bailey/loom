# worker

`loom worker`: the process that runs on another Linux machine, dials out to the daemon, takes the queue's remote-eligible build jobs one at a time, runs each as an unprivileged user in a checkout of the submitter's tree, and reports its output and exit back. `worker.go` holds what every platform builds (the limits); the job side is Linux-only.

## Rules when modifying this package

- **Keep everything that touches users, processes or signals in `_linux.go` files; `worker.go` builds on every platform.** The release builds Windows and CI does not, so a Linux-only call in `worker.go` breaks only the release. **Convention** — `GOOS=windows CGO_ENABLED=0 go build ./...` fails at release time.
- **Keep the spool's cap and keep draining past it (`spool.Write`): it takes every byte it is given, keeps the first `limit`, and stops the job once.** A job that writes without end fills the worker's disk; a spool that returned an error at the cap would stop the pipe's copier, leaving the job blocked on a full pipe until its SIGKILL, with nothing in the output to say why. **Enforced** by `TestSpool_TheCapKeepsTheFirstBytesAndStopsOnce`, `TestSpool_AWriteThatStraddlesTheCapKeepsWhatFits` and `TestSpool_AWriteErrorStopsTheJobAndKeepsDraining`.
- **Build a job's environment only from `baseEnv`, the offer's entries and `sched.Hints` (`jobEnv`), never from this process's environment, and find its command on that environment's `PATH` (`sched.ResolveCommand`).** The worker runs as root with its credential and tunnel settings around, and anything inherited reaches the repo's build scripts; a lookup on the worker's `PATH` finds another build than the job's Nix profile holds. **Enforced** by `TestLaunch_TheJobSeesOnlyTheBaseTheOfferAndTheHints`, `TestJobEnv_TheBaseThenTheOffersThenTheWorkersHints` and `TestLaunch_FindsTheCommandOnTheJobsPath`.

## Pointers

- [`README.md`](README.md) — the files, the limits and how a job runs.
- [`../docs/ARCHITECTURE.md`](../docs/ARCHITECTURE.md) — where this package sits.
