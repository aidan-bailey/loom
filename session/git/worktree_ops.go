package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrBranchGone is returned by Setup when the branch a paused instance
// was pointing at has disappeared both locally and on origin — typically
// because an operator ran `git branch -D <name>` from outside the app.
// Callers use errors.Is to classify the failure and surface a recovery
// hint (kill-to-clean-up) instead of a generic setup error.
var ErrBranchGone = errors.New("branch not found locally or on remote")

// isWorktreeAbsentErr reports whether a `git worktree remove` failure
// was simply "this worktree isn't registered anyway" — the expected,
// no-op case during pre-setup cleanup. Any other failure (permissions,
// locked index, disk error) is the operator's to see.
func isWorktreeAbsentErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "is not a working tree") ||
		strings.Contains(msg, "No such file or directory")
}

// LeftoverDirError is what Cleanup returns, when nothing else failed, for a
// directory at the worktree path that git refused to remove because it is
// no valid worktree of the repository (its registration pruned, or its
// `.git` gone). Cleanup left it on disk, since it may hold the only copy of
// work, and still pruned and deleted the branch.
type LeftoverDirError struct {
	Path string
	Err  error
}

func (e *LeftoverDirError) Error() string {
	return fmt.Sprintf("%s is not a git worktree any more, so it was left on disk: %v", e.Path, e.Err)
}

func (e *LeftoverDirError) Unwrap() error { return e.Err }

// isBranchAbsentErr reports whether a `git branch -D` failure was
// simply "branch doesn't exist" — expected during cleanup.
func isBranchAbsentErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "not found")
}

// worktreeTitleSidecarSuffix is appended to a worktree path to form the
// sidecar file that records its original instance title.
const worktreeTitleSidecarSuffix = ".loom-title"

// WorktreeTitleSidecarPath returns the path of the sidecar file that
// records a worktree's original instance title. It lives next to the
// worktree directory (a sibling file), NOT inside it — keeping it out of
// the work tree avoids polluting git status/diffs. Orphan discovery reads
// it to reconstruct the exact display title — and therefore the exact
// tmux session name — which the lossy branch-name sanitization
// (lowercasing, dash-collapsing) otherwise destroys.
func WorktreeTitleSidecarPath(worktreePath string) string {
	return worktreePath + worktreeTitleSidecarSuffix
}

// writeTitleSidecar records the worktree's original title beside its
// directory. Best-effort: a failure only degrades orphan recovery back to
// the humanized-branch-leaf title, so it must never fail worktree setup.
func writeTitleSidecar(worktreePath, title string) {
	if title == "" {
		return
	}
	path := WorktreeTitleSidecarPath(worktreePath)
	if err := os.WriteFile(path, []byte(title), 0o644); err != nil {
		log.For("git").Debug("worktree.title_sidecar_write_failed", "path", path, "err", err.Error())
	}
}

// removeTitleSidecar deletes the title sidecar if present, and the marker of
// a tree a kill left (MarkLeftTree) once that tree is gone from disk: while
// it is there, only the marker keeps the startup sweep from deleting it when
// it reads clean. Best-effort.
func removeTitleSidecar(worktreePath string) {
	paths := []string{WorktreeTitleSidecarPath(worktreePath)}
	if _, err := os.Lstat(worktreePath); os.IsNotExist(err) {
		paths = append(paths, worktreePath+leftMarkSuffix)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.For("git").Debug("worktree.title_sidecar_remove_failed", "path", path, "err", err.Error())
		}
	}
}

// RemoveTitleSidecar deletes the title sidecar if present, and the marker of
// a tree a kill left once that tree is gone. Exported for callers outside this package that remove
// a worktree without going through GitWorktree.Cleanup — e.g.
// session.RemoveOrphanWorktree, which force-removes an orphaned worktree
// directly via `git worktree remove`. Best-effort, mirroring
// removeTitleSidecar.
func RemoveTitleSidecar(worktreePath string) {
	removeTitleSidecar(worktreePath)
}

// Setup creates a new worktree for the session
func (g *GitWorktree) Setup() (err error) {
	t0 := time.Now()
	log.For("git").Debug("worktree.setup.begin", "branch", g.branchName, "path", g.worktreePath, "existing_branch", g.IsExistingBranch())
	defer func() {
		args := []any{"branch", g.branchName, "duration_ms", time.Since(t0).Milliseconds()}
		if err != nil {
			args = append(args, "err", err.Error())
		}
		log.For("git").Debug("worktree.setup.end", args...)
	}()

	// Ensure worktrees directory exists early (can be done in parallel with branch check)
	worktreesDir, err := getWorktreeDirectory(g.configDir)
	if err != nil {
		return fmt.Errorf("failed to get worktree directory: %w", err)
	}

	if err := os.MkdirAll(worktreesDir, 0755); err != nil {
		return err
	}

	// If this worktree uses a pre-existing branch, always set up from that branch
	// (it may exist locally or only on the remote).
	newSession := g.takeNewSessionSetup()
	switch {
	case g.IsExistingBranch():
		err = g.setupFromExistingBranch(newSession)
	default:
		// Check if branch exists using git CLI (much faster than go-git PlainOpen)
		if _, refErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", fmt.Sprintf("refs/heads/%s", g.branchName)); refErr == nil {
			// A new session finding its branch already there reuses one an
			// earlier session left behind (a discard keeps the branch), whose
			// commits were never this session's: its kill must keep it. A
			// rebuild finds the session's own branch, which stays its own.
			if newSession {
				g.markExistingBranch()
			}
			err = g.setupFromExistingBranch(newSession)
		} else {
			err = g.setupNewWorktree()
		}
	}
	if err == nil {
		// Record the original title so a future orphan scan can recover
		// the exact display title (and tmux session name) for this
		// worktree, which the branch name alone cannot reconstruct.
		writeTitleSidecar(g.worktreePath, g.sessionName)
	}
	return err
}

// TreeState is what InspectTree found at a worktree's path.
type TreeState int

const (
	// TreeAbsent means nothing is on disk at the path.
	TreeAbsent TreeState = iota
	// TreeGutted means the path is on disk but has no .git entry: git has
	// already let go of it (typically a half-finished `worktree remove`).
	// Only leftovers remain, which clearWorktreePath moves aside rather
	// than deletes.
	TreeGutted
	// TreeIntact means git recognizes the path as a working tree of its
	// own. Whatever it holds, committed or not, is live work.
	TreeIntact
	// TreeUnverified means the path has a .git entry but git could not
	// confirm it as a working tree rooted there (an error, a timeout, or
	// a .git git does not accept). Nothing is known about what it holds.
	TreeUnverified
)

// String implements fmt.Stringer for logs and errors.
func (s TreeState) String() string {
	switch s {
	case TreeAbsent:
		return "absent"
	case TreeGutted:
		return "gutted"
	case TreeIntact:
		return "intact"
	case TreeUnverified:
		return "unverified"
	default:
		return fmt.Sprintf("TreeState(%d)", int(s))
	}
}

// InspectTree classifies what is on disk at the worktree path. The error
// accompanies TreeUnverified and says why the tree could not be confirmed;
// IsTimeout tells a git that never answered apart from one that rejected
// the tree.
//
// The .git check comes first and is load-bearing, not an optimization:
// worktrees can live inside the repo they belong to (a workspace keeps
// them under <repo>/.loom/worktrees), so git run from a directory that
// lost its .git walks up and answers for the enclosing repo. An intact
// verdict lets Resume launch an agent into the tree, so git must also
// report the path as its own top level and as a linked worktree of this
// session's repository (not an unrelated repo, the main checkout, or a
// submodule), and the worktree must not still be locked "initializing" by
// a `git worktree add` that never finished.
func (g *GitWorktree) InspectTree() (TreeState, error) {
	fi, err := os.Stat(g.worktreePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return TreeAbsent, nil
	case err != nil:
		return TreeUnverified, fmt.Errorf("stat worktree %s: %w", g.worktreePath, err)
	case !fi.IsDir():
		return TreeGutted, nil
	}

	// os.Stat, like clearWorktreePath's own check, so the two agree on
	// which trees count as gutted.
	if _, err := os.Stat(filepath.Join(g.worktreePath, ".git")); errors.Is(err, os.ErrNotExist) {
		return TreeGutted, nil
	} else if err != nil {
		return TreeUnverified, fmt.Errorf("stat %s/.git: %w", g.worktreePath, err)
	}

	out, err := g.runGitStdout(g.worktreePath, "rev-parse", "--path-format=absolute",
		"--is-inside-work-tree", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return TreeUnverified, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 4 || lines[0] != "true" {
		return TreeUnverified, fmt.Errorf("git does not consider %s a working tree: %q", g.worktreePath, strings.TrimSpace(out))
	}
	top, gitDir, commonDir := lines[1], lines[2], lines[3]
	if same, err := sameFile(top, g.worktreePath); err != nil {
		return TreeUnverified, fmt.Errorf("compare %s with the working tree git reports: %w", g.worktreePath, err)
	} else if !same {
		return TreeUnverified, fmt.Errorf("git resolves %s to the working tree at %s, not its own", g.worktreePath, top)
	}

	repoCommon, err := g.runGitStdout(g.repoPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return TreeUnverified, fmt.Errorf("resolve the git dir of repository %s: %w", g.repoPath, err)
	}
	if same, err := sameFile(commonDir, strings.TrimSpace(repoCommon)); err != nil {
		return TreeUnverified, fmt.Errorf("compare the git dir of %s with that of repository %s: %w", g.worktreePath, g.repoPath, err)
	} else if !same {
		return TreeUnverified, fmt.Errorf("%s belongs to the repository at %s, not %s", g.worktreePath, commonDir, g.repoPath)
	}
	if same, err := sameFile(gitDir, commonDir); err != nil {
		return TreeUnverified, fmt.Errorf("compare the git dirs of %s: %w", g.worktreePath, err)
	} else if same {
		return TreeUnverified, fmt.Errorf("%s is the main checkout of %s, not a linked worktree", g.worktreePath, g.repoPath)
	}
	// `git worktree add` holds this lock until its checkout completes.
	// Loom's git runs with English messages, so the reason is literal.
	if reason, err := os.ReadFile(filepath.Join(gitDir, "locked")); err == nil && strings.TrimSpace(string(reason)) == "initializing" {
		return TreeUnverified, fmt.Errorf("%s is still locked \"initializing\": the `git worktree add` that created it never finished", g.worktreePath)
	}
	return TreeIntact, nil
}

// sameFile reports whether a and b name the same file or directory: the
// stored path may reach it through symlinks or a bind mount, or differ in
// case on a case-insensitive filesystem, where comparing strings would not.
// A path that cannot be stat'ed is an error, not a mismatch: InspectTree
// would otherwise report a permission problem or a vanished directory as
// the tree belonging to some other repository.
func sameFile(a, b string) (bool, error) {
	fa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(fa, fb), nil
}

// clearWorktreePath frees worktreePath so a subsequent `git worktree add`
// can use it.
//
// `git worktree remove` deletes the tree's files and then rmdir's the
// directory. A process still writing inside it — an agent that outlived
// its tmux session, or a build it spawned dropping files into
// node_modules/ or target/ — makes that rmdir fail with ENOTEMPTY. git
// has already unlinked .git by then, so what survives is a half-removed
// worktree: a directory on disk with a registry entry marked `prunable`.
// Merely logging that failure and pressing on makes `worktree add` die
// with a cryptic "already exists", and because nothing self-heals the
// state, every later resume of that session fails the same way forever.
//
// A `worktree add` killed mid-checkout leaves its registry entry locked
// "initializing", and a lock blocks all of this: `remove -f` refuses a
// locked tree, prune skips it, and `worktree add` refuses the path ("a
// missing but locked worktree"), which is what kept a moved-aside tree
// from ever being rebuilt. So the entry is unlocked first — but only when
// nothing live is provably left at the path (nothingLiveAt). A tree that
// still has its .git, or one that cannot be read, may hold work, and its
// lock is what stops the single -f below from deleting it.
func (g *GitWorktree) clearWorktreePath() error {
	if nothingLiveAt(g.worktreePath) {
		g.unlockWorktree()
	}
	if _, err := g.removeWorktree(); err != nil && !isWorktreeAbsentErr(err) {
		log.WarnKV("git.worktree_cleanup_failed", "path", g.worktreePath, "err", err.Error())
	}

	if _, err := os.Stat(g.worktreePath); os.IsNotExist(err) {
		return nil // removed cleanly, or was never there — the common case
	}

	// Drop a registry entry still pointing here, so the branch is not
	// reported as checked out somewhere else by the `worktree add` below.
	if _, err := g.runGitCommand(g.repoPath, "worktree", "prune"); err != nil {
		log.WarnKV("git.worktree_prune_failed", "path", g.worktreePath, "err", err.Error())
	}

	// A surviving .git means this is still a live working tree, which may
	// hold tracked work. Deleting it is not ours to do — say so plainly
	// instead.
	if _, err := os.Stat(filepath.Join(g.worktreePath, ".git")); err == nil {
		return fmt.Errorf("worktree directory %s already exists and is still a live working tree; refusing to remove it", g.worktreePath)
	}

	// No .git, so git can no longer tell us what is dirty here — and a
	// gutted worktree can still hold work that was never committed. Move
	// the leftovers aside rather than deleting them: `worktree add` gets a
	// free path, and anything stranded stays recoverable on disk.
	orphaned, err := freeOrphanPath(g.worktreePath)
	if err != nil {
		return err
	}
	if err := os.Rename(g.worktreePath, orphaned); err != nil {
		return fmt.Errorf("failed to move leftover worktree directory %s aside (a process may still be writing into it): %w", g.worktreePath, err)
	}
	log.WarnKV("git.worktree_leftover_preserved", "path", g.worktreePath, "moved_to", orphaned)
	return nil
}

// nothingLiveAt reports whether path provably holds no working tree: it
// does not exist, is not a directory, or has no .git entry. A path or
// .git that cannot be stat'ed is unknown, not absent, and reports false.
func nothingLiveAt(path string) bool {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true
	case err != nil:
		return false
	case !fi.IsDir():
		return true
	}
	_, err = os.Stat(filepath.Join(path, ".git"))
	return errors.Is(err, fs.ErrNotExist)
}

// unlockWorktree unlocks the registry entry for this worktree's path.
// Best-effort: "not locked" and "not a working tree" (no entry at all)
// are the common, expected answers.
func (g *GitWorktree) unlockWorktree() {
	_, err := g.runGitCommand(g.repoPath, "worktree", "unlock", g.worktreePath)
	switch {
	case err == nil:
		log.WarnKV("git.worktree_unlocked", "path", g.worktreePath)
	case strings.Contains(err.Error(), "is not locked"), isWorktreeAbsentErr(err):
	default:
		log.WarnKV("git.worktree_unlock_failed", "path", g.worktreePath, "err", err.Error())
	}
}

// freeOrphanPath returns an unused sibling path to park a leftover
// worktree directory at. Sibling rather than child so it never lands
// inside the worktree git is about to recreate, and suffixed rather than
// deleted so stranded uncommitted work survives.
func freeOrphanPath(worktreePath string) (string, error) {
	candidate := worktreePath + ".orphaned"
	for n := 1; ; n++ {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate, nil
		}
		if n > 100 {
			return "", fmt.Errorf("no free path to preserve leftover worktree directory %s: %s and 100 suffixed variants all exist", worktreePath, worktreePath+".orphaned")
		}
		candidate = fmt.Sprintf("%s.orphaned-%d", worktreePath, n)
	}
}

// setupFromExistingBranch creates a worktree from an existing branch. A new
// session's first Setup (newSession) takes as its base commit where the
// branch leaves the workspace's base (existingBranchBase), so its diff is the
// whole branch and Land can take it; a rebuild keeps the base its record
// holds.
func (g *GitWorktree) setupFromExistingBranch(newSession bool) error {
	// Directory already created in Setup(), skip duplicate creation

	// Free the path for `worktree add`, recovering from a half-removed
	// worktree if one is left in the way.
	if err := g.clearWorktreePath(); err != nil {
		return err
	}

	// Check if the local branch exists, else the remote-tracking one.
	start := "refs/heads/" + g.branchName
	_, localErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", start)
	if localErr != nil {
		start = "refs/remotes/origin/" + g.branchName
		if _, remoteErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", start); remoteErr != nil {
			return fmt.Errorf("%w: %s", ErrBranchGone, g.branchName)
		}
	}
	// A new session's base is found before the worktree exists: the
	// start's failure path cleans up nothing after a failed Setup, so a
	// failure after the add would leave the branch checked out there.
	base := ""
	if newSession {
		var err error
		if base, err = g.existingBranchBase(start); err != nil {
			return err
		}
	}
	if localErr != nil {
		// Create a local tracking branch via worktree add -b
		if _, err := g.addWorktree("-b", g.branchName, g.worktreePath, fmt.Sprintf("origin/%s", g.branchName)); err != nil {
			return fmt.Errorf("failed to create worktree from remote branch %s: %w", g.branchName, err)
		}
		g.setBranchCreated()
	} else {
		// Create a new worktree from the existing local branch
		if _, err := g.addWorktree(g.worktreePath, g.branchName); err != nil {
			return fmt.Errorf("failed to create worktree from branch %s: %w", g.branchName, err)
		}
	}

	if newSession {
		g.setBaseCommitSHA(base)
		return nil
	}

	// Record the base commit SHA for diff calculations, but only if not already
	// set (e.g. preserved from storage during a resume). Overwriting it would
	// reset the diff baseline to the pause commit, hiding all pre-pause changes.
	if err := g.EnsureBaseCommit(); err != nil {
		return fmt.Errorf("failed to get base commit for existing branch %s: %w", g.branchName, err)
	}

	return nil
}

// existingBranchBase is the base commit of a new session on an existing
// branch, read before its worktree is added: `git merge-base` of start (the
// ref the worktree will check out) and the tip a new branch would be cut from
// (ResolveBaseCommit). A branch sharing no history with the base is based at
// its own tip, which Land then refuses as not cut from the base. A base that
// can't be resolved, or a git that fails, is an error: a guessed base would
// make the diff and Land disagree with the base.
func (g *GitWorktree) existingBranchBase(start string) (string, error) {
	head, err := g.runGitStdout(g.repoPath, "rev-parse", "--verify", start+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("read the tip of branch %s: %w", g.branchName, err)
	}
	head = strings.TrimSpace(head)
	baseTip, baseName, err := ResolveBaseCommit(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)
	if err != nil {
		return "", fmt.Errorf("resolve the workspace's base for branch %s: %w", g.branchName, err)
	}
	out, err := g.runGitStdout(g.repoPath, "merge-base", head, baseTip)
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(out), nil
	case errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(out) == "":
		return head, nil
	default:
		return "", fmt.Errorf("find where branch %s leaves %s: %w", g.branchName, baseName, err)
	}
}

// EnsureBaseCommit records the worktree's HEAD as its base commit when none
// is recorded, as a rebuild from an existing branch does. A session whose
// start was interrupted reaches Resume without one, and without it the
// session never gets diff stats. A recorded base is never overwritten.
func (g *GitWorktree) EnsureBaseCommit() error {
	if g.GetBaseCommitSHA() != "" {
		return nil
	}
	out, err := g.runGitStdout(g.worktreePath, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	g.setBaseCommitSHA(strings.TrimSpace(out))
	return nil
}

// setupNewWorktree creates a new worktree rooted at the resolved base
// commit (see ResolveBaseCommit).
func (g *GitWorktree) setupNewWorktree() error {
	// Free the path for `worktree add`, recovering from a half-removed
	// worktree if one is left in the way.
	if err := g.clearWorktreePath(); err != nil {
		return err
	}

	// No `branch -D` here: Setup only takes this path after show-ref said
	// the branch does not exist, so a delete could only ever remove one
	// created since — a concurrent session's. `worktree add -b` below
	// refuses an existing branch instead.

	// The configured base is read here rather than cached on the struct so
	// every constructor — including NewGitWorktreeFromStorage, which does no
	// config load — behaves the same. This is the only path that needs it,
	// and it runs once per session creation, not on any hot path.
	baseSHA, baseName, err := g.resolveNewBase()
	if err != nil {
		return err
	}
	g.setBaseCommitSHA(baseSHA)
	log.For("git").Debug("worktree.base_resolved", "branch", g.branchName, "base_ref", baseName, "base_sha", baseSHA)

	// Create the worktree at the resolved base commit rather than at the root
	// repo's HEAD: a feature branch checked out in the main checkout must not
	// silently become every new session's starting point. Pinning a commit
	// (not a branch name) also keeps the new worktree free of any uncommitted
	// changes sitting in the main checkout.
	if _, err := g.addWorktree("-b", g.branchName, g.worktreePath, baseSHA); err != nil {
		return fmt.Errorf("failed to create worktree from %s (%s): %w", baseName, baseSHA, err)
	}
	g.setBranchCreated()

	return nil
}

// resolveNewBase returns the commit a new session's branch is cut from and
// the name to log for it: baseRef when the caller named one, else
// ResolveBase's answer for the configured base branch, whose divergence from
// origin's it records for BaseNotice. A baseRef that
// is not a full commit SHA, or names no commit here, is an error and never a
// fallback: rooting a session somewhere other than where it was told to is
// worse than refusing.
func (g *GitWorktree) resolveNewBase() (sha, name string, err error) {
	if g.baseRef == "" {
		b, err := ResolveBase(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)
		if err != nil {
			return "", "", err
		}
		if b.Diverged {
			note := divergedNotice(g.repoPath, b, g.runner)
			log.For("git").Warn("worktree.base_diverged", "branch", g.branchName, "base", b.Branch, "local", b.Local, "origin", b.Origin)
			g.setBaseNotice(note)
		}
		return b.SHA, b.Name, nil
	}
	if !isFullSHA(g.baseRef) {
		return "", "", fmt.Errorf("base ref %q is not a full commit SHA", g.baseRef)
	}
	sha, ok := resolveRef(g.repoPath, g.baseRef, g.runner)
	if !ok {
		return "", "", fmt.Errorf("base ref %s is not a commit in %s", g.baseRef, g.repoPath)
	}
	return sha, g.baseRef, nil
}

// divergedNotice says that b's local branch has diverged from origin's and
// the session was cut from the local one, counting each side's own commits
// when git can (AheadBehind); the counts are only for the reader.
func divergedNotice(repoPath string, b Base, r CommandRunner) error {
	origin := "origin/" + b.Branch
	here, there, err := AheadBehind(repoPath, b.Local, b.Origin, r)
	if err != nil {
		return fmt.Errorf("%s has diverged from %s: the session was cut from %s, without %s's own commits", b.Branch, origin, b.Branch, origin)
	}
	return fmt.Errorf("%s has diverged from %s (%s only here, %s only on origin): the session was cut from %s, without %s's %s", b.Branch, origin, commitCount(here), commitCount(there), b.Branch, origin, commitCount(there))
}

// commitCount is n with "commit" or "commits".
func commitCount(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return fmt.Sprintf("%d commits", n)
}

// isFullSHA reports whether s is a full object name in lower-case hex: 40
// digits (SHA-1) or 64 (SHA-256). A branch name, an abbreviation and
// anything starting with "-" are not.
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Cleanup removes the worktree and associated branch. A tree it can vouch
// for is moved into the trash rather than deleted (Trashed names where),
// for its caller to have deleted in the background (RemoveTrash).
func (g *GitWorktree) Cleanup() error {
	return g.cleanup(!g.IsExistingBranch(), true, false)
}

// CleanupKeepingBranch is Cleanup without the branch delete, for a kill that
// could not put the branch's commits under a ref (Kept.BranchStays). It also
// leaves git's entry for a tree that was already gone: that entry can be all
// that names a detached HEAD, or the edits a stopped rebase had set aside.
func (g *GitWorktree) CleanupKeepingBranch() error {
	return g.cleanup(false, true, true)
}

// LockEntry locks git's entry for a worktree that is gone, or every later
// `git worktree prune`, loom's own included, would drop it
// (Kept.Unkept, Kept.EntryUnread).
func (g *GitWorktree) LockEntry() error {
	_, err := g.runGitCommand(g.repoPath, "worktree", "lock", "--reason", "loom: it names commits a kill could not keep", g.worktreePath)
	return err
}

// CleanupFailedStart undoes a Setup whose session then failed to start: it
// removes the worktree Setup just created, but deletes the branch only if
// Setup created it too. Setup also checks out a branch that already
// existed — one left behind by an earlier session with the same title,
// whose commits may be unmerged — and that one is kept.
func (g *GitWorktree) CleanupFailedStart() error {
	return g.cleanup(!g.IsExistingBranch() && g.createdBranch(), false, false)
}

// cleanup removes the worktree (moving it into the trash when toTrash and
// moveToTrash vouches for it), prunes unless keepEntry is set and the tree
// was gone before, deletes the branch when deleteBranch is set, and drops the
// title sidecar.
func (g *GitWorktree) cleanup(deleteBranch, toTrash, keepEntry bool) (err error) {
	t0 := time.Now()
	log.For("git").Debug("worktree.cleanup.begin", "branch", g.branchName, "path", g.worktreePath, "delete_branch", deleteBranch)
	defer func() {
		args := []any{"branch", g.branchName, "duration_ms", time.Since(t0).Milliseconds()}
		if err != nil {
			args = append(args, "err", err.Error())
		}
		log.For("git").Debug("worktree.cleanup.end", args...)
	}()

	// The repository is gone: there is no registration to prune and no
	// branch to delete, and the tree, if still on disk, may hold the only
	// copy of the work. Leave it and say so, so the kill can finish.
	if g.RepoGone() {
		removeTitleSidecar(g.worktreePath)
		if _, err := os.Lstat(g.worktreePath); err == nil {
			return &LeftoverDirError{Path: g.worktreePath, Err: fmt.Errorf("its repository %s is gone", g.repoPath)}
		}
		return nil
	}

	var errs []error
	var leftover error
	removed := false

	// Check if worktree path exists before attempting removal
	if _, err := os.Stat(g.worktreePath); err == nil {
		// A lock loom respects stops the whole cleanup, before the branch
		// is deleted or the title sidecar dropped: the tree stays, and so
		// must what lets a later run recover it.
		if err := RefuseLocked(g.repoPath, g.worktreePath, g.runner); err != nil {
			return err
		}
		// Move it aside for a background delete, or remove it with git. A
		// moved tree's registration is left for the prune below.
		if !toTrash || !g.moveToTrash() {
			if _, err := g.removeWorktree(); err != nil {
				if isUntrackedTreeErr(err) {
					// git does not track it as a worktree and will not
					// delete it; neither does loom, since it may hold the
					// only copy of work. The rest of the cleanup goes on,
					// and the caller reports the directory
					// (LeftoverDirError).
					leftover = err
				} else {
					errs = append(errs, err)
				}
			} else {
				removed = true
			}
		} else {
			keepEntry = false // the entry goes with the tree
		}
	} else if !os.IsNotExist(err) {
		// Only append error if it's not a "not exists" error
		errs = append(errs, fmt.Errorf("failed to check worktree path: %w", err))
	}

	// Prune before the branch delete: a tree gone from disk (deleted by
	// hand, or half-removed) stays registered until a prune, and git refuses
	// `branch -D` for a branch "used by worktree" while it is. A remove that
	// succeeded dropped the registration itself.
	if !removed && !keepEntry {
		if err := g.Prune(); err != nil {
			errs = append(errs, err)
		}
	}

	// Delete the branch using git CLI, unless the caller keeps it
	if deleteBranch {
		if _, err := g.runGitCommand(g.repoPath, "branch", "-D", g.branchName); err != nil {
			// An absent branch is already what we want.
			if !isBranchAbsentErr(err) {
				errs = append(errs, fmt.Errorf("failed to remove branch %s: %w", g.branchName, err))
			}
		}
	}

	// Drop the title sidecar so it doesn't linger beside a now-removed
	// worktree (best-effort; never blocks cleanup).
	removeTitleSidecar(g.worktreePath)

	if len(errs) > 0 {
		return g.combineErrors(errs)
	}
	if leftover != nil {
		return &LeftoverDirError{Path: g.worktreePath, Err: leftover}
	}

	return nil
}

// RepoGone reports whether the worktree's repository is positively gone:
// its path does not exist. Any other stat failure is no answer, and reads
// false.
func (g *GitWorktree) RepoGone() bool {
	_, err := os.Stat(g.repoPath)
	return errors.Is(err, fs.ErrNotExist)
}

// isUntrackedTreeErr reports whether a `git worktree remove` failure says
// the directory is no valid worktree of the repository: never registered or
// pruned ("is not a working tree"), or registered but failing git's
// validation (its `.git` gone or pointing elsewhere). git deletes nothing
// in either case.
func isUntrackedTreeErr(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "is not a working tree") ||
		strings.Contains(msg, "validation failed, cannot remove working tree")
}

// Remove removes the worktree but keeps the branch. A lock loom respects
// refuses it with a *LockedError (see RefuseLocked).
func (g *GitWorktree) Remove() error {
	if err := RefuseLocked(g.repoPath, g.worktreePath, g.runner); err != nil {
		return err
	}
	// Remove the worktree using git command
	if _, err := g.removeWorktree(); err != nil {
		return fmt.Errorf("failed to remove worktree: %w", err)
	}

	return nil
}

// Prune removes all working tree administrative files and directories
func (g *GitWorktree) Prune() error {
	if _, err := g.runGitCommand(g.repoPath, "worktree", "prune"); err != nil {
		return fmt.Errorf("failed to prune worktrees: %w", err)
	}
	return nil
}

// CleanupWorktrees removes all worktrees and their associated branches.
// configDir is the workspace config directory; if empty, falls back to GetConfigDir().
// Pass nil for runner to use the default subprocess runner.
func CleanupWorktrees(configDir string, runner CommandRunner) error {
	r := defaultRunner(runner)
	worktreesDir, err := getWorktreeDirectory(configDir)
	if err != nil {
		return fmt.Errorf("failed to get worktree directory: %w", err)
	}

	entries, err := os.ReadDir(worktreesDir)
	if err != nil {
		return fmt.Errorf("failed to read worktree directory: %w", err)
	}

	// Group worktree directories by their parent repo root. A worktree
	// sits at worktrees/<branch>_<stamp>, so a branch prefix ("dev/")
	// puts it a directory deeper or more: findWorktrees walks down through
	// the directories that are no worktree.
	repoWorktrees := make(map[string][]string) // repoRoot -> []worktreePath
	var errs []error
	for _, worktreePath := range findWorktrees(worktreesDir, 0) {
		// Use findMainRepoRoot so the path still resolves once the linked
		// worktree directory is removed below — branch deletion has to
		// run against the main repo, not the now-gone worktree.
		repoRoot, err := findMainRepoRoot(worktreePath, r)
		if err != nil {
			// Can't determine repo (e.g. .git file missing) — just remove the directory
			_ = os.RemoveAll(worktreePath)
			removeTitleSidecar(worktreePath)
			continue
		}
		repoWorktrees[repoRoot] = append(repoWorktrees[repoRoot], worktreePath)
	}

	// For each repo, resolve branches via worktree list, then clean up.
	// Ordering is important: `git branch -D` fails while a branch's worktree
	// is still registered, so we must remove the worktree directory and prune
	// the registration *before* deleting the branch.
	for repoRoot, worktreePaths := range repoWorktrees {
		listCtx, listCancel := context.WithTimeout(context.Background(), gitTimeout)
		listCmd := internalexec.GitCommand(listCtx, repoRoot, "worktree", "list", "--porcelain")
		output, listErr := r.Output(listCmd)
		listCancel()
		if listErr != nil {
			// Can't resolve branches for this repo. Record the error so the
			// caller knows branches may have leaked, but still remove the
			// worktree directories so the cleanup is at least partially done.
			errs = append(errs, fmt.Errorf("failed to list worktrees for %s: %w", repoRoot, listErr))
		}

		// Keyed by the resolved path: git may record a worktree's path
		// through another spelling than ours (a symlinked temp or home
		// dir), and the paths only exist to be resolved until removed.
		worktreeBranches := make(map[string]string)
		var currentWorktree string
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(line, "worktree ") {
				currentWorktree = resolvedPath(strings.TrimPrefix(line, "worktree "))
			} else if strings.HasPrefix(line, "branch ") {
				branchPath := strings.TrimPrefix(line, "branch ")
				branchName := strings.TrimPrefix(branchPath, "refs/heads/")
				if currentWorktree != "" {
					worktreeBranches[currentWorktree] = branchName
				}
			}
		}

		var branches []string
		for _, wtPath := range worktreePaths {
			if branch, ok := worktreeBranches[resolvedPath(wtPath)]; ok {
				branches = append(branches, branch)
			}
			if err := os.RemoveAll(wtPath); err != nil {
				errs = append(errs, fmt.Errorf("failed to remove worktree %s: %w", wtPath, err))
			}
			removeTitleSidecar(wtPath)
		}

		pruneCtx, pruneCancel := context.WithTimeout(context.Background(), gitTimeout)
		pruneCmd := internalexec.GitCommand(pruneCtx, repoRoot, "worktree", "prune")
		if err := r.Run(pruneCmd); err != nil {
			errs = append(errs, fmt.Errorf("failed to prune worktrees for %s: %w", repoRoot, err))
		}
		pruneCancel()

		for _, branch := range branches {
			delCtx, delCancel := context.WithTimeout(context.Background(), gitTimeout)
			deleteCmd := internalexec.GitCommand(delCtx, repoRoot, "branch", "-D", branch)
			if err := r.Run(deleteCmd); err != nil {
				errs = append(errs, fmt.Errorf("failed to delete branch %s: %w", branch, err))
			}
			delCancel()
		}
	}

	// Whatever is left: the prefix directories, and anything there that
	// was no worktree.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(worktreesDir, entry.Name())); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove %s: %w", entry.Name(), err))
		}
	}

	if len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return fmt.Errorf("cleanup errors: %s", strings.Join(msgs, "; "))
	}
	return nil
}

// maxWorktreeDepth bounds how far findWorktrees descends: a branch prefix
// of that many segments is far past any in use.
const maxWorktreeDepth = 8

// findWorktrees lists the worktrees under dir, depth directories below the
// worktrees dir: each directory holding a .git, and those below every
// directory holding none (a branch prefix's).
func findWorktrees(dir string, depth int) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			found = append(found, path)
		} else if depth < maxWorktreeDepth {
			found = append(found, findWorktrees(path, depth+1)...)
		}
	}
	return found
}

// resolvedPath is path with its symlinks resolved, or cleaned when it
// can't be.
func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
