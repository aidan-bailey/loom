package core

import (
	"fmt"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
)

// landResult is a land job's result (Land): the landing on success, else the
// refusal or failure, already prefixed with the session's title.
type landResult struct {
	landing git.Landing
	err     error
}

// landInst returns the job landing inst's branch on its local base branch,
// reporting a landResult; a non-empty head is the tip the owner reviewed,
// which the branch must still be at (GitWorktree.Land). It reads no model
// state: the instance's own worktree does the git work. The log is the one
// record that a landing moved the owner's base branch.
func (m *Model) landInst(inst *session.Instance, head string) Job {
	selected := inst
	return func() any {
		worktree, err := selected.GetGitWorktree()
		if err != nil {
			return landResult{err: fmt.Errorf("land %s: %w", selected.Title, err)}
		}
		if worktree == nil {
			// A started workspace terminal has none; a job must never
			// panic.
			return landResult{err: fmt.Errorf("land: %s has no worktree", selected.Title)}
		}
		landing, err := worktree.Land(head)
		if err != nil {
			return landResult{err: fmt.Errorf("land %s: %w", selected.Title, err)}
		}
		if !landing.Already {
			log.For("core").Info("session.landed", "instance", selected.Title, "base", landing.Base, "head", landing.Head)
		}
		return landResult{landing: landing}
	}
}

// deliverLand reports a failed landing as a notice; a success needs none
// (the requester has the Reply).
func (m *Model) deliverLand(r landResult) {
	m.notifyErr(r.err)
}
