package git

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
)

// Pushed is what PushBranch pushed: the branch and the full SHA of the tip
// it sent. On a failure after the tip was read, Head still names that tip;
// it is "" when the tip could not be read.
type Pushed struct {
	Branch string
	Head   string
}

// gitPushTimeout bounds a push, its pre-push hook and its credential
// helper included; a var so a test can shorten it.
var gitPushTimeout = gitNetworkTimeout

// gitPushWaitDelay is how long a push that ended (or was killed at its
// deadline) waits for its output pipe after git exits: ssh, git's child,
// can hold it open, and Wait would otherwise wait for ssh.
var gitPushWaitDelay = 5 * time.Second

// maxPushError bounds the git output a push's error carries: the error is
// shown on the session object every client reads.
const maxPushError = 1024

// urlUserinfo matches the userinfo of a URL (user, user:password or a
// token, up to the @), which a remote URL can carry as a credential.
var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)

// redactURLs strips the userinfo from every URL in s.
func redactURLs(s string) string { return urlUserinfo.ReplaceAllString(s, "${1}") }

// isBaseBranch reports whether branch is the workspace's base branch: the
// one ResolveBaseCommit resolves for the configured base ("" auto-detects),
// with any origin/ dropped. A base that resolves only to a checked-out
// HEAD names no branch. An unresolvable base is an error, never a "no".
func isBaseBranch(repoPath, branch, base string, r CommandRunner) (bool, error) {
	_, baseName, err := ResolveBaseCommit(repoPath, base, r)
	if err != nil {
		return false, err
	}
	return baseName != "HEAD" && strings.TrimPrefix(baseName, "origin/") == branch, nil
}

// PushBranch pushes branch's tip to origin's branch of the same name with a
// plain push of that exact commit (`push --porcelain origin
// <sha>:refs/heads/<branch>`): never a bare `git push`, which follows
// whatever upstream the branch has, never --force or --no-verify (a
// pre-push hook runs), and with no terminal prompt. base is the workspace's
// configured base branch ("" auto-detects): the base is never pushed, and
// a base that can't be resolved pushes nothing. After a push that worked,
// the branch's upstream is set to origin/<branch> when it is not already.
// Runs in the repository, not a worktree, so a paused session pushes too.
func PushBranch(repoPath, branch, base string, runner CommandRunner) (Pushed, error) {
	if repoPath == "" {
		// GitCommand would drop -C, and git would answer for whatever
		// repository holds the daemon's own directory.
		return Pushed{}, errors.New("push: no repository to push from")
	}
	r := defaultRunner(runner)
	pushed := Pushed{Branch: branch}
	isBase, err := isBaseBranch(repoPath, branch, base, r)
	if err != nil {
		return pushed, fmt.Errorf("can't tell the workspace's base branch: %w", err)
	}
	if isBase {
		return pushed, fmt.Errorf("branch %s is the workspace's base branch; loom never pushes it", branch)
	}
	out, err := runGitOutput(repoPath, r, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return pushed, fmt.Errorf("push %s: resolve the branch: %w", branch, err)
	}
	pushed.Head = strings.TrimSpace(out)

	ctx, cancel := context.WithTimeout(context.Background(), gitPushTimeout)
	defer cancel()
	c := internalexec.GitCommand(ctx, repoPath, "push", "--porcelain", "origin", pushed.Head+":refs/heads/"+branch)
	c.Env = append(c.Env, "GIT_TERMINAL_PROMPT=0")
	c.WaitDelay = gitPushWaitDelay
	output, err := r.CombinedOutput(c)
	if ctx.Err() == context.DeadlineExceeded {
		log.For("git").Warn("push.timeout", "repo", repoPath, "branch", branch, "timeout_ms", gitPushTimeout.Milliseconds())
		return pushed, fmt.Errorf("push %s: git did not answer in %s: %w", branch, gitPushTimeout, ErrTimeout)
	}
	if err != nil {
		text := redactURLs(strings.TrimSpace(string(output)))
		log.For("git").Warn("push.failed", "repo", repoPath, "branch", branch, "err", err.Error(), "output", boundOutput(text))
		return pushed, fmt.Errorf("push %s: %s", branch, boundTo(text, maxPushError))
	}
	setUpstream(repoPath, branch, r)
	return pushed, nil
}

// setUpstream makes origin/<branch> branch's upstream, as `push -u` would,
// unless it already is. The push worked, so a failure here is logged, not
// returned.
func setUpstream(repoPath, branch string, r CommandRunner) {
	want := map[string]string{
		"branch." + branch + ".remote": "origin",
		"branch." + branch + ".merge":  "refs/heads/" + branch,
	}
	for _, key := range []string{"branch." + branch + ".remote", "branch." + branch + ".merge"} {
		got, _ := runGitOutput(repoPath, r, "config", "--get", key)
		if strings.TrimSpace(got) == want[key] {
			continue
		}
		if _, err := runGitOutput(repoPath, r, "config", key, want[key]); err != nil {
			log.For("git").Warn("push.upstream_failed", "repo", repoPath, "branch", branch, "err", err.Error())
			return
		}
	}
}
