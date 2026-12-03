---
status: approved
date: 2026-12-03
---

# When the archive dir is unavailable: export anyway, and say so

## Intent

On 2026-12-03 Weaver's close of a session (ADEVT-40) stuck at step 4 of its close sequence
(`GET /api/v1/sessions/{id}/chats/archive`): every try answered 409, `could not export the chats of …:
create the archive dir: mkdir /run/media: permission denied`, and Weaver showed "Loom couldn't export the chat
archive; retrying. The session is kept until it can." The cause was not loom's code. The global `config.json`
sets `claude_tmp_archive_dir` to `/run/media/aidanb/Expansion/Loom/`, an external drive that was plugged in but
not mounted. Every archive loom tried had been failing the same way since 2026-12-01: pause, kill, sweep, chats
and scratchpads alike, 1,159 times in the current `serve.log`, with nothing but a WARN line for each.

The owner wants two things:

1. **Weaver can close a session while loom's archive dir can't be written.** Weaver needs a zip of the session's
   chats. Loom's archive is one place to take it from, not the only one. The chats themselves were readable:
   loom found the project dir, and only the write into the archive dir failed.
2. **Loom says when its archives are failing**, in the TUI and on the phone, for as long as they are failing,
   so a dead drive is not found two days later by accident.

## Goals, non-goals, anti-goals

- **Goals.**
  - The archive route serves a zip of the session's chats when the archive dir can't be written.
  - It marks that zip as not coming from the archive.
  - A failing archive dir shows as a lasting warning in the TUI and the phone app until archiving works again.
  - A remounted drive clears the warning and catches up the archives the sweep covers, without a daemon
    restart. The sweep covers killed sessions' chats and scratchpads, and the chats of stopped sessions.
  - Known gap: a paused session's scratchpad whose Pause archive failed is not retried, as today. It is still
    in place, and it is archived at its session's next pause or kill.
  - A configured archive root that is missing reads as unavailable. It is never created, so loom never writes
    beneath the empty mount point of an unmounted drive.
- **Non-goals.**
  - Weaver's side: reading the new header, showing loom's error text (ADEVT-40).
  - Falling back for Pause, Kill or the sweep. They stay best effort, and the retry below catches them up.
  - A warning for a failure on the source side, such as a transcript loom can't read. That stays in the log, as
    today.
  - Push notifications for the warning.
  - The classic phone app (`internal/web/static/`).
- **Anti-goals.**
  - **A fallback that becomes a second archive.** Pause, Kill or the sweep writing elsewhere would split loom's
    archive across two places. The repo's fail-closed principle rules out silent fallbacks like that.
  - **A zip built in memory or streamed without resume.** One session's project dir can hold 1.2 GB.
    Interrupted downloads over the tunnel are why the route carries an ETag (494ce4a3).
  - **Losing an entry.** No fallback zip is deleted while it holds anything the real archive doesn't.
  - **A warning that flaps or floods.** It must not show one line per failed archive, and it must not clear
    while the dir is still failing.

## Constraints

- **Chats are copied, never moved or edited.** Every chat archive path comes from `ClaudeChatArchiveDir`, and
  every scratchpad archive path from `ClaudeTmpArchiveDir` (`session/CLAUDE.md`).
- **The app's JSON only grows** (`TestContract_FieldsOnlyGrow`). The generated files (`gen.ts`,
  `docs/specs/web-api.md`, `internal/web/api.fields`) come from `go generate ./internal/web`. The app bundle is
  rebuilt.
- **New fields on the wire need no `rpc.Protocol` bump** (`core/rpc/rpc.go`). `docs/specs/protocol.md` is
  regenerated (`go test ./core/rpc -run TestProtocolReference -update`).
- **A `Job` reads no model state.** The archive health tracker lives in `session`, behind a lock of its own. The
  model reads it on its own goroutine.
- **The CLAUDE.md budgets.** `core/CLAUDE.md` and `internal/web/CLAUDE.md` are within a few dozen bytes of their
  20,000-byte budgets. A new rule there is paid for in the same edit by moving supporting text into a guide in
  `docs/claude/`, never by raising a budget.
- **The model's state view.** `ModelView.Clone` deep-copies every slice and map
  (`TestModelView_CloneKeepsEveryField`). A new view field gets its case there.
- **The TUI's top chrome.** Panes are laid out and hit-tested below `topChromeHeight` (`app/accounts.go`).

## Approaches

Chosen with the owner on 2026-12-03.

| Question | Options | Chosen |
|---|---|---|
| Where the export's zip comes from when the archive can't be written | **(a)** a fallback zip on loom's own disk, per session, served the way the archive is; **(b)** a zip built on the fly into the response; **(c)** the default archive dir in the workspace's config folder | **(a)**. A resumed download still works and nothing is buffered. (b) loses `Range` resume and the size up front. (c) splits loom's archive across two places. |
| Where the warning shows | **(a)** a lasting warning in the TUI and the phone; **(b)** a lasting warning in the TUI only; **(c)** one-off notices when archiving starts failing and when it recovers | **(a)**. The owner works from both. A one-off notice is easy to miss, and only a TUI shows it. |

## 1. The export falls back

`Instance.ExportChat` (`session/claude_chat.go`) keeps its first step: snapshot `ChatDir()` into the real archive
(`chatArchivePath`). What happens next depends on the failure.

- **A destination-side failure.** This covers a missing configured root (section 2), the archive dir that can't
  be created, the partial file, the write, the sync or the rename. Loom snapshots the same project dir with the
  same `claudetmp.Snapshot` into the fallback, `<configDir>/archive/exports/<name>.zip`. `<name>` is
  `chatArchivePath`'s file name, and the path comes from one function (say `ChatExportPath`), the way
  `chatArchivePath` is the only source of archive paths. The fallback zip behaves as the archive does:
  - A retry with nothing changed writes nothing.
  - Its earlier entries are carried forward.
  - It is renamed into place once complete, so an open download is undisturbed.
  - Its manifest's `Reason` is `export-fallback`, and a new manifest field (`archive_error`, omitted when empty)
    holds the archive's error text.
- **A source-side failure**, such as reading the project dir: refused as today.
- **The fallback also fails:** refused, naming both errors.

`session.ChatArchive` gains `ArchiveErr string`, empty when the zip is the real archive and set to the archive's
error when it is the fallback. `Reply.ChatArchive` carries it over the wire.

The route (`readChatsArchive`, `internal/web/chats.go`) serves either file the same way: `serveFile`, its ETag,
its `Content-Disposition`. For a fallback zip it adds the header `Loom-Chat-Archive: fallback`. The error text is
not put in a header: it can hold non-ASCII titles and paths. It is in the zip's manifest and in loom's warning.
The route's doc in `routes.go`, and so `docs/specs/web-api.md`, says so. The 409 still answers when there is
nothing to serve.

**Cleanup.** Each successful snapshot into the real archive, whether it wrote a zip or found nothing changed,
checks for that source's fallback zip. It deletes the fallback only when every entry name in it, other than the
manifest, is also in the real zip. Otherwise the fallback is kept and logged. This decides by entry names, not
by time, so an entry that only the fallback caught is never dropped. That can happen when Claude's cleanup
deleted a transcript while the drive was down.

## 2. A configured root that is missing is unavailable

When `claude_tmp_archive_dir` is set, loom never creates the root itself. Before a chat snapshot
(`archiveClaudeChat`) or a scratchpad archive (`archiveClaudeTempDir`), loom checks that the root exists and is
a directory. If not, the archive fails as a destination-side failure, worded along these lines:
`the archive dir /run/media/aidanb/Expansion/Loom does not exist (is its drive mounted?)`. Loom still creates the
folders beneath the root (the per-config-dir subfolder and `chats/`), as `Snapshot` does today. When no root is
configured, the default dirs in the workspace's config folder are created as today.

This check catches a drive whose mount point disappears when it's unmounted, as udisks's `/run/media/<user>/<label>`
does. It does not catch a mount point that persists as an empty folder, such as an `fstab` mount under `/mnt`.
The design accepts that gap rather than guess at what "mounted" means.

`config/README.md`, which describes `ClaudeTmpArchiveDir`, says that loom creates the folders under the root but
never the root.

## 3. Archive health

A tracker in `session` records the outcome of every archive attempt into loom's archive, of chats and of
scratchpads, whatever the reason: pause, kill, sweep or export.

**The key** *(my call)*. Entries are keyed by the archive base:

- the configured root when `claude_tmp_archive_dir` is set;
- otherwise the workspace's own `<configDir>/archive`.

One dead drive is one failure, however many workspaces and kinds of archive write to it. Each failing base
holds:

- its first failure time;
- its latest error text;
- how many attempts have failed since.

The tracker is a package-level value behind its own mutex, and it answers a copy.

**What counts** *(my call)*. Only destination-side failures count, which is everything that touches the archive
dir. That covers:

- the root check;
- creating the dirs and the partial file;
- writing the zip, including a write that fails part-way through `addTree`;
- reading the previous zip to carry its entries forward, since that zip lives in the archive dir;
- the sync and the rename.

Only reads of the source dir are source-side. `claudetmp` marks destination errors with a sentinel matched by
`errors.Is`, in both `Snapshot` and `ArchiveAs`. A failed write inside `addTree` is told from a failed read by
wrapping the destination file in a writer whose errors carry the sentinel.

**The fallback is not tracked** *(my call)*. The export's fallback write (section 1) never records into the
tracker, whether it succeeds or fails. Its failure is reported in the 409 and the log. It must never clear the
real archive's entry.

**Clearing** *(my call)*. Two things clear a base's entry:

- any successful archive write under that base;
- the retry's probe below succeeding.

While the root is missing, nothing under it can succeed, so the warning never clears while the drive is down.

**The log.** A base's first failure in a failing stretch, and its recovery, are logged at WARN and INFO.
Further failures in the same stretch go out at DEBUG. That replaces today's one WARN per attempt.

**The model.** On its health tick, the model reads the tracker. When the answer changes, it publishes
`ModelView.Archive`, a value with:

- `Failing`, the number of failing bases;
- `Dir` and `Err`, the base that has failed longest and its latest error;
- `Since`, that base's first failure.

It is published as `ModelChanged`. Nothing goes in `state.json`: a daemon restart starts with no failures, and
the next attempt raises the warning again.

**The retry** *(my call)*. While `Archive.Failing` is above zero, the model probes each failing base, at most
once every 10 minutes, in a background job. The probe passes when:

- the root exists (when one is configured);
- a temp file can be created in the base and removed again.

While the probe fails, nothing else runs, so a dead drive costs a stat every 10 minutes. When a probe passes,
the model clears that base's entry and requests the Claude temp and chat sweep (`requestClaudeTmpSweep`) for
every served workspace. The sweep then archives what Pause, Kill and earlier sweeps missed, and its successful
snapshots run the fallback cleanup (section 1).

*Amended in the final review:* a pass no longer clears the entry by itself, since a dir can take a small write
while the archive's own writes fail (a full disk, a subfolder loom can't write, a damaged previous zip), which
cleared the warning every 10 minutes and restarted its "since". The probe writes and syncs 64 KiB, a pass marks
the entry, and the sweep it requests clears it when it finishes with no failure (`SettleArchiveProbes`). A base
no served workspace archives under any more (a root changed or unset, a workspace gone) is forgotten rather
than probed, so a stale warning can't stick and a probe never creates an old root. An unchanged chat snapshot,
which writes nothing, no longer counts as a success.

For that catch-up to reach scratchpads, `SweepClaudeTemp` stops recording destination-side failures in
`sweepFailedDirs` (`session/claude_tmp.go`). It still records source-side failures, so a dir that can never be
read still costs one warning per loom run. A dir that failed only because the drive was down is tried again by
the next sweep.

The sweep also purges stale partial files in `exports/`, as it does in the archive dirs (`PurgePartials`)
*(my call)*.

## 4. The TUI

The warning leads the account strip (`ui/AccountStrip`), using the existing warning slot that
`credentialOverrideWarning` uses today. When both warnings are set, both show. The strip also shows whenever a
warning is set, even with a single account. Today it shows only with two or more accounts, and `SetWarning`
"never shows the strip on its own"; that changes. `topChromeHeight` counts the row either way, and the app
already asks for the window size again when the strip's height changes.

The text gives the archive base, the error and the time since, for example
`⚠ archives failing since 17:51: /run/media/aidanb/Expansion/Loom does not exist (is its drive mounted?)`. With
several failing bases, the count is appended (`+2 more`). That can only happen when no root is configured and
several workspaces' own folders fail. The strip truncates from the right, so the warning is
the last thing cut.

## 5. The phone app

`snapshotJSON` gains `archive`, an object `{failing, dir, error, since}`, or null when nothing is failing. A
stream event `archive`, with the same payload, goes out when it changes. The new app shows a banner at the top of
the fleet view while the warning is set. The banner uses the app's error colour, can't be dismissed, and shows
the dir, the error and the time since, in the same words as the TUI. Adding the event follows
`docs/claude/web-layer.md`'s steps for a stream event.

## 6. Tests

- **The export.**
  - A destination failure serves the fallback, with `ArchiveErr` set, `Loom-Chat-Archive: fallback` and the
    manifest's `export-fallback` reason.
  - A source failure is still a 409.
  - When both fail, the 409 names both errors.
  - A retry with nothing changed writes no new fallback zip.
  - A real export never sets the header.
- **The cleanup.**
  - A successful real snapshot deletes a fallback whose entries it all holds.
  - It keeps a fallback holding an entry it lacks.
- **The root guard.**
  - With a configured root that is missing, nothing is created, a chat and a scratchpad archive both fail as
    destination-side failures, and the error names the root.
  - With no root configured, the default dirs are created as before.
- **The tracker.**
  - A failure raises its base's entry.
  - Chat and scratchpad failures under one root are one entry.
  - A success under that base clears it.
  - A source-side failure raises nothing.
  - A write that fails part-way through a zip counts as destination-side.
  - The fallback's outcome records nothing.
  - The log is WARN once per stretch and DEBUG after.
- **The model.**
  - `ModelView.Archive` follows the tracker on the tick.
  - The probe runs at most once per interval while failing, and never while healthy.
  - A failing probe requests no sweep.
  - A passing probe requests a sweep for every served workspace, and that sweep, finishing with no failure,
    clears the entry (amended in the final review).
  - The Clone case is added.
- **The sweep.**
  - A scratchpad whose archive failed on the destination side is tried again by the next sweep.
  - One that failed on the source side is still skipped for the rest of the run.
- **The TUI.**
  - The strip shows with one account while a warning is set and hides when it clears.
  - The top chrome's height follows it.
  - Both warnings show together.
- **The web layer.**
  - The snapshot's `archive` field, and the event on a change and not otherwise.
  - The app's banner, in a component test.
  - `TestContract_FieldsOnlyGrow` and the generated files.

## Left to the builder

- Names: the sentinel, the tracker and its functions, `ChatExportPath`, and the view type.
- How the tracker learns an attempt's archive base. The base is known wherever the archive path is computed.
- Where the 10-minute probe is timed: a field on the model and a check in the tick is enough.
- Restores (`restoreClaudeChat`, `restoreClaudeTemp`) are unchanged *(my call)*. They only read, and they
  already fall back to the workspace's own folder.
- The banner's exact markup and placement within the fleet view's header.
- Whether the TUI's text formats `Since` as a clock time or as an age.
