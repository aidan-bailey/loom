package core

import (
	"testing"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// launchRecorder is a MemorySync that records the launch requests it is
// asked for and syncs nothing.
type launchRecorder struct{ reqs []memsync.LaunchRequest }

func (r *launchRecorder) Launch(req memsync.LaunchRequest) memsync.LaunchResult {
	r.reqs = append(r.reqs, req)
	return memsync.LaunchResult{}
}

func (r *launchRecorder) Hookless(memsync.LaunchRequest, string) {}

// realClaudeInst builds an unstarted Claude instance over a real repository
// (fakeClaude runs on the test's private tmux server), added to ws.
func realClaudeInst(t *testing.T, title string, ws *Workspace) *session.Instance {
	t.Helper()
	inst, err := session.NewInstance(session.InstanceOptions{
		Title: title, Path: gitRepo(t), Program: fakeClaude(t), ConfigDir: ws.ctx.ConfigDir,
	})
	require.NoError(t, err)
	ws.add(inst)
	return inst
}

// A start runs as a job, so its launch may wait for the memory load: its
// request carries memsync.LaunchWait. Every other launch (the loop's
// restarts) asks without waiting.
func TestStartInst_WaitsForTheMemoryLoad(t *testing.T) {
	isolateTmux(t)
	rec := &launchRecorder{}
	session.SetMemorySync(rec)
	t.Cleanup(func() { session.SetMemorySync(nil) })
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst := realClaudeInst(t, "starts", ws)
	killSessionAtEnd(t, "starts")

	res, ok := m.startInst(inst, ws)().(StartResult)

	require.True(t, ok)
	require.NoError(t, res.Err)
	require.Len(t, rec.reqs, 1)
	assert.Equal(t, memsync.LaunchWait, rec.reqs[0].Wait)
	assert.Equal(t, inst.Title, rec.reqs[0].Title)
}

func TestResume_WaitsForTheMemoryLoad(t *testing.T) {
	isolateTmux(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst := realClaudeInst(t, "resumes", ws)
	killSessionAtEnd(t, "resumes")
	require.NoError(t, m.startInst(inst, ws)().(StartResult).Err)
	_, ok := m.pauseInst(ws, inst)().(PauseResult)
	require.True(t, ok)
	require.Equal(t, session.Paused, inst.GetStatus())

	rec := &launchRecorder{}
	session.SetMemorySync(rec)
	t.Cleanup(func() { session.SetMemorySync(nil) })
	require.NoError(t, inst.TransitionTo(session.Loading))
	res := m.resumeIfLoadingInst(ws, inst)()

	_, ok = res.(ResumeResult)
	require.True(t, ok, "the resume succeeded: %#v", res)
	require.Len(t, rec.reqs, 1)
	assert.Equal(t, memsync.LaunchWait, rec.reqs[0].Wait)
}

// The wait is for the launch the job makes. A resume that reattaches to its
// live session launches nothing, so it must not leave the wait for the
// instance's next launch, which the loop may make (a crash restart, a
// Restart) and which must never block it.
func TestResume_AReattachLeavesNoWaitForTheNextLaunch(t *testing.T) {
	isolateTmux(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst := realClaudeInst(t, "reattaches", ws)
	killSessionAtEnd(t, "reattaches")
	require.NoError(t, m.startInst(inst, ws)().(StartResult).Err)
	// The agent's session lives on while the record says Paused.
	require.NoError(t, inst.TransitionTo(session.Paused))
	require.NoError(t, inst.TransitionTo(session.Loading))
	rec := &launchRecorder{}
	session.SetMemorySync(rec)
	t.Cleanup(func() { session.SetMemorySync(nil) })
	launches := inst.Launches()

	res := m.resumeIfLoadingInst(ws, inst)()

	_, ok := res.(ResumeResult)
	require.True(t, ok, "the resume succeeded: %#v", res)
	require.Equal(t, launches, inst.Launches(), "fixture: the resume reattached, launching nothing")
	require.Empty(t, rec.reqs)

	// The loop's crash restart; it asks the syncer while composing its
	// launch, whether or not tmux then takes it.
	_ = inst.CrashRestart()

	require.NotEmpty(t, rec.reqs, "the crash restart composed a launch")
	for _, req := range rec.reqs {
		assert.Zero(t, req.Wait, "a launch off the job must not wait")
	}
}

// A start that launches nothing (the instance already runs) leaves no wait
// either.
func TestStartInst_ALaunchlessStartLeavesNoWaitForTheNextLaunch(t *testing.T) {
	isolateTmux(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst := realClaudeInst(t, "twice", ws)
	killSessionAtEnd(t, "twice")
	require.NoError(t, m.startInst(inst, ws)().(StartResult).Err)
	rec := &launchRecorder{}
	session.SetMemorySync(rec)
	t.Cleanup(func() { session.SetMemorySync(nil) })
	launches := inst.Launches()

	_ = m.startInst(inst, ws)()
	require.Equal(t, launches, inst.Launches(), "fixture: the second start launched nothing")
	_ = inst.CrashRestart()

	require.NotEmpty(t, rec.reqs)
	for _, req := range rec.reqs {
		assert.Zero(t, req.Wait)
	}
}
