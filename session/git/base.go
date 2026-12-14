package git

import (
	"context"
	"errors"
	"fmt"
	"strings"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
)

// ErrNoCommits reports a repository with no commits yet, where no base
// commit can exist. Its message is user-facing: it surfaces directly in
// the TUI when session creation fails.
var ErrNoCommits = errors.New("this appears to be a brand new repository: please create an initial commit before creating an instance")

// Base is a workspace's base as this repository's refs have it: the commit
// new sessions are cut from, and the refs it was chosen between.
type Base struct {
	// SHA is the commit new sessions are cut from, and Name the ref it is:
	// "main", "origin/main", or "HEAD" when no base branch resolved.
	SHA, Name string
	// Branch is the base branch's name, "" when HEAD stands in for it.
	Branch string
	// Local and Origin are the tips of refs/heads/<Branch> and
	// refs/remotes/origin/<Branch>, each "" when there is no such ref.
	Local, Origin string
	// Diverged is set when both refs exist and each has commits the other
	// lacks. SHA is then Local's.
	Diverged bool
}

// ResolveBase finds the workspace's base branch and the commit a new session
// worktree is cut from.
//
// configured is config.BaseBranch. When set, only that branch is considered,
// locally and as a remote-tracking ref, as setupFromExistingBranch resolves a
// branch. A configured branch that resolves nowhere is an error rather than a
// silent fallback: quietly rooting a session somewhere other than where the
// user asked is worse than refusing.
//
// When configured is empty the repo's default branch is auto-detected:
// origin/HEAD, then main, then master, then whatever is checked out. That
// last rung is loom's historical behaviour, kept so repos with no remote and
// no conventionally-named default branch keep working.
//
// Where the branch exists both locally and on origin, the one ahead is cut
// from: origin's when the local branch is its ancestor (a merge agent pushed
// from another worktree of the repository and left the owner's checkout
// behind), else the local one. Refs that have diverged keep the local one,
// with Diverged set. A comparison git can't answer is an error, never a
// guess.
//
// All lookups read local refs only, with no fetch, so this stays fast and
// works offline. A stale origin/<branch> is the cost of that.
func ResolveBase(repoPath, configured string, runner CommandRunner) (Base, error) {
	r := defaultRunner(runner)

	if configured != "" {
		b, ok, err := branchBase(repoPath, configured, r)
		if err != nil || ok {
			return b, err
		}
		return Base{}, fmt.Errorf("configured base branch %q not found locally or on origin", configured)
	}

	for _, candidate := range autoBaseCandidates(repoPath, r) {
		b, ok, err := branchBase(repoPath, candidate, r)
		if err != nil || ok {
			return b, err
		}
	}

	// Last resort: today's behaviour — whatever the root repo has checked out.
	sha, ok := resolveRef(repoPath, "HEAD", r)
	if !ok {
		return Base{}, ErrNoCommits
	}
	return Base{SHA: sha, Name: "HEAD"}, nil
}

// ResolveBaseCommit returns ResolveBase's commit and the name of the ref it
// came from (for the branch picker label and logs).
func ResolveBaseCommit(repoPath, configured string, runner CommandRunner) (sha, name string, err error) {
	b, err := ResolveBase(repoPath, configured, runner)
	if err != nil {
		return "", "", err
	}
	return b.SHA, b.Name, nil
}

// branchBase is branch as a base: ok is false when neither its local ref nor
// origin's exists.
func branchBase(repoPath, branch string, r CommandRunner) (b Base, ok bool, err error) {
	b = Base{Branch: branch}
	b.Local, _ = resolveRef(repoPath, "refs/heads/"+branch, r)
	b.Origin, _ = resolveRef(repoPath, "refs/remotes/origin/"+branch, r)
	fromOrigin := false
	switch {
	case b.Local == "" && b.Origin == "":
		return Base{}, false, nil
	case b.Local == "":
		fromOrigin = true
	case b.Origin != "" && b.Origin != b.Local:
		if fromOrigin, b.Diverged, err = originAhead(repoPath, b, r); err != nil {
			return Base{}, false, fmt.Errorf("compare %s with origin/%s: %w", branch, branch, err)
		}
	}
	if fromOrigin {
		b.SHA, b.Name = b.Origin, "origin/"+branch
	} else {
		b.SHA, b.Name = b.Local, branch
	}
	return b, true, nil
}

// originAhead compares b's two distinct tips: ahead when the local one is an
// ancestor of origin's, diverged when neither is an ancestor of the other.
func originAhead(repoPath string, b Base, r CommandRunner) (ahead, diverged bool, err error) {
	if ahead, err = isAncestorIn(repoPath, b.Local, b.Origin, r); err != nil || ahead {
		return ahead, false, err
	}
	behind, err := isAncestorIn(repoPath, b.Origin, b.Local, r)
	if err != nil {
		return false, false, err
	}
	return false, !behind, nil
}

// autoBaseCandidates lists default-branch names to try, most authoritative
// first. origin/HEAD is what the remote itself declares its default to be;
// main and master are the conventional fallbacks for repos with no remote.
func autoBaseCandidates(repoPath string, runner CommandRunner) []string {
	candidates := make([]string, 0, 3)
	if detected := originHeadBranch(repoPath, runner); detected != "" {
		candidates = append(candidates, detected)
	}
	for _, conventional := range []string{"main", "master"} {
		if !contains(candidates, conventional) {
			candidates = append(candidates, conventional)
		}
	}
	return candidates
}

// originHeadBranch reads refs/remotes/origin/HEAD and strips the remote
// prefix, yielding e.g. "main". Returns "" when the ref is absent — common in
// repos with no remote, and in clones where origin/HEAD was never set.
func originHeadBranch(repoPath string, runner CommandRunner) string {
	out, err := runGitOutput(repoPath, runner, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "origin/")
}

// resolveRef returns the commit SHA ref points at. ok is false when the ref
// does not exist, which every caller here treats as "try the next candidate"
// rather than as a failure.
func resolveRef(repoPath, ref string, runner CommandRunner) (sha string, ok bool) {
	out, err := runGitOutput(repoPath, runner, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", false
	}
	sha = strings.TrimSpace(out)
	return sha, sha != ""
}

// runGitOutput runs a read-only git command. It mirrors
// GitWorktree.runGitCommand but is a free function, since base resolution
// happens before any GitWorktree exists.
func runGitOutput(repoPath string, runner CommandRunner, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	c := internalexec.GitCommand(ctx, repoPath, args...)
	out, err := runner.Output(c)
	if err != nil {
		// Debug, not Warn: absent refs are the expected case on most rungs
		// of the fallback ladder.
		log.For("git").Debug("git.base_lookup_failed", "cmd", strings.Join(args, " "), "path", repoPath, "err", err.Error())
		return "", err
	}
	return string(out), nil
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
