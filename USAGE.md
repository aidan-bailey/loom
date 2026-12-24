# USAGE.md

A comprehensive guide to using Loom — the terminal UI for managing multiple AI coding agents in parallel.

## Table of Contents

- [Overview](#overview)
- [Quick Start](#quick-start)
- [TUI Layout](#tui-layout)
- [Session Lifecycle](#session-lifecycle)
- [Keyboard Reference](#keyboard-reference)
- [Workflows](#workflows)
- [CLI Reference](#cli-reference)
- [Configuration](#configuration)
- [Workspaces](#workspaces)
- [Coming from claude-squad](#coming-from-claude-squad)

---

## Overview

Loom lets you run multiple AI coding agents (Claude Code, Aider, Codex, Amp) simultaneously, each in its own isolated git worktree and tmux session. You can create sessions, watch agents work in real time, review diffs, pause/resume sessions, and push completed work — all from a single terminal interface.

### Core Concepts

| Concept | Description |
|---------|-------------|
| **Session** | A running agent instance with its own tmux terminal, git branch, and worktree |
| **Worktree** | An isolated git checkout where the agent works without affecting your main branch |
| **Workspace** | A registered git repository with its own configuration and session storage |
| **Profile** | A named program configuration (e.g. "claude-fast", "aider-gpt4") |
| **Daemon** | The background process (`loom serve`) that owns every session. `loom` starts it when none runs, and it keeps running after you quit (see [The Loom Daemon](#the-loom-daemon)) |

---

## Quick Start

### Build & Run

```bash
# Build
CGO_ENABLED=0 go build -o loom

# Run (from any git repository)
./loom

# Or with Nix
nix run .

# Or install a release binary (into ~/.local/bin, which it adds to your shell's PATH)
./install.sh
```

### First Session in 30 Seconds

1. Launch `loom` from a git repository
2. Press `n` to create a new session
3. Type a name and press `Enter`, then `Enter` again in the **Session Launch Options** modal
4. The agent starts in an isolated worktree — watch its output in the **Agent** pane
5. Press `d` to toggle the **Diff** overlay to see what the agent has changed
6. Press `Ctrl+A` to attach to the agent pane and interact directly
7. Press `Ctrl+Q` to detach back to the TUI
8. Press `s` to pause the session when done

---

## TUI Layout

Loom has four view modes:

- **Focus mode** (the default, shown below) — a session rail on the left plus the selected session's agent and terminal panes on the right. Toggle to overview with `tab`.
- **Overview mode** — a full-width fleet card grid for triaging many sessions at once. See [Overview Mode](#overview-mode).
- **Session workbench** — a single-session deep-dive: the agent pane on the left, a tabbed panel (markdown / diff / files / terminal / review) on the right. Press `enter` in focus mode to open it. See [Session Workbench](#session-workbench).
- **Work view** — the host's job queue, across every workspace. Press `w` in focus or overview mode to open it; `w` or `Esc` returns to the mode it came from. It is not persisted: a restarted TUI opens in focus or overview as before. See [The Work Queue](#the-work-queue).
- **Feedback view** — the notes loom's session agents filed about loom itself, grouped into threads and ranked by how many sessions hit each. Press `F` in focus or overview mode to open it; `F` or `Esc` returns. While threads are open, the status line starts `F feedback N ·`. See [Feedback from Sessions](#feedback-from-sessions).

```
┌─────────────────────────────────────────────────────────────────────┐
│  [ webapp ]  [ my-project ]  [ other-repo ]    ← Workspace Tabs    │
├────────────────────┬────────────────────────────────────────────────┤
│                    │  fix-auth · user/fix-auth · +42/-15 ← Title    │
│   SESSION RAIL     ├────────────────────────────────────────────────┤
│    (20% width)     │                                                │
│                    │              AGENT PANE                        │
│ ▌fix-auth          │          live agent output                     │
│ ▌❯ awaiting input  │        (ctrl+a to interact)                    │
│                    │                                                │
│ ▌add-tests         ├────────────────────────────────────────────────┤
│ ▌✻ working         │             TERMINAL PANE                      │
│ ▌ …output tail…    │           (ctrl+t to interact;                 │
│                    │   hide with T, resize with ctrl+↑ / ctrl+↓)    │
│  other-repo · 3    │                                                │
├────────────────────┴────────────────────────────────────────────────┤
│  n new • N prompt • s pause • r resume • p push • ? help • q        │
│                                                   ← Context Menu    │
├─────────────────────────────────────────────────────────────────────┤
│  Error: something went wrong                      ← Error Bar      │
└─────────────────────────────────────────────────────────────────────┘
```

### Left Panel — Session Rail

Each session renders as a live mini-card: its title, a status line with wait age (e.g. `❯ awaiting input · 4m`, `✻ working`, `✓ idle`, `paused · 3d`, `⟲ recoverable`), and a tail of recent agent output. When Claude says why it is waiting, the reason replaces the generic phrase (`❯ sandbox request · 4m`). When a Claude session's turn ends, the stop classifier (see *Stopped Turns That Ask for You*) reads its last message: a turn that asks you something shows `❯ asks: <what it asks> · 4m` with the gold accent, one that finished the task `✓ done 4m`, and one waiting on its own background work `◷ waiting 4m`. When a Claude session stops, the tail shows the end of Claude's last message instead of the screen. When a Claude session has live subagents or teammates, the status line replaces the tail and ends with a count, e.g. `✻ working · 3 agents (1 idle)`. The colored accent bar on the card's left edge encodes state at a glance:

| Accent | Meaning |
|--------|---------|
| Gold | Needs your input (prompting, a stopped turn that asks you, or bell) |
| Blue | Selected session |
| Green | Agent running |
| Purple | Workspace terminal |

Branch name and diff stats moved off the rail — they now live in the agent pane's title bar and on overview cards. Dimmed one-line summaries of your other (peer) workspaces sit at the bottom of the rail. Navigate with `↑`/`↓` or `k`/`j`; hide the rail entirely with `\` for a full-width pane view. Rail visibility persists per workspace.

### Overview Mode

Press `tab` to switch to overview: a card grid of every session in your open workspaces, one group per workspace (focused workspace first, the rest alphabetical), each group sorted so sessions needing attention come first. Each card shows the title, status with wait age, branch and diff stats, and a live output tail. While a Claude session has live subagents, the tail shows them instead: `✻` for working, `◦` for idle, with a `+N more` line when more than two are running. Only workspaces open in the tab bar appear — use `W` to open more.

- `j`/`k` (or `↑`/`↓`) walk the sorted grid across all groups; `enter` returns to focus mode on the selected session (switching workspace tabs if it lives in another group); `esc` returns to focus mode where you left it.
- `z` collapses/expands the active workspace's group.
- `]` / `[` jump to the next/previous agent waiting for input, same as in focus mode.
- `n`/`N` drop back to focus mode first, then open the create flow.
- Focus-only keys (attach, quick input, scroll, diff, file explorer) are inactive here, and mouse input is ignored in overview (v1).

The current view mode persists per workspace — switching workspaces restores whichever mode that workspace last used, and it survives restarts. Workbench mode is the exception — see below.

### Session Workbench

Press `enter` on a selected session in focus mode to open the workbench: a single-session deep-dive with the agent pane on the left and a tabbed panel on the right (default 50/50 split). It reuses the focus-mode split's terminal for its Terminal tab, so the split's own terminal pane is hidden for the duration.

```
┌─────────────────────────────────────────────────────────────────────┐
│                    │  1 Markdown  2 Diff  3 Files  4 Terminal        │
│     AGENT PANE     ├────────────────────────────────────────────────┤
│   (ctrl+a/i to     │                                                │
│     interact)      │              PANEL CONTENT                     │
│                     │      (markdown / diff / files / terminal)      │
│                     │                                                │
└─────────────────────────────────────────────────────────────────────┘
```

- **Tabs** — `1` Markdown, `2` or `d` Diff, `3` Files, `4` (or `t`/`ctrl+t`) Terminal, `5` Review (opened on demand — see [Reviewing](#reviewing)).
- **Markdown tab** — follows the most-recently-modified markdown file in the session's worktree by default (a lightweight scan rides the same 3-second health tick used elsewhere). Press `f` to resume following after you've pinned a file; opening a file from the Files tab (`enter` on a `.md` entry) pins it until you follow again. Press `e` to edit in place; `ctrl+s` saves, `esc` cancels (prompting to discard if the buffer is dirty). If the file changed on disk since it was loaded, saving prompts to overwrite rather than silently clobbering the external edit — choose overwrite or cancel (there's no separate "reload"; cancel, then `esc` out and let follow/re-open pick up the latest content). Press `c` to review the currently-shown document with inline comments — see [Reviewing](#reviewing).
- **Diff tab** — the same git-diff view as focus mode's `d` overlay, scoped to this session.
- **Files tab** — a flat listing of the session's worktree; `enter` on a markdown file opens it in the Markdown tab.
- **Terminal tab** — the shared terminal pane; `t` opens the quick-input bar, `ctrl+t` inline-attaches, `alt+t` full-screen attaches, same as focus mode. Mouse wheel and hardware cursor are unavailable on this tab in v1.
- **Resize** — `ctrl+left` / `ctrl+right` adjust the agent/panel split in 5% steps (20–80% range), remembered per session title.
- **Navigation** — `g`/`G` jump to the top/bottom of the active tab; `pgup`/`pgdown` page the markdown and diff tabs; mouse wheel scrolls the pane under the cursor (agent pane on the left, active tab on the right). `]`/`[` still jump to the next/previous agent waiting for input — within the same workspace slot this retargets the workbench to that session (closing any open review, since it belonged to the session you left), while a cross-workspace jump exits cleanly to focus mode on the target. On the Review tab `]`/`[` are prev/next comment instead.
- **Exit** — `esc` returns to focus mode; `tab` exits straight to overview. Workbench mode is never persisted across restarts, and it does not survive an implicit workspace switch (workspace nav, the picker, or a cross-workspace `]`/`[` jump lands you in the target workspace's focus mode instead).

#### Reviewing

The Review tab is a full code-review UI (vendored from the [crit](https://github.com/kevindutra/crit) project) for leaving inline comments on a session's changes, either a single document or the whole worktree diff.

There are three ways in:

- **`c` on the Markdown tab** — reviews the currently-shown document, with comments anchored to its lines.
- **`5` in the workbench** — opens a multi-file code review over the session worktree's changes against `HEAD` (or, if a review is already open, just switches to the Review tab).
- **`c` in focus mode** — jumps straight into the workbench and opens the code review for the selected session in one step.

Once inside the Review tab:

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Move |
| `Shift+↑` / `Shift+↓` | Half-page up/down |
| `g` / `G` | Top / bottom |
| `[` / `]` | Previous / next comment |
| `n` / `N` | Next / previous change (code review) |
| `Tab` / `Shift+Tab` | Next / previous file (code review) |
| `s` | Toggle the sidebar |
| `v` | Visual mode — select a range of lines |
| `Enter` | Add/edit a comment (or confirm a selection in visual mode) |
| `/` | Search file tabs (code review) |
| `Esc` | Cancel the current action |
| `q` | Save and close — returns to the panel tab you opened the review from (Markdown by default) |
| `S` | Send the review comments to the session's agent (with confirmation) |

Keys the review doesn't use fall through to the workbench, so session-lifecycle keys, attach, quick input and workspace navigation keep working while a review is open. Which keys those are depends on the mode:

- **Document review** (`c`) — the panel-tab digits `1`–`4` and `Tab` behave as usual (switch tabs / leave to the overview); the review stays open and `5` returns to it.
- **Code review** (`5` / focus-mode `c`) — the pane owns digits `1`–`9` (jump to a file tab) and `Tab`/`Shift+Tab` (cycle file tabs), so press `q` first if you want to switch panel tabs.

Note that `[` / `]` inside the Review tab are previous/next *comment*, not the waiting-agent jump.

Opening a review freezes the Markdown tab's follow mode, so line anchors can't shift under a live agent while you're commenting; `q` resumes following. `S` composes all outstanding comments into a single prompt and sends it to the agent's pane after you confirm — the session must be running: a paused or recoverable session refuses to open a review and says so in the status area.

Comments are stored as YAML under `.crit/` in the session's worktree. That directory self-gitignores, and its layout is interop-compatible with the upstream `crit` CLI, so an agent invoked to run `crit` in the same worktree sees the same comments and (for code reviews) the same file set.

### Right Panel — Agent & Terminal Panes

- **Agent** — Live view of the agent's tmux output. Its title bar shows the session's branch and diff stats. Press `Ctrl+A` (or `i`) to attach and interact directly; `Ctrl+Q` to detach.
- **Terminal** — Terminal pane for the session. Press `Ctrl+T` to attach; `Ctrl+Q` to detach. Show/hide it with `T`; resize the agent/terminal split with `Ctrl+↑` / `Ctrl+↓` (the ratio is remembered per session).
- **Diff** — Toggle with `d` to see git changes since the session started.

### Bottom Menu

Context-sensitive — shows only the actions available for the current state. Keybinding hints update based on the selected instance's status.

### Workspace Tab Bar

Visible whenever workspaces are open as tabs; the global workspace, and a single workspace opened without tabs, show none. Switch between workspace tabs with `{` and `}` (or `l` and `;`). Toggle which workspaces are visible with `W`.

### Native Terminal Behavior

The focused pane shows your terminal's **real cursor** — native blink, color,
and shape (bar/underline/block follow the app's DECSCUSR setting, and apps
that hide their cursor hide yours). The cursor only appears at the live tail;
scrolling back or opening an overlay hides it.

The host window title mirrors the selected agent's own title (e.g. Claude's
status line). A backgrounded session that rings the terminal bell gets a ●
attention badge in the session list until you select it. Apps that enable
focus reporting (like Claude Code) receive real focus in/out events when you
focus/unfocus Loom's window, switch panes, or switch sessions — so idle
notifications fire correctly.

---

## Session Lifecycle

A session moves through these states:

```
         ┌──────┐
         │ n/N  │  User creates session
         └──┬───┘
            ▼
        ┌───────┐
        │ Ready │  Instance created, not yet started
        └──┬────┘
           ▼
       ┌─────────┐
       │ Loading │  Creating worktree + tmux session
       └──┬──────┘
          ▼
      ┌─────────┐  ◄──────────────────────────────┐
      │ Running │  Agent is working                │
      └──┬──┬───┘                                  │
    s    │  │  D                                   │  r
  ┌──────┘  └──────────┐                           │
  ▼                    ▼                           │
┌────────┐       ┌──────────┐                      │
│ Paused │───────│  Killed  │                      │
└──┬─────┘       └──────────┘                      │
   │  r       Branch deleted,                      │
   │          worktree removed,                    │
   │          tmux session destroyed               │
   └───────────────────────────────────────────────┘
```

### What Happens at Each Stage

**Ready → Loading → Running** (on creation):
1. Git worktree created at `worktrees/{branch}_{timestamp}` in the workspace's loom folder (`<repo>/.loom/`, or `~/.loom/` for the global workspace)
2. New branch created: `{branch_prefix}{session_title}` (default prefix: `username/`). The prefix can be changed for this one session in the Session Launch Options modal.
3. Base branch resolved (`base_branch`, or auto-detected; the local branch or `origin/<branch>`, whichever is ahead) and its commit SHA recorded — this is both where the worktree starts and the baseline for diffs
4. Tmux session launched running the configured program
5. Agent begins working in the isolated worktree

**Running → Paused** (on pause, `s`):
1. The agent's tmux session and the terminal pane's shell are closed
2. The worktree stays as it is: uncommitted changes, untracked and ignored files (`.env`, `.claude/settings.local.json`, build caches) are all kept, and so is the branch
3. Claude's temp dir for the session (its scratchpad and task output) is zipped into the archive and removed — see [Claude Temp-Dir Archives](#claude-temp-dir-archives). The rest of the [session's temp directory](#session-temp-directories) stays

**Paused → Running** (on resume, `r`):
1. Claude's archived scratchpad is restored before the agent starts
2. The agent is relaunched in the worktree and picks up its conversation where it left off
3. Diff baseline preserved — you see cumulative changes since session creation

A session an older loom paused (it removed the worktree on pause) is resumed by recreating the worktree from its branch and re-applying the changes that pause stashed.

**Running/Paused → Killed** (on kill, `D`):
1. Tmux session destroyed
2. Uncommitted work, and commits nothing else holds, put under a git ref for 30 days ([Get back what a kill kept](#get-back-what-a-kill-kept))
3. Worktree removed (moved into `worktree-trash/` beside `worktrees/` and deleted in the background, so the kill does not wait on a large tree)
4. Branch deleted (unless it existed before the session: one you selected at creation, or one an earlier session of the same title left behind)
5. Instance removed from storage
6. Claude's temp dir is archived (a paused session's archive simply stays)
7. The [session's temp directory](#session-temp-directories) is removed

A worktree whose work can't be kept stays, with its branch, and comes back as a recoverable entry the next time the loom daemon starts. If the tmux session can't be ended, the kill fails and nothing is deleted. A directory git no longer tracks as a worktree, or one whose repository is gone, is left on disk and named in a notice, since it may hold the only copy of the work. If its repository is gone or has moved, it comes back as a recoverable entry too.

There is one more state that appears only after a crash or lost state
file: **Recoverable** (`⟲`) — a worktree found on disk that Loom isn't
tracking. It sits inertly in the list until you recover (`r`) or discard
(`D`) it; see [Session Recovery](#session-recovery-orphaned-worktrees).

### Workspace Terminals

When a registered workspace is open, a special instance is pinned at the top of the instance list — the **Workspace Terminal**. Unlike regular sessions, it runs directly in the root of the repository without creating a git worktree:

- **No worktree** — the agent operates on your main checkout, so changes are immediately visible to other tools working in that directory.
- **Cannot be paused or killed** — the workspace terminal is a permanent fixture while the workspace exists. `s` and `D` are no-ops when it is selected.
- **Diff stats** reflect the workspace's uncommitted changes against HEAD, not a cumulative diff against a base commit.
- **Auto-recreated** — if its tmux session is missing when the workspace is first opened after the daemon starts (e.g. after a reboot), Loom recreates it in place.
- **Resume with `r` when it shows Paused** — a terminal whose relaunch failed (tmux could not start a session, say) or whose agent kept exiting is left Paused. `r` relaunches it in the repository, resuming its conversation; it refuses, changing nothing, when another session holds the terminal's tmux name. `R` (restart with options) stays off for it: its launch follows the workspace's config.

Use the workspace terminal for work that needs unrestricted access to the root checkout (ad-hoc shell commands, editors, or an agent you want full repo visibility for). Create standard sessions with `n` / `N` for anything that should stay isolated in a worktree.

---

## Keyboard Reference

### Default State (focus mode)

| Key | Action |
|-----|--------|
| `↑` / `k` | Move selection up |
| `↓` / `j` | Move selection down |
| `n` | Create new session (name only) |
| `N` | Create new session with prompt, profile, and branch picker. A prompt starting `#123` expands to that GitHub issue |
| `I` | Create new session from a GitHub issue (picker; needs `gh` auth) |
| `Tab` | Toggle overview mode (fleet card grid) |
| `]` / `[` | Jump to next/previous agent waiting for input (prompting or bell; wraps), across every open workspace tab, switching tabs as needed |
| `i` / `Ctrl+A` | Inline attach to agent pane |
| `Ctrl+T` | Inline attach to terminal pane |
| `Alt+A` / `Alt+T` | Full-screen attach (agent / terminal) |
| `a` | Quick input to agent |
| `t` | Quick input to terminal |
| `\` | Show/hide the session rail |
| `T` | Show/hide the terminal pane |
| `Ctrl+↑` / `Ctrl+↓` | Resize the agent/terminal split (remembered per session) |
| `s` | Pause — stop the session's agent, keeping its worktree |
| `m` | Merge another session's branch into the current one |
| `r` | Resume a paused session / recover an orphaned (`⟲`) session |
| `R` | Resume a paused session with different launch options |
| `p` | Push the branch's commits to origin (with confirmation) |
| `D` | Kill selected session (with confirmation); on an orphaned (`⟲`) session: discard its worktree, keeping the branch. Work nothing else holds is [kept](#get-back-what-a-kill-kept) |
| `d` | Toggle diff overlay |
| `f` | File explorer: fuzzy-find a file in the selected session's worktree and open it in `$VISUAL`/`$EDITOR` (else `vi`) |
| `PgUp` / `PgDn` (or `Ctrl+U` / `Ctrl+D`), `Home` / `End` | Scroll the active pane (the diff when shown, else the agent pane or the inline-attached terminal) by a page / to the top or bottom |
| `Shift+↑` / `Shift+↓` | Scroll the active pane by a line |
| `Alt+PgUp` / `Alt+PgDn` | Scroll the terminal pane by a page |
| `K` / `J`, `g` / `G` | Page the session list up/down; jump to its top/bottom |
| `Esc` | Close the diff overlay, or leave scroll-back |
| `Enter` | Open the session workbench for the selected session |
| `c` | Open the workbench code review for the selected session |
| `W` | Open workspace picker |
| `w` | Open the work view: the host's job queue (see [The Work Queue](#the-work-queue)) |
| `F` | Open the feedback view: the notes sessions filed about loom (see [Feedback from Sessions](#feedback-from-sessions)) |
| `A` | Answer the selected session's open flow question (the status line offers it while the selected session has one): a card shows what happened, the question, the manager's reading, its fix options (its pick marked), each word with what it does, any paths, and your discussion with the manager. A number key sends an option or a word (the options first, then the words, then the options of the manager's newest reply that proposed some); `Tab` switches to the text field, where `Enter` asks the manager (while it replies, Enter waits) and `ctrl+s` sends the text as your answer where the question takes one (on a card with no discussion, `Enter` sends the answer; once the discussion has had its turns, `Enter` sends nothing and `ctrl+s` answers); `PgUp`/`PgDn` scroll the discussion, and a reply shows without reopening the card; `Esc` closes. A pipeline's gate card (the skeleton to approve, the draft to start the run from) shows its longer body and, on the skeleton, takes a typed note to send it back; the ended and unreadable cards say so. Not available in overview mode |
| `S` | Open settings (edit the workspace's config.json: Default Program, Branch Prefix, Base Branch, Push on Commit, Profiles, Claude Preferences, Theme; Build Sweep, Job Borrowing and Web Terminal, which apply to all workspaces; Accounts) |
| `{` / `l` | Previous workspace tab |
| `}` / `;` | Next workspace tab |
| `?` | Show help screen |
| `Ctrl+R` | While the daemon is away: join a daemon now, starting one (see [The Loom Daemon](#the-loom-daemon)). Otherwise unbound |
| `q` | Quit |
| `Ctrl+C` | Quit at once, without saving the open tabs (works even when a script rebinds every other key) |

### Overview Mode (after pressing `Tab`)

Session-lifecycle keys (`D`, `r`, `R`), workspace keys, and `q`/`?`/`W`/`S` keep working; keys that act on an invisible pane (attach, quick input, scroll, diff, file explorer) are inactive.

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Walk the attention-sorted card grid |
| `Enter` | Return to focus mode on the selected session, switching to its workspace tab |
| `Esc` / `Tab` | Return to focus mode where you left it |
| `w` | Open the work view; `w` or `Esc` there returns to the overview |
| `F` | Open the feedback view; `F` or `Esc` there returns to the overview |
| `z` | Collapse/expand the active workspace group |
| `]` / `[` | Move the cursor to the next/previous agent waiting for input, in any open workspace |
| `n` / `N` / `I` | Drop to focus mode, then open the create flow |

### Session Workbench (after pressing `Enter` on a selected session)

Session-lifecycle keys (`D`, `r`, `R`, `p`, `s`, `m`), attach (`i`/`Ctrl+A`/`Alt+A`), quick input (`a`), workspace keys, `]`/`[`, and `q`/`?`/`W`/`S` keep working; layout keys that address the hidden focus-mode chrome (`\`, `T`, list paging) are inactive. `]`/`[` move the panel to a waiting agent in the same workspace, and return to focus mode for one in another workspace. The Review tab passes most of those keys through, with these exceptions: `S` sends the review comments to the agent instead of opening settings, `q` closes the review instead of quitting, `]`/`[` move between comments instead of jumping to a waiting agent, and `s` toggles the comment sidebar instead of pausing (in a code review, `n`/`N` jump between changes instead of creating instances). In a code review the pane also owns `1`–`9` and `Tab`/`Shift+Tab` (file tabs) — see [Reviewing](#reviewing) for the full set of review keys.

| Key | Action |
|-----|--------|
| `1` | Markdown tab |
| `2` / `d` | Diff tab |
| `3` | Files tab |
| `4` / `t` / `Ctrl+T` | Terminal tab (`t` also opens the quick-input bar, `Ctrl+T` also inline-attaches) |
| `5` | Review tab — open a code review of the worktree's changes vs `HEAD` (or reopen the active review); `q` closes it and returns to the tab you came from. See [Reviewing](#reviewing) |
| `Alt+T` | Full-screen attach to the terminal tab |
| `e` | Edit the markdown tab's document |
| `f` | Resume following the worktree's most-recently-modified markdown file |
| `c` | (Markdown tab) Review the shown document with inline comments |
| `Enter` | On the Files tab: open the file under the cursor (markdown files load into the Markdown tab) |
| `↑` / `k`, `↓` / `j` | Scroll the active tab (or move the file cursor on the Files tab) |
| `g` / `G` | Jump to top/bottom of the active tab |
| `PgUp` / `PgDn` | Page the Markdown or Diff tab |
| `Ctrl+←` / `Ctrl+→` | Resize the agent/panel split (remembered per session) |
| *(mouse wheel)* | Scroll the pane under the cursor — agent pane on the left, active tab on the right (no-op on the Terminal tab) |
| `Ctrl+S` | (editing) Save the markdown document |
| `Esc` | (editing) Cancel the edit, confirming first if there are unsaved changes; (otherwise) return to focus mode |
| `Tab` | Exit straight to overview mode |
| `n` / `N` | Drop to focus mode, then open the create flow |

### Work View (after pressing `w`)

The work view covers the whole host, across every workspace. Mouse input is dropped. Offline (daemon away), it shows the last state it had and its actions are refused like every other model key. Each running or queued job shows its claim and where the claim came from (`learned·5`, `family·3`, `agent`, `default`, `yours`; `—` and `sizing` while it waits for the agent); a running job shows how long it has run against its usual duration (`1m10s/~2m`, marked `⚠` once it is overdue), and a queued job when it is expected to start (`starts ~3m`).

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Move the selection |
| `Enter` | Open the selected job's whole log in a scrolling pager, whose title shows the job's command and folder (`Esc` back) |
| `b` | Open what the scheduler has learned of the selected job's command in the pager: the claim a job of it gets, its usual duration, how it scales, the agent's prior and notes, and its runs (`Esc` back) |
| `x` | Cancel the selected job, after a confirmation (a queued job at once, a running one with SIGTERM and then SIGKILL) |
| `t` | Move a queued job to the front of the queue |
| `s` | Start the selected queued job now, after a confirmation that says why it waits: past the memory and CPU fit, the starvation wait and the caps, but never past a named lock a running job holds, a paused admission or an unfinished `--after` job. When memory runs short the ladder takes a forced job last |
| `h` | Park the selected waiting job (it keeps its place but never starts, and waits `parked by you`), or unpark it; an unparked job's starvation wait starts again |
| `p` | Pause the selected running job (its scope frozen, and its memory pushed to swap when swap has room for it, else CPU only), or resume it. Only a contained job that isn't exclusive and that the ladder isn't squeezing, pausing or lending can be paused; a paused job keeps its locks, counts at the memory it holds, and the ladder leaves it alone |
| `o` | Focus the job's owner session in focus mode, opening its workspace's tab if it is not open. A job whose owner is in the global workspace, which no open tab shows, is left alone: `o` changes nothing and says so on the info line |
| `e` | Open the caps form: the cores, memory and I/O caps, the default claim, the starvation wait and how many finished jobs to keep. It shows each value in effect, whether it is the host's default, and the host's detected cores and RAM; saving applies it at once, and a refused value is shown in the form |
| `w` / `Esc` | Return to the mode the view came from |

### Feedback View (after pressing `F`)

The feedback view covers the whole host. Its rows are the threads that aren't closed and the notes no thread holds yet (`n12`), most-reported first. A row's status reads `open`, `fixing`, or `published #N` (plus ` +k new` for notes that joined after the issue was posted). Published threads stay listed, and stay counted in the header's `Feedback · N open` and the status line's `F feedback N`, until their issue closes: a published thread is open work. The header says when the grouper is off and why. Mouse input is dropped, and offline `x` and `c` are refused.

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Move the selection |
| `Enter` | Show or hide the selected row's notes: who filed each, on what model and effort, the loom build, its title and its text's first lines. On a published row it also shows the issue URL, how far the issue is posted and the last failed issue check |
| `x` | Start a fix session for the selected thread in `feedback.workspace`, after a confirmation; the view leaves for focus, where the new session attaches. Refused on a published thread, which the issue watcher fixes |
| `c` | Close the selected thread with no reason, after a confirmation |
| `F` / `Esc` | Return to the mode the view came from |

### Name Entry Mode (after pressing `n` or `N`)

| Key | Action |
|-----|--------|
| *Type characters* | Enter session name (max 32 chars) |
| `Enter` | Submit the name: `n` opens the Session Launch Options modal, `N` the prompt overlay |
| `Backspace` | Delete last character |
| `Ctrl+C` / `Esc` | Cancel |

### Prompt Overlay (after pressing `N` and entering a name)

The overlay has up to four focus areas. Press `Tab` to cycle between them:

1. **Profile Picker** — `←` / `→` to select a profile (shown when more than one profile is configured)
2. **Prompt Text Area** — Type your instructions for the agent (`Enter` starts a new line)
3. **Branch Picker** — Type to filter branches, `↑` / `↓` to select; `Enter` moves to Submit
4. **Submit** — `Enter` to continue to the Session Launch Options modal

| Key | Action |
|-----|--------|
| `Tab` / `Shift+Tab` | Cycle between focus areas |
| `Enter` (on Submit) | Submit the prompt and open the Session Launch Options modal |
| `Ctrl+C` / `Esc` | Cancel |

### Session Launch Options (before every new session starts)

Rows: Remote Control, Permission Mode, Model, 1M Context, Headroom Proxy, Effort, Cache TTL (1h), Branch Prefix, and Account (once a second Claude account exists), pre-filled from the workspace's config.

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Move between rows |
| `Space` | Toggle, cycle or edit the row under the cursor |
| `Enter` | Start the session with these options |
| `Esc` / `q` | Cancel |

### Inline Attach (after pressing `Ctrl+A` or `Ctrl+T`)

| Key | Action |
|-----|--------|
| `Ctrl+Q`, or `Esc` twice within half a second | Detach from session and return to TUI (a single `Esc` still reaches the agent) |
| *All other keys* | Sent directly to the tmux session |

### Confirmation Modal (kill, push)

| Key | Action |
|-----|--------|
| `y` | Confirm action |
| `n` / `Esc` | Cancel |

### Workspace Picker

**On startup** (single-select):

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Navigate |
| `Enter` | Select workspace |
| `Esc` | Use global (default) |

**Mid-session** (multi-select toggle, `W`):

| Key | Action |
|-----|--------|
| `↑` / `k`, `↓` / `j` | Navigate |
| `Space` / `Enter` | Toggle workspace active/inactive; on the Global row, close every tab and switch to the global workspace |
| `Esc` / `q` | Apply changes |

---

## Workflows

### Create a Simple Session

```
n → type "fix-auth-bug" → Enter → Enter (Session Launch Options)
```

The session starts with the default program in a fresh worktree.

### Create a Session with Prompt and Branch

```
N → type "add-validation" → Enter
  → [select profile with ←/→]
  → type prompt: "Add input validation to the /api/users endpoint"
  → Tab to branch picker → type "feat" to filter → select branch
  → Enter to submit → Enter (Session Launch Options)
```

The agent starts with your prompt pre-loaded. If you selected an existing branch, the worktree is created from that branch instead of HEAD, and the session's diff is everything that branch adds to the base branch (from where it leaves the base), not only what this session changes.

### Watch an Agent Work

1. Select the session with `↑`/`↓`
2. The **Agent** pane shows live terminal output (default view)
3. Press `d` to toggle the **Diff** overlay — see what files changed and how many lines were added/removed

### Interact with an Agent

```
Select session → Ctrl+A (agent) or Ctrl+T (terminal)
```

You're now inside the tmux session. Type naturally to communicate with the agent. Press `Ctrl+Q` to return to the TUI without stopping the agent.

### Pause and Resume

**Pause** — stops the agent and keeps everything:
```
Select running session → s
```
The agent's tmux session ends; the worktree stays exactly as it is, uncommitted and ignored files included, and so does its branch.

**Resume** — picks up where you left off:
```
Select paused session → r
```
The agent is relaunched in the worktree and continues its conversation.

### Push to Remote

```
Select session → p → y (confirm)
```

Pushes the session branch's committed tip to `origin` with a plain push of that exact commit. Nothing is committed first, so commit what you want to keep; nothing is forced, `gh` is not used and no browser opens. The workspace's base branch is never pushed. A push of the session already running is waited for, then pushed again from the current tip. You can then open a PR from the pushed branch. To push every commit as it is made, turn on [push on commit](#push-on-commit).

### Push on Commit

Settings (`S`) → **Push on Commit** turns it on for the workspace: `push_on_commit` in its own `<repo>/.loom/config.json`, off by default. With it on, loom pushes each session's branch to `origin` within seconds of a new commit, the same plain push as `p`:

- every started session, a paused one included (its commits are pushed once, and a commit made by hand while it is paused once it is resumed); never the workspace's base branch, and never a branch with no commits of its own;
- at most four pushes at once across all workspaces, and one at a time per session; a commit made during a push is pushed straight after it;
- a failed push is retried after 30 s, doubling up to 30 min while the head stays the same; a new commit retries at once. The phone and the integration listener show the failure in the session's `push` (`error`, `error_at`);
- a push is given 30 s, a `pre-push` hook included, and runs with no terminal prompt: a hook that runs a build or tests, or an SSH key whose passphrase is asked for, fails every push;
- loom never force-pushes, so a branch rewritten after it was pushed (amend, rebase, reset) stays an error until origin's copy is sorted out by hand;
- killing a session deletes only its local branch: origin keeps its copy.

Turning it off stops new automatic pushes; a push already running finishes, and `p` still pushes.

### Kill a Session

```
Select session → D → y (confirm)
```

Destroys the tmux session, removes the worktree, and deletes the branch (unless it was pre-existing). Uncommitted work and commits that nothing else holds are kept for 30 days, as the next section says; ignored files (`.env`, build output) are gone for good.

### Get Back What a Kill Kept

A kill puts the work that only the session held under a private git ref in the repository, `refs/loom/killed/<branch>-<UTC time>`, and says so in a notice. That is its uncommitted changes (staged, unstaged and untracked files), its commits when no other branch, remote branch or tag holds them, the edits a stopped rebase or merge had set aside, and the stash an older loom's pause left. The TUI cuts the notice to one line; `loom session kill` and the web app show all of it, and the daemon's log (`~/.loom/logs/serve.log`) records each ref as `kill.kept`. Run these in the repository:

```bash
# List what kills kept
git for-each-ref refs/loom/killed/

# Uncommitted work, and stashes: into a new worktree, on the commit it was made on
git worktree add --detach <path> '<ref>^1' && git -C <path> stash apply --index <ref>

# Commits: as a new branch
git branch <new name> <ref>

# Delete one you don't need
git update-ref -d <ref>
```

- **For 30 days.** A kill that keeps something deletes the refs of kills over 30 days old.
- **Not kept:** ignored files, and edits git was told to hide (`git update-index --assume-unchanged` or `--skip-worktree`).
- **A worktree can be left instead.** When the work can't be kept whole, the worktree and its branch stay, and the notice says why: more than 1 GiB of changed files; a nested repository, submodule or worktree with work of its own; a submodule cloned without its history (`shallow = true`), unless it is at the newest commit of its remote branch; a file or directory git can't read; a filter (`filter.<name>.clean`) that fails or doesn't end; files on a branch with no commit yet; a ref that git won't make; or a git that fails or doesn't answer. A kill cut short, by the daemon's end for instance, leaves its worktree the same way. It comes back as a `⟲` entry the next time the loom daemon starts, and discarding that entry leaves it again for as long as the reason holds. To delete it for good, with what is in it: `git worktree remove --force <path>`. If git refuses because it can't read the worktree, delete the directory yourself and run `git worktree prune`.
- **What comes back staged.** `stash apply --index` restores the content, with the line endings your git settings give it, and staged changes as staged. When nothing was staged before the kill, new files come back staged; `git -C <path> reset` unstages them.
- **A commit that may be another session's.** When git can't read which worktree one of its entries is of, a kill of a session whose worktree is gone keeps that entry's commit too, because git is about to drop it. The notice says so.
- **A commit that couldn't be kept.** When the worktree was already gone and no ref could be made, the branch stays, and the notice names each commit the branch doesn't hold. Save each one soon with `git branch <new name> <commit>`: only git's entry for the worktree still names them, the next kill in the repository can drop it, and git may then delete the commits. If git says that the branch is still used by the worktree, run `git worktree prune` once they are saved.
- **`git push --mirror` sends these refs** to the remote. An ordinary push, `--all` included, doesn't.

### The Loom Daemon

Your sessions belong to a background process, the loom daemon
(`loom serve`), not to the loom you are looking at. The first `loom` you
start launches it, and it keeps running after you quit, until you stop
it. There is one daemon per global config folder (`~/.loom`, or
`LOOM_GLOBAL_DIR`). While it starts, which loads every workspace, loom
says `loom: waiting for the loom daemon (it loads every workspace as it
starts)…`.

- **Several terminals at once.** Start loom in as many terminals as you
  like, on your desktop and over SSH from a laptop, say. Each one is a
  client of the same daemon: they show the same sessions, and what one
  does, the others see. Each keeps its own tabs and selection. A tmux
  window takes the size of whichever terminal used it last.
- **Quitting** (`q`) closes only this loom. Your agents keep running, and
  the daemon keeps watching them: it pauses an agent that exits, restarts
  a workspace terminal that dies, polls GitHub, reads Claude's status
  from its hook events, and saves. It also answers an agent's trust
  prompt ("Do you trust the files in this folder?") for up to 30 seconds
  after each launch, so an agent it relaunches at boot with no loom open
  gets past the prompt. A loom you have open never answers it too. It
  leaves Claude's MCP server dialogs ("New MCP server found in this
  project") to you, since approving one starts a server the repository's
  `.mcp.json` names. A prompt it leaves to you is never typed into: a
  new session's first prompt waits up to two minutes for you to answer
  it, or loom tells you it was not sent, with its text; a prompt loom
  would type in (the quick bar, the prompt overlay, a script's send to a
  session without the loom mod) is refused while it is open.
- **Stopping the daemon**: `loom serve stop`. The daemon tells every open
  loom it is stopping, finishes any pause or kill in progress (up to 30
  seconds; the loom that asked still gets the result), saves and exits. Your
  agents keep running in tmux. The next `loom`, or `Ctrl+R` in a loom
  that is still open, starts a new daemon, which picks the sessions back
  up. Don't run `loom serve stop` from inside one of loom's own panes
  unless you mean it: it stops the daemon every open loom uses.
- **When the daemon goes away**, an open loom stays up. A banner on its top
  row says what happened, the panes keep rendering and you can still
  attach to them, and it joins a daemon again as soon as one answers,
  keeping your tabs, selection and any prompt you were typing.
  - After `loom serve stop` (or a newer loom replacing the daemon): `⚠ the
    loom daemon stopped: waiting for one to start (ctrl+r starts it)`. The
    loom looks for a daemon once a second and never starts one itself, so
    a stop stays a stop: press `Ctrl+R` to start one now. Right after you
    run the stop the banner reads `the loom daemon is stopping: finishing
    its jobs in flight`, and `Ctrl+R` waits until that ends.
  - After a crash (the daemon was killed, or failed): `⚠ lost the loom
    daemon: reconnecting (attempt N)`. The loom retries with growing
    pauses (1s up to 30s) and starts a daemon when none runs. If three
    daemons fail to start, or die within 30 seconds of loom rejoining
    them, before one stays up, it stops trying and waits as above, naming
    `serve.log`; `Ctrl+R` tries again.
  - Offline, the keys that only talk to tmux or stay in loom still work:
    moving the selection, tabs, the overview and workbench views, attach
    (`i`, `Ctrl+A`, `Ctrl+T`, `Alt+A`, `Alt+T`), quick input to the
    terminal (`t`), the diff overlay (`d`), the file explorer (`f`), the
    rail and terminal-pane layout keys, scrolling, help and `q`. Every
    other key (`n`, `N`, `I`, `D`, `r`, `R`, `p`, `s`, `m`, `a`, `W`, `S`
    among them) shows `the loom daemon is stopped: n needs it` and does
    nothing. This goes by the key, not by what it is bound to: a key your
    scripts bound is refused unless it is one of the keys above, and a
    script bound to one of those still runs, though whatever it asks of
    the daemon fails with `the loom daemon is unavailable`. A command
    already waiting for an answer when the daemon went (a kill, a pause,
    a prompt you sent) ends with `the loom daemon is unavailable`; check
    the session once you are back. Statuses stay as last shown until a
    daemon is back.
  - Changes to the layout while offline (the rail, the terminal pane, the
    view mode, the split sizes) and the tab you focus take effect at
    once and are saved when a daemon is back.
  - On rejoining, the banner clears and `reconnected to the loom daemon`
    appears. A tab whose workspace was unregistered meanwhile closes, and
    the message says so.
  - `q` while offline quits without saving the open tabs, the split sizes
    or the layout changes above, since only the daemon can write them
    (`loom.log` records `quit.offline_unsaved`); the next `loom` opens
    the tabs of the last time they were saved.
- **Upgrading.** A newer loom replaces an older daemon with its own build
  (`loom: replacing the loom daemon (…) with this build…`). A loom of the
  old build still open waits for a daemon as above, finds the newer one
  and exits with `loom: the loom daemon was replaced by a newer loom (…);
  run loom again`. An older loom refuses a newer
  daemon (`the loom daemon is …, newer than this loom (…): upgrade loom,
  or run loom serve stop`); a flow run's or draft's engine or a `loom flow … wait`
  of the old build that meets one carries on under the daemon's own
  executable (it re-executes it in place, with the same arguments, once
  that file still hashes to the daemon's build; a bounded wait keeps its
  deadline), and where it can't, stops at once, exit 125, saying the
  daemon was upgraded and what carries on with the new loom
  (`loom flow run resume <run>` for a run, `loom flow draft resume <draft>` for a draft). `loom flow gates start`
  always stops. Of two builds of one release, the one of the
  later commit is newer; a build that names no commit (a plain `go build`
  from a source tarball) keeps the daemon that runs, so run
  `loom serve stop` to switch to it. A Nix build of loom names the commit
  it was built from, so a newer one replaces the daemon as a release does.
  A loom started inside one of loom's own tmux sessions never replaces the
  daemon. Its subcommands (`loom job`, `loom session`, …) use an older
  daemon of the same wire protocol as it is (`loom: using the loom daemon
  as it is (…)` on stderr), so an agent's commands keep working after a
  rebuild, and a command only the newer build knows fails saying the daemon
  is older; the TUI, and any loom facing a daemon of another protocol, is
  refused. To upgrade the daemon, run the new loom from an ordinary
  terminal, or stop the daemon first.
- **The daemon's environment** is the one it started with: that of the
  terminal or SSH login whose `loom` launched it. It decides what your
  agents get for `SSH_AUTH_SOCK`, `DISPLAY` and the like (the rest of
  their environment is the tmux server's), the Claude
  credential warning (see [Run Sessions on Several Claude
  Accounts](#run-sessions-on-several-claude-accounts)), and where Claude's
  temp directories are looked for. Starting loom later from another
  terminal changes none of it. To pick up a new environment (a new SSH
  agent, say), run `loom serve stop`, then start loom from the terminal
  you want. The shell in the terminal pane is the exception: the loom you
  are looking at starts it, with its own `SSH_AUTH_SOCK`, `DISPLAY` and
  the like.
- **Where it lives.** While it runs, the daemon holds `~/.loom/loom.lock`
  (with its pid, socket and build, which `loom debug` prints), listens on
  a private socket (in `$XDG_RUNTIME_DIR/loom/`, else `~/.loom/run/`,
  else `loom-<uid>/` in the temp dir), and logs to
  `~/.loom/logs/serve.log`, with a crash it can't log in
  `serve-crash.log` beside it. If the daemon fails to start, loom prints
  what it logged.
- `loom workspace`, `loom account`, `loom session` and `loom web` are
  clients of the daemon, as a loom is: they start one when none runs,
  make their request and exit.
  `loom reset` is the daemon's to make while it runs (it drops the
  workspace's sessions at once); with no daemon it works directly and
  holds the daemon's lock meanwhile, so none starts under it.
  `loom workspace migrate` writes session files itself, so it refuses
  while the daemon runs: run `loom serve stop` first.
- A loom from before the daemon, still running, keeps the daemon from
  starting: quit it first.

You never need to run `loom serve` yourself. Run by hand, it runs the
daemon in that terminal until `Ctrl-C`, which stops it as `loom serve
stop` does (a second `Ctrl-C` exits at once, without saving); if a
daemon already runs, it says so and exits.

### Use Loom from Your Phone

The daemon can serve a web app, an installable page for an iPhone, that
shows your fleet across every workspace, why a session waits and what it
said last. From it you reply to a session, start, pause, resume, kill,
push and merge, and get a notification when a session starts waiting on
you or finishes. It is off until you enable it, listens on loopback only,
and answers only phones you have paired.

- **The header and the status row.** Every screen sits between a pinned
  header and a pinned footer. The header is the screen's own row (the way
  back, its title, its actions) and, on a session, its tabs. The footer is
  the status row: whether the phone is live (`LIVE`, `CONNECTING`,
  `RESTARTING`, or `OFFLINE` with when it last heard from loom), which
  machine it shows (`loom@<host>`), and how many sessions need you (●), are
  your turn (◆) and are working (◐) in the workspaces it shows. Tap a count
  to open that group's next session, and again for the one after. The
  footer hides while the reply box has focus.
- **The fleet.** Sessions are listed by group: **Needs you** (longest wait
  first, with the reason and, for a permission request, the command, file
  or address; a stopped turn whose last message asks you something shows
  as "Asks you" with what it asks), **Your turn** (a turn that finished its
  task as "Done") (marked NEW when the turn ended after this
  phone last opened the session), **Working**, and **Paused** (folded
  away). Each Claude session's row shows its account's plan usage beside
  its age (the 5-hour share, or the weekly one for an account without a
  5-hour limit), amber from 80%; the counts are in the status row. The
  workspace chips are the workspaces open as tabs in loom, in tab order,
  plus any with a session that isn't paused (all of them while no tab is
  open); the phone remembers the chip. A Claude session opens on its
  conversation (below); a session that doesn't run Claude opens on its
  info tab.
- **The conversation.** A session's screen has tabs under its title:
  **conversation** on a Claude session, **changes** while the session
  runs (with its line counts), **terminal** while the host's terminal
  is on and the session runs, **info**, and **mockup** while the
  brainstorming skill's visual companion runs in the session's worktree
  (marked when its screen changed in the latest turn): the page the
  companion shows, sandboxed, with a full-screen view (loom reads it
  with the session key the companion writes, which superpowers 6 and
  later require). A **flow** tab
  shows while the session's worktree holds a flow (a plan with the
  `plan_join` marker or a `**Spec:**` line on its branch, a run of
  `loom flow run`, or a spec still in design), dotted amber while its run
  asks: the stage strip (design, spec, draft, run, record, each opening its
  document), the run's open question as a card (the question, the
  manager's reading and recommendation, the paths, a button per answer and
  a text field when the answer is free), a row per story with its steps
  (dev, gate, review, fix, doc) as cells, and the cost box (the run's
  spend at API list prices, the whole flow's, a projection, and the cost
  per story beside the repo's past runs). A row opens its steps, findings
  and the plan and spec sections it reads. The fleet row shows a flow's
  chip (`flow 2/5 · asks · $4.71`), and **flows** in the fleet's header
  opens every session's flows and the host's past runs. A session with a
  flow card is listed under needs-you as `Flow asks`, and the phone is
  pushed once for it and once when a run or a draft ends (`<plan title>:
  drafted` when a draft ends done, `<plan title>: <status>` otherwise). A
  pipeline's cards push in the same way (`<plan title>: approve the
  skeleton`, `drafted, start the run?`, the outcome, `the pipeline needs
  fixing by hand`), and the ends of its own draft and run push nothing
  beyond them. The
  board's card is the one
  flow screen that answers: it shows what happened, the manager's fix
  options (its pick marked) and each word with what it does; a button
  sends an option or a word, the text field's **Ask** sends a message to
  the manager, whose reply (with any options it proposes) shows in the
  card's discussion, and **Answer with this** sends the text as your
  answer where the question takes one (on a pipeline's skeleton, the
  field takes a note and **Send back** sends it back); an engine-lost card has a resume
  button; the other flow screens only show. A live pipeline's state leads the
  board's phase line. A strip under the tabs shows the session's state
  and age, its line counts, its pull request and its account's usage; tap
  it for the info tab. The
  conversation is its recent turns: each prompt (yours, a background
  task's, or a subagent's report), Claude's replies as it formatted them,
  its thinking as a folded line (tap to read it), and its tool calls as
  one-line steps folded under a count (tap to open; the newest turn's run
  is open while Claude works, its running step marked). A subagent's step
  is a link to that subagent's screen. **↑ earlier turns** loads more. A
  session that waits on you ends its conversation in a box that says why
  and lists what it asks, each answered there, above the reply box. Every
  tab but a subagent's ends in the reply box, and a reply you started
  stays as you switch tabs. Going back from a subagent or another tab
  returns you to where you were, then refreshes.
- **The info tab.** Tiles for the session's changes, its pull request
  (which opens on GitHub) and its account's usage (both windows, and when
  each resets), its subagents by name (a row opens that subagent's
  screen), the actions, and the reply box.
- **A subagent's screen.** Its description is the title, with the session's
  tabs under it and a strip by its state: running with its age, finished
  (idle for a teammate) or unknown, then its type, and **session needs
  you ›** while the session waits. It shows the subagent's own turns, its
  brief first, and refreshes while it runs. It has no reply box. It reads
  **Starting…** until the subagent's record is written, and **This
  subagent's record is gone.** when it never is.
- **The changes.** The worktree's diff against its base commit, file by
  file: tap a file for its hunks. It refreshes while the session works and
  shows no tool output.
- **The terminal.** The **terminal** tab is the session's worktree shell
  (the one the TUI's terminal pane shares, kept by tmux), in a frame of its
  own. It shows while the host's terminal is on (`loom web terminal on`) and
  the session runs, not paused, busy or recoverable, and it comes and goes
  as the host turns the terminal on or off, with no reload; a link to it
  while it does not apply says why. On the desktop (1024px and wider) it
  takes the keyboard when you open it: type into it, scroll with the wheel
  and select with the mouse, copy with ⌘C or Ctrl+Shift+C and paste with ⌘V
  or Ctrl+Shift+V (Ctrl+C is the shell's interrupt). ⌘K opens the command
  palette from inside it, while Ctrl+K goes to the shell (readline's
  kill-line): open the palette from the top bar's box there. A full-screen
  program (vim, less, htop) gets no mouse and no wheel: drive it with keys.
  The panel says **Connecting…** and **Reconnecting…** (after loom
  restarts or the network drops it reconnects on its own and keeps the
  scrollback once), the reason when the terminal closes, and, after
  **The shell exited**, a **Start a new shell** button.
  On the phone the terminal takes no keyboard of its own: a row of keys
  sends **Ctrl-C**, **Ctrl-D**, **Tab**, **Esc** and the four arrows, and a
  command line under it types into the shell. **Enter** sends the line and
  a return (a bare Enter sends just the return) and keeps the keyboard up.
  The keys and Enter wait while the terminal is not connected, the line
  keeping its text and nothing being queued. A finger dragged on the screen
  scrolls its history and a flick carries on. **Select** opens a sheet with
  the whole screen and scrollback as plain text, where a long press selects
  and iOS's own Copy copies (loom copies nothing itself); the sheet's footer
  says whether the terminal is drawn by WebGL or the DOM. Using the shell
  from the phone sizes the shared shell to the phone's width (about 48
  columns) until it is used somewhere else.
- **Replying.** The reply goes to Claude through the loom mod, as
  `loom session send` does, queued behind the running turn. It is refused,
  with the reason, for a session with no live mod or another agent than
  Claude. A reply whose first word is a slash command runs it: `/compact
  [instructions]`, `/clear`, `/model <name>`, `/reload-skills`, or any skill,
  plugin or user command the session's Claude lists (see [Session
  Subcommands](#session-subcommands) for what is refused). Its result
  arrives as a notice.
- **Quick replies.** While the reply box is empty, chips above it fill it
  with a reply you use often; Send sends it. They start as `yes`,
  `continue`, `/compact` and `/clear`; edit them in Settings, one a line,
  at most 12. Every paired phone shares the list.
- **Questions and permission prompts.** Loom answers none itself. The
  dialogs a waiting session's Claude holds open through the loom mod are
  listed in its needs-you box, and you answer each there: a question's
  options, Other, a note, or Chat about this; a permission's Allow, one of
  its suggested rules (one that persists asks first), or Deny with an
  optional message. One already answered in Claude is refused, with the
  reason. **Open in Claude**, below them, links to the session's Remote
  Control page on claude.ai, where you read the whole conversation; it
  shows only while Remote Control is connected for that session, and
  otherwise the card says Remote Control is off for it.
- **Actions.** Kill, push and merge ask first, and the sheet names what
  happens (kill ends the tmux session, force-removes the worktree and
  deletes the branch unless the session checked out an existing one;
  uncommitted changes, commits on no other branch, and the stash of a session
  an older loom paused are
  [kept under a git ref](#get-back-what-a-kill-kept) for 30 days, ignored
  files are not; push pushes the branch's commits and commits nothing; merge asks which
  session's branch to merge in).
  Push and merge work on a paused session as well.
  Pause and resume do not ask. An action the daemon refuses shows the
  daemon's reason. Work that kill or resume reports is always shown: it
  can be the only record of your work.
- **Notifications.** Turn them on from the app's settings with a tap (iOS
  requires the tap, iOS 16.4 or later, and only for an app installed to the
  Home Screen); the phone can take minutes to finish. Each device
  chooses *waiting*, *finished* or both, and can pause them for an hour. A
  flow's question (a flow card) is pushed under *waiting* and a flow run's
  end under *finished*, and both open the session's flow board. A
  notification is tagged by session, so a session shows at most one, and
  opens it (on its mockup tab while that is new and no dialog is open); the
  Home Screen badge counts the sessions that need you, and the app keeps
  it in step with the stream. Loom cannot clear a notification that went
  stale: tapping it shows the current state. If a push service stops
  accepting a device, or the app finds when it opens that the phone has
  dropped its subscription (Apple goes on accepting pushes for one),
  `loom web devices` shows `expired` or `failing: <status>` and the app's
  Settings says so ("Notifications stopped; turn them on again." or
  "Notifications are failing (<status>); turn them on again."). When the
  app finds the phone's own subscription gone it also says "Notifications
  stopped on this phone. Turn them on again in Settings."
- **The new app.** A new version of the phone app is being built beside
  this one. Settings has **Try the new app**, which switches this phone
  (the choice is per phone, kept in a cookie, and nothing else about the
  pairing changes: the same device, notifications and Home Screen icon).
  The new app draws every screen the classic one does, pairing included,
  and Settings has **Back to classic**, which switches back. Offline, the
  switch happens the next time the app opens.

- **The desktop layout.** The new app draws a desktop layout whenever its
  window is 1024px wide or more, with nothing to turn on: a top bar across
  the window (the link's pill, `loom@host`, the workspace filter, the counts
  of sessions that need you, wait for your turn and are working, and links
  to new session, flows and settings), a sidebar of the fleet's sessions
  (two lines each: the title and age, then why it waits, its flow's state or
  what it said last), the screen you are on in a pane of its own, and, from
  1280px, an inspector at the right showing another view of the same
  session (its tab strip never repeats the tab on the left, and its choice
  is kept in this browser). The fleet screen has no sidebar, since it is the
  same list. Under 1280px the session's tabs reach every view.
  A confirmation is a centred dialog and toasts sit at the bottom right. A
  **search box** in the top bar, after `loom@host`, **opens the palette**,
  as do ⌘K on a Mac and Ctrl+K elsewhere, from anywhere, a text field
  included. One box finds any session (by its title, its branch or its
  workspace's name, paused ones too), runs a command on the session you are
  on (pause, resume, push, merge, kill) or on the app (turn notifications
  on, unpair, back to classic, show or hide the sidebar, show or hide the
  inspector; turning notifications on and unpair act only from Settings),
  and opens a place (the session's tabs, the fleet, new session, the host's
  flows, settings). With nothing typed it lists the
  sessions that need you first. Enter opens the highlighted one, Esc closes
  the box. A command that cannot run now (no session, not on Settings) is
  left out while nothing is typed and shown dimmed, doing nothing, once you
  type; with the daemon unreachable every command but back to classic and
  the two view toggles is dimmed too. Kill and the other commands that
  ask first still ask. Nothing about it is on the phone, which keeps its
  tabs and footer. The layout follows the window as it resizes, and under
  1024px it is the phone's. To open it on the machine that runs the daemon,
  use `loom web open` (below).

#### Set it up

1. **Reach the daemon.** The daemon listens on a loopback port, and a
   Cloudflare tunnel run by a `cloudflared` service on the same machine
   carries your host name to it. With a tunnel named `loom` (made once
   with `cloudflared tunnel login`, `cloudflared tunnel create loom` and
   `cloudflared tunnel route dns loom loom.example.com`), the tunnel's
   `config.yml` routes the host name to the port:

   ```yaml
   tunnel: <tunnel id>
   credentials-file: /home/<you>/.cloudflared/<tunnel id>.json
   ingress:
     - hostname: loom.example.com
       service: http://127.0.0.1:7420
     - service: http_status:404
   ```

   Run `cloudflared tunnel run loom` as a service under its own user. Leave
   the Host header as the browser sent it: loom answers 421 to a request
   whose Host is not the origin's host and port.
2. **Turn it on.**

   ```bash
   loom web enable --listen 127.0.0.1:7420 --origin https://loom.example.com
   ```

   `--listen` is a loopback address (`127.0.0.1:<port>` or `[::1]:<port>`),
   not a host name, and its port is 1 to 65535 (0 is refused); `--origin`
   is `https://<host>[:<port>]` with no path
   (for development only, `http://127.0.0.1:<port>` or
   `http://localhost:<port>`; the app works on one, but no notification is
   sent, since push needs an `https` origin and `loom web enable` says so).
   The daemon applies them at once, and the
   command waits a few seconds to say whether it serves or why not (the
   port is taken, say). The settings are kept either way. Running
   `loom web enable` again with the same values while the web serves changes
   nothing and says so; after a bind that failed, it retries the bind: free
   the port, then run it again.
3. **Install the app.** Open the origin in Safari on the iPhone and use
   Share, then Add to Home Screen. Opened in Safari, the app shows these
   steps instead of pairing; the installed app keeps its storage apart from
   Safari's.
4. **Pair.** On the machine, run `loom web pair --name iPhone`; it prints a
   code such as `K7QM-2XPA`, when it expires and the origin. Enter the code
   in the installed app. A code works once and for ten minutes; a second
   `pair` for the same name replaces its code; at most four codes wait at a
   time; five wrong codes void every waiting one (run `loom web pair`
   again); sixteen devices at most. A daemon restart voids the codes.
5. **Notifications.** In the app's settings, tap to turn them on.

**On the daemon's machine.** `loom web open [--name <device>]` opens the app
in this machine's browser with no tunnel, at the listener's local origin,
`http://loom.localhost:<port>` (browsers resolve `*.localhost` to loopback; a
listener on `127.0.0.1` or `[::1]` has one, `loom web status` shows it as
`Local:`, and a listener on any other loopback address has none). Bare
`localhost` and `127.0.0.1` are not served: a cookie set there would reach every
server this machine's browser reaches on any port. The name is `desktop` unless
`--name` gives another. For a name not paired yet it makes a code and opens the
link that carries it (`<local>/?ui=next#/pair?code=…`: the app takes the code out
of the address before it does anything else, and it works once, for ten
minutes); for a paired name it opens `<local>/?ui=next` and says so, and
`loom web revoke <name>` unpairs it for another go. The URL is always printed.
The command refuses, minting nothing, while the web is off (when `web.json` is
left alone it quotes why, as `loom web status` does in its `Error:` row) or not
serving, or when the listener has no local origin. If no browser opens (no
display, over SSH) it says so, leaves the URL for you and exits 0. Each origin
holds its own device cookie, so this browser and a phone on the tunnel are
separate devices. Safari may not resolve `*.localhost`: pair a Safari desktop
through the tunnel with `loom web pair`.

Two things are accepted on a single-user machine, and not on a shared one. The
pairing link, code included, is the opener's argument, so another local user can
read the code from the process list (`ps`, `/proc/<pid>/cmdline`) while the
opener or a freshly started browser runs; the code works once and for ten
minutes. And the `loom.localhost` device cookie goes to whatever listens on
loopback at the port the browser is steered to, so a hostile local listener
there can read it.

`loom web devices` lists each device, when it paired and was last seen, its
notifications and its push state; `loom web revoke <name>` (or `--all`)
unpairs one: its stream ends, its push subscription is dropped and the app
returns to pairing. `loom web disable` turns the web off and keeps the
devices and the origin, voids the pending pairing codes, and sends no push
until it is on again (the phones' subscriptions stay, so turning it on
resumes pushes without them subscribing again); `loom web status` shows
the settings, whether it serves and why not, its local origin and the device
count. The
settings live in `web.json` in the global dir, which only the daemon
writes; a `web.json` that fails to load (unreadable, a newer version than
this build, or a stored address, origin, name or key that is not valid) is
left alone: the web stays off, `enable` and `revoke <name>` refuse
(`disable` says the web is already off), `pair` says the web is off, and a
notice says why; fix or move the file by hand.

`loom web terminal on` lets a paired device open a shell in a session's
worktree (the one the TUI's terminal pane shows for that session, shared
with it and kept by tmux as `loom_term_<title>`); `loom web terminal off`
closes every open terminal connection and refuses new ones. It is off by
default and works while the web is off. It is set only on the host, with
these commands or the `Web Terminal` row in Settings (`S`), never from the
app, so a stolen device cookie cannot turn it on. It is stored as `terminal`
in `web.json`, which a build older than this one drops when it rewrites the
file, which turns the terminal off; `loom web status` shows it as
`Terminal:`. The app's session screen shows a **terminal** tab while it is on.

**What the tunnel means.** Cloudflare ends TLS at its edge and reaches loom
over plain HTTP on loopback, so Cloudflare can read the traffic, the device
token included. A token is revocable per device, and Cloudflare Access can be
put in front of the host name with no change to loom.

#### Keep the daemon up (a systemd user unit)

The app answers only while the daemon runs. To have it after a reboot, run
`loom serve` as a systemd user unit, `~/.config/systemd/user/loom.service`:

```ini
[Unit]
Description=loom daemon

[Service]
Type=simple
ExecStart=%h/.local/bin/loom serve
Restart=on-failure
RestartSec=5
# Leave the jobs the work queue runs alone when the unit stops or restarts:
# each runs in a session of its own and outlives the daemon.
KillMode=process
# The login environment, which a user service does not inherit (below).
EnvironmentFile=-%h/.config/loom/serve.env

[Install]
WantedBy=default.target
```

Enable it with `systemctl --user enable --now loom`, and
`loginctl enable-linger $USER` so it starts at boot without a login.

**The unit needs your session's environment.** The daemon passes its own
environment to every agent it launches, and a user service starts with
almost none: `PATH` must reach `claude`, `git`, `tmux` and your tools, and
`SSH_AUTH_SOCK` (and `DISPLAY`, and the rest of what your agents use) must
be set, or every session the daemon starts runs without them. Either import
them from a login shell before the unit starts, with
`systemctl --user import-environment PATH SSH_AUTH_SOCK`, or write them to
the file the unit reads, `~/.config/loom/serve.env`, as `NAME=value` lines
(`PATH=/home/you/.local/bin:/run/current-system/sw/bin`, for example). Either
way, restart the unit after changing them (`systemctl --user restart loom`):
a daemon keeps the environment it started with.

After installing a new loom build, restart the unit too. A `loom` you start by
hand that finds an older daemon replaces it with a detached daemon of its own,
outside the unit.

**`KillMode=process` is what lets jobs survive a restart.** The work queue's
running jobs belong to the unit's cgroup. Under systemd's default
(`control-group`), `systemctl --user restart loom` kills every one of them with
the daemon; with `KillMode=process` only the daemon's own process is stopped,
and the restarted daemon adopts the jobs that are still running (see
[The Work Queue](#the-work-queue)).

#### When something is wrong

| You see | Cause |
|---|---|
| The app says "Can't reach loom" and when it last updated; the browser shows 502 | The daemon is not running, or the tunnel cannot reach the port |
| 421 | The Host header is not the origin's host and port: the tunnel changed it, or `--origin` is not the address the phone opens |
| 403 on an action | The request's `Origin` is not the configured origin |
| "loom is restarting" | The daemon stopped; the app reconnects by itself |
| Pairing says the code is wrong, used or expired | Run `loom web pair` again; a code works once, for ten minutes |
| `loom web open` says it could not open a browser | The URL is printed above the message: open it yourself (a code it made works for ten minutes); over SSH there is no display to open it on |
| `loom web open` says the web app is off and its settings file is left alone | `loom web enable` refuses too: fix or move `web.json` by hand (the message quotes why it failed to load; `loom web status` shows it as `Error:`), then run `loom web enable` |
| `loom web open` says there is no local origin | The listener is bound to another loopback address than `127.0.0.1` or `[::1]`: run `loom web enable` with one of those |
| `loom web enable` says it is not serving | `loom web status` shows the reason, usually a port that is taken; the settings are kept. Free the port and run the same `loom web enable` again: it retries the bind |
| The fleet is greyed with every action off | The app shows its last snapshot until the stream is back |
| No notifications | The app is not installed to the Home Screen, notifications are off or paused for the device, the origin is a development `http://127.0.0.1:<port>` or `http://localhost:<port>` (push needs `https`), or `loom web devices` shows `expired` or `failing` |
| `loom web enable` says the daemon did not say whether it serves | The web layer may have stopped (a panic, or it failed to start with the daemon, which is only logged), and `loom web status` then shows `Serving: no` with no reason. Restart the daemon to start it again (`systemctl --user restart loom`, or see [The Loom Daemon](#the-loom-daemon)); sessions keep running; the daemon's `serve.log` says what happened |

### Integration API

A second listener for programs on this machine, such as Weaver. It takes a bearer token only: no cookie, no Host or Origin check, plain HTTP. The phone web's listener still refuses a bearer.

Set it up with `loom integration enable --listen 127.0.0.1:7421` and `loom integration token add weaver`, then send `Authorization: Bearer <token>` with each request.

It serves the routes whose `Auth` line in [`docs/specs/web-api.md`](docs/specs/web-api.md) names the integration listener, and `GET /api/v1/integration/stream`; every other path is a 404. That list is generated from the route table, so it is the one to read: creating, finding and reading a session, `GET /api/v1/workspaces` and `/launch-defaults`, a session's reads (`turns`, `chats`, `diff`, `commands`, its flows, a job's log, the mockup page) and its actions (`send`, answering an ask, `pause`, `resume`, `interrupt`, `kill`, `push`, `land`, cancelling a held message), and `PUT` and `DELETE /api/v1/weaver`. Their bodies are in the same file.

- **Launch defaults.** `?workspace=` is an ID (all digits) or a registered name. It answers what a new session in that workspace would start with (`account`, `model`, `permission_mode`, `effort`), the choices (`accounts`, `models`, `permission_modes`, `efforts`), and each account's plan usage (`usage`, the stream's shape) with `usage_stale_after_s`, the age past which a sample is old.
- **Create.** `workspace` is an ID or a registered name. `mcp_servers` (`{<name>: {command, args, env}}`, at most 8, a Claude workspace only) is written 0600 to the workspace's config dir under `mcp/` and removed with the session. `instructions` (text, at most 64 KiB after trailing whitespace is trimmed, a Claude workspace only) is put in the session's system prompt at every launch (the start, a resume, a restart, a crash recovery), after loom's own context when the workspace has that on, so it outlives a compaction; it does not reach subagents, cannot be changed later, and is removed with the session. A workspace whose program names its own `--append-system-prompt-file` takes none (400), since Claude reads only one such file. `GET /api/v1/launch-defaults` answers `instructions: true` when a create in that workspace takes it; a loom from before the field leaves it out and answers 400 to a create that carries one. `branch` names an existing branch, local or on origin, to continue instead of cutting a new one, such as a pull request's after its session closed. Origin's copy is fetched first, and a local copy behind it is fast-forwarded; a local copy ahead of it is used as it is. It is refused, before anything is created: 400 for a name git won't take, a branch neither has (send `feat`, not `origin/feat`) or the global workspace, which has no repository; 409 for the workspace's base branch, a base branch that can't be resolved, a branch checked out in any worktree (another session's included) or being rebased or bisected in one, and a local copy diverged from origin's; 502 when the fetch fails, its git error in `serve.log` only. A kill keeps the branch, and the session's diff and Land compare it with the workspace's base from where the branch leaves it.
- **Weaver.** `PUT /api/v1/weaver` takes `{"url": "<Weaver's origin>", "api_key": "wvk_…"}`, which the daemon stores in `weaver.json` (mode 0600) and uses for memory sync: 204, or 400 with a text that quotes neither value. `DELETE /api/v1/weaver` forgets both and memory sync stops (204). The token that calls them needs no session of its own.
- **Review and push.** A session's jobs (with their IDs) and its flows (with their `plan` paths) are on `GET /api/v1/sessions/{id}`; read a job's log, a flow's board or one of its documents with those. `POST /api/v1/sessions/{id}/push` pushes the session branch's committed tip to `origin` now, as the phone's push and `p` do: no commit, no force, no browser, and never the workspace's base branch. It answers `{branch, head, notices}`, `head` the full SHA pushed; a refusal or a failed push is a 409 with the model's words. The session object's `push` is `{auto, head, at, error, error_at}`: whether its workspace [pushes on commit](#push-on-commit), the last SHA pushed since the daemon started and when (`""` for none), and the latest attempt's failure and when (`""` once a push succeeds).
- **Diff.** `GET /api/v1/sessions/{id}/diff` answers `{base, head, against, files}`: the worktree's diff against the session's starting commit (`base`), and `head`, the full SHA of the session branch's tip, read just before the diff. The diff is of the worktree, so it can also show uncommitted changes beside the head's commits. `?against=head` diffs the worktree against `head` instead: only what is not committed yet, untracked files included, for a caller that shows the committed part from elsewhere. `against` in the answer says which it is (`base` or `head`); an older loom ignores the parameter and leaves the field out.
- **Land.** `POST /api/v1/sessions/{id}/land` (from a shell, [`loom session land`](#session-subcommands)) fast-forwards the workspace's base branch (the one sessions are cut from) to the session's branch in the local repository, where it is checked out or, if nowhere, by moving the ref. Nothing is pushed, but where the base is checked out the repository's `post-merge` hook runs in that checkout, as after any merge there. To land only what you reviewed, send the diff's `head` back as `{"head": "<full sha>"}`: if the agent committed since, the land is refused with a 409 (`the branch moved since it was reviewed`) and nothing changes; read the diff again. The commit compared is the one landed, so a commit made while the land runs stays off the base. A session cut from `origin/<base>` while it was ahead of the local base lands the same way: the fast-forward takes the local base past origin's commits to the session's tip. No body, `{}` or an empty `head` lands whatever the tip is, and a `head` that is not 40 or 64 lowercase hex characters is a 400. It answers `{base, head, already, notices}`, and a repeat answers `already: true`; `head` is where the base is after the landing. It refuses, changing nothing: a session that is paused, not started or busy, uncommitted or untracked files in the session's worktree, a branch with no commits, a session not cut from the base (its starting commit is on neither the local base nor `origin/<base>`), a base that moved since the session branched (merge it into the session first), a base checked out with uncommitted changes, a base being rebased or bisected in a checkout, a base that exists only on origin, and a file in the base's checkout, untracked or ignored (a local `.env`), at a path the branch tracks, which the refusal names. A retry while the first land is still running fails safe, with a dirty-checkout or lock message.
- **Interrupt.** `POST /api/v1/sessions/{id}/interrupt` ends the session's running main turn as Esc does: its work is kept, the session stays alive, and messages waiting for it are delivered next. It answers `{interrupted, notices}`, with `interrupted: false` when no turn ran. It is refused with a 409 while the session has an ask or dialog open, and the session object's `interrupted_at` records when loom last cut a turn.
- **Ownership.** A token reaches only the sessions it created; any other is a 404 `no such session`. Revoking a token and adding one under the same name reaches them again.
- **Statuses.** 401 `this token is not valid`; 400 `an integration route takes no cookie`; 503 `the request did not finish in time`, where the phone gets a 202.
- **Security.** A token is a credential for whatever the sessions it creates can do, and a non-loopback bind exposes it to that network.

### Memory Sync with Weaver

Weaver keeps each repository's Claude memory. Once Weaver has connected (it calls `PUT /api/v1/weaver` on the integration API, above), a session of a repository whose git remote matches a Weaver repository the Loom Agent user can see does this:

- **At launch,** Claude's auto-memory directory is `~/.loom/memory/<repository id>/` (the global dir's `memory/`), which Loom fills from Weaver first: Weaver's generated MEMORY.md and every topic file. It replaces the `autoMemoryDirectory` of your own Claude settings for that session. A new session or a resume waits up to 5 s for the fill, and then goes ahead anyway.
- **While it runs,** every file Claude writes in that directory reaches Weaver within seconds, with the workspace, session and agent it came from; a file you change or delete there yourself is found within a few seconds and pushed too (as `loom-watcher`). MEMORY.md is never pushed. Edits made in Weaver reach a session at the next launch, not while it runs.
- **The first time,** an empty store that never held a memory takes the memories Claude used for that repository before, once.
- **When Weaver can't be reached** the session starts on the local copy and a notice says so (`memory not synced with Weaver (unreachable); using the local copy`). A session that gets no Loom hooks (Windows, a program that passes its own `--settings`) starts as before, with a notice saying why.

A repository Weaver doesn't have, and every session while Weaver isn't connected, behave as before. `loom integration status` shows a `Weaver:` line (`not connected`, or `connected to <url> since <time>`, or why `weaver.json` was left alone). How it works: [`docs/claude/memory-sync.md`](docs/claude/memory-sync.md).

### The Work Queue

Builds, test suites and benchmarks from several sessions at once can starve a host. The daemon keeps a per-host queue: a session (or you) submits a command with `loom job`, the daemon starts it when its claim fits what the host has left, runs it detached from the daemon, and tells the submitting session's Claude when it ends. Loom's Claude context tells agents to use it. Nothing rewrites an agent's commands, so work not submitted through `loom job` competes as before. The scheduler is not available on Windows.

```
loom job run -d "tests" -- cargo test       # queue it, follow it, exit with its exit code
loom job submit -d "tests" -- cargo test    # queue it and return; a message arrives when it ends
loom job submit -d "tests" --after 14 -- cargo test   # held until job 14 ends done, then queued at its place
loom job submit -d "e2e" --lock port:4300 -- pnpm exec playwright test   # waits while another job holding port:4300 runs
loom job wait 14                            # follow a job again
loom job wait 14 --for 170                  # wait at most 170 s, then say how it stands
loom job logs 14 -f                         # its output, following
loom job list --all                         # running, queued and the finished ones kept
loom job cancel 14
loom job beliefs                            # what the scheduler learned of each command, and how well it parallelises (--repo NAME for one repo)
loom job beliefs show 3f9a1c2b7d10          # one command in full: claim, usual duration, how it scales, the agent's prior and notes, runs
loom job beliefs forget 3f9a1c2b7d10        # drop a command's history (a new toolchain, a rewritten build)
loom job agent                              # the scheduler's agent: its state, today's calls and cost, its recent calls (--json, --calls N)
```

- **No shell.** The command runs as given, in the folder you ran `loom job` from, with your environment. Write a pipeline as `-- sh -c '…'`. A command given as one word with spaces in it that names no program (`loom job submit -- "cargo build --release"`) is refused, saying how to split it.
- **Sizing.** The scheduler sizes each job from what the same command measured before: the same repo (every worktree of it counts as one), the same folder in it, and the same command once wrappers such as `env A=1`, `direnv exec .` and `nix develop -c` are set aside. Memory is the largest peak of its last 10 done runs plus 15%; cores are the busy cores those runs used, plus a quarter, never more than the default claim; an I/O slot goes to a command whose runs write 2 GiB or more. A command whose runs keep well over their cores busy (one that ignores the hint variables, such as a test runner that sizes its workers to the machine) claims the cores it takes, up to the cap. A command with no done run yet borrows from its family: the runs of commands in the same folder that run the same tools on the same crates or packages, whatever their test filters, output trims (`| tail -40`), environment or flag order. With no family run either it takes the agent's estimate or the default claim (and a failed run's peak only raises it). `submit` says how it sized the job (`sized 8c/16G io (learned from 5 runs)`), and `loom job list` and the work view show where each claim came from (`learned·5`, `family·3`, `default`, `yours`); `loom job beliefs show` names a belief's family. What it learned is in `~/.loom/jobs/beliefs.json`.
- **Spare cores.** The scheduler also learns how each command scales: from the CPU time, wall time and cores of its done runs, the share of its work that runs in parallel and the most cores it uses at better than 50% efficiency (at most twice the most cores it has had). When a command has run at two widths, the scheduler compares its busy cores at each, so a command that waits more than it computes (a test suite) is seen to scale too, and its claim never shrinks below a width it ran at least 1.25× faster at. On an idle host, when no other job waits, a job that scales starts with spare cores up to that width, always leaving one default claim free for the next job, and with memory in proportion; its claim reads `4+2c/3G` (4 cores sized, 2 spare), the hint variables carry all 6, and `run` and `wait` say `job 21 started after 6s with 2 spare cores (4+2c/3G)`. `submit` says how far a job could go (`up to 6 cores when idle`). A command whose runs have only one width, or whose two widest widths still gain, *explores*: when no job waits and the host's idle cores (over the last 30 s, outside load included) cover the extra cores and the reserve, it starts at twice its widest width, or at least 1.5× when the room is less, so the next sizing has a second width to compare; `submit` says `explores 4 cores when idle`, `loom job list` and the work view `exploring 4 cores (was 2)`, and `loom job beliefs show` says what the next quiet run explores. Turn it off with `explore: false` in the global `~/.loom/config.json`. An explicit `--cpus` or `--mem` forgoes spare cores, and usual durations are given at the cores a job gets.
- **Claims.** `--cpus N` cores and `--mem N` GB (whole GB: `4`, `4G`, `4GB` or `4GiB`) override the sizing, part by part; `--cpus` with `--mem` makes the whole claim yours, `--io` takes an I/O slot, and `--exclusive` takes the whole host (it cannot combine with the others). `submit` warns when `--mem` is below what the command has used. A job starts when its claim fits within the caps beside the running jobs' claims; otherwise `loom job list` and the work view say why it waits ("needs 8 cores (4 free)"). A claim is used for admission only: nothing stops a job from using more.
- **How long.** Once a command has run, `submit` and `run` say how long it usually takes (`usually 2m`; `about 5m` for the agent's estimate), `loom job list`'s `USUAL` column shows it, and a queued job's wait says when it is expected to start (`starts ~3m`, from running admission forward over those durations). A job that has run past max(2 × its P90, P90 + 5 minutes), once its command has three runs, is overdue: `list` marks it, the work view shows `⚠`, and `run` and `wait` say so once (`loom: job 14 is overdue: 9m so far, usually 2m`). Nothing is sent to the owner.
- **Holds.** A job reserves its whole claim while it runs, unless its command's past runs say it no longer needs it (or it leaves its memory unused, under greedy admission below). The scheduler records how each done run used memory and cores as it went (measured in CPU-seconds of progress, so a busy host doesn't skew it) and keeps that for a command's last 5 runs. Once a running job has reached its usual peak and gone past the point where those runs peaked, and its last two samples sit within what they used from there on, it holds only that, plus 15% for memory and 25% for cores: other jobs start in what it gave back. A job without 3 such runs, one adopted by a restarted daemon, one with an `--exclusive` or a full `--cpus`/`--mem` claim, or one that outlasts every past run holds its claim. A job that uses more than it holds goes back to its claim for the rest of its run, and its command holds its claim for its next 10 runs. The work view shows a lowered hold beside the job's peak (`holds 1c/2G`), its header reads `8/14 held · 12 claimed`, and `loom job list` adds the same text after the claim. Turn it off with `release_past_peaks` ([Scheduler Caps](#scheduler-caps)).
- **Order.** First fit, so a small job can pass a big one that waits for room, until the big one has waited past `starve_after_minutes` ([Scheduler Caps](#scheduler-caps)); then nothing else starts before it. A job that wouldn't fit even with no job running (its forecast peak passes the memory budget below, which memory used outside the queue shrinks) never holds the rest back: it waits `the host leaves N with no job running` until that memory comes free. Once a job has had no room for a minute its submitter is told, since its place in line says nothing of when it starts: `run` and `wait` say `loom: job 14 cannot start as it is: needs ~12 GB at its peak (the host leaves 8 with no job running), and no running job's end changes that; if the command needs less, cancel it (loom job cancel 14) and submit it again with --mem`, `wait --for` says the same in its last line, and the daemon sends it to the session that submitted the job as a message, once a job, whether or not a message was asked for at the job's end. It sends none for a job whose submitter takes no messages (below). A job the owner's paused jobs keep out, and one a lowered cap left over it, are told the same way. The owner can also step in from the work view: `s` starts a queued job now, `h` parks one, `p` pauses a running one; `loom job list` shows a parked job waiting `parked by you` and a paused one `paused by you`.
- **After another job.** `--after N` holds a job until job N ends. N must be the same session's (or, from a plain shell, a plain shell's) and not have failed. When N succeeds, the job joins the queue at N's place in line, ahead of anything submitted after N; when N fails, is cancelled or is lost, the job is cancelled, and so is every job held after it (`loom: job 15 was cancelled because job 14 failed (exit 101)`). Use it to free a build's memory while its tests run: submit the build, then, `--after` it, the step that runs what the build made (the test binaries, or an archive of them), since a step that rebuilds does so on its own, smaller claim, and its message says when it peaked at over twice that. A held job shows as `held` in `loom job list` and the work view, with what it waits on (`after job 14 (running)`), and the work view's `x` on its prerequisite names it. One message reports a chain of one agent's jobs: a build that succeeds sends none when its dependent's message goes to the same agent (or the same main conversation), and that message names it (`(2s in the queue, after job 14 "build tests", done in 3m10s)`) and, just above its own log, gives a line to each job that ran before it in the chain, nearest first and at most 20, however the dependent itself ended (`Job 14 "build tests" was done in 3m10s. Log: ~/.loom/jobs/14/output.log`); a job that had already ended when its dependent was submitted sent its own message and gets no line. A build whose dependents are another agent's, or send no message, sends its own. A build that fails sends its own, naming the jobs it cancelled, and another agent whose job it cancelled is told too. A chain's finished jobs stay listed, with their logs, until the chain is reported, however many other jobs end meanwhile (up to 20 back from the job that waits or runs). Each step is sized on its own: a command run after another learns apart from the same command run cold.
- **Locks.** `--lock NAME` (repeatable, up to 8) holds a named lock while the job runs: a job naming a lock another running job holds waits its turn (`waits for lock port:4300 (job 884)`), whatever the caps leave. Use it for jobs that bind one fixed port, or share any other resource the scheduler can't see, across sessions and worktrees: `--lock port:4300 --lock port:4310`. A lock is a name of 1–64 letters, digits and `. _ : / -`; it is host-wide, and freed when its holder ends, however it ended, so unlike `--after` a failed holder cancels nothing. A job waiting for a lock never holds the queue back. When a job fails and its log says a port was already in use, its message suggests the lock to take. A daemon older than this build ignores locks, so `submit` and `run` cancel the job and say so.
- **Parallelism.** The CPU claim is the job's parallelism: loom sets `CARGO_BUILD_JOBS`, `RUST_TEST_THREADS`, `NEXTEST_TEST_THREADS`, `MAKEFLAGS=-jN`, `NIX_BUILD_CORES`, `CMAKE_BUILD_PARALLEL_LEVEL` and `GOFLAGS=-p=N` unless your environment already sets them, and `LOOM_JOB=<id>` and `LOOM_JOB_CPUS=N` always. A tool that reads none of them (Playwright, vitest, tsc) sizes its workers from the host's cores, whatever the claim: have the repository's config or script read `LOOM_JOB_CPUS`. It also sets `SCCACHE_CLIENT_SIDE=1`, so sccache runs each compile inside the job, where it is measured and held to the claim, rather than in its shared daemon (set it to `0` to keep a job server-side; sccache ignores it when `SCCACHE_LOG` is set). On Linux a running job's cores and memory sum every process in its session, short-lived ones included.
- **Confinement.** On Linux each job runs in a systemd scope of its own (`loom-<tag>-job-<id>-<attempt>.scope`), created by your user's systemd before the command starts, in a slice of the daemon's (`loom_<tag>.slice`). Its CPU share is weighted by its claim, and the slice is weighted below your agents' panes (`jobs_cpu_weight`), so a busy queue yields to an agent that needs a core. The queue reads each job's memory (its working set: what it uses less file cache the kernel can drop) and CPU time from its cgroup, every process it started included, and a cancel's SIGKILL reaches the whole scope. When systemd can't be reached, or `contain` is off, jobs run as before, sampled from their sessions, and the work view says `uncontained: <why>`; the daemon tries systemd again every minute.
- **Greedy admission.** While jobs are contained, the queue admits by forecast rather than by summed claims. It packs jobs into a memory budget: what the running jobs use now plus the memory the host has available, less a reserve for everything outside the queue (`interactive_reserve_gb`), up to `memory_gb`. Each command whose last runs left 3 usage curves (memory over its progress, rise and fall) is predicted from them: a running job from where it is now, a waiting one from its start, each step given 15% and widened in time; a job starts if the jobs' predictions summed stay inside the budget until its expected end, so two jobs whose peaks come at different times run together though their claims would not fit. A command without curves counts at its claim when it starts, and at less the longer it runs without using it: from 3 minutes on what it reserves halves every 2 minutes, down to 1.3 times the most it has used so far plus 15%. A claim you typed shrinks too, since it is a guess and what the job has used is not. A job that grows takes its room back, none falls below what its command usually peaks at, and one that a restarted daemon adopted, or that was squeezed, paused or lent in this attempt, keeps its whole claim; `release_unused` turns this off. The sum counts each job at what its command usually uses (the median of its last runs: the middle curve, or the middle peak of its last 10 runs) and adds room for one job at its worst (the largest gap between a job's worst and its usual), since one job at a time at its worst is what history shows; the ladder below handles the rarer case of two at once. A job counts at least at what it uses now, and a job the ladder squeezed or paused, or one requeued twice, counts at its full claim. Cores are shared by weight, not capped: a job waits only while the jobs' CPU pressure is at `cpu_pressure_pct` or more, or while the claimed cores would pass `cpu_overcommit` × `cpus`. The work view shows `budget 19 GB · forecast peak 16.0 GB`, and a waiting job says why: `needs ~11 GB at its peak (forecast leaves 6)` (what its start would add to the forecast's peak), `CPU busy (pressure 34%)` or `CPU overcommitted (30/28 claimed)`.
- **When memory runs short.** Greed can lose: two jobs' peaks can meet after all, or your agents can grow. The daemon keeps the jobs' slice's `MemoryHigh` at the budget, so the kernel slows and reclaims the jobs together first. If the host's available memory still falls below the reserve, or the jobs stall on memory 10% of the time, the most recently started job (a job the starvation guard started goes last) is **squeezed** (its `MemoryHigh` set to what it uses: it slows, and its cold pages go to swap); 15 s later, if memory is still short, it is **paused** (frozen); 30 s after that it is killed and **requeued**: it keeps its ID and its place in line, its earlier output moves to `<job dir>/attempt-1/`, and its owner is told (`[loom] job 14 "tests" was stopped and requeued: memory ran short (1.2 GB free); it keeps its place in line`). A job submitted with `--no-requeue` stops at the pause, however long; an `--exclusive` job is never touched; a job requeued twice runs at its full claim from then on. Nothing new starts while a job is squeezed or paused (`memory is short (job 14 paused)`). Once memory has been calm for 30 s (2 GB above the reserve, pressure under 2%), the oldest laddered job is restored first, one every 15 s. An out-of-memory kill, the kernel's or systemd-oomd's, takes a whole job, and loom requeues it the same way. The work view and `loom job list` show `squeezed` or `paused (memory)` after the claim, and `run`/`wait` print `job 14 squeezed: memory is short`, `job 14 paused: memory is short`, `job 14 resumed`, and on a requeue `job 14 requeued: …; following its next attempt`, then follow the new attempt's log. A squeezed or paused run teaches only memory floors.
- **Borrowing.** With `borrow` on (it is off by default), a job greedy admission holds back for memory alone may start as a *borrower*: it runs on memory the firm jobs claim but don't use now, counted at their measured use plus 15%, with every borrower counted at its own forecast rather than at what it uses now, so no borrower's room is lent to another while its forecast still needs it. A job submitted with `--no-requeue`, an exclusive or agent job and one requeued twice never borrow; the attempt after a give-back borrows again only once it has waited `starve_after_minutes` since that restart, and never after a second give-back. When the host's available memory falls below the reserve plus 2 GB, the most recently started borrower gives its memory back, one every 10 s: one that has run under 2 minutes is restarted (it keeps its ID and place in line, and its next attempt starts only if it fits without borrowing, until that wait has passed); an older one is frozen and its memory pushed into swap (`memory.reclaim`), and thawed once it fits again and 30 s have passed. Nothing new borrows while a job is lent. A borrower that comes to fit with every job at its forecast becomes an ordinary job. The work view shows `borrowing`, `lent (memory) 3m` and `· borrowed 6.0 GB` in its header; `run` and `wait` say `started … on borrowed memory`, `lent its memory back: paused`, `resumed` and `restarted to lend memory back`; give-backs send no message, and the end message says how often a job was restarted or how long it was lent. Turn it on or off in Settings (`S`) → Job Borrowing, one setting for every workspace (`borrow` in the global `~/.loom/config.json`).
- **Owner and messages.** A job submitted from a loom session belongs to it (loom reads `$LOOM_LAUNCH`); one from a plain shell has no owner. `submit` messages the owner's Claude when the job ends, through the loom mod: `[loom] job 14 "tests" finished: exit 0 after 3m10s`, the log's path and its last lines (`--tail N`, default 20, within the log's last 4,000 bytes; `--no-notify` sends none). The message goes to the agent that submitted the job, a subagent included, even after it has finished: `loom job` sends the Bash command of Claude's that it runs in, read from the shell Claude started for it, and the daemon looks for the same text among the commands the loom mod reported (Linux only; elsewhere it compares the job's arguments with the commands running now). `submit`'s last line says where the result will go and, when that isn't sure to be its reader, how to follow the job instead:

  | Last line of `submit` | When |
  |---|---|
  | `job 16's result comes back to this subagent (ab91bd4): stay in your turn until then, with loom job wait 16 --for 170` | a subagent submitted it |
  | `job 16's result comes to this session` | the main conversation did |
  | `job 16's result comes to this session's main conversation: loom can't tell which agent submitted it, so a subagent follows it with loom job wait 16 --for 170` | the command equals none that the mod reported, or one that several agents ran at the same moment |
  | `no message comes to this agent: follow job 16 before you finish, with loom job wait 16 --for 170` | a flow run's agent submitted it, or one that a Claude Code workflow runs: no message can wake either, so none is ever sent for the job |
  | `no message can come now: this session's loom mod isn't connected; follow job 16 with loom job wait 16 --for 170` | the message is still sent if the mod is back by the job's end |
  | `no session to notify: follow it with loom job wait 16` | it was submitted from a plain shell |

  `run` sends none while it follows, but if it is interrupted (its call stopped, say) and the job has an owner, it asks for one and leaves the job running. Its last line says how the job stands and what you can do with it: `loom: job 14 is still queued; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)`, or `is still held`, `is queued again` (requeued) or `continues` (running). An interrupted `wait` asks for a message too, which goes `to the subagent that submitted it (ab91bd4)` or `to the main conversation of the session that submitted it`, and names no cancel, since the job may be another session's. Neither asks for one from inside a flow run, or for a job whose submitter takes no messages, and the last line then promises none. A follower that is killed outright (SIGKILL), or whose output nobody reads any more (`| head`, with no interrupt), asks for none. `run --after 14` says on stderr, once its own job is released, how job 14 went and where its log is (`loom: Job 14 "build" was done in 3m10s. Log: …`), since its own job sends no message that could. A message the session cannot take (it is not running, is busy, or has no live loom mod) is never typed into its pane: the work view marks the job and says why.
- **Following.** `run` and `wait` print the log on stdout and status lines (`loom: job 14 started after 1m42s`; `loom: job 15 held: runs after job 14 (running)` while a job waits on another, and `loom: job 15 started 2s after job 14 ended` once it is released) on stderr, and exit with the job's exit code, `128+N` for a job killed by signal N, or `125` for one that was lost, could not start, or was cancelled. `125` also means the follower itself could not go on: the daemon stayed out of reach for 10 minutes or speaks another protocol, it does not know the job or never reported it, or the job's `output.log` could not be read. Its stderr line says which and, when the job may still be running, how to follow it again (`loom: the loom daemon has been out of reach for 10m0s: …; job 14 may still be running (loom job wait 14 follows it again)`). `run` also exits `125` when it submitted nothing (a bad command line, no daemon, a refused submission such as a claim over a cap), with a line saying so; `submit` exits `1` for a refusal. `wait` that can't reach the daemon at first exits `125` too, and `loom job wait 14` tries again. `loom job wait 14 --for 170` waits at most that long (whole seconds, 1–3600, counted from its start) and prints nothing meanwhile: once the job has ended it prints the log's path and last lines (`--tail N`, default 20, 0–200, within the log's last 4,000 bytes; `loom job logs` prints more) on stdout and exits with the job's own code; a log that can't be read is said in that place and doesn't change the code. Otherwise it exits `75` with one line on stderr, `loom: job 14 hasn't ended after 170 s: queued (3rd in line). Go on with loom job wait 14 --for 170`, or `loom: job 14 may still be running: the loom daemon is away. Go on with loom job wait 14 --for 170`. It asks for no message, not even when it is interrupted, and exits `125` at once for a `--for` or `--tail` it can't take, and when joining the daemon fails (one that speaks another protocol, say); a join still going on at the end of that time is the `75` above. This is how a subagent waits inside its turn. An interrupt of the follower exits `130` (SIGINT), `143` (SIGTERM) or `129` (SIGHUP) and leaves the job running. `1` is left to the job's own exit code; only a usage error rejected before the command does anything (an unknown flag, a flag with no value, a job ID that is no number) exits `1` too.
- **Results.** `loom job list` holds the newest `keep_finished` finished jobs, and beside them those a chain still needs or whose message is still on its way. When a job leaves it, its log and how it ended stay on disk, for the newest 500 such jobs and up to 500 MB of them, oldest out first (a single one over 500 MB isn't kept): some hours on a busy day. So `loom job wait 14` still prints that job's log and exits with its exit code, and `loom job logs 14` still prints its log, though the list no longer has it; `loom flow wait`, the gates and the flow agents read it the same way. When a removal was cut short and left only how the job ended, `run`, `wait`, `logs` and `loom flow wait` say `loom: job 14's output is gone` on stderr and exit as before, and a gate says it in its line. The rest of its folder, the environment it was submitted with included, is deleted when it leaves the list. A log stays on disk longer than its job stays in the list, readable by you alone. Of a job that isn't in the list, a command says one of three things: `there is no job 99999` for an ID no job ever had; `job 14 has finished` when its result is kept and you ask to act on it (`cancel`, for one); and `job 14 is no longer kept: its record and log are gone, and this says nothing of how it ended`, which doesn't mean that it failed or never ran. `--after` takes no job that has left the list: it says that the job was done, so submit without `--after`, or how it ended, or that loom can no longer tell.
- **Cancelling.** A queued job is cancelled at once; a running job gets SIGTERM to its whole process group, and SIGKILL if it is still there 10 s later. Pausing, killing or resetting a session when you ask (or a script does) cancels its jobs first, with no message. When loom pauses a session on its own because its tmux session died, its jobs keep their places and run on.
- **Daemon restarts.** Running jobs live in sessions of their own, so stopping or upgrading the daemon leaves them running, and the next daemon adopts and settles them before it admits anything new. `run`, `wait` and `logs -f` carry on over it: they keep their place, say `loom: lost the loom daemon (…); trying for up to 10m0s to follow job 14 again` and then `loom: reached the loom daemon again after 4s; following job 14`, and print each line once. They never start a daemon themselves, so with nobody to start one they give up after 10 minutes (`125`; `logs -f` exits `1`), and an interrupt meanwhile ends them at once, with no message asked for. Under systemd this needs `KillMode=process` in the unit ([Keep the daemon up](#keep-the-daemon-up-a-systemd-user-unit)). A job whose runner vanished without a result (a reboot) is marked `lost`.
- **The work view.** `w` shows the host's caps, what the running jobs claim and use, the running, queued and recent jobs, and the selected job's log tail (keys: [Work View](#work-view-after-pressing-w)). A session's card in the rail and the overview shows `⚙ job 14` (with `+N` for more running) or `⚙ queued`.
- **Files.** Everything is under `~/.loom/jobs/`: `jobs.json`, `beliefs.json` (what each command measured, at most 1,000 commands and 20 runs each; when it is full, a command that ran once goes before one that came back) and, per job, `<id>/output.log` (no size cap) with the files the daemon runs the job from, and, once the job has left the list, that log and `<id>/record.json` alone (**Results** above). A `jobs.json` the daemon cannot read is left untouched and the queue refuses submissions, saying why; a `beliefs.json` it cannot read is left untouched too, and jobs take the default claim until it is fixed (`learning off` in `loom job list` and the work view).

### Remote Job Workers

A build job can run on another Linux machine, so a heavy gate stops competing with the agents for this host's memory. The worker is a `loom worker` you start by hand (loom starts none yet); the job's log and exit code come back into the queue as if it had run here, so `loom job run`, `wait`, `logs` and the finishing message work as before. A worker runs on Linux only, and only build jobs go to it: agent jobs and flow run jobs never go remote.

```
loom workspace remote myrepo on              # build jobs submitted from this workspace may run on a worker
loom workspace remote myrepo                 # show: Remote jobs, Env and Secret patterns
loom workspace remote myrepo --env RUST_LOG --env CI    # environment names a worker's job is given (replaces the list)
loom workspace remote myrepo --secret '*.token'          # file patterns that keep an untracked file off a worker, beside the defaults (replaces the list)
loom job submit --remote -d "tests" -- cargo nextest run   # ask for a worker though the workspace is off
loom job submit --local -d "tests" -- cargo nextest run    # keep this one here
loom worker enroll                           # a single-use token, and the command to run on the worker
```

- **Enrolling.** `loom worker enroll` needs the web app on with an origin (`loom web enable …`; without one it says `set the web origin first: loom web enable --listen <addr> --origin <url>`). It prints `Enrollment token (single use, expires HH:MM): <token>` and `On the worker, as root: loom worker --daemon <origin> --join <token>`. The token lives 10 minutes and works once; at most 4 are pending (`4 enrollments are already pending`) and at most 8 workers enrolled (`8 workers are already enrolled`). A wrong token is refused (`the enrollment token is not valid`) and voids nothing: the pending tokens stay good, there is no lockout.
- **Starting a worker.** On a Linux machine of the daemon's architecture, as root: fetch the daemon's binary with the token (`curl -H "Authorization: Bearer <token>" -o loom <origin>/api/v1/worker/binary`, `chmod +x loom`), then run the printed command. Root creates the user `loomjob` and installs Nix and direnv for it (20 minutes at most, steps already done skipped); `--no-bootstrap` runs jobs as the invoking user and installs nothing; `--state-dir` and `--work-dir` move its credentials and checkouts. Without root and without `--no-bootstrap` it refuses: `run as root, or pass --no-bootstrap`. Off Linux it prints `workers run only on Linux`.
- **What runs where.** Only build jobs: a job goes to a worker when its workspace has remote jobs on (or `--remote`) and a worker is idle, in queue order, the one its `--after` prerequisite ran on first; otherwise it runs here at once and says why in its record (`remote_note`: `no worker was idle`, `its prerequisite ran locally`, `a file looks like a secret: <path>`, `worker <id> was lost`, `worker <id> passed the 90m cap`, `worker <id> did not start it in time`, `worker <id> did not take it within 30s`, `worker <id> was unreachable when the job was cancelled`). A job that waits on another with `--after` goes to the worker that ran its prerequisite when that worker is idle; when the prerequisite ran here it runs here too, since the snapshot ships none of the ignored build output (a warm `target/`) the dependent may need. `--local` and `--remote` exclude each other (`--local and --remote can't both be given`). `--env NAME` names a variable from your shell to pass on: names, never `NAME=VALUE`.
- **What a worker is given.** The commit as a git bundle (incremental against what the worker holds) plus your uncommitted and untracked changes as a patch, over the tunnel; nothing is pushed anywhere. An untracked file whose name matches `.env*`, `*.pem`, `*.key`, `id_*`, `credentials*` or a `--secret` pattern keeps the job here; so does a matching file that only the snapshot's own staging finds (a new file you `git add`ed, or one created while the snapshot ran). Your checkout's index is read and never written. The environment is an allowlist, never yours: `CARGO_*`, `RUST*`, `NEXTEST_*` and `TERM`, less the names that carry a host path, a tool or a credential (those ending `_HOME`, `_DIR`, `_PATH`, `_WRAPPER`, `_LINKER`, `_RUNNER`, `_TOKEN` or `_ROOT`, those starting `CARGO_REGISTRY_`, `CARGO_REGISTRIES_` or `CARGO_HTTP_`, and `RUSTC`, `RUSTDOC`, `CARGO`, `CARGO_BUILD_RUSTC`, `CARGO_BUILD_RUSTDOC` and `RUSTUP_TOOLCHAIN`), plus the workspace's and `--env` names, which pass even then. The worker adds its own parallelism settings for its CPU count, except for any the job's environment sets itself (a `RUST_TEST_THREADS=1` stays). The job runs as `loomjob` in the repo's own devshell: under `direnv exec` when the checkout has an `.envrc` and direnv is installed, so a bare `cargo` resolves as it does for you. Every session worktree of one repo shares one checkout there, so a warm `target/` carries over.
- **Limits and failures.** A worker takes one job at a time, leaves after 15 idle minutes or at 4 hours (and is offered no job unless the whole path of one fits in its life: 5 minutes to snapshot, 30 seconds to accept, 15 to prepare, the 90-minute job cap and 3 minutes' grace), and finishes its job first; a daemon upgrade tells an older worker to finish and leave. A job over 90 minutes is killed by the worker and ends failed (`the job passed the 90m cap`); it is lost only if no exit arrives within the cap plus the 3 minutes' grace. A worker out of touch for 3 minutes is lost: its job is requeued here as the next attempt (unless `--no-requeue` or the requeue limit), else it ends `lost`. `loom job cancel` stops a remote job (SIGTERM to its process group, SIGKILL 10 s later); a remote job can't be paused. Daemon restarts: a remote job waits 3 minutes for its worker to reconnect.
- An older loom drops the new fields from `jobs.json`, treats a running remote job as lost, and never touches `remote.json`.

### Watch Labelled Issues (the Issue Watcher)

A repository that files work as GitHub issues can have loom run it. The watcher is a part of the daemon: for each open issue carrying the label you choose it starts one session, nudges the session (each nudge opens with `From loom-watch:`) when its pull request goes red, conflicts or the issue changes, escalates to you when the session is stuck, and kills the session once its PR merges. It replaces a cron job or a systemd timer that did the same.

Add a `loom-watch.json` to the repository root and merge it to the base branch. It names the label, the label an escalation adds, a session title template with the issue's number in it, and the start prompt's path:

```json
{
  "version": 1,
  "label": "schema-drift",
  "escalate_label": "needs-human",
  "title": "heal {issue}",
  "session": { "prompt": ".loom-watch/start.md" }
}
```

Check what its first tick would do, then switch the watcher on for the workspace:

```
loom watch dry-run -w myrepo    # what the next tick would do, nothing done (works while off)
loom watch on -w myrepo
loom watch status -w myrepo     # what it sees and why it waits
```

- **What counts as its own.** A session whose title fits the template, and a PR whose branch fits the template's branch name, whose body closes the issue (`Closes #N`), that comes from the same repository and that the `gh` login you are signed in as opened. A PR you opened by hand is never adopted, and a session you started yourself for the same issue makes the watcher wait rather than start a second one.
- **Which repository.** Origin's, or none. In a fork `gh` prefers a remote named `upstream`, for the watcher and for its sessions, so when `gh`'s default isn't origin the watcher does nothing and `status` says so: run `gh repo set-default origin` in the repository (which also moves the PR badges, the issue picker and your own `gh pr create` to it). When the remotes are on more than one host that command can fail, and `status` names two that work: `gh repo set-default --unset`, then `git config remote.origin.gh-resolved base`. The host counts, so a mirror of the same name on another host is not origin; `gh` must be logged in to origin's host, and an ssh alias in origin's URL counts as the host it stands for. After a move to another repository the watcher waits for its open sessions to end, sets its old memory aside as a file of its own and starts afresh. When it can't tell whether what it remembers is origin's, it asks, and `loom watch on` confirms origin.
- **Where the config is read.** Always from `origin/<base>` (after a `git fetch`), never from a working tree, so a branch or a PR cannot change what the watcher does before it merges. A missing or invalid file stops the watcher for that workspace, and `status` says why.
- **New sessions** are cut from `origin/<base>`, so commits you have not pushed never reach a watcher PR. At most `cap` sessions (default 2) run at once.
- **Escalation.** When a session is stuck for `stuck` (default 2 hours), every resume of an open PR has failed for that long, or one kind of nudge on a PR has reached `nudge_limit` (default 3), the watcher escalates instead of sending the `nudge_limit`-th nudge (so `nudge_limit` - 1 are sent): it comments on the issue, adds the escalation label, raises a loom alert (and a push on a paired phone), and leaves the issue alone until you remove the label. It never kills a session for escalating.
- **A hook** (`hook.command` in the config) lets the repository decide whether and how to start a session (the title's variables, a refusal) and add nudges of its own. A failing hook changes nothing.
- **Files.** The watcher's memory is `<repo>/.loom/watch.json` (its repository, nudge counts and escalations), with a `watch-<owner>-<name>-<time>.json` beside it for each repository it moved away from; its checkout, where the hook runs, is `<repo>/.loom/watch-checkout`.

Every key, the rules each tick applies, the nudges and the hook's JSON are in [`docs/specs/watch.md`](docs/specs/watch.md).

### Land Reviewed Commits (the Land Queue)

The land queue is a part of the daemon that lands a commit on origin's base branch once the repository's checks pass on it. It works in checkouts of its own, never yours, and runs no LLM. You (or a tool such as Weaver, through the Core requests) add a commit; the queue merges it onto the latest `origin/<base>` with `--no-ff`, runs the checks on that merge, pushes the merge if every check passed, fast-forwards your checkout of the base when it is clean, and deletes the branch from origin. One entry lands at a time per repository, and a stopped entry does not hold up the line.

Add a `loom-land.json` to the repository root and merge it to the base branch. It lists the checks, each with the command to run and the memory (`mem`, in whole GB) its job claims:

```json
{
  "version": 1,
  "checks": [
    { "name": "docs", "command": ["go", "test", "./tools/claudemd/"], "mem": 2 },
    { "name": "web", "command": ["bash", "script/land-web.sh"], "mem": 4,
      "when": { "paths": ["internal/web/ui/**"] } }
  ]
}
```

Validate it, then switch the queue on for the workspace and queue a commit:

```
loom land-queue check                       # validate the repository's loom-land.json
loom land-queue on -w myrepo
loom land-queue add <40-char sha> --branch my-branch --key ADEVT-1164 -w myrepo
loom land-queue status -w myrepo            # what it is doing and why it waits
```

- **Checks run on the merge, in parallel,** each as a job in the host's work queue, in a detached checkout of its own under `<repo>/.loom/land-checks/<name>`. A check that fails is run once more; a pass on the retry is recorded, with the tests that failed first when its `failure_pattern` names them. A check that fails twice stops the entry as `failed`; a merge that conflicts stops it as `conflict`. A stopped entry waits until `loom land-queue retry <id>` (it goes to the front) or `cancel <id>`.
- **Nothing lands red.** The merge is pushed only when every selected check passed on that exact merge commit, as a plain push (never forced), so the base never holds an untested tree. If origin's base moves while the checks run, they are cancelled and the land starts again on the new base, up to 5 times.
- **Where the file is read.** Always from `origin/<base>`, never from a working tree or the branch, so a branch cannot change its own checks. A missing or invalid file makes the queue wait, and `status` says why; a land whose merge leaves the file invalid fails.
- **Your checkout** of the base branch is fast-forwarded when it is clean and on the base. When it has uncommitted changes the queue leaves it alone and reports how many lands behind it is; when it holds commits origin lacks it reports how far it diverged and never pushes them. A file of yours there, untracked or ignored, is never overwritten. Loom raises a notice when an entry stops or lands.
- **Off by default.** `loom land-queue off` stops the queue; entries stay queued.
- **Files.** The queue is `<repo>/.loom/land-queue.json`; the merge is made in `<repo>/.loom/land-checkout`.

Every key, the states of an entry, the steps of a land and what the queue calls are in [`docs/specs/land-queue.md`](docs/specs/land-queue.md).

### Feedback from Sessions

Loom's session agents use loom's own tooling (`loom session`, `loom job`, the daemon) and are the first to hit its rough edges. Loom's Claude context asks every agent, subagents included, to file a note when loom's tooling fails, surprises it, contradicts what the context says, or lacks something it needed:

```
loom feedback add --kind bug --title "loom job run: --after refuses another session's job" \
  --text "Ran loom job run --after 14 -- go test ./...; it said no such job 14, though loom job list shows it"
```

The daemon records which session filed it (title, workspace, branch, subagent), the session's model and effort, its loom build and where its transcript is; none of that comes from the note's text. A headless `claude -p` (Haiku at low effort, with the scheduler agent's lockdown) files each note into the open thread about the same problem, or opens a new one, so recurrence shows: `loom feedback list` ranks threads by how many sessions hit each. A closed thread is never reopened: a problem that comes back opens a new thread.

```
loom feedback list [--all] [--json]   # threads and loose notes, most-reported first
loom feedback show 3                  # a thread with every note; show n12 for one note
loom feedback fix 3 [-w loom] [--model opus] [--effort high]  # start a session that fixes it, prompted with every note
loom feedback publish 3 --issue aidan-bailey/loom#57 --through n12  # link the thread to an issue the loom-feedback watcher fixes
loom feedback close 3 [--reason "…"]
loom feedback scan draft.md [--thread 3]… [--allow word]  # check a draft for private text; exit 0 clean, 1 hit, 2 error
```

`fix` starts a session titled `fb-<thread>-<slug>` in the workspace you name, else `feedback.workspace`, with the workspace's default launch options, as `loom session new` would; `--model` and `--effort` override those two, with the values `session new` takes. Its prompt holds every note and asks it to check first whether the base branch already fixes the problem, since a daemon often runs an older build than your branch. The thread shows `fixing` with the session until you close it. Agents may run `add`, `list` and `show`; `fix`, `publish` and `close` are yours. `publish` links a thread to a GitHub issue you wrote (`--issue` takes the issue's URL or `owner/name#N`, `--through nN` is the newest note the issue or its comments cover; running it again with the same issue only moves `--through` forward, and a thread never relinks to another issue); the thread then shows `published #N`, plus ` +k new` for notes that arrived after `--through`, and the daemon closes it when the issue closes, with the reason `issue #N closed (completed)` or `(not planned)`. `show` prints the link, the reason and the last failed issue check, and `list` prints a line per failed check after its table. Everything is under `~/.loom/feedback/`: `feedback.json`, and `grouper.jsonl`, one line per grouping call (the model, tokens, cost, the answer or the error). A `feedback.json` the daemon cannot read is left untouched and notes are refused. Set the block in the global `config.json`:

```json
{
  "feedback": {
    "workspace": "loom",
    "grouper": { "enabled": true, "model": "haiku", "effort": "low", "account": "" }
  }
}
```

`grouper` takes the scheduler agent's fields and bounds (`wait_seconds` aside). A failed call leaves the note ungrouped, shown as its own row and retried 10 minutes later; three failed calls in a row pause the grouper until the daemon restarts or the block changes. With the grouper off, notes stay ungrouped rows.

`scan` is the backstop for text that leaves the machine: `/feedback-triage` runs it on every issue draft, and the issue watcher's sessions on every PR body and comment. It reads a file or `-` (standard input; at most 1 MiB) and prints each hit as `<line>:<col> <kind>: <match>`. The kinds: `path` (a path under `$HOME` or a served workspace's repository, in its raw and canonical spelling; any other absolute path of two or more components outside `/tmp`, `/dev`, `/proc`, `/usr`, `/etc` and `/bin`; a `~/` path outside `~/.loom/` and `~/.claude/`), `workspace` and `session` (another workspace's name or repository directory, and its sessions' titles of four characters or more, as whole words in any case), `identity` (`$USER`, the host name, `git config user.email`, each account's name and email), `thread` (with `--thread`, repeatable, every thread named counting: the threads' notes' Claude session IDs, transcript paths and branches, and their filers' session titles and workspace names), `email`, `uuid` and `token` (GitHub, Slack, AWS and `sk-` keys, private-key headers). The own workspace is the served workspace whose repository holds the current directory; its name, its repository's base name and its sessions' titles are not hits, though a path into its repository is. `--allow <word>` (repeatable) drops the hits whose whole match is that word, any case, and prints them as `allowed <line>:<col> <kind>: <match>`. The exit status is 0 with no hit, 1 with a hit and 2 on any error: no daemon (it asks the daemon which names to look for, so it never passes a draft unchecked), an unreadable or oversized draft, an unknown thread, a bad flag.

### Stopped Turns That Ask for You

Claude often ends a turn by asking you something in plain text ("Option A or B?", "Shall I push?") without a question dialog or a permission prompt. When a Claude session's turn ends, the daemon has a headless Haiku at low effort read the turn's last message and say whether the session **needs you** (a question, a choice, a go-ahead on a concrete next step, something for you to do, a failure it can't get past), is **done**, is **waiting** on its own background work (a loom job, a subagent), or has merely **stopped**. A turn that needs you alerts like a permission prompt: the gold accent and `❯ asks: …` in the TUI, the jump to the next waiting session, the tab bar, the phone's **Needs you** group ("Asks you") and a high-urgency push saying what it asks. A done turn shows `✓ done` and the phone gets a "Done: …" push under its "When a session finishes" setting; a waiting turn pushes nothing. While the classifier judges a turn, the phone's finished push waits for it (at most `wait_seconds`); when it is off, skipped or fails, the turn alerts as before.

Each call runs as the session's own account and takes about 2 s and $0.0003 of plan usage. It is skipped while that account is at 90% or more of its 5-hour window, and three failed calls in a row pause it for 10 minutes. `~/.loom/attention/calls.jsonl` holds the last 500 calls (the session, the verdict and its one line, the cost, the error), never the message. Set the block in the global `config.json`:

```json
{
  "attention": { "enabled": true, "model": "haiku", "effort": "low", "max_parallel": 3, "wait_seconds": 30 }
}
```

`max_parallel` (1–8) is how many calls run at once, `wait_seconds` (5–120) how long a call may take, its wait for a free slot included. A block out of bounds turns the classifier off, with a notice.

### Supervised Plans (the Agent Flow)

Loom ships the agent flow: a pinned roster of subagents that runs an implementation plan story by story. Every Claude session loom launches gets it as the `flow` plugin, beside the loom mod, unless the `flow` setting is off:

- `/flow:init` drafts the repo's profile, `.claude/flow.toml` (gates, landmines, review idioms), for you to commit;
- The supervised plan goes through a pipeline: the design session ends with `loom flow submit <plan>`, and you approve or send back its skeleton at the first gate (the PWA's flow board, the TUI's card, or `loom flow approve`/`send-back`). Loom's draft engine is a `run` job: it asks the drafters, the skeleton reviewer and the risk reviewers as headless agent jobs, joins and checks the plan, runs the fix rounds itself, asks a headless `flow:manager` each judgement it can, shows what only you can answer as a card (in the PWA's flow board, in the TUI with `A` on the session, or by `loom flow draft answer`, which hands a pipeline's answer to the daemon, since the engine runs under the pipeline's launch), then drafts and commits the plan. The second gate shows the draft and its cost against the budget, and `loom flow start` or the board's start runs it with loom's run engine: a `run` job that dispatches a developer per story and reviewers for each story and the whole, each as a headless agent job, runs the gates itself, asks a headless `flow:manager` each question it would park on, shows what only you can answer as a card (in the PWA's flow board, in the TUI with `A` on the session, or by `loom flow run answer`, handed to the daemon the same way for a pipeline's run), and writes the run's record. The session that submits ends its turn at once. A plan's `**Parallel:**` line lets a story's developer work in a lane beside the story before it. Pausing the session spares the engines; killing it ends them;
- `/flow:retro` reads the run records and proposes changes to the roster or a profile.

`/flow:init` and `/flow:retro` are yours to type, and so are the gates; agents never start them. The agents are `flow:<name>` (`flow:verifier`, `flow:intermediate-dev`, …). A PreToolUse hook loom adds to each session, `loom flow guard`, blocks the git commands that would sweep or rewrite the shared worktree for the developers, holds the drafter to read-only git and to writes under its drafts directory, and holds the manager to read-only git and to writes to the plan file alone. Each launch gets its own copy of the plugin and its tools in its hooks folder, so a session keeps the version it launched with. Run records and retros live in `~/.loom/flow/records/`. The tools the agents call are `loom flow <tool>` (see [Flow Subcommands](#flow-subcommands)); they need `python3` 3.11 or later on `PATH`.

Coming from the standalone flow (`~/.claude/flow`, linked by its `install.sh`)? Once no supervised run uses the old copy, run its `install.sh --uninstall` (and again with `CLAUDE_CONFIG_DIR` set to each loom account's config dir), then `loom flow import ~/.claude/flow`: it copies the run records and prints where each repo's profile belongs.

### Session Recovery (orphaned worktrees)

If Loom crashes or its state file loses track of a session, the worktree
and agent may still exist on disk. Whenever the daemon starts (and when a
workspace is registered), Loom scans each workspace's worktrees folder
(`~/.loom/worktrees/` for the global one) for directories it isn't
tracking:

- **Stale leftovers** (no live agent, no uncommitted changes) are removed
  automatically. A summary line reports the count — the branch itself is
  never deleted by this cleanup. A worktree a kill left because it couldn't
  keep its work is never removed this way, however clean it looks.
- **Locked worktrees** are left alone: a worktree you locked with `git worktree lock` is never auto-cleaned (or removed by kill, which tells you to run `git worktree unlock`; pause leaves the tree and its lock alone). A worktree left locked "initializing" by an interrupted `git worktree add` is unlocked and cleaned once the lock is older than six minutes.
- **Worktrees with a live agent or uncommitted work**, and those a kill
  [left in place](#get-back-what-a-kill-kept), appear in the
  session list as recoverable entries, marked with an orange `⟲` icon.

For a `⟲` entry you have two choices:

- `r` — **recover**: adopt it back as a normal session, reattaching to
  the live agent if one is still running. If the session and worktree
  turn out to be gone, it is recovered as *paused* (branch preserved);
  press `r` again to resume it.
- `D` — **discard**: remove the worktree. The branch is kept, so committed
  work survives, and uncommitted changes are
  [kept under a git ref](#get-back-what-a-kill-kept). Ignored files are lost.
  A worktree whose work can't be kept that way is left, and its entry comes
  back the next time the daemon starts.

Unactioned `⟲` entries are re-derived from disk and will reappear the
next time the daemon starts until you recover or discard them.

If a stored session fails to load (e.g. its repo moved), it is **not**
deleted: the record is kept on disk and retried each time the daemon
starts, and the workspace's recovery summary reports "N sessions failed
to load (kept; see serve.log)". The reason is in the daemon's log,
`~/.loom/logs/serve.log`; the record stays in the workspace's
`state.json` until the underlying problem is fixed.

**Stashes from older pauses**: a loom from before pause kept the worktree
stashed uncommitted work on pause (`[loom] stash from '<title>' …` in
`git stash list`); resuming such a session re-applies it. If re-apply
conflicts, the session returns to paused, the stash is preserved, and the
error names the stash SHA so you can resolve it manually in the worktree.
Killing one moves its stash [under a git ref](#get-back-what-a-kill-kept).

### Run Sessions on Several Claude Accounts

If you have more than one Claude subscription, loom can put each session
on whichever has headroom.

1. Add an account: `loom account add max-2` (or `a` in **Settings →
   Accounts**). Loom creates `~/.loom/accounts/max-2`, links your main
   Claude config dir into it (everything but credentials and runtime
   state — settings, `CLAUDE.md`, skills, plugins, transcripts and memory
   stay shared), and opens `claude auth login` for it.
2. Once a second account exists, a usage strip appears above the tabs:
   each account's 5-hour and weekly plan usage, refreshed every two
   minutes.
3. When you create a session, the **Account** row in Session Launch
   Options (Claude sessions only) picks where it runs, preselected to the
   default account; change the default with `loom account use` or
   `enter` in **Settings → Accounts**. Cards, the overview grid and the
   agent pane title show `@account`.
4. To move a session that hit its limit, pause it and press `R`: choose
   another account and the conversation resumes there under it. If its
   tmux session is still alive, `R` just reattaches to it on whichever
   account it's already running under — pick another account only after
   it has actually stopped.

Removing an account (`loom account remove`, or `x` in **Settings →
Accounts**) is refused while any session uses it, or while its config dir
holds files that aren't shared with your main setup (something written
directly into the account rather than through `sync`). `-y`/`--yes` skips
only the confirmation prompt; `--force` is what overrides either refusal,
and it prints what it overrode. User-scope MCP servers
(`claude mcp add --scope user`) live in each account's own `.claude.json`
and are not shared.

`loom account add`/`list`/`sync`, and `login default`, refuse when run from
a shell whose own environment already points at an account's config dir
(inside an account's own agent pane, say) — run them from an ordinary
shell instead; `loom account login <name>` for an extra account is
unaffected.

Account selection needs `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and
`CLAUDE_CODE_OAUTH_TOKEN` unset in the loom daemon's environment (the
terminal it was started from; see [The Loom Daemon](#the-loom-daemon))
and in tmux's — Claude checks those before ever reading a config dir's
own login, so with one set every account silently runs and bills as that
credential no matter which one you pick. The usage strip and **Settings →
Accounts** both warn "`⚠ $VAR set: all accounts use it`" when the
daemon's environment has one, and `loom account add`/`login`/`list`
print the same warning for the shell you run them in. Your agents get
these variables from the tmux server's environment, which is the
daemon's only when the daemon started that tmux server: if loom runs on
a tmux server you started yourself, unset them there too
(`tmux set-environment -g -u ANTHROPIC_API_KEY`, say), since the warning
can't see that environment.

**Known limitations**: the terminal pane (the shell below the agent pane)
always runs on the default account, whichever account the agent is on; an
orphaned worktree recovered from disk (`r` on a `⟲` entry) always comes
back on the default account, since nothing on disk records which one it
used; `R` on a still-live session reattaches on its old account rather
than switching; and `loom account remove --force` on an account a session
is still actively using can lose a race with that session's own Claude
process, which may recreate a bare, unlinked directory there right after
the delete — if `loom account add` of the same name then fails with
"already exists", remove the leftover directory by hand first.

### Work Across Multiple Workspaces

```
W → Space to toggle workspaces on/off → Esc
{ / } to switch between active workspace tabs
```

Each workspace tab shows only the sessions for that repository.

Registering and unregistering take effect in a running loom. `loom workspace remove <name>` closes the tab of an open loom ("X is no longer registered; closed its tab"); its agents keep running, and adding the directory again brings them back. `loom workspace rename <old> <new>` keeps the tab and its sessions under the new name. Both are refused while one of the workspace's sessions is loading or being killed.

---

## CLI Reference

### Usage

```
loom [flags] [directory]
loom [command]
```

`loom <directory>` opens the git repository at that path: its workspace when it is registered, otherwise the global workspace, with a prompt to register it.

### Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--program <prog>` | `-p` | Program this loom's new sessions run (e.g. `aider --model gpt-4`); other open looms keep their own |
| `--workspace <name>` | `-w` | Start on this registered workspace |
| `--no-scripts` | | Skip loading `~/.loom/scripts` (the embedded default keymap still loads), to recover from a broken user script |
| `--version` | | Print the version, as `version` does |
| `--log-level <level>` | | `debug`, `info`, `warn` or `error`; accepted by every subcommand and wins over `LOOM_LOG_LEVEL` |

### Commands

| Command | Description |
|---------|-------------|
| `version` | Print version number |
| `debug` | Print config paths and loaded configuration, the daemon (pid, socket, build and tmux server, or "not running") and its log, and the tmux server a daemon started now would use (the last daemon's while it runs). Its Claude temp root is the one your shell's environment gives, not necessarily the daemon's |
| `serve` | Run the loom daemon in this terminal (loom starts one in the background when none runs; see [The Loom Daemon](#the-loom-daemon)) |
| `serve stop` | Stop the daemon: it finishes any pause or kill in progress, saves and exits. Sessions keep running; every open loom waits for a daemon (`Ctrl+R` starts one) |
| `reset --force` | Delete a workspace's instances (the global one's, or `--workspace <name>`'s), kill its tmux sessions (on the tmux server the last daemon used, while it runs) — only those started in its repo or worktrees directory; other workspaces' sessions keep running — and remove its worktrees **and their branches**, with any uncommitted work in them (paused sessions' included). Stops before removing worktrees if the tmux cleanup fails. While the daemon runs it makes the reset, waits for it and refuses while a session of the workspace is loading or being killed; with none running it works directly. |
| `workspace` | Manage workspaces (see below); a client of the daemon, which it starts when none runs |
| `account` | Manage extra Claude accounts (see below, and [Run Sessions on Several Claude Accounts](#run-sessions-on-several-claude-accounts)); a client of the daemon too |
| `session` | Create, list, message, pause, resume and kill a registered workspace's sessions from a shell (see below); a client of the daemon too |
| `web` | Serve the fleet to a paired phone: enable, disable, pair, devices, revoke and status (see below, and [Use Loom from Your Phone](#use-loom-from-your-phone)); a client of the daemon too |
| `sweep` | Run the build sweep now: delete idle and paused sessions' unused Rust binaries (`--dry-run` lists them, `--after <hours>` sets the threshold, `-v` lists each file; see [Build Sweep](#build-sweep)); a client of the daemon too |
| `job` | Submit, follow, list and cancel jobs in the host's work queue (see below, and [The Work Queue](#the-work-queue)); a client of the daemon too |
| `feedback` | File, list, show, fix, publish and close notes about loom that its session agents write (see below, and [Feedback from Sessions](#feedback-from-sessions)); `feedback scan` checks a draft for private text before it is posted; a client of the daemon too |
| `watch` | Switch the issue watcher on or off for a workspace, show what it knows, or print what its next tick would do (see below, and [Watch Labelled Issues](#watch-labelled-issues-the-issue-watcher)); a client of the daemon too |
| `land-queue` | Switch the land queue on or off for a workspace, queue a commit to land, and see or change the queue (see below, and [Land Reviewed Commits](#land-reviewed-commits-the-land-queue)); a client of the daemon too |
| `flow` | The agent flow's tools: plans, profiles, gates and the git guard (see below, and [Supervised Plans](#supervised-plans-the-agent-flow)); runs without the daemon |

### Workspace Subcommands

| Command | Description |
|---------|-------------|
| `workspace add [path]` | Register a git repo as a workspace (defaults to current dir) |
| `workspace add --name <n> [path]` | Register with a custom name |
| `workspace list` | List all registered workspaces |
| `workspace remove <name>` | Unregister a workspace (data preserved): the daemon stops serving it and open looms close its tab, and its agents keep running |
| `workspace use <name>` | Set the default workspace |
| `workspace rename <old> <new>` | Rename a workspace; open looms keep its tab under the new name |
| `workspace status [name]` | Show instance counts as the daemon serves them (defaults to CWD workspace) |
| `workspace remote <name> [on\|off] [--env NAME]... [--secret PATTERN]...` | Show or set whether the workspace's build jobs may run on a remote worker: with no `on` or `off` it prints `Remote jobs: on` or `off`, then `Env: <names or none>` and `Secret patterns: <the defaults, then yours>`; `--env` and `--secret` replace their lists and keep the on/off setting (see [Remote Job Workers](#remote-job-workers)) |
| `workspace migrate [--dry-run] [--backup=false]` | Move global instances to their matching workspace directories (refused while the daemon runs). `--dry-run` prints the plan and changes nothing; each `state.json` it overwrites is first copied to `state.json.bak` unless `--backup=false` |

### Account Subcommands

| Command | Description |
|---------|-------------|
| `account add <name> [--no-login]` | Create `~/.loom/accounts/<name>`, link your Claude setup into it, and run `claude auth login` for it (skipped with `--no-login`) |
| `account login <name>` | Log an account in again; `default` is your main login |
| `account list` | Each account's email, plan and 5-hour/7-day usage. The daemon probes usage only once an extra account exists, so with only the default account the usage columns are empty |
| `account use <name>` | The account new sessions preselect |
| `account sync` | Share entries added to your main Claude config dir since the accounts were made |
| `account remove <name> [-y] [--force]` | Remove an account; refused while a session uses it or its dir holds unshared files. `-y` skips the confirmation, `--force` overrides both refusals |

### Session Subcommands

Each acts on a registered workspace: `-w <name>`, else the one whose repository holds the current directory. Sessions are named by exact title; when two share a title, `--id` (from `session list --json`) picks one.

| Command | Description |
|---------|-------------|
| `session new <title> [flags]` | Create and start a session with the workspace's default program and the launch options the Session Launch Options screen would pre-fill, and return once it runs. Flags: `--prompt <text>` or `--prompt-file <file>` (sent once the agent is up: through the loom mod, as `session send` delivers, or typed into the pane when the session runs without the mod), `--branch <existing>`, `--issue <n>` (links it), `--account`, `--model`, `--permission-mode` (`default` passes no flag and leaves the mode to Claude, whose own default is auto; `manual` is its ask-before-acting mode), `--effort`, and `--no-remote-control`, which a session needs when remote control is on and its account's login can't use it. Refuses a title the workspace already has. Ctrl-C stops waiting; the daemon still starts the session |
| `session send <title> [--text <t> \| --file <f>] [--from <name>] [--mode <m>] [--wait] [--id <n>]` | Hand a message to the session's Claude through the loom mod, never typed into the pane: it waits in Claude's prompt queue behind any running turn or open dialog, and messages that wait through the same turn are answered together, as one turn. The text comes from `--text`, `--file` or stdin, after a line naming the sender: sent from a session loom launched, the daemon signs it with that session's title and workspace (`From <title> (workspace <name>):`, `main` for a workspace's main session) and ignores `--from`; elsewhere `--from` names the sender. `--mode` says when Claude reads it while its turn runs (the modes are listed under the table). Returns once Claude has queued it; with `--wait`, once the turn that carries it ends, printing Claude's reply (for merged messages, the one answer they share) alone on stdout, and failing when the turn ended without an answer. A message whose first word is `/name` runs that slash command instead of being sent as text: `/compact [instructions]`, `/clear`, `/model <name>` (a bare `/model` opens a menu), `/reload-skills` (which takes no arguments), or any skill, plugin or user command the session's Claude lists (the loom mod reports the list when it starts and again when it changes); with `--wait` it returns once the command ran, printing its output or `Ran /name.` (a skill's run ends as its turn begins). Every other built-in (it may open a menu or end the session), an alias, a name the session doesn't list, `--from`, and a session whose mod predates commands (pause and resume it) are refused; a first word holding a second `/` (a path) is plain text. Refuses an empty message, a session that is busy (starting, resuming or pausing), another agent than Claude, and a session with no live mod, saying why: the daemon serves none (on Windows), the session was launched before this daemon started and its mod has not said hello (common right after an upgrade: `session pause` then `session resume` relaunches it with the mod), its launch has no hooks, or its Claude never loaded the mod. Ctrl-C stops waiting; a queued message stays queued |
| `session interrupt <title> [--id <n>]` | End the session's running turn through the loom mod, as Esc would: its work stays, the session stays up, and messages already waiting run next. Prints whether a turn was cut; with none running nothing changes. Only the main turn stops: shell commands it was running finish in the background and subagents carry on, each reporting in a later turn (a notice says so when only subagents are working). Refused while the session asks something (answer it instead), for another agent than Claude, and for a session without a live loom mod or with one too old to interrupt (pause and resume it). Ctrl-C stops waiting; the interrupt may still land |
| `session land <title> [--head <sha>] [--id <n>]` | Fast-forward this machine's copy of the workspace's base branch to the session's branch and print the commit it is at now; when the branch was on the base already nothing changes. Nothing is pushed. `--head` takes a full SHA and lands only while the branch's tip is that commit; inside loom it is required, so an agent lands the commit it tested. It refuses what the integration API's [land](#integration-api) refuses, with the same reasons, and sends nothing to a daemon from before this command, whose landing overwrites ignored files and may ignore `--head` (restart it from outside loom), exiting 1; a missing or malformed `--head`, and a flow agent, a flow run or a command the daemon runs, where nobody asked for a landing, exit 2 with nothing sent. The base's checkout runs its `post-merge` hook, so an error from the fast-forward itself, after a slow hook, may come after the base moved. Ctrl-C stops waiting; the landing goes on. In a workspace with a [land queue](#land-reviewed-commits-the-land-queue) it notes that your base branch now holds commits origin lacks. Each landing that moves the base is logged in the daemon's `serve.log` (`session.landed`) |
| `session list [--json]` | The workspace's sessions: title, status, branch, account and time in that status. `--json` prints `id`, `title`, `status`, `wait_reason`, `status_since`, `branch`, `head` (the full SHA of the branch's tip, empty until the daemon has read it), `worktree`, `repo`, `program`, `account`, `issue` and `pr` |
| `session kill <title> [-y] [--id <n>]` | Kill a session (its agent, tmux session and worktree) after asking; `-y` skips the question. Uncommitted work, and commits nothing else holds, are kept under `refs/loom/killed/` for 30 days, and the command prints how to [get them back](#get-back-what-a-kill-kept). A daemon from before kills kept anything deletes them: the command says so before it asks, and refuses `-y` (restart the daemon from outside loom) |
| `session pause <title> [--id <n>]` | Pause a running session: its agent stops; its worktree and branch stay as they are |
| `session resume <title> [--id <n>]` | Resume a paused session |

`session send --mode <m>` says when Claude reads a message sent while its turn runs:

- `when_finished` (the default) holds it until the turn ends. If Claude's own queue starts another turn at once (a job notice or a flushed `next_step` message, say), it can be held again behind that turn.
- `next_step` hands it to Claude with the next tool result. A message sent this way reaches Claude as context on that result, which Claude reads but may treat as tool output and not act on.
- `now`, which would stop the turn and go first, is not available yet.

A slash command takes no mode, and a session whose mod predates modes (pause and resume it) takes only the default. A message that waits is listed under its session's `undelivered` on the web API, where a `held` one can be cancelled.

### Job Subcommands

A job's command follows `--`. The claim flags are `--cpus <n>`, `--mem <gb>` (whole GB, as `4` or `4G`), `--io` and `--exclusive`; `-d`/`--desc` names the job (default: the command line, cut to 60 characters).

| Command | Description |
|---------|-------------|
| `job submit [-d <desc>] [claim flags] [--local\|--remote] [--env NAME]... [--tail <n>] [--no-notify] -- <cmd…>` | Queue the command and return: `job 14 queued (3rd in line, 2 running)` or `job 14 started`. A refusal (a claim over a cap, admission paused, a bound exceeded) is printed with exit 1. The agent that submitted it is messaged when the job ends, and the last line says so, or how to follow the job when no message can come; `--tail` (0–200, default 20) sets how many log lines the message carries, within the log's last 4,000 bytes. `--remote` asks for a worker though the workspace has remote jobs off, `--local` keeps the job here, `--env NAME` (repeatable) names a variable to pass on |
| `job run [-d <desc>] [claim flags] [--local\|--remote] [--env NAME]... -- <cmd…>` | Queue the command and follow it: the log on stdout, status lines on stderr, the job's exit code (see [The Work Queue](#the-work-queue)) |
| `job wait <id> [--for <seconds> [--tail <n>]]` | Follow an existing job the same way; with `--for`, wait at most that long (1–3600), then print the end of its log and exit with its code, or say where it stands and exit `75` |
| `job logs <id> [--tail <n>] [-f]` | Print the job's output, all of it or the last `n` lines; `-f` follows until the job ends |
| `job list [--all]` | The running and queued jobs, with why each waits; `--all` adds the finished ones kept |
| `job cancel <id>` | Cancel a queued or running job; refused for a finished one |

### Feedback Subcommands

| Command | Description |
|---------|-------------|
| `feedback add --kind <bug\|friction\|missing\|docs> --title <t> (--text <x> \| --file <f>)` | File a note from inside a session loom launched (it reads `$LOOM_LAUNCH`, and the effort from `$CLAUDE_EFFORT`); prints `[loom] feedback n12 filed`. Refused outside a session, and for a title over 120 characters or a text over 20,000 bytes |
| `feedback list [--all] [--json]` | The threads that aren't closed and the notes no thread holds, by how many sessions reported each, then the latest note; `--all` adds closed threads. A published thread's status reads `published #N`, plus ` +k new`; a line per failed issue check follows the table |
| `feedback show <thread \| nN>` | A thread with every note in full, or one note; a published or closed thread also shows its issue link, its close reason and the last failed issue check |
| `feedback fix <thread> [-w <workspace>] [--model M] [--effort E]` | Start the thread's fix session and return once it runs (refused while its last fix session is still there); `--model` and `--effort` take `session new`'s values, else the workspace's own |
| `feedback publish <thread> --issue <ref> --through <nN>` | Link the thread to its GitHub issue and mark it published; `--issue` is `https://github.com/<owner>/<name>/issues/<N>` or `<owner>/<name>#<N>`, both flags are required; prints `[loom] thread <T> published as <repo>#<N>` |
| `feedback close <thread> [--reason "…"]` | Close a thread; the reason is one line of at most 300 bytes |
| `feedback scan <file\|-> [--thread <T>]… [--allow <word>]…` | Report the private text in a draft (paths, names of other workspaces and sessions, identity, emails, UUIDs, credentials, and with `--thread` (repeatable) the threads' notes' sessions, transcripts, branches and filers) as `<line>:<col> <kind>: <match>`; `--allow` drops a word and prints it as `allowed …`. Exit 0 clean, 1 with a hit, 2 on any error, a missing daemon included; at most 1 MiB |

### Watch Subcommands

| Command | Description |
|---------|-------------|
| `watch on [-w <workspace>]` | Switch the issue watcher on for the workspace (default: the current repository's); prints `watch on: <workspace>`. It polls at once. It also confirms origin when the watcher asks whether its memory is origin's ([Watch Labelled Issues](#watch-labelled-issues-the-issue-watcher)) |
| `watch off [-w <workspace>]` | Switch it off; prints `watch off: <workspace>`. The sessions it started keep running |
| `watch status [-w <workspace>] [--json]` | The repository the watcher works on and each issue the watcher knows: its state, session, open PR, the nudges sent, whether it is escalated, why it waits, what the last tick decided for it, an action that failed or was refused, and any config, repository, memory or hook error. `--json` prints the same view as JSON |
| `watch dry-run [-w <workspace>] [--json]` | The repository and the actions the next tick would take, then the issues that wait and why and the actions that failed or were refused; none taken. Works with the watcher off, to check a workspace before `watch on` |

### Land-queue Subcommands

| Command | Description |
|---------|-------------|
| `land-queue on [-w <workspace>]` | Switch the land queue on for the workspace (default: the current repository's); prints `land-queue on: <workspace>` |
| `land-queue off [-w <workspace>]` | Switch it off; prints `land-queue off: <workspace>`. Entries stay queued and running checks carry on |
| `land-queue add <commit> --branch <b> [--key KEY-N] [--pr <ref>] [--packet <file>] [-w <workspace>]` | Queue a commit, given as its full 40-character SHA, with the branch it is on (not the base branch). `--key` is the issue key put in the merge's subject, `--pr` an opaque pull request reference put in its trailers (refused if it holds a newline or other control character), `--packet` a JSON file the queue stores with the entry. Refused while the queue is off. A commit that already has an entry (any state but cancelled) gets that entry back, so a repeated add is safe |
| `land-queue list [-w <workspace>] [--json]` | One line an entry: its ID, state, key or branch and commit |
| `land-queue show <id> [-w <workspace>] [--json]` | One entry in full: its commit, merge, checks and their runs, why it stopped, what became of your checkout and the branch, and its notes |
| `land-queue retry <id> [-w <workspace>]` | Put a `conflict` or `failed` entry back in the queue, at the front |
| `land-queue cancel <id> [-w <workspace>]` | Cancel a queued, `conflict` or `failed` entry at once; ask the active one to stop. That waits while the queue is off, the fetch of origin's base fails or origin's `loom-land.json` is invalid, and an entry whose push already reached origin is landed, not cancelled |
| `land-queue status [-w <workspace>] [--json]` | The switch, the queue file's fault, the base, the active entry, why the queue waits (one reason at a time: a wait reason, else the failed fetch, else the checks file's fault) and the entry counts |
| `land-queue check [file]` | Validate a `loom-land.json` with loom's own parser; default: the repository's. Exit 0 and `<file>: ok, N checks`, or exit 1 and the fault. Needs no daemon |

### Flow Subcommands

Inside a session loom launched, each tool runs from the session's own copy (`$LOOM_FLOW_ROOT`); outside one, from a temp copy of this binary's. A tool exits with its script's code, and 125 when it could not run (no `python3`, or a `$LOOM_FLOW_ROOT` that is not a flow root).

| Command | Description |
|---------|-------------|
| `flow conf <key\|status\|show --for ROLE\|state\|drafts STEM\|vacuous FILE\|roster\|gates …\|docs-check --base B --head H\|doctor>` | The repo's flow key, profile and role blocks, its state and drafts directories, the gates to run, the roster ID, and the paths a doc pass changed that aren't docs |
| `flow check-plan [--skeleton [--json]] <plan>` | Check that a plan is ready for the supervised option; `--skeleton` checks a skeleton instead, and `--json` prints its story list |
| `flow estimate <plan>` | Price a plan skeleton's stories by form (full, mechanical or brief), stage by stage, from the run records or the priors, and print the `**Budget:**` line the owner approves |
| `flow plan-review --select <plan>` | Which stories the draft engine's plan review reads |
| `flow join`, `flow premises`, `flow conformance` | The drafting and review tools the draft and run engines run |
| `flow costs session [<id>] [--since T] [--until T] [--plan P]`, `flow costs records [FILE …]`, `flow costs run <run>`, `flow costs draft <draft> [--json]`, `flow costs reprice [--write] [FILE …]` | Token usage and API-price cost of a session's agents, totals over run records, a run's manager sessions and headless agent runs, or a draft's agent runs; `reprice` prices records whose starting session ran on a model priced only later (a dry run without `--write`) |
| `flow doctor` | Check that a supervised run can start here (`flow conf doctor`) |
| `flow check-agents` | Lint the flow plugin's agents and skills |
| `flow wait start <name> -- <cmd>`, `flow wait wait (<name> \| --job <N>) [secs]` | Queue a long step for an agent as a job and print its ID; wait for it inside a turn (75: still running, 70: lost); refuses polls |
| `flow agent run <role> [--effort E] [--name N] < brief`, `flow agent wait [<id>] [secs]`, `flow agent answer <id> < answer`, `flow agent show\|list\|cancel [<id>]`, `flow agent follow <id>` | Run a flow agent headless as an agent job (inside a session: its account, flow root and permission mode, the git guard, your plugins off), wait for its report inside a turn (0: a report, 1: failed or cancelled, 75: running), and resume it with an answer (a run that finished takes a second brief the same way); `follow` waits up to a day for a run to end and records its report, as the follower job of a discussion turn does |
| `flow run start <plan> [--pipeline <id>]`, `flow run wait [<run>]`, `flow run answer <run> --from spec\|owner [--key <key>] < answer`, `flow run resume [<run>] [--auto]`, `flow run show\|list\|cancel [<run>]`, `flow run discuss <run> --key <key> < message` | The run engine: queue the engine (`--pipeline <id>` stores the pipeline record's id in the state and refuses, exit 2, a record that is missing, unreadable, newer, another plan's, not `drafted`, or not approved under the pipeline's launch; its engine is a `run` job; it refuses unless `claude_permission_mode` is `auto` or `bypassPermissions`, since its agents run headless), wait with no cap until it parks on a question or ends (0: parked or ended, 1: cancelled or the engine lost, with its cause; a restarted daemon is joined again; a newer one is carried on under by re-executing its build, else ends it at once, exit 125: resume the run with the new loom), answer the question in the form it takes (a decision, or `stop`, `accept`, `retry`, `continue`; an answer that carries an edited plan re-reads its stories' line ranges) and say where the answer came from (`spec`: settled without you; `owner`: you were asked), which the record counts (`--key` refuses an answer to any question but the one named), queue a lost engine again (`--auto` is the daemon's automatic resume, once per loss: it does nothing for an engine that isn't lost and refuses a run it resumed whose engine has made no progress since), or cancel the run and write its record (the engine and a cancel commit the record's in-repo copy by pathspec when the profile names a directory); `discuss` asks the manager about the open question named by `--key` (at most 4 KiB on stdin) and returns once the turn is queued: the turn continues the session of the manager step that handed the question over, or of the turn before, edits nothing, and replies in prose with options, which the card shows; a question takes 12 turns, one at a time, a run with no spec has no manager to ask, and an answer cancels a turn still replying. For a pipeline's engine, `answer` (`--from owner` only) and `resume` (not `--auto`) from a shell that is neither the daemon's own command nor under the pipeline's launch queue nothing themselves: they ask the daemon, as the board does, which runs them under the pipeline's launch, flow copy and account. |
| `flow draft start <plan> [--pipeline <id>]`, `flow draft wait [<draft>]`, `flow draft answer <draft> --from spec\|owner [--key <key>] < answer`, `flow draft resume [<draft>] [--auto]`, `flow draft show\|list\|cancel [<draft>]`, `flow draft discuss <draft> --key <key> < message` | The draft engine: queue it (the owner's approval starts it) from a committed skeleton (`--pipeline <id>` names its pipeline, stores the pipeline record's id in the state and refuses, exit 2, a record that is missing, unreadable, newer, another plan's, not `submitted`, or not approved under the pipeline's launch; its engine is a `run` job; it refuses unless `claude_permission_mode` is `auto` or `bypassPermissions`, a dirty tree, a failing skeleton check, a plan that names no spec, and any run or draft here that hasn't ended; a drafts directory an ended draft of the plan names is moved aside to `<dir>.<draft>`, any other with files is refused), wait with no cap until it parks on a question or ends (as `flow run wait` does), answer the question in the form it takes (a decision, or `stop`, `accept`, `continue`; `continue` on a moved tree takes only the plan file changed, and the last round of a question the engine asked in rounds, its fifth, takes only `stop` or `continue`, whatever its kind), queue a lost engine again (`--auto` is the daemon's, once per loss), or cancel the draft: its engine and every agent run in flight, the drafts and the plan file left as they are; `show` prints each story's row and, once the draft has ended, its summary; `discuss` asks the manager about the open question, as `flow run discuss` does. For a pipeline's engine, `answer` (`--from owner` only) and `resume` (not `--auto`) from a shell that is neither the daemon's own command nor under the pipeline's launch queue nothing themselves: they ask the daemon, as the board does, which runs them under the pipeline's launch, flow copy and account. |
| `flow submit <plan>`, `flow pipelines` | The design session's hand-off: `submit` (inside a session loom launched) checks the committed skeleton (a **Budget:** line, a clean tree with the plan and spec committed, the permission mode, the doctor, no roster of the repo's own, an estimate within 16 KiB), refusing with exit 2 and sending nothing, then asks the daemon to write the pipeline record; the first gate then waits on the board. `pipelines` lists this worktree's pipeline records and their states from the files, calling no daemon |
| `flow approve <plan>`, `flow send-back <plan> --note <text>`, `flow start <plan>`, `flow cancel <plan>` | The owner's gates for a pipeline, asked of the daemon for the session whose worktree is the current one: `approve` at the first gate (the skeleton) pauses the design session and starts the draft; `send-back` at the same gate removes the pipeline's record and hands the design session the note (not empty, at most 48 KiB, and not one of the words `approve`, `start`, `cancel`, `done`); `start` at the second gate (drafted) starts the run; `cancel` works in any state before `ended`, stopping the live engine, and says `nothing to cancel` for a pipeline that has ended. They run from a shell outside loom and are refused (exit 2) inside any process loom launched, the design session's pane included: no agent passes a gate. The board and the TUI send the same words |
| `flow gates start (--story <commits>… \| --final)`, `flow gates wait [<run>] [secs]`, `flow gates cancel [<run>]` | Queue a story's gates or the final gates as a chain of jobs, wait for the run inside a turn and print each step's verdict (0: passed, 1: failed, 75: not ended, or the daemon still away after a restart), or cancel it; a start or wait that loses the daemon mid-submit joins it again and queues no gate twice |
| `flow guard` | Loom's PreToolUse hook: the guard for flow's developers (no sweeping or history-rewriting git), drafter (read-only git, writes under its drafts directory) and manager (read-only git, writes to the plan file alone); reads the hook's JSON on stdin |
| `flow path <file>` | The absolute path of a file in this session's copy of the plugin (`docs/dispatch.md`, `docs/design-session.md`, …); inside a session only |
| `flow import <checkout>` | Copy a standalone flow checkout's run records into `~/.loom/flow/records` (an identical one is skipped, a differing one refused and listed: exit 1) and print where each of its profiles belongs |

### Web Subcommands

| Command | Description |
|---------|-------------|
| `web enable --listen <addr> --origin <url>` | Turn the web app on, or change it: `--listen` is a loopback `127.0.0.1:<port>` or `[::1]:<port>`, `--origin` the `https://<host>` the phone opens. Both are required and checked by the daemon, which applies them at once; the command waits up to 5 s and says whether it serves or why not. Running it again with the same values changes nothing while the web serves, and retries a bind that failed (the port was taken) |
| `web disable` | Turn the web app off; paired devices and the origin are kept, pending pairing codes are voided, and no push is sent until it is on again |
| `web terminal on` | Turn the web terminal on: a paired device may open a shell in a session's worktree; says so when it already is |
| `web terminal off` | Turn the web terminal off: open terminal connections close; says so when it already is |
| `web pair [--name <device>]` | Print a one-time code (`XXXX-XXXX`, default name `iPhone`), when it expires and the origin to enter it at. Refused while the web is off, for a name already paired, and at sixteen devices |
| `web open [--name <device>]` | Open the web app in this machine's browser with no tunnel, at the listener's local origin (`http://loom.localhost:<port>`). A name not paired yet gets a one-time code in the opened link (default name `desktop`); a paired name opens the plain link. Prints the URL always; refused, minting nothing, while the web is off or not serving or when the listener has no local origin; with no browser to open it says so and exits 0 |
| `web devices [--json]` | Each device: name, when paired, last seen, notifications, push state (`ok`, `expired`, `failing: <status>`, or none) |
| `web revoke <name>` or `web revoke --all` | Unpair a device, or every device: its app returns to pairing and its push subscription is dropped |
| `web status` | The settings, whether the web app serves or why not, its local origin (the `Local:` row), the number of devices and the `Terminal:` switch |

### Integration Subcommands

| Command | Description |
|---------|-------------|
| `integration enable --listen <addr>` | Turn the integration API on, or move it: `--listen` is any IP address and port, such as `127.0.0.1:7421`. The daemon applies it at once and retries a failed bind every 30 s; the command waits up to 5 s and says whether it serves. It warns on stderr for a non-loopback address, and more strongly for `0.0.0.0` and `[::]`. The same values while it serves change nothing |
| `integration disable` | Turn the integration API off; its tokens are kept |
| `integration status` | The settings, whether it serves (its address, or why not), whether Weaver has connected (its URL and when) and each token's created and last-used times |
| `integration token add <name>` | Mint a token: it is the only thing printed on stdout, once, and stderr says it is not shown again. At most 16 tokens, names of 1 to 32 characters |
| `integration token list [--json]` | Each token's name, when it was made and when it was last used (never the token) |
| `integration token revoke <name>` | Revoke a token: its bearer is refused from then on |

### Worker Subcommands

| Command | Description |
|---------|-------------|
| `worker enroll` | Print a single-use token (10 minutes) and the command to run on the worker; refused while the web app has no origin, at 4 pending enrollments and at 8 workers |
| `worker --daemon <url> --join <token> [--no-bootstrap] [--state-dir <dir>] [--work-dir <dir>]` | Run a worker on this Linux machine (as root, or with `--no-bootstrap`): join the daemon, take its remote jobs, run each as `loomjob`, leave when idle for 15 minutes, at 4 hours, on low disk or when told the daemon was upgraded. Ctrl-C kills its job and stops it |

### Examples

```bash
# Run with a specific agent
loom -p "aider --model ollama_chat/gemma3:1b"

# Run in a specific workspace
loom -w my-project

# Register current directory as a workspace
loom workspace add

# Register a specific path with a custom name
loom workspace add --name backend ~/projects/api-server

# Check how many sessions are running
loom workspace status my-project

# Start a session from a shell and hand it a task
loom session new fix-login -w my-project --prompt "Fix the login redirect"

# List a workspace's sessions for a script
loom session list -w my-project --json

# Ask a session a question once its current turn is done, and print the reply
loom session send fix-login -w my-project --from po --wait --text "Status?"

# Serve the fleet to a phone, then pair it
loom web enable --listen 127.0.0.1:7420 --origin https://loom.example.com
loom web pair --name iPhone

# Serve the integration API to a program on this machine, and mint its token
loom integration enable --listen 127.0.0.1:7421
loom integration token add weaver
```

---

## Configuration

Configuration is stored in `~/.loom/config.json` for the global workspace, and in `<repo>/.loom/config.json` for a registered one. A workspace's file stands alone: nothing is merged in from the global one, and a missing file or field takes the built-in default. Two settings, `claude_tmp_archive_dir` and `build_sweep_after_hours`, are read from the global file only.

### Options

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `default_program` | string | `"claude"` | Program to run in new sessions. Can be a profile name. |
| `branch_prefix` | string | `"{username}/"` | Prefix for auto-generated branch names |
| `base_branch` | string | `""` | Branch new sessions are cut from. Empty auto-detects. |
| `push_on_commit` | bool | `false` | In a workspace's own `<repo>/.loom/config.json`: whether loom pushes each session's branch to `origin` when it gets a new commit. Set it in Settings (`S`) → Push on Commit (see [Push on Commit](#push-on-commit)). |
| `watch` | bool | `false` | In a workspace's own `<repo>/.loom/config.json`: whether the issue watcher runs for it. Set it with `loom watch on` and `loom watch off`, not by hand (see [Watch Labelled Issues](#watch-labelled-issues-the-issue-watcher)). |
| `land_queue` | bool | `false` | In a workspace's own `<repo>/.loom/config.json`: whether the land queue runs for it. Set it with `loom land-queue on` and `loom land-queue off`, not by hand (see [Land Reviewed Commits](#land-reviewed-commits-the-land-queue)). |
| `theme` | string | `"afterglow"` | UI color theme (`"afterglow"` or `"legacy"`) |
| `profiles` | array | `[]` | Named program configurations |
| `claude_remote_control` | bool | `true` | Launch Claude sessions with `--remote-control`, named after the session title |
| `claude_permission_mode` | string | `"default"` | `--permission-mode` for new Claude sessions: `default` (passes none, leaving it to Claude), `manual`, `acceptEdits`, `plan`, `auto`, `dontAsk` or `bypassPermissions` |
| `claude_model` | string | `"default"` | `--model` alias for new Claude sessions: `default` (passes none), `sonnet`, `opus`, `fable` or `haiku` |
| `claude_1m_context` | bool | `false` | Append `[1m]` (long context) to the model alias, for the aliases that take it (`sonnet`, `opus`, `fable`) |
| `claude_effort` | string | `"default"` | `--effort` for new Claude sessions: `default` (passes none), `low`, `medium`, `high`, `xhigh` or `max` |
| `cache_ttl_1h` | bool | `false` | Launch Claude sessions with `ENABLE_PROMPT_CACHING_1H=1` (a one-hour prompt cache) |
| `headroom_proxy` | bool | `false` | Point Claude sessions' `ANTHROPIC_BASE_URL` at a Headroom proxy on `http://127.0.0.1:8787`, which you run yourself; turning it on turns `claude_remote_control` off, and the reverse |
| `claude_loom_context` | bool | `true` | Give Claude sessions loom's context prompt (`--append-system-prompt-file`), which tells the agent about its worktree and `loom session`; their subagents, forks aside, get a cut of it at their start |
| `claude_subagent_tracking` | bool | `true` | Show the subagents and teammates a Claude session runs (see [Subagent Tracking](#subagent-tracking)) |
| `flow` | bool | `true` | Give Claude sessions the agent flow: the `flow` plugin, its git guard hook and its paragraph in loom's context (see [Supervised Plans](#supervised-plans-the-agent-flow)). Takes effect at each session's next launch |
| `claude_tmp_archive_dir` | string | `""` | Where Claude temp-dir and chat archives go, for every workspace (global `config.json` only; absolute or `~/…`; the folder must exist: loom never creates it). Empty keeps each workspace's in its own loom folder. See [Claude Temp-Dir Archives](#claude-temp-dir-archives) and [Claude Chat Archives](#claude-chat-archives) |
| `session_tmp_dir` | string | `""` | Where sessions' temp directories go (global `config.json` only; absolute or `~/…`; loom creates it; keep it short). Empty keeps them in `~/.loom/tmp/`. See [Session Temp Directories](#session-temp-directories) |
| `build_sweep_after_hours` | int | `0` | Turns the build sweep on: every 30 minutes the daemon deletes the Rust executables in idle and paused sessions' cargo target dirs that have gone unused this many hours (global `config.json` only; `0` is off, at most `8760`, a year). Set it in Settings (`S`) → Build Sweep. See [Build Sweep](#build-sweep) |
| `scheduler` | object | host defaults | The work queue's caps and default claim (global `config.json` only). See [Scheduler Caps](#scheduler-caps) |
| `attention` | object | on, `haiku` at `low` | The stop classifier that reads each stopped Claude turn (global `config.json` only). See [Stopped Turns That Ask for You](#stopped-turns-that-ask-for-you) |

### Example config.json

```json
{
  "default_program": "claude",
  "branch_prefix": "aidanb/",
  "base_branch": "main",
  "profiles": [
    {
      "name": "aider-gpt4",
      "program": "aider --model gpt-4"
    },
    {
      "name": "claude-fast",
      "program": "claude --fast"
    }
  ]
}
```

### Profiles

A profile is a named shortcut for a program invocation. Profiles serve two purposes:

1. **As the default program.** If `default_program` matches a profile name, Loom resolves it to the profile's `program` string when starting new sessions. This keeps the default readable (`"claude-fast"` instead of `"claude --fast --experimental"`).
2. **As a picker in the prompt overlay.** When you press `N` to create a session with a prompt, the overlay exposes a profile picker (`←` / `→`). Pick a profile and the session launches with that profile's program.

Profiles are defined in the `profiles` array; each entry needs a unique `name` and a `program` string. There is no inheritance or templating — each profile is a flat, literal command.

### Themes

The `theme` field selects the UI color theme. Two themes ship with Loom:

- `"afterglow"` (default) — the warm dark palette introduced with the mission-control UI.
- `"legacy"` — the original pre-theme color scheme.

The easiest way to switch is the settings overlay: press `S`, move to the **Theme** row, and press `Enter`/`Space` to cycle. The change applies live — no restart — and is saved to `config.json`. An absent or empty `theme` field means the default.

### UI Layout Persistence

Layout tweaks are remembered per workspace in `state.json` (under a `ui` block): the current view mode (focus/overview), rail visibility (`\`), terminal pane visibility (`T`), the agent/terminal split ratio (`Ctrl+↑`/`Ctrl+↓`, stored per session title), and the workbench's agent/panel split ratio (`Ctrl+←`/`Ctrl+→`, also stored per session title). Everything is restored on the next launch or workspace switch; there is nothing to configure by hand. Workbench mode itself is the one exception — it's never persisted, so a restart or workspace switch always lands in focus mode.

### Claude Remote Control

When `claude_remote_control` is enabled (the default), every Claude session Loom starts is launched with Claude's `--remote-control` flag, so you can drive it from a remote-control client. The remote session is named after the Loom session title (sanitized to a shell-safe token — e.g. `fix login bug` → `fix-login-bug`), making parallel sessions easy to tell apart. The flag is only added for the `claude` program; other agents are unaffected. To turn it off globally, set `"claude_remote_control": false`. If your `default_program` already includes `--remote-control`, Loom leaves it as-is rather than adding a second flag.

**Authentication requirement.** Remote control requires a claude.ai OAuth login (Pro/Max/Team/Enterprise). API keys, Console accounts, and inference-scoped `setup-token`s cannot use it — nor can a login that's overridden by an `ANTHROPIC_API_KEY`/`ANTHROPIC_AUTH_TOKEN` environment variable. The loom daemon probes `claude auth status` when it starts:

- **Logged in via claude.ai** → sessions launch with `--remote-control`.
- **Incompatible auth detected** → when you create a session (`n`/`N`), Loom shows a modal explaining the problem (e.g. "not logged in — run `claude auth login`") and lets you **start the session without remote control** (`y`) or **cancel** (`n`/`esc`). Auto-created workspace terminals skip the flag silently and show a brief info-bar notice.
- **Auth can't be determined** (older `claude` without `auth status`, or unexpected output) → Loom fails closed: it skips `--remote-control` silently rather than launching a session that would fail.

### Subagent Tracking

Loom shows the subagents and agent-team teammates a Claude session has spawned: a count on its rail card and rows on its overview card. It works through an extra `--settings` file loom launches every Claude session with, which registers hooks; your own hooks keep running alongside them. The same hooks report the session's status, the conversation a crash relaunch resumes, and Claude's last message.

- Toggle the rows with **Track Subagents** under `S` → Claude Preferences. It is on by default and applies at once; the hooks stay installed either way, so turning it back on shows the current agents.
- Only live agents are shown. A finished subagent disappears; a teammate stays listed as idle until it is shut down.
- Sessions whose program already passes `--settings`, and sessions on Windows, get no hooks: they show no subagent rows, and their status comes from Claude's session list and the screen.
- Restarting the daemon keeps the rows: it replays the events it already collected for sessions that are still running.
- Event files live in the `hooks/` folder inside the workspace's loom config folder: `<repo>/.loom/hooks/` for a registered workspace, otherwise `~/.loom/hooks/`. They are cleared at each launch and removed when you kill the session.

### Session Temp Directories

Every session loom launches gets a temp directory of its own, on disk: `~/.loom/tmp/<12 hex characters>/`, private to you (mode 0700). Loom names it in the session's environment as `TMPDIR`, and as `CLAUDE_CODE_TMPDIR` for Claude, so the scratch the agent and its tools write (`mktemp`, compilers, test temp dirs, Claude's scratchpad and background-task output) lands there instead of in `/tmp`, which many Linux systems hold in RAM and which nothing cleans. The jobs a session queues with `loom job` run with the same `TMPDIR`; a job on a remote worker uses the worker's own.

- The directory is the same for every launch of a session: a restart, a pause and a resume all come back to it.
- **Pause** keeps it. **Kill** removes it, once the kill has succeeded and Claude's scratchpad is in the archive (below). When that archive failed, or a Claude the agent ran in another directory left files there, loom removes everything else and leaves Claude's files where they are, in `claude-<uid>/` inside the directory; the daemon's log (`serve.log`) says so (`session.tmp_dir_kept_claude`).
- To keep the directories somewhere else, set `session_tmp_dir` in the global `~/.loom/config.json` to an absolute path (or one starting with `~/`):

  ```json
  { "session_tmp_dir": "/var/tmp/loom" }
  ```

  Loom creates the folder. Keep the path short: tools put sockets under `TMPDIR`, and a socket's path holds about 100 characters. Pick a disk that syncs fast: a tool that syncs its temp files (a test suite, a database) runs at that disk's speed, where a `/tmp` held in RAM cost it nothing. It applies at each session's next launch, no restart needed; a directory made under the old location is left there and no longer archived from or removed, so change it while no session is running (a paused one is fine: its scratchpad is parked in the archive). A relative path is ignored (with a warning in `serve.log`), which moves the directories back to `~/.loom/tmp/` the same way. A workspace's own `config.json` doesn't set this.
- Only a session's own kill removes its directory. `loom reset`, a session recovered from a leftover worktree (it gets a new directory; Claude's files move over at its next launch), and a start that failed leave one behind under `~/.loom/tmp/`. Claude's scratchpads inside are archived a day after they go quiet; the rest you can delete yourself once no running session uses it.
- If the directory can't be made, the session launches anyway, on the system's temp directory, and `serve.log` says why (`session.tmp_dir_failed`).
- A path that an agent or a script spells out under `/tmp` still goes to `/tmp`: loom's context tells agents to use `$TMPDIR` instead.
- The terminal pane's shell is your own and keeps your own `TMPDIR`.
- A session launched by an older loom keeps writing to `/tmp` until its next launch.

### Claude Temp-Dir Archives

Claude Code keeps a temp directory for every session, outside the worktree: `<temp dir>/claude-<uid>/<the session's directory, encoded>/<session id>/`, holding its scratchpad and background-task output. For a session loom launched, `<temp dir>` is the [session's temp directory](#session-temp-directories); for one launched by an older loom it is `/tmp` (or what `$CLAUDE_CODE_TMPDIR`, `$TMPDIR`, `$TMP` or `$TEMP` named), which on many Linux systems is in RAM. Nothing of Claude's removes these directories when a session ends, so loom archives them, from both places:

- **Pause** zips Claude's temp dir and removes it; **resume** puts it back before the agent starts, inside the session's temp directory. If the restore fails, you see why, the archive is kept, and the session starts without it.
- **Kill** zips it and removes it.
- **At every workspace load**, loom sweeps the temp dirs of its sessions that no longer exist and haven't been touched for a day (worktrees it auto-cleaned, sessions killed before this feature) into the archive. The sweep covers the temp root the daemon's own environment gives (`/tmp` usually) and Claude's folder inside every session temp directory.
- Archives live in the workspace's loom folder: `<repo>/.loom/archive/claude-tmp/` for a registered workspace, otherwise `~/.loom/archive/claude-tmp/`. To keep them somewhere else (a bigger disk, say), set `claude_tmp_archive_dir` in the global `~/.loom/config.json` to an absolute path (or one starting with `~/`):

  ```json
  { "claude_tmp_archive_dir": "~/claude-archives" }
  ```

  Create the folder first: loom creates the subfolders under it but never the folder itself, so a drive that isn't mounted reads as unavailable instead of being written beneath its mount point. Every workspace's archives then go under that folder, each workspace in its own subfolder named after its loom config folder (e.g. `~/claude-archives/home-you-projects-my-app--loom/`). It applies to the next archive, no restart needed. Archives already made stay where they are, and a session paused before the change still gets its scratchpad back on resume. A relative path is ignored (with a warning in the daemon's log, `serve.log`). A workspace's own `config.json` doesn't set this. `loom debug` prints the archive folder in effect, and the temp root your shell's environment gives: the daemon uses the one its own environment gives (see [The Loom Daemon](#the-loom-daemon)), for the sessions that have no temp directory of their own.
- Directories marked with a valid `CACHEDIR.TAG` (cargo's `target/`, for example) are left out; the archive's `.loom-archive.json` lists what was skipped and how big it was. Symlinks are stored as links.
- Loom never deletes an archive. Prune `archive/claude-tmp/` by hand when you no longer need them. To look inside one: `unzip -l <file>.zip`.
- **When the archive folder can't be written** (the folder `claude_tmp_archive_dir` names is missing, say its drive isn't mounted), archiving fails, nothing is removed, and loom warns in the TUI's top row and on the phone, saying since when and why, until it can write there again. Every 10 minutes it checks whether the folder is back; once it is, the warning clears and a sweep archives what was missed.

### Claude Chat Archives

Claude Code keeps each session's conversation in `~/.claude/projects/<the session's directory, encoded>/` (under `$CLAUDE_CONFIG_DIR` when that is set; an extra account's `projects/` links to the main one), and deletes a transcript once it has gone unwritten for `cleanupPeriodDays` (30 by default). A loom session's directory is its worktree, which nothing reuses, so a session's conversation would vanish a month after it ended, or a month into a pause. Loom keeps a copy:

- **Pause** and **kill** copy the session's conversation (its transcripts, its subagents' and its tool results) into a zip. Claude's own files are never moved or changed.
- **Resume** puts a paused session's transcript back if Claude deleted it during the pause, so Claude picks the conversation up again (`--resume`) instead of starting over. If that fails, you see why and the session starts with `--continue`.
- **At every workspace load**, loom copies the conversations of its sessions that aren't running (paused, killed, or ended before loom archived chats) when they changed since their last copy.
- A new copy replaces the old zip but keeps everything in it that Claude has since deleted, so nothing once archived is lost.
- Archives live beside the temp-dir archives: `<repo>/.loom/archive/chats/` (or `~/.loom/archive/chats/`), or `<claude_tmp_archive_dir>/<workspace folder>/chats/` when that is set. `loom debug` prints the folder.
- Loom never deletes them. To read one:

  ```sh
  unzip -l <file>.zip                     # list the sessions in it
  unzip -p <file>.zip <session id>.jsonl  # print a transcript
  zipgrep 'some phrase' <file>.zip        # search every file in it
  ```

- Only loom's worktree sessions are covered, not Claude sessions run in a repository root or outside loom.

### Build Sweep

Cargo builds into each session's own `<worktree>/target/` and never deletes a test binary it has replaced: a new feature set, profile or flag writes a new copy under a new hash. Over a few days of agents running `cargo test` that reaches tens of gigabytes per session. Set a threshold in Settings (`S`) → Build Sweep, a whole number of hours from 0 (off) to 8760 (a year), and the daemon deletes those copies once they have gone unused that long. The row sets one threshold for every workspace, whichever is focused; it is `build_sweep_after_hours` in the global `~/.loom/config.json`, which you can also edit by hand:

```json
{ "build_sweep_after_hours": 12 }
```

- **Which sessions:** only sessions whose agent is idle (Ready) or paused. The main checkout and workspace terminals are never swept.
- **Which dir:** only the worktree's own `target/`, once cargo has built into it. A `CARGO_TARGET_DIR` elsewhere is never touched, and other files you keep in `target/` stay.
- **What goes:** executables in a cargo profile dir's `deps/` and `examples/` (`<name>-<16 hex digits>`, no extension) and, since cargo 1.100, in the `build/<package>/<hash>/out/` of units that build only binaries, tests, benches or examples (no extension; a binary's or an example's name carries no hash there, a test's still does), with the hard links cargo makes to them under their plain names. Libraries, proc-macros, build scripts and the incremental cache stay. Cargo rebuilds anything deleted the next time it's needed.
- **"Unused" means the file's last access time,** so the disk must record access times. Linux only. A disk mounted `noatime` is skipped. One mounted `relatime` records an access at most once a day, so it is swept only with a threshold of 24 hours or more. For hour thresholds, mount it `strictatime,lazytime`: every access is recorded, and `lazytime` writes the timestamps out in batches. A skipped disk shows a notice once each time the daemon starts.
- **Never mid-build:** a session is skipped while cargo holds its target dir's locks, or while any of your `cargo` processes runs inside the worktree. That second check covers `cargo test`, which drops its locks before it runs the tests.
- **On demand:** `loom sweep` runs the sweep now. `loom sweep --dry-run --after 12 -v` lists what would go, file by file, and deletes nothing; `--after` works even while the setting is off. Each sweep is logged as `build_sweep.swept` and `build_sweep.skipped` in the daemon's log.

### Scheduler Caps

The work queue admits jobs against caps on the host's cores, memory and I/O-heavy jobs. They live in a `scheduler` block of the global `~/.loom/config.json` (per host; a workspace's `config.json` never holds them, and the `S` settings overlay does not show them). Edit them in the work view (`w`, then `e`) or by hand; the daemon rereads the block at every admission pass, so a hand edit applies without a restart.

```json
{
  "scheduler": {
    "cpus": 14,
    "memory_gb": 24,
    "io_jobs": 2,
    "default_claim": { "cpus": 4, "memory_gb": 6 },
    "starve_after_minutes": 240,
    "keep_finished": 50,
    "agent_jobs": 4,
    "release_past_peaks": true,
    "release_unused": true,
    "contain": true,
    "jobs_cpu_weight": 50,
    "interactive_reserve_gb": 4,
    "cpu_pressure_pct": 25,
    "cpu_overcommit": 2,
    "borrow": false,
    "explore": true
  }
}
```

An absent or `0` field takes the host's default:

| Field | Default | Bounds |
|-------|---------|--------|
| `cpus` | cores − 2 (at least 1) | 1–1024 |
| `memory_gb` | ¾ of the RAM in GB (at least 1; a GB is 2^30 bytes) | 1–65536 |
| `io_jobs` | `2` | 1–64 |
| `default_claim.cpus` | the lesser of `4` and `cpus` | 1 to `cpus` |
| `default_claim.memory_gb` | the lesser of `6` and `memory_gb` | 1 to `memory_gb` |
| `starve_after_minutes` | `240` | 1–1440: how long the first job in line waits before nothing else starts ahead of it. A lower value starts a large job sooner and makes all the others wait longer, since the host stands partly idle until it fits |
| `keep_finished` | `50` | 1–10000: how many of the newest finished jobs are kept. Beside them stay the finished jobs that a waiting, running or kept job comes after (up to 20 back), and those whose message is still on its way |
| `agent_jobs` | `4` | 1–16: how many agent jobs (`loom flow agent`) of one account run at once; they claim nothing and are admitted apart from the caps |
| `release_past_peaks` | `true` | `true` or `false`: let a running job reserve less than its claim once its own past runs show its peaks are behind it ([Holds](#the-work-queue)) |
| `release_unused` | `true` | `true` or `false`: let a running job reserve less memory than its claim, a typed one included, once it has run a few minutes without using it ([Greedy admission](#the-work-queue)) |
| `contain` | `true` | `true` or `false`: run each job in its own systemd scope ([Confinement](#the-work-queue)); Linux only |
| `jobs_cpu_weight` | `50` | 1–10000: the jobs' slice's CPU weight; an agent's pane has 100 |
| `interactive_reserve_gb` | `4` | 1–1024: the available memory greedy admission leaves to everything outside the queue ([Greedy admission](#the-work-queue)) |
| `cpu_pressure_pct` | `25` | 1–100: the jobs' CPU pressure (the share of time a job waited for a core, over 10 s) at which no job starts |
| `cpu_overcommit` | `2` | 1–8: the claimed cores greedy admission allows, as a multiple of `cpus` |
| `borrow` | `false` | `true` or `false`: start a job greedy admission holds back on memory the running jobs claim but don't use, giving it back when memory gets tight ([Borrowing](#the-work-queue)); also Settings (`S`) → Job Borrowing |
| `explore` | `true` | `true` or `false`: on a quiet host, run a job wider than its claim to learn how its command scales ([Spare cores](#the-work-queue)) |

A value outside its bounds, or a default claim larger than a cap, makes the block invalid: admission pauses, running jobs are left alone, `loom job submit` is refused, and the work view says why. No cap is guessed. If the RAM cannot be read, `memory_gb` has no default and must be set. Lowering a cap never touches running jobs; it changes only what starts next.

#### The scheduler's agent

A command the queue has never measured is sized by an agent: a headless `claude -p` the daemon runs in the job's folder, with read-only file tools and none of your settings, hooks, plugins, MCP servers or CLAUDE.md files. It reads the command, its description, the job's build variables (never a variable whose name holds `TOKEN`, `SECRET`, `PASSW`, `KEY`, `CRED` or `AUTH`, and no others) and what the queue has learned of similar commands, and answers with an estimate, which the command's first done run replaces. A job waits for it at most `wait_seconds`, then takes the default claim. When a run surprises what was learned (a peak above its claim, a SIGKILL nobody asked for, a duration far off the usual), the agent writes a note on it, shown with the command's history. It is called one job at a time, not again for 10 minutes for a command whose call failed, not at all for 30 minutes after three failed calls in a row, and not while its account has used 90% or more of its 5-hour window. It is on by default whenever loom has a Claude program; set it in the `scheduler` block's `agent` object (the caps form leaves it alone):

```json
{
  "scheduler": {
    "agent": { "enabled": true, "model": "haiku", "effort": "low", "account": "", "wait_seconds": 60 }
  }
}
```

| Field | Default | Bounds |
|-------|---------|--------|
| `enabled` | `true` | |
| `model` | `haiku` | any `--model` value, 1–100 characters, no spaces |
| `effort` | `low` | `low`, `medium`, `high`, `xhigh`, `max` |
| `account` | `""` (the default account) | a registered account's name |
| `wait_seconds` | `60` | 1–600 |

A block outside its bounds turns the agent off (the work view's header and `loom job list` say why); jobs are still sized from what was measured.

To see what the agent does, run `loom job agent`: whether it is on, the call it is making, the calls waiting, failures in a row, today's calls and cost, and a table of its recent calls (when, kind, job, command, model, how long, tokens in and out, cost, and the estimate or note it gave, or why it failed or was skipped). `--json` prints the same as JSON, and `--calls N` lists more. Every call, and every call dropped before it ran, is kept in `~/.loom/jobs/advisor.jsonl` (the last 500, one JSON line each, with no request: a request holds the job's command line, description and build variables). The work view's header shows the call in flight and today's use (`agent: sizing job 17 (12s) · 2 waiting · today 5 calls, $0.06`). The cost is what the CLI reports, at API prices, also on a subscription plan.

### Claude Fullscreen Renderer

Every Claude session Loom starts runs Claude's fullscreen renderer (Loom sets `CLAUDE_CODE_NO_FLICKER=1` in the session's environment), regardless of your `/tui` setting. Scrolling the agent pane then scrolls Claude's own transcript. Claude's classic inline renderer can't be scrolled inside Loom: it draws every frame as a synchronized update, which tmux relays to Loom as a full repaint, so no scroll-back ever builds up. Mouse-wheeling over it shows the "scrolled" footer but the content doesn't move.

- Sessions started before this change keep their renderer until Loom restarts their tmux session; run `/tui fullscreen` inside one to switch it now.
- To use the classic renderer for a single session anyway, run `/tui default` in it.
- To opt out globally, run `tmux set-environment -g CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN 1`; Claude checks it before `CLAUDE_CODE_NO_FLICKER`. It applies to sessions created afterwards, and agent-pane scrolling won't work in them. Exporting the variable in the shell you start Loom from isn't enough: the loom daemon starts the sessions, with the environment it started with, and once the tmux server is running tmux only copies its `update-environment` variables into new sessions.

### Branch Prefix

`branch_prefix` is prepended to every auto-generated branch name. The value shown as the default — `{username}/` — is a placeholder for the rendered text: when Loom creates its config, it resolves your OS username and writes the literal value (e.g. `aidanb/`) into `config.json`. There is no runtime token expansion, so editing `branch_prefix` to anything you like (e.g. `"loom/"`, `"wip-"`) works as expected.

The resulting branch for a session titled `fix-auth` with the default prefix would be `aidanb/fix-auth`.

`branch_prefix` sets the default. To use a different prefix for a single session, edit the **Branch Prefix** row in the Session Launch Options modal that appears just before the session starts — press `space` on the row to edit it, `enter` to commit. Clearing it entirely is allowed and produces a bare `fix-auth`. The override applies only to that session and is not written to `config.json`; on `R` (restart with options) the row shows the session's existing branch read-only, since a branch cannot be renamed after the fact.

### Base Branch

`base_branch` names the branch new session worktrees are cut from — and therefore the baseline their diffs are measured against.

Leave it empty (the default) to auto-detect, in this order:

1. `refs/remotes/origin/HEAD` — what the remote declares its default branch to be
2. `main`
3. `master`
4. Whatever the root repo currently has checked out

Set it explicitly (e.g. `"develop"`) to pin one branch. A configured branch is looked up locally and as `origin/<branch>`; if it resolves to neither, session creation fails rather than silently starting somewhere else.

Where the branch exists both locally and as `origin/<branch>`, new sessions are cut from the one ahead: `origin/<branch>` when your local branch is behind it (a push from another worktree of the repository moves `origin/<branch>` and leaves your checkout where it was), else the local branch. When the two have diverged, each with commits the other lacks, new sessions are cut from the local branch, and the start says so in a notice naming both sides' counts; merge them to bring both into new sessions. The branch picker's label shows which one new sessions take.

Resolution reads local refs only — Loom never fetches for this, so it stays fast and works offline. If both copies of the base branch are behind the remote, new sessions start from the newer of them; `git fetch` (or the `N` flow, which fetches for the branch picker) brings `origin/<branch>` current.

Because `config.json` lives in each workspace's own `.loom/` directory, `base_branch` is naturally per-repository — a `main` repo and a `master` repo can each hold the right value.

A new branch is cut from this base. Picking an existing branch in the `N` flow's branch picker (or `loom session new --branch`, or the integration API's `branch`) starts on that branch instead, and the base still sets its diff baseline and what Land compares: the commit where the branch leaves the base (a branch sharing no history with it is compared with its own tip, and Land refuses it). Resuming a paused session always returns to its own branch with its original diff baseline intact.

### Environment Variables

| Variable | Description |
|----------|-------------|
| `LOOM_HOME` | Override the config directory (default: `~/.loom`). Must be an absolute path; supports `~` expansion. |
| `LOOM_TMUX_SOCKET` | Run loom's sessions on a private tmux server (`tmux -L <name>`). It is read when a daemon starts (a daemon keeps the tmux server the last one used while that server runs); every loom then uses the daemon's server, whatever its own environment says. Inside one of loom's own tmux sessions it doesn't let a daemon start: for a dev build, use `go run ./tools/loomdev run`. |
| `LOOM_GLOBAL_DIR` | Override the directory holding `workspaces.json` (default: `~/.loom`). Absolute path; supports `~`. Each global directory has its own daemon. |
| `LOOM_LOG_LEVEL` | `debug`, `info` (default), `warn` or `error`: what goes into the log files. `--log-level` wins over it. |
| `LOOM_LOG_FORMAT` | Set to `json` to write structured log records as JSON lines (older plain lines stay plain text). |
| `LOOM_PPROF` | Set to `1` to have the daemon and each loom serve Go runtime profiles (heap, CPU, goroutines) on `127.0.0.1` at a random port; each logs its address as `pprof.listening` (`grep pprof.listening ~/.loom/logs/serve.log` for the daemon's, `loom.log` for a loom's), and `go tool pprof http://<addr>/debug/pprof/heap` reads one. A loopback `host:port` picks the address instead (it fits only one process, since a daemon a loom starts inherits the variable); any other address is refused. A daemon already running keeps its own environment: `loom serve stop` first. For diagnosing loom's own CPU or memory use. |
| `LOOM_TUI_MEMORY_LIMIT` | The most memory a loom (the TUI, not the daemon) may hold before it quits, so a runaway can't exhaust the machine and get your agents killed: a size such as `6G` (the default), `8G` or `512M`, or `off`. At half the limit loom writes a heap and a goroutine profile into `~/.loom/logs/` (`tui-memory-…-half-heap.pb.gz`, `…-goroutines.txt`) and logs `memguard.profiled`; at the limit it writes another pair, logs `memguard.limit`, and quits with a message naming them. Your sessions keep running in the daemon; start loom again. `go tool pprof -top <file>.pb.gz` reads a heap profile. |
| `LOOM_PANE_RENDERER` | Set to `snapshot` to turn off the embedded terminal emulator and render panes from periodic `tmux capture-pane` snapshots instead (always the case on Windows). You lose mouse forwarding, live scroll-back, the native cursor and title/bell pass-through, and panes refresh on a timer rather than as output arrives. The daemon and each loom read their own: start loom with it to change your panes, and stop the daemon (`loom serve stop`) to change the daemon's refresh rate. |
| `LOOM_ALLOW_NESTED` | Set to `1` to let the daemon start (or `loom reset` run) inside one of loom's own tmux sessions on the tmux server it would use anyway (normally refused, because its startup cleanup could kill the enclosing loom's sessions). A loom started inside loom still never replaces an older daemon. |

The names Loom inherited from claude-squad still work, with a one-time deprecation warning on stderr: `CLAUDE_SQUAD_HOME`, `CLAUDE_SQUAD_LOG_FORMAT` and `CLAUDE_SQUAD_LOG_LEVEL`. Move to the `LOOM_*` names in your shell init.

### Logs

Each loom writes `logs/loom.log` in its config folder (`~/.loom/logs/loom.log` by default), moving it to `loom.log.1` at startup once it passes 5 MB. The daemon writes `~/.loom/logs/serve.log`, and a crash it can't log goes to `serve-crash.log` beside it. `loom debug` prints the paths. For more detail run loom with `--log-level=debug`; a daemon already running keeps its own level, so `loom serve stop` first to raise the daemon's. Every record names its component, so `grep subsystem=tmux loom.log` narrows a log to one part of loom.

---

## Workspaces

Workspaces provide per-repository isolation. Each workspace gets its own config, state, and session storage inside the repository at `<repo>/.loom/`.

### Directory Structure

```
~/.loom/                     ← Global (fallback)
  config.json
  state.json
  workspaces.json                    ← Workspace registry
  loom.lock                          ← The daemon's lock (its pid, socket and build)
  logs/serve.log                     ← The daemon's log
  jobs/                              ← The work queue (jobs.json, beliefs.json, advisor.jsonl, one folder per job)
  feedback/                          ← The feedback inbox (feedback.json, grouper.jsonl)
  tmp/                               ← Every session's temp directory, one subfolder each
  worktrees/

~/projects/my-app/.loom/     ← Workspace-scoped
  config.json                        ← This workspace's config (used instead of the global one)
  state.json                         ← This workspace's sessions
  worktrees/
```

### Choosing the Workspace at Startup

The TUI does not pick a workspace from the current directory:
1. `loom <directory>` opens the workspace registered for that path (beside the tabs you had open when you last quit), or the global workspace with a prompt to register the directory
2. `loom --workspace <name>` (`-w`) opens that workspace by name, beside those tabs
3. Plain `loom` reopens those tabs; with none saved and workspaces registered, the startup picker appears; otherwise it opens the global `~/.loom/` workspace (and then must be run inside a git repository when no workspace is registered)

The `loom session` and `loom workspace status` commands do go by the current directory: they act on the workspace whose repository holds it unless you pass a name.

### Workspace Picker

On launch, if workspaces are registered and no saved tabs are reopened, a picker appears to select which workspace to use. Press `Esc` to use the global default.

During a session, press `W` to toggle which workspaces are visible as tabs. Use `{` and `}` (or `l` and `;`) to switch between active tabs.

### Migration

If you have existing sessions in the global directory and want to move them to workspaces:

```bash
# First register your workspaces
loom workspace add ~/projects/frontend
loom workspace add ~/projects/backend

# Then migrate — matches instances by repo path
loom workspace migrate
```

Instances are matched to workspaces by their repository path. Unmatched instances remain in global storage.

---

## Coming from claude-squad

Loom is a fork of [claude-squad](https://github.com/smtg-ai/claude-squad). The first time it runs, Loom renames `~/.claude-squad/` to `~/.loom/` in one step, so sessions, worktrees and your scripts carry over. Running agents keep running: their tmux sessions, named `claudesquad_…`, are renamed to `loom_…` before Loom reconciles them. Auto-commits are tagged `[loom]` rather than `[claudesquad]`; commits made before the switch keep the old tag. The old `CLAUDE_SQUAD_*` environment variables still work (see [Environment Variables](#environment-variables)).
