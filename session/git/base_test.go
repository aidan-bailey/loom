package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitFile writes name into dir and commits it, so each helper call
// produces a distinct SHA the assertions can tell apart.
func commitFile(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0644))
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "add "+name)
}

func revParse(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
	require.NoError(t, err, "rev-parse %s", ref)
	return strings.TrimSpace(string(out))
}

// newRepo creates a repo whose initial branch is defaultBranch, with one commit.
func newRepo(t *testing.T, defaultBranch string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(dir, 0755))
	runGit(t, dir, "init", "-b", defaultBranch)
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	commitFile(t, dir, "README.md", "hi")
	return dir
}

// newClone builds a source repo with defaultBranch plus extraBranches, pushes
// it through a bare "origin", and returns a clone — which is the only way to
// get realistic refs/remotes/origin/HEAD and origin-only branches.
func newClone(t *testing.T, defaultBranch string, extraBranches ...string) string {
	t.Helper()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	require.NoError(t, os.MkdirAll(src, 0755))
	runGit(t, src, "init", "-b", defaultBranch)
	runGit(t, src, "config", "user.email", "test@example.com")
	runGit(t, src, "config", "user.name", "Test")
	commitFile(t, src, "README.md", "hi")
	for _, b := range extraBranches {
		runGit(t, src, "checkout", "-b", b)
		commitFile(t, src, b+".txt", b)
		runGit(t, src, "checkout", defaultBranch)
	}
	runGit(t, tmp, "clone", "--bare", src, "origin.git")
	runGit(t, tmp, "clone", "origin.git", "clone")
	clone := filepath.Join(tmp, "clone")
	// A clone doesn't inherit src's local config, and CI has no global
	// identity, so tests that commit in the clone need their own.
	runGit(t, clone, "config", "user.email", "test@example.com")
	runGit(t, clone, "config", "user.name", "Test")
	return clone
}

func TestResolveBaseCommit_ConfiguredLocalBranch(t *testing.T) {
	repo := newRepo(t, "main")
	runGit(t, repo, "checkout", "-b", "develop")
	commitFile(t, repo, "dev.txt", "dev")
	runGit(t, repo, "checkout", "main")

	sha, name, err := ResolveBaseCommit(repo, "develop", nil)
	require.NoError(t, err)
	assert.Equal(t, "develop", name)
	assert.Equal(t, revParse(t, repo, "refs/heads/develop"), sha)
}

func TestResolveBaseCommit_ConfiguredFallsBackToOriginRef(t *testing.T) {
	// "release" exists only as a remote-tracking ref in the clone.
	clone := newClone(t, "main", "release")
	require.False(t, localBranchExists(t, clone, "release"), "fixture invalid: release should not be local")

	sha, name, err := ResolveBaseCommit(clone, "release", nil)
	require.NoError(t, err)
	assert.Equal(t, "origin/release", name)
	assert.Equal(t, revParse(t, clone, "refs/remotes/origin/release"), sha)
}

func TestResolveBaseCommit_ConfiguredMissingIsAnError(t *testing.T) {
	repo := newRepo(t, "main")

	_, _, err := ResolveBaseCommit(repo, "nope", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nope")
}

func TestResolveBaseCommit_AutoDetectsOriginHEAD(t *testing.T) {
	// Clone's origin/HEAD points at trunk; neither main nor master exists,
	// so only origin/HEAD detection can find it.
	clone := newClone(t, "trunk")
	runGit(t, clone, "checkout", "-b", "feature/noise")
	commitFile(t, clone, "noise.txt", "noise")

	sha, name, err := ResolveBaseCommit(clone, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "trunk", name)
	assert.Equal(t, revParse(t, clone, "refs/heads/trunk"), sha)
}

// TestResolveBaseCommit_AutoIgnoresCheckedOutBranch is the regression this
// whole feature exists for: with a feature branch checked out in the root
// repo, the base must still be main — not HEAD.
func TestResolveBaseCommit_AutoIgnoresCheckedOutBranch(t *testing.T) {
	repo := newRepo(t, "main")
	runGit(t, repo, "checkout", "-b", "feature/noise")
	commitFile(t, repo, "noise.txt", "noise")

	sha, name, err := ResolveBaseCommit(repo, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "main", name)
	assert.Equal(t, revParse(t, repo, "refs/heads/main"), sha)
	assert.NotEqual(t, revParse(t, repo, "HEAD"), sha, "must not fall through to HEAD")
}

func TestResolveBaseCommit_AutoFallsBackToMaster(t *testing.T) {
	repo := newRepo(t, "master")
	runGit(t, repo, "checkout", "-b", "feature/noise")
	commitFile(t, repo, "noise.txt", "noise")

	sha, name, err := ResolveBaseCommit(repo, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "master", name)
	assert.Equal(t, revParse(t, repo, "refs/heads/master"), sha)
}

// TestResolveBaseCommit_AutoFallsBackToHEAD preserves today's behaviour for
// repos with no remote and no main/master.
func TestResolveBaseCommit_AutoFallsBackToHEAD(t *testing.T) {
	repo := newRepo(t, "trunk")

	sha, name, err := ResolveBaseCommit(repo, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "HEAD", name)
	assert.Equal(t, revParse(t, repo, "HEAD"), sha)
}

func TestResolveBaseCommit_EmptyRepoReportsNoCommits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(dir, 0755))
	runGit(t, dir, "init", "-b", "main")

	_, _, err := ResolveBaseCommit(dir, "", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNoCommits)
	assert.Contains(t, err.Error(), "initial commit")
}

func localBranchExists(t *testing.T, dir, branch string) bool {
	t.Helper()
	return exec.Command("git", "-C", dir, "show-ref", "--verify", "refs/heads/"+branch).Run() == nil
}

// writeConfig drops a partial config.json into configDir. LoadConfigFrom
// unmarshals over DefaultConfig, so only the fields under test need setting.
func writeConfig(t *testing.T, configDir, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(configDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, config.ConfigFileName), []byte(body), 0644))
}

// TestSetup_CutsFromDefaultBranchNotHEAD is the end-to-end version of the
// regression: with a feature branch checked out in the root repo, a new
// session's worktree must still start from main, and its diff baseline must
// be main's commit rather than the feature branch's.
func TestSetup_CutsFromDefaultBranchNotHEAD(t *testing.T) {
	repo := newRepo(t, "main")
	mainSHA := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "checkout", "-b", "feature/noise")
	commitFile(t, repo, "noise.txt", "noise")
	noiseSHA := revParse(t, repo, "HEAD")
	require.NotEqual(t, mainSHA, noiseSHA)

	configDir := filepath.Join(t.TempDir(), "config")
	tree, _, err := NewGitWorktree(repo, "base test", configDir)
	require.NoError(t, err)
	require.NoError(t, tree.Setup())
	t.Cleanup(func() { _ = tree.Cleanup() })

	assert.Equal(t, mainSHA, tree.GetBaseCommitSHA(), "diff baseline must be the default branch")
	assert.Equal(t, mainSHA, revParse(t, tree.GetWorktreePath(), "HEAD"), "worktree must start at the default branch")
}

func TestSetup_CutsFromConfiguredBaseBranch(t *testing.T) {
	repo := newRepo(t, "main")
	runGit(t, repo, "checkout", "-b", "develop")
	commitFile(t, repo, "dev.txt", "dev")
	developSHA := revParse(t, repo, "refs/heads/develop")
	runGit(t, repo, "checkout", "main")

	configDir := filepath.Join(t.TempDir(), "config")
	writeConfig(t, configDir, `{"base_branch":"develop"}`)

	tree, _, err := NewGitWorktree(repo, "configured base", configDir)
	require.NoError(t, err)
	require.NoError(t, tree.Setup())
	t.Cleanup(func() { _ = tree.Cleanup() })

	assert.Equal(t, developSHA, tree.GetBaseCommitSHA())
	assert.Equal(t, developSHA, revParse(t, tree.GetWorktreePath(), "HEAD"))
}

func TestSetup_ConfiguredBaseBranchMissingFails(t *testing.T) {
	repo := newRepo(t, "main")
	configDir := filepath.Join(t.TempDir(), "config")
	writeConfig(t, configDir, `{"base_branch":"no-such-branch"}`)

	tree, _, err := NewGitWorktree(repo, "missing base", configDir)
	require.NoError(t, err)
	err = tree.Setup()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no-such-branch")
}

// newBaseRefTree builds the worktree of a new session whose branch is to be
// cut from ref (WorktreeSpec.BaseRef), returning it with its branch name.
func newBaseRefTree(t *testing.T, repo, ref string) (*GitWorktree, string) {
	t.Helper()
	tree, branch, err := NewGitWorktreeFromSpec(WorktreeSpec{
		RepoPath:    repo,
		SessionName: "base ref",
		ConfigDir:   filepath.Join(t.TempDir(), "config"),
		BaseRef:     ref,
	})
	require.NoError(t, err)
	return tree, branch
}

// TestSetup_BaseRefCutsTheBranchFromIt: main is ahead of the commit the
// caller names (the watcher's origin/<base>), and the session must start
// at the named commit, with its branch created, and so deleted, by loom.
func TestSetup_BaseRefCutsTheBranchFromIt(t *testing.T) {
	repo := newRepo(t, "main")
	first := revParse(t, repo, "refs/heads/main")
	commitFile(t, repo, "ahead.txt", "unpushed")
	require.NotEqual(t, first, revParse(t, repo, "refs/heads/main"), "precondition: local main is ahead")

	tree, branch := newBaseRefTree(t, repo, first)
	require.NoError(t, tree.Setup())

	assert.Equal(t, first, tree.GetBaseCommitSHA(), "the diff baseline is the named commit")
	assert.Equal(t, first, revParse(t, tree.GetWorktreePath(), "HEAD"))
	assert.NoFileExists(t, filepath.Join(tree.GetWorktreePath(), "ahead.txt"), "the unpushed commit is not in the tree")
	assert.False(t, tree.IsExistingBranch(), "loom created the branch")
	require.NoError(t, tree.Cleanup())
	_, ok := resolveRef(repo, "refs/heads/"+branch, defaultRunner(nil))
	assert.False(t, ok, "a kill deletes the branch this setup created")
}

// TestSetup_BaseRefMustNameACommit: a ref that is not a full commit SHA, or
// names no commit, fails the setup before anything is created. It never
// falls back to the base branch.
func TestSetup_BaseRefMustNameACommit(t *testing.T) {
	repo := newRepo(t, "main")
	first := revParse(t, repo, "refs/heads/main")
	cases := []struct {
		name, ref, want string
	}{
		{"a branch name", "main", "full commit SHA"},
		{"an abbreviated SHA", first[:12], "full commit SHA"},
		{"an option", "--detach", "full commit SHA"},
		{"a SHA no commit has", strings.Repeat("0", 40), "not a commit"},
		{"a tree's SHA", revParse(t, repo, "HEAD^{tree}"), "not a commit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree, branch := newBaseRefTree(t, repo, tc.ref)

			err := tree.Setup()

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NoDirExists(t, tree.GetWorktreePath(), "nothing was created")
			_, ok := resolveRef(repo, "refs/heads/"+branch, defaultRunner(nil))
			assert.False(t, ok, "no branch was created")
		})
	}
}

// pushToOrigin commits name on top of origin/<branch> in a detached worktree
// of clone and pushes it, as a merge agent working in a worktree of the same
// repository does: refs/remotes/origin/<branch> moves here and the local
// branch stays behind. It returns the pushed commit.
func pushToOrigin(t *testing.T, clone, branch, name string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "merge")
	runGit(t, clone, "worktree", "add", "-q", "--detach", wt, "origin/"+branch)
	commitFile(t, wt, name, name)
	runGit(t, wt, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	runGit(t, clone, "worktree", "remove", wt)
	return revParse(t, clone, "refs/remotes/origin/"+branch)
}

// TestResolveBaseCommit_OriginAheadOfTheLocalBranchIsCutFrom: a push from
// another worktree left local main behind origin's, and a new session must
// start from origin's, the one ahead, whether the base is configured or
// detected. Nothing is fetched and the local branch is not moved.
func TestResolveBaseCommit_OriginAheadOfTheLocalBranchIsCutFrom(t *testing.T) {
	for _, configured := range []string{"", "main"} {
		t.Run("configured="+configured, func(t *testing.T) {
			clone := newClone(t, "main")
			local := revParse(t, clone, "refs/heads/main")
			pushed := pushToOrigin(t, clone, "main", "landed.txt")
			require.NotEqual(t, local, pushed, "precondition: origin/main is ahead")

			sha, name, err := ResolveBaseCommit(clone, configured, nil)

			require.NoError(t, err)
			assert.Equal(t, "origin/main", name)
			assert.Equal(t, pushed, sha)
			assert.Equal(t, local, revParse(t, clone, "refs/heads/main"), "the local branch stays where it was")
		})
	}
}

func TestResolveBaseCommit_ALocalBranchAheadOfOriginIsCutFrom(t *testing.T) {
	clone := newClone(t, "main")
	commitFile(t, clone, "unpushed.txt", "unpushed")
	local := revParse(t, clone, "refs/heads/main")
	require.NotEqual(t, revParse(t, clone, "refs/remotes/origin/main"), local)

	sha, name, err := ResolveBaseCommit(clone, "", nil)

	require.NoError(t, err)
	assert.Equal(t, "main", name)
	assert.Equal(t, local, sha)
}

// TestResolveBase_ADivergedBaseKeepsTheLocalBranch: the owner has commits
// origin lacks and origin has commits the owner lacks, so neither is ahead:
// the local branch is kept, as before, and the divergence is reported.
func TestResolveBase_ADivergedBaseKeepsTheLocalBranch(t *testing.T) {
	clone := newClone(t, "main")
	pushed := pushToOrigin(t, clone, "main", "landed.txt")
	commitFile(t, clone, "unpushed.txt", "unpushed")
	local := revParse(t, clone, "refs/heads/main")

	b, err := ResolveBase(clone, "", nil)

	require.NoError(t, err)
	assert.Equal(t, Base{SHA: local, Name: "main", Branch: "main", Local: local, Origin: pushed, Diverged: true}, b)
}

func TestResolveBase_EqualRefsAreTheLocalBranch(t *testing.T) {
	clone := newClone(t, "main")
	tip := revParse(t, clone, "refs/heads/main")

	b, err := ResolveBase(clone, "", nil)

	require.NoError(t, err)
	assert.Equal(t, Base{SHA: tip, Name: "main", Branch: "main", Local: tip, Origin: tip}, b)
}

func TestResolveBase_HEADStandsInForNoBranch(t *testing.T) {
	repo := newRepo(t, "trunk")

	b, err := ResolveBase(repo, "", nil)

	require.NoError(t, err)
	assert.Equal(t, Base{SHA: revParse(t, repo, "HEAD"), Name: "HEAD"}, b)
}

// failingMergeBase fails every `git merge-base` the way a timeout does,
// with an error that is not git's exit status 1.
type failingMergeBase struct{ CommandRunner }

func (r failingMergeBase) Output(c *exec.Cmd) ([]byte, error) {
	if hasArgs(c, "merge-base") {
		return nil, errors.New("signal: killed")
	}
	return r.CommandRunner.Output(c)
}

// TestResolveBaseCommit_AComparisonGitCannotAnswerIsAnError: with both refs
// present and apart, a failed ancestry check is no answer, and guessing
// either side would cut the session from a base nobody chose.
func TestResolveBaseCommit_AComparisonGitCannotAnswerIsAnError(t *testing.T) {
	clone := newClone(t, "main")
	pushToOrigin(t, clone, "main", "landed.txt")

	_, _, err := ResolveBaseCommit(clone, "", failingMergeBase{DefaultRunner()})

	require.Error(t, err)
	assert.ErrorContains(t, err, "compare main with origin/main")
}

func TestSetup_CutsFromOriginWhenItIsAheadOfTheLocalBase(t *testing.T) {
	clone := newClone(t, "main")
	pushed := pushToOrigin(t, clone, "main", "landed.txt")

	tree, _, err := NewGitWorktree(clone, "origin ahead", filepath.Join(t.TempDir(), "config"))
	require.NoError(t, err)
	require.NoError(t, tree.Setup())
	t.Cleanup(func() { _ = tree.Cleanup() })

	assert.Equal(t, pushed, tree.GetBaseCommitSHA(), "the diff baseline is origin's main")
	assert.Equal(t, pushed, revParse(t, tree.GetWorktreePath(), "HEAD"))
	assert.FileExists(t, filepath.Join(tree.GetWorktreePath(), "landed.txt"))
	assert.NoError(t, tree.BaseNotice(), "nothing to report")
}

func TestSetup_ADivergedBaseKeepsTheLocalBranchAndSaysSo(t *testing.T) {
	clone := newClone(t, "main")
	pushToOrigin(t, clone, "main", "landed.txt")
	pushToOrigin(t, clone, "main", "landed-too.txt")
	commitFile(t, clone, "unpushed.txt", "unpushed")
	local := revParse(t, clone, "refs/heads/main")

	tree, _, err := NewGitWorktree(clone, "diverged", filepath.Join(t.TempDir(), "config"))
	require.NoError(t, err)
	require.NoError(t, tree.Setup())
	t.Cleanup(func() { _ = tree.Cleanup() })

	assert.Equal(t, local, tree.GetBaseCommitSHA(), "the local branch, as before")
	assert.Equal(t, local, revParse(t, tree.GetWorktreePath(), "HEAD"))
	note := tree.BaseNotice()
	require.Error(t, note)
	assert.Equal(t, "main has diverged from origin/main (1 commit only here, 2 commits only on origin): the session was cut from main, without origin/main's 2 commits", note.Error())
}

// TestSetup_ADivergedBaseSaysNothingForANamedBaseRef: the caller chose the
// commit (the watcher's origin/<base>), so where main stands is not news.
func TestSetup_ADivergedBaseSaysNothingForANamedBaseRef(t *testing.T) {
	clone := newClone(t, "main")
	pushed := pushToOrigin(t, clone, "main", "landed.txt")
	commitFile(t, clone, "unpushed.txt", "unpushed")

	tree, _ := newBaseRefTree(t, clone, pushed)
	require.NoError(t, tree.Setup())
	t.Cleanup(func() { _ = tree.Cleanup() })

	assert.Equal(t, pushed, tree.GetBaseCommitSHA())
	assert.NoError(t, tree.BaseNotice())
}
