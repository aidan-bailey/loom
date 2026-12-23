package git

import (
	"os"
	"os/exec"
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

	got, err := g.Land("")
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

	got, err := g.Land("")
	require.NoError(t, err)
	assert.Equal(t, revParse(t, tree, "HEAD"), got.Head)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
	assert.Equal(t, oldBase, revParse(t, repo, "HEAD"))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_LandsTheHeadItWasGivenWhenItIsTheTip(t *testing.T) {
	g, repo, tree := landFixture(t)
	tip := revParse(t, tree, "HEAD")

	got, err := g.Land(tip)
	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: tip}, got)
	assert.Equal(t, tip, revParse(t, repo, "refs/heads/main"))
}

// TestLand_RefusesAHeadThatIsNotTheTipAndChangesNothing: the agent committed
// after the owner read the diff, so the branch's tip is not the head they
// reviewed; landing it would land, and run the post-merge hook on, work
// nobody read.
func TestLand_RefusesAHeadThatIsNotTheTipAndChangesNothing(t *testing.T) {
	g, repo, tree := landFixture(t)
	reviewed := revParse(t, tree, "HEAD")
	commitFile(t, tree, "later.txt", "later")
	tip := revParse(t, tree, "HEAD")
	before := revParse(t, repo, "refs/heads/main")

	_, err := g.Land(reviewed)
	require.Error(t, err)
	assert.ErrorContains(t, err, "the branch moved since it was reviewed: its tip is "+tip[:12]+", not "+reviewed[:12])
	unchanged(t, repo, before)
	assert.Equal(t, tip, revParse(t, repo, "refs/heads/s"), "the session branch stays where the agent put it")
	assert.Empty(t, gitOut(t, repo, "status", "--porcelain"))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

// branchMovingRunner has the agent commit on the session branch just before
// the merge runs, after Land resolved the tip it compares.
type branchMovingRunner struct {
	CommandRunner
	t    *testing.T
	tree string
	done bool
}

func (r *branchMovingRunner) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	if !r.done && hasArgs(c, "merge", "--ff-only") {
		r.done = true
		commitFile(r.t, r.tree, "later.txt", "later")
	}
	return r.CommandRunner.CombinedOutput(c)
}

// TestLand_LandsTheHeadItComparedNotALaterTip: a commit that lands on the
// branch between the comparison and the merge stays off the base, as the
// commit compared is the one fast-forwarded to.
func TestLand_LandsTheHeadItComparedNotALaterTip(t *testing.T) {
	g, repo, tree := landFixture(t)
	reviewed := revParse(t, tree, "HEAD")
	g.runner = &branchMovingRunner{CommandRunner: g.runner, t: t, tree: tree}

	got, err := g.Land(reviewed)
	require.NoError(t, err)
	assert.Equal(t, reviewed, got.Head)
	assert.Equal(t, reviewed, revParse(t, repo, "refs/heads/main"))
	assert.NotEqual(t, reviewed, revParse(t, repo, "refs/heads/s"), "the agent's later commit is on the branch")
	assert.NoFileExists(t, filepath.Join(repo, "later.txt"))
}

func TestBranchTip_IsTheSessionBranchsTip(t *testing.T) {
	g, repo, tree := landFixture(t)

	got, err := g.BranchTip()
	require.NoError(t, err)
	assert.Equal(t, revParse(t, repo, "refs/heads/s"), got)
	assert.Len(t, got, 40)

	commitFile(t, tree, "later.txt", "later")
	got, err = g.BranchTip()
	require.NoError(t, err)
	assert.Equal(t, revParse(t, tree, "HEAD"), got)
}

func TestBranchTip_AMissingBranchIsAnError(t *testing.T) {
	g, repo, tree := landFixture(t)
	g = NewGitWorktreeFromStorage(repo, tree, "s", "gone", g.GetBaseCommitSHA(), false, t.TempDir())

	_, err := g.BranchTip()
	assert.ErrorContains(t, err, "resolve the session branch")
}

func TestLand_RefusesUncommittedWorkInTheSessionAndChangesNothing(t *testing.T) {
	g, repo, tree := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(tree, "b.txt"), []byte("b"), 0644))

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 1 uncommitted file: commit them first")

	require.NoError(t, os.WriteFile(filepath.Join(tree, "a.txt"), []byte("a2"), 0644))
	_, err = g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 2 uncommitted files: commit them first")

	unchanged(t, repo, before)
	assert.Equal(t, "b", readFile(t, filepath.Join(tree, "b.txt")))
	assert.Equal(t, "a2", readFile(t, filepath.Join(tree, "a.txt")))
}

func TestLand_CountsUntrackedFilesWhateverTheUsersStatusConfigSays(t *testing.T) {
	g, repo, tree := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "config", "status.showUntrackedFiles", "no")
	require.NoError(t, os.WriteFile(filepath.Join(tree, "u.txt"), []byte("u"), 0644))

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "the worktree has 1 uncommitted file: commit them first")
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
	// The budget is wide enough for the sandbox's slow git calls yet shorter
	// than the hook, so only the merge's own deadline lets it finish.
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nsleep 3\n"), 0755))
	old := gitTimeout
	gitTimeout = 2 * time.Second
	t.Cleanup(func() { gitTimeout = old })

	got, err := g.Land("")
	require.NoError(t, err)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
}

func TestLand_IgnoredFilesInTheSessionDoNotBlock(t *testing.T) {
	g, _, tree := landFixture(t)
	commitFile(t, tree, ".gitignore", "build/\n")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "build"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tree, "build", "out"), []byte("x"), 0644))

	_, err := g.Land("")
	require.NoError(t, err)
}

func TestLand_RefusesWhenTheBaseMoved(t *testing.T) {
	g, repo, tree := landFixture(t)
	commitFile(t, repo, "m.txt", "m")
	before := revParse(t, repo, "refs/heads/main")
	treeHead := revParse(t, tree, "HEAD")

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "the branch is behind main: merge main into the session first")
	unchanged(t, repo, before)
	assert.Equal(t, treeHead, revParse(t, tree, "HEAD"))
}

func TestLand_RefusesADirtyBaseCheckout(t *testing.T) {
	g, repo, _ := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed"), 0644))

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "main is checked out at ")
	assert.ErrorContains(t, err, " with uncommitted changes")
	unchanged(t, repo, before)
	assert.Equal(t, "changed", readFile(t, filepath.Join(repo, "README.md")))
}

func TestLand_UntrackedFilesInTheBaseCheckout(t *testing.T) {
	g, repo, _ := landFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "other.txt"), []byte("o"), 0644))
	_, err := g.Land("")
	require.NoError(t, err)

	g, repo, _ = landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("mine"), 0644))
	_, err = g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "fast-forward main at ")
	unchanged(t, repo, before)
	assert.Equal(t, "mine", readFile(t, filepath.Join(repo, "a.txt")))
}

// ownersSecret puts an ignored secret.env holding the owner's text into the
// repo's checkout and, with tracked, commits a file of that name on the branch
// checked out at tree, as `git add -f` does. It returns the owner's path.
func ownersSecret(t *testing.T, repo, tree string, tracked bool) string {
	t.Helper()
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	require.NoError(t, os.MkdirAll(filepath.Dir(exclude), 0755))
	require.NoError(t, os.WriteFile(exclude, []byte("secret.env\n"), 0644))
	mine := filepath.Join(repo, "secret.env")
	require.NoError(t, os.WriteFile(mine, []byte("the owner's"), 0600))
	require.Empty(t, gitOut(t, repo, "status", "--porcelain"), "the owner's file is ignored")
	if tracked {
		require.NoError(t, os.WriteFile(filepath.Join(tree, "secret.env"), []byte("the branch's"), 0644))
		runGit(t, tree, "add", "-f", "secret.env")
		runGit(t, tree, "commit", "-qm", "track secret.env")
	}
	return mine
}

// TestLand_RefusesToOverwriteAnIgnoredFileOfTheOwners: git merge overwrites
// an ignored file by default, and neither tree's status shows one.
func TestLand_RefusesToOverwriteAnIgnoredFileOfTheOwners(t *testing.T) {
	g, repo, tree := landFixture(t)
	mine := ownersSecret(t, repo, tree, true)
	before := revParse(t, repo, "refs/heads/main")

	_, err := g.Land("")

	require.Error(t, err)
	assert.ErrorContains(t, err, "fast-forward main at ")
	assert.ErrorContains(t, err, "secret.env")
	unchanged(t, repo, before)
	assert.Equal(t, "the owner's", readFile(t, mine))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_AnIgnoredFileTheBranchDoesNotTrackDoesNotBlock(t *testing.T) {
	g, repo, tree := landFixture(t)
	mine := ownersSecret(t, repo, tree, false)

	got, err := g.Land("")

	require.NoError(t, err)
	assert.Equal(t, got.Head, revParse(t, repo, "refs/heads/main"))
	assert.Equal(t, "the owner's", readFile(t, mine))
}

func TestLand_AlreadyLandedAnswersWithoutChange(t *testing.T) {
	g, repo, tree := landFixture(t)
	tip := revParse(t, tree, "HEAD")

	_, err := g.Land("")
	require.NoError(t, err)
	got, err := g.Land("")
	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: tip, Already: true}, got)

	commitFile(t, repo, "n.txt", "n")
	before := revParse(t, repo, "refs/heads/main")
	got, err = g.Land("")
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

	_, err := g.Land("")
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

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "has no local base branch to land on")
	assert.False(t, localBranchExists(t, repo, "release"))
}

// rebaseMainInTheCheckout leaves the repo's checkout mid-rebase of main with a
// conflict, and returns a session on a branch cut from main's tip.
func rebaseMainInTheCheckout(t *testing.T) (g *GitWorktree, repo string) {
	t.Helper()
	repo = newRepo(t, "main")
	base0 := revParse(t, repo, "HEAD")
	commitFile(t, repo, "c.txt", "one")
	base := revParse(t, repo, "HEAD")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-b", "s", tree)
	commitFile(t, tree, "a.txt", "a")
	g = NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, t.TempDir())

	runGit(t, repo, "branch", "up", base0)
	other := filepath.Join(t.TempDir(), "up")
	runGit(t, repo, "worktree", "add", other, "up")
	commitFile(t, other, "c.txt", "two")
	rebase := exec.Command("git", "-C", repo, "rebase", "up")
	require.Error(t, rebase.Run(), "the rebase must stop on its conflict")
	require.Equal(t, base, revParse(t, repo, "refs/heads/main"))
	return g, repo
}

func TestLand_RefusesABaseBeingRebasedInTheOwnersCheckout(t *testing.T) {
	g, repo := rebaseMainInTheCheckout(t)
	before := revParse(t, repo, "refs/heads/main")
	headBefore := revParse(t, repo, "HEAD")

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "main is being rebased or bisected at ")
	unchanged(t, repo, before)
	assert.Equal(t, headBefore, revParse(t, repo, "HEAD"))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_RefusesABaseBeingBisectedOnADetachedHead(t *testing.T) {
	g, repo, _ := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "checkout", "-q", "--detach")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "BISECT_START"), []byte("main\n"), 0644))

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "main is being rebased or bisected at ")
	unchanged(t, repo, before)
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_ADetachedCheckoutThatIsNotRebasingDoesNotBlock(t *testing.T) {
	g, repo, _ := landFixture(t)
	runGit(t, repo, "checkout", "-q", "--detach")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "BISECT_START"), []byte("other\n"), 0644))

	_, err := g.Land("")
	require.NoError(t, err)
}

func TestLand_RefusesASessionNotCutFromTheBase(t *testing.T) {
	repo := newRepo(t, "main")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "checkout", "-q", "-b", "elsewhere")
	commitFile(t, repo, "e.txt", "e")
	cutFrom := revParse(t, repo, "HEAD")
	runGit(t, repo, "worktree", "add", "-b", "s", tree, "elsewhere")
	commitFile(t, tree, "a.txt", "a")
	runGit(t, repo, "checkout", "-q", "main")
	before := revParse(t, repo, "refs/heads/main")
	g := NewGitWorktreeFromStorage(repo, tree, "s", "s", cutFrom, false, t.TempDir())

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "the session was not cut from main")
	unchanged(t, repo, before)
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestLand_RefusesAnOriginHeadBaseThatExistsOnlyOnOrigin(t *testing.T) {
	repo := newClone(t, "main", "release")
	runGit(t, repo, "remote", "set-head", "origin", "release")
	base := revParse(t, repo, "refs/remotes/origin/release")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-b", "s", tree, "origin/release")
	commitFile(t, tree, "a.txt", "a")
	mainBefore := revParse(t, repo, "refs/heads/main")
	g := NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, t.TempDir())

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "has no local base branch to land on")
	assert.False(t, localBranchExists(t, repo, "release"))
	unchanged(t, repo, mainBefore)
}

// movingRunner advances main in the owner's checkout just before the merge
// runs, as an owner commit in the window would.
type movingRunner struct {
	CommandRunner
	t    *testing.T
	repo string
	tip  string
	done bool
}

func (r *movingRunner) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	if !r.done && hasArgs(c, "merge", "--ff-only") {
		r.done = true
		runGit(r.t, r.repo, "merge", "--ff-only", r.tip)
		commitFile(r.t, r.repo, "later.txt", "later")
	}
	return r.CommandRunner.CombinedOutput(c)
}

func TestLand_ReportsWhereTheBaseIsWhenItMovedPastTheTipMeanwhile(t *testing.T) {
	g, repo, tree := landFixture(t)
	g.runner = &movingRunner{CommandRunner: g.runner, t: t, repo: repo, tip: revParse(t, tree, "HEAD")}

	got, err := g.Land("")
	require.NoError(t, err)
	assert.Equal(t, revParse(t, repo, "refs/heads/main"), got.Head)
	assert.NotEqual(t, revParse(t, tree, "HEAD"), got.Head)
}

// casRacer moves main to a commit of the owner's just before Land's
// update-ref runs, as a push or a commit elsewhere in the window would.
type casRacer struct {
	CommandRunner
	t     *testing.T
	repo  string
	moved string
}

func (r *casRacer) race(c *exec.Cmd) {
	if r.moved != "" || !hasArgs(c, "update-ref", "refs/heads/main") {
		return
	}
	commitFile(r.t, r.repo, "owner.txt", "owner")
	r.moved = revParse(r.t, r.repo, "HEAD")
	runGit(r.t, r.repo, "update-ref", "refs/heads/main", r.moved)
}

func (r *casRacer) Output(c *exec.Cmd) ([]byte, error) {
	r.race(c)
	return r.CommandRunner.Output(c)
}

func (r *casRacer) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	r.race(c)
	return r.CommandRunner.CombinedOutput(c)
}

// TestLand_RefusesWhenTheBaseMovesBeforeItsRefIsWritten: with the base
// checked out nowhere, the update-ref names the tip Land read, so a base
// moved since fails the compare-and-swap and stays where its mover put it.
func TestLand_RefusesWhenTheBaseMovesBeforeItsRefIsWritten(t *testing.T) {
	g, repo, tree := landFixture(t)
	runGit(t, repo, "checkout", "-q", "--detach")
	tip := revParse(t, tree, "HEAD")
	racer := &casRacer{CommandRunner: g.runner, t: t, repo: repo}
	g.runner = racer

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "move main: ")
	require.NotEmpty(t, racer.moved, "the race ran")
	unchanged(t, repo, racer.moved)
	assert.Equal(t, racer.moved, revParse(t, repo, "HEAD"), "the owner's checkout is where they left it")
	assert.Equal(t, tip, revParse(t, repo, "refs/heads/s"), "the session's branch is where it was")
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
	assert.Empty(t, gitOut(t, tree, "status", "--porcelain"))
}

// brokenAncestry answers every `merge-base --is-ancestor` as git does for a
// revision it can't read: exit status 128, which is no answer.
type brokenAncestry struct {
	CommandRunner
	repo string
}

func (r *brokenAncestry) Output(c *exec.Cmd) ([]byte, error) {
	if hasArgs(c, "merge-base", "--is-ancestor") {
		c = exec.Command("git", "-C", r.repo, "merge-base", "--is-ancestor", "no-such-revision", "HEAD")
	}
	return r.CommandRunner.Output(c)
}

// TestLand_AnAncestryCheckGitCannotAnswerIsAnErrorNotANo: only exit status 1
// is git's "not an ancestor"; any other failure refuses the landing with the
// comparison it could not make, never as "behind" or "already landed".
func TestLand_AnAncestryCheckGitCannotAnswerIsAnErrorNotANo(t *testing.T) {
	g, repo, tree := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	tip := revParse(t, tree, "HEAD")
	g.runner = &brokenAncestry{CommandRunner: g.runner, repo: repo}

	got, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "compare ", "the comparison git could not make")
	assert.ErrorContains(t, err, "exit status 128")
	assert.NotContains(t, err.Error(), "behind")
	assert.Equal(t, Landing{}, got)
	unchanged(t, repo, before)
	assert.Equal(t, tip, revParse(t, repo, "refs/heads/s"), "the session's branch is where it was")
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
	assert.Empty(t, gitOut(t, repo, "status", "--porcelain"))
	assert.Empty(t, gitOut(t, tree, "status", "--porcelain"))
}

func TestLand_RefusesWhenTheBaseIsNoLongerCheckedOut(t *testing.T) {
	g, repo, _ := landFixture(t)
	before := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "branch", "other")
	g.runner = &switchingRunner{CommandRunner: g.runner, t: t, repo: repo}

	_, err := g.Land("")
	require.Error(t, err)
	assert.ErrorContains(t, err, "main is no longer checked out at ")
	unchanged(t, repo, before)
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
	assert.Equal(t, "refs/heads/other", gitOut(t, repo, "symbolic-ref", "HEAD"))
}

// switchingRunner has the owner switch the checkout to "other" just before
// Land re-reads which branch is checked out.
type switchingRunner struct {
	CommandRunner
	t    *testing.T
	repo string
}

func (r *switchingRunner) Output(c *exec.Cmd) ([]byte, error) {
	if hasArgs(c, "symbolic-ref", "-q", "HEAD") {
		runGit(r.t, r.repo, "checkout", "-q", "other")
	}
	return r.CommandRunner.Output(c)
}

func hasArgs(c *exec.Cmd, args ...string) bool {
	for _, want := range args {
		found := false
		for _, a := range c.Args {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// envRecorder notes the environment of every status command Land runs.
type envRecorder struct {
	CommandRunner
	statusEnvs [][]string
}

func (r *envRecorder) Output(c *exec.Cmd) ([]byte, error) {
	if hasArgs(c, "status") {
		r.statusEnvs = append(r.statusEnvs, c.Env)
	}
	return r.CommandRunner.Output(c)
}

func TestLand_StatusReadsTakeNoOptionalLocks(t *testing.T) {
	g, _, _ := landFixture(t)
	rec := &envRecorder{CommandRunner: g.runner}
	g.runner = rec

	_, err := g.Land("")
	require.NoError(t, err)
	require.Len(t, rec.statusEnvs, 2, "the session's status and the base checkout's")
	for _, env := range rec.statusEnvs {
		assert.Contains(t, env, "GIT_OPTIONAL_LOCKS=0")
	}
}

// mergeRecorder notes the arguments of the merge Land runs.
type mergeRecorder struct {
	CommandRunner
	merges [][]string
}

func (r *mergeRecorder) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	if hasArgs(c, "merge") {
		r.merges = append(r.merges, c.Args)
	}
	return r.CommandRunner.CombinedOutput(c)
}

// TestLand_TheMergeNeverAutostashes: with merge.autoStash set, a change made
// in the owner's checkout after the dirty check would be stashed by the merge
// and could fail to pop.
func TestLand_TheMergeNeverAutostashes(t *testing.T) {
	g, repo, _ := landFixture(t)
	runGit(t, repo, "config", "merge.autoStash", "true")
	rec := &mergeRecorder{CommandRunner: g.runner}
	g.runner = rec

	_, err := g.Land("")
	require.NoError(t, err)
	require.Len(t, rec.merges, 1)
	assert.Contains(t, rec.merges[0], "--no-autostash")
}

// originAheadSession is a clone whose origin/main a push from another
// worktree left ahead of local main (checked out in the clone), and a new
// session cut there through Setup, as Instance.Start cuts one, with one
// commit of its own. It returns the session, the clone and the pushed
// commit.
func originAheadSession(t *testing.T) (g *GitWorktree, clone, pushed string) {
	t.Helper()
	clone = newClone(t, "main")
	pushed = pushToOrigin(t, clone, "main", "landed.txt")
	g, _, err := NewGitWorktree(clone, "s", filepath.Join(t.TempDir(), "config"))
	require.NoError(t, err)
	require.NoError(t, g.Setup())
	t.Cleanup(func() { _ = g.Cleanup() })
	require.Equal(t, pushed, g.GetBaseCommitSHA(), "precondition: cut from origin's main")
	commitFile(t, g.GetWorktreePath(), "a.txt", "a")
	return g, clone, pushed
}

// TestLand_LandsASessionCutFromOriginAheadOfTheLocalBase: the session came
// from main's history, origin's copy of it, and local main is behind it, so
// the fast-forward takes local main past origin's commits to the session's
// tip.
func TestLand_LandsASessionCutFromOriginAheadOfTheLocalBase(t *testing.T) {
	g, clone, _ := originAheadSession(t)
	tip := revParse(t, g.GetWorktreePath(), "HEAD")

	got, err := g.Land(tip)

	require.NoError(t, err)
	assert.Equal(t, Landing{Base: "main", Head: tip}, got)
	assert.Equal(t, tip, revParse(t, clone, "refs/heads/main"))
	assert.FileExists(t, filepath.Join(clone, "landed.txt"), "origin's commit came along")
	assert.FileExists(t, filepath.Join(clone, "a.txt"))
}

// TestLand_ASessionCutFromOriginIsBehindALocalBaseThatDivergedFromIt: the
// owner committed on local main after the cut, so no fast-forward exists,
// and the refusal says what to do rather than that the session came from
// elsewhere.
func TestLand_ASessionCutFromOriginIsBehindALocalBaseThatDivergedFromIt(t *testing.T) {
	g, clone, _ := originAheadSession(t)
	commitFile(t, clone, "owner.txt", "owner")
	before := revParse(t, clone, "refs/heads/main")

	_, err := g.Land("")

	require.Error(t, err)
	assert.ErrorContains(t, err, "the branch is behind main: merge main into the session first")
	unchanged(t, clone, before)
}

// TestLand_RefusesASessionCutFromNeitherTheLocalBaseNorOrigins: with origin
// present, a start on neither main is still a session from elsewhere.
func TestLand_RefusesASessionCutFromNeitherTheLocalBaseNorOrigins(t *testing.T) {
	clone := newClone(t, "main")
	pushToOrigin(t, clone, "main", "landed.txt")
	runGit(t, clone, "checkout", "-q", "-b", "elsewhere")
	commitFile(t, clone, "e.txt", "e")
	cutFrom := revParse(t, clone, "HEAD")
	runGit(t, clone, "checkout", "-q", "main")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, clone, "worktree", "add", "-b", "s", tree, "elsewhere")
	commitFile(t, tree, "a.txt", "a")
	before := revParse(t, clone, "refs/heads/main")
	g := NewGitWorktreeFromStorage(clone, tree, "s", "s", cutFrom, false, t.TempDir())

	_, err := g.Land("")

	require.Error(t, err)
	assert.ErrorContains(t, err, "the session was not cut from main")
	unchanged(t, clone, before)
}
