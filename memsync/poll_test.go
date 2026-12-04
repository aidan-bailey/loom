package memsync_test

import (
	"encoding/json"
	"os"
	"path/filepath"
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
