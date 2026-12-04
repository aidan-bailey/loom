package memsync_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
)

// routeIndex is the position of the first request on route at or after from.
func routeIndex(f *fixture, from int, route, path string) int {
	for i, r := range f.stub.Requests()[from:] {
		if r.Route == route && (path == "" || r.Path == path) {
			return from + i
		}
	}
	return -1
}

func TestLoad_PushesPendingLocalChangesFirst(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour)) // only the load pushes
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	require.NotEmpty(t, f.launch().Dir)

	f.write("a.md", "A2")
	f.write("c.md", "C")
	require.NoError(t, os.Remove(filepath.Join(f.dir(), "b.md")))
	from := len(f.stub.Requests())
	require.NotEmpty(t, f.relaunch().Dir)

	get := routeIndex(f, from, "GET memories", "")
	require.GreaterOrEqual(t, get, 0)
	for _, p := range []string{"a.md", "c.md"} {
		i := routeIndex(f, from, "PUT file", p)
		require.GreaterOrEqual(t, i, 0, p)
		assert.Less(t, i, get, "%s pushed before the fetch", p)
	}
	del := routeIndex(f, from, "DELETE file", "b.md")
	require.GreaterOrEqual(t, del, 0)
	assert.Less(t, del, get)

	assert.Equal(t, map[string]string{"a.md": "A2", "c.md": "C"}, f.stub.Files(repoID))
	assert.Equal(t, "A2", f.read("a.md"))
	assert.NoFileExists(t, filepath.Join(f.dir(), "b.md"))
	assert.Equal(t, memsync.Meta{Agent: memsync.AgentWatcher}, f.puts("a.md")[0].Meta)
}

func TestLoad_KeepsAnUnpushedLocalEditAndPushesIt(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour))
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)

	f.write("a.md", "mine")                  // session A's edit, not pushed yet
	f.stub.SetFile(repoID, "a.md", "theirs") // and another host's in Weaver
	require.NotEmpty(t, f.relaunch().Dir)    // session B's launch

	assert.Equal(t, "mine", f.read("a.md"), "never overwritten")
	assert.Len(t, f.puts("a.md"), 1)
	assert.Equal(t, "mine", f.stub.Files(repoID)["a.md"], "pushed: last write wins")
}

func TestLoad_RemovesAFileWeaverDeleted(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	require.NotEmpty(t, f.launch().Dir)

	f.deleteInWeaver("b.md")
	require.NotEmpty(t, f.relaunch().Dir)
	assert.NoFileExists(t, filepath.Join(f.dir(), "b.md"))
	assert.Equal(t, "A", f.read("a.md"))
	assert.Equal(t, "- [a](a.md)\n", f.read(memsync.IndexFile))
	_, agreed := f.state()
	assert.NotContains(t, agreed, "b.md")
}

func TestLoad_KeepsANewLocalFileAndPushesIt(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour))
	require.NotEmpty(t, f.launch().Dir)
	f.write("new.md", "N")
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, "N", f.read("new.md"))
	assert.Equal(t, "N", f.stub.Files(repoID)["new.md"])
}

func TestLoad_KeepsALocalFileWhoseSyncWasRefused(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour))
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	f.stub.RefusePath(repoID, "a.md", "memory_content_invalid")
	f.write("a.md", "mine")
	f.stub.SetFile(repoID, "a.md", "theirs")
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, "mine", f.read("a.md"), "a local edit Weaver hasn't got is kept, whatever the reason")
}

func TestLoad_NeverPushesMemoryMD(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	f.write(memsync.IndexFile, "my own index")
	f.write("memory.MD", "another spelling")
	time.Sleep(100 * time.Millisecond) // several polls, past the settle time
	require.NotEmpty(t, f.relaunch().Dir)

	for _, r := range f.requests("PUT file") {
		assert.False(t, strings.EqualFold(r.Path, memsync.IndexFile), r.Path)
	}
	assert.Equal(t, "- [a](a.md)\n", f.read(memsync.IndexFile), "the next load writes Weaver's index over it")
}

func TestLoad_AFileThatCannotBeWrittenWarnsAndTheRestLoads(t *testing.T) {
	f := newFixture(t)
	blocker := filepath.Join(memsync.RepoDir(f.global, repoID), "a.md")
	require.NoError(t, os.MkdirAll(blocker, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(blocker, "keep.txt"), []byte("x"), 0o600))
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")

	require.NotEmpty(t, f.launch().Dir)
	assert.Equal(t, "B", f.read("b.md"))
	f.eventually(func() bool { return f.notices.countPrefix("memory sync: a.md could not be written (") == 1 }, "warned")
	assert.DirExists(t, blocker)

	require.NotEmpty(t, f.relaunch().Dir)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, f.notices.countPrefix("memory sync: a.md could not be written ("), "once per cause per daemon run")
	assert.Empty(t, f.puts("a.md"))
}

func TestLoad_PrunesEmptySubdirectories(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "sub/deep/x.md", "X")
	f.stub.SetFile(repoID, "sub/keep.md", "K")
	f.stub.SetFile(repoID, "gone/y.md", "Y")
	require.NotEmpty(t, f.launch().Dir)
	require.NoError(t, os.Mkdir(filepath.Join(f.dir(), "empty"), 0o700))

	f.deleteInWeaver("sub/deep/x.md")
	f.deleteInWeaver("gone/y.md")
	require.NotEmpty(t, f.relaunch().Dir)

	assert.NoDirExists(t, filepath.Join(f.dir(), "sub", "deep"))
	assert.NoDirExists(t, filepath.Join(f.dir(), "gone"))
	f.eventually(func() bool {
		_, err := os.Stat(filepath.Join(f.dir(), "empty"))
		return os.IsNotExist(err)
	}, "an empty directory left behind is removed")
	assert.Equal(t, "K", f.read("sub/keep.md"))
	assert.DirExists(t, f.dir(), "never the dir itself")
	assert.Equal(t, "- [sub/keep](sub/keep.md)\n", f.read(memsync.IndexFile))
}

func TestLoad_AnEmptiedStoreEmptiesTheDir(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	f.deleteInWeaver("a.md")
	require.NotEmpty(t, f.relaunch().Dir)
	entries, err := os.ReadDir(f.dir())
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{memsync.IndexFile}, names)
	assert.False(t, slices.Contains(names, "a.md"))
}

func TestLoad_AMissingDirIsRefilledNotDeletedInWeaver(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	f.s.Close()
	require.NoError(t, os.RemoveAll(memsync.RepoDir(f.global, repoID)))
	f.start()
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Empty(t, f.requests("DELETE file"), "a dir that vanished is no local delete")
	assert.Equal(t, "A", f.read("a.md"))
}
