# internal/cli

The `loom workspace`, `loom account`, `loom session`, `loom web`, `loom sweep`, `loom job`, `loom watch` and `loom land-queue` subcommands, and the client half of `loom reset`: clients of the loom daemon. Each joins it as the TUI's startup join does, makes its request, prints the answer and exits. `core` imports `cmd`, so `cmd` cannot import the wire; these commands live here and `main.go` attaches them (`rootCmd.AddCommand(cli.WorkspaceCmd)`, `cli.AccountCmd`, `cli.SessionCmd`, `cli.WebCmd`, `cli.SweepCmd`, `cli.JobCmd`, `cli.WatchCmd`, `cli.LandQueueCmd`), with `workspace migrate` (`cmd.MigrateCmd`, direct under the lock) added under the workspace command.

## Files

| File | Holds |
|---|---|
| `join.go` | `Join` (the join seam `main.go` sets to `joinCLI`), `withDaemon`, `client` (`events`, `await`, `awaitReply`, `awaitStart`, `awaitSend`, `awaitInterrupt`, `request`; `ctx`, which ends a wait), `accountWait` |
| `workspace.go` | `WorkspaceCmd` and `add`, `list`, `remove`, `use`, `rename`, `status`, `remote`; `client.resolveWorkspace`, `client.served` |
| `session.go` | `SessionCmd` (built by `newSessionCmd`) and `list`, `new`, `send`, `interrupt`, `kill`, `pause`, `resume`; `findSession`, `client.launchOptions`, `sessionJSON` (the `--json` row) |
| `account.go` | `AccountCmd` and `add`, `login`, `list`, `use`, `sync`, `remove`; the environment guards and credential warnings |
| `web.go` | `WebCmd` (built by `newWebCmd`) and `enable`, `disable`, `pair`, `open`, `devices`, `revoke`, `status`; `client.awaitServing`, `servesAlready`, `webSettled`, `sameAddr`, `webDeviceJSON` (the `devices --json` row), `webWait` |
| `web_open.go`, `open_unix.go`, `open_windows.go` | `open` (built by `newWebOpenCmd`), `webLocalOrigin`, `defaultDesktopName`; the opener: `openBrowser` (the seam tests replace), `startBrowser`, `openerCommand` (the platform's command, in the `_unix.go` and `_windows.go` files), `waitOpener`, `openerWait` |
| `job.go` | `JobCmd` (built by `newJobCmd`) and `submit`, `cancel`; `claimFlags` (`submission`: the argv, directory, environment and `$LOOM_LAUNCH` a job is sent with; `--local`, `--remote` and `--env` are its placement and environment flags), `client.submitJob`, `client.awaitJob`, `ExitError` (a command's exit code, which `main.go` honours), the helpers the other files share |
| `worker.go` | `WorkerCmd` (built by `newWorkerCmd`) with `enroll` (prints the daemon's single-use token and the worker's command line) and the worker's own run (`serveWorker`: the refusals in order, then `worker.Run` with `cli.Build`; `workerRun`, `workerOS` and `workerEUID` are the seams tests replace) |
| `job_follow.go` | `run`, `wait`, `logs`; `jobFollower` (the follower of `run`, `wait` and `logs -f`), `jobOutcome` (a job's last line and exit code), `interruptible` and `notifySignals` (the interrupt), `tailOffset` |
| `job_list.go` | `list` and `writeJobList` |
| `job_unix.go`, `job_windows.go` | `signalExit` (the name of the signal that killed a job to the exit code 128 + its number, through `unix.SignalNum`, or the n of a `SIG<n>` name; the Windows stub maps none) |
| `sweep.go` | `SweepCmd` (built by `newSweepCmd`, with `--dry-run`, `--after` and `--verbose`) and `writeSweepReport` |
| `watch.go` | `WatchCmd` (built by `newWatchCmd`) and `on`, `off`, `status`, `dry-run`; `writeWatchStatus`, `writeWatchDryRun`, `writeWatchJSON`, `describeWatchAction` |
| `land_queue.go` | `LandQueueCmd` (built by `newLandQueueCmd`) and `on`, `off`, `add`, `list`, `show`, `retry`, `cancel`, `status`, `check`; `landQueueDo` (resolve the workspace, send, wait for the `Reply`'s `LandQueue` view), `writeLandQueueList`, `writeLandQueueStatus`, `writeLandQueueEntry` |
| `reset.go` | `Reset`, the client half of `loom reset` while a daemon runs |

## How a command runs

`withDaemon` calls `Join`, which starts the daemon when none runs (the newer build wins, `replaceGuard` applies), runs the command's function over the client and closes it. The client keeps a replica of the daemon's published state, so a read (`Registry`, `Workspaces`, `Views`, `AccountUsage`, `Web`) is answered locally and only a request crosses the wire. The notices the daemon gives the connection are written to stderr, except one naming the command's own request, which the command gets instead (`events`) and reports with the request's outcome. `main.go`'s `Join` dials as `rpc.RoleCLI`, so the daemon gives a command none of another client's request's notices (a phone's slash command) nor the backlog it keeps for the next TUI (the boot's notices).

The flow commands that wait (the run and draft engines, `flow run wait`, `flow draft wait`, `flow agent wait`, `flow wait wait`, `flow gates wait`) and `flow gates start` reach the daemon through `rejoin` (`rejoin.go`), which joins again with backoff after a loss. A join refused because the daemon is newer ends it at once: with `reexecOnUpgrade` (every caller but `flow gates start`, whose fresh nonce would queue a partly queued chain again) it first replaces the process with the daemon's executable (`reexecInto`, `reexec.go`), the path its hello names (`rpc.Hello.ExePath`), once that file is a regular file this user can execute and still hashes to the hello's `Exe`. The exec (`execProcess`: `syscall.Exec`, `reexec_unix.go`; unsupported on Windows) keeps the arguments and the PID, sets `LOOM_REEXEC` to the build's hash so a process refused again by that build fails fast, and, for a bounded wait, `LOOM_REEXEC_DEADLINE` so the new process stops at the old deadline (`waitDeadline`). The process reads both at startup and removes them from its environment (`takeReexecEnv`), so the jobs and agents it starts inherit neither. Where it can't re-execute, it returns a `daemonUpgradedError`, which each command turns into exit 125 naming what carries on with the new loom.

The run engine's judge effects on `runFX` live in `flow_run_judge.go`. `Manager` starts `flow:manager` as an agent run whose record keeps its prefix file (`AgentRecord.Prefix`, the spec at the run's base commit, passed as `--append-system-prompt-file`) and its plan (`AgentRecord.Plan`, the job's `LOOM_FLOW_PLAN`), so a retry and a resume pass both again; `Answers` and `AmendSpec` read and append the spec's `## Answers` section; `Dirty`, `CheckPlan`, `DropPlanEdit` and `Commit` run over the worktree's git and the run's plan. `flow run answer --key` refuses an answer to a question other than the open one, and `flow run resume --auto` is the daemon's automatic resume, once per loss, decided under the run's lock. `flow run start` stores the plan and spec as repo-relative paths (`repoRelative`), every `flow run` command works from the repository's top (`atRepoTop`), and `flow run show` and `wait` print the manager's ask, reading and recommendation (`printAsk`). The engine and `flow run cancel` commit the record's in-repo copy by pathspec (`writeRecord`); `flow run cancel` stops every agent run in flight, as the draft's does, since a lane partner works while the run is parked and a discussion turn is named after it.

`flow run discuss` and `flow draft discuss` (`flow_discuss.go`) queue one turn of a discussion of the open question, under the state's lock: the turn is a `flow:manager` agent run that resumes the newest session that held the question (the last turn with a session, else the manager step named by `Question.Manager`) with its prefix, or starts fresh from the spec at the base with the question's brief and only the headless preamble (`agentArgvWith`), never with a plan to edit. A follower, `flow agent follow`, a run job, waits on the turn and settles its report; `discuss` settles an ended last turn nobody followed and refuses while one replies. A turn whose follower or save fails is cancelled, and nothing is saved. Each `answer` cancels a turn still replying (`cancelTurn`).

`loom flow draft` (`flow_draft.go`) mirrors `loom flow run` over `<state>/drafts/<draft>.json`, and what the two share is written once in `flow_engine.go`: the state dir's lock with its refusal naming its command (`lockStateDir`), the engine queueing (`queueEngineJob`), the mode check (`checkAgentMode`), the refusal of a start while any run or draft hasn't ended (`lockStarts`, under `runs.lock` and then `drafts.lock`), the lost-engine test (`lostEngine`, `engineLost`, `waitEngine`, `liveEngine`), `resumeEngine`, `pipelineHandOff` and `handOff` (an `answer` or `resume` of a pipeline's engine state from a shell that is not the daemon's command and not under the record's launch asks the daemon, through `AnswerFlow` or `ResumeFlow`, with the engine dir's lock released first, instead of queueing the engine), `readAnswer`, `latestState`, `printParked` and `printQuestion`. The engine runs `flowdraft.Run` (`draftRun`, which tests replace) over a `draftFX` (`flow_draft_fx.go`). A draft's `answer` passes no HEAD with the answer (its tree is never clean), refuses `continue` on a `tree-moved` question unless only the plan file differs, and takes only `stop` and `continue` on a question whose `Last` flag is set (the engine's fifth round), and `wait`, `show` and the parked line offer only those two for it (`answerTakes`); its `cancel` stops every agent run in flight; its `start` takes an empty or absent drafts directory, and moves one an ended draft of the plan names aside to `<dir>.<draft>`.

`loom flow submit` (`flow_submit.go`) is the design session's command: it makes spec T2's checks in order (`$LOOM_LAUNCH`, the skeleton, the `**Budget:**` line, a clean tree with the plan and spec committed, the permission mode, the doctor, no repo roster of its own, the estimate within `flowpipe.MaxEstimate`), each an exit 2 that sends nothing, then sends `core.FlowSubmit` through `sendSubmit` (a refusal of the daemon is exit 2, a lost daemon 125) and prints that the first gate is on the board. Its two seams are `submitEstimate` (runs `plan_estimate.py`) and `sendSubmit` (`submitToDaemon`); it is not refused inside a process loom launched. `loom flow pipelines` lists the worktree's pipeline records (`<id>  <state>  <plan>`, `<file>  unreadable: <why>`) from the files, makes no pipelines directory and calls no daemon.

`flow_gate.go` holds the owner's gate commands, `loom flow approve`, `send-back --note`, `start` and `cancel`: each is refused (exit 2) inside any process loom launched (`launchedByLoom`: `LOOM_LAUNCH`, `LOOM_FLOW_AGENT`, `LOOM_FLOW_RUN`, `LOOM_JOB`, `LOOM_DAEMON_CHILD`) before the daemon is joined, finds the session whose worktree is the current one (`pickGateSession`, which counts no workspace terminal and compares canonical paths) and its live flow of the plan with a pipeline (`pickGateFlow`), and asks for the word through `AnswerFlow` with the key of the record's state (`gateKeyOf`); `cancel` of a record that has ended prints `nothing to cancel` and exits 0, and a send-back note that is empty, over 48 KiB or equal to a gate word is refused before any call. Its two seams are `findGateTarget` and `sendGateWord`.

| Command | Request or read |
|---|---|
| `workspace add` | `Register` |
| `workspace list` | `ReloadRegistry`, then `Registry` |
| `workspace remove` | `Unregister` |
| `workspace use` | `SetLastUsed` |
| `workspace rename` | `RenameWorkspace` |
| `workspace status` | `ReloadRegistry`, then `Workspaces` and `Views` |
| `workspace remote` | `ReloadRegistry`, then `GetWorkspaceRemote`, or `SetWorkspaceRemote` when `on`, `off`, `--env` or `--secret` is given, each a wait for its `Reply`; prints `Remote jobs: on\|off`, `Env: …` and `Secret patterns: …` |
| `account add` | `AddAccount`, then `claude auth login` in the command's terminal unless `--no-login` |
| `account login` | `claude auth login`, then a refresh of the daemon's auth |
| `account list` | `RequestUsageProbe` and a wait, then the published accounts and usage |
| `account use` | `SetDefaultAccount` |
| `account sync` | `RequestAccountsRefresh`, then a wait for each account's `AccountSync` report |
| `account remove` | `RemoveAccount` (with `force` for `--force`) |
| `reset` (`Reset`) | `Reset`, then a wait for its `Reply` |
| `session list` | `ReloadRegistry`, then `Views` |
| `session new` | `ReloadRegistry`, `ReloadAccounts`, then `Create` and a wait for its `Started` or its notices (`awaitStart`) |
| `session send` | `ReloadRegistry`, then `Send` and a wait for its `Reply` (queued) and, with `--wait`, its `Answered` or a notice (`awaitSend`) |
| `session interrupt` | `ReloadRegistry`, then `Interrupt` and a wait for its `Reply` (`awaitInterrupt`), printing whether a turn was cut |
| `session kill`, `pause`, `resume` | `ReloadRegistry`, then `Kill`, `Pause` or `Resume` and a wait for its `Reply` (`request`) |
| `web enable` | `ConfigureWeb` once (a repeat of the stored settings retries a failed bind, since every call bumps `Web().Rev`; nothing is sent when they are already served: `servesAlready`), then a wait up to `webWait` for a `Web()` past the `Rev` read before the call to report the address served, or an error (`awaitServing`) |
| `web disable` | `ConfigureWeb` with an empty `listen` and the stored origin |
| `web terminal on`, `web terminal off` | `Web()` first, nothing sent when the value is in force, else `SetWebTerminal`, whose refusal is printed as it stands |
| `web pair` | `PairDevice`; the code is printed as `XXXX-XXXX` with its expiry and the origin |
| `web open` | refused unless `Web()` is serving and `core.LocalOrigin` gives its address a local origin (`webLocalOrigin`), then `PairDevice`: a refusal `core.IsDeviceExists` reads as a paired name opens the plain URL with no code, any other refusal is the model's; the URL is printed, then handed to `openBrowser` (5 s wait, never killed, a failure reported and exit 0) |
| `web devices` | `Web().Devices` (read only; `--json` for a script) |
| `web revoke` | `RevokeDevice`, once per name for `--all` |
| `web status` | `Web()` (read only); the `Local:` row is `core.LocalOrigin` of the served address, shown only while serving (`none (<why>)` when it has no local origin); the `Terminal:` row is `WebView.Terminal`, shown always |
| `job submit` | `SubmitJob` and a wait for its `Reply` (`submitJob`), then for the replica to hold the job (`awaitJob`); prints where it stands |
| `job run` | `SubmitJob` without a message, then follows the job (`follow`) and exits with its code |
| `job wait` | follows an existing job (`follow`); an interrupt asks for a message (`NotifyJob`) when the job has an owner and has not ended |
| `job logs` | `Queue()` for the log's path, then the file on disk; `-f` follows until the job ends |
| `job list` | `Queue()` (read only) |
| `job cancel` | `CancelJob` with `CancelFromCLI`, then a wait for its `Reply` (`request`) |
| `sweep` | `SweepBuilds` (dry run with `--dry-run`, the threshold `--after` or else `build_sweep_after_hours`), then a wait for its `Reply`, whose `Sweep` report it prints |
| `watch on`, `off` | `ReloadRegistry`, then `SetWatch` and a wait for its `Reply` (`request`); prints `watch on: <workspace>` or `watch off: <workspace>` |
| `watch status` | `ReloadRegistry`, then `ReadWatch` and a wait for its `Reply`, whose `Watch` view it prints (`--json` for the view itself) |
| `watch dry-run` | `ReloadRegistry`, then `ReadWatch` with `dryRun`, then a wait for its `Reply`: the actions the next tick would take, none taken, the switch on or off (`--json` for the view) |
| `land-queue on`, `off` | `ReloadRegistry`, then `SetLandQueue` and a wait for its `Reply`; prints `land-queue on: <workspace>` or `land-queue off: <workspace>` |
| `land-queue add <commit> --branch <b>` | `AddLandQueue` (`--key`, `--pr`, `--packet <file>`, whose bytes go as they are once they parse as JSON); prints `queued entry N`, or `entry N already holds that commit` |
| `land-queue list`, `show <id>`, `status` | `ReadLandQueue`, whose `LandQueue` view it prints (`--json` for the view; `show --json` the entry) |
| `land-queue retry <id>`, `cancel <id>` | `RetryLandQueue`, `CancelLandQueue`; prints `retried entry N`, `cancelled entry N`, or `asked entry N to stop (it is <state>)` for the active one |
| `land-queue check [file]` | no daemon: `landq.ParseConfig` on the file (default: `loom-land.json` at the root of the repository holding the working directory); prints `<file>: ok, N checks`, or the parser's error on stderr and exits 1 |
| `worker enroll` | `EnrollWorker`, then a wait for its `Reply`, whose `Enrollment` it prints as `Enrollment token (single use, expires HH:MM): <token>` and `On the worker, as root: loom worker --daemon <origin> --join <token>` |

`loom worker` itself joins no daemon over the rpc socket: it is the worker, a Linux-only client of the web layer over HTTPS and a WebSocket (`worker.Run`); off Linux it prints `workers run only on Linux` and exits 1, and without root (and without `--no-bootstrap`) it refuses with `run as root, or pass --no-bootstrap`.

A command waits for a round the daemon runs by its data, not by the next event, for up to `accountWait`; a request with a `ReqID` waits for its `Reply`. The daemon probes usage only once an extra account exists, so `account list` with only the default account shows no usage.

## Tests

The commands run against a daemon served in process (`serveDaemon`, `daemon_test.go`): `Join` returns an in-process client over a booted model, and a test asserts the model's state after the request, not the files. `testmain_test.go` isolates the loom dirs and the Claude config dir. `workspace_test.go`, `account_test.go`, `reset_test.go`, `session_test.go`, `web_test.go` and `sweep_test.go` hold the commands' tests, and `loom_context_test.go` checks the `loom session` and `loom job` commands and flags the loom-context prompt teaches (the web tests play the web layer themselves through `*core.Loop`'s `core.WebHost` methods: `webLayer`, `webDevice`); the session tests that start sessions run the daemon on a private real tmux server (`serveDaemonLive`) with a fake `claude` (`fakeAgent`) in a committed repository (`liveWorkspace`); `e2e/clients_test.go` runs them against real builds.

The job tests (`job_test.go`) use the same test daemon, with its jobs started through this test binary as their shim (`serveDaemon` installs `sched.TestRunner()` before the model boots, with `sched.MaybeRunTestShim()` first in `TestMain`), so a job is a real process group that the daemon settles on its 3 s queue gate; they wait for an end through the daemon's view (`waitFinished`) and deliver the follower's interrupt through `notifySignals`. `e2e/job_test.go` restarts a real daemon under a running job.
