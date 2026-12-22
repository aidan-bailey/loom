package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pushRepo is a clone of a bare origin (both on main) with a worktree on a
// new branch feat holding one commit of its own; it returns the clone, the
// origin and the worktree.
func pushRepo(t *testing.T) (clone, origin, tree string) {
	t.Helper()
	clone = newClone(t, "main")
	origin = filepath.Join(filepath.Dir(clone), "origin.git")
	tree = filepath.Join(t.TempDir(), "feat")
	runGit(t, clone, "worktree", "add", "-q", "-b", "feat", tree)
	commitFile(t, tree, "feat.txt", "feat")
	return clone, origin, tree
}

// gitOutOrEmpty is git's trimmed stdout in dir, "" when the command fails.
func gitOutOrEmpty(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestPushBranch_PushesTheExactTipToOriginsBranch(t *testing.T) {
	clone, origin, _ := pushRepo(t)
	main := revParse(t, origin, "refs/heads/main")
	tip := revParse(t, clone, "refs/heads/feat")

	pushed, err := PushBranch(clone, "feat", "", nil)

	require.NoError(t, err)
	assert.Equal(t, Pushed{Branch: "feat", Head: tip}, pushed)
	assert.Equal(t, tip, revParse(t, origin, "refs/heads/feat"))
	assert.Equal(t, main, revParse(t, origin, "refs/heads/main"), "origin's main is untouched")
}

// TestPushBranch_SetsTheUpstreamAndMovesOneTrackingMain: a branch whose
// upstream is origin/main would have a bare `git push` update main.
func TestPushBranch_SetsTheUpstreamAndMovesOneTrackingMain(t *testing.T) {
	clone, origin, _ := pushRepo(t)
	runGit(t, clone, "branch", "--set-upstream-to=origin/main", "feat")
	main := revParse(t, origin, "refs/heads/main")

	_, err := PushBranch(clone, "feat", "", nil)

	require.NoError(t, err)
	assert.Equal(t, "origin", gitOutOrEmpty(clone, "config", "--get", "branch.feat.remote"))
	assert.Equal(t, "refs/heads/feat", gitOutOrEmpty(clone, "config", "--get", "branch.feat.merge"))
	assert.Equal(t, main, revParse(t, origin, "refs/heads/main"), "origin's main is untouched")
}

func TestPushBranch_AnUpToDatePushSucceeds(t *testing.T) {
	clone, _, _ := pushRepo(t)
	first, err := PushBranch(clone, "feat", "", nil)
	require.NoError(t, err)

	again, err := PushBranch(clone, "feat", "", nil)

	require.NoError(t, err)
	assert.Equal(t, first, again)
}

func TestPushBranch_ANonFastForwardIsAnErrorAndOriginKeepsItsTip(t *testing.T) {
	clone, origin, tree := pushRepo(t)
	first, err := PushBranch(clone, "feat", "", nil)
	require.NoError(t, err)
	runGit(t, tree, "commit", "--amend", "-qm", "rewritten")
	amended := revParse(t, clone, "refs/heads/feat")

	pushed, err := PushBranch(clone, "feat", "", nil)

	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "push feat: "), "got %q", err)
	assert.Equal(t, amended, pushed.Head, "a failure still names the tip it tried")
	assert.Equal(t, first.Head, revParse(t, origin, "refs/heads/feat"), "nothing is forced")
}

func TestPushBranch_NeverPushesTheBaseBranch(t *testing.T) {
	clone, origin, _ := pushRepo(t)
	commitFile(t, clone, "local.txt", "a local commit on main")
	main := revParse(t, origin, "refs/heads/main")

	_, err := PushBranch(clone, "main", "", nil)
	require.Error(t, err)
	assert.Equal(t, "branch main is the workspace's base branch; loom never pushes it", err.Error())
	assert.Equal(t, main, revParse(t, origin, "refs/heads/main"))

	_, err = PushBranch(clone, "feat", "nope", nil)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "can't tell the workspace's base branch: "), "got %q", err)
	assert.Empty(t, gitOutOrEmpty(origin, "rev-parse", "--verify", "-q", "refs/heads/feat"), "an unresolved base pushes nothing")
}

func TestPushBranch_TheErrorCarriesNoCredentialFromTheURL(t *testing.T) {
	clone, _, _ := pushRepo(t)
	runGit(t, clone, "remote", "set-url", "origin", "https://user:s3cret@127.0.0.1:1/x.git")

	_, err := PushBranch(clone, "feat", "", nil)

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
	assert.NotContains(t, err.Error(), "user:")
}

// TestRedactURLs_StripsEveryURLsUserinfo: git strips a credential from its
// own messages, but a hook or a helper that prints the URL as configured
// does not.
func TestRedactURLs_StripsEveryURLsUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		"fatal: unable to access 'https://user:s3cret@h/x.git/'":       "fatal: unable to access 'https://h/x.git/'",
		"to https://x-access-token:ghp_abc@github.com/o/r.git refused": "to https://github.com/o/r.git refused",
		"ssh://git@github.com/o/r and http://tok@h:8080/p":             "ssh://github.com/o/r and http://h:8080/p",
		"a password with an @: https://user:p@w@h/x.git":               "a password with an @: https://h/x.git",
		"git@github.com:o/r.git has no scheme and no secret":           "git@github.com:o/r.git has no scheme and no secret",
	} {
		assert.Equal(t, want, redactURLs(in), in)
	}
}

// TestPushBranch_ALongRefusalIsCut: a pre-push hook's refusal of any length
// reaches the session object cut to maxPushError.
func TestPushBranch_ALongRefusalIsCut(t *testing.T) {
	clone, _, _ := pushRepo(t)
	hook := filepath.Join(clone, ".git", "hooks", "pre-push")
	script := "#!/bin/sh\necho 'refused by the hook'\nhead -c 4000 /dev/zero | tr '\\0' x\nexit 1\n"
	require.NoError(t, os.WriteFile(hook, []byte(script), 0o755))

	_, err := PushBranch(clone, "feat", "", nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused by the hook")
	assert.LessOrEqual(t, len(err.Error()), len("push feat: ")+maxPushError+64, "bounded")
}

// pushRecorder runs every Output for real and records, then fails, every
// CombinedOutput: the push.
type pushRecorder struct{ pushes []*exec.Cmd }

func (r *pushRecorder) Run(c *exec.Cmd) error              { return c.Run() }
func (r *pushRecorder) Output(c *exec.Cmd) ([]byte, error) { return c.Output() }
func (r *pushRecorder) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	r.pushes = append(r.pushes, c)
	return []byte("refused"), errors.New("exit status 1")
}

func TestPushBranch_RunsWithNoPromptAndAWaitDelay(t *testing.T) {
	clone, _, _ := pushRepo(t)
	tip := revParse(t, clone, "refs/heads/feat")
	r := &pushRecorder{}

	_, err := PushBranch(clone, "feat", "", r)

	require.Error(t, err)
	require.Len(t, r.pushes, 1)
	c := r.pushes[0]
	assert.Contains(t, c.Env, "GIT_TERMINAL_PROMPT=0")
	assert.Positive(t, c.WaitDelay)
	want := []string{"push", "--porcelain", "origin", tip + ":refs/heads/feat"}
	assert.Equal(t, want, c.Args[len(c.Args)-len(want):])
	assert.False(t, slices.Contains(c.Args, "--force") || slices.Contains(c.Args, "--no-verify"))
}

// TestPushBranch_ATimedOutPushReturnsWhileAChildHoldsThePipe: a hook's
// child (as ssh is git's) keeps the output pipe open after git is killed;
// WaitDelay lets the push return anyway.
func TestPushBranch_ATimedOutPushReturnsWhileAChildHoldsThePipe(t *testing.T) {
	clone, _, _ := pushRepo(t)
	hook := filepath.Join(clone, ".git", "hooks", "pre-push")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755))
	oldTimeout, oldDelay := gitPushTimeout, gitPushWaitDelay
	gitPushTimeout, gitPushWaitDelay = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { gitPushTimeout, gitPushWaitDelay = oldTimeout, oldDelay })

	start := time.Now()
	_, err := PushBranch(clone, "feat", "", nil)

	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTimeout), "got %v", err)
	assert.Less(t, time.Since(start), 5*time.Second)
}
