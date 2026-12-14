package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// divergeFromOrigin gives repoDir an origin (a bare copy) and makes main and
// origin/main diverge: a commit pushed to origin from a detached worktree, as
// a merge agent's push is, and a commit of the owner's on local main.
func divergeFromOrigin(t *testing.T, repoDir string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, repoDir, "clone", "-q", "--bare", repoDir, origin)
	gitIn(t, repoDir, "remote", "add", "origin", origin)
	gitIn(t, repoDir, "fetch", "-q", "origin")
	merge := filepath.Join(t.TempDir(), "merge")
	gitIn(t, repoDir, "worktree", "add", "-q", "--detach", merge, "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(merge, "landed.txt"), []byte("landed\n"), 0644))
	gitIn(t, merge, "add", ".")
	gitIn(t, merge, "commit", "-q", "-m", "landed")
	gitIn(t, merge, "push", "-q", "origin", "HEAD:refs/heads/main")
	gitIn(t, repoDir, "worktree", "remove", merge)
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "owner.txt"), []byte("owner\n"), 0644))
	gitIn(t, repoDir, "add", ".")
	gitIn(t, repoDir, "commit", "-q", "-m", "owner's")
}

// TestStart_ADivergedBaseStartsAndSaysSo: neither main nor origin/main is
// ahead, so the session is cut from main, as before, and Start reports that
// as a Notice alone, naming the session: the session runs.
func TestStart_ADivergedBaseStartsAndSaysSo(t *testing.T) {
	inst, repoDir, _ := newStartFixtureOn(t, "diverged", &fakeTmuxServer{})
	divergeFromOrigin(t, repoDir)
	local := branchTip(t, repoDir, "main")

	err := inst.Start(true)

	n, only := OnlyNotice(err)
	require.True(t, only, "a notice alone, not a failure: %v", err)
	assert.Contains(t, n.Error(), "diverged: main has diverged from origin/main")
	assert.True(t, inst.Started())
	assert.Equal(t, Running, inst.GetStatus())
	assert.Equal(t, local, inst.getGitWorktree().GetBaseCommitSHA(), "cut from the local main")
}
