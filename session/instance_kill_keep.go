package session

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/git"
)

// removeWorktree is a kill's git half. It puts the work that would be lost
// under killed refs (git.KeepStash, git.KeepWork), then removes gw's worktree
// and branch as far as that allows. left says that the worktree and the
// branch stay, since their work could not be kept. notices are what the user
// must hear, one line each. err is a cleanup a retry can finish; the refs
// made before it stand, and the retry names those of the worktree again.
//
// It holds the repository's kill lock throughout (git.LockForKill): what
// another kill's branch holds is safe only while that branch stays.
func (i *Instance) removeWorktree(gw *git.GitWorktree) (left bool, notices []error, err error) {
	defer gw.LockForKill()()
	now := time.Now()
	notices = i.moveStash(gw, now)
	kept := gw.KeepWork(now)
	for _, ref := range kept.Refs {
		notices = append(notices, i.keptNotice(gw, ref))
	}
	if kept.Left != nil {
		return true, append(notices, i.leaveTree(gw, kept.Left)), nil
	}
	cleanup := gw.Cleanup
	if kept.BranchStays != nil {
		log.For("session").Warn("kill.branch_kept", "title", i.Title, "branch", gw.GetBranchName(), "err", kept.BranchStays.Error())
		notices = append(notices, fmt.Errorf("killed %s, but kept its branch %s, because its commits could not be put under a ref: %s",
			i.Title, gw.GetBranchName(), oneLine(kept.BranchStays)))
		cleanup = gw.CleanupKeepingBranch
	}
	if err := cleanup(); err != nil {
		// A directory git no longer tracks as a worktree is left on disk,
		// the rest cleaned up: report it rather than fail, or the kill
		// would be refused the same way on every retry.
		var leftover *git.LeftoverDirError
		if !errors.As(err, &leftover) {
			return false, notices, fmt.Errorf("failed to cleanup git worktree: %w", err)
		}
		notices = append(notices, fmt.Errorf("killed %s, but %s: check what is in it, then delete it", i.Title, oneLine(leftover)))
	}
	return false, notices, nil
}

// moveStash moves the stash an older build's pause left, never applied, from
// the shared stash list to a killed ref. The entry is dropped only once the
// ref holds it. One the user dropped from the list stays dropped.
func (i *Instance) moveStash(gw *git.GitWorktree, now time.Time) (notices []error) {
	sha := gw.GetStashRef()
	if sha == "" {
		return nil
	}
	ref, listed, err := gw.KeepStash(sha, now)
	if err != nil {
		log.For("session").Warn("kill.stash_not_kept", "title", i.Title, "stash", sha, "err", err.Error())
		if !listed {
			return []error{fmt.Errorf("killed %s, but could not tell whether its paused stash %s is still in `git stash list`, so it was not dropped: %s", i.Title, sha, oneLine(err))}
		}
		return []error{fmt.Errorf("killed %s, but left its paused stash %s in `git stash list`, because it could not be put under a ref: %s", i.Title, sha, oneLine(err))}
	}
	if !listed {
		return nil
	}
	notices = append(notices, i.keptNotice(gw, ref))
	if err := gw.DropStash(sha); err != nil {
		log.For("session").Warn("kill.stash_drop_failed", "err", err.Error())
		notices = append(notices, fmt.Errorf("killed %s, but could not drop its paused stash %s from `git stash list`: %s", i.Title, sha, oneLine(err)))
	}
	return notices
}

// keptNotice says where a kill put a piece of work and how to get it back.
// What was kept and its ref come first, since the TUI cuts the line. The
// commands run in the repository; <path> and <new name> are the reader's to
// fill in.
func (i *Instance) keptNotice(gw *git.GitWorktree, ref git.KeptRef) error {
	word := shellWord(ref.Name)
	restore := fmt.Sprintf("restore it with: git worktree add --detach <path> %s^1 && git -C <path> stash apply --index %s", word, word)
	switch ref.Kind {
	case git.KeptCommits:
		return fmt.Errorf("kept %s's commits as %s; get them back with: git branch <new name> %s", i.Title, ref.Name, word)
	case git.KeptStash:
		return fmt.Errorf("kept %s's paused stash as %s; %s", i.Title, ref.Name, restore)
	case git.KeptAutostash:
		return fmt.Errorf("kept the changes %s's stopped %s had set aside as %s; %s", i.Title, stoppedOperation(gw, ref.SHA), ref.Name, restore)
	default:
		return fmt.Errorf("kept %s's uncommitted work as %s (ignored files are not kept); %s", i.Title, ref.Name, restore)
	}
}

// stoppedOperation names what set the autostash sha aside, for the notice.
// Only the worktree can tell a merge's from a rebase's, so one that is gone
// or that git has let go of leaves both.
func stoppedOperation(gw *git.GitWorktree, sha string) string {
	if state, _ := gw.InspectTree(); state != git.TreeIntact {
		return "rebase or merge"
	}
	if gw.MergeAutostash() == sha {
		return "merge"
	}
	return "rebase"
}

// leaveTree marks a worktree the kill leaves, so that the next load offers it
// for recovery however clean it reads (git.MarkLeftTree), and returns the
// notice that says why it is there and how to delete it. A tree that could
// not be marked may be deleted by that load, and the notice says so.
func (i *Instance) leaveTree(gw *git.GitWorktree, why error) error {
	path, branch, reason := gw.GetWorktreePath(), gw.GetBranchName(), oneLine(why)
	log.For("session").Warn("kill.tree_left", "title", i.Title, "worktree", path, "branch", branch, "err", why.Error())
	head, err := readWorktreeHEAD(path)
	if err != nil {
		head = "" // unknown, as a tree git can't read often is
	}
	remove := "git worktree remove --force " + shellWord(path)
	if err := git.MarkLeftTree(path, git.LeftMark{Why: reason, Repo: gw.GetRepoPath(), Branch: branch, Head: head}); err != nil {
		log.For("session").Error("kill.left_mark_failed", "title", i.Title, "worktree", path, "err", err.Error())
		return fmt.Errorf("killed %s, but left its worktree %s and branch %s, because %s: loom could not mark it (%s), so the next time the workspace loads it may be deleted: move what you need out of it first; to delete it for good: %s",
			i.Title, path, branch, reason, oneLine(err), remove)
	}
	return fmt.Errorf("killed %s, but left its worktree %s and branch %s, because %s: it comes back as recoverable the next time the workspace loads; to delete it for good: %s",
		i.Title, path, branch, reason, remove)
}

// oneLine is err's text on one line: git's own can run over several.
func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }

// plainShellWord matches a word no shell reads anything into.
var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+:,./-]+$`)

// shellWord is s as one word of a shell command, quoted only when it needs
// it.
func shellWord(s string) string {
	if plainShellWord.MatchString(s) {
		return s
	}
	return shellQuote(s)
}
