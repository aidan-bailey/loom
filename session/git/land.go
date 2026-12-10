package git

import (
	"errors"
	"fmt"
	"os/exec"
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
func (g *GitWorktree) Land() (Landing, error) {
	baseTip, name, err := ResolveBaseCommit(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)
	if err != nil {
		return Landing{}, fmt.Errorf("resolve the base branch: %w", err)
	}
	if name == "HEAD" || strings.HasPrefix(name, "origin/") {
		return Landing{}, fmt.Errorf("%s has no local base branch to land on", g.GetRepoName())
	}

	status, err := g.runGitStdout(g.worktreePath, "status", "--porcelain", "--untracked-files=normal")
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

	out, err := g.runGitStdout(g.repoPath, "rev-parse", "--verify", "refs/heads/"+g.branchName+"^{commit}")
	if err != nil {
		return Landing{}, fmt.Errorf("resolve the session branch: %w", err)
	}
	tip := strings.TrimSpace(out)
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

	path, err := g.checkoutOf("refs/heads/" + name)
	if err != nil {
		return Landing{}, err
	}
	if path != "" {
		dirty, err := g.runGitStdout(path, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return Landing{}, fmt.Errorf("read the status of %s: %w", path, err)
		}
		if countLines(dirty) > 0 {
			return Landing{}, fmt.Errorf("%s is checked out at %s with uncommitted changes", name, path)
		}
		if _, err := g.runGitCommandTimeout(gitLandTimeout, path, "merge", "--ff-only", tip); err != nil {
			return Landing{}, fmt.Errorf("fast-forward %s at %s: %w", name, path, err)
		}
	} else if _, err := g.runGitCommand(g.repoPath, "update-ref", "refs/heads/"+name, tip, baseTip); err != nil {
		return Landing{}, fmt.Errorf("move %s: %w", name, err)
	}
	return Landing{Base: name, Head: tip}, nil
}

// isAncestor reports whether ancestor is reachable from descendant. Exit
// status 1 is git's "no"; any other failure is an error, never a "no".
func (g *GitWorktree) isAncestor(ancestor, descendant string) (bool, error) {
	_, err := g.runGitStdout(g.repoPath, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("compare %s with %s: %w", ancestor, descendant, err)
}

// checkoutOf returns the path of the worktree that has ref checked out, or ""
// when none does.
func (g *GitWorktree) checkoutOf(ref string) (string, error) {
	out, err := g.runGitStdout(g.repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list worktrees: %w", err)
	}
	var path string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case line == "branch "+ref:
			return path, nil
		}
	}
	return "", nil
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
