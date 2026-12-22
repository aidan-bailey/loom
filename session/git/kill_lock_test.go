package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// silentGit is a git that never answers.
type silentGit struct{}

var errSilentGit = errors.New("no answer")

func (silentGit) Run(*exec.Cmd) error                      { return errSilentGit }
func (silentGit) Output(*exec.Cmd) ([]byte, error)         { return nil, errSilentGit }
func (silentGit) CombinedOutput(*exec.Cmd) ([]byte, error) { return nil, errSilentGit }

// TestLockForKill_IsOnePerRepository: the lock guards a repository's
// branches, so every path to the repository leads to the same one, and
// another repository has its own.
func TestLockForKill_IsOnePerRepository(t *testing.T) {
	f, other := newKeepFixture(t), newKeepFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(f.repo, link))
	at := func(repo string, runner CommandRunner) *GitWorktree {
		return NewGitWorktreeFromStorageWithRunner(repo, f.wt, "y", "dev/y", "", false, f.cfg, runner)
	}

	for _, tc := range []struct {
		name          string
		first, second *GitWorktree
		waits         bool
	}{
		{"the same path", f.g, at(f.repo, nil), true},
		{"a symlink to it", f.g, at(link, nil), true},
		{"a linked worktree of it", f.g, at(f.wt, nil), true},
		{"a symlink, with a git that doesn't answer", at(f.repo, silentGit{}), at(link, silentGit{}), true},
		{"another repository", f.g, other.g, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiting, locked := make(chan struct{}, 1), make(chan struct{})
			t.Cleanup(SetKillLockWaitsForTest(func() { waiting <- struct{}{} }))
			unlock := tc.first.LockForKill()
			go func() {
				tc.second.LockForKill()()
				close(locked)
			}()

			waited := false
			select {
			case <-waiting:
				waited = true
			case <-locked:
			case <-time.After(time.Minute):
				t.Error("the second lock neither waited nor was taken")
			}
			unlock()

			assert.Equal(t, tc.waits, waited)
			select {
			case <-locked:
			case <-time.After(time.Minute):
				t.Fatal("the second lock is never taken")
			}
		})
	}
}
