package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/tmux"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// probedRunning builds a started, Running instance titled "a" whose tmux
// session reads alive, held by m's classic workspace: app's
// setupPtmxDeadFixture minus the pane client, which is the TUI's.
func probedRunning(t *testing.T, m *Model) *session.Instance {
	t.Helper()
	inst, err := session.NewInstance(session.InstanceOptions{
		Title:   "a",
		Path:    t.TempDir(),
		Program: "claude",
	})
	require.NoError(t, err)
	hold(m, inst)

	ts := tmux.NewSessionWithDeps("a", "claude", fakePtyFactory{t: t}, aliveExec())
	inst.SetTmuxSessionForTest(ts)
	// Marked started, as a restored record whose session runs is.
	require.NoError(t, inst.EnsureRunning())
	require.Equal(t, session.Running, inst.GetStatus(), "fixture precondition")
	require.True(t, inst.Pane().TmuxAliveForTest(), "fixture precondition: tmux session must read alive")
	return inst
}

// tickedInst builds a started, Running instance titled title, held by m's
// classic workspace, on a mock tmux session (no server contacted) whose
// has-session answers alive until *gone is set; gone may be nil. It runs
// no Claude program, so the tick queues no roster query or hook scan for
// it, and it has no worktree, so a diff refresh runs no git.
func tickedInst(t *testing.T, m *Model, title string, gone *bool) *session.Instance {
	t.Helper()
	inst, err := session.NewInstance(session.InstanceOptions{Title: title, Path: t.TempDir(), Program: "aider"})
	require.NoError(t, err)
	hold(m, inst)
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			if gone != nil && *gone && strings.Contains(cmd.String(), "has-session") {
				return errors.New("can't find session")
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps(title, "aider", fakePtyFactory{t: t}, cmdExec))
	// Marked started, as a restored record whose session runs is.
	require.NoError(t, inst.EnsureRunning())
	require.Equal(t, session.Running, inst.GetStatus(), "fixture precondition")
	return inst
}

// TestTick_TheProbeRoundTrip: the tick takes the dirty set MarkOutput
// filled and hands it to one probe of the active instances. Delivered,
// the probe's result pauses the session it found gone, keeps the live
// ones, refreshes the diff of the one with output only, and ends with
// HealthChecked, the event that says the loop re-armed its tick (app's
// TestHealthTick_ProbeRoundTrip applies it).
func TestTick_TheProbeRoundTrip(t *testing.T) {
	m := NewForTest(Options{})
	gone := false
	busy := tickedInst(t, m, "busy", nil)
	idle := tickedInst(t, m, "idle", nil)
	dead := tickedInst(t, m, "dead", &gone)
	// Classic mode polls GitHub for the cwd's repository: hold that poll
	// in flight, so the probe is the tick's only job and nothing runs git
	// or gh.
	m.SetGateForTest("github", true, time.Now())
	probe := func() HealthResult {
		t.Helper()
		m.tickInst(nil)
		out := m.Drain()
		require.Len(t, out.Jobs, 1, "the probe is the tick's only job")
		r, ok := out.Jobs[0]().(HealthResult)
		require.True(t, ok, "the job is the health probe")
		return r
	}

	// A first probe caches every diff, so the next refreshes one only for
	// output (no instance is selected, so none wants a full diff).
	m.Deliver(probe())
	m.Drain()
	busyDiff, idleDiff := busy.GetDiffStats(), idle.GetDiffStats()
	require.NotNil(t, busyDiff, "fixture precondition: the first probe cached the diff")
	require.NotNil(t, idleDiff, "fixture precondition: the first probe cached the diff")

	gone = true
	m.MarkOutput(busy.Pane().TmuxSessionName())
	r := probe()
	assert.Empty(t, m.takeDirty(), "the tick took the dirty set for its probe")
	m.Deliver(r)

	assert.Equal(t, session.Paused, dead.GetStatus(), "a session the probe found gone is paused")
	assert.Equal(t, session.Running, busy.GetStatus())
	assert.Equal(t, session.Running, idle.GetStatus())
	assert.NotSame(t, busyDiff, busy.GetDiffStats(), "output refreshes the diff")
	assert.Same(t, idleDiff, idle.GetDiffStats(), "no output, no refresh")
	assert.Equal(t, []Event{
		StatusesChanged{},
		Alive{IDs: []InstanceID{m.idOf(busy), m.idOf(idle)}, Source: "tick"},
		HealthChecked{},
	}, m.Drain().Events)
}

// TestApplyLiveness_UnknownDoesNotPause is the regression guard for the
// 2026-08-21 false-dead cascade. Heavy load starved the `tmux has-session`
// probes; each timed-out probe read as death, and the health tick paused
// every running session at once — while tmux held them all alive. Because
// load hits every probe simultaneously, this failure is fleet-wide by
// construction, and each bogus pause then invited a resume that rebuilt a
// live worktree. An instance must never change state on a probe that
// never got an answer. (The TUI's half, that no client repair runs either,
// is app's TestHealthTick_UnknownLivenessRepairsNothing.)
func TestApplyLiveness_UnknownDoesNotPause(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)

	alive := m.applyLiveness(inst, tmux.LivenessUnknown, fromTick)

	assert.True(t, alive, "an inconclusive probe must leave the instance treated as running")
	assert.Equal(t, session.Running, inst.GetStatus(),
		"an instance must never be paused on a probe that got no answer")
}

// TestApplyLiveness_DeadStillPauses pins the other half: a probe that
// actually got a negative answer is still actionable evidence, so the
// pause path must keep working.
func TestApplyLiveness_DeadStillPauses(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)

	alive := m.applyLiveness(inst, tmux.LivenessDead, fromTick)

	assert.False(t, alive)
	assert.Equal(t, session.Paused, inst.GetStatus(),
		"an answered has-session failure must still pause the instance")
}

// TestApplyLiveness_AGoneSessionsPauseIsSaved: no request saves the pause
// a probe makes of an agent whose session is gone (the user exited it),
// and the daemon saves otherwise only when it stops: one killed first
// would crash-restart the agent at its next boot. A probe that changes
// nothing saves nothing.
func TestApplyLiveness_AGoneSessionsPauseIsSaved(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "w")
	m.SetWorkspacesForTest(ws)
	inst := probedRunning(t, m)
	stateFile := filepath.Join(ws.configDir(), config.StateFileName)

	for _, live := range []tmux.Liveness{tmux.LivenessAlive, tmux.LivenessUnknown} {
		require.True(t, m.applyLiveness(inst, live, fromTick))
		_, err := os.Stat(stateFile)
		require.True(t, errors.Is(err, os.ErrNotExist), "nothing changed, nothing saved (%v)", live)
	}

	require.False(t, m.applyLiveness(inst, tmux.LivenessDead, fromTick))
	records := savedRecords(t, ws.configDir())
	require.Len(t, records, 1)
	assert.Equal(t, "a", records[0].Title)
	assert.Equal(t, session.Paused, records[0].Status, "the pause is on disk at once")
}

// TestApplyLiveness_AProbeOfAnInstanceNoWorkspaceHoldsIsIgnored: a probe
// taken before its instance left its workspace (a kill, a recover's
// replacement) lands on an instance no workspace holds; a workspace-terminal
// restart there would relaunch a session no record holds.
func TestApplyLiveness_AProbeOfAnInstanceNoWorkspaceHoldsIsIgnored(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)
	require.True(t, m.workspaces[0].remove(inst))

	assert.False(t, m.applyLiveness(inst, tmux.LivenessDead, fromTick))
	assert.Equal(t, session.Running, inst.GetStatus(), "untouched: no workspace holds it")
}

// TestHealthResult_ReportsTheLiveAndRearmsTheTick: the TUI repairs the
// clients of the live ones (Alive) and arms the next tick
// (HealthChecked), whatever the probe found. An inconclusive probe is not
// reported live: it must trigger no client repair either.
func TestHealthResult_ReportsTheLiveAndRearmsTheTick(t *testing.T) {
	m := NewForTest(Options{})
	live := probedRunning(t, m)
	unknown := newInst(t, "unknown")
	hold(m, unknown)

	m.Deliver(HealthResult{Results: []ProbeResult{
		{Instance: live, TmuxLive: tmux.LivenessAlive},
		{Instance: unknown, TmuxLive: tmux.LivenessUnknown},
	}})

	assert.Equal(t, []Event{
		StatusesChanged{},
		Alive{IDs: []InstanceID{m.idOf(live)}, Source: "tick"},
		HealthChecked{},
	}, m.Drain().Events)
}

// TestHealthResult_LeavesAnInstanceAnOpTookWhileTheProbeRan: a kill
// (Deleting) or a pause or resume (Loading) confirmed while a probe was in
// flight owns the instance by the time the probe lands. Neither the
// probe's answer nor the hooks' reported status may move it: a Ready
// would reopen the busy gate to a second kill or pause, and keep a record
// whose worktree is going away persistable. A dead answer must not pause
// it under the op, and an alive one asks for no client repair.
func TestHealthResult_LeavesAnInstanceAnOpTookWhileTheProbeRan(t *testing.T) {
	for _, held := range []session.Status{session.Deleting, session.Loading} {
		t.Run(held.String(), func(t *testing.T) {
			m := NewForTest(Options{})
			inst := activeInst(t, m, "probed")
			applyHookEvents(t, inst, hooks.Event{Name: hooks.EventStop, HasTasks: true, At: time.Now()})
			require.NoError(t, inst.TransitionTo(held), "the op confirmed while the probe ran")
			target, authoritative := m.adoptClaudeStatus(inst)
			require.True(t, authoritative, "fixture precondition: the hooks reported a status")
			require.Equal(t, session.Ready, target, "fixture precondition")

			m.Deliver(HealthResult{Results: []ProbeResult{{Instance: inst, TmuxLive: tmux.LivenessAlive}}})

			assert.Equal(t, held, inst.GetStatus(), "the op owns the instance: the reported status must not move it")
			assert.Equal(t, []Event{
				StatusesChanged{},
				Alive{Source: "tick"},
				HealthChecked{},
			}, m.Drain().Events, "no client repair for an instance the op owns")

			m.Deliver(HealthResult{Results: []ProbeResult{{Instance: inst, TmuxLive: tmux.LivenessDead}}})

			assert.Equal(t, held, inst.GetStatus(), "a dead answer must not pause it under the op")
		})
	}
}

// setupWorkspaceTerminalDead builds a started, Running workspace-terminal
// instance with a mock tmux session attached, for driving repeated
// dead-tmux health results against the restart circuit breaker without
// touching a real tmux server. The mock answers as a server would:
// has-session finds the session from new-session until kill-session, so
// each Restart (a Close, then a Start) relaunches it.
func setupWorkspaceTerminalDead(t *testing.T) (*Model, *session.Instance) {
	t.Helper()
	m := NewForTest(Options{})

	inst, err := session.NewInstance(session.InstanceOptions{
		Title:               "ws-term",
		Path:                t.TempDir(),
		Program:             "broken-program",
		IsWorkspaceTerminal: true,
	})
	require.NoError(t, err)
	hold(m, inst)

	running := true
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			switch s := cmd.String(); {
			case strings.Contains(s, "has-session") && !running:
				return errors.New("no session")
			case strings.Contains(s, "new-session"):
				running = true
			case strings.Contains(s, "kill-session"):
				running = false
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps("ws-term", "broken-program", runningPtyFactory{t: t, cmdExec: cmdExec}, cmdExec))
	// Marked started, as a restored record whose session runs is: the
	// probe only probes started instances.
	require.NoError(t, inst.EnsureRunning())
	require.Equal(t, session.Running, inst.GetStatus(), "fixture precondition")

	return m, inst
}

// TestHealthResult_WorkspaceTerminalRestartLoop_TripsCircuitBreaker is
// the regression guard for the "prader-rs" incident: a workspace terminal
// whose Program was permanently broken died again on every Restart, and
// nothing ever stopped the tick loop from retrying forever at ~500ms
// cadence. After maxWorkspaceTerminalRestartFailures consecutive dead-tmux
// ticks, the instance must be marked Paused instead of restarted again.
func TestHealthResult_WorkspaceTerminalRestartLoop_TripsCircuitBreaker(t *testing.T) {
	m, inst := setupWorkspaceTerminalDead(t)

	for i := 0; i < maxWorkspaceTerminalRestartFailures-1; i++ {
		m.Deliver(HealthResult{Results: []ProbeResult{
			{Instance: inst, TmuxLive: tmux.LivenessDead},
		}})
		require.NotEqual(t, session.Paused, inst.GetStatus(),
			"must keep retrying below the failure threshold, not give up early")
	}

	m.Deliver(HealthResult{Results: []ProbeResult{
		{Instance: inst, TmuxLive: tmux.LivenessDead},
	}})
	require.Equal(t, session.Paused, inst.GetStatus(),
		"circuit breaker should trip once consecutive failures reach the threshold")
}

// TestHealthResult_WorkspaceTerminalRestartFailures_ResetOnRecovery
// guards against a slower failure mode: if the counter never reset on a
// healthy tick, an instance that flakes occasionally over a long uptime
// would eventually trip the breaker from unrelated, non-consecutive misses.
func TestHealthResult_WorkspaceTerminalRestartFailures_ResetOnRecovery(t *testing.T) {
	m, inst := setupWorkspaceTerminalDead(t)

	m.Deliver(HealthResult{Results: []ProbeResult{
		{Instance: inst, TmuxLive: tmux.LivenessDead},
	}})
	require.Equal(t, 1, inst.RestartFailureCountForTest())

	m.Deliver(HealthResult{Results: []ProbeResult{
		{Instance: inst, TmuxLive: tmux.LivenessAlive},
	}})
	require.Equal(t, 0, inst.RestartFailureCountForTest(),
		"a healthy tick must reset the consecutive-failure counter")
}

// TestHealthResult_ARestartedWorkspaceTerminalGetsAFreshClient: the
// relaunched session replaced the one any client watched, so the TUI
// replaces that client (SessionLaunched).
func TestHealthResult_ARestartedWorkspaceTerminalGetsAFreshClient(t *testing.T) {
	m := NewForTest(Options{})
	inst, err := session.NewInstance(session.InstanceOptions{
		Title:               "ws-restart",
		Path:                t.TempDir(),
		Program:             "sh",
		IsWorkspaceTerminal: true,
	})
	require.NoError(t, err)
	hold(m, inst)
	// The session is gone until a new-session relaunches it.
	running := false
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			switch s := cmd.String(); {
			case strings.Contains(s, "has-session") && !running:
				return errors.New("no session")
			case strings.Contains(s, "new-session"):
				running = true
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps("ws-restart", "sh", runningPtyFactory{t: t, cmdExec: cmdExec}, cmdExec))
	// Marked started, as a restored record whose session ran is: the
	// probe only probes started instances.
	require.NoError(t, inst.EnsureRunning())
	require.Equal(t, session.Running, inst.GetStatus(), "fixture precondition")

	m.Deliver(HealthResult{Results: []ProbeResult{{Instance: inst, TmuxLive: tmux.LivenessDead}}})

	assert.Contains(t, m.Drain().Events, SessionLaunched{ID: m.idOf(inst)})
}

func TestDeadVerified_ALiveSessionIsReportedForRepair(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)

	job := m.verifyDeadInst(inst)
	verified, ok := job().(DeadVerified)
	require.True(t, ok)
	require.Equal(t, tmux.LivenessAlive, verified.TmuxLive)
	m.Deliver(verified)

	assert.Equal(t, session.Running, inst.GetStatus(), "a live session is not paused by a dead client")
	assert.Equal(t, []Event{
		StatusesChanged{},
		Alive{IDs: []InstanceID{m.idOf(inst)}, Source: "dead_event"},
		InstancesChanged{},
	}, m.Drain().Events)
}

func TestMarkOutputFeedsTheNextProbesDirtySet(t *testing.T) {
	m := NewForTest(Options{})
	m.MarkOutput("loom_a")

	assert.Equal(t, map[string]bool{"loom_a": true}, m.takeDirty())
	assert.Empty(t, m.takeDirty(), "each tick window starts clean")
}

// TestDeadVerified_AnInconclusiveProbeAsksForNoRepair: like the tick's, a
// Dead event's probe that got no answer leaves the instance alone and
// reports nothing live.
func TestDeadVerified_AnInconclusiveProbeAsksForNoRepair(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)

	m.Deliver(DeadVerified{Instance: inst, TmuxLive: tmux.LivenessUnknown})

	assert.Equal(t, session.Running, inst.GetStatus())
	assert.Equal(t, []Event{StatusesChanged{}, InstancesChanged{}}, m.Drain().Events)
}

// Several clients select a row each: the probe refreshes the full diff of
// every selected instance a loaded workspace holds, not only the last one
// named.
func TestTick_EverySelectedInstanceIsProbedInFull(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	a, b := newInst(t, "a"), newInst(t, "b")
	ws.add(a)
	ws.add(b)
	m.SetWorkspacesForTest(ws)

	m.SetSelection([]InstanceID{m.idOf(a), 99, m.idOf(b)})
	assert.Equal(t, []*session.Instance{a, b}, m.selectedInstances(), "an unknown ID is skipped")

	m.SetSelected(m.idOf(b))
	assert.Equal(t, []*session.Instance{b}, m.selectedInstances(), "SetSelected names one")
	m.SetSelected(0)
	assert.Empty(t, m.selectedInstances(), "0 selects none")
}

// The tick's probe gives every selected instance (SetSelection, a row per
// client) its full diff: each one's cached counts, recorded without
// content, are upgraded, not only the first named.
func TestTick_GivesEverySelectedInstanceItsFullDiff(t *testing.T) {
	m := NewForTest(Options{})
	a, b := startedInst(t, "a", "aider"), startedInst(t, "b", "aider")
	hold(m, a, b)
	m.SetGateForTest("github", true, time.Now()) // no poll: the probe is the only job
	for _, inst := range []*session.Instance{a, b} {
		wt, err := inst.GetGitWorktree()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(wt.GetWorktreePath(), "f.txt"), []byte("changed\n"), 0o644))
		require.NoError(t, inst.UpdateDiffStatsShort())
		require.NotZero(t, inst.GetDiffStats().Added, "fixture: a change")
		require.Empty(t, inst.GetDiffStats().Content, "fixture: counts only, as an unselected row caches")
	}
	m.SetSelection([]InstanceID{m.idOf(a), m.idOf(b)})

	m.Tick()
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the probe")
	m.Deliver(out.Jobs[0]())

	assert.NotEmpty(t, a.GetDiffStats().Content, "the first selected gets its full diff")
	assert.NotEmpty(t, b.GetDiffStats().Content, "and so does every other one")
}

// An unopened workspace's terminal is dormant, but its agents are not: they
// are live sessions, crash-restarted at boot, and the tick probes them like
// any other (a dead one is paused).
func TestTick_AnUnopenedWorkspacesAgentsAreProbed(t *testing.T) {
	m := NewForTest(Options{})
	agent := tickedInst(t, m, "agent", nil)
	m.workspaces[0].opened = false

	m.Tick()
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the probe")
	r, ok := out.Jobs[0]().(HealthResult)
	require.True(t, ok)

	var probed []*session.Instance
	for _, p := range r.Results {
		probed = append(probed, p.Instance)
	}
	assert.Contains(t, probed, agent)
}

// TestTick_ReadsTheBranchTip: the tick reads a running session's branch tip
// on every probe, a paused one's once after the pause cleared it, and the
// view carries what was read.
func TestTick_ReadsTheBranchTip(t *testing.T) {
	m := NewForTest(Options{})
	m.SetGateForTest("github", true, time.Now())
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "work")
	git("commit", "--allow-empty", "-qm", "one")
	first := git("rev-parse", "HEAD")
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: "a", Path: repo, Status: session.Paused, Program: "aider",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: repo, SessionName: "a", BranchName: "work", BaseCommitSHA: first},
	}, t.TempDir())
	require.NoError(t, err)
	hold(m, inst)
	tick := func() {
		t.Helper()
		m.tickInst(nil)
		out := m.Drain()
		require.NotEmpty(t, out.Jobs)
		// The probe is queued first; a running session's other jobs (the
		// worktree's) are not run.
		r, ok := out.Jobs[0]().(HealthResult)
		require.True(t, ok, "the first job is the health probe")
		m.Deliver(r)
		m.Drain()
	}
	head := func() string {
		t.Helper()
		v, ok := m.View(m.idOf(inst))
		require.True(t, ok)
		return v.Head
	}

	assert.Empty(t, head(), "a session loaded paused has no tip until the tick reads it")
	tick()
	assert.Equal(t, first, head(), "the tick reads a paused session's tip")
	git("commit", "--allow-empty", "-qm", "by hand")
	tick()
	assert.Equal(t, first, head(), "a paused session's tip is read once")

	require.NoError(t, inst.TransitionTo(session.Running))
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps("a", "aider", fakePtyFactory{t: t}, aliveExec()))
	tick()
	second := git("rev-parse", "HEAD")
	assert.Equal(t, second, head(), "a running session's tip is read on every tick")
	git("commit", "--allow-empty", "-qm", "two")
	tick()
	third := git("rev-parse", "HEAD")
	assert.Equal(t, third, head())

	require.NoError(t, inst.TransitionTo(session.Paused))
	assert.Empty(t, head(), "a pause clears the tip: the agent's last commits may postdate the read")
	tick()
	assert.Equal(t, third, head(), "and the next tick reads it again")
}
