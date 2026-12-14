package git

import (
	"fmt"
	"strings"

	"github.com/aidan-bailey/loom/log"
)

// BranchRefusalKind says which check refused a branch (PrepareBranch).
type BranchRefusalKind int

const (
	// BranchInvalid is a name git does not take as a branch's, or one
	// starting with "-", which would reach `git worktree add` as an option.
	BranchInvalid BranchRefusalKind = iota + 1
	// BranchNotFound is a branch neither the repository nor origin has.
	BranchNotFound
	// BranchIsBase is the workspace's base branch itself, which a session
	// would commit to without review.
	BranchIsBase
	// BranchBaseUnresolved is a workspace whose base branch resolves
	// nowhere, so no base commit can be found for the session.
	BranchBaseUnresolved
	// BranchCheckedOut is a branch some worktree has checked out, which git
	// will not check out a second time.
	BranchCheckedOut
	// BranchDiverged is a local copy and origin's that each hold commits the
	// other lacks.
	BranchDiverged
	// BranchFetchFailed is a fetch of origin's copy that failed for any
	// reason but origin lacking the branch.
	BranchFetchFailed
)

// BranchRefusal is PrepareBranch's refusal of a branch. Its Error() is fit
// for the caller and never holds git's own output, which can carry a remote
// URL and its credential.
type BranchRefusal struct {
	Kind BranchRefusalKind
	msg  string
}

// Error is the refusal's message.
func (r *BranchRefusal) Error() string { return r.msg }

func refuseBranch(kind BranchRefusalKind, format string, args ...any) *BranchRefusal {
	return &BranchRefusal{Kind: kind, msg: fmt.Sprintf(format, args...)}
}

// PrepareBranch readies branch for a new session in repoPath, whose
// configured base branch is base ("" to detect it). It refuses what a
// session can't start on (a *BranchRefusal) and fast-forwards a local copy
// that is behind origin's; a branch only origin has is left for Setup to
// track. Any other error is a check that failed. The checks run local ones
// first, then the fetch, then the checked-out check right before the
// comparison, so the window before the fast-forward stays small. Nothing is
// changed on a refusal or a failure.
func PrepareBranch(repoPath, branch, base string, runner CommandRunner) error {
	r := defaultRunner(runner)
	if branch == "" || strings.HasPrefix(branch, "-") {
		return refuseBranch(BranchInvalid, "branch: not a valid branch name")
	}
	if _, err := runGitOutput(repoPath, r, "check-ref-format", "refs/heads/"+branch); err != nil {
		return refuseBranch(BranchInvalid, "branch: not a valid branch name")
	}

	_, baseName, err := ResolveBaseCommit(repoPath, base, r)
	if err != nil {
		return refuseBranch(BranchBaseUnresolved, "branch: the workspace's base branch can't be resolved: %v", err)
	}
	if baseName != "HEAD" && strings.TrimPrefix(baseName, "origin/") == branch {
		return refuseBranch(BranchIsBase, "branch %s is the workspace's base branch", branch)
	}

	remote, err := originCopy(repoPath, branch, r)
	if err != nil {
		return err
	}
	local, err := localCopy(repoPath, branch, r)
	if err != nil {
		return err
	}
	if local == "" && remote == "" {
		return refuseBranch(BranchNotFound, "branch: no such branch locally or on origin")
	}

	path, err := checkedOutAt(repoPath, branch, r)
	if err != nil {
		return err
	}
	if path != "" {
		return refuseBranch(BranchCheckedOut, "branch %s is checked out at %s", branch, path)
	}

	if local == "" || remote == "" || local == remote {
		return nil
	}
	ahead, err := isAncestorIn(repoPath, remote, local, r)
	if err != nil {
		return err
	}
	if ahead {
		return nil
	}
	behind, err := isAncestorIn(repoPath, local, remote, r)
	if err != nil {
		return err
	}
	if !behind {
		return refuseBranch(BranchDiverged, "branch %s has diverged from origin/%s (local %s, origin %s)", branch, branch, shortSHA(local), shortSHA(remote))
	}
	// A compare-and-swap: a ref moved since it was read is left alone.
	if _, err := runGitOutput(repoPath, r, "update-ref", "refs/heads/"+branch, remote, local); err != nil {
		return fmt.Errorf("fast-forward branch %s to origin/%s: %w", branch, branch, err)
	}
	return nil
}

// originCopy fetches origin's copy of branch and returns its tip, or "" when
// the repository has no origin remote or origin has no such branch (whatever
// a stale refs/remotes/origin/<branch> still holds). A fetch that fails for
// any other reason is a BranchFetchFailed refusal; git's error, which can
// name the remote's URL, goes to the log only.
func originCopy(repoPath, branch string, r CommandRunner) (string, error) {
	remotes, err := runGitOutput(repoPath, r, "remote")
	if err != nil {
		return "", fmt.Errorf("list the remotes of %s: %w", repoPath, err)
	}
	hasOrigin := false
	for _, line := range strings.Split(remotes, "\n") {
		if strings.TrimSpace(line) == "origin" {
			hasOrigin = true
		}
	}
	if !hasOrigin {
		return "", nil
	}
	sha, err := FetchBranch(repoPath, branch, r)
	switch {
	case err == nil:
		return sha, nil
	case strings.Contains(err.Error(), "couldn't find remote ref"):
		return "", nil
	default:
		log.For("git").Warn("prepare_branch.fetch_failed", "branch", branch, "path", repoPath, "err", err)
		return "", refuseBranch(BranchFetchFailed, "branch: the fetch of origin/%s failed (see serve.log)", branch)
	}
}

// localCopy is the tip of refs/heads/<branch>, "" when there is none. A
// failed lookup is an error, never an absence.
func localCopy(repoPath, branch string, r CommandRunner) (string, error) {
	out, err := runGitOutput(repoPath, r, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("look up branch %s: %w", branch, err)
	}
	return strings.TrimSpace(out), nil
}

// checkedOutAt is the path of the worktree, the repository's own checkout
// included, that has branch checked out, or "" when none has.
func checkedOutAt(repoPath, branch string, r CommandRunner) (string, error) {
	out, err := runGitOutput(repoPath, r, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list worktrees: %w", err)
	}
	for _, block := range strings.Split(out, "\n\n") {
		var path string
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				path = p
			}
			if line == "branch refs/heads/"+branch {
				return path, nil
			}
		}
	}
	return "", nil
}
