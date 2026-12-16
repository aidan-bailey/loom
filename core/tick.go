package core

import (
	"slices"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/tmux"
)

// maxWorkspaceTerminalRestartFailures bounds how many consecutive metadata
// ticks the workspace-terminal auto-restart path (applyLiveness) will
// retry a dead tmux session before giving up and marking it Paused instead.
// Without this, a permanently broken Program (e.g. a stale command left
// over from a since-changed launch mechanism) restart-loops forever at
// tick cadence — 500ms on the snapshot path (tickInterval), so ~1.5s of thrash
// before this trips. Restart's own Start(true) blocks until the session is
// confirmed up before returning, so a genuinely successful restart should
// never even reach 2 consecutive misses; this is slack for one flaky
// blip, not a real recovery window.
const maxWorkspaceTerminalRestartFailures = 3

// tickInterval is the health tick's period: a slow belt-and-braces sweep
// in event mode (the emulator path), where status rides pane events, and
// the legacy 500ms on the snapshot path. The loop arms the next tick this
// long after the previous probe lands (Loop.armTick); app's
// tickUpdateMetadataCmd keeps the same cadence for the TUI's own half.
//
// It reads LOOM_PANE_RENDERER (tmux.EmulatorEnabled) in the model's
// process: since stage 3B the daemon, so the daemon's environment sets the
// model's cadence, while each TUI's own sets how that TUI renders its
// panes and the cadence of its own half. When they disagree each keeps its
// own: a snapshot-path TUI served by an emulator-path daemon still scans
// its panes every 500ms, over a model that probes every 3s.
func tickInterval() time.Duration {
	if tmux.EmulatorEnabled() {
		return 3 * time.Second
	}
	return 500 * time.Millisecond
}

// livenessSource names the path a liveness result reached applyLiveness
// by, for its logs: the health tick's probe or a pane's Dead event.
type livenessSource string

const (
	fromTick      livenessSource = "tick"
	fromDeadEvent livenessSource = "dead_event"
)

// ProbeResult is one instance's health probe: its tmux liveness and, for
// a live one, whether its diff refresh failed. Exported so the TUI's tests
// can deliver a HealthResult.
type ProbeResult struct {
	Instance *session.Instance
	TmuxLive tmux.Liveness
	DiffErr  error
}

// HealthResult is a health tick probe's result (Tick).
type HealthResult struct {
	Results []ProbeResult
}

// DeadVerified is the probe a pane's Dead event asks for (VerifyDead): a
// dead attach PTY does not always mean a dead session.
type DeadVerified struct {
	Instance *session.Instance
	TmuxLive tmux.Liveness
}

// tickInst runs the health tick's model half: it queues the probe of every
// active instance (liveness, parity, diff stats; its result is applied by
// deliverHealth, which ends with HealthChecked) and every background job
// that is due: the roster query, the hook scan, the GitHub poll, the
// accounts file check and the usage probe. selected are the instances
// SetSelection named (each client's selected row), whose full diff the
// probe refreshes. In event mode (the
// emulator path) the tick is a slow belt-and-braces sweep, because status
// rides pane events; on the snapshot path it keeps the legacy 500ms
// cadence.
func (m *Model) tickInst(selected []*session.Instance) {
	active := m.activeInstances()
	// Fan out I/O off the model's goroutine. A stalled tmux or git process
	// must not block it: the probe waits for its goroutines inside the job.
	m.spawnBackground(probeJob(active, m.pausedWithoutHead(), selected, m.takeDirty(), m.ghBases, m.ghAliases))

	// One `claude agents --json` for the whole fleet (~100ms, off the
	// loop goroutine), on its OWN cadence rather than the tick's —
	// this tick runs at 500ms on the snapshot path, which would keep a
	// claude process alive most of the time. Claude reports its own
	// busy/idle/waiting state, which beats inferring it from pane text
	// (see rosterStatusFor). nil when not due, already in flight, or no
	// Claude agent is running.
	m.maybeRosterQuery(active)

	// Hook events: the backstop behind the output and quiet triggers
	// (see maybeHookScan). nil when not due, in flight, or no Claude
	// agent is live.
	m.maybeHookScan(active)

	// GitHub PR/issue state + base-branch fetch, on the poller's own
	// 60s cadence (see maybeGHQuery). nil when not due, in flight, or
	// gh is known unavailable.
	m.maybeGHQuery()

	// The issue watcher: a poll per workspace that has it switched on, on
	// its own 60s cadence (see maybeWatch). Nothing when none is on, or its
	// poll is out.
	m.maybeWatch()

	// The land queue: a tick per workspace that has it switched on, on its
	// own 15s cadence (see maybeLandQueue). Nothing when none is on, or its
	// poll or action is out.
	m.maybeLandQueue()

	// accounts.json, which another loom or a `loom account` run may have
	// changed: one stat per tick, a reread only when it moved.
	m.maybeReloadAccounts()

	// Account plan usage, on its own 2-minute cadence (see
	// maybeUsageProbe). nil when not due, in flight, or neither an extra
	// account is registered nor a Claude session runs.
	m.maybeUsageProbe()

	// Every Claude session's cost and plan share, on its own 30-second
	// cadence (see maybeSessionCosts). Nothing when none is served and no
	// killed one waits, or a pass is in flight.
	m.maybeSessionCosts()

	// Claude temp-dir sweeps queued by workspace loads (see
	// requestClaudeTmpSweep). Nothing when none is queued or one runs.
	m.maybeClaudeTmpSweep()

	// The archives' health, read from session's tracker for clients, and a
	// probe of each failing archive base on its own 10-minute cadence (see
	// maybeArchiveProbe). Nothing to probe while every base is healthy.
	m.refreshArchiveHealth()
	m.maybeArchiveProbe()

	// The build sweep, on its own 30-minute cadence (see
	// maybeBuildSweep). Nothing when no session is idle or paused, or one
	// runs.
	m.maybeBuildSweep()

	// The work queue's running jobs: their locks, usage and ends, on the
	// queue's own 3-second cadence (see maybeQueue). Nothing when no job
	// runs and no failed start's shim is owed a kill, or a pass is in flight.
	m.maybeQueue()

	// An admission pass while jobs wait, else a reread of the scheduler block,
	// at most every queue interval (see tickQueue): a hand edit applies.
	m.tickQueue()

	// The feedback grouper: a call for the next due note (a retry whose
	// time has come), one at a time (see maybeGroupFeedback).
	m.maybeGroupFeedback()

	// The published feedback threads' issues, on their own 5-minute
	// cadence: a closed issue closes its threads (see
	// maybeCheckFeedbackIssues). Nothing when no thread is published, or a
	// poll is out.
	m.maybeCheckFeedbackIssues()

	// The stop classifier: a reread of its block when due, and the calls
	// waiting for a free slot (see tickAttention).
	m.tickAttention()

	// Workspace terminals whose relaunch waits on a name check tmux left
	// unanswered (see settleTerminal). Nothing when none waits.
	m.maybeSettleTerminals()

	// A look at the flows of each session never looked at, or whose run
	// jobs started or ended (see maybeFlowLooks).
	m.maybeFlowLooks()
}

// Tick runs the health tick's model half (tickInst), refreshing the full
// diff of every selected instance (SetSelection) that a loaded workspace
// holds. The loop's timer calls it.
func (m *Model) Tick() { m.tickInst(m.selectedInstances()) }

// selectedInstances are the selected instances (SetSelection) a loaded
// workspace holds, in the order named.
func (m *Model) selectedInstances() []*session.Instance {
	var out []*session.Instance
	for _, id := range m.selected {
		if inst, _ := m.lookup(id); inst != nil {
			out = append(out, inst)
		}
	}
	return out
}

// probeJob fans out the per-instance I/O (tmux liveness, parity, git
// diffs) across goroutines and waits for all of them inside the job, so a
// stalled subprocess delays the next tick instead of freezing anything.
//
// Diff refresh is gated on pane output (Instance.ShouldRefreshDiff over
// the dirty set MarkOutput fills): an idle instance with no output does
// not run git on every tick. For N active instances with one active
// agent, the git fan-out drops from about N subprocesses per tick to one.
// On the snapshot path the TUI's status scan reports output through
// MarkOutput, so a change it sees refreshes the diff on the next tick.
//
// unread are paused sessions whose branch tip is unknown (pausedWithoutHead):
// the probe reads each one's tip once, as a paused agent commits nothing.
func probeJob(active, unread []*session.Instance, selected []*session.Instance, dirty map[string]bool, bases, aliases map[string]string) Job {
	return func() any {
		results := make([]ProbeResult, len(active))
		var wg sync.WaitGroup
		for _, inst := range unread {
			wg.Add(1)
			go func(instance *session.Instance) {
				defer wg.Done()
				instance.UpdateHead()
			}(inst)
		}
		for i, inst := range active {
			wg.Add(1)
			go func(idx int, instance *session.Instance) {
				defer wg.Done()
				r := &results[idx]
				r.Instance = instance
				// The branch tip, like parity, moves without pane output
				// (a commit is quiet), so it is read on every tick.
				instance.UpdateHead()
				r.TmuxLive = instance.Pane().TmuxLiveness()
				if r.TmuxLive != tmux.LivenessAlive {
					return
				}
				// Parity must not sit behind ShouldRefreshDiff: that gate
				// is about session output, but the base branch moves
				// without any session activity at all — "you are now N
				// behind main" is exactly the case where tmuxUpdated is
				// false. One local rev-list, no network.
				instance.UpdateParity(bases[ghRepoKey(aliases, instance.Path)])

				wantFull := slices.Contains(selected, instance)
				if !instance.ShouldRefreshDiff(dirty[instance.Pane().TmuxSessionName()], wantFull) {
					return
				}
				if wantFull {
					r.DiffErr = instance.UpdateDiffStats()
				} else {
					r.DiffErr = instance.UpdateDiffStatsShort()
				}
			}(i, inst)
		}
		wg.Wait()
		return HealthResult{Results: results}
	}
}

// deliverHealth applies a health probe: dead sessions are paused (or a
// workspace terminal relaunched), and Claude's reported status applies to
// the live ones. Hook scans and roster answers already moved them when
// they landed; applying the report here again covers a move TransitionTo
// refused then. TransitionTo still validates, so an illegal transition is
// rejected rather than forced. The TUI's snapshot-path ladder never
// overrides a reported status (it asks adoptClaudeStatus first).
func (m *Model) deliverHealth(r HealthResult) {
	var aliveIDs []InstanceID
	for _, p := range r.Results {
		// The probe only probes active instances, but a kill, pause or
		// resume confirmed while it ran may have moved one to Deleting or
		// Loading since, and that flow owns it now. Skip liveness as well as
		// status: a dead answer would pause it (or relaunch a workspace
		// terminal) under the op, and an alive one would ask for a client
		// repair. A reported status would move it off Deleting or Loading,
		// reopening the busy gate and keeping a dying record persistable.
		if !statusEligible(p.Instance) {
			continue
		}
		if !m.applyLiveness(p.Instance, p.TmuxLive, fromTick) {
			continue
		}
		// Only a probe that answered alive asks for a client repair: an
		// inconclusive one (LivenessUnknown) says nothing about the
		// session, and applyLiveness left the instance untouched.
		if p.TmuxLive == tmux.LivenessAlive {
			aliveIDs = append(aliveIDs, m.idOf(p.Instance))
		}
		if target, authoritative := m.adoptClaudeStatus(p.Instance); authoritative {
			if err := p.Instance.TransitionTo(target); err != nil {
				log.For("core").Warn("tick.transition_failed", "instance", p.Instance.Title, "to", target.String(), "err", err.Error())
			}
		}
		if p.DiffErr != nil {
			log.For("core").Warn("diff_stats_update_failed", "err", p.DiffErr)
		}
	}
	m.emit(StatusesChanged{})
	m.emit(Alive{IDs: aliveIDs, Source: string(fromTick)})
	m.emit(HealthChecked{})
	// The probe has just read every session's head (Instance.UpdateHead).
	m.maybePush()
}

// verifyDeadInst returns the probe a pane's Dead event asks for, on inst's
// tmux session (a DeadVerified result). A dead attach PTY does not always
// mean a dead session: a failed reattach leaves the session alive, and a
// session relaunched under the same name leaves the old client's pump at
// EOF. The probe tells pause-the-instance from repair-the-client.
func (m *Model) verifyDeadInst(inst *session.Instance) Job {
	return func() any {
		return DeadVerified{Instance: inst, TmuxLive: inst.Pane().TmuxLiveness()}
	}
}

// VerifyDead queues the probe a pane's Dead event asks for on id's session
// (verifyDeadInst); its result is a DeadVerified as before.
func (m *Model) VerifyDead(id InstanceID) {
	if inst, _ := m.lookup(id); inst != nil {
		m.spawnBackground(m.verifyDeadInst(inst))
	}
}

// deliverDeadVerified applies a Dead event's probe like a tick's, for one
// instance.
func (m *Model) deliverDeadVerified(r DeadVerified) {
	if !statusEligible(r.Instance) {
		return
	}
	alive := m.applyLiveness(r.Instance, r.TmuxLive, fromDeadEvent)
	m.emit(StatusesChanged{})
	if alive && r.TmuxLive == tmux.LivenessAlive {
		m.emit(Alive{IDs: []InstanceID{m.idOf(r.Instance)}, Source: string(fromDeadEvent)})
	}
	m.emit(InstancesChanged{})
}

// applyLiveness reacts to one instance's health-probe result: dead tmux →
// pause (or restart a workspace terminal, with the existing circuit
// breaker). A live session's client repair is the TUI's: deliverHealth
// and deliverDeadVerified report the live ones in an Alive event. It
// returns false when the instance was found dead (so callers can stop
// treating it as running) or is no longer in any loaded workspace. source
// names the path the result came from, for the logs. Must run on the
// loop goroutine.
func (m *Model) applyLiveness(inst *session.Instance, tmuxLive tmux.Liveness, source livenessSource) bool {
	ws := m.holding(inst)
	if ws == nil {
		// inst left its workspace while the probe ran (a kill, a
		// recover's replacement, a reset, or its workspace unloaded). A
		// workspace-terminal restart here would relaunch a session no
		// record holds. Drop the result.
		return false
	}
	if tmuxLive == tmux.LivenessUnknown {
		// The probe never got an answer, which says nothing about the
		// session — under load it is simply what a starved subprocess
		// looks like. Acting on it would pause a healthy agent, and
		// because that same load starves every instance's probe at once,
		// it would do so across the whole fleet simultaneously. Leave
		// the instance untouched; the next tick re-probes.
		log.For("core").Debug("tick.tmux_probe_inconclusive", "title", inst.Title, "source", source)
		return true
	}
	if tmuxLive != tmux.LivenessAlive {
		if inst.IsWorkspaceTerminal {
			if failures := inst.RecordRestartFailure(); failures >= maxWorkspaceTerminalRestartFailures {
				// The session died again immediately after every
				// recent Restart (e.g. a permanently broken Program
				// string) — restarting further would just loop
				// forever at tick cadence. Give up like a regular
				// instance would. It stays Paused until the user
				// resumes it ('r', which resets its breaker) or its
				// workspace's first open after loom next starts, which
				// relaunches it with its breaker reset too
				// (ensureTerminal): fix a broken Program on disk first.
				log.For("core").Error("workspace_terminal.restart_circuit_tripped", "title", inst.Title, "consecutive_failures", failures)
				m.pauseGone(ws, inst)
				return false
			}
			log.For("core").Warn("workspace_terminal.tmux_died_restarting", "title", inst.Title, "source", source)
			if err := inst.Restart(); err != nil {
				log.For("core").Error("workspace_terminal.restart_failed", "title", inst.Title, "err", err)
				return false
			}
			m.watchLaunch(inst)
			m.emit(SessionLaunched{ID: m.idOf(inst)})
			return false
		}
		log.For("core").Warn("tick.tmux_gone_marking_paused", "title", inst.Title, "source", source)
		m.pauseGone(ws, inst)
		return false
	}
	inst.ResetRestartFailures()
	return true
}

// pauseGone marks inst, whose session is gone, Paused, and saves ws, which
// holds it (saveUnprompted): no request saves this pause.
func (m *Model) pauseGone(ws *Workspace, inst *session.Instance) {
	if err := inst.TransitionTo(session.Paused); err != nil {
		log.For("core").Warn("tick.transition_failed", "instance", inst.Title, "to", "Paused", "err", err.Error())
		return
	}
	m.saveUnprompted(ws, "pause")
}

// MarkOutput records that a session produced output since the last health
// tick — the tick uses this to gate diff-stat refreshes.
func (m *Model) MarkOutput(sessionName string) {
	if m.dirtySessions == nil {
		m.dirtySessions = make(map[string]bool)
	}
	m.dirtySessions[sessionName] = true
}

// takeDirty returns the dirty-set and resets it for the next tick window.
func (m *Model) takeDirty() map[string]bool {
	d := m.dirtySessions
	m.dirtySessions = make(map[string]bool)
	return d
}
