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
