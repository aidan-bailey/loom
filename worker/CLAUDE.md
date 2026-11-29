# worker

`loom worker`: the process that runs on another Linux machine, dials out to the daemon, takes the queue's remote-eligible build jobs one at a time, runs each as an unprivileged user in a checkout of the submitter's tree, and reports its output and exit back. `worker.go` holds what every platform builds (the limits); the job side is Linux-only.

## Rules when modifying this package

- **Keep everything that touches users, processes or signals in `_linux.go` files; `worker.go` builds on every platform.** The release builds Windows and CI does not, so a Linux-only call in `worker.go` breaks only the release. **Convention** — `GOOS=windows CGO_ENABLED=0 go build ./...` fails at release time.

## Pointers

- [`README.md`](README.md) — the files, the limits and how a job runs.
- [`../docs/ARCHITECTURE.md`](../docs/ARCHITECTURE.md) — where this package sits.
