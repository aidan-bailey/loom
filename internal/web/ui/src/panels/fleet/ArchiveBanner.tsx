// The banner at the top of the fleet while loom's archives fail (the snapshot's `archive`): an
// unmounted archive drive, say. It stays until the daemon finds the archives healthy again, and
// can't be dismissed, so the phone says so as long as the TUI's strip does.
import type { ReactElement } from "react";

import { useFleet } from "@/store/fleet";

/** The archive failure's start as the TUI writes it, HH:MM on a 24-hour clock; "" when unreadable. */
function clock(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
}

export function ArchiveBanner(): ReactElement | null {
  const archive = useFleet((s) => s.snapshot?.archive ?? null);
  if (archive === null) return null;
  const since = clock(archive.since);
  const more = archive.failing > 1 ? ` (+${archive.failing - 1} more)` : "";
  return (
    <p
      role="alert"
      className="rounded-lg border border-error/30 bg-error/14 px-3 py-2 text-[13px] break-words text-error"
    >
      ⚠ archives failing{since === "" ? "" : ` since ${since}`}: {archive.error}
      {more}
    </p>
  );
}
