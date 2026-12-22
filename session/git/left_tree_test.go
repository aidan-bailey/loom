package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLeftMark: the marker beside a tree a kill left gives back what was
// recorded, a marker that can't be parsed still says the tree was left, and
// whatever deletes the tree deletes its marker, but nothing deletes the
// marker of a tree that is still there.
func TestLeftMark(t *testing.T) {
	mark := LeftMark{Why: "vendor/lib holds \"commits\"\nof its own", Repo: "/r e/po", Branch: "dev/x", Head: "abc123"}

	t.Run("round trip", func(t *testing.T) {
		wt := filepath.Join(t.TempDir(), "x_18acb35cb8ad6e5a")
		require.NoError(t, MarkLeftTree(wt, mark))
		data, err := os.ReadFile(wt + ".loom-left")
		require.NoError(t, err, "the marker sits beside the tree")
		assert.JSONEq(t, `{"why":"vendor/lib holds \"commits\"\nof its own","repo":"/r e/po","branch":"dev/x","head":"abc123"}`, string(data))

		got, left := ReadLeftMark(wt)
		assert.True(t, left)
		assert.Equal(t, mark, got)
	})

	t.Run("a marker that can't be parsed", func(t *testing.T) {
		wt := filepath.Join(t.TempDir(), "x")
		for _, body := range []string{"", "not json", `{"repo":"/r","why":7}`} {
			require.NoError(t, os.WriteFile(wt+".loom-left", []byte(body), 0o644))
			got, left := ReadLeftMark(wt)
			assert.True(t, left, "%q", body)
			assert.Equal(t, LeftMark{}, got, "%q: no half-read fields", body)
		}
	})

	t.Run("no marker", func(t *testing.T) {
		got, left := ReadLeftMark(filepath.Join(t.TempDir(), "x"))
		assert.False(t, left)
		assert.Equal(t, LeftMark{}, got)
	})

	t.Run("a marker that can't be written", func(t *testing.T) {
		assert.Error(t, MarkLeftTree(filepath.Join(t.TempDir(), "gone", "x"), mark))
	})

	t.Run("Cleanup removes it", func(t *testing.T) {
		configDir, repoDir, wt, branch := setupTestRepoWithWorktree(t)
		require.NoError(t, MarkLeftTree(wt, mark))
		require.NoError(t, NewGitWorktreeFromStorage(repoDir, wt, "s", branch, "", false, configDir).Cleanup())
		assert.NoDirExists(t, wt)
		assert.NoFileExists(t, wt+".loom-left")
	})

	t.Run("Cleanup keeps it while the tree stays", func(t *testing.T) {
		configDir, repoDir, wt, branch := setupTestRepoWithWorktree(t)
		require.NoError(t, MarkLeftTree(wt, mark))
		g := NewGitWorktreeFromStorage(repoDir, wt, "s", branch, "", false, configDir)
		require.NoError(t, os.Rename(repoDir, repoDir+".unmounted"))

		var left *LeftoverDirError
		require.ErrorAs(t, g.Cleanup(), &left)
		require.DirExists(t, wt)
		got, marked := ReadLeftMark(wt)
		assert.True(t, marked, "the repository may come back, and the tree may read clean then")
		assert.Equal(t, mark, got)

		require.NoError(t, os.RemoveAll(wt))
		require.NoError(t, g.Cleanup())
		assert.NoFileExists(t, wt+".loom-left", "with the tree gone it marks nothing")
	})

	t.Run("CleanupWorktrees removes it", func(t *testing.T) {
		configDir, repoDir, _, _ := setupTestRepoWithWorktree(t)
		// One git reads, and one it rejects, which goes another way.
		readable := filepath.Join(configDir, "worktrees", "readable_fixture")
		runGit(t, repoDir, "worktree", "add", "-b", "readable", readable)
		rejected := filepath.Join(configDir, "worktrees", "rejected_fixture")
		runGit(t, repoDir, "worktree", "add", "-b", "rejected", rejected)
		require.NoError(t, os.WriteFile(filepath.Join(adminDir(t, rejected), "HEAD"), nil, 0o644))
		require.NoError(t, MarkLeftTree(readable, mark))
		require.NoError(t, MarkLeftTree(rejected, mark))

		require.NoError(t, CleanupWorktrees(configDir, nil))

		for _, wt := range []string{readable, rejected} {
			assert.NoDirExists(t, wt)
			assert.NoFileExists(t, wt+".loom-left")
		}
	})
}
