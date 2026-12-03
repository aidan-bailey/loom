package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetArchiveHealth empties session's archive tracker for this test and
// again when it ends.
func resetArchiveHealth(t *testing.T) {
	t.Helper()
	session.ResetArchiveHealthForTest()
	t.Cleanup(session.ResetArchiveHealthForTest)
}

func TestArchiveHealth_FollowsTheTrackerOnTheTick(t *testing.T) {
	resetArchiveHealth(t)
	m := NewForTest(Options{})
	before := time.Now()
	session.RecordArchiveFailureForTest("/run/media/u/Expansion/Loom", "the archive dir /run/media/u/Expansion/Loom does not exist (is its drive mounted?)")

	m.Tick()

	got := m.ArchiveHealth()
	assert.Equal(t, 1, got.Failing)
	assert.Equal(t, "/run/media/u/Expansion/Loom", got.Dir)
	assert.Contains(t, got.Err, "does not exist")
	assert.False(t, got.Since.Before(before), "since the failure")
	assert.Equal(t, got, m.modelView().Archive, "the published view carries it")

	session.ResetArchiveHealthForTest()
	m.Tick()

	assert.Equal(t, ArchiveView{}, m.ArchiveHealth(), "a cleared tracker is healthy")
}

func TestArchiveProbe_RunsOnlyWhileFailingAndAtMostOncePerInterval(t *testing.T) {
	resetArchiveHealth(t)
	m := NewForTest(Options{})

	assert.False(t, m.maybeArchiveProbe(), "nothing to probe while healthy")
	m.Drain()

	session.RecordArchiveFailureForTest("/gone", "gone")
	assert.True(t, m.maybeArchiveProbe(), "a failing base is probed")
	require.Len(t, m.Drain().Jobs, 1)
	m.Deliver(gatedResult{kind: gateArchiveProbe})

	assert.False(t, m.maybeArchiveProbe(), "not again within the interval")
	m.gate(gateArchiveProbe).last = time.Now().Add(-archiveProbeInterval)
	assert.True(t, m.maybeArchiveProbe(), "again once the interval has passed")
}

func TestArchiveProbe_AFailingProbeRequestsNoSweep(t *testing.T) {
	resetArchiveHealth(t)
	m := NewForTest(Options{})
	m.SetWorkspacesForTest(NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "a", ConfigDir: t.TempDir()}}))
	session.RecordArchiveFailureForTest("/gone", "gone")
	m.Tick()
	require.Equal(t, 1, m.ArchiveHealth().Failing)

	m.Deliver(gatedResult{kind: gateArchiveProbe, result: archiveProbeResult{}})

	assert.Empty(t, m.claudeTmpPending)
	assert.Equal(t, 1, m.ArchiveHealth().Failing, "still failing")
}

func TestArchiveProbe_APassingProbeClearsAndSweepsEveryWorkspace(t *testing.T) {
	resetArchiveHealth(t)
	m := NewForTest(Options{})
	cfgA, cfgB := t.TempDir(), t.TempDir()
	m.SetWorkspacesForTest(
		NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "a", ConfigDir: cfgA}}),
		NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "b", ConfigDir: cfgB}}),
	)
	session.RecordArchiveFailureForTest("/gone", "gone")
	m.Tick()
	require.Equal(t, 1, m.ArchiveHealth().Failing)
	session.ResetArchiveHealthForTest() // what a passing ProbeArchive does

	m.Deliver(gatedResult{kind: gateArchiveProbe, result: archiveProbeResult{passed: []string{"/gone"}}})

	assert.Equal(t, 0, m.ArchiveHealth().Failing)
	assert.Contains(t, m.claudeTmpPending, cfgA)
	assert.Contains(t, m.claudeTmpPending, cfgB)
}

func TestArchiveHealth_AFailureAfterAPassingProbeRaisesItAgain(t *testing.T) {
	resetArchiveHealth(t)
	m := NewForTest(Options{})
	m.Deliver(gatedResult{kind: gateArchiveProbe, result: archiveProbeResult{passed: []string{"/gone"}}})
	require.Equal(t, 0, m.ArchiveHealth().Failing)

	session.RecordArchiveFailureForTest("/gone", "disk full")
	m.Tick()

	assert.Equal(t, 1, m.ArchiveHealth().Failing)
	assert.Equal(t, "disk full", m.ArchiveHealth().Err)
}

func TestArchiveProbeJob_ProbesEachBase(t *testing.T) {
	resetArchiveHealth(t)
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	ok := t.TempDir()
	session.RecordArchiveFailureForTest(ok, "was gone")

	r := archiveProbeJob([]string{ok, "/proc/loom-no-such-dir/base"})()

	assert.Equal(t, archiveProbeResult{passed: []string{ok}}, r)
}
