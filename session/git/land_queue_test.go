package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landQueue is the fixture of the land queue's helpers: a clone of a bare
// origin (both on main) with a branch feat holding one commit, pushed to
// origin, and the path of the detached checkout the merge runs in.
type landQueue struct {
	clone, origin, tree, checkout string
	base, commit                  string // origin's main, and feat's tip
}

func landQueueRepo(t *testing.T) landQueue {
	t.Helper()
	clone, origin, tree := pushRepo(t)
	_, err := PushBranch(clone, "feat", "", nil)
	require.NoError(t, err)
	return landQueue{
		clone: clone, origin: origin, tree: tree,
		checkout: filepath.Join(clone, ".loom", "land-checkout"),
		base:     revParse(t, clone, "refs/heads/main"),
		commit:   revParse(t, clone, "refs/heads/feat"),
	}
}

// conflictingBase moves main (and origin's) to a commit that conflicts with
// feat's on feat.txt, and returns the new tip.
func (f *landQueue) conflictingBase(t *testing.T) string {
	t.Helper()
	commitFile(t, f.clone, "feat.txt", "main's own")
	runGit(t, f.clone, "push", "-q", "origin", "main")
	f.base = revParse(t, f.clone, "refs/heads/main")
	return f.base
}

var landMessages = []string{"Merge feat", "Landed-by: loom land queue"}

// recorder runs every command for real and keeps each one.
type recorder struct {
	CommandRunner
	cmds []*exec.Cmd
}

func newRecorder() *recorder { return &recorder{CommandRunner: internalexec.Default{}} }

func (r *recorder) Output(c *exec.Cmd) ([]byte, error) {
	r.cmds = append(r.cmds, c)
	return r.CommandRunner.Output(c)
}

func (r *recorder) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	r.cmds = append(r.cmds, c)
	return r.CommandRunner.CombinedOutput(c)
}

func (r *recorder) with(args ...string) []*exec.Cmd {
	var out []*exec.Cmd
	for _, c := range r.cmds {
		if hasArgs(c, args...) {
			out = append(out, c)
		}
	}
	return out
}

func TestMergeNoFF_MakesAMergeCommitOfTheBaseAndTheCommit(t *testing.T) {
	f := landQueueRepo(t)
	head, status := revParse(t, f.clone, "HEAD"), gitOut(t, f.clone, "status", "--porcelain", "--untracked-files=no")

	got, err := MergeNoFF(f.clone, f.checkout, f.base, f.commit, landMessages, nil)

	require.NoError(t, err)
	require.NotEmpty(t, got.SHA, "%+v", got)
	assert.False(t, got.Already)
	assert.Empty(t, got.Conflicts)
	assert.Empty(t, got.Refused)
	assert.Equal(t, got.SHA+" "+f.base+" "+f.commit, gitOut(t, f.clone, "rev-list", "--parents", "-n1", got.SHA))
	assert.Equal(t, "Merge feat", gitOut(t, f.clone, "log", "-1", "--format=%s", got.SHA))
	body := gitOut(t, f.clone, "log", "-1", "--format=%B", got.SHA)
	trailers := exec.Command("git", "-C", f.clone, "interpret-trailers", "--parse")
	trailers.Stdin = strings.NewReader(body)
	out, err := trailers.Output()
	require.NoError(t, err)
	assert.Equal(t, "Landed-by: loom land queue", strings.TrimSpace(string(out)))
	assert.Equal(t, head, revParse(t, f.clone, "HEAD"))
	assert.Equal(t, f.base, revParse(t, f.clone, "refs/heads/main"))
	assert.Equal(t, status, gitOut(t, f.clone, "status", "--porcelain", "--untracked-files=no"))
}

func TestMergeNoFF_ACommitAlreadyOnTheBaseIsAlready(t *testing.T) {
	f := landQueueRepo(t)

	got, err := MergeNoFF(f.clone, f.checkout, f.base, f.base, landMessages, nil)

	require.NoError(t, err)
	assert.Equal(t, Merged{Already: true}, got)
	assert.NoDirExists(t, f.checkout, "nothing to merge, nothing to check out")
}

func TestMergeNoFF_AConflictNamesThePathsAndLeavesNoMergeBehind(t *testing.T) {
	f := landQueueRepo(t)
	base := f.conflictingBase(t)

	got, err := MergeNoFF(f.clone, f.checkout, base, f.commit, landMessages, nil)

	require.NoError(t, err)
	assert.Equal(t, Merged{Conflicts: []string{"feat.txt"}}, got)
	assert.Empty(t, gitOut(t, f.checkout, "status", "--porcelain"))
	assert.Equal(t, base, revParse(t, f.checkout, "HEAD"))
	out, err := exec.Command("git", "-C", f.checkout, "rev-parse", "-q", "--verify", "MERGE_HEAD").Output()
	assert.Error(t, err, "no MERGE_HEAD, got %q", out)
}

// A user's rerere, with autoUpdate, would resolve a conflict it has seen
// before and stage it, which reads as a refusal with no conflicted path, and
// would write the repository's shared rr-cache. The land merge runs with
// rerere off.
func TestMergeNoFF_AUsersRerereChangesNothing(t *testing.T) {
	f := landQueueRepo(t)
	base := f.conflictingBase(t)
	runGit(t, f.clone, "config", "rerere.enabled", "true")
	runGit(t, f.clone, "config", "rerere.autoUpdate", "true")
	// Resolve the same conflict once in the owner's checkout, so rerere
	// records it, then undo that merge.
	out, err := exec.Command("git", "-C", f.clone, "merge", "--no-edit", "feat").CombinedOutput()
	require.Error(t, err, "the merge conflicts: %s", out)
	require.NoError(t, os.WriteFile(filepath.Join(f.clone, "feat.txt"), []byte("resolved\n"), 0o644))
	runGit(t, f.clone, "add", "feat.txt")
	runGit(t, f.clone, "commit", "-q", "--no-edit")
	runGit(t, f.clone, "reset", "-q", "--hard", base)
	cache := filepath.Join(f.clone, ".git", "rr-cache")
	before, err := os.ReadDir(cache)
	require.NoError(t, err)
	require.NotEmpty(t, before, "rerere recorded the resolution")

	got, err := MergeNoFF(f.clone, f.checkout, base, f.commit, landMessages, nil)

	require.NoError(t, err)
	assert.Equal(t, Merged{Conflicts: []string{"feat.txt"}}, got)
	after, err := os.ReadDir(cache)
	require.NoError(t, err)
	assert.Equal(t, len(before), len(after), "the rr-cache is left as it was")
}

func TestMergeNoFF_AHookThatRefusesIsARefusalWithItsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell hook")
	}
	f := landQueueRepo(t)
	hook := filepath.Join(f.clone, ".git", "hooks", "commit-msg")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho no thanks\nexit 1\n"), 0o755))

	got, err := MergeNoFF(f.clone, f.checkout, f.base, f.commit, landMessages, nil)

	require.NoError(t, err)
	assert.Contains(t, got.Refused, "no thanks")
	assert.Empty(t, got.SHA)
	assert.Empty(t, got.Conflicts)
	assert.Empty(t, gitOut(t, f.checkout, "status", "--porcelain"))
}

func TestMergeNoFF_NoIdentityIsARefusal(t *testing.T) {
	f := landQueueRepo(t)
	runGit(t, f.clone, "config", "--unset", "user.email")
	runGit(t, f.clone, "config", "--unset", "user.name")
	runGit(t, f.clone, "config", "user.useConfigOnly", "true")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)

	got, err := MergeNoFF(f.clone, f.checkout, f.base, f.commit, landMessages, nil)

	require.NoError(t, err)
	assert.NotEmpty(t, got.Refused, "%+v", got)
	assert.Empty(t, got.SHA)
	assert.Equal(t, f.base, revParse(t, f.clone, "refs/heads/main"))
}

func TestMergeNoFF_DiscardsAHalfDoneMergeFromBefore(t *testing.T) {
	f := landQueueRepo(t)
	original := f.base
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, f.clone, "worktree", "add", "-q", "-b", "other", other, original)
	commitFile(t, other, "clean.txt", "clean")
	clean := revParse(t, other, "HEAD")
	base := f.conflictingBase(t)

	// Leave the checkout mid-conflict, as a daemon killed during a merge would.
	require.NoError(t, SyncDetachedWorktree(f.clone, f.checkout, base, nil))
	require.Error(t, exec.Command("git", "-C", f.checkout, "merge", "--no-ff", "-m", "x", f.commit).Run())
	require.NoError(t, exec.Command("git", "-C", f.checkout, "rev-parse", "-q", "--verify", "MERGE_HEAD").Run(), "the conflict is left in place")

	got, err := MergeNoFF(f.clone, f.checkout, base, clean, landMessages, nil)

	require.NoError(t, err)
	require.NotEmpty(t, got.SHA, "%+v", got)
	assert.Equal(t, got.SHA+" "+base+" "+clean, gitOut(t, f.clone, "rev-list", "--parents", "-n1", got.SHA))
	assert.Empty(t, gitOut(t, f.checkout, "status", "--porcelain"))
}

func TestMergeNoFF_RunsWithNoEditorNoPromptAndNoNoVerify(t *testing.T) {
	f := landQueueRepo(t)
	rec := newRecorder()

	_, err := MergeNoFF(f.clone, f.checkout, f.base, f.commit, landMessages, rec)

	require.NoError(t, err)
	merges := rec.with("merge", "--no-ff")
	require.Len(t, merges, 1)
	c := merges[0]
	assert.NotContains(t, c.Args, "--no-verify")
	assert.Contains(t, c.Args, f.commit)
	assert.Equal(t, []string{"-c", "rerere.enabled=false", "merge"}, c.Args[3:6], "a user's rerere never resolves or records the land's merge")
	assert.Contains(t, c.Env, "GIT_EDITOR=:")
	assert.Contains(t, c.Env, "GIT_TERMINAL_PROMPT=0")
	var ms []string
	for i, a := range c.Args {
		if a == "-m" {
			ms = append(ms, c.Args[i+1])
		}
	}
	assert.Equal(t, landMessages, ms, "one -m per message")
	assert.Equal(t, []string{"-C", f.checkout}, c.Args[1:3], "git -C <checkout>: the merge runs in the land queue's own worktree")
}

func TestMergeNoFF_RefusesWhatIsNotAFullSHAOrHasNoMessage(t *testing.T) {
	f := landQueueRepo(t)

	_, err := MergeNoFF(f.clone, f.checkout, "main", f.commit, landMessages, nil)
	assert.Error(t, err)
	_, err = MergeNoFF(f.clone, f.checkout, f.base, "feat", landMessages, nil)
	assert.Error(t, err)
	_, err = MergeNoFF(f.clone, f.checkout, f.base, f.commit, nil, nil)
	assert.Error(t, err)
	assert.NoDirExists(t, f.checkout)
}

// movedOrigin has another clone push a commit to origin's main, and
// returns it.
func movedOrigin(t *testing.T, f landQueue) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(f.clone), "clone", "-q", f.origin, other)
	runGit(t, other, "config", "user.email", "o@example.com")
	runGit(t, other, "config", "user.name", "Other")
	commitFile(t, other, "other.txt", "other")
	runGit(t, other, "push", "-q", "origin", "main")
	return revParse(t, other, "HEAD")
}

func TestPushBase_PushesTheExactCommitToOriginsBase(t *testing.T) {
	f := landQueueRepo(t)
	merged, err := MergeNoFF(f.clone, f.checkout, f.base, f.commit, landMessages, nil)
	require.NoError(t, err)
	require.NotEmpty(t, merged.SHA)

	require.NoError(t, PushBase(f.clone, "main", "", merged.SHA, nil))

	assert.Equal(t, merged.SHA, revParse(t, f.origin, "refs/heads/main"))
	assert.Equal(t, f.base, revParse(t, f.clone, "refs/heads/main"), "the owner's local main did not move")
}

func TestPushBase_AMovedBaseIsErrBaseMovedAndOriginKeepsItsTip(t *testing.T) {
	f := landQueueRepo(t)
	theirs := movedOrigin(t, f)

	err := PushBase(f.clone, "main", "", f.commit, nil)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrBaseMoved)
	var refused *PushRefusedError
	assert.False(t, errors.As(err, &refused))
	assert.Equal(t, theirs, revParse(t, f.origin, "refs/heads/main"))
}

func TestPushBase_AMovedBaseThatTheCloneHasFetchedIsErrBaseMovedToo(t *testing.T) {
	f := landQueueRepo(t)
	movedOrigin(t, f)
	runGit(t, f.clone, "fetch", "-q", "origin")

	err := PushBase(f.clone, "main", "", f.commit, nil)

	assert.ErrorIs(t, err, ErrBaseMoved)
}

func TestPushBase_AHookRefusalIsAPushRefusedError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell hook")
	}
	f := landQueueRepo(t)
	hook := filepath.Join(f.origin, "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'declined by https://user:s3cret@example.com/x'\nexit 1\n"), 0o755))

	err := PushBase(f.clone, "main", "", f.commit, nil)

	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrBaseMoved)
	var refused *PushRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Output, "declined")
	assert.NotContains(t, refused.Output, "s3cret")
	assert.NotContains(t, err.Error(), "s3cret")
	assert.Equal(t, f.base, revParse(t, f.origin, "refs/heads/main"))
}

func TestPushBase_AnUnreachableOriginIsNeitherOfThose(t *testing.T) {
	f := landQueueRepo(t)
	runGit(t, f.clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nowhere.git"))

	err := PushBase(f.clone, "main", "", f.commit, nil)

	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrBaseMoved)
	var refused *PushRefusedError
	assert.False(t, errors.As(err, &refused), "%v", err)
}

// cannedPush runs every command for real but a push, which answers out and
// fails, as git does when a ref line is flagged "!".
type cannedPush struct {
	CommandRunner
	out string
}

func (c cannedPush) CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	if hasArgs(cmd, "push") {
		return []byte(c.out), errors.New("exit status 1")
	}
	return c.CommandRunner.CombinedOutput(cmd)
}

func TestPushBase_OnlyARemoteRejectionIsAPushRefusedError(t *testing.T) {
	f := landQueueRepo(t)
	ref := "!\t" + f.commit + ":refs/heads/main\t"
	for _, tc := range []struct {
		name, line string
		refused    bool
		moved      bool
	}{
		{"a hook declined it", "[remote rejected] (pre-receive hook declined)", true, false},
		{"origin's base moved", "[rejected] (fetch first)", false, true},
		{"the remote failed to report", "[remote failure] (remote failed to report status)", false, false},
		{"a summary git may add later", "[something new] (who knows)", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := "To " + f.origin + "\n" + ref + tc.line + "\nDone\n"

			err := PushBase(f.clone, "main", "", f.commit, cannedPush{CommandRunner: internalexec.Default{}, out: out})

			require.Error(t, err)
			var refused *PushRefusedError
			assert.Equal(t, tc.refused, errors.As(err, &refused), "%v", err)
			assert.Equal(t, tc.moved, errors.Is(err, ErrBaseMoved), "%v", err)
		})
	}
}

func TestPushBase_RefusesAShaThatIsNotFullOrABranchThatIsNotTheBase(t *testing.T) {
	f := landQueueRepo(t)
	rec := newRecorder()

	assert.Error(t, PushBase(f.clone, "feat", "", f.commit, rec))
	assert.Error(t, PushBase(f.clone, "main", "", "feat", rec))
	assert.Error(t, PushBase(f.clone, "main", "", f.commit[:12], rec))
	assert.Error(t, PushBase("", "main", "", f.commit, rec))

	assert.Empty(t, rec.with("push"), "no push was made")
	assert.Equal(t, f.base, revParse(t, f.origin, "refs/heads/main"))
}

func TestPushBase_PushesAConfiguredBaseThatIsNotTheDefault(t *testing.T) {
	clone := newClone(t, "main", "develop")
	origin := filepath.Join(filepath.Dir(clone), "origin.git")
	tree := filepath.Join(t.TempDir(), "work")
	runGit(t, clone, "worktree", "add", "-q", "-b", "work", tree, "origin/develop")
	commitFile(t, tree, "work.txt", "work")
	sha := revParse(t, tree, "HEAD")
	main := revParse(t, origin, "refs/heads/main")

	require.NoError(t, PushBase(clone, "develop", "develop", sha, nil))
	assert.Equal(t, sha, revParse(t, origin, "refs/heads/develop"))

	err := PushBase(clone, "main", "develop", sha, nil)
	require.Error(t, err)
	assert.Equal(t, main, revParse(t, origin, "refs/heads/main"), "the default branch is not this workspace's base")
}

func TestPushBase_AnUnresolvableConfiguredBaseIsAnErrorAndPushesNothing(t *testing.T) {
	f := landQueueRepo(t)
	rec := newRecorder()

	err := PushBase(f.clone, "main", "nope", f.commit, rec)

	require.Error(t, err)
	assert.Empty(t, rec.with("push"))
	assert.Equal(t, f.base, revParse(t, f.origin, "refs/heads/main"))
}

func TestPushBase_RunsWithNoPromptAndAWaitDelay(t *testing.T) {
	f := landQueueRepo(t)
	r := &pushRecorder{}

	err := PushBase(f.clone, "main", "", f.commit, r)

	require.Error(t, err)
	require.Len(t, r.pushes, 1)
	c := r.pushes[0]
	assert.Contains(t, c.Env, "GIT_TERMINAL_PROMPT=0")
	assert.Positive(t, c.WaitDelay)
	want := []string{"push", "--porcelain", "origin", f.commit + ":refs/heads/main"}
	assert.Equal(t, want, c.Args[len(c.Args)-len(want):])
	assert.False(t, slices.Contains(c.Args, "--force") || slices.Contains(c.Args, "--no-verify"))
}

func TestDeleteRemoteBranch_DeletesABranchStillAtTheCommit(t *testing.T) {
	f := landQueueRepo(t)

	deleted, why, err := DeleteRemoteBranch(f.clone, "feat", f.commit, "main", nil)

	require.NoError(t, err)
	assert.True(t, deleted, "why: %q", why)
	assert.Empty(t, gitOut(t, f.clone, "ls-remote", "--heads", "origin", "feat"))
	assert.Equal(t, f.commit, revParse(t, f.clone, "refs/heads/feat"), "the clone's own feat is untouched")
}

func TestDeleteRemoteBranch_KeepsABranchThatMoved(t *testing.T) {
	f := landQueueRepo(t)
	commitFile(t, f.tree, "more.txt", "more")
	second := revParse(t, f.tree, "HEAD")
	_, err := PushBranch(f.clone, "feat", "", nil)
	require.NoError(t, err)

	deleted, why, err := DeleteRemoteBranch(f.clone, "feat", f.commit, "main", nil)

	require.NoError(t, err)
	assert.False(t, deleted)
	assert.True(t, strings.HasPrefix(why, "moved to "), "why: %q", why)
	assert.Contains(t, why, second[:12])
	assert.Equal(t, second, revParse(t, f.origin, "refs/heads/feat"))
}

func TestDeleteRemoteBranch_ABranchAlreadyGoneIsKeptAsGone(t *testing.T) {
	f := landQueueRepo(t)
	runGit(t, f.clone, "push", "-q", "origin", ":feat")

	deleted, why, err := DeleteRemoteBranch(f.clone, "feat", f.commit, "main", nil)

	require.NoError(t, err)
	assert.False(t, deleted)
	assert.Equal(t, "already gone", why)
}

func TestDeleteRemoteBranch_NeverDeletesTheBase(t *testing.T) {
	f := landQueueRepo(t)

	deleted, _, err := DeleteRemoteBranch(f.clone, "main", f.base, "main", nil)

	require.Error(t, err)
	assert.False(t, deleted)
	assert.Equal(t, f.base, revParse(t, f.origin, "refs/heads/main"))
}

func TestDeleteRemoteBranch_RefusesAShaThatIsNotFull(t *testing.T) {
	f := landQueueRepo(t)

	deleted, _, err := DeleteRemoteBranch(f.clone, "feat", "feat", "main", nil)

	require.Error(t, err)
	assert.False(t, deleted)
	assert.Equal(t, f.commit, revParse(t, f.origin, "refs/heads/feat"))
}

// pushingRunner has someone push to origin's feat just before the delete
// runs, as a push in the window between the look and the delete would.
type pushingRunner struct {
	CommandRunner
	t    *testing.T
	tree string
	done bool
}

func (r *pushingRunner) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	if !r.done && hasArgs(c, "push") {
		r.done = true
		commitFile(r.t, r.tree, "late.txt", "late")
		runGit(r.t, r.tree, "push", "-q", "origin", "HEAD:refs/heads/feat")
	}
	return r.CommandRunner.CombinedOutput(c)
}

func TestDeleteRemoteBranch_TheLeaseHoldsWhenTheBranchMovesAfterTheLook(t *testing.T) {
	f := landQueueRepo(t)
	r := &pushingRunner{CommandRunner: internalexec.Default{}, t: t, tree: f.tree}

	deleted, why, err := DeleteRemoteBranch(f.clone, "feat", f.commit, "main", r)

	require.NoError(t, err)
	require.True(t, r.done, "the race ran")
	assert.False(t, deleted)
	assert.NotEmpty(t, why)
	assert.Equal(t, revParse(t, f.tree, "HEAD"), revParse(t, f.origin, "refs/heads/feat"), "the branch stands where its pusher left it")
}

func TestDeleteRemoteBranch_TheDeleteNamesItsLeaseAndNeverForces(t *testing.T) {
	f := landQueueRepo(t)
	rec := newRecorder()

	_, _, err := DeleteRemoteBranch(f.clone, "feat", f.commit, "main", rec)

	require.NoError(t, err)
	pushes := rec.with("push")
	require.Len(t, pushes, 1)
	c := pushes[0]
	want := []string{"push", "--porcelain", "--force-with-lease=refs/heads/feat:" + f.commit, "origin", ":refs/heads/feat"}
	assert.Equal(t, want, c.Args[len(c.Args)-len(want):])
	assert.Contains(t, c.Env, "GIT_TERMINAL_PROMPT=0")
	assert.Positive(t, c.WaitDelay)
	assert.False(t, slices.Contains(c.Args, "--force") || slices.Contains(c.Args, "--no-verify"))
}

// ffFixture is a repository with main checked out and a session worktree on
// branch s holding two commits of its own; target is s's tip.
func ffFixture(t *testing.T) (repo, tree, target string) {
	t.Helper()
	repo = newRepo(t, "main")
	tree = filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-q", "-b", "s", tree)
	commitFile(t, tree, "a.txt", "a")
	commitFile(t, tree, "b.txt", "b")
	return repo, tree, revParse(t, tree, "HEAD")
}

func TestFastForwardBase_FastForwardsACleanCheckout(t *testing.T) {
	repo, _, target := ffFixture(t)

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFForwarded, got.Outcome)
	assert.Equal(t, resolvedPath(repo), resolvedPath(got.Path))
	assert.Equal(t, target, got.Head)
	assert.Equal(t, target, revParse(t, repo, "refs/heads/main"))
	assert.FileExists(t, filepath.Join(repo, "b.txt"))
}

func TestFastForwardBase_MovesTheRefWhenCheckedOutNowhere(t *testing.T) {
	repo, _, target := ffFixture(t)
	runGit(t, repo, "checkout", "-q", "--detach")

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFRefMoved, got.Outcome)
	assert.Empty(t, got.Path)
	assert.Equal(t, target, got.Head)
	assert.Equal(t, target, revParse(t, repo, "refs/heads/main"))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"), "no checkout holds main, so none was written")
}

// twoLands is a repository with main checked out and, on branch s, two
// --no-ff merges of a two-commit topic each: main is two lands behind s's
// tip along the first parents, and six commits behind in all.
func twoLands(t *testing.T) (repo, target string) {
	t.Helper()
	repo = newRepo(t, "main")
	tree := filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-q", "-b", "s", tree)
	for _, topic := range []string{"one", "two"} {
		runGit(t, tree, "checkout", "-q", "-b", topic)
		commitFile(t, tree, topic+"-a.txt", "a")
		commitFile(t, tree, topic+"-b.txt", "b")
		runGit(t, tree, "checkout", "-q", "s")
		runGit(t, tree, "merge", "--no-ff", "-q", "-m", "land "+topic, topic)
	}
	target = revParse(t, tree, "HEAD")
	require.Equal(t, "6", gitOut(t, repo, "rev-list", "--count", "main.."+target), "the plain count is not the lands")
	return repo, target
}

func TestFastForwardBase_ADirtyCheckoutIsLeftAndCountsTheLandsBehind(t *testing.T) {
	repo, target := twoLands(t)
	before := revParse(t, repo, "refs/heads/main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("edited"), 0o644))

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFBehind, got.Outcome)
	assert.Equal(t, 2, got.N)
	assert.Equal(t, resolvedPath(repo), resolvedPath(got.Path))
	assert.Equal(t, before, got.Head)
	assert.Equal(t, "edited", readFile(t, filepath.Join(repo, "README.md")))
	unchanged(t, repo, before)
	assert.NoFileExists(t, filepath.Join(repo, "one-a.txt"))
}

func TestFastForwardBase_AnUntrackedFileAloneDoesNotMakeACheckoutDirty(t *testing.T) {
	repo, _, target := ffFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "scratch.txt"), []byte("x"), 0o644))

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFForwarded, got.Outcome)
	assert.FileExists(t, filepath.Join(repo, "scratch.txt"))
}

// The land queue calls it with no from, on the owner's checkout.
func TestFastForwardBase_RefusesToOverwriteAnIgnoredFileOfTheOwners(t *testing.T) {
	repo, tree, _ := ffFixture(t)
	mine := ownersSecret(t, repo, tree, true)
	before := revParse(t, repo, "refs/heads/main")

	_, err := FastForwardBase(repo, "main", "", revParse(t, tree, "HEAD"), nil)

	require.Error(t, err)
	assert.ErrorContains(t, err, "secret.env")
	unchanged(t, repo, before)
	assert.Equal(t, "the owner's", readFile(t, mine))
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestFastForwardBase_AnIgnoredFileTheTargetDoesNotTrackIsKept(t *testing.T) {
	repo, tree, target := ffFixture(t)
	mine := ownersSecret(t, repo, tree, false)

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFForwarded, got.Outcome)
	assert.Equal(t, target, revParse(t, repo, "refs/heads/main"))
	assert.Equal(t, "the owner's", readFile(t, mine))
}

func TestFastForwardBase_ACheckoutWithItsOwnCommitsIsDivergedAndCounted(t *testing.T) {
	repo, _, target := ffFixture(t)
	commitFile(t, repo, "own.txt", "own")
	commitFile(t, repo, "own2.txt", "own")
	local := revParse(t, repo, "refs/heads/main")

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFDiverged, got.Outcome)
	assert.Equal(t, 2, got.N)
	assert.Equal(t, gitOut(t, repo, "rev-list", "--count", target+".."+local), "2")
	assert.Equal(t, local, got.Head)
	unchanged(t, repo, local)
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestFastForwardBase_ARefAheadOfTheTargetIsLeftAndCounted(t *testing.T) {
	repo := newRepo(t, "main")
	target := revParse(t, repo, "HEAD")
	commitFile(t, repo, "one.txt", "1")
	commitFile(t, repo, "two.txt", "2")
	local := revParse(t, repo, "refs/heads/main")
	runGit(t, repo, "checkout", "-q", "--detach")

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFDiverged, got.Outcome)
	assert.Equal(t, 2, got.N)
	unchanged(t, repo, local)
}

func TestFastForwardBase_ABranchBeingRebasedIsBusy(t *testing.T) {
	g, repo := rebaseMainInTheCheckout(t)
	before := revParse(t, repo, "refs/heads/main")
	target := revParse(t, g.worktreePath, "HEAD")

	got, err := FastForwardBase(repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFBusy, got.Outcome)
	assert.Contains(t, got.Detail, "main is being rebased or bisected at ")
	unchanged(t, repo, before)
	assert.NoFileExists(t, filepath.Join(repo, "a.txt"))
}

func TestFastForwardBase_AlreadyThere(t *testing.T) {
	repo, _, _ := ffFixture(t)
	tip := revParse(t, repo, "refs/heads/main")

	got, err := FastForwardBase(repo, "main", "", tip, nil)

	require.NoError(t, err)
	assert.Equal(t, FFUpToDate, got.Outcome)
	assert.Equal(t, tip, got.Head)
	unchanged(t, repo, tip)
}

func TestFastForwardBase_NoLocalBranch(t *testing.T) {
	repo, _, target := ffFixture(t)

	got, err := FastForwardBase(repo, "release", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, FFNoLocal, got.Outcome)
	assert.False(t, localBranchExists(t, repo, "release"))
}

func TestFastForwardBase_TargetMustBeAFullSHA(t *testing.T) {
	repo, _, _ := ffFixture(t)
	before := revParse(t, repo, "refs/heads/main")

	_, err := FastForwardBase(repo, "main", "", "s", nil)

	require.Error(t, err)
	unchanged(t, repo, before)
}

func TestFastForwardBase_AMovedFromFailsTheCompareAndSwapAndMovesNothing(t *testing.T) {
	repo, _, target := ffFixture(t)
	runGit(t, repo, "checkout", "-q", "--detach")
	from := revParse(t, repo, "refs/heads/main")
	racer := &casRacer{CommandRunner: internalexec.Default{}, t: t, repo: repo}

	_, err := FastForwardBase(repo, "main", from, target, racer)

	require.Error(t, err)
	assert.ErrorContains(t, err, "move main: ")
	require.NotEmpty(t, racer.moved, "the race ran")
	unchanged(t, repo, racer.moved)
}

func TestFastForwardBase_StatusReadsTakeNoOptionalLocks(t *testing.T) {
	repo, _, target := ffFixture(t)
	rec := &envRecorder{CommandRunner: internalexec.Default{}}

	got, err := FastForwardBase(repo, "main", "", target, rec)

	require.NoError(t, err)
	assert.Equal(t, FFForwarded, got.Outcome)
	require.Len(t, rec.statusEnvs, 1, "the base checkout's")
	assert.Contains(t, rec.statusEnvs[0], "GIT_OPTIONAL_LOCKS=0")
}

func TestChangedPaths_ListsEveryPathBetweenTwoCommitsRenamesAsBothNames(t *testing.T) {
	repo := newRepo(t, "main")
	from := revParse(t, repo, "HEAD")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "sub dir"), 0o755))
	commitFile(t, repo, "sub dir/new file.txt", "n")
	commitFile(t, repo, "weirdé.txt", "w")
	runGit(t, repo, "mv", "README.md", "READ.md")
	runGit(t, repo, "commit", "-qm", "rename")
	to := revParse(t, repo, "HEAD")

	got, err := ChangedPaths(repo, from, to, nil)

	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"README.md", "READ.md", "sub dir/new file.txt", "weirdé.txt"}, got)
}

func TestChangedPaths_NoChangeIsEmptyAndAFailureIsAnError(t *testing.T) {
	repo := newRepo(t, "main")
	tip := revParse(t, repo, "HEAD")

	got, err := ChangedPaths(repo, tip, tip, nil)
	require.NoError(t, err)
	assert.Empty(t, got)

	for _, args := range [][3]string{
		{repo, strings.Repeat("0", 40), tip},
		{repo, tip, "main"},
		{filepath.Join(t.TempDir(), "nowhere"), tip, tip},
		{"", tip, tip},
	} {
		got, err = ChangedPaths(args[0], args[1], args[2], nil)
		assert.Error(t, err, "%v", args)
		assert.Nil(t, got)
	}
}

func TestIsAncestor_AnswersBothWaysAndAFailureIsAnError(t *testing.T) {
	repo := newRepo(t, "main")
	first := revParse(t, repo, "HEAD")
	commitFile(t, repo, "x.txt", "x")
	second := revParse(t, repo, "HEAD")

	yes, err := IsAncestor(repo, first, second, nil)
	require.NoError(t, err)
	assert.True(t, yes)
	no, err := IsAncestor(repo, second, first, nil)
	require.NoError(t, err)
	assert.False(t, no)

	_, err = IsAncestor(repo, strings.Repeat("0", 40), second, nil)
	assert.Error(t, err, "an unknown commit is no answer, not a no")
	_, err = IsAncestor(filepath.Join(t.TempDir(), "nowhere"), first, second, nil)
	assert.Error(t, err)
}

func TestCommitExists_AnswersAndAFailureIsAnError(t *testing.T) {
	repo := newRepo(t, "main")
	tip := revParse(t, repo, "HEAD")

	yes, err := CommitExists(repo, tip, nil)
	require.NoError(t, err)
	assert.True(t, yes)
	no, err := CommitExists(repo, strings.Repeat("0", 40), nil)
	require.NoError(t, err)
	assert.False(t, no)

	_, err = CommitExists(filepath.Join(t.TempDir(), "nowhere"), tip, nil)
	assert.Error(t, err, "a repository git cannot read is no answer, not a no")
	_, err = CommitExists(repo, "main", nil)
	assert.Error(t, err, "a name is not a SHA")
}
