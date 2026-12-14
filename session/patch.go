package session

import (
	"fmt"

	"github.com/aidan-bailey/loom/session/git"
)

// ReadPatch returns the worktree's diff, file by file (git.SplitPatch),
// against its base commit or, with git.AgainstHead, its branch's tip ("" is
// the base), with Base the base commit either way, Head the session branch's
// tip, read before the diff (GitWorktree.ReviewPatch), and Against which it
// is. It leaves the cached diff stats alone: the published view carries
// those to every client, and a patch is read for one. A session with no
// worktree, or an against that is neither, is an error.
func (i *Instance) ReadPatch(against git.DiffAgainst) (git.Patch, error) {
	gw := i.getGitWorktree()
	if gw == nil || i.IsWorkspaceTerminal {
		return git.Patch{}, fmt.Errorf("read the diff of %s: the session has no worktree", i.Title)
	}
	mode, ok := against.Normal()
	if !ok {
		return git.Patch{}, fmt.Errorf("read the diff of %s: against %q: want %s or %s", i.Title, against, git.AgainstBase, git.AgainstHead)
	}
	base := gw.GetBaseCommitSHA()
	head, text, err := gw.ReviewPatch(mode)
	if err != nil {
		return git.Patch{}, fmt.Errorf("read the diff of %s: %w", i.Title, err)
	}
	return git.Patch{Base: base, Head: head, Against: mode, Files: git.SplitPatch(text)}, nil
}
