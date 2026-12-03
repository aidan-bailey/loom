package core

import (
	"path/filepath"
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

// TestArchiveProbe_APassingProbeSweepsEveryWorkspaceAndTheSweepClearsIt:
// the probe proves the dir takes a write; the sweep it requests proves the
// archive does, so only that sweep, finishing with no failure, clears it.
func TestArchiveProbe_APassingProbeSweepsEveryWorkspaceAndTheSweepClearsIt(t *testing.T) {
	resetArchiveHealth(t)
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	m := NewForTest(Options{})
	cfgA, cfgB := t.TempDir(), t.TempDir()
	m.SetWorkspacesForTest(
		NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "a", ConfigDir: cfgA}}),
		NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "b", ConfigDir: cfgB}}),
	)
	session.RecordArchiveFailureForTest(filepath.Join(cfgA, "archive"), "gone")
	m.refreshArchiveHealth() // the tick's read, without its dispatches
	require.Equal(t, 1, m.ArchiveHealth().Failing)

	require.True(t, m.maybeArchiveProbe())
	probe := m.Drain().Jobs
	require.Len(t, probe, 1)
	m.Deliver(probe[0]())

	assert.Contains(t, m.claudeTmpPending, cfgA)
	assert.Contains(t, m.claudeTmpPending, cfgB)
	assert.Equal(t, 1, m.ArchiveHealth().Failing, "the warning stays until the sweep has run")

	require.True(t, m.maybeClaudeTmpSweep())
	sweep := m.Drain().Jobs
	require.Len(t, sweep, 1)
	m.Deliver(sweep[0]())
	m.Tick()

	assert.Equal(t, 0, m.ArchiveHealth().Failing)
}

// TestArchiveHealth_ASweepFailingAfterAPassingProbeKeepsTheWarning: a dir
// that takes the probe's write while the archive's fail (a subfolder it
// can't write, a full disk with nothing left to retry being the other way
// round) stays warned of, with the stretch's start kept.
func TestArchiveHealth_ASweepFailingAfterAPassingProbeKeepsTheWarning(t *testing.T) {
	resetArchiveHealth(t)
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	m := NewForTest(Options{})
	cfg := t.TempDir()
	m.SetWorkspacesForTest(NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "a", ConfigDir: cfg}}))
	base := filepath.Join(cfg, "archive")
	session.RecordArchiveFailureForTest(base, "gone")
	m.refreshArchiveHealth()
	since := m.ArchiveHealth().Since
	require.True(t, m.maybeArchiveProbe())
	m.Deliver(m.Drain().Jobs[0]())
	require.True(t, m.maybeClaudeTmpSweep())
	sweep := m.Drain().Jobs[0]

	session.RecordArchiveFailureForTest(base, "write x.zip.partial: permission denied") // the sweep's own write
	m.Deliver(sweep())
	m.Tick()

	got := m.ArchiveHealth()
	assert.Equal(t, 1, got.Failing)
	assert.Equal(t, "write x.zip.partial: permission denied", got.Err)
	assert.Equal(t, since, got.Since, "the same stretch")
}

func TestArchiveProbeJob_ProbesEachServedBase(t *testing.T) {
	resetArchiveHealth(t)
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	ok := t.TempDir()
	bad := "/proc/loom-no-such-dir"
	session.RecordArchiveFailureForTest(filepath.Join(ok, "archive"), "was gone")
	session.RecordArchiveFailureForTest(filepath.Join(bad, "archive"), "gone")

	r := archiveProbeJob([]string{ok, bad})()

	assert.Equal(t, archiveProbeResult{passed: []string{filepath.Join(ok, "archive")}}, r)
}
