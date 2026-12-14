package git

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pushBranchFromAnotherClone adds a commit (file, with its name as content)
// to origin's branch from a second clone, and returns that commit's SHA.
// clone's own refs/remotes/origin/<branch> stays where it was: stale.
func pushBranchFromAnotherClone(t *testing.T, clone, branch, file string) string {
	t.Helper()
	tmp := filepath.Dir(clone)
	pusher := filepath.Join(tmp, "pusher-"+file)
	runGit(t, tmp, "clone", "--branch", branch, "origin.git", pusher)
	runGit(t, pusher, "config", "user.email", "test@example.com")
	runGit(t, pusher, "config", "user.name", "Test")
	commitFile(t, pusher, file, file)
	runGit(t, pusher, "push", "origin", branch)
	return revParse(t, pusher, "HEAD")
}

// refusalOf is err as a *BranchRefusal, failing the test when it is not one.
func refusalOf(t *testing.T, err error) *BranchRefusal {
	t.Helper()
	var r *BranchRefusal
	require.True(t, errors.As(err, &r), "want a *BranchRefusal, got %v", err)
	return r
}

// argRecorder runs git for real and keeps each command's arguments.
type argRecorder struct {
	mu   sync.Mutex
	args [][]string
}

func (r *argRecorder) runner() CommandRunner {
	keep := func(c *exec.Cmd) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.args = append(r.args, slices.Clone(c.Args))
	}
	real := internalexec.Default{}
	return cmd_test.MockCmdExec{
		RunFunc:            func(c *exec.Cmd) error { keep(c); return real.Run(c) },
		OutputFunc:         func(c *exec.Cmd) ([]byte, error) { keep(c); return real.Output(c) },
		CombinedOutputFunc: func(c *exec.Cmd) ([]byte, error) { keep(c); return real.CombinedOutput(c) },
	}
}

// ran reports whether any command had sub as one of its arguments.
func (r *argRecorder) ran(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.args {
		if slices.Contains(a, sub) {
			return true
		}
	}
	return false
}

func TestPrepareBranch_RefusesAnInvalidNameBeforeAnyGit(t *testing.T) {
	repo := newRepo(t, "main")
	for _, name := range []string{"-x", "", "a..b", "has space", "feat~1"} {
		rec := &argRecorder{}

		err := PrepareBranch(repo, name, "", rec.runner())

		r := refusalOf(t, err)
		assert.Equal(t, BranchInvalid, r.Kind, "%q", name)
		assert.Equal(t, "branch: not a valid branch name", r.Error(), "%q", name)
		for _, a := range rec.args {
			assert.Contains(t, a, "check-ref-format", "%q: only the name check ran, not %v", name, a)
		}
	}
}

func TestPrepareBranch_AnOriginOnlyBranchIsFetchedAndLeftForSetupToTrack(t *testing.T) {
	clone := newClone(t, "main", "feat")
	tip := pushBranchFromAnotherClone(t, clone, "feat", "newer.txt")
	require.NotEqual(t, tip, revParse(t, clone, "refs/remotes/origin/feat"))

	require.NoError(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, tip, revParse(t, clone, "refs/remotes/origin/feat"), "origin's copy as it is now")
	assert.False(t, localBranchExists(t, clone, "feat"), "Setup makes the local branch")
}

func TestPrepareBranch_ALocalCopyBehindOriginIsFastForwarded(t *testing.T) {
	clone := newClone(t, "main", "feat")
	runGit(t, clone, "branch", "feat", "origin/feat")
	tip := pushBranchFromAnotherClone(t, clone, "feat", "newer.txt")

	require.NoError(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, tip, revParse(t, clone, "refs/heads/feat"))
}

func TestPrepareBranch_ALocalCopyAheadOfOriginIsLeftAsItIs(t *testing.T) {
	clone := newClone(t, "main", "feat")
	runGit(t, clone, "branch", "feat", "origin/feat")
	runGit(t, clone, "checkout", "feat")
	commitFile(t, clone, "local.txt", "local")
	runGit(t, clone, "checkout", "main")
	local := revParse(t, clone, "refs/heads/feat")

	require.NoError(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, local, revParse(t, clone, "refs/heads/feat"), "its unpushed commit is kept")
}

func TestPrepareBranch_RefusesADivergedBranchAndChangesNothing(t *testing.T) {
	clone := newClone(t, "main", "feat")
	runGit(t, clone, "branch", "feat", "origin/feat")
	runGit(t, clone, "checkout", "feat")
	commitFile(t, clone, "local.txt", "local")
	runGit(t, clone, "checkout", "main")
	local := revParse(t, clone, "refs/heads/feat")
	remote := pushBranchFromAnotherClone(t, clone, "feat", "newer.txt")

	r := refusalOf(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, BranchDiverged, r.Kind)
	assert.Equal(t, fmt.Sprintf("branch feat has diverged from origin/feat (local %s, origin %s)", local[:12], remote[:12]), r.Error())
	assert.Equal(t, local, revParse(t, clone, "refs/heads/feat"), "nothing moved")
}

func TestPrepareBranch_RefusesABranchCheckedOutAnywhere(t *testing.T) {
	t.Run("a linked worktree", func(t *testing.T) {
		repo := newRepo(t, "main")
		branchWithCommits(t, repo, "main", "feat", 1)
		tree := filepath.Join(t.TempDir(), "tree")
		runGit(t, repo, "worktree", "add", tree, "feat")
		tree, err := filepath.EvalSymlinks(tree)
		require.NoError(t, err)

		r := refusalOf(t, PrepareBranch(repo, "feat", "", nil))

		assert.Equal(t, BranchCheckedOut, r.Kind)
		assert.Equal(t, "branch feat is checked out at "+tree, r.Error())
	})
	t.Run("the repository's own checkout", func(t *testing.T) {
		repo := newRepo(t, "main")
		branchWithCommits(t, repo, "main", "feat", 1)
		runGit(t, repo, "checkout", "feat")
		root, err := filepath.EvalSymlinks(repo)
		require.NoError(t, err)

		r := refusalOf(t, PrepareBranch(repo, "feat", "", nil))

		assert.Equal(t, BranchCheckedOut, r.Kind)
		assert.Equal(t, "branch feat is checked out at "+root, r.Error())
	})
}

func TestPrepareBranch_RefusesABranchBeingRebasedOrBisected(t *testing.T) {
	repo := newRepo(t, "main")
	branchWithCommits(t, repo, "main", "feat", 0)
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", tree, "feat")
	commitFile(t, tree, "c.txt", "feat's")
	commitFile(t, repo, "c.txt", "main's")
	require.Error(t, exec.Command("git", "-C", tree, "rebase", "main").Run(), "the rebase must stop on its conflict")
	tree, err := filepath.EvalSymlinks(tree)
	require.NoError(t, err)
	require.NotContains(t, gitOut(t, repo, "worktree", "list", "--porcelain"), "branch refs/heads/feat", "git lists the tree as detached")

	r := refusalOf(t, PrepareBranch(repo, "feat", "", nil))

	assert.Equal(t, BranchCheckedOut, r.Kind)
	assert.Equal(t, "branch feat is being rebased or bisected at "+tree, r.Error())
}

func TestPrepareBranch_RefusesAnEmptyRepositoryPathBeforeAnyGit(t *testing.T) {
	rec := &argRecorder{}

	err := PrepareBranch("", "feat", "", rec.runner())

	require.Error(t, err)
	assert.Empty(t, rec.args, "git would run in the daemon's own directory")
}

func TestPrepareBranch_RefusesTheBaseBranch(t *testing.T) {
	clone := newClone(t, "main", "develop")

	r := refusalOf(t, PrepareBranch(clone, "main", "", nil))
	assert.Equal(t, BranchIsBase, r.Kind)
	assert.Equal(t, "branch main is the workspace's base branch", r.Error())

	r = refusalOf(t, PrepareBranch(clone, "develop", "develop", nil))
	assert.Equal(t, BranchIsBase, r.Kind, "a configured base found only on origin")
	assert.Equal(t, "branch develop is the workspace's base branch", r.Error())

	r = refusalOf(t, PrepareBranch(clone, "main", "develop", nil))
	assert.Equal(t, BranchCheckedOut, r.Kind, "main is not the base once develop is: it is refused for being checked out")
}

func TestPrepareBranch_AnUnresolvableBaseIsRefused(t *testing.T) {
	clone := newClone(t, "main", "feat")

	r := refusalOf(t, PrepareBranch(clone, "feat", "nope", nil))

	assert.Equal(t, BranchBaseUnresolved, r.Kind)
	assert.Contains(t, r.Error(), `branch: the workspace's base branch can't be resolved: configured base branch "nope" not found`)
}

func TestPrepareBranch_AStaleRemoteTrackingRefOfABranchOriginDeletedIsNotFound(t *testing.T) {
	clone := newClone(t, "main", "feat")
	runGit(t, filepath.Join(filepath.Dir(clone), "origin.git"), "branch", "-D", "feat")
	revParse(t, clone, "refs/remotes/origin/feat") // still in the clone

	r := refusalOf(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, BranchNotFound, r.Kind)
	assert.Equal(t, "branch: no such branch locally or on origin", r.Error())
}

func TestPrepareBranch_WithNoOriginTheLocalBranchIsUsed(t *testing.T) {
	repo := newRepo(t, "main")
	branchWithCommits(t, repo, "main", "feat", 1)
	tip := revParse(t, repo, "feat")
	rec := &argRecorder{}

	require.NoError(t, PrepareBranch(repo, "feat", "", rec.runner()))

	assert.False(t, rec.ran("fetch"), "no origin, no fetch")
	assert.Equal(t, tip, revParse(t, repo, "feat"))
}

func TestPrepareBranch_AFailedFetchNamesNoURL(t *testing.T) {
	clone := newClone(t, "main", "feat")
	runGit(t, clone, "remote", "set-url", "origin", "https://user:s3cret@127.0.0.1:1/x.git")

	r := refusalOf(t, PrepareBranch(clone, "feat", "", nil))

	assert.Equal(t, BranchFetchFailed, r.Kind)
	assert.Equal(t, "branch: the fetch of origin/feat failed (see serve.log)", r.Error())
	assert.NotContains(t, r.Error(), "s3cret")
}

func TestPrepareBranch_ANameNowhereIsNotFound(t *testing.T) {
	clone := newClone(t, "main", "feat")
	for _, name := range []string{"nope", "origin/feat"} {
		r := refusalOf(t, PrepareBranch(clone, name, "", nil))

		assert.Equal(t, BranchNotFound, r.Kind, name)
	}
}
