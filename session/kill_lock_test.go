package session

import (
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newKillFixtureIn is newKillFixture for another session of f's repository.
func newKillFixtureIn(t *testing.T, f *killFixture, title string) *killFixture {
	t.Helper()
	inst, err := NewInstance(InstanceOptions{Title: title, Path: f.repo, Program: "claude",
		ConfigDir: filepath.Join(filepath.Dir(f.repo), "config")})
	require.NoError(t, err)
	inst.SetBranchPrefix("loom-test/")
	srv := &fakeTmuxServer{}
	inst.setTmuxSession(tmux.NewSessionWithDeps(title, "claude", srv, srv.runner()))
	require.NoError(t, inst.Start(true))
	return &killFixture{t: t, inst: inst, srv: srv, repo: f.repo,
		wt: inst.getGitWorktree().GetWorktreePath(), branch: "loom-test/" + title}
}

// beforeBranchDelete is the real git, with a call just before it deletes a
// branch: the kill has checked what is held by then.
type beforeBranchDelete func()

func (f beforeBranchDelete) see(c *exec.Cmd) {
	if slices.Contains(c.Args, "branch") && slices.Contains(c.Args, "-D") {
		f()
	}
}

func (f beforeBranchDelete) Run(c *exec.Cmd) error {
	f.see(c)
	return c.Run()
}

func (f beforeBranchDelete) Output(c *exec.Cmd) ([]byte, error) {
	f.see(c)
	return c.Output()
}

func (f beforeBranchDelete) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	f.see(c)
	return c.CombinedOutput()
}

// signal is a channel that closes the first time fire is called.
func signal() (fired <-chan struct{}, fire func()) {
	ch := make(chan struct{})
	return ch, sync.OnceFunc(func() { close(ch) })
}

// killLockWaited fires when a kill finds its repository's lock taken.
func killLockWaited(t *testing.T) <-chan struct{} {
	t.Helper()
	waited, fire := signal()
	t.Cleanup(git.SetKillLockWaitsForTest(fire))
	return waited
}

// first waits for one of the signals and returns its index. It fails the
// test and returns -1 after a minute.
func first(t *testing.T, a, b <-chan struct{}) int {
	t.Helper()
	select {
	case <-a:
		return 0
	case <-b:
		return 1
	case <-time.After(time.Minute):
		t.Error("neither happened within a minute")
		return -1
	}
}

// backgroundKill is a kill in a goroutine of its own, as core's jobs run
// them. err is its result once done is closed.
type backgroundKill struct {
	done chan struct{}
	err  error
}

func (f *killFixture) killInBackground() *backgroundKill {
	k := &backgroundKill{done: make(chan struct{})}
	go func() {
		defer close(k.done)
		k.err = f.inst.Kill()
	}()
	return k
}

// TestKill_TwoAtOnceKeepACommitTheyShare: two sessions share a commit nothing
// else holds. Killed at the same moment, each found it on the other's branch,
// and then both branches were deleted. The first kill stops here just before
// its branch delete until the second waits for it, or, with nothing to wait
// for, until the second has checked too.
func TestKill_TwoAtOnceKeepACommitTheyShare(t *testing.T) {
	x := newKillFixture(t)
	y := newKillFixtureIn(t, x, "y")
	tip := x.commit(x.wt, "one.txt", "one\n")
	gitIn(t, y.wt, "merge", "-q", "--ff-only", x.branch)
	yWaits := killLockWaited(t)
	xChecked, xIsAtItsDelete := signal()
	yChecked, yIsAtItsDelete := signal()
	x.recordOn(x.branch, beforeBranchDelete(func() {
		xIsAtItsDelete()
		first(t, yWaits, yChecked)
	}))
	y.recordOn(y.branch, beforeBranchDelete(yIsAtItsDelete))

	xKill := x.killInBackground()
	require.Equal(t, 0, first(t, xChecked, xKill.done), "the first kill reaches its branch delete")
	yErr := y.inst.Kill()
	<-xKill.done

	ref, sha := onlyRef(t, x.repo)
	assert.Equal(t, tip, sha)
	require.NoError(t, xKill.err, "y's branch held the commit")
	lines := noticeLines(t, yErr)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "kept y's commits as "+ref)
	assert.Empty(t, branchTip(t, x.repo, x.branch))
	assert.Empty(t, branchTip(t, x.repo, y.branch))
}

// TestKill_HoldsTheRepositorysLockOnlyForItsGitHalf: closing the agent and
// archiving Claude's files can take long, and no other kill needs to wait for
// them, nor for another repository's.
func TestKill_HoldsTheRepositorysLockOnlyForItsGitHalf(t *testing.T) {
	t.Run("another repository's kill goes on", func(t *testing.T) {
		x, y := newKillFixture(t), newKillFixture(t)
		waited := killLockWaited(t)
		xChecked, xIsAtItsDelete := signal()
		released, release := signal()
		defer release()
		x.recordOn(x.branch, beforeBranchDelete(func() {
			xIsAtItsDelete()
			<-released
		}))

		xKill := x.killInBackground()
		require.Equal(t, 0, first(t, xChecked, xKill.done), "the first kill reaches its branch delete")
		yKill := y.killInBackground()
		assert.Equal(t, 0, first(t, yKill.done, waited), "the second kill ends without waiting")
		release()
		<-xKill.done
		<-yKill.done

		assert.NoError(t, xKill.err)
		assert.NoError(t, yKill.err)
	})

	t.Run("the agent is closed before the wait", func(t *testing.T) {
		x := newKillFixture(t)
		waited := killLockWaited(t)
		unlock := x.inst.getGitWorktree().LockForKill()

		kill := x.killInBackground()
		at := first(t, waited, kill.done)
		closed := x.srv.ran("kill-session")
		_, err := exec.Command("git", "-C", x.wt, "rev-parse", "HEAD").Output()
		unlock()
		<-kill.done

		assert.Equal(t, 0, at, "the kill waits for the lock")
		assert.True(t, closed, "with the agent's session closed")
		assert.NoError(t, err, "and the worktree untouched")
		assert.NoError(t, kill.err)
		assert.NoDirExists(t, x.wt)
	})

	t.Run("the archives come after it", func(t *testing.T) {
		x := newKillFixture(t)
		y := newKillFixtureIn(t, x, "y")
		waited := killLockWaited(t)
		var yKill *backgroundKill
		orig := archiveClaudeTempFn
		t.Cleanup(func() { archiveClaudeTempFn = orig })
		archiveClaudeTempFn = func(_, worktreePath, _, _ string) {
			if worktreePath != x.wt {
				return
			}
			yKill = y.killInBackground()
			assert.Equal(t, 0, first(t, yKill.done, waited), "the second kill ends while the first archives")
		}

		require.NoError(t, x.inst.Kill())

		require.NotNil(t, yKill, "fixture: the first kill archived")
		<-yKill.done
		assert.NoError(t, yKill.err)
	})
}
