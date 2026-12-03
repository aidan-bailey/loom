package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session/claudetmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportOutage configures a claude_tmp_archive_dir that does not exist,
// as an unmounted drive leaves it, and returns the root to create later.
func exportOutage(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Expansion", "Loom")
	setGlobalArchiveDir(t, root)
	return root
}

func TestExportChat_FallsBackWhenTheArchiveIsUnavailable(t *testing.T) {
	resetArchiveHealth(t)
	exportOutage(t)
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	src := filepath.Dir(withChat(t, inst, projects))

	got, err := inst.ExportChat()

	require.NoError(t, err)
	assert.Equal(t, chatExportPath(inst.ConfigDir, src), got.Path)
	assert.Equal(t, filepath.Join(inst.ConfigDir, "archive", "exports"), filepath.Dir(got.Path))
	assert.Equal(t, filepath.Base(got.Path), got.Name)
	assert.Contains(t, got.ArchiveErr, "does not exist (is its drive mounted?)")
	fi, err := os.Stat(got.Path)
	require.NoError(t, err)
	assert.Equal(t, fi.Size(), got.Bytes)
	m := manifestOf(t, got.Path)
	assert.Equal(t, "export-fallback", m.Reason)
	assert.Equal(t, got.ArchiveErr, m.ArchiveError)
	assert.Subset(t, zipNames(t, got.Path), []string{chatID + ".jsonl", chatID + "/subagents/agent-1.jsonl"}, "the chats themselves")

	failures := ArchiveFailures()
	require.Len(t, failures, 1, "the fallback's write is never tracked")
	assert.Equal(t, 1, failures[0].Failures)
}

func TestExportChat_ASecondFallbackWithNothingChangedWritesNothing(t *testing.T) {
	resetArchiveHealth(t)
	exportOutage(t)
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	withChat(t, inst, projects)
	first, err := inst.ExportChat()
	require.NoError(t, err)
	before, err := os.Stat(first.Path)
	require.NoError(t, err)

	again, err := inst.ExportChat()

	require.NoError(t, err)
	assert.Equal(t, first.Path, again.Path)
	after, err := os.Stat(again.Path)
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(), "no new fallback zip")
}

func TestExportChat_ASourceFailureIsStillRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	resetArchiveHealth(t)
	setGlobalArchiveDir(t, "")
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	src := filepath.Dir(withChat(t, inst, projects))
	locked := filepath.Join(src, "locked.jsonl")
	require.NoError(t, os.WriteFile(locked, []byte("x"), 0o000))

	_, err := inst.ExportChat()

	require.Error(t, err)
	assert.NoFileExists(t, chatExportPath(inst.ConfigDir, src), "no fallback for the source's failure")
}

func TestExportChat_BothFailingNamesBoth(t *testing.T) {
	resetArchiveHealth(t)
	exportOutage(t)
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	withChat(t, inst, projects)
	require.NoError(t, os.MkdirAll(inst.ConfigDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(inst.ConfigDir, "archive"), []byte("in the way"), 0o600))

	_, err := inst.ExportChat()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist (is its drive mounted?)", "the archive's error")
	assert.Contains(t, err.Error(), "the fallback failed too: create the archive dir", "and the fallback's")
}

func TestExportChat_ARealExportAfterAnOutageDropsTheFallback(t *testing.T) {
	resetArchiveHealth(t)
	root := exportOutage(t)
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	src := filepath.Dir(withChat(t, inst, projects))
	fallback, err := inst.ExportChat()
	require.NoError(t, err)
	require.FileExists(t, fallback.Path)

	require.NoError(t, os.MkdirAll(root, 0o700))
	got, err := inst.ExportChat()

	require.NoError(t, err)
	assert.Empty(t, got.ArchiveErr)
	assert.Equal(t, chatArchivePath(inst.ConfigDir, src), got.Path)
	assert.NoFileExists(t, fallback.Path, "the real archive holds everything the fallback did")
	assert.Empty(t, ArchiveFailures())
}

func TestArchiveClaudeChat_KeepsAFallbackHoldingAnEntryTheArchiveLacks(t *testing.T) {
	resetArchiveHealth(t)
	root := exportOutage(t)
	projects := chatProjects(t)
	inst := newTestPausableInstance(t)
	src := filepath.Dir(withChat(t, inst, projects))
	gone := filepath.Join(src, "gone.jsonl")
	require.NoError(t, os.WriteFile(gone, []byte("old\n"), 0o600))
	fallback, err := inst.ExportChat()
	require.NoError(t, err)
	require.Contains(t, zipNames(t, fallback.Path), "gone.jsonl")
	require.NoError(t, os.Remove(gone)) // Claude's cleanup, while the drive was down

	require.NoError(t, os.MkdirAll(root, 0o700))
	_, err = archiveClaudeChat(inst.ConfigDir, src, "", "sweep")

	require.NoError(t, err)
	assert.FileExists(t, fallback.Path, "only the fallback holds gone.jsonl")
}

func TestSweepClaudeChats_PurgesStaleExportPartials(t *testing.T) {
	setGlobalArchiveDir(t, "")
	cfg, _ := sweepWorkspace(t, t.TempDir(), "repo")
	exports := claudetmp.ChatExportDir(cfg)
	require.NoError(t, os.MkdirAll(exports, 0o700))
	stale := filepath.Join(exports, "u-chat.zip.123.partial")
	require.NoError(t, os.WriteFile(stale, []byte("half"), 0o600))
	old := time.Now().Add(-2 * sweepPartialAge)
	require.NoError(t, os.Chtimes(stale, old, old))

	SweepClaudeChats(cfg, nil, nil, nil)

	assert.NoFileExists(t, stale)
}
