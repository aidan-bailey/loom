package session

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/git"
)

// killKept is a piece of work a kill put under a ref, and what the user is
// told of it. The notice is made at once, while the worktree can still say
// what the work was.
type killKept struct {
	ref, sha string
	notice   error
}

// LeftTreeError is the notice of a kill that left the worktree in place, for
// the next load to offer again.
type LeftTreeError struct{ text string }

// Error implements error.
func (e *LeftTreeError) Error() string { return e.text }

// removeWorktree is a kill's git half. It puts the work that would be lost
// under killed refs (git.KeepStash, git.KeepWork), then removes gw's worktree
// and branch as far as that allows. left says that the worktree and the
// branch stay, since their work could not be kept. notices are what the user
// must hear, one line each, the most important first: the TUI shows only the
// start. err is a cleanup a retry can finish. The refs made before it stand,
// and the retry names them too (Instance.killKept).
//
// It holds the repository's kill lock throughout (git.LockForKill): what
// another kill's branch holds is safe only while that branch stays.
func (i *Instance) removeWorktree(gw *git.GitWorktree) (left bool, notices []error, err error) {
	defer gw.LockForKill()()
	now := time.Now()
	notices = i.moveStash(gw, now)
	kept := gw.KeepWork(now)
	for _, ref := range kept.Refs {
		i.addKept(gw, ref)
	}
	if kept.Left != nil {
		tree := i.leaveTree(gw, kept.Left)
		return true, slices.Concat([]error{tree}, i.takeKept(), notices), nil
	}
	cleanup := gw.Cleanup
	if kept.BranchStays != nil {
		log.For("session").Warn("kill.branch_kept", "title", i.Title, "branch", gw.GetBranchName(), "unkept", kept.Unkept, "err", kept.BranchStays.Error())
		notices = append(notices, fmt.Errorf("kept %s's branch %s, because its commits could not be put under a ref: %s",
			i.Title, gw.GetBranchName(), oneLine(kept.BranchStays)))
		cleanup = gw.CleanupKeepingBranch
	}
	if err := cleanup(); err != nil {
		// A directory git no longer tracks as a worktree is left on disk,
		// the rest cleaned up: report it rather than fail, or the kill
		// would be refused the same way on every retry.
		var leftover *git.LeftoverDirError
		if !errors.As(err, &leftover) {
			return false, slices.Concat(i.keptNotices(), notices), fmt.Errorf("failed to cleanup git worktree: %w", err)
		}
		notices = append(notices, fmt.Errorf("killed %s, but %s: check what is in it, then delete it", i.Title, oneLine(leftover)))
	}
	// A failed kill before this one may have kept what this one couldn't.
	unkept := slices.DeleteFunc(kept.Unkept, func(sha string) bool {
		return slices.ContainsFunc(i.killKept, func(k killKept) bool { return k.sha == sha })
	})
	if kept.EntryUnread || len(unkept) > 0 {
		// Last: the lock would refuse a retry.
		notices = slices.Insert(notices, 0, i.keepEntry(gw, unkept))
	}
	return false, slices.Concat(i.takeKept(), notices), nil
}

// addKept records a ref this kill made or found, once.
func (i *Instance) addKept(gw *git.GitWorktree, ref git.KeptRef) {
	if !slices.ContainsFunc(i.killKept, func(k killKept) bool { return k.ref == ref.Name }) {
		i.killKept = append(i.killKept, killKept{ref: ref.Name, sha: ref.SHA, notice: i.keptNotice(gw, ref)})
	}
}

// keptNotices is what this kill and the failed ones before it kept, the first
// one's first.
func (i *Instance) keptNotices() []error {
	var notices []error
	for _, k := range i.killKept {
		notices = append(notices, k.notice)
	}
	return notices
}

// takeKept is keptNotices for a kill that succeeded: nothing is left to say
// again.
func (i *Instance) takeKept() []error {
	notices := i.keptNotices()
	i.killKept = nil
	return notices
}

// moveStash moves the stash an older build's pause left, never applied, from
// the shared stash list to a killed ref (addKept). The entry is dropped only
// once the ref holds it. One the user dropped from the list stays dropped.
// notices are what went wrong.
func (i *Instance) moveStash(gw *git.GitWorktree, now time.Time) (notices []error) {
	sha := gw.GetStashRef()
	if sha == "" {
		return nil
	}
	ref, listed, err := gw.KeepStash(sha, now)
	if err != nil {
		log.For("session").Warn("kill.stash_not_kept", "title", i.Title, "stash", sha, "err", err.Error())
		if !listed {
			return []error{fmt.Errorf("could not tell whether %s's paused stash %s is still in `git stash list`, so it was not dropped: %s", i.Title, sha, oneLine(err))}
		}
		return []error{fmt.Errorf("left %s's paused stash %s in `git stash list`, because it could not be put under a ref: %s", i.Title, sha, oneLine(err))}
	}
	if !listed {
		return nil
	}
	i.addKept(gw, ref)
	if err := gw.DropStash(sha); err != nil {
		log.For("session").Warn("kill.stash_drop_failed", "err", err.Error())
		return []error{fmt.Errorf("could not drop %s's paused stash %s from `git stash list`: %s", i.Title, sha, oneLine(err))}
	}
	return nil
}

// keepEntry keeps git's entry for a worktree that is gone, which may be all
// that names a commit no ref could be made for, and returns the notice that
// says which commits those are and how to drop the entry. It doesn't call
// them the session's: one can be a stray (git.KeptStray). An entry git can't
// place can't be locked, and the next prune takes it; the notice says so.
func (i *Instance) keepEntry(gw *git.GitWorktree, unkept []string) error {
	path := gw.GetWorktreePath()
	stays := "stays, locked"
	drop := fmt.Sprintf("git worktree unlock %s && git worktree prune", shellWord(path))
	if err := gw.LockEntry(); err != nil {
		log.For("session").Warn("kill.entry_not_locked", "title", i.Title, "worktree", path, "err", err.Error())
		stays = "stays only until the next `git worktree prune`"
		drop = "git worktree prune"
	}
	if len(unkept) == 0 {
		return fmt.Errorf("could not read all that git's entry for %s's worktree %s names, so the entry %s; to drop it: %s", i.Title, path, stays, drop)
	}
	return fmt.Errorf("could not put commits %s under a ref; get each back with: git branch <new name> <commit>; git's entry for %s's worktree %s %s; to drop it after that: %s",
		strings.Join(unkept, ", "), i.Title, path, stays, drop)
}

// keptNotice says where a kill put a piece of work and how to get it back.
// What was kept and its ref come first, since the TUI cuts the line. The
// commands run in the repository; <path> and <new name> are the reader's to
// fill in.
func (i *Instance) keptNotice(gw *git.GitWorktree, ref git.KeptRef) error {
	word := shellWord(ref.Name)
	// The parent is quoted always: zsh can read a bare ^ as a pattern.
	restore := fmt.Sprintf("restore it with: git worktree add --detach <path> %s && git -C <path> stash apply --index %s", shellQuote(ref.Name+"^1"), word)
	switch ref.Kind {
	case git.KeptCommits:
		return fmt.Errorf("kept %s's commits as %s; get them back with: git branch <new name> %s", i.Title, ref.Name, word)
	case git.KeptStray:
		return fmt.Errorf("kept a commit that may be another worktree's, not %s's, as %s, since git can't read which worktree it is of; get it back with: git branch <new name> %s", i.Title, ref.Name, word)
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
func (i *Instance) leaveTree(gw *git.GitWorktree, why error) *LeftTreeError {
	path, branch, reason := gw.GetWorktreePath(), gw.GetBranchName(), oneLine(why)
	log.For("session").Warn("kill.tree_left", "title", i.Title, "worktree", path, "branch", branch, "err", why.Error())
	head, err := readWorktreeHEAD(path)
	if err != nil {
		head = "" // unknown, as a tree git can't read often is
	}
	remove := "git worktree remove --force " + shellWord(path)
	if err := git.MarkLeftTree(path, git.LeftMark{Why: reason, Repo: gw.GetRepoPath(), Branch: branch, Head: head}); err != nil {
		log.For("session").Error("kill.left_mark_failed", "title", i.Title, "worktree", path, "err", err.Error())
		return &LeftTreeError{fmt.Sprintf("killed %s, but left its worktree %s and branch %s, because %s: loom could not mark it (%s), so the next time the workspace loads it may be deleted: move what you need out of it first; to delete it for good: %s",
			i.Title, path, branch, reason, oneLine(err), remove)}
	}
	return &LeftTreeError{fmt.Sprintf("killed %s, but left its worktree %s and branch %s, because %s: it comes back as recoverable the next time the workspace loads; to delete it for good: %s",
		i.Title, path, branch, reason, remove)}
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
