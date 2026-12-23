package git

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
)

// This file is the git half of the land queue (core's landq actions): the
// merge in the queue's own detached worktree, the one push of the base
// branch loom makes, the leased delete of a landed branch on origin, and the
// fast-forward of the owner's local base that Land shares.

// gitRun is one git invocation's settings: where it runs, how long it may
// take, the environment it adds to GitCommand's, whether stderr joins the
// answer, and the WaitDelay for a command whose child (ssh, a hook) may
// hold its output pipe after git has exited.
type gitRun struct {
	dir       string
	timeout   time.Duration
	env       []string
	combined  bool
	waitDelay time.Duration
}

// run runs git with args under g's settings and returns what it printed:
// stdout, or stdout and stderr when g.combined. On a failure out is still
// what git printed (stderr for a stdout-only run), and err wraps it; a
// command killed at its deadline is an ErrTimeout and prints nothing.
func (g gitRun) run(r CommandRunner, args ...string) (out string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), g.timeout)
	defer cancel()
	c := internalexec.GitCommand(ctx, g.dir, args...)
	c.Env = append(c.Env, g.env...)
	c.WaitDelay = g.waitDelay
	var raw []byte
	if g.combined {
		raw, err = r.CombinedOutput(c)
	} else {
		raw, err = r.Output(c)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("git %s: did not answer in %s: %w", gitVerb(args), g.timeout, ErrTimeout)
	}
	if err == nil {
		return string(raw), nil
	}
	var exitErr *exec.ExitError
	if !g.combined && errors.As(err, &exitErr) {
		raw = exitErr.Stderr
	}
	text := strings.TrimSpace(string(raw))
	return text, fmt.Errorf("git %s: %s (%w)", gitVerb(args), boundOutput(redactURLs(text)), err)
}

// gitVerb is the git command args run, past any leading "-c <key>=<value>".
func gitVerb(args []string) string {
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	return args[0]
}

// stdoutOf is a read-only git run in dir for checkoutWith and its kin.
func stdoutOf(r CommandRunner) func(dir string, args ...string) (string, error) {
	return func(dir string, args ...string) (string, error) { return runGitOutput(dir, r, args...) }
}

// noPrompt is the environment of every command here that could reach for a
// terminal or an editor.
var noPrompt = []string{"GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=:", "GIT_MERGE_AUTOEDIT=no"}

// Merged is what MergeNoFF found. Exactly one of SHA, Already, Conflicts
// and Refused is set when the error is nil.
type Merged struct {
	SHA       string   // the merge commit
	Already   bool     // commit is already reachable from base
	Conflicts []string // the conflicted paths; the merge was aborted
	Refused   string   // git's output for any other refusal (a hook, no identity)
}

// MergeNoFF syncs the detached worktree at checkout to base
// (SyncDetachedWorktree, which also discards a half-done merge a killed
// run left) and merges commit there with --no-ff, one -m per message. base
// and commit are full SHAs. It never passes --no-verify, so the
// repository's hooks run, and it opens no editor and asks for no input. An
// error is a failure to find out (a timeout, a checkout it could not sync),
// never a refusal; every outcome but SHA leaves the checkout at base with no
// merge in progress.
func MergeNoFF(repoPath, checkout, base, commit string, messages []string, runner CommandRunner) (Merged, error) {
	if repoPath == "" || checkout == "" {
		return Merged{}, errors.New("merge: no repository or checkout to merge in")
	}
	if !IsFullSHA(base) || !IsFullSHA(commit) {
		return Merged{}, fmt.Errorf("merge: %q and %q are not both full commit SHAs", base, commit)
	}
	if len(messages) == 0 {
		return Merged{}, errors.New("merge: no message for the merge commit")
	}
	r := defaultRunner(runner)
	already, err := IsAncestor(repoPath, commit, base, r)
	if err != nil {
		return Merged{}, err
	}
	if already {
		return Merged{Already: true}, nil
	}
	if err := SyncDetachedWorktree(repoPath, checkout, base, r); err != nil {
		return Merged{}, err
	}

	// rerere off: a user's recorded resolution would stage a conflict
	// (read as a refusal) and the merge would write the shared rr-cache.
	args := []string{"-c", "rerere.enabled=false", "merge", "--no-ff", "--no-autostash"}
	for _, m := range messages {
		args = append(args, "-m", m)
	}
	args = append(args, commit)
	run := gitRun{dir: checkout, timeout: gitLandTimeout, env: noPrompt, combined: true}
	out, mergeErr := run.run(r, args...)
	if mergeErr == nil {
		sha, err := runGitOutput(checkout, r, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return Merged{}, fmt.Errorf("read the merge commit: %w", err)
		}
		return Merged{SHA: strings.TrimSpace(sha)}, nil
	}
	if errors.Is(mergeErr, ErrTimeout) {
		return Merged{}, mergeErr
	}

	// The merge refused. Unmerged paths mean a conflict; anything else (a
	// hook, no identity) is a refusal with git's own words. Either way the
	// merge in progress, if there is one, is aborted.
	unmerged, err := runGitOutput(checkout, r, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		abortMerge(checkout, r)
		return Merged{}, fmt.Errorf("read the conflicted paths: %w", err)
	}
	paths := splitNUL(unmerged)
	if len(paths) > 0 {
		if err := (gitRun{dir: checkout, timeout: gitTimeout, env: noPrompt, combined: true}).runErr(r, "merge", "--abort"); err != nil {
			return Merged{}, fmt.Errorf("abort the conflicted merge: %w", err)
		}
		return Merged{Conflicts: paths}, nil
	}
	abortMerge(checkout, r)
	return Merged{Refused: boundOutput(redactURLs(out))}, nil
}

// runErr is run for a caller that wants only the failure.
func (g gitRun) runErr(r CommandRunner, args ...string) error {
	_, err := g.run(r, args...)
	return err
}

// abortMerge ends a merge a hook or a missing identity left half done. It
// fails when there is none to abort, which is the usual case, so its error
// is dropped; the next MergeNoFF syncs the checkout again regardless.
func abortMerge(checkout string, r CommandRunner) {
	_ = (gitRun{dir: checkout, timeout: gitTimeout, env: noPrompt, combined: true}).runErr(r, "merge", "--abort")
}

// splitNUL splits git's -z output into its distinct non-empty entries,
// sorted.
func splitNUL(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range strings.Split(s, "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// CommitExists reports whether sha, a full SHA, names a commit in the
// repository. A repository git cannot read is an error, never a "no".
func CommitExists(repoPath, sha string, runner CommandRunner) (bool, error) {
	if repoPath == "" || !IsFullSHA(sha) {
		return false, fmt.Errorf("commit check: %q is not a full commit SHA in a repository", sha)
	}
	_, found, err := refTip(repoPath, sha, defaultRunner(runner))
	return found, err
}

// refTip is the commit ref names. Exit status 1 is `rev-parse --verify
// --quiet`'s "no such ref"; any other failure is an error, never an absence.
func refTip(repoPath, ref string, r CommandRunner) (sha string, found bool, err error) {
	out, err := runGitOutput(repoPath, r, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("resolve %s: %w", ref, err)
	}
	sha = strings.TrimSpace(out)
	return sha, sha != "", nil
}

// IsAncestor reports whether ancestor is reachable from descendant, both
// full SHAs. A comparison git cannot make is an error, never a "no".
func IsAncestor(repoPath, ancestor, descendant string, runner CommandRunner) (bool, error) {
	if repoPath == "" || !IsFullSHA(ancestor) || !IsFullSHA(descendant) {
		return false, fmt.Errorf("compare %q with %q: not full commit SHAs in a repository", ancestor, descendant)
	}
	return isAncestorIn(repoPath, ancestor, descendant, defaultRunner(runner))
}

// ChangedPaths lists the paths that differ between the commits from and to
// (full SHAs), sorted, a rename as both its names, so a glob over the old
// path of a moved file still matches. A failure is an error, never an empty
// list.
func ChangedPaths(repoPath, from, to string, runner CommandRunner) ([]string, error) {
	if repoPath == "" || !IsFullSHA(from) || !IsFullSHA(to) {
		return nil, fmt.Errorf("changed paths %q..%q: not full commit SHAs in a repository", from, to)
	}
	out, err := runGitOutput(repoPath, defaultRunner(runner), "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", from, to, "--")
	if err != nil {
		return nil, fmt.Errorf("changed paths %s..%s: %w", shortSHA(from), shortSHA(to), err)
	}
	return splitNUL(out), nil
}

// ErrBaseMoved is PushBase's answer when origin's base branch is no longer
// where the commit was built on: the push was rejected as a non-fast-forward.
var ErrBaseMoved = errors.New("origin's base branch moved")

// PushRefusedError is a push origin answered and refused for a reason other
// than a moved base (a hook, permissions). Output is git's, URLs redacted.
type PushRefusedError struct{ Output string }

func (e *PushRefusedError) Error() string { return "push refused: " + e.Output }

// rejectedRefs reads what `git push --porcelain` printed per ref: the summary of
// every ref line flagged `!` (rejected or failed), as "[rejected] (fetch
// first)" or "[remote rejected] (hook declined)".
func rejectedRefs(output string) (summaries []string) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, "!\t") {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) == 3 {
			summaries = append(summaries, strings.TrimSpace(parts[2]))
		} else {
			summaries = append(summaries, "")
		}
	}
	return summaries
}

// pushRun is a push's settings: network-bound, never prompting, and
// returning at its deadline even while a hook's child holds the pipe.
func pushRun(repoPath string) gitRun {
	return gitRun{dir: repoPath, timeout: gitPushTimeout, env: []string{"GIT_TERMINAL_PROMPT=0"}, combined: true, waitDelay: gitPushWaitDelay}
}

// PushBase pushes sha to origin's base branch: the one push of the base
// loom makes, and only the land queue calls it. It is a plain push of that
// exact commit (`push --porcelain origin <sha>:refs/heads/<base>`), so a
// base that moved is rejected and nothing is overwritten; the owner's local
// branch is not touched. base is the branch name the caller resolved and
// configured the workspace's configured base branch ("" auto-detects), as
// PushBranch takes it: base must be that workspace's base branch and sha a
// full SHA, both checked before any push, and a base that cannot be
// resolved pushes nothing. The answer is nil, ErrBaseMoved
// (origin rejected a non-fast-forward), a *PushRefusedError (origin refused
// it: "[remote rejected]", a hook or permissions) or a plain error (nothing
// answered: unreachable, a timeout; or any other failed ref, such as
// "[remote failure]", which may have applied).
func PushBase(repoPath, base, configured, sha string, runner CommandRunner) error {
	if repoPath == "" {
		return errors.New("push: no repository to push from")
	}
	if !IsFullSHA(sha) {
		return fmt.Errorf("push %s: %q is not a full commit SHA", base, sha)
	}
	r := defaultRunner(runner)
	isBase, err := isBaseBranch(repoPath, base, configured, r)
	if err != nil {
		return fmt.Errorf("can't tell the workspace's base branch: %w", err)
	}
	if !isBase {
		return fmt.Errorf("push: %s is not the workspace's base branch", base)
	}
	out, err := pushRun(repoPath).run(r, "push", "--porcelain", "origin", sha+":refs/heads/"+base)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrTimeout) {
		log.For("git").Warn("push.timeout", "repo", repoPath, "branch", base, "timeout_ms", gitPushTimeout.Milliseconds())
		return fmt.Errorf("push %s: %w", base, err)
	}
	text := boundTo(redactURLs(strings.TrimSpace(out)), maxPushError)
	log.For("git").Warn("push.failed", "repo", repoPath, "branch", base, "err", err.Error(), "output", boundOutput(text))
	rejected := rejectedRefs(out)
	switch {
	case len(rejected) == 0:
		return fmt.Errorf("push %s: %s", base, text)
	case strings.HasPrefix(rejected[0], "[rejected]"):
		return fmt.Errorf("push %s: %w (%s)", base, ErrBaseMoved, redactURLs(rejected[0]))
	case strings.HasPrefix(rejected[0], "[remote rejected]"):
		return &PushRefusedError{Output: text}
	}
	// Any other "!" line ("[remote failure]") may be a push that applied:
	// a plain error, so the next tick's look at origin decides.
	return fmt.Errorf("push %s: %s", base, text)
}

// DeleteRemoteBranch deletes origin's branch while it is still at sha, a
// full SHA: it reads the branch (ls-remote), then deletes it with a lease on
// that exact commit, so a push that lands in between keeps the branch.
// deleted false with a why is a branch kept ("moved to <sha>", "already
// gone", or origin's own words for refusing the delete); an error is a
// failure to find out. It never deletes base, the workspace's base branch.
func DeleteRemoteBranch(repoPath, branch, sha, base string, runner CommandRunner) (deleted bool, why string, err error) {
	if repoPath == "" {
		return false, "", errors.New("delete: no repository to push from")
	}
	if !IsFullSHA(sha) {
		return false, "", fmt.Errorf("delete %s: %q is not a full commit SHA", branch, sha)
	}
	if branch == "" || branch == base {
		return false, "", fmt.Errorf("delete: %q is the base branch or no branch; loom never deletes it", branch)
	}
	r := defaultRunner(runner)
	if _, err := runGitOutput(repoPath, r, "check-ref-format", "refs/heads/"+branch); err != nil {
		return false, "", fmt.Errorf("delete: not a valid branch name %q", branch)
	}

	ref := "refs/heads/" + branch
	listed, err := (gitRun{dir: repoPath, timeout: gitPushTimeout, env: noPrompt, waitDelay: gitPushWaitDelay}).run(r, "ls-remote", "--heads", "origin", ref)
	if err != nil {
		return false, "", fmt.Errorf("delete %s: look at origin's branch: %w", branch, err)
	}
	at := ""
	for _, line := range strings.Split(listed, "\n") {
		if tip, name, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && name == ref {
			at = tip
		}
	}
	switch {
	case at == "":
		return false, "already gone", nil
	case at != sha:
		return false, "moved to " + shortSHA(at), nil
	}

	out, err := pushRun(repoPath).run(r, "push", "--porcelain", "--force-with-lease="+ref+":"+sha, "origin", ":"+ref)
	if err == nil {
		return true, "", nil
	}
	if errors.Is(err, ErrTimeout) {
		return false, "", fmt.Errorf("delete %s: %w", branch, err)
	}
	if rejected := rejectedRefs(out); len(rejected) > 0 {
		return false, redactURLs(rejected[0]), nil
	}
	return false, "", fmt.Errorf("delete %s: %s", branch, boundTo(redactURLs(strings.TrimSpace(out)), maxPushError))
}

// FFOutcome is what FastForwardBase did.
type FFOutcome string

const (
	FFForwarded FFOutcome = "fast_forwarded"  // the checkout was fast-forwarded
	FFRefMoved  FFOutcome = "ref_moved"       // checked out nowhere: the ref was moved
	FFUpToDate  FFOutcome = "up_to_date"      // local already holds target
	FFBehind    FFOutcome = "behind"          // dirty checkout: left alone
	FFDiverged  FFOutcome = "diverged"        // local holds commits target lacks
	FFBusy      FFOutcome = "busy"            // being rebased or bisected, or no longer checked out there
	FFNoLocal   FFOutcome = "no_local_branch" // the repository has no local base branch
)

// FastForward is FastForwardBase's answer.
type FastForward struct {
	Outcome FFOutcome
	Path    string // the checkout holding the branch, "" for none
	N       int    // FFBehind: first-parent commits behind; FFDiverged: commits target lacks
	Detail  string // FFBusy: why
	Head    string // the local branch's tip afterwards
}

// FastForwardBase moves the local branch name to target (a full SHA) by
// fast-forward only, with Land's rules: where the branch is checked out it
// runs `git merge --ff-only` there, after a status read of tracked files
// (GIT_OPTIONAL_LOCKS=0) and a check that the checkout still holds the
// branch, and git refuses, naming it, when target tracks a file the checkout
// ignores (merge overwrites those by default, unseen by the status); where
// it is checked out nowhere it moves the ref with a compare-and-swap
// `update-ref` on the tip it read. It writes no commit, stash, merge commit
// or reset, and moves exactly to target, never to a later read of any
// branch. from is the local tip the caller compared, "" to read it. Every
// outcome but FFForwarded and FFRefMoved changed nothing.
func FastForwardBase(repoPath, name, from, target string, runner CommandRunner) (FastForward, error) {
	if repoPath == "" || name == "" {
		return FastForward{}, errors.New("fast-forward: no repository or branch")
	}
	if !IsFullSHA(target) || (from != "" && !IsFullSHA(from)) {
		return FastForward{}, fmt.Errorf("fast-forward %s: %q and %q must be full commit SHAs", name, from, target)
	}
	r := defaultRunner(runner)
	local := from
	if local == "" {
		tip, found, err := refTip(repoPath, "refs/heads/"+name, r)
		if err != nil {
			return FastForward{}, fmt.Errorf("read %s: %w", name, err)
		}
		if !found {
			return FastForward{Outcome: FFNoLocal}, nil
		}
		local = tip
	}
	res := FastForward{Head: local}
	if local == target {
		res.Outcome = FFUpToDate
		return res, nil
	}
	descends, err := isAncestorIn(repoPath, local, target, r)
	if err != nil {
		return FastForward{}, err
	}
	if !descends {
		n, err := countCommits(repoPath, r, false, target+".."+local)
		if err != nil {
			return FastForward{}, err
		}
		res.Outcome, res.N = FFDiverged, n
		return res, nil
	}

	path, err := checkoutWith(stdoutOf(r), repoPath, name)
	var busy *branchBusyError
	switch {
	case errors.As(err, &busy):
		res.Outcome, res.Detail = FFBusy, busy.Error()
		return res, nil
	case err != nil:
		return FastForward{}, err
	}
	if path == "" {
		if _, err := (gitRun{dir: repoPath, timeout: gitTimeout, combined: true}).run(r, "update-ref", "refs/heads/"+name, target, local); err != nil {
			return FastForward{}, fmt.Errorf("move %s: %w", name, err)
		}
		return afterFastForward(repoPath, name, FFRefMoved, "", r)
	}

	res.Path = path
	dirty, err := (gitRun{dir: path, timeout: gitTimeout, env: []string{noOptionalLocks}}).run(r, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return FastForward{}, fmt.Errorf("read the status of %s: %w", path, err)
	}
	if countLines(dirty) > 0 {
		n, err := countCommits(repoPath, r, true, local+".."+target)
		if err != nil {
			return FastForward{}, err
		}
		res.Outcome, res.N = FFBehind, n
		return res, nil
	}
	// The owner may have switched branches since the listing: a
	// fast-forward would move whichever branch is checked out now.
	head, err := (gitRun{dir: path, timeout: gitTimeout}).run(r, "symbolic-ref", "-q", "HEAD")
	if err != nil || strings.TrimSpace(head) != "refs/heads/"+name {
		res.Outcome, res.Detail = FFBusy, fmt.Sprintf("%s is no longer checked out at %s", name, path)
		return res, nil
	}
	if _, err := (gitRun{dir: path, timeout: gitLandTimeout, combined: true}).run(r, "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", target); err != nil {
		return FastForward{}, fmt.Errorf("fast-forward %s at %s: %w", name, path, err)
	}
	return afterFastForward(repoPath, name, FFForwarded, path, r)
}

// afterFastForward reads where the branch is now, not where it was moved
// to: a base that moved past the target meanwhile makes a merge a no-op.
func afterFastForward(repoPath, name string, outcome FFOutcome, path string, r CommandRunner) (FastForward, error) {
	head, err := runGitOutput(repoPath, r, "rev-parse", "--verify", "refs/heads/"+name+"^{commit}")
	if err != nil {
		return FastForward{}, fmt.Errorf("read %s after landing: %w", name, err)
	}
	return FastForward{Outcome: outcome, Path: path, Head: strings.TrimSpace(head)}, nil
}

// countCommits is `git rev-list --count <rng>`, along the first parents
// only when firstParent.
func countCommits(repoPath string, r CommandRunner, firstParent bool, rng string) (int, error) {
	args := []string{"rev-list", "--count"}
	if firstParent {
		args = append(args, "--first-parent")
	}
	out, err := runGitOutput(repoPath, r, append(args, rng)...)
	if err != nil {
		return 0, fmt.Errorf("count %s: %w", rng, err)
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &n); err != nil {
		return 0, fmt.Errorf("count %s: git printed %q", rng, out)
	}
	return n, nil
}
