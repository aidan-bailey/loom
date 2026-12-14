package git

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// branchWithCommits makes branch at the repo's current HEAD and commits n
// files to it, then checks the default branch back out, so the root
// checkout never has branch checked out.
func branchWithCommits(t *testing.T, repo, back, branch string, n int) {
	t.Helper()
	runGit(t, repo, "checkout", "-b", branch)
	for i := range n {
		commitFile(t, repo, branch+"-"+string(rune('a'+i))+".txt", branch)
	}
	runGit(t, repo, "checkout", back)
}

// startOnBranch builds a new session's worktree on the existing branch, as
// Instance.Start does for a picked branch, and runs its first Setup.
func startOnBranch(t *testing.T, repo, branch, configDir string) (*GitWorktree, error) {
	t.Helper()
	g, err := NewGitWorktreeFromBranchWithRunner(repo, branch, "s", configDir, nil)
	require.NoError(t, err)
	err = g.Setup()
	if err == nil {
		t.Cleanup(func() { _ = g.Cleanup() })
	}
	return g, err
}

func TestSetup_ANewSessionOnAnExistingBranchIsBasedWhereItLeavesTheBase(t *testing.T) {
	repo := newRepo(t, "main")
	fork := revParse(t, repo, "HEAD")
	branchWithCommits(t, repo, "main", "feat", 2)
	commitFile(t, repo, "later.txt", "main moved on")
	require.NotEqual(t, fork, revParse(t, repo, "main"))

	g, err := startOnBranch(t, repo, "feat", t.TempDir())

	require.NoError(t, err)
	assert.Equal(t, fork, g.GetBaseCommitSHA(), "where feat leaves main, not feat's tip or main's")
}

func TestSetup_AnOriginOnlyBranchIsBasedWhereItLeavesTheBase(t *testing.T) {
	clone := newClone(t, "main", "feat")
	require.False(t, localBranchExists(t, clone, "feat"), "feat is on origin only")

	g, err := startOnBranch(t, clone, "feat", t.TempDir())

	require.NoError(t, err)
	assert.Equal(t, revParse(t, clone, "main"), g.GetBaseCommitSHA())
	assert.NotEqual(t, revParse(t, clone, "refs/remotes/origin/feat"), g.GetBaseCommitSHA())
}

func TestSetup_ABranchWithNoCommonHistoryIsBasedAtItsTip(t *testing.T) {
	repo := newRepo(t, "main")
	runGit(t, repo, "checkout", "--orphan", "lone")
	runGit(t, repo, "rm", "-rf", "--cached", ".")
	commitFile(t, repo, "lone.txt", "lone")
	runGit(t, repo, "checkout", "-f", "main")

	g, err := startOnBranch(t, repo, "lone", t.TempDir())

	require.NoError(t, err)
	assert.Equal(t, revParse(t, repo, "lone"), g.GetBaseCommitSHA())
}

func TestSetup_AnExistingBranchWhoseBaseCannotBeResolvedFailsTheStart(t *testing.T) {
	repo := newRepo(t, "main")
	branchWithCommits(t, repo, "main", "feat", 1)
	configDir := t.TempDir()
	writeConfig(t, configDir, `{"base_branch":"nope"}`)

	g, err := startOnBranch(t, repo, "feat", configDir)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `configured base branch "nope" not found`)
	// The start's failure path runs no cleanup after a failed Setup, so
	// the failure must come before the worktree exists: else feat stays
	// checked out there and every retry on it is refused.
	assert.NotContains(t, gitOut(t, repo, "worktree", "list", "--porcelain"), "branch refs/heads/feat", "no worktree holds feat")
	assert.NoDirExists(t, g.GetWorktreePath())
	assert.True(t, localBranchExists(t, repo, "feat"))
}

func TestSetup_ARebuildOfAnExistingBranchKeepsItsStoredBase(t *testing.T) {
	repo := newRepo(t, "main")
	stored := revParse(t, repo, "HEAD")
	commitFile(t, repo, "second.txt", "second")
	branchWithCommits(t, repo, "main", "feat", 1)
	configDir := t.TempDir()
	path := filepath.Join(configDir, "worktrees", "s")
	g := NewGitWorktreeFromStorage(repo, path, "s", "feat", stored, true, configDir)

	require.NoError(t, g.Setup())
	t.Cleanup(func() { _ = g.Cleanup() })

	assert.Equal(t, stored, g.GetBaseCommitSHA(), "a rebuild keeps the base its record holds")
}

func TestLand_LandsASessionStartedOnABranchWithUnmergedCommits(t *testing.T) {
	repo := newRepo(t, "main")
	branchWithCommits(t, repo, "main", "feat", 1)
	g, err := startOnBranch(t, repo, "feat", t.TempDir())
	require.NoError(t, err)

	got, err := g.Land("")

	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: revParse(t, repo, "feat")}, got)
	assert.Equal(t, revParse(t, repo, "feat"), revParse(t, repo, "main"), "main fast-forwarded to feat")
}

func TestCleanup_KeepsTheExistingBranchASessionStartedOn(t *testing.T) {
	local := newRepo(t, "main")
	branchWithCommits(t, local, "main", "feat", 1)
	clone := newClone(t, "main", "feat")

	for name, repo := range map[string]string{"a local branch": local, "an origin-only branch": clone} {
		g, err := NewGitWorktreeFromBranchWithRunner(repo, "feat", "s", t.TempDir(), nil)
		require.NoError(t, err, name)
		require.NoError(t, g.Setup(), name)

		require.NoError(t, g.Cleanup(), name)

		assert.True(t, localBranchExists(t, repo, "feat"), "%s: the kill keeps feat", name)
	}
}

// TestSetup_AnExistingBranchIsBasedWhereItLeavesOriginsBaseWhenThatIsAhead:
// feat was cut from origin's main, which is ahead of the local one, so its
// diff starts at origin's main and shows none of origin's commits.
func TestSetup_AnExistingBranchIsBasedWhereItLeavesOriginsBaseWhenThatIsAhead(t *testing.T) {
	clone := newClone(t, "main")
	pushed := pushToOrigin(t, clone, "main", "landed.txt")
	runGit(t, clone, "branch", "feat", pushed)
	runGit(t, clone, "checkout", "-q", "feat")
	commitFile(t, clone, "feat.txt", "feat")
	runGit(t, clone, "checkout", "-q", "main")

	g, err := startOnBranch(t, clone, "feat", t.TempDir())

	require.NoError(t, err)
	assert.Equal(t, pushed, g.GetBaseCommitSHA())
}
