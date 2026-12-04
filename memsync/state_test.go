package memsync

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRepoID = "0b8f6a52-1c3d-4e5f-8a9b-0123456789ab"

func TestRepoDir(t *testing.T) {
	assert.Equal(t, filepath.Join("/g", "memory", testRepoID), RepoDir("/g", testRepoID))
}

func TestValidRepoID(t *testing.T) {
	assert.True(t, validRepoID(testRepoID))
	assert.True(t, validRepoID("abc"))
	for _, bad := range []string{"", "../x", "a/b", `a\b`, "..", ".", "g", "a b", testRepoID + testRepoID, testRepoID + "\n"} {
		assert.False(t, validRepoID(bad), bad)
	}
}

func TestRepoState_RoundTripsAndIsPrivate(t *testing.T) {
	g := t.TempDir()
	want := repoState{RepoID: testRepoID, Remote: "https://github.com/acme/api", ImportDecided: true,
		Agreed: map[string]string{"a.md": "abc", "sub/b.md": "def"}}
	require.NoError(t, saveRepoState(g, want))

	got, found, err := loadRepoState(g, testRepoID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, want, got)

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(g, "memory", testRepoID+".json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		di, err := os.Stat(filepath.Join(g, "memory"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
	}
}

func TestRepoState_LoadGivesAWritableAgreedMap(t *testing.T) {
	g := t.TempDir()
	require.NoError(t, saveRepoState(g, repoState{RepoID: testRepoID}))
	got, found, err := loadRepoState(g, testRepoID)
	require.NoError(t, err)
	require.True(t, found)
	got.Agreed["a.md"] = "x" // a nil map would panic
}

func TestRepoState_MissingIsNotAnError(t *testing.T) {
	got, found, err := loadRepoState(t.TempDir(), testRepoID)
	assert.NoError(t, err)
	assert.False(t, found)
	assert.Equal(t, repoState{}, got)
}

func TestRepoState_UnreadableIsAnError(t *testing.T) {
	g := t.TempDir()
	p := filepath.Join(g, "memory", testRepoID+".json")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))

	require.NoError(t, os.WriteFile(p, []byte("{not json"), 0o600))
	_, found, err := loadRepoState(g, testRepoID)
	assert.Error(t, err, "a corrupt record is reported, never read as 'no state'")
	assert.False(t, found)

	require.NoError(t, os.Remove(p))
	require.NoError(t, os.Mkdir(p, 0o700))
	_, _, err = loadRepoState(g, testRepoID)
	assert.Error(t, err, "a file that cannot be read is reported")
}

func TestRepoState_RefusesAnIDThatIsNotSafeAsAPath(t *testing.T) {
	g := t.TempDir()
	assert.Error(t, saveRepoState(g, repoState{RepoID: "../evil"}))
	_, _, err := loadRepoState(g, "../evil")
	assert.Error(t, err)
	assert.NoFileExists(t, filepath.Join(g, "evil.json"))
}

func TestPathIndex_RoundTrips(t *testing.T) {
	g := t.TempDir()
	got, err := loadPathIndex(g)
	require.NoError(t, err)
	assert.Empty(t, got, "a missing index is empty")
	got["x"] = "y" // and writable

	want := pathIndex{"/home/u/repo": testRepoID, "/home/u/other": "abc"}
	require.NoError(t, savePathIndex(g, want))
	got, err = loadPathIndex(g)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(g, "memory", "paths.json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}
}

func TestPathIndex_UnreadableIsAnError(t *testing.T) {
	g := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(g, "memory"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(g, "memory", "paths.json"), []byte("["), 0o600))
	_, err := loadPathIndex(g)
	assert.Error(t, err)
}
