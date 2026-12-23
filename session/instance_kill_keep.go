package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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
	ref    git.KeptRef
	notice error
}

// LeftTreeError is the notice of a kill that left the worktree in place, for
// the next load of its workspace to offer again. That is the daemon's next
// start: opening a workspace that is loaded already scans nothing.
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
// It marks the tree first (markLeft): the wait and the snapshot can outlast
// the daemon, whose next start then finds no record of the session, and would
// delete a tree that reads clean, whatever is nested in it.
//
// It holds the repository's kill lock throughout (git.LockForKill): what
// another kill's branch holds is safe only while that branch stays.
func (i *Instance) removeWorktree(gw *git.GitWorktree) (left bool, notices []error, err error) {
	if _, statErr := os.Lstat(gw.GetWorktreePath()); !errors.Is(statErr, fs.ErrNotExist) {
		if markErr := markLeft(gw, unfinishedKill); markErr != nil {
			log.For("session").Warn("kill.mark_failed", "title", i.Title, "worktree", gw.GetWorktreePath(), "err", markErr.Error())
		}
	}
	defer gw.LockForKill()()
	now := time.Now()
	notices = i.moveStash(gw, now)
	kept := gw.KeepWork(now)
	// Between a failed kill and this one the user may have deleted a ref, or
	// KeepWork expired it.
	i.killKept = slices.DeleteFunc(i.killKept, func(k killKept) bool { return !gw.KeptRefStands(k.ref) })
	for _, ref := range kept.Refs {
		i.addKept(gw, ref)
	}
	if kept.Left != nil {
		tree := i.leaveTree(gw, kept.Left)
		return true, slices.Concat([]error{tree}, i.takeKept(), notices), nil
	}
	cleanup := gw.Cleanup
	if kept.BranchStays != nil {
		// A failed kill before this one may have kept what this one couldn't.
		unkept := slices.DeleteFunc(kept.Unkept, func(sha string) bool {
			return slices.ContainsFunc(i.killKept, func(k killKept) bool { return k.ref.SHA == sha })
		})
		log.For("session").Warn("kill.branch_kept", "title", i.Title, "branch", gw.GetBranchName(), "unkept", unkept, "err", kept.BranchStays.Error())
		notices = append(notices, fmt.Errorf("kept %s's branch %s, because its commits could not be put under a ref: %s",
			i.Title, gw.GetBranchName(), oneLine(kept.BranchStays)))
		needsEntry := kept.EntryUnread || len(unkept) > 0
		if needsEntry {
			notices = slices.Insert(notices, 0, i.entryNotice(gw, unkept))
		}
		cleanup = func() error { return gw.CleanupKeepingBranch(needsEntry) }
	}
	if err := cleanup(); err != nil {
		// A directory git no longer tracks as a worktree is left on disk,
		// the rest cleaned up: report it rather than fail, or the kill
		// would be refused the same way on every retry.
		var leftover *git.LeftoverDirError
		if !errors.As(err, &leftover) {
			return false, slices.Concat(i.keptNotices(), notices), fmt.Errorf("failed to cleanup git worktree: %w", err)
		}
		i.settleLeftoverMark(gw, leftover)
		notices = append(notices, fmt.Errorf("killed %s, but %s: check what is in it, then delete it", i.Title, oneLine(leftover)))
	}
	return false, slices.Concat(i.takeKept(), notices), nil
}

// addKept records a ref this kill made or found, once.
func (i *Instance) addKept(gw *git.GitWorktree, ref git.KeptRef) {
	if !slices.ContainsFunc(i.killKept, func(k killKept) bool { return k.ref.Name == ref.Name }) {
		i.killKept = append(i.killKept, killKept{ref: ref, notice: i.keptNotice(gw, ref)})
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

// entryNotice says which commits got no ref, or that git's entry for the gone
// worktree may name some loom couldn't read. The entry stays, but the next
// prune drops it, and a git gc can then delete the commits. It doesn't call
// them the session's: one can be a stray (git.KeptStray).
func (i *Instance) entryNotice(gw *git.GitWorktree, unkept []string) error {
	if len(unkept) == 0 {
		return fmt.Errorf("could not read all that git's entry for %s's worktree %s names; the entry stays only until the next `git worktree prune`", i.Title, gw.GetWorktreePath())
	}
	return fmt.Errorf("could not put commits %s under a ref, so git may soon delete them; save each one now with: git branch <new name> <commit>", strings.Join(unkept, ", "))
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

// unfinishedKill is the reason in the marker of a tree whose kill hasn't
// ended: it is read only when the kill never does.
const unfinishedKill = "a kill of it did not finish"

// markLeft marks gw's worktree as one a kill left, because of why
// (git.MarkLeftTree). HEAD is "" when unknown, as in a tree git can't read;
// without a .git, git would answer for the repository around the directory.
func markLeft(gw *git.GitWorktree, why string) error {
	return markLeftOf(gw, gw.GetRepoPath(), why)
}

// markLeftOf is markLeft for a tree of another repository than gw's record
// says.
func markLeftOf(gw *git.GitWorktree, repo, why string) error {
	path, head := gw.GetWorktreePath(), ""
	if isGitWorktreeRoot(path) {
		head, _ = readWorktreeHEAD(path)
	}
	return git.MarkLeftTree(path, git.LeftMark{Why: why, Repo: repo, Branch: gw.GetBranchName(), Head: head})
}

// settleLeftoverMark sets the marker of a directory the cleanup left on disk.
// It keeps one, with the reason, while a load could find a repository for the
// tree and delete it: git may name another than the record, moved or cloned
// since, and one that is gone may come back. A directory proved to be no
// git's (disowned) loses its marker.
func (i *Instance) settleLeftoverMark(gw *git.GitWorktree, why error) {
	path := gw.GetWorktreePath()
	repo, _, err := probeWorktreeRepo(path)
	switch {
	case err == nil:
		err = markLeftOf(gw, repo, oneLine(why))
	case gw.RepoGone() || !disowned(gw, err):
		err = markLeft(gw, oneLine(why))
	default:
		err = git.UnmarkLeftTree(path)
	}
	if err != nil {
		log.For("session").Warn("kill.leftover_mark_failed", "title", i.Title, "worktree", path, "err", err.Error())
	}
}

// disowned reports whether probeErr, probeWorktreeRepo's answer for gw's
// tree, proves that no repository has it: there is no .git, or git refused
// the tree and its .git names the record's own repository. Another repository
// may only be away, on a disk that isn't mounted. Only exit code 128, git's
// for a fatal error, is a refusal: a git killed at its deadline exits -1, or
// 1 on Windows, and may answer the next load.
func disowned(gw *git.GitWorktree, probeErr error) bool {
	if _, err := os.Lstat(filepath.Join(gw.GetWorktreePath(), ".git")); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	var exit *exec.ExitError
	return errors.As(probeErr, &exit) && exit.ExitCode() == 128 && gw.NamesItsRepository()
}

// leaveTree marks a worktree the kill leaves, so that the next load offers it
// for recovery however clean it reads (markLeft), and returns the notice that
// says why it is there and how to delete it. A tree without a marker may be
// deleted by that load, and the notice says so.
func (i *Instance) leaveTree(gw *git.GitWorktree, why error) *LeftTreeError {
	path, branch, reason := gw.GetWorktreePath(), gw.GetBranchName(), oneLine(why)
	log.For("session").Warn("kill.tree_left", "title", i.Title, "worktree", path, "branch", branch, "err", why.Error())
	remove := "git worktree remove --force " + shellWord(path)
	if err := markLeft(gw, reason); err != nil {
		log.For("session").Error("kill.left_mark_failed", "title", i.Title, "worktree", path, "err", err.Error())
		// The marker from the start of the kill protects it as well.
		if mark, _ := git.ReadLeftMark(path); mark.Repo == "" {
			return &LeftTreeError{fmt.Sprintf("killed %s, but left its worktree %s and branch %s, because %s: loom could not mark it (%s), so the next time the loom daemon starts it may be deleted: move what you need out of it first; to delete it for good: %s",
				i.Title, path, branch, reason, oneLine(err), remove)}
		}
	}
	return &LeftTreeError{fmt.Sprintf("killed %s, but left its worktree %s and branch %s, because %s: it comes back as recoverable the next time the loom daemon starts; to delete it for good: %s",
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
