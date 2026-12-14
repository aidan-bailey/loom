package git

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aidan-bailey/loom/config"
)

// Landing is what Land did: Base is the base branch's name, Head its tip
// after landing (a full SHA), Already whether the branch was on it before.
type Landing struct {
	Base    string
	Head    string
	Already bool
}

// Land fast-forwards the repository's local base branch (the configured one,
// else the detected default) to the session branch's tip. Where the base is
// checked out it runs `git merge --ff-only` there; where it is checked out
// nowhere it moves the ref with a compare-and-swap `update-ref`. It writes no
// commit, stash, merge commit or reset, and every refusal leaves both trees
// and every ref as they were.
//
// It lands on the local branch even when the session was cut from origin's
// copy of the base, ahead of the local one at the cut (ResolveBase): that
// session came from the same history, and the fast-forward takes the local
// branch past origin's commits to the tip.
//
// A non-empty reviewed is the full SHA of the tip the owner read the diff at
// (Patch.Head): Land refuses when the tip is another commit, and the tip it
// compares is the one it fast-forwards to, so a commit made meanwhile never
// lands with it. "" lands whatever the tip is.
func (g *GitWorktree) Land(reviewed string) (Landing, error) {
	base, err := ResolveBase(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)
	if err != nil {
		return Landing{}, fmt.Errorf("resolve the base branch: %w", err)
	}
	if base.Local == "" {
		return Landing{}, fmt.Errorf("%s has no local base branch to land on", g.GetRepoName())
	}
	baseTip, name := base.Local, base.Branch

	// A base the session was not cut from (origin/HEAD timed out and fell
	// through to local main, or base_branch changed since): landing there
	// would put the branch's history on a branch it never came from.
	if start := g.GetBaseCommitSHA(); start != "" {
		cut, err := g.cutFromBase(start, base)
		if err != nil {
			return Landing{}, err
		}
		if !cut {
			return Landing{}, fmt.Errorf("the session was not cut from %s", name)
		}
	}

	status, err := g.runGitCore([]string{noOptionalLocks}, gitTimeout, true, g.worktreePath, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return Landing{}, fmt.Errorf("read the worktree's status: %w", err)
	}
	if n := countLines(status); n > 0 {
		noun := "files"
		if n == 1 {
			noun = "file"
		}
		return Landing{}, fmt.Errorf("the worktree has %d uncommitted %s: commit or push them first", n, noun)
	}

	tip, err := g.BranchTip()
	if err != nil {
		return Landing{}, err
	}
	if reviewed != "" && tip != reviewed {
		return Landing{}, fmt.Errorf("the branch moved since it was reviewed: its tip is %s, not %s", shortSHA(tip), shortSHA(reviewed))
	}
	if start := g.GetBaseCommitSHA(); start != "" && tip == start {
		return Landing{}, errors.New("the branch has no commits to land")
	}

	if tip == baseTip {
		return Landing{Base: name, Head: baseTip, Already: true}, nil
	}
	onBase, err := g.isAncestor(tip, baseTip)
	if err != nil {
		return Landing{}, err
	}
	if onBase {
		return Landing{Base: name, Head: baseTip, Already: true}, nil
	}
	descends, err := g.isAncestor(baseTip, tip)
	if err != nil {
		return Landing{}, err
	}
	if !descends {
		return Landing{}, fmt.Errorf("the branch is behind %s: merge %s into the session first", name, name)
	}

	path, err := g.checkoutOf(name)
	if err != nil {
		return Landing{}, err
	}
	if path != "" {
		dirty, err := g.runGitCore([]string{noOptionalLocks}, gitTimeout, true, path, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return Landing{}, fmt.Errorf("read the status of %s: %w", path, err)
		}
		if countLines(dirty) > 0 {
			return Landing{}, fmt.Errorf("%s is checked out at %s with uncommitted changes", name, path)
		}
		// The owner may have switched branches since the listing: a
		// fast-forward would move whichever branch is checked out now.
		head, err := g.runGitStdout(path, "symbolic-ref", "-q", "HEAD")
		if err != nil || strings.TrimSpace(head) != "refs/heads/"+name {
			return Landing{}, fmt.Errorf("%s is no longer checked out at %s", name, path)
		}
		if _, err := g.runGitCommandTimeout(gitLandTimeout, path, "merge", "--ff-only", "--no-autostash", tip); err != nil {
			return Landing{}, fmt.Errorf("fast-forward %s at %s: %w", name, path, err)
		}
	} else if _, err := g.runGitCommand(g.repoPath, "update-ref", "refs/heads/"+name, tip, baseTip); err != nil {
		return Landing{}, fmt.Errorf("move %s: %w", name, err)
	}
	// Report where the base is now, not where the branch was: a base that
	// moved past the tip meanwhile makes the merge a no-op.
	head, err := g.runGitStdout(g.repoPath, "rev-parse", "--verify", "refs/heads/"+name+"^{commit}")
	if err != nil {
		return Landing{}, fmt.Errorf("read %s after landing: %w", name, err)
	}
	return Landing{Base: name, Head: strings.TrimSpace(head)}, nil
}

// cutFromBase reports whether start, the commit the session was cut from, is
// on b's local branch or on origin's copy of it.
func (g *GitWorktree) cutFromBase(start string, b Base) (bool, error) {
	cut, err := g.isAncestor(start, b.Local)
	if err != nil || cut || b.Origin == "" {
		return cut, err
	}
	return g.isAncestor(start, b.Origin)
}

// BranchTip returns the full SHA of the session branch's tip, the commit
// Land fast-forwards the base to. It reads the branch's ref, not the
// worktree's HEAD, and takes no lock.
func (g *GitWorktree) BranchTip() (string, error) {
	out, err := g.runGitStdout(g.repoPath, "rev-parse", "--verify", "refs/heads/"+g.branchName+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve the session branch: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// shortSHA is sha cut to 12 characters for a message, whole when shorter.
func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// isAncestor reports whether ancestor is reachable from descendant. Exit
// status 1 is git's "no"; any other failure is an error, never a "no".
func (g *GitWorktree) isAncestor(ancestor, descendant string) (bool, error) {
	_, err := g.runGitStdout(g.repoPath, "merge-base", "--is-ancestor", ancestor, descendant)
	return ancestorAnswer(ancestor, descendant, err)
}

// isAncestorIn is isAncestor for a repository with no GitWorktree, as
// PrepareBranch has.
func isAncestorIn(repoPath, ancestor, descendant string, r CommandRunner) (bool, error) {
	_, err := runGitOutput(repoPath, defaultRunner(r), "merge-base", "--is-ancestor", ancestor, descendant)
	return ancestorAnswer(ancestor, descendant, err)
}

// ancestorAnswer reads `merge-base --is-ancestor`'s outcome: exit status 1 is
// git's "no", any other failure an error, never a "no".
func ancestorAnswer(ancestor, descendant string, err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("compare %s with %s: %w", ancestor, descendant, err)
}

// checkoutOf returns the path of the worktree that has the local branch name
// checked out, or "" when none does. It refuses when a worktree on a detached
// HEAD is rebasing or bisecting that branch: git shows such a worktree as
// detached, yet the branch is spoken for there, and git itself refuses to move
// it.
func (g *GitWorktree) checkoutOf(name string) (string, error) {
	return checkoutWith(g.runGitStdout, g.repoPath, name)
}

// branchBusyError is checkoutWith's refusal of a branch a detached worktree
// is rebasing or bisecting.
type branchBusyError struct{ name, path string }

func (e *branchBusyError) Error() string {
	return fmt.Sprintf("%s is being rebased or bisected at %s", e.name, e.path)
}

// checkoutWith is checkoutOf for any git runner (run takes a directory and
// git's arguments and returns stdout), so PrepareBranch, which has no
// GitWorktree, makes the same decision. A busy branch is a *branchBusyError.
func checkoutWith(run func(dir string, args ...string) (string, error), repoPath, name string) (string, error) {
	out, err := run(repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list worktrees: %w", err)
	}
	var found string
	var detached []string
	for _, block := range strings.Split(out, "\n\n") {
		var p string
		var isDetached, prunable bool
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				p = strings.TrimPrefix(line, "worktree ")
			case line == "branch refs/heads/"+name:
				found = p
			case line == "detached":
				isDetached = true
			case line == "prunable" || strings.HasPrefix(line, "prunable "):
				prunable = true
			}
		}
		if isDetached && !prunable && p != "" {
			detached = append(detached, p)
		}
	}
	for _, p := range detached {
		busy, err := rebasingOrBisecting(run, p, name)
		if err != nil {
			return "", err
		}
		if busy {
			return "", &branchBusyError{name: name, path: p}
		}
	}
	return found, nil
}

// rebasingOrBisecting reports whether the worktree at path is in the middle of
// a rebase of branch name or a bisect started on it.
func rebasingOrBisecting(run func(dir string, args ...string) (string, error), path, name string) (bool, error) {
	files := []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START"}
	args := []string{"rev-parse"}
	for _, f := range files {
		args = append(args, "--git-path", f)
	}
	out, err := run(path, args...)
	if err != nil {
		return false, fmt.Errorf("inspect the worktree at %s: %w", path, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != len(files) {
		return false, fmt.Errorf("inspect the worktree at %s: unexpected git output", path)
	}
	for i, line := range lines {
		if !filepath.IsAbs(line) {
			line = filepath.Join(path, line)
		}
		b, err := os.ReadFile(line)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("inspect the worktree at %s: %w", path, err)
		}
		got := strings.TrimSpace(string(b))
		if got == "refs/heads/"+name || (files[i] == "BISECT_START" && got == name) {
			return true, nil
		}
	}
	return false, nil
}

// countLines counts the non-empty lines of s.
func countLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
