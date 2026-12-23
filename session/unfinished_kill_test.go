package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nextStart is what a daemon that starts now finds of f's worktree, with no
// record of the session: every save during a kill leaves it out.
func (f *killFixture) nextStart() (OrphanCandidate, bool) {
	f.t.Helper()
	got, err := DiscoverOrphans(f.inst.ConfigDir, nil, internalexec.Default{})
	require.NoError(f.t, err)
	for _, c := range got {
		if c.WorktreePath == f.wt {
			return c, true
		}
	}
	return OrphanCandidate{}, false
}

// TestKill_CutShortIsOfferedForReview: a kill can wait for its repository's
// lock, or snapshot, for longer than a stopping daemon waits for it. The next
// start then found a tree without a record, and deleted it when it read
// clean, which a tree with work nested in it does.
func TestKill_CutShortIsOfferedForReview(t *testing.T) {
	t.Run("while it waits for the lock", func(t *testing.T) {
		isolateOrphanTmux(t)
		f := newKillFixture(t)
		tip := f.commit(f.wt, "one.txt", "one\n")
		gitIn(t, f.repo, "branch", "holder", tip)
		before, found := f.nextStart()
		require.True(t, found)
		require.Equal(t, DisposeClean, before.Disposition(), "fixture: the tree reads clean")
		waited := killLockWaited(t)
		unlock := f.inst.getGitWorktree().LockForKill()

		kill := f.killInBackground()
		at := first(t, waited, kill.done)
		cut, found := f.nextStart()
		mark, _ := git.ReadLeftMark(f.wt)
		unlock()
		<-kill.done

		assert.Equal(t, 0, at, "the kill waits for the lock")
		assert.True(t, found)
		assert.Equal(t, DisposeReview, cut.Disposition())
		assert.Equal(t, git.LeftMark{Why: "a kill of it did not finish", Repo: f.repo, Branch: f.branch, Head: tip}, mark)
		assert.NoError(t, kill.err)
		assert.NoDirExists(t, f.wt)
		_, left := git.ReadLeftMark(f.wt)
		assert.False(t, left, "the marker goes with the tree")
	})

	t.Run("a cleanup that fails", func(t *testing.T) {
		f := newKillFixture(t)
		f.recordOn(f.branch, gitFailing{"branch", "-D"})
		require.Error(t, f.inst.Kill())
		f.recordOn(f.branch, nil)
		require.NoError(t, f.inst.Kill(), "the retry")
		_, left := git.ReadLeftMark(f.wt)
		assert.False(t, left)
	})

	t.Run("a tree that is gone already", func(t *testing.T) {
		f := newKillFixture(t)
		require.NoError(t, os.RemoveAll(f.wt))
		unlock := f.inst.getGitWorktree().LockForKill()
		waited := killLockWaited(t)
		kill := f.killInBackground()
		first(t, waited, kill.done)
		_, marked := git.ReadLeftMark(f.wt)
		unlock()
		<-kill.done
		assert.False(t, marked, "there is nothing to mark")
		assert.NoError(t, kill.err)
	})
}

// TestKill_AMarkerThatCannotBeWritten: the marker only protects the tree, so
// a kill that can't write one goes on.
func TestKill_AMarkerThatCannotBeWritten(t *testing.T) {
	f := newKillFixture(t)
	require.NoError(t, os.Mkdir(f.wt+".loom-left", 0o755)) // in the marker's way

	require.NoError(t, f.inst.Kill())

	assert.NoDirExists(t, f.wt)
	assert.Empty(t, branchTip(t, f.repo, f.branch))
}

// beforeWorktreeList is the real git, with a call before it lists the
// worktrees: the kill has marked the tree by then.
type beforeWorktreeList func()

func (f beforeWorktreeList) see(c *exec.Cmd) {
	if slices.Contains(c.Args, "worktree") && slices.Contains(c.Args, "list") {
		f()
	}
}

func (f beforeWorktreeList) Run(c *exec.Cmd) error {
	f.see(c)
	return c.Run()
}

func (f beforeWorktreeList) Output(c *exec.Cmd) ([]byte, error) {
	f.see(c)
	return c.Output()
}

func (f beforeWorktreeList) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	f.see(c)
	return c.CombinedOutput()
}

// TestKill_AReasonThatCannotBeWritten: the marker the kill began with stands
// when the one with the real reason can't be written, so the tree is safe,
// and the notice must not say that it may be deleted.
func TestKill_AReasonThatCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	isolateOrphanTmux(t)
	f := newKillFixture(t)
	f.nestRepository()
	beside := filepath.Dir(f.wt)
	t.Cleanup(func() { _ = os.Chmod(beside, 0o755) })
	f.recordOn(f.branch, beforeWorktreeList(func() { _ = os.Chmod(beside, 0o555) }))

	lines := f.killNotice()

	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "comes back as recoverable")
	assert.NotContains(t, lines[0], "may be deleted")
	mark, left := git.ReadLeftMark(f.wt)
	assert.True(t, left)
	assert.Equal(t, "a kill of it did not finish", mark.Why, "the first marker, whole")
	got, found := f.nextStart()
	require.True(t, found)
	assert.Equal(t, DisposeReview, got.Disposition())
}

// TestKill_ATreeWhoseRepositoryIsGoneIsMarked: it stays on disk unlooked at,
// and should the repository come back it may read clean.
func TestKill_ATreeWhoseRepositoryIsGoneIsMarked(t *testing.T) {
	isolateOrphanTmux(t)
	f := newKillFixture(t)
	away := f.repo + ".unmounted"
	require.NoError(t, os.Rename(f.repo, away))

	lines := f.killNotice()

	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "its repository "+f.repo+" is gone")
	mark, left := git.ReadLeftMark(f.wt)
	require.True(t, left)
	assert.Contains(t, mark.Why, "its repository "+f.repo+" is gone")

	require.NoError(t, os.Rename(away, f.repo))
	got, found := f.nextStart()
	require.True(t, found)
	assert.False(t, probeWorktreeDirty(f.wt), "it reads clean")
	assert.Equal(t, DisposeReview, got.Disposition())
}

// TestKill_ATreeOfAnotherRepositoryIsMarked: the repository was moved, its
// worktrees repaired, and a clone took its place. Git at the recorded path
// disowns the tree, but the next start finds the moved repository by it, and
// would delete a tree that reads clean with what git doesn't show in it.
func TestKill_ATreeOfAnotherRepositoryIsMarked(t *testing.T) {
	for name, cloned := range map[string]bool{"a clone in its place": true, "nothing in its place": false} {
		t.Run(name, func(t *testing.T) {
			isolateOrphanTmux(t)
			f := newKillFixture(t)
			moved := f.repo + ".old"
			require.NoError(t, os.Rename(f.repo, moved))
			if cloned {
				gitIn(t, moved, "clone", "-q", moved, f.repo)
			}
			gitIn(t, moved, "worktree", "repair", f.wt)
			require.NoError(t, os.WriteFile(git.WorktreeTitleSidecarPath(f.wt), []byte("The X, exactly"), 0o644))

			lines := f.killNotice()

			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], "check what is in it, then delete it")
			mark, left := git.ReadLeftMark(f.wt)
			require.True(t, left)
			assert.NotEqual(t, unfinishedKill, mark.Why, "the real reason")
			assert.Equal(t, moved, mark.Repo, "where the row can be recovered or discarded")
			assert.False(t, probeWorktreeDirty(f.wt), "it reads clean")
			got, found := f.nextStart()
			require.True(t, found)
			assert.Equal(t, DisposeReview, got.Disposition())
			assert.Equal(t, moved, got.RepoPath)
			assert.Equal(t, f.branch, got.BranchName)
			assert.Equal(t, "The X, exactly", got.Title)
		})
	}
}

// TestKill_AProbeThatTimesOutKeepsTheMarker: on a loaded machine git may not
// say whose the tree is. The next start can find out, and would delete it.
func TestKill_AProbeThatTimesOutKeepsTheMarker(t *testing.T) {
	isolateOrphanTmux(t)
	f := newKillFixture(t)
	moved := f.repo + ".old"
	require.NoError(t, os.Rename(f.repo, moved))
	gitIn(t, moved, "clone", "-q", moved, f.repo)
	gitIn(t, moved, "worktree", "repair", f.wt)
	prev := orphanProbeTimeout
	orphanProbeTimeout = time.Nanosecond
	t.Cleanup(func() { orphanProbeTimeout = prev })

	f.killNotice()

	orphanProbeTimeout = prev
	assert.False(t, probeWorktreeDirty(f.wt), "it reads clean")
	mark, left := git.ReadLeftMark(f.wt)
	require.True(t, left)
	assert.NotEqual(t, unfinishedKill, mark.Why, "the real reason")
	got, found := f.nextStart()
	require.True(t, found)
	assert.Equal(t, DisposeReview, got.Disposition())
}

// TestKill_ATreeWhoseOwnerIsAwayKeepsTheMarker: the moved repository's disk
// isn't mounted during the kill. Git refuses the tree then, and reads it as
// clean once the disk is back.
func TestKill_ATreeWhoseOwnerIsAwayKeepsTheMarker(t *testing.T) {
	isolateOrphanTmux(t)
	f := newKillFixture(t)
	moved, away := f.repo+".old", f.repo+".unmounted"
	require.NoError(t, os.Rename(f.repo, moved))
	gitIn(t, moved, "clone", "-q", moved, f.repo)
	gitIn(t, moved, "worktree", "repair", f.wt)
	require.NoError(t, os.Rename(moved, away))

	f.killNotice()

	mark, left := git.ReadLeftMark(f.wt)
	require.True(t, left)
	assert.NotEqual(t, unfinishedKill, mark.Why, "the real reason")
	require.NoError(t, os.Rename(away, moved))
	assert.False(t, probeWorktreeDirty(f.wt), "it reads clean")
	got, found := f.nextStart()
	require.True(t, found)
	assert.Equal(t, DisposeReview, got.Disposition())
}

// TestDisowned_OnlyByProof: whatever else keeps git from answering must not
// cost a tree its marker.
func TestDisowned_OnlyByProof(t *testing.T) {
	exited := func(script string) error { return exec.Command("sh", "-c", script).Run() }
	repo := t.TempDir()
	admin := filepath.Join(repo, ".git", "worktrees", "x") // pruned: it isn't there
	treeOf := func(gitFile string) *git.GitWorktree {
		dir := t.TempDir()
		if gitFile != "" {
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte(gitFile), 0o644))
		}
		return git.NewGitWorktreeFromStorage(repo, dir, "x", "x", "", false, t.TempDir())
	}
	gutted, tree := treeOf(""), treeOf("gitdir: "+admin+"\n")
	refused := exited("exit 128")
	notStarted := exec.Command(filepath.Join(repo, "no-git")).Run()
	require.Error(t, notStarted)

	assert.True(t, disowned(gutted, errors.New("not a git worktree root")), "no .git")
	assert.True(t, disowned(tree, refused), "git says so")
	assert.True(t, disowned(tree, fmt.Errorf("probe: %w", refused)))
	assert.False(t, disowned(tree, exited("exit 1")), "a git killed on Windows")
	assert.False(t, disowned(tree, exited("exit 137")), "a wrapper whose git was killed")
	assert.False(t, disowned(tree, exited("kill -9 $$")), "git was killed")
	assert.False(t, disowned(tree, context.DeadlineExceeded))
	assert.False(t, disowned(tree, notStarted))

	for name, gitFile := range map[string]string{
		"another repository":              "gitdir: /gone/.git/worktrees/x\n",
		"a submodule of the record's own": "gitdir: " + filepath.Join(repo, ".git", "modules", "sub", "worktrees", "x") + "\n",
		"nothing":                         "not a git file\n",
	} {
		assert.False(t, disowned(treeOf(gitFile), refused), "its .git names %s", name)
	}

	if os.Geteuid() != 0 { // root looks into any directory
		hidden := tree.GetWorktreePath()
		require.NoError(t, os.Chmod(hidden, 0))
		t.Cleanup(func() { _ = os.Chmod(hidden, 0o755) })
		assert.False(t, disowned(tree, context.DeadlineExceeded), "whether it has a .git can't be told")
	}
}
