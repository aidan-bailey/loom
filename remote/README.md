# remote

The code a loom worker and the daemon share for remote job workers, which let a `loom worker` on another machine take the queue's build jobs. The design is `docs/superpowers/specs/2026-11-28-remote-job-workers-design.md`.

## Files

- `wire/wire.go` — the frames of the worker's WebSocket, the bodies of the join request, and `Frame.Validate`. Standard library only.
- `env.go` — `Env`, the environment allowlist; `SecretFile`, `DefaultSecretPatterns` and `ValidPattern`, the secret-file check; `RepoKey`, a repo's checkout name on a worker.
- `snapshot.go` — `TakeSnapshot` (daemon) and `ApplySnapshot` (worker), which carry a checkout's state to a worker's checkout, and `HeldCommit`, the commit a worker's checkout holds.

## The frames

One WebSocket text message is one `Frame`: a `Type` and the payload that type names.

| Constant | Sent by | Payload | Says |
|---|---|---|---|
| `TypeHello` | worker | `Hello` | its first frame: build, architecture, CPUs, memory, free disk, the commit it holds for each repo (`Heads`) and the job it still holds (`Held`) |
| `TypeState` | worker | `State` | bootstrapping, idle or draining (`StateBootstrapping`, `StateIdle`, `StateDraining`), with a reason |
| `TypeAccepted`, `TypeStarted` | worker | `JobRef` | an offer taken; its process started |
| `TypeRefused` | worker | `Refused` | an offer declined, with the reason |
| `TypeChunk` | worker | `Chunk` | output at a byte offset |
| `TypeExit` | worker | `Exit` | how the job ended |
| `TypeLeaving` | worker | `Reason` | the worker is leaving |
| `TypeWelcome` | daemon | `Welcome` | the worker's ID and its limits |
| `TypeOffer` | daemon | `Offer` | a job to run |
| `TypeAck` | daemon | `Ack` | the output held up to an offset; with `Exit`, the exit as well |
| `TypeCancel` | daemon | `JobRef` | stop the job |
| `TypeDrain` | daemon | `Reason` | finish the job and leave |

The join request and its answer are `JoinRequest` and `JoinResponse`.

## Bounds

A frame is at most `MaxFrame` bytes of JSON and a chunk carries at most `MaxChunk` bytes of output. `Frame.Validate` also requires that the payload the type names is set and no other is, and that no attempt or offset is negative. Every error starts `frame: `.

## Encoding

`Encode` validates a frame and returns its JSON, refusing one over `MaxFrame`. `Decode` is its inverse: it refuses a payload over `MaxFrame` before parsing it, data after the frame (white space is fine) and an invalid frame, and it ignores a field it does not know, so an older worker still reads a newer daemon's frames.

## Environment and secrets

`Env` builds a job's environment for the worker from the submitter's: it keeps the entries whose name starts with `CARGO_`, `RUST` or `NEXTEST_`, `TERM`, and the names the submitter or the workspace asked for. Names ending `_HOME`, `_DIR`, `_PATH`, `_WRAPPER`, `_LINKER`, `_RUNNER`, `_TOKEN` or `_ROOT`, names starting `CARGO_REGISTRY_`, `CARGO_REGISTRIES_` or `CARGO_HTTP_`, and `RUSTC`, `RUSTDOC`, `CARGO`, `CARGO_BUILD_RUSTC`, `CARGO_BUILD_RUSTDOC` and `RUSTUP_TOOLCHAIN`, stay behind unless asked for by name: they name the submitter's own paths, tools and credentials. Every other entry stays behind.

`SecretFile` finds the first path whose base name matches `DefaultSecretPatterns` (`.env*`, `*.pem`, `*.key`, `id_*`, `credentials*`) or one of a workspace's own patterns, which add to the defaults and never replace them. A workspace's patterns are checked with `ValidPattern` (at most `MaxPatterns` of them, each at most 256 bytes, with no `/` since a pattern matches a file's base name, and well formed for `path.Match`).

`RepoKey` is the root's base name, a dash and the first 8 hex digits of the SHA-256 of the root: the directory name of a repo's checkout under the worker's work dir. Callers pass the main worktree's top, so every worktree of a repo shares one checkout.

## Snapshots

A worker keeps one checkout per repo (`RepoKey`) and records the commit it last ran in `refs/loom/last`, so `git gc` keeps it. `HeldCommit` reads that ref: the worker reports it in its hello, and the daemon bundles `HEAD` against it. Every git command in `snapshot.go` is built by `internalexec.GitCommand`.

`TakeSnapshot` writes two files into the directory it is given, `head.bundle` (absent when the worker already holds `HEAD`, or a commit that contains it) and `changes.patch` (the uncommitted and untracked changes, binary-safe, an empty file when there are none). It lists the untracked files that are not ignored first, and an `.env` or a `*.pem` among them (or a match for the workspace's own patterns) refuses the job with a `*SecretFileError` before anything is written; the files the patch adds (a staged one, or one created since the listing) are checked again before the patch is written, and an untracked nested repository among them (which a patch would record as a gitlink, an empty directory on the worker) refuses the job with `ErrNestedRepo`. The bundle must hold the commit the snapshot resolved, or the snapshot fails with `HEAD moved during the snapshot`. The patch is built in a temporary index in that directory, seeded with a copy of the checkout's own index (`read-tree HEAD` when it has none), so the checkout's index is only read, never written or refreshed. The daemon gives the snapshot its directory `<job dir>/source/<attempt>/`, one directory an attempt, so a requeued attempt never overwrites files an older one still serves; nothing removes that directory.

A snapshot is bounded: the untracked files and the modified tracked files (listed with `git diff-index`, which never writes the checkout's index) together are at most `MaxPatchBytes` (256 MiB), checked before any is hashed and again on the written patch, and a bundle is at most `MaxBundleBytes` (2 GiB), estimated before it is written and checked again once it is. A snapshot over either returns an error wrapping `ErrTooBig` (`the bundle is [about ]<n> bytes` or `the changes are <n> bytes`), and the job runs locally.

`ApplySnapshot` rebuilds the state on the worker, in a checkout it makes with `git init` when it is absent: it fetches the bundle's `HEAD` when there is a bundle, checks out the commit detached with `--force`, resets hard, cleans untracked files with `-fd` (never `-x`, so an ignored `target/` survives from job to job), applies the patch when it is not empty, and moves `refs/loom/last`. A `prep` function, when given, is applied to every git command before it runs; the worker uses it to run git as the job user. `direnv allow` is the worker's.
