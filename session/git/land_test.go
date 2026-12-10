package git

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landFixture builds a repository with main checked out, and a session
// worktree on branch "s" holding one commit of its own.
func landFixture(t *testing.T) (g *GitWorktree, repo, tree string) {
	t.Helper()
	repo = newRepo(t, "main")
	base := revParse(t, repo, "HEAD")
	tree = filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-b", "s", tree)
	commitFile(t, tree, "a.txt", "a")
	g = NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, t.TempDir())
	return g, repo, tree
}

func unchanged(t *testing.T, repo, mainBefore string) {
	t.Helper()
	assert.Equal(t, mainBefore, revParse(t, repo, "refs/heads/main"), "main must not move")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func TestLand_FastForwardsTheCheckedOutBase(t *testing.T) {
	g, repo, tree := landFixture(t)

	got, err := g.Land()
	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: revParse(t, tree, "HEAD")}, got)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
	assert.Equal(t, "a", readFile(t, filepath.Join(repo, "a.txt")))
	assert.Empty(t, gitOut(t, repo, "status", "--porcelain"))
}

func TestLand_MovesTheRefWhenTheBaseIsCheckedOutNowhere(t *testing.T) {
	g, repo, tree := landFixture(t)
	oldBase := revParse(t, repo, "HEAD")
	runGit(t, repo, "checkout", "-q", "--detach")

	got, err := g.Land()
	require.NoError(t, err)
	assert.Equal(t, revParse(t, tree, "HEAD"), got.Head)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
	assert.Equal(t, oldBase, revParse(t, repo, "HEAD"))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_RefusesUncommittedWorkInTheSessionAndChangesNothing(t *testing.T) {
	g, repo, tree := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(tree, "b.txt"), []byte("b"), 0644))

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 1 uncommitted file: commit or push them first")

	require.NoError(t, os.WriteFile(filepath.Join(tree, "a.txt"), []byte("a2"), 0644))
	_, err = g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 2 uncommitted files: commit or push them first")

	unchanged(t, repo, before)
	assert.Equal(t, "b", readFile(t, filepath.Join(tree, "b.txt")))
	assert.Equal(t, "a2", readFile(t, filepath.Join(tree, "a.txt")))
}

func TestLand_CountsUntrackedFilesWhateverTheUsersStatusConfigSays(t *testing.T) {
	g, repo, tree := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "config", "status.showUntrackedFiles", "no")
	require.NoError(t, os.WriteFile(filepath.Join(tree, "u.txt"), []byte("u"), 0644))

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 1 uncommitted file: commit or push them first")
	unchanged(t, repo, before)
}

// TestLand_TheMergeOutlastsTheTickBudget: the merge runs the post-merge hook,
// which may take longer than the metadata tick's budget; killing it there
// would report a refusal after main already moved.
func TestLand_TheMergeOutlastsTheTickBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell hook")
	}
	g, repo, _ := landFixture(t)
	hook := filepath.Join(repo, ".git", "hooks", "post-merge")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nsleep 1\n"), 0755))
	old := gitTimeout
	gitTimeout = 300 * time.Millisecond
	t.Cleanup(func() { gitTimeout = old })

	got, err := g.Land()
	require.NoError(t, err)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
}

func TestLand_IgnoredFilesInTheSessionDoNotBlock(t *testing.T) {
	g, _, tree := landFixture(t)
	commitFile(t, tree, ".gitignore", "build/\n")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "build"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tree, "build", "out"), []byte("x"), 0644))

	_, err := g.Land()
	require.NoError(t, err)
}

func TestLand_RefusesWhenTheBaseMoved(t *testing.T) {
	g, repo, tree := landFixture(t)
	commitFile(t, repo, "m.txt", "m")
	before := revParse(t, repo, "refs/heads/main")
	treeHead := revParse(t, tree, "HEAD")

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "the branch is behind main: merge main into the session first")
	unchanged(t, repo, before)
	assert.Equal(t, treeHead, revParse(t, tree, "HEAD"))
}

func TestLand_RefusesADirtyBaseCheckout(t *testing.T) {
	g, repo, _ := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed"), 0644))

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "main is checked out at ")
	assert.ErrorContains(t, err, " with uncommitted changes")
	unchanged(t, repo, before)
	assert.Equal(t, "changed", readFile(t, filepath.Join(repo, "README.md")))
}

func TestLand_UntrackedFilesInTheBaseCheckout(t *testing.T) {
	g, repo, _ := landFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "other.txt"), []byte("o"), 0644))
	_, err := g.Land()
	require.NoError(t, err)

	g, repo, _ = landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("mine"), 0644))
	_, err = g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "fast-forward main at ")
	unchanged(t, repo, before)
	assert.Equal(t, "mine", readFile(t, filepath.Join(repo, "a.txt")))
}

func TestLand_AlreadyLandedAnswersWithoutChange(t *testing.T) {
	g, repo, tree := landFixture(t)
	tip := revParse(t, tree, "HEAD")

	_, err := g.Land()
	require.NoError(t, err)
	got, err := g.Land()
	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: tip, Already: true}, got)

	commitFile(t, repo, "n.txt", "n")
	before := revParse(t, repo, "refs/heads/main")
	got, err = g.Land()
	require.NoError(t, err)
	assert.True(t, got.Already)
	assert.Equal(t, before, got.Head)
	unchanged(t, repo, before)
}

func TestLand_RefusesABranchWithNoCommitsOfItsOwn(t *testing.T) {
	repo := newRepo(t, "main")
	base := revParse(t, repo, "HEAD")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-b", "s", tree)
	g := NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, t.TempDir())

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "the branch has no commits to land")
	unchanged(t, repo, base)
}

func TestLand_RefusesABaseOnlyOnOrigin(t *testing.T) {
	repo := newClone(t, "main", "release")
	base := revParse(t, repo, "refs/remotes/origin/release")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-b", "s", tree, "origin/release")
	commitFile(t, tree, "a.txt", "a")
	configDir := t.TempDir()
	writeConfig(t, configDir, `{"base_branch":"release"}`)
	g := NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, configDir)

	_, err := g.Land()
	require.Error(t, err)
	assert.ErrorContains(t, err, "has no local base branch to land on")
	assert.False(t, localBranchExists(t, repo, "release"))
}
