package memsync_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
)

func TestPoll_PushesAChangeAfterItSettles(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.write("new.md", "N")
	f.eventually(func() bool { return f.stub.Files(repoID)["new.md"] == "N" }, "pushed by the poll")
	puts := f.puts("new.md")
	require.Len(t, puts, 1)
	assert.Equal(t, memsync.Meta{Agent: memsync.AgentWatcher}, puts[0].Meta, "no session or workspace: the dir is shared")

	f.write("new.md", "N2")
	f.eventually(func() bool { return f.stub.Files(repoID)["new.md"] == "N2" }, "a later edit too")
}

func TestPoll_WaitsForAFreshChangeToSettle(t *testing.T) {
	f := newFixture(t, withSettle(300*time.Millisecond))
	require.NotEmpty(t, f.launch().Dir)
	written := time.Now()
	f.write("a.md", "A")
	f.eventually(func() bool { return len(f.puts("a.md")) == 1 }, "pushed once settled")
	assert.GreaterOrEqual(t, time.Since(written), 300*time.Millisecond)
	assert.Len(t, f.puts("a.md"), 1)
}

func TestPoll_PushesADeleteAndTreats404AsDone(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	f.stub.SetFile(repoID, "keep.md", "K")
	require.NotEmpty(t, f.launch().Dir)

	f.deleteInWeaver("b.md") // already gone: its DELETE answers 404 memory_file_not_found
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "a.md")))
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "b.md")))

	f.eventually(func() bool {
		_, agreed := f.state()
		_, hasA := agreed["a.md"]
		_, hasB := agreed["b.md"]
		return !hasA && !hasB
	}, "both deletes done")
	assert.Equal(t, map[string]string{"keep.md": "K"}, f.stub.Files(repoID))
	n := len(f.requests("DELETE file"))
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, f.requests("DELETE file"), n, "a done delete is not sent again")
	for _, r := range f.requests("DELETE file") {
		if r.Meta.Agent != "" { // the fixture's own delete has no metadata
			assert.Equal(t, memsync.Meta{Agent: memsync.AgentWatcher}, r.Meta)
		}
	}
}

func TestPoll_IgnoresMemoryMDHiddenAndTempFiles(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	for _, rel := range []string{"MEMORY.md", "memory.md", ".hidden.md", "a.md.tmp.123", "notes.txt", "a b.md", ".git/x.md", "a.md~", "#a.md#", "a/b/c/d/e.md"} {
		f.write(rel, "junk")
	}
	require.NoError(t, os.Mkdir(filepath.Join(f.dir(), "dir.md"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir(), "dir.md", "x.txt"), nil, 0o600))
	f.write("real.md", "R")
	f.eventually(func() bool { return len(f.puts("real.md")) == 1 }, "the real file is pushed")
	time.Sleep(50 * time.Millisecond)
	for _, r := range f.requests("PUT file") {
		assert.Equal(t, "real.md", r.Path)
	}
}

func TestPoll_SyncsSubdirectories(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.write("topic/x.md", "X")
	f.write("a/b/c/d.md", "D")
	f.eventually(func() bool {
		files := f.stub.Files(repoID)
		return files["topic/x.md"] == "X" && files["a/b/c/d.md"] == "D"
	}, "subdirectory files pushed")
}

func TestNew_PollsRepositoriesWithStateFromBoot(t *testing.T) {
	f := newFixture(t, unconnected())
	f.s.Close()
	state, err := json.Marshal(map[string]any{"repo_id": repoID, "remote": repoURL, "import_decided": true, "agreed": map[string]string{}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.global, "memory", repoID+".json"), state, 0o600))
	require.NoError(t, os.MkdirAll(memsync.RepoDir(f.global, repoID), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(memsync.RepoDir(f.global, repoID), "a.md"), []byte("A"), 0o600))

	f.connect = true
	f.start() // no Launch: a session restored after a daemon restart
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A" }, "pushed from boot")
	assert.NoError(t, f.s.Report(f.dir(), "a.md", memsync.Attribution{}), "and its dir is managed")
}

func TestPoll_NothingWithoutAConnection(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.s.SetConnection(nil)
	f.write("a.md", "A")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, f.puts("a.md"))
	f.s.SetConnection(f.conn())
	f.eventually(func() bool { return len(f.puts("a.md")) == 1 }, "pushed once connected")
}

// syncedAB maps and loads a repository holding a.md and b.md.
func syncedAB(t *testing.T, opts ...option) *fixture {
	t.Helper()
	f := newFixture(t, opts...)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	require.NotEmpty(t, f.launch().Dir)
	return f
}

func TestPoll_ADirRemovedThenRecreatedBySessionDeletesNothing(t *testing.T) {
	f := syncedAB(t)
	d := f.dir()
	require.NoError(t, os.RemoveAll(d))
	time.Sleep(50 * time.Millisecond) // polls see it missing
	require.NoError(t, os.MkdirAll(d, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(d, "c.md"), []byte("C"), 0o600)) // the session's next memory

	f.eventually(func() bool { return f.stub.Files(repoID)["c.md"] == "C" }, "the new memory is pushed")
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Equal(t, map[string]string{"a.md": "A", "b.md": "B", "c.md": "C"}, f.stub.Files(repoID))
}

func TestPoll_ADirReplacedBetweenTwoPollsDeletesNothing(t *testing.T) {
	f := syncedAB(t, withPoll(50*time.Millisecond))
	d := f.dir()
	// The new dir is made beside it and swapped in, so the dir is missing
	// only between two renames; moved aside, the old one keeps its inode,
	// so the new one is surely another directory.
	next := d + ".new"
	require.NoError(t, os.Mkdir(next, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(next, "c.md"), []byte("C"), 0o600))
	require.NoError(t, os.Rename(d, d+".old"))
	require.NoError(t, os.Rename(next, d))

	f.eventually(func() bool { return f.stub.Files(repoID)["c.md"] == "C" }, "the new memory is pushed")
	time.Sleep(150 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Len(t, f.stub.Files(repoID), 3)
}

func TestNew_ADirReplacedWhileNoDaemonRanDeletesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no directory identity on Windows: only a replacement while the daemon runs is caught")
	}
	f := syncedAB(t)
	f.s.Close()
	d := f.dir()
	require.NoError(t, os.Rename(d, d+".old"))
	require.NoError(t, os.Mkdir(d, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(d, "c.md"), []byte("C"), 0o600))

	f.start()
	f.eventually(func() bool { return f.stub.Files(repoID)["c.md"] == "C" }, "the new memory is pushed")
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Len(t, f.stub.Files(repoID), 3)
}

// A device number that changed under an untouched dir (a reboot on btrfs or
// NFS) reads as a replaced dir: the files the agreed set still names, with
// the content it names, must stay agreed, or the next poll pushes every
// local file over what Weaver holds now.
func TestNew_ADirIdentityThatChangedUnderUnchangedFilesPushesAndDeletesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no directory identity on Windows")
	}
	f := syncedAB(t)
	f.s.Close()
	path := filepath.Join(f.global, "memory", repoID+".json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var rec map[string]any
	require.NoError(t, json.Unmarshal(data, &rec))
	require.NotEmpty(t, rec["dir_id"], "the record names the dir's identity")
	rec["dir_id"] = "999999:999999"
	data, err = json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	f.stub.SetFile(repoID, "a.md", "A from another host") // Weaver moved on meanwhile

	f.start()
	require.NotEmpty(t, f.launch().Dir)
	time.Sleep(100 * time.Millisecond) // polls run
	assert.Empty(t, f.requests("PUT file"), "no local copy is pushed over Weaver's")
	assert.Empty(t, f.requests("DELETE file"))
	assert.Equal(t, "A from another host", f.read("a.md"), "the unchanged local copy yields to Weaver's newer one")
	assert.Equal(t, "B", f.read("b.md"))
}

func TestReport_InARecreatedDirDeletesNothing(t *testing.T) {
	f := syncedAB(t, withSettle(time.Hour)) // only the report pushes
	d := f.dir()
	require.NoError(t, os.Rename(d, d+".old"))
	require.NoError(t, os.Mkdir(d, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(d, "a.md"), []byte("A2"), 0o600))
	require.NoError(t, f.s.Report(d, "a.md", memsync.Attribution{Agent: memsync.AgentClaude}))
	require.NoError(t, f.s.Report(d, "b.md", memsync.Attribution{Agent: memsync.AgentClaude}))
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A2" }, "the write is pushed")
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"), "b.md is absent from a new dir, not deleted")
}

func TestPoll_EveryAgreedFileGoneAtOnceDeletesNothing(t *testing.T) {
	f := syncedAB(t)
	warning := "memory sync: every memory file in " + memsync.RepoDir(f.global, repoID) +
		" vanished at once; nothing was deleted in Weaver (delete them there instead)"
	// The dir stays (same inode): as for a dir removed and made again with
	// the number ext4 hands back, which checkDir can't tell apart.
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "a.md")))
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "b.md")))

	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Equal(t, 1, f.notices.count(warning), "once per repository per daemon run")
	assert.Equal(t, map[string]string{"a.md": "A", "b.md": "B"}, f.stub.Files(repoID))

	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, "A", f.read("a.md"), "the next load refills the dir from Weaver")
	assert.Equal(t, "B", f.read("b.md"))
	assert.Empty(t, f.requests("DELETE file"))
}

func TestPoll_SomeAgreedFilesGoneStillDeletes(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		f.stub.SetFile(repoID, p, p)
	}
	require.NotEmpty(t, f.launch().Dir)
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "a.md")))
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "b.md")))

	f.eventually(func() bool { return len(f.requests("DELETE file")) == 2 }, "both deletes sent")
	assert.Equal(t, map[string]string{"c.md": "c.md"}, f.stub.Files(repoID))
	assert.Empty(t, f.notices.all())
}

func TestPoll_TheOnlyAgreedFileGoneStillDeletes(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "a.md")))

	f.eventually(func() bool { return len(f.requests("DELETE file")) == 1 }, "the delete is sent")
	assert.Empty(t, f.stub.Files(repoID))
	assert.Empty(t, f.notices.all())
}
