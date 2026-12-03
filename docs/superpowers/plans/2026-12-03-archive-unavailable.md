# Archive Unavailable Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When loom's archive dir can't be written, Weaver's chat export still gets a zip, and loom shows a lasting warning in the TUI and on the phone until archiving works again.

**Architecture:**
- `claudetmp` marks every error from the archive side with a sentinel.
- `session` refuses a missing configured root, tracks failures per archive base, probes a failing base, and
  falls back to `<configDir>/archive/exports/` for an export.
- `core` publishes the tracker as `ModelView.Archive` and probes on a gated job. A passing probe requests sweeps.
- The TUI's account strip and the phone's fleet view show the warning.

**Tech Stack:** Go (stdlib `archive/zip`), Bubble Tea/lipgloss, React + Zustand (the PWA under `internal/web/ui/`), pnpm.

**Spec:** `docs/superpowers/specs/2026-12-03-archive-unavailable-design.md`

## Global Constraints

- **Chat archive paths** come only from `ClaudeChatArchiveDir`, and scratchpad archive paths only from
  `ClaudeTmpArchiveDir`.
- **The fallback zip's path** comes from one function, `chatExportPath`.
- **Fallback paths and names.** The fallback lives at `<configDir>/archive/exports/<name>.zip`, where `<name>` is
  `chatArchivePath`'s file name. Its manifest's `Reason` is `export-fallback`, and its new manifest field is
  `archive_error` (`omitempty`).
- **Response header:** `Loom-Chat-Archive: fallback`, only when the zip is the fallback.
- **Error and warning text.** The missing-root error is
  `the archive dir <root> does not exist (is its drive mounted?)`. The warning text is
  `archives failing since <HH:MM>: <error>`, with ` (+N more)` appended when more than one base fails.
- **Probe interval:** 10 minutes.
- **The JSON only grows.** `snapshot.archive` is `{failing, dir, error, since}` or null. The stream event is
  `archive`.
- **New wire fields need no `rpc.Protocol` bump.**
- **Never edit generated files.** `go generate ./core/rpc`; `go test ./core/rpc -run TestProtocolReference -update`;
  `go generate ./internal/web`; `pnpm -C internal/web/ui run build` for `internal/web/dist/`.
- **Heavy work goes through the loom queue.** Builds and tests run via `loom job run -d "<what>" -- <cmd>`.
  Go tests run with `CGO_ENABLED=0`.
- **CLAUDE.md budgets.** `core/CLAUDE.md` and `internal/web/CLAUDE.md` have no room: add no rule there, or pay for
  it by moving text into a `docs/claude/` guide.
- **Commits.** Stage and commit by explicit path only. Messages are conventional and scoped, ending with
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **The drive vanishes part-way through a zip.** A write error inside `addTree` must count as destination-side:
   fallback served, warning raised. Task 1's `TestSnapshot_AWriteThatFailsPartWayIsDestinationSide`.
2. **`claude_tmp_archive_dir` names a file, not a folder.** It reads as unavailable, nothing is created beneath it,
   and the error names it. Task 1's `TestArchiveRoot_AFileIsUnavailable`.
3. **A real export after an outage.** The real zip is served without the header, and the fallback is deleted only
   once the real zip holds all its entries. Task 2's `TestExportChat_ARealExportAfterAnOutageDropsTheFallback`.
4. **The probe passes but the sweep's writes fail again** (a full disk, say). The warning comes back on the next
   failure and doesn't stay cleared. Task 3's `TestArchiveHealth_AFailureAfterAPassingProbeRaisesItAgain`.
5. **A long error in a narrow terminal with one account.** The strip still shows and still leads with
   `⚠ archives failing`. Task 4's `TestAccountStrip_AWarningShowsTheStripWithOneAccount` (narrow-width case).

---

### Task 1: The archive side fails visibly (claudetmp marking, root guard, health tracker, probe, sweep retry)

**Files:**
- Modify: `session/claudetmp/snapshot.go`, `session/claudetmp/archive.go`: the sentinel, marking, and
  `Manifest.ArchiveError`.
- Create: `session/claudetmp/dest.go`: `ErrDestination`, `DestinationError`, `IsDestination`, `destWriter`.
- Create: `session/archive_health.go`: the root guard, `archiveBase`, the tracker and `ProbeArchive`.
- Modify: `session/claude_chat.go` (`archiveClaudeChat`) and `session/claude_tmp.go` (`archiveClaudeTempDir`,
  `SweepClaudeTemp`): the guard, recording, log levels, and `sweepFailedDirs` keeping source-side failures only.
- Modify: `config/README.md`, `USAGE.md` (the `claude_tmp_archive_dir` row and the two archive sections): loom
  creates the folders under the root, never the root itself.
- Test: `session/claudetmp/dest_test.go`, `session/archive_health_test.go`, `session/claude_tmp_test.go`.

**Interfaces:**
- Produces in package `claudetmp`:
  - `var ErrDestination error`
  - `func DestinationError(err error) error`: keeps `err.Error()` unchanged; `errors.Is` matches both
    `ErrDestination` and `err`; nil stays nil.
  - `func IsDestination(err error) bool`
  - `Manifest.ArchiveError string` (json `archive_error,omitempty`)
- Produces in package `session`:
  - `type ArchiveFailure struct { Base, Err string; Since time.Time; Failures int }`
  - `func ArchiveFailures() []ArchiveFailure`: a copy, oldest `Since` first, then `Base`.
  - `func ProbeArchive(base string) error`: nil clears the base's entry.
  - `func archiveBase(configDir string) string`: the configured root, else `<configDir>/archive`.
  - `func checkArchiveRoot() error`: nil when no root is configured or the root is a folder; otherwise a
    `DestinationError`.
  - `func recordArchive(base string, err error) (startsStretch bool)`

- [ ] **Step 1: Write the failing tests**
  - `TestDestinationError_KeepsTextAndMatchesBoth`:
    - `DestinationError(e).Error() == e.Error()`
    - `errors.Is(_, ErrDestination)` and `errors.Is(_, e)`
    - `DestinationError(nil) == nil`
  - `TestSnapshot_ArchiveSideFailuresAreDestination`:
    - Make the archive dir's parent a file. `Snapshot` fails, and `IsDestination(err)` holds.
    - Make `src` missing. The error is not destination.
  - `TestSnapshot_AWriteThatFailsPartWayIsDestinationSide`:
    - Swap `openArchiveFile` for a file whose `Write` fails after N bytes. `IsDestination(err)` holds.
    - Use a `src` holding a 1 MiB file, so the failure lands inside `addTree`.
  - `TestArchiveAs_ArchiveSideFailuresAreDestination`: the same as the first Snapshot test, for `ArchiveAs`.
  - `TestManifest_ArchiveErrorIsOmittedWhenEmpty`: marshal a `Manifest{}`. The output has no `archive_error`.
  - `TestArchiveRoot_AMissingRootIsNeverCreated`:
    - Configure a root that doesn't exist (global `config.json` in the isolated dir).
    - `archiveClaudeChat` fails with `IsDestination`, and the error text equals
      `the archive dir <root> does not exist (is its drive mounted?)`.
    - The root still doesn't exist afterwards.
    - `archiveClaudeTempDir` behaves the same.
  - `TestArchiveRoot_AFileIsUnavailable`: the configured root is a regular file. Both archives fail as destination,
    the error names the root, and nothing is created.
  - `TestArchiveRoot_NoRootCreatesTheDefaults`: with no root configured, a chat snapshot creates
    `<configDir>/archive/chats/` as before.
  - `TestArchiveHealth_TracksByBase`:
    - A destination failure for a chat and one for a scratchpad, under one configured root, make one entry with
      `Failures == 2`.
    - A source-side failure makes none.
    - A success under the base clears the entry.
  - `TestArchiveHealth_LogsWarnOncePerStretch`: `recordArchive` returns `true` for the first failure of a stretch
    only, and `true` again after a success and a new failure.
  - `TestProbeArchive`:
    - A missing configured root fails and keeps the entry.
    - Once the root exists, the probe passes, clears the entry, and leaves no temp file behind.
    - A default base (`<configDir>/archive`) that is missing is created and passes.
  - `TestSweepClaudeTemp_RetriesADestinationFailure`:
    - The first sweep with a missing root fails the dir.
    - Create the root. The second sweep in the same process archives it.
  - `TestSweepClaudeTemp_SkipsASourceFailureForTheRun`: keeps today's skip for an unreadable source.

- [ ] **Step 2: Run them to verify they fail**
  - Run:
    `loom job run -d "session tests (red)" -- env CGO_ENABLED=0 go test ./session/claudetmp/ ./session/ -run 'Destination|ArchiveSide|PartWay|ArchiveError|ArchiveRoot|ArchiveHealth|ProbeArchive|SweepClaudeTemp_Retries|SweepClaudeTemp_Skips'`
  - Expected: FAIL, because the undefined symbols don't compile.

- [ ] **Step 3: Implement `claudetmp` marking**
  - `destError` has an `Unwrap() []error` returning `{ErrDestination, err}`.
  - `destWriter` wraps the `archiveFile`, and its `Write`/`Sync`/`Close` errors go through `DestinationError`.
  - In `Snapshot` and in `Archive`/`ArchiveAs`, mark: `MkdirAll`; `openArchiveFile`; moving an unreadable previous
    zip aside; `zw.Copy` while carrying entries forward; `zw.Close`; `Sync`; `Close`; the rename; `Chtimes`.
  - Reads of `src` stay unmarked.

- [ ] **Step 4: Implement the guard, the tracker and the probe in `session/archive_health.go`**
  - **The tracker** is a mutex-guarded `map[string]*ArchiveFailure`.
  - **`recordArchive`:**
    - On nil, it deletes the entry, logging `archive.recovered` at INFO when there was one.
    - On a destination error, it raises the entry or bumps it, updating `Err`. When it starts a stretch it logs
      `archive.unavailable` at WARN (fields: `base`, `err`).
    - On any other error it does nothing.
  - **Logger:** `log.For("archive")`.
  - **The callers:**
    - `archiveClaudeChat` and `archiveClaudeTempDir` call `checkArchiveRoot` first, then `recordArchive`.
    - Their existing `*.archive_failed` WARN line drops to DEBUG for a destination failure that did not start a
      stretch.
  - **`ProbeArchive`:**
    - The configured root must exist and be a folder.
    - A default base gets `os.MkdirAll(base, 0o700)`.
    - It then runs `os.CreateTemp(base, ".loom-probe-*")`, closes and removes the file.
    - On success it calls `recordArchive(base, nil)`.
  - **`SweepClaudeTemp`** stores into `sweepFailedDirs` only when `!claudetmp.IsDestination(err)`.
    `archiveClaudeTempDir` already returns the error.

- [ ] **Step 5: Run the tests to verify they pass**
  - Run the Step 2 command.
  - Expected: PASS.
  - Then run `loom job run -d "session suite" -- env CGO_ENABLED=0 go test ./session/...`.
  - Expected: PASS.

- [ ] **Step 6: Update the docs.**
  - `config/README.md`'s `ClaudeTmpArchiveDir` entry and `USAGE.md`'s table row and archive sections say the
    root must exist: loom creates the folders under it, never the root. While the root is missing, archives fail
    and loom warns.
  - `USAGE.md`'s `~/claude-archives` example gains "create the folder first".

- [ ] **Step 7: Commit**

```bash
git add session/claudetmp/dest.go session/claudetmp/dest_test.go session/claudetmp/snapshot.go session/claudetmp/archive.go session/archive_health.go session/archive_health_test.go session/claude_chat.go session/claude_tmp.go session/claude_tmp_test.go config/README.md USAGE.md
git commit -m "feat(session): mark archive-side failures, refuse a missing archive root, track failing archive bases" -- <the same paths>
```

---

### Task 2: The export falls back

**Files:**
- Modify: `session/claude_chat.go`: `ExportChat`, `ChatArchive`, `chatExportPath`, the cleanup in
  `archiveClaudeChat`, and the exports dir purge in `SweepClaudeChats`.
- Modify: `session/claudetmp/archive.go`: `ChatExportDir`, `ZipEntryNames`.
- Modify: `docs/ARCHITECTURE.md`: a persistent-state row for `archive/exports/`.
- Test: `session/claude_chat_test.go`, `session/claudetmp/snapshot_test.go`.

**Interfaces:**
- Consumes: `claudetmp.IsDestination`, `checkArchiveRoot` and `Manifest.ArchiveError` from Task 1.
- Produces:
  - `session.ChatArchive.ArchiveErr string`: empty for the real archive.
  - `func claudetmp.ChatExportDir(configDir string) string`: `<configDir>/archive/exports`.
  - `func claudetmp.ZipEntryNames(zipPath string) (map[string]bool, error)`: entry names, without
    `ManifestName`.
  - `func chatExportPath(configDir, src string) string`

- [ ] **Step 1: Write the failing tests**
  - `TestExportChat_FallsBackWhenTheArchiveIsUnavailable`:
    - The configured root is missing.
    - `ExportChat` returns `Path == chatExportPath(cfg, src)`, and `ArchiveErr` contains `does not exist`.
    - The zip's manifest has `reason == "export-fallback"` and `archive_error == ArchiveErr`.
    - The tracker gets no entry from the fallback write (its count is unchanged by the fallback).
  - `TestExportChat_ASecondFallbackWithNothingChangedWritesNothing`: the fallback zip's mtime is unchanged after a
    second `ExportChat`.
  - `TestExportChat_ASourceFailureIsStillRefused`: an unreadable source file under `src` gives an error and no
    fallback file.
  - `TestExportChat_BothFailingNamesBoth`:
    - The root is missing, and `<configDir>/archive` is a regular file.
    - The error contains both the root's error and the fallback's error.
  - `TestExportChat_ARealExportAfterAnOutageDropsTheFallback`:
    - Export with the root missing; the fallback exists.
    - Create the root and export again.
    - `ArchiveErr == ""`, `Path == chatArchivePath`, and the fallback file is gone.
  - `TestArchiveClaudeChat_KeepsAFallbackHoldingAnEntryTheArchiveLacks`:
    - The fallback holds `gone.jsonl`, which is not in `src`.
    - After a successful real snapshot, the fallback is still there.
  - `TestSweepClaudeChats_PurgesStaleExportPartials`: a `.partial` in `exports/` older than `sweepPartialAge` is
    removed.

- [ ] **Step 2: Run them to verify they fail**
  - Run:
    `loom job run -d "export fallback tests (red)" -- env CGO_ENABLED=0 go test ./session/ -run 'ExportChat|KeepsAFallback|PurgesStaleExportPartials'`
  - Expected: FAIL.

- [ ] **Step 3: Implement the fallback in `ExportChat`**
  - When `archiveClaudeChatFn` fails with `claudetmp.IsDestination(err)`:
    - Call `claudetmp.Snapshot(src, chatExportPath(...), Manifest{Worktree, Reason: "export-fallback", ArchiveError: err.Error()})`
      directly. It must not go through `archiveClaudeChat`, so the fallback is never tracked.
    - Return `ChatArchive{Path, Name, Bytes, ArchiveErr: err.Error()}`.
  - When the fallback fails too, return
    `fmt.Errorf("could not export the chats of %s: %v; the fallback failed too: %w", title, archErr, fbErr)`.
  - A non-destination error is refused as today.

- [ ] **Step 4: Implement the cleanup and the purge**
  - On success in `archiveClaudeChat` (written or unchanged), if `chatExportPath` exists:
    - Drop it when `ZipEntryNames(export) ⊆ ZipEntryNames(real)`.
    - Otherwise log `claudechat.export_kept` at INFO.
  - `SweepClaudeChats` also runs `claudetmp.PurgePartials(claudetmp.ChatExportDir(configDir), sweepPartialAge)`.
  - `docs/ARCHITECTURE.md` gains the row
    `archive/exports/` | a chat export's fallback zip while the archive dir is unavailable, deleted once the real
    archive holds it.

- [ ] **Step 5: Run the tests to verify they pass**
  - Run the Step 2 command, then
    `loom job run -d "session suite" -- env CGO_ENABLED=0 go test ./session/...`.
  - Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git commit -m "feat(session): an export falls back to the workspace's own disk when the archive dir is unavailable" -- session/claude_chat.go session/claude_chat_test.go session/claudetmp/archive.go session/claudetmp/snapshot_test.go docs/ARCHITECTURE.md
```

---

### Task 3: The model publishes archive health and probes it

**Files:**
- Modify: `core/state_views.go`: `ArchiveView`, and `ModelView.Archive` with its Clone.
- Modify: `core/state_publish.go`: `modelView` includes `m.archive`.
- Create: `core/archive_health.go`: `refreshArchiveHealth`, `maybeArchiveProbe`, the probe job and its delivery,
  and `ArchiveHealth()`.
- Modify: `core/model.go` (the `archive ArchiveView` field), `core/gate.go` (the `gateArchiveProbe` kind, its
  name `archive_probe`, and the `archiveProbeInterval` entry), `core/tick.go` (calls in `tickInst`), and
  `core/iface.go` (`ArchiveHealth() ArchiveView // rpc:local`).
- Modify: `core/loop_core.go`, `core/rpc/replica.go`, and the generated `core/rpc/methods_gen.go` and
  `docs/specs/protocol.md`. Follow `docs/claude/adding-a-core-method.md`.
- Test: `core/archive_health_test.go`, `core/gate_test.go` (cases for the new kind), `core/state_views_test.go`
  (a Clone case and a model-vs-view case), and `core/rpc/client_test.go` (a replica case).

**Interfaces:**
- Consumes: `session.ArchiveFailures()` and `session.ProbeArchive(base)` from Task 1.
- Produces:
  - `type ArchiveView struct { Failing int; Dir, Err string; Since time.Time }`, the zero value meaning healthy.
  - `Core.ArchiveHealth() ArchiveView`
  - `ModelView.Archive`
  - `const archiveProbeInterval = 10 * time.Minute`

- [ ] **Step 1: Write the failing tests**
  - `TestArchiveHealth_FollowsTheTrackerOnTheTick`:
    - With a failure recorded in session's tracker (use the session seams, or a missing configured root and a
      real `archiveClaudeChat` call through the exported path), `Tick()` sets `ArchiveHealth().Failing == 1`,
      `Dir == <root>` and `Since` equal to the failure's time.
    - Once the failure clears, the next `Tick()` zeroes it.
  - `TestArchiveProbe_RunsOnlyWhileFailingAndAtMostOncePerInterval`:
    - With no failures, `maybeArchiveProbe()` dispatches nothing.
    - With a failure, it dispatches once.
    - A second call within `archiveProbeInterval` dispatches nothing.
  - `TestArchiveProbe_AFailingProbeRequestsNoSweep`: deliver a probe result with no passes. No
    `claudeTmpPending` entry is added.
  - `TestArchiveProbe_APassingProbeClearsAndSweepsEveryWorkspace`:
    - Two served workspaces.
    - Deliver a probe result where the base passed. `ArchiveHealth().Failing == 0`, and `claudeTmpPending` holds
      both workspaces' config dirs.
  - `TestArchiveHealth_AFailureAfterAPassingProbeRaisesItAgain`: pass, then record a destination failure, then
    `Tick()`. `Failing == 1`.
  - Add `gateArchiveProbe` to the kind lists of `TestGatedDeliveryDisarmsFirst` and
    `TestProductionGatedJobsYieldOneResult`.
  - Add the `Archive` field to `TestModelView_CloneKeepsEveryField`'s fixture.
  - Add an `ArchiveHealth` case to `TestStateViews_AnswerAsTheModel` and `TestReplica_AnswersAsTheModel`.

- [ ] **Step 2: Run them to verify they fail**
  - Run:
    `loom job run -d "core archive tests (red)" -- env CGO_ENABLED=0 go test ./core/ ./core/rpc/ -run 'ArchiveHealth|ArchiveProbe|Gated|CloneKeepsEveryField|AnswerAsTheModel|AnswersAsTheModel'`
  - Expected: FAIL.

- [ ] **Step 3: Implement**
  - **`refreshArchiveHealth()`** runs on the loop. It reads `session.ArchiveFailures()` and stores
    `ArchiveView{Failing: len, Dir: f[0].Base, Err: f[0].Err, Since: f[0].Since}` in `m.archive`. The view is
    published through `modelView()`.
  - **`maybeArchiveProbe()`:**
    - `dispatchGated(gateArchiveProbe, time.Now(), build)`.
    - `build` returns nil when `len(session.ArchiveFailures()) == 0`. Otherwise it captures the bases and returns
      a background job calling `session.ProbeArchive` for each, and returning `archiveProbeResult{passed []string}`.
  - **`deliverArchiveProbe`:** when anything passed, it runs `refreshArchiveHealth()` and calls
    `m.requestClaudeTmpSweep(ws, ws.configDir())` for every `ws` in `m.workspaces` with a non-empty config dir.
  - **The tick:** `tickInst` calls `m.refreshArchiveHealth()`, then `m.maybeArchiveProbe()`, beside
    `maybeClaudeTmpSweep`.
  - **Wire and docs:**
    - `go generate ./core/rpc`, then
      `loom job run -d "protocol ref" -- env CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update`.
    - Follow the core-method guide for the `Loop` forward and the replica answer.
    - `core/README.md` notes `ModelView.Archive` and the probe.

- [ ] **Step 4: Run the tests to verify they pass**
  - Run the Step 2 command, then
    `loom job run -d "core suite" -- env CGO_ENABLED=0 go test ./core/...`.
  - Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(core,rpc): publish archive health and probe a failing archive base every 10 minutes" -- core/state_views.go core/state_publish.go core/archive_health.go core/archive_health_test.go core/model.go core/gate.go core/gate_test.go core/tick.go core/iface.go core/loop_core.go core/rpc/replica.go core/rpc/methods_gen.go core/rpc/client_test.go core/state_views_test.go core/README.md docs/specs/protocol.md
```

---

### Task 4: The TUI's account strip shows the warning

**Files:**
- Modify: `ui/account_strip.go`: `Height` is 1 when there are 2 or more accounts or a warning is set. Update the
  `SetWarning` doc.
- Modify: `app/accounts.go`: `archiveWarning`, and `stripWarning` joining both warnings with `" · "`, used where
  `SetWarning` is called today.
- Modify: `app/core_glue.go`: on `core.ModelChanged`, `syncStripWarning()` returns `tea.RequestWindowSize` when the
  strip's height changed.
- Test: `ui/account_strip_test.go`, `app/accounts_warnings_test.go`, `app/top_chrome_test.go`.

**Interfaces:**
- Consumes: `Core.ArchiveHealth() ArchiveView` from Task 3.
- Produces:
  - `func (m *home) archiveWarning() string`: `""` when healthy; otherwise
    `"archives failing since " + Since.Local().Format("15:04") + ": " + Err`, prefixed with `Dir + ": "` when
    `Err` doesn't contain `Dir`, and with `" (+N more)"` appended for `Failing > 1`.
  - `func (m *home) syncStripWarning() tea.Cmd`

- [ ] **Step 1: Write the failing tests**
  - `TestAccountStrip_AWarningShowsTheStripWithOneAccount`:
    - One account and `SetWarning("x")`: `Height() == 1`, and the render starts with ` ⚠ x`.
    - `SetWarning("")`: `Height() == 0`.
    - At width 30 with a 200-char warning, the render starts with ` ⚠ archives failing`.
  - `TestArchiveWarning_TheModelsHealthDecides`:
    - The model has a failing base (missing root plus one archive attempt, then a tick through the harness).
    - `archiveWarning()` starts with `archives failing since ` and contains `does not exist (is its drive mounted?)`.
    - With `Failing == 2` it ends with ` (+1 more)`.
  - `TestStripWarning_ShowsBothWarnings`: with both a credential override and an archive failure, the strip text
    contains both, joined by ` · `.
  - `TestTopChromeHeight_CountsTheStripForAWarning`: one account and an archive warning give `topChromeHeight()`
    one row more than without it.

- [ ] **Step 2: Run them to verify they fail**
  - Run:
    `loom job run -d "tui warning tests (red)" -- env CGO_ENABLED=0 go test ./ui/ ./app/ -run 'AccountStrip_AWarning|ArchiveWarning|StripWarning|TopChromeHeight_CountsTheStripForAWarning'`
  - Expected: FAIL.

- [ ] **Step 3: Implement** the `Height` change, `archiveWarning`, `stripWarning` and `syncStripWarning`.
  `refreshAccountViews` calls `SetWarning(m.stripWarning())`, and the `ModelChanged` case returns
  `m.syncStripWarning()`.

- [ ] **Step 4: Run the tests to verify they pass**
  - Run the Step 2 command, then
    `loom job run -d "tui suites" -- env CGO_ENABLED=0 go test ./ui/... ./app/...`.
  - Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(app,ui): the account strip warns while archives are failing" -- ui/account_strip.go ui/account_strip_test.go app/accounts.go app/core_glue.go app/accounts_warnings_test.go app/top_chrome_test.go
```

---

### Task 5: The web layer: the fallback header, the snapshot field, the stream event and the phone banner

**Files:**
- Modify: `internal/web/chats.go`: set the header when `reply.ChatArchive.ArchiveErr != ""`.
- Modify: `internal/web/routes.go`: the `chats/archive` doc names the header.
- Modify: `internal/web/fleet.go`: `archiveJSON`, `archiveEventJSON`, `snapshotJSON.Archive`, and
  `projection.archive` with `setArchive`.
- Modify: `internal/web/stream.go`: `setArchive` in the `ModelChanged` case, `pubArchive` broadcasting `archive`,
  the snapshot's `Archive`, and `streamEvents()`.
- Modify: `internal/web/internal/gen/gen_test.go`: add `archive` to the hand-written event list, in table order.
- Generated: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`.
- Modify: `internal/web/ui/src/api/stream.ts` (`KNOWN`), `internal/web/ui/src/store/fleet.ts` (the `applied`
  case and the `afterEvent` label), and `internal/web/ui/src/fixtures.ts` (`archive: null`).
- Create: `internal/web/ui/src/panels/fleet/ArchiveBanner.tsx`, rendered first in the fleet body
  (`internal/web/ui/src/panels/fleet/index.tsx`).
- Modify: `internal/web/README.md`: the stream section and the archive route's header.
- Rebuilt: `internal/web/dist/`.
- Test: `internal/web/reads_test.go` (or wherever the chats-archive tests live), `internal/web/stream_test.go`,
  `internal/web/ui/src/store/fleet.test.ts`, `internal/web/ui/src/panels/fleet/fleet.test.tsx`.

**Interfaces:**
- Consumes: `ChatArchive.ArchiveErr` (Task 2) and `ModelView.Archive` / `core.ArchiveView` (Task 3).
- Produces:
  - `type archiveJSON struct { Failing int `json:"failing"`; Dir string `json:"dir"`; Error string `json:"error"`; Since time.Time `json:"since"` }`
  - `snapshotJSON.Archive *archiveJSON `json:"archive"``: null when healthy.
  - `type archiveEventJSON struct { Archive *archiveJSON `json:"archive"` }`
  - `func (p *projection) setArchive(v core.ArchiveView) bool`

- [ ] **Step 1: Write the failing tests**
  - `TestChatsArchive_AFallbackCarriesTheHeader`:
    - With the model's export answering a fallback (missing configured root over a real session fixture), the
      response is 200 `application/zip` with `Loom-Chat-Archive: fallback`.
    - A real export has no such header.
  - `TestStream_TheSnapshotCarriesArchiveHealth`: the snapshot's `archive` is null while healthy, and
    `{failing:1, dir, error, since}` after a `ModelChanged` whose `View.Archive` fails.
  - `TestStream_AnArchiveEventOnlyOnAChange`:
    - A `ModelChanged` that changes `Archive` broadcasts one `archive` event.
    - A second, identical one broadcasts none.
    - A change back to healthy broadcasts `{"archive": null}`.
  - Vitest `fleet.test.ts`:
    - Applying `archive` with a payload sets `snapshot.archive`.
    - Applying `{archive: null}` clears it.
  - Vitest `fleet.test.tsx`:
    - With `snapshot.archive` set, the fleet body shows a banner with role `alert` whose text contains the error
      and `archives failing since`.
    - With null, there is no banner.

- [ ] **Step 2: Run them to verify they fail**
  - Run:
    `loom job run -d "web archive tests (red)" -- env CGO_ENABLED=0 go test ./internal/web/... -run 'ChatsArchive_AFallback|TheSnapshotCarriesArchiveHealth|AnArchiveEventOnlyOnAChange'`
  - Expected: FAIL.

- [ ] **Step 3: Implement the Go side and regenerate**
  - Implement the Go side, then run `go generate ./internal/web`.
  - `setArchive` maps a zero `Failing` to nil.

- [ ] **Step 4: Implement the app side**
  - Add `KNOWN.archive`, the store case and the `afterEvent` label, and the fixture.
  - `ArchiveBanner` reads `useFleet((s) => s.snapshot?.archive ?? null)` and renders nothing for null.
  - Otherwise it renders a `role="alert"` block in the app's error colour, with the text
    `⚠ archives failing since <HH:MM>: <error>` (` (+N more)` when `failing > 1`).
  - It can't be dismissed.

- [ ] **Step 5: Run the tests and checks**
  - Go: `loom job run -d "web suite" -- env CGO_ENABLED=0 go test ./internal/web/...`
  - App: `loom job run -d "pwa check" -- pnpm -C internal/web/ui run check`
  - Bundle: `loom job run -d "pwa build" -- pnpm -C internal/web/ui run build`, then
    `pnpm -C internal/web/ui run dist:check`
  - Expected: all PASS.

- [ ] **Step 6: Commit**

```bash
git commit -m "feat(web): serve a fallback chat zip with its header; warn on the phone while archives fail" -- internal/web/chats.go internal/web/routes.go internal/web/fleet.go internal/web/stream.go internal/web/internal/gen/gen_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields internal/web/ui/src/api/stream.ts internal/web/ui/src/store/fleet.ts internal/web/ui/src/fixtures.ts internal/web/ui/src/panels/fleet/ArchiveBanner.tsx internal/web/ui/src/panels/fleet/index.tsx internal/web/README.md internal/web/dist <test files>
```

---

### Final gates (after Task 5)

- [ ] `loom job run -d "full suite" -- env CGO_ENABLED=0 go test -timeout 30m ./...` passes. This includes the
  CLAUDE.md lint and `TestContract_*`.
- [ ] `loom job run -d "race" -- env CC=clang CGO_ENABLED=1 go test -race ./session/... ./core/... ./internal/web/... ./app/...`
  passes.
- [ ] `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...` passes. golangci-lint is skipped: the local v2
  rejects the repo's config.
- [ ] `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` prints nothing.
- [ ] Whole-branch review by a fresh reviewer, the Native method's end review.
