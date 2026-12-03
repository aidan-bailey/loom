package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session/claudetmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetArchiveHealth empties the process-wide tracker for this test and
// again when it ends, so no other test's failures leak in or out.
func resetArchiveHealth(t *testing.T) {
	t.Helper()
	clearArchiveHealth()
	t.Cleanup(clearArchiveHealth)
}

// chatSource is a Claude project dir holding one transcript.
func chatSource(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "-tb-repo--loom-worktrees-u-chat_18be000000000001")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, "s1.jsonl"), []byte("turn\n"), 0o600))
	return src
}

// tempSource is a Claude temp dir holding one scratchpad file.
func tempSource(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "-tb-repo--loom-worktrees-u-tmp_18be000000000001")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "s1", "scratchpad"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, "s1", "scratchpad", "a.md"), []byte("plan"), 0o600))
	return src
}

func TestArchiveRoot_AMissingRootIsNeverCreated(t *testing.T) {
	resetArchiveHealth(t)
	root := filepath.Join(t.TempDir(), "Expansion", "Loom")
	setGlobalArchiveDir(t, root)
	cfg := filepath.Join(t.TempDir(), ".loom")

	_, err := archiveClaudeChat(cfg, chatSource(t), "", "pause")

	require.Error(t, err)
	assert.True(t, claudetmp.IsDestination(err))
	assert.EqualError(t, err, "the archive dir "+configuredArchiveRoot()+" does not exist (is its drive mounted?)")
	assert.NoDirExists(t, root, "the root is never created")

	err = archiveClaudeTempDir(cfg, tempSource(t), "", "pause")

	require.Error(t, err)
	assert.True(t, claudetmp.IsDestination(err))
	assert.NoDirExists(t, root)
}

func TestArchiveRoot_AFileIsUnavailable(t *testing.T) {
	resetArchiveHealth(t)
	root := filepath.Join(t.TempDir(), "Loom")
	require.NoError(t, os.WriteFile(root, []byte("not a folder"), 0o600))
	setGlobalArchiveDir(t, root)
	cfg := filepath.Join(t.TempDir(), ".loom")

	_, err := archiveClaudeChat(cfg, chatSource(t), "", "pause")

	require.Error(t, err)
	assert.True(t, claudetmp.IsDestination(err))
	assert.Contains(t, err.Error(), configuredArchiveRoot())

	err = archiveClaudeTempDir(cfg, tempSource(t), "", "pause")

	require.Error(t, err)
	assert.True(t, claudetmp.IsDestination(err))
	fi, err := os.Stat(root)
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular(), "nothing was created in its place")
}

func TestArchiveRoot_NoRootCreatesTheDefaults(t *testing.T) {
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	cfg := filepath.Join(t.TempDir(), ".loom")

	wrote, err := archiveClaudeChat(cfg, chatSource(t), "", "pause")

	require.NoError(t, err)
	assert.True(t, wrote)
	assert.DirExists(t, filepath.Join(cfg, "archive", "chats"))
}

func TestArchiveHealth_TracksByBase(t *testing.T) {
	resetArchiveHealth(t)
	root := filepath.Join(t.TempDir(), "Loom")
	setGlobalArchiveDir(t, root)
	cfg := filepath.Join(t.TempDir(), ".loom")

	_, _ = archiveClaudeChat(cfg, chatSource(t), "", "pause")
	_ = archiveClaudeTempDir(cfg, tempSource(t), "", "pause")

	got := ArchiveFailures()
	require.Len(t, got, 1, "chats and scratchpads under one root are one failure")
	assert.Equal(t, configuredArchiveRoot(), got[0].Base)
	assert.Equal(t, 2, got[0].Failures)
	assert.Contains(t, got[0].Err, "does not exist")
	assert.False(t, got[0].Since.IsZero())

	require.NoError(t, os.MkdirAll(root, 0o700))
	_, err := archiveClaudeChat(cfg, chatSource(t), "", "pause")
	require.NoError(t, err)

	assert.Empty(t, ArchiveFailures(), "a success under the base clears it")
}

func TestArchiveHealth_ASourceFailureRaisesNothing(t *testing.T) {
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	cfg := filepath.Join(t.TempDir(), ".loom")

	_, err := archiveClaudeChat(cfg, filepath.Join(t.TempDir(), "missing"), "", "pause")

	require.Error(t, err)
	assert.Empty(t, ArchiveFailures())
}

func TestArchiveHealth_LogsWarnOncePerStretch(t *testing.T) {
	resetArchiveHealth(t)
	dest := claudetmp.DestinationError(errors.New("gone"))

	assert.True(t, recordArchive("/b", dest), "the first failure starts a stretch")
	assert.False(t, recordArchive("/b", dest))
	assert.False(t, recordArchive("/b", errors.New("source")), "a source failure is not tracked")
	assert.False(t, recordArchive("/b", nil))
	assert.True(t, recordArchive("/b", dest), "a failure after a success starts a new stretch")
	assert.True(t, recordArchive("/c", dest), "each base has its own stretch")
	assert.Len(t, ArchiveFailures(), 2)
}

func TestArchiveFailures_OldestFirstAndACopy(t *testing.T) {
	resetArchiveHealth(t)
	dest := claudetmp.DestinationError(errors.New("gone"))
	recordArchive("/z", dest)
	recordArchive("/a", dest)

	got := ArchiveFailures()
	require.Len(t, got, 2)
	assert.Equal(t, "/z", got[0].Base, "the oldest failure first")
	got[0].Err = "edited"
	assert.Equal(t, "gone", ArchiveFailures()[0].Err, "the answer is a copy")
}

// probeOne probes base through ProbeArchives, as core's job does, with
// cfg the one served workspace's config dir; it reports whether base passed.
func probeOne(cfg, base string) bool {
	for _, p := range ProbeArchives([]string{cfg}) {
		if p == base {
			return true
		}
	}
	return false
}

func TestProbeArchives_ARootIsNeverCreatedAndAPassAwaitsTheSweep(t *testing.T) {
	resetArchiveHealth(t)
	root := filepath.Join(t.TempDir(), "Loom")
	setGlobalArchiveDir(t, root)
	cfg := filepath.Join(t.TempDir(), ".loom")
	base := configuredArchiveRoot()
	recordArchive(base, claudetmp.DestinationError(errors.New("gone")))
	since := ArchiveFailures()[0].Since

	assert.False(t, probeOne(cfg, base))
	assert.Len(t, ArchiveFailures(), 1, "a failing probe keeps the entry")
	assert.NoDirExists(t, root, "the probe never creates the root")

	require.NoError(t, os.MkdirAll(root, 0o700))
	assert.True(t, probeOne(cfg, base))
	require.Len(t, ArchiveFailures(), 1, "a pass alone clears nothing: the sweep it requests decides")
	assert.Equal(t, since, ArchiveFailures()[0].Since)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries, "no probe file is left behind")

	SettleArchiveProbes(time.Now())
	assert.Empty(t, ArchiveFailures(), "a sweep begun after the pass, with no failure, clears it")
}

// TestSettleArchiveProbes_AFailureAfterThePassKeepsTheWarningAndItsSince:
// a probe can pass where the archive's own writes still fail (a subfolder
// it can't write, a damaged previous zip), so the sweep's failure keeps the
// stretch going, since when it began, instead of clearing and restarting it.
func TestSettleArchiveProbes_AFailureAfterThePassKeepsTheWarningAndItsSince(t *testing.T) {
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	cfg := filepath.Join(t.TempDir(), ".loom")
	base := archiveBase(cfg)
	recordArchive(base, claudetmp.DestinationError(errors.New("gone")))
	since := ArchiveFailures()[0].Since
	require.True(t, probeOne(cfg, base))
	started := time.Now()

	recordArchive(base, claudetmp.DestinationError(errors.New("write x.zip.partial: permission denied")))
	SettleArchiveProbes(started)

	got := ArchiveFailures()
	require.Len(t, got, 1, "still failing")
	assert.Equal(t, since, got[0].Since, "the same stretch")
	assert.Equal(t, "write x.zip.partial: permission denied", got[0].Err)

	SettleArchiveProbes(time.Now())
	assert.Len(t, ArchiveFailures(), 1, "a failure voids the pass: only the next passing probe can clear it")
}

func TestSettleArchiveProbes_ASweepBegunBeforeThePassClearsNothing(t *testing.T) {
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	cfg := filepath.Join(t.TempDir(), ".loom")
	base := archiveBase(cfg)
	recordArchive(base, claudetmp.DestinationError(errors.New("gone")))
	started := time.Now().Add(-time.Second)
	require.True(t, probeOne(cfg, base))

	SettleArchiveProbes(started)

	assert.Len(t, ArchiveFailures(), 1)
}

// TestProbeArchives_ForgetsABaseNoWorkspaceArchivesUnder: once the root is
// changed or unset, or a workspace leaves, nothing archives under its old
// base again, so it is forgotten rather than warned of for good, and never
// created by a probe.
func TestProbeArchives_ForgetsABaseNoWorkspaceArchivesUnder(t *testing.T) {
	resetArchiveHealth(t)
	oldRoot := filepath.Join(t.TempDir(), "Expansion", "Loom")
	setGlobalArchiveDir(t, oldRoot)
	cfg := filepath.Join(t.TempDir(), ".loom")
	gone := filepath.Join(t.TempDir(), ".loom")
	recordArchive(configuredArchiveRoot(), claudetmp.DestinationError(errors.New("gone")))

	setGlobalArchiveDir(t, "") // the user unset claude_tmp_archive_dir
	recordArchive(archiveBase(gone), claudetmp.DestinationError(errors.New("gone")))
	recordArchive(archiveBase(cfg), claudetmp.DestinationError(errors.New("gone")))

	passed := ProbeArchives([]string{cfg})

	assert.Equal(t, []string{archiveBase(cfg)}, passed)
	require.Len(t, ArchiveFailures(), 1, "only the served workspace's own base is left")
	assert.Equal(t, archiveBase(cfg), ArchiveFailures()[0].Base)
	assert.NoDirExists(t, oldRoot, "the old root is never created")
	assert.NoDirExists(t, archiveBase(gone), "nor a departed workspace's base")
	assert.DirExists(t, archiveBase(cfg), "a served workspace's default base is")

	setGlobalArchiveDir(t, t.TempDir()) // a root configured now
	ProbeArchives([]string{cfg})
	assert.Empty(t, ArchiveFailures(), "the workspace's own base is no longer archived under")
}

// TestArchiveClaudeChat_AnUnchangedSnapshotClearsNothing: a snapshot that
// writes nothing (the zip is current) proves nothing about the archive
// dir, which can be readable and not writable (a drive remounted
// read-only).
func TestArchiveClaudeChat_AnUnchangedSnapshotClearsNothing(t *testing.T) {
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	cfg := filepath.Join(t.TempDir(), ".loom")
	src := chatSource(t)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(src, "s1.jsonl"), old, old))
	require.NoError(t, os.Chtimes(src, old, old))
	wrote, err := archiveClaudeChat(cfg, src, "", "pause")
	require.NoError(t, err)
	require.True(t, wrote)
	recordArchive(archiveBase(cfg), claudetmp.DestinationError(errors.New("read-only file system")))

	wrote, err = archiveClaudeChat(cfg, src, "", "sweep")

	require.NoError(t, err)
	require.False(t, wrote, "nothing changed")
	assert.Len(t, ArchiveFailures(), 1, "still failing")
}

func TestArchiveBase(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), ".loom")
	setGlobalArchiveDir(t, "")
	assert.Equal(t, filepath.Join(cfg, "archive"), archiveBase(cfg))

	root := t.TempDir()
	setGlobalArchiveDir(t, root)
	assert.Equal(t, configuredArchiveRoot(), archiveBase(cfg))
}

// TestSweepClaudeTemp_RetriesADestinationFailure: a dir that failed only
// because the archive dir was unavailable is tried again by the next sweep,
// so a remounted drive catches it up without a restart.
func TestSweepClaudeTemp_RetriesADestinationFailure(t *testing.T) {
	resetArchiveHealth(t)
	noQuietPeriod(t)
	root := claudeRoot(t)
	archiveRoot := filepath.Join(t.TempDir(), "Loom")
	setGlobalArchiveDir(t, archiveRoot)
	cfg, wtDir := sweepWorkspace(t, t.TempDir(), "repo")
	gone := claudeTempDir(t, root, filepath.Join(wtDir, "gone_18be000000000001"))
	t.Cleanup(func() { sweepFailedDirs.Delete(gone) })

	assert.Zero(t, SweepClaudeTemp(cfg, nil, nil))
	assert.DirExists(t, gone)

	require.NoError(t, os.MkdirAll(archiveRoot, 0o700))
	assert.Equal(t, 1, SweepClaudeTemp(cfg, nil, nil), "the second sweep in the same process archives it")
	assert.NoDirExists(t, gone)
}
