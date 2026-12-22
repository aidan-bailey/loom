package git

import (
	"sync"

	"github.com/aidan-bailey/loom/log"
)

// killLocks holds one *sync.Mutex per repository, by killLockKey. Only the
// daemon kills, so a lock in its process covers every kill.
var killLocks sync.Map

// killLockWaits is called when a LockForKill finds the lock taken.
var killLockWaits = func() {}

// SetKillLockWaitsForTest has f called whenever a kill finds its
// repository's lock taken, just before it waits. It returns what puts the
// old hook back.
func SetKillLockWaitsForTest(f func()) (restore func()) {
	prev := killLockWaits
	killLockWaits = f
	return func() { killLockWaits = prev }
}

// LockForKill waits until no other kill is between its check of what the
// repository holds (KeepStash, KeepWork) and the end of its cleanup, and
// keeps others out until unlock. Without it, two sessions that share a commit
// nothing else holds, killed at once, each find it on the other's branch, and
// both branches go.
func (g *GitWorktree) LockForKill() (unlock func()) {
	key := g.killLockKey()
	v, _ := killLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if !mu.TryLock() {
		log.For("git").Info("kill.waits", "branch", g.branchName, "repo", key)
		killLockWaits()
		mu.Lock()
	}
	return mu.Unlock
}

// killLockKey is the main checkout's resolved path: a workspace can be
// registered at a linked worktree or through a symlink, and its branches are
// the same repository's. When git doesn't answer, it is the path the session
// recorded, resolved.
func (g *GitWorktree) killLockKey() string {
	if root, err := findMainRepoRoot(g.repoPath, g.runner); err == nil {
		return resolvedPath(root)
	}
	return resolvedPath(g.repoPath)
}
