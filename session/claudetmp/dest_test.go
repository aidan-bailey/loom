package claudetmp

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDestinationError_KeepsTextAndMatchesBoth(t *testing.T) {
	e := errors.New("mkdir /run/media: permission denied")

	d := DestinationError(e)

	assert.Equal(t, e.Error(), d.Error(), "the text is the error's own")
	assert.ErrorIs(t, d, ErrDestination)
	assert.ErrorIs(t, d, e)
	assert.True(t, IsDestination(d))
	assert.False(t, IsDestination(e))
	assert.NoError(t, DestinationError(nil))
}

// incompressible is n random bytes, which deflate can't shrink below the
// zip writer's 4 KiB buffer, so a write fails while the walk still runs
// rather than at the final flush.
func incompressible(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return string(b)
}

// blockedDir is a path under a regular file, so creating it fails.
func blockedDir(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	return filepath.Join(file, "chats")
}

func TestSnapshot_ArchiveSideFailuresAreDestination(t *testing.T) {
	src := chatTree(t)

	_, _, err := Snapshot(src, filepath.Join(blockedDir(t), "u.zip"), Manifest{})

	require.Error(t, err)
	assert.True(t, IsDestination(err), "an archive dir that can't be created: %v", err)

	_, _, err = Snapshot(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "u.zip"), Manifest{})

	require.Error(t, err)
	assert.False(t, IsDestination(err), "a missing source is the source's: %v", err)
}

func TestSnapshot_AWriteThatFailsPartWayIsDestinationSide(t *testing.T) {
	src := chatTree(t)
	writeTree(t, src, map[string]string{"big.jsonl": incompressible(t, 256<<10)})
	orig := openArchiveFile
	openArchiveFile = func(dir, pattern string) (archiveFile, string, error) {
		f, name, err := orig(dir, pattern)
		if err != nil {
			return nil, "", err
		}
		return &failingFile{File: f.(*os.File), left: 100}, name, nil
	}
	t.Cleanup(func() { openArchiveFile = orig })

	_, _, err := Snapshot(src, filepath.Join(t.TempDir(), "u.zip"), Manifest{})

	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "archive "+src+":"), "it fails inside the walk, not at the flush: %v", err)
	assert.True(t, IsDestination(err), "a write that fails inside the walk: %v", err)
}

func TestSnapshot_AnUnreadableSourceFileIsNotDestination(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	src := chatTree(t)
	locked := filepath.Join(src, "locked.jsonl")
	require.NoError(t, os.WriteFile(locked, []byte("x"), 0o000))

	_, _, err := Snapshot(src, filepath.Join(t.TempDir(), "u.zip"), Manifest{})

	require.Error(t, err)
	assert.False(t, IsDestination(err), "a source file loom can't read: %v", err)
}

func TestArchiveAs_ArchiveSideFailuresAreDestination(t *testing.T) {
	src := filepath.Join(t.TempDir(), "proj")
	writeTree(t, src, map[string]string{"s1/scratchpad/a.txt": "a"})

	_, _, err := ArchiveAs(blockedDir(t), "proj", src, Manifest{})

	require.Error(t, err)
	assert.True(t, IsDestination(err), "an archive dir that can't be created: %v", err)
	assert.FileExists(t, filepath.Join(src, "s1", "scratchpad", "a.txt"))
}

func TestArchive_AWriteThatFailsPartWayIsDestinationSide(t *testing.T) {
	src := filepath.Join(t.TempDir(), "proj")
	writeTree(t, src, map[string]string{"s1/scratchpad/big": incompressible(t, 256<<10)})
	orig := openArchiveFile
	openArchiveFile = func(dir, pattern string) (archiveFile, string, error) {
		f, name, err := orig(dir, pattern)
		if err != nil {
			return nil, "", err
		}
		return &failingFile{File: f.(*os.File), left: 100}, name, nil
	}
	t.Cleanup(func() { openArchiveFile = orig })

	_, err := Archive(src, filepath.Join(t.TempDir(), "proj.zip"), Manifest{})

	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "archive "+src+":"), "it fails inside the walk, not at the flush: %v", err)
	assert.True(t, IsDestination(err), "a write that fails inside the walk: %v", err)
}

func TestManifest_ArchiveErrorIsOmittedWhenEmpty(t *testing.T) {
	b, err := json.Marshal(Manifest{})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "archive_error")

	b, err = json.Marshal(Manifest{ArchiveError: "gone"})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"archive_error":"gone"`)
}
