package memsync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Where the platform gives a directory no identity (Windows), the
// in-memory os.SameFile check alone catches a dir replaced while the
// daemon runs.
func TestCheckDir_CatchesAReplacedDirWithoutADirIdentity(t *testing.T) {
	saved := dirIdentity
	dirIdentity = func(os.FileInfo) string { return "" }
	t.Cleanup(func() { dirIdentity = saved })

	g := t.TempDir()
	w := newWorker(&Syncer{o: Options{GlobalDir: g}}, pathIndex{})
	r := newRepo(repoState{RepoID: testRepoID, Agreed: map[string]string{"a.md": "x"}})
	dir := RepoDir(g, testRepoID)
	require.NoError(t, os.MkdirAll(dir, 0o700))

	require.True(t, w.checkDir(r, dir))
	assert.Equal(t, map[string]string{"a.md": "x"}, r.st.Agreed, "the same dir keeps its agreed set")

	require.NoError(t, os.Rename(dir, filepath.Join(g, "old")))
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.True(t, w.checkDir(r, dir))
	assert.Empty(t, r.st.Agreed, "a replaced dir holds none of the agreed files")
}
