package session

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// killFixture is a started session titled x, on the branch its start
// created, over a real repository and worktree with tmux faked.
type killFixture struct {
	t                *testing.T
	inst             *Instance
	srv              *fakeTmuxServer
	repo, wt, branch string
}

func newKillFixture(t *testing.T) *killFixture {
	t.Helper()
	srv := &fakeTmuxServer{}
	inst, _, branch := newStartFixtureOn(t, "x", srv)
	require.NoError(t, inst.Start(true))
	gw := inst.getGitWorktree()
	return &killFixture{t: t, inst: inst, srv: srv, repo: gw.GetRepoPath(), wt: gw.GetWorktreePath(), branch: branch}
}

// write writes a file under the worktree.
func (f *killFixture) write(name, body string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.wt, name), []byte(body), 0o644))
}

// commit commits a file in the checkout at dir and returns the commit.
func (f *killFixture) commit(dir, name, body string) string {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	gitIn(f.t, dir, "add", name)
	gitIn(f.t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", name)
	return gitIn(f.t, dir, "rev-parse", "HEAD")
}

// nestRepository makes a repository with a commit of its own inside the
// worktree, which no snapshot of the worktree can hold.
func (f *killFixture) nestRepository() {
	f.t.Helper()
	nested := filepath.Join(f.wt, "nested")
	require.NoError(f.t, os.Mkdir(nested, 0o755))
	gitIn(f.t, nested, "init", "-q")
	f.commit(nested, "own.txt", "own\n")
}

// recordOn gives the session the same worktree as its record would restore
// it, on branch and run through runner, nil for the real one.
func (f *killFixture) recordOn(branch string, runner git.CommandRunner) {
	old := f.inst.getGitWorktree()
	f.inst.setGitWorktree(git.NewGitWorktreeFromStorageWithRunner(f.repo, f.wt, "x", branch,
		old.GetBaseCommitSHA(), false, f.inst.ConfigDir, runner))
}

// killNotice kills the session, which must succeed with something to
// report, and returns the report's lines.
func (f *killFixture) killNotice() []string {
	f.t.Helper()
	return noticeLines(f.t, f.inst.Kill())
}

func noticeLines(t *testing.T, err error) []string {
	t.Helper()
	n, ok := OnlyNotice(err)
	require.True(t, ok, "the kill finished, with something to report: %v", err)
	return strings.Split(n.Error(), "\n")
}

// killedRefs is every killed ref of the repository, by name.
func killedRefs(t *testing.T, repo string) map[string]string {
	t.Helper()
	refs := map[string]string{}
	for _, line := range strings.Split(gitIn(t, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/loom/killed/"), "\n") {
		if name, sha, ok := strings.Cut(line, " "); ok {
			refs[name] = sha
		}
	}
	return refs
}

// onlyRef is the one killed ref there is.
func onlyRef(t *testing.T, repo string) (name, sha string) {
	t.Helper()
	refs := killedRefs(t, repo)
	require.Len(t, refs, 1)
	name = slices.Collect(maps.Keys(refs))[0]
	return name, refs[name]
}

// blockKilledRefs puts a ref where killed refs need a directory, so that git
// refuses every one.
func blockKilledRefs(t *testing.T, repo string) {
	t.Helper()
	gitIn(t, repo, "update-ref", "refs/loom/killed", "HEAD")
}

// runPrinted runs, with sh in the repository, the command line gives after
// intro, its placeholders filled in as a reader would.
func runPrinted(t *testing.T, repo, line, intro string, fill ...string) {
	t.Helper()
	_, command, ok := strings.Cut(line, intro)
	require.True(t, ok, "%q gives no command after %q", line, intro)
	c := exec.Command("sh", "-c", strings.NewReplacer(fill...).Replace(command))
	c.Dir = repo
	out, err := c.CombinedOutput()
	require.NoError(t, err, "%s: %s", command, out)
}

// restorePrinted runs the restore command line gives, and returns the
// directory it restored to.
func restorePrinted(t *testing.T, repo, line string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "restored")
	runPrinted(t, repo, line, "; restore it with: ", "<path>", shellQuote(dir))
	return dir
}

// TestKill_KeepsUncommittedWork: a kill deleted the session's uncommitted
// files without a word. They now go under a killed ref, and the command the
// notice prints gives them back, with the commits below them.
func TestKill_KeepsUncommittedWork(t *testing.T) {
	f := newKillFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "info", "exclude"), []byte("*.env\n"), 0o644))
	tip := f.commit(f.wt, "committed.txt", "committed\n")
	f.write("staged.txt", "staged\n")
	gitIn(t, f.wt, "add", "staged.txt")
	f.write("README.md", "edited\n")
	f.write("untracked.txt", "untracked\n")
	f.write("secret.env", "ignored\n")

	lines := f.killNotice()

	require.Len(t, lines, 1)
	ref, _ := onlyRef(t, f.repo)
	assert.True(t, strings.HasPrefix(ref, "refs/loom/killed/loom-test-x-"), ref)
	assert.Equal(t, "kept x's uncommitted work as "+ref+" (ignored files are not kept); restore it with: "+
		"git worktree add --detach <path> '"+ref+"^1' && git -C <path> stash apply --index "+ref, lines[0])
	assert.NoDirExists(t, f.wt)
	assert.Empty(t, branchTip(t, f.repo, f.branch))

	back := restorePrinted(t, f.repo, lines[0])
	assert.Equal(t, tip, gitIn(t, back, "rev-parse", "HEAD"), "on the commit it was made on")
	for name, body := range map[string]string{
		"committed.txt": "committed\n", "staged.txt": "staged\n", "README.md": "edited\n", "untracked.txt": "untracked\n",
	} {
		assert.Equal(t, body, readFile(t, filepath.Join(back, name)), name)
	}
	assert.NoFileExists(t, filepath.Join(back, "secret.env"))
}

// TestKill_KeepsCommits: commits only the session's branch holds go with the
// branch, so they get a ref too, and the notice's command names them again.
func TestKill_KeepsCommits(t *testing.T) {
	f := newKillFixture(t)
	tip := f.commit(f.wt, "one.txt", "one\n")

	lines := f.killNotice()

	ref, sha := onlyRef(t, f.repo)
	assert.Equal(t, tip, sha)
	require.Equal(t, []string{"kept x's commits as " + ref + "; get them back with: git branch <new name> " + ref}, lines)
	assert.NoDirExists(t, f.wt)
	assert.Empty(t, branchTip(t, f.repo, f.branch))

	runPrinted(t, f.repo, lines[0], "; get them back with: ", "<new name>", "back")
	assert.Equal(t, tip, branchTip(t, f.repo, "back"))
}

// TestKill_WithNothingToKeepSaysNothing: a kill that loses nothing is as
// quiet as before.
func TestKill_WithNothingToKeepSaysNothing(t *testing.T) {
	for name, setup := range map[string]func(*killFixture){
		"nothing was done": func(*killFixture) {},
		"its commits are on another branch": func(f *killFixture) {
			f.commit(f.wt, "one.txt", "one\n")
			gitIn(f.t, f.repo, "merge", "-q", "--ff-only", f.branch)
		},
		"only ignored files": func(f *killFixture) {
			require.NoError(f.t, os.WriteFile(filepath.Join(f.repo, ".git", "info", "exclude"), []byte("*.env\n"), 0o644))
			f.write("secret.env", "ignored\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKillFixture(t)
			setup(f)

			require.NoError(t, f.inst.Kill())

			assert.Empty(t, killedRefs(t, f.repo))
			assert.NoDirExists(t, f.wt)
			assert.Empty(t, branchTip(t, f.repo, f.branch))
		})
	}
}

// TestKill_LeavesATreeItCannotKeep: work no snapshot can hold keeps the
// worktree and the branch, and with them all that a recovered session reads.
func TestKill_LeavesATreeItCannotKeep(t *testing.T) {
	t.Run("everything stays", func(t *testing.T) {
		root, projects := claudeRoot(t), chatProjects(t)
		f := newKillFixture(t)
		scratch := claudeTempDir(t, root, f.wt)
		chatFor(t, projects, f.wt)
		mcp := withMCPFile(t, f.inst, "claude")
		instructions, _ := withInstructions(t, f.inst, instructionsText)
		tip := f.commit(f.wt, "one.txt", "one\n")
		f.nestRepository()

		lines := f.killNotice()

		require.Len(t, lines, 1)
		mark, left := git.ReadLeftMark(f.wt)
		require.True(t, left, "the marker is there")
		assert.Contains(t, mark.Why, "nested")
		assert.Equal(t, git.LeftMark{Why: mark.Why, Repo: f.repo, Branch: f.branch, Head: tip}, mark)
		assert.Equal(t, "killed x, but left its worktree "+f.wt+" and branch "+f.branch+", because "+mark.Why+
			": it comes back as recoverable the next time the loom daemon starts; to delete it for good: git worktree remove --force "+f.wt, lines[0])

		assert.FileExists(t, filepath.Join(f.wt, "nested", "own.txt"))
		assert.Equal(t, tip, branchTip(t, f.repo, f.branch))
		assert.FileExists(t, git.WorktreeTitleSidecarPath(f.wt))
		assert.DirExists(t, scratch, "Claude's temp dir was not archived")
		assert.Empty(t, archivedZips(t, f.inst))
		assert.Empty(t, chatZips(t, f.inst), "nor its chats")
		assert.FileExists(t, mcp)
		assert.FileExists(t, instructions)
		assert.False(t, f.inst.Started(), "the kill is done, not put back for a retry")
	})

	// The other side of what a left tree skips.
	t.Run("a tree it can keep takes them all", func(t *testing.T) {
		root, projects := claudeRoot(t), chatProjects(t)
		f := newKillFixture(t)
		scratch := claudeTempDir(t, root, f.wt)
		chatFor(t, projects, f.wt)
		mcp := withMCPFile(t, f.inst, "claude")
		instructions, _ := withInstructions(t, f.inst, instructionsText)
		f.write("untracked.txt", "untracked\n")

		f.killNotice()

		assert.NoDirExists(t, scratch)
		assert.Len(t, archivedZips(t, f.inst), 1)
		assert.Len(t, chatZips(t, f.inst), 1)
		assert.NoFileExists(t, mcp)
		assert.NoFileExists(t, instructions)
		_, left := git.ReadLeftMark(f.wt)
		assert.False(t, left)
	})

	// The next load deletes an unmarked tree that reads clean, so the notice
	// must not promise that this one comes back.
	t.Run("a marker that can't be written", func(t *testing.T) {
		f := newKillFixture(t)
		f.nestRepository()
		require.NoError(t, os.Mkdir(f.wt+".loom-left", 0o755)) // in the marker's way

		lines := f.killNotice()

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "loom could not mark it (")
		assert.Contains(t, lines[0], "the next time the loom daemon starts it may be deleted")
		assert.NotContains(t, lines[0], "comes back as recoverable")
		assert.True(t, strings.HasSuffix(lines[0], "; to delete it for good: git worktree remove --force "+f.wt), lines[0])
		assert.DirExists(t, f.wt)
	})

	// git's own words can run over several lines; the notice is one.
	t.Run("a reason of several lines", func(t *testing.T) {
		f := newKillFixture(t)
		gitIn(t, f.repo, "config", "filter.bad.clean", "false")
		gitIn(t, f.repo, "config", "filter.bad.required", "true")
		require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "info", "attributes"), []byte("*.txt filter=bad\n"), 0o644))
		f.write("untracked.txt", "untracked\n")

		lines := f.killNotice()

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "external filter 'false' failed")
		assert.Contains(t, lines[0], "clean filter 'bad' failed", "the later lines too")
		assert.DirExists(t, f.wt)
	})

	// A ref made before the failure is real, and reported beside the tree,
	// after it: the TUI cuts the lines, and the tree holds everything.
	t.Run("with a ref made first", func(t *testing.T) {
		f := newKillFixture(t)
		tip := f.commit(f.wt, "one.txt", "one\n")
		gitIn(t, f.wt, "checkout", "-q", "--detach", "main")
		head := f.commit(f.wt, "two.txt", "two\n")
		f.recordOn(f.branch, gitFailing{"update-ref", tip})

		lines := f.killNotice()

		ref, sha := onlyRef(t, f.repo)
		assert.Equal(t, head, sha)
		require.Len(t, lines, 2)
		assert.Contains(t, lines[0], "killed x, but left its worktree "+f.wt)
		assert.Contains(t, lines[1], "kept x's commits as "+ref)
		assert.Equal(t, tip, branchTip(t, f.repo, f.branch))
	})
}

// TestKill_AFailedCloseDeletesNothing: when the agent's session can't be
// closed and tmux doesn't say that it is gone, the agent may still be
// writing. The kill used to report the failure and delete the tree all the
// same.
func TestKill_AFailedCloseDeletesNothing(t *testing.T) {
	t.Cleanup(tmux.SetLivenessProbeTimeoutForTest(20 * time.Millisecond))
	f := newKillFixture(t)
	f.write("untracked.txt", "untracked\n")
	gw := f.inst.getGitWorktree()
	stash, err := gw.StashChanges("[loom] stash from an older pause")
	require.NoError(t, err)
	gw.SetStashRef(stash)
	hooks := SubagentHooksDir(f.inst.ConfigDir, f.inst.Title)
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	f.srv.mu.Lock()
	f.srv.failKill, f.srv.probe = true, func() error {
		time.Sleep(60 * time.Millisecond) // outlives the probe's deadline
		return errors.New("signal: killed")
	}
	f.srv.mu.Unlock()

	err = f.inst.Kill()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to close tmux session")
	_, notice := NoticeIn(err)
	assert.False(t, notice, "nothing was kept, so there is nothing to report: %v", err)
	assert.Empty(t, killedRefs(t, f.repo))
	assert.FileExists(t, filepath.Join(f.wt, "untracked.txt"))
	assert.NotEmpty(t, branchTip(t, f.repo, f.branch))
	assert.DirExists(t, hooks)
	assert.NotEmpty(t, gitIn(t, f.repo, "stash", "list"))
	assert.True(t, f.inst.Started(), "ready for a retry")

	f.srv.mu.Lock()
	f.srv.failKill, f.srv.probe = false, nil
	f.srv.mu.Unlock()
	f.killNotice()

	assert.NoDirExists(t, f.wt)
	assert.Empty(t, branchTip(t, f.repo, f.branch))
	assert.NoDirExists(t, hooks)
	assert.Empty(t, gitIn(t, f.repo, "stash", "list"))
}

// TestKill_CommitsThatCannotBeKeptKeepTheBranch: with the worktree gone there
// is no tree to leave, so commits that can't be put under a ref keep their
// branch.
func TestKill_CommitsThatCannotBeKeptKeepTheBranch(t *testing.T) {
	t.Run("a ref that can't be made", func(t *testing.T) {
		f := newKillFixture(t)
		tip := f.commit(f.wt, "one.txt", "one\n")
		require.NoError(t, os.RemoveAll(f.wt))
		blockKilledRefs(t, f.repo)

		lines := f.killNotice()

		require.Len(t, lines, 1)
		why, ok := strings.CutPrefix(lines[0], "kept x's branch "+f.branch+", because its commits could not be put under a ref: ")
		assert.True(t, ok, lines[0])
		assert.NotEmpty(t, why)
		assert.Equal(t, tip, branchTip(t, f.repo, f.branch))
		assert.NotContains(t, gitIn(t, f.repo, "worktree", "list"), f.wt, "the branch holds all that git's entry names, so it is pruned")
		gitIn(t, f.repo, "branch", "-D", f.branch) // which the entry would refuse
	})

	t.Run("a ref that can", func(t *testing.T) {
		f := newKillFixture(t)
		tip := f.commit(f.wt, "one.txt", "one\n")
		require.NoError(t, os.RemoveAll(f.wt))

		f.killNotice()

		_, sha := onlyRef(t, f.repo)
		assert.Equal(t, tip, sha)
		assert.Empty(t, branchTip(t, f.repo, f.branch))
		assert.NotContains(t, gitIn(t, f.repo, "worktree", "list"), f.wt, "nor is git's entry for the tree needed")
	})
}

// TestKill_AnOlderPausesStashMoves: the stash an older build's pause left is
// often the only copy of the work, and a kill dropped it. It moves to a
// killed ref, unless the user had dropped it already.
func TestKill_AnOlderPausesStashMoves(t *testing.T) {
	setup := func(t *testing.T) (inst *Instance, repo, stash string) {
		inst = newTestPausableInstance(t)
		gw := pauseLikeAnOlderBuild(t, inst, map[string]string{"dirty.txt": "uncommitted\n"})
		return inst, gw.GetRepoPath(), gw.GetStashRef()
	}

	t.Run("listed", func(t *testing.T) {
		inst, repo, stash := setup(t)

		lines := noticeLines(t, inst.Kill())

		ref, sha := onlyRef(t, repo)
		assert.Equal(t, stash, sha)
		assert.Empty(t, gitIn(t, repo, "stash", "list"))
		require.Len(t, lines, 1)
		assert.Equal(t, "kept pause-test's paused stash as "+ref+"; restore it with: "+
			"git worktree add --detach <path> '"+ref+"^1' && git -C <path> stash apply --index "+ref, lines[0])
		assert.Equal(t, "uncommitted\n", readFile(t, filepath.Join(restorePrinted(t, repo, lines[0]), "dirty.txt")))
	})

	t.Run("no longer listed", func(t *testing.T) {
		inst, repo, _ := setup(t)
		gitIn(t, repo, "stash", "drop")

		require.NoError(t, inst.Kill())

		assert.Empty(t, killedRefs(t, repo), "what the user dropped stays dropped")
	})

	t.Run("a ref that can't be made", func(t *testing.T) {
		inst, repo, stash := setup(t)
		blockKilledRefs(t, repo)

		lines := noticeLines(t, inst.Kill())

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "left pause-test's paused stash "+stash+" in `git stash list`, because it could not be put under a ref: ")
		assert.Equal(t, stash, gitIn(t, repo, "rev-parse", "refs/stash"), "the entry is still listed")
	})

	t.Run("a list git can't read", func(t *testing.T) {
		inst, repo, stash := setup(t)
		withGitRunner(t, inst, gitFailing{"stash", "list"})

		lines := noticeLines(t, inst.Kill())

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "could not tell whether pause-test's paused stash "+stash+" is still in `git stash list`, so it was not dropped: ")
		assert.Equal(t, stash, gitIn(t, repo, "rev-parse", "refs/stash"))
		assert.Empty(t, killedRefs(t, repo))
	})
}

// TestKill_KeepsWhatAStoppedOperationSetAside: the edits rebase.autoStash and
// merge.autoStash took out of the way are in no tree and on no ref, and the
// notice says which of the two took them.
func TestKill_KeepsWhatAStoppedOperationSetAside(t *testing.T) {
	for _, tc := range []struct {
		name, says string
		args       []string
		gutted     bool
	}{
		{"a rebase", "rebase", []string{"-c", "rebase.autoStash=true", "rebase", "main"}, false},
		{"a merge", "merge", []string{"merge", "--autostash", "main"}, false},
		{"a tree that can't say which", "rebase or merge", []string{"-c", "rebase.autoStash=true", "rebase", "main"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKillFixture(t)
			f.commit(f.wt, "both.txt", "ours\n")
			f.commit(f.repo, "both.txt", "theirs\n")
			f.write("README.md", "edited\n")
			out, err := exec.Command("git", append([]string{"-C", f.wt}, tc.args...)...).CombinedOutput()
			require.Error(t, err, "fixture: it stops on the conflict: %s", out)
			if tc.gutted {
				require.NoError(t, os.Remove(filepath.Join(f.wt, ".git")))
			}

			lines := f.killNotice()

			line := ""
			for _, l := range lines {
				if strings.Contains(l, "had set aside") {
					line = l
				}
			}
			assert.True(t, strings.HasPrefix(line, "kept the changes x's stopped "+tc.says+" had set aside as refs/loom/killed/"), "%q", lines)
			assert.Equal(t, "edited\n", readFile(t, filepath.Join(restorePrinted(t, f.repo, line), "README.md")))
		})
	}
}

// TestKill_CommandsSurviveASpaceInThePath: the commands a notice prints are
// pasted into a shell, so a path or a branch with a space, a quote or a
// semicolon in it is quoted there.
func TestKill_CommandsSurviveASpaceInThePath(t *testing.T) {
	t.Run("the removal, by the worktree's path", func(t *testing.T) {
		_, repo, _ := newStartFixture(t, "x")
		inst, err := NewInstance(InstanceOptions{Title: "x", Path: repo, Program: "claude",
			ConfigDir: filepath.Join(filepath.Dir(repo), "it's a config")})
		require.NoError(t, err)
		inst.SetBranchPrefix("loom-test/")
		srv := &fakeTmuxServer{}
		inst.setTmuxSession(tmux.NewSessionWithDeps("x", "claude", srv, srv.runner()))
		require.NoError(t, inst.Start(true))
		f := &killFixture{t: t, inst: inst, srv: srv, repo: repo, wt: inst.getGitWorktree().GetWorktreePath()}
		require.Contains(t, f.wt, "it's a config")
		f.nestRepository()

		lines := f.killNotice()

		require.Len(t, lines, 1)
		require.DirExists(t, f.wt)
		runPrinted(t, repo, lines[0], "; to delete it for good: ")
		assert.NoDirExists(t, f.wt)
	})

	t.Run("the restore, by the branch's name", func(t *testing.T) {
		const branch = "o'brien;x"
		f := newKillFixture(t)
		gitIn(t, f.wt, "checkout", "-q", "-b", branch)
		f.recordOn(branch, nil)
		f.write("untracked.txt", "untracked\n")

		lines := f.killNotice()

		require.Len(t, lines, 1)
		ref, _ := onlyRef(t, f.repo)
		require.Contains(t, ref, branch)
		assert.Contains(t, lines[0], "kept x's uncommitted work as "+ref+" (")
		assert.Equal(t, "untracked\n", readFile(t, filepath.Join(restorePrinted(t, f.repo, lines[0]), "untracked.txt")))
	})
}

// gitHook is the real git, but a command it returns an error for fails with
// that error instead of running.
type gitHook func(c *exec.Cmd) error

func (h gitHook) Run(c *exec.Cmd) error {
	if err := h(c); err != nil {
		return err
	}
	return c.Run()
}

func (h gitHook) Output(c *exec.Cmd) ([]byte, error) {
	if err := h(c); err != nil {
		return nil, err
	}
	return c.Output()
}

func (h gitHook) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	if err := h(c); err != nil {
		return nil, err
	}
	return c.CombinedOutput()
}

// gitFailsOnce fails the first command that has all of args, and runs do, if
// any, in its place.
func gitFailsOnce(do func(), args ...string) gitHook {
	failed := false
	return func(c *exec.Cmd) error {
		if failed || !gitFailing(args).hit(c) {
			return nil
		}
		failed = true
		if do != nil {
			do()
		}
		return errors.New("fatal: Unable to create 'packed-refs.lock': File exists.")
	}
}

// failedKill kills the session, whose cleanup must fail, and returns the
// failure's text.
func (f *killFixture) failedKill() string {
	f.t.Helper()
	err := f.inst.Kill()
	require.Error(f.t, err)
	_, only := OnlyNotice(err)
	require.False(f.t, only, "fixture: the cleanup fails: %v", err)
	require.True(f.t, f.inst.Started(), "ready for a retry")
	return err.Error()
}

// TestKill_ARetryNamesWhatTheFailedKillKept: a kill that made its refs and
// then failed to clean up is tried again. By then the tree is gone or half
// gone and the stash off the list, so the retry finds nothing to keep, or
// something worse, and said nothing of the first ref: the TUI had cut the
// failure's text before it.
func TestKill_ARetryNamesWhatTheFailedKillKept(t *testing.T) {
	t.Run("uncommitted work, when the branch delete failed", func(t *testing.T) {
		f := newKillFixture(t)
		f.write("untracked.txt", "untracked\n")
		f.recordOn(f.branch, gitFailsOnce(nil, "branch", "-D"))

		failure := f.failedKill()
		ref, _ := onlyRef(t, f.repo)
		assert.Contains(t, failure, "kept x's uncommitted work as "+ref+" (")
		require.NoDirExists(t, f.wt, "fixture: the tree went first")

		lines := f.killNotice()

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "kept x's uncommitted work as "+ref+" (")
		assert.Empty(t, branchTip(t, f.repo, f.branch))
		assert.Equal(t, "untracked\n", readFile(t, filepath.Join(restorePrinted(t, f.repo, lines[0]), "untracked.txt")))
	})

	t.Run("work whose ref was deleted since", func(t *testing.T) {
		f := newKillFixture(t)
		f.write("untracked.txt", "untracked\n")
		f.recordOn(f.branch, gitFailsOnce(nil, "branch", "-D"))
		f.failedKill()
		ref, _ := onlyRef(t, f.repo)
		gitIn(t, f.repo, "update-ref", "-d", ref)

		require.NoError(t, f.inst.Kill(), "there is nothing left to name")
	})

	t.Run("a moved stash, when the branch delete failed", func(t *testing.T) {
		f := newKillFixture(t)
		f.write("README.md", "stashed\n")
		stash, err := f.inst.getGitWorktree().StashChanges("[loom] stash from an older pause")
		require.NoError(t, err)
		gitIn(t, f.wt, "checkout", "--", ".")
		f.recordOn(f.branch, gitFailsOnce(nil, "branch", "-D"))
		f.inst.getGitWorktree().SetStashRef(stash)

		f.failedKill()
		ref, sha := onlyRef(t, f.repo)
		require.Equal(t, stash, sha)
		require.Empty(t, gitIn(t, f.repo, "stash", "list"), "fixture: the stash is off the list")

		lines := f.killNotice()

		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "kept x's paused stash as "+ref+";")
	})

	t.Run("a tree that was half removed", func(t *testing.T) {
		f := newKillFixture(t)
		f.write("untracked.txt", "untracked\n")
		// A file where the trash would be, so git removes the tree.
		require.NoError(t, os.WriteFile(filepath.Join(f.inst.ConfigDir, "worktree-trash"), nil, 0o644))
		f.recordOn(f.branch, gitFailsOnce(func() {
			assert.NoError(t, os.Remove(filepath.Join(f.wt, "untracked.txt")))
			assert.NoError(t, os.Remove(filepath.Join(f.wt, "README.md")))
		}, "worktree", "remove"))

		f.failedKill()
		whole, _ := onlyRef(t, f.repo)

		lines := f.killNotice()

		require.Len(t, lines, 2, "the half-deleted tree is a second piece of work")
		assert.Contains(t, lines[0], "kept x's uncommitted work as "+whole+" (", "the whole one comes first")
		assert.NotContains(t, lines[1], whole+" ")
		assert.Equal(t, "untracked\n", readFile(t, filepath.Join(restorePrinted(t, f.repo, lines[0]), "untracked.txt")))
		assert.NoDirExists(t, f.wt)
	})

	// The retry looks again, and can't make the ref it can't see is there.
	t.Run("a commit the retry can't keep", func(t *testing.T) {
		f := newKillFixture(t)
		gitIn(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit(f.wt, "one.txt", "one\n")
		require.NoError(t, os.RemoveAll(f.wt))
		f.recordOn(f.branch, gitFailsOnce(nil, "worktree", "prune"))

		f.failedKill()
		ref, sha := onlyRef(t, f.repo)
		require.Equal(t, head, sha)
		f.recordOn(f.branch, gitHook(func(c *exec.Cmd) error {
			if slices.Contains(c.Args, "for-each-ref") || slices.Contains(c.Args, "update-ref") {
				return errors.New("the test fails this command")
			}
			return nil
		}))

		text := strings.Join(f.killNotice(), "\n")

		assert.Contains(t, text, "kept x's commits as "+ref+";")
		assert.Contains(t, text, "could not be put under a ref", "fixture: the retry failed to keep it")
		assert.NotContains(t, text, "could not put commits", "it is kept")
	})
}

// TestKill_AFailedKillDoesNotSayKilled: a notice that comes with a failed
// cleanup is read beside it, and the session is still there.
func TestKill_AFailedKillDoesNotSayKilled(t *testing.T) {
	f := newKillFixture(t)
	f.write("README.md", "stashed\n")
	stash, err := f.inst.getGitWorktree().StashChanges("[loom] stash from an older pause")
	require.NoError(t, err)
	gitIn(t, f.wt, "checkout", "--", ".")
	blockKilledRefs(t, f.repo)
	f.recordOn(f.branch, gitFailsOnce(nil, "branch", "-D"))
	f.inst.getGitWorktree().SetStashRef(stash)

	failure := f.failedKill()

	assert.Contains(t, failure, "left x's paused stash "+stash+" in `git stash list`, because it could not be put under a ref: ")
	assert.NotContains(t, failure, "killed x")
}

// TestKill_CommitsOnlyTheEntryNamesStay: a worktree that went in the middle of
// a rebase leaves its HEAD and the edits the rebase had set aside to git's
// entry for it alone. When no ref can be made for them, the kill pruned that
// entry and said only that the branch was kept.
func TestKill_CommitsOnlyTheEntryNamesStay(t *testing.T) {
	for name, letGo := range map[string]func(wt string) error{
		"a tree that is gone": os.RemoveAll,
		"a gutted tree":       func(wt string) error { return os.Remove(filepath.Join(wt, ".git")) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newKillFixture(t)
			f.commit(f.wt, "one.txt", "one\n")
			tip := f.commit(f.wt, "both.txt", "ours\n")
			f.commit(f.repo, "both.txt", "theirs\n")
			f.write("README.md", "edited\n")
			out, err := exec.Command("git", "-C", f.wt, "-c", "rebase.autoStash=true", "rebase", "main").CombinedOutput()
			require.Error(t, err, "fixture: it stops on the conflict: %s", out)
			head := gitIn(t, f.wt, "rev-parse", "HEAD")
			asideFile := gitIn(t, f.wt, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge/autostash")
			aside := strings.TrimSpace(readFile(t, asideFile))
			require.NoError(t, letGo(f.wt))
			blockKilledRefs(t, f.repo)
			logged := logSince(t)

			lines := f.killNotice()

			require.GreaterOrEqual(t, len(lines), 2)
			assert.True(t, strings.HasPrefix(lines[0], "could not put commits "+head+", "+aside+" under a ref, "), lines[0])
			assert.Contains(t, lines[1], "kept x's branch "+f.branch+", because ")
			assert.Equal(t, tip, branchTip(t, f.repo, f.branch))
			assert.Regexp(t, "kill.branch_kept.*"+head+".*"+aside, logged(), "the TUI cuts the notice")

			assert.Contains(t, gitIn(t, f.repo, "worktree", "list", "--porcelain"), "HEAD "+head, "git's entry still names the HEAD")
			assert.Equal(t, aside, strings.TrimSpace(readFile(t, asideFile)), "and the set-aside edits")

			runPrinted(t, f.repo, lines[0], "; save each one now with: ", "<new name>", "work", "<commit>", head)
			runPrinted(t, f.repo, lines[0], "; save each one now with: ", "<new name>", "edits", "<commit>", aside)
			gitIn(t, f.repo, "worktree", "prune") // as the next kill does
			assert.Equal(t, head, branchTip(t, f.repo, "work"))
			assert.Equal(t, aside, branchTip(t, f.repo, "edits"))
		})
	}
}

// TestKill_TheEntryItLeavesStopsNoLanding: git's entry for a gone tree stays
// when a commit got no ref. Locked, it read as a live worktree, and no session
// of the repository could land.
func TestKill_TheEntryItLeavesStopsNoLanding(t *testing.T) {
	f := newKillFixture(t)
	gitIn(t, f.wt, "checkout", "-q", "--detach")
	head := f.commit(f.wt, "one.txt", "one\n")
	require.NoError(t, os.RemoveAll(f.wt))
	blockKilledRefs(t, f.repo)
	f.killNotice()
	require.Contains(t, gitIn(t, f.repo, "worktree", "list", "--porcelain"), "HEAD "+head, "fixture: the entry stays")
	target := gitIn(t, f.repo, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit-tree", "-p", "main", "-m", "next", "main^{tree}")

	got, err := git.FastForwardBase(f.repo, "main", "", target, nil)

	require.NoError(t, err)
	assert.Equal(t, git.FFForwarded, got.Outcome)
	assert.Equal(t, target, branchTip(t, f.repo, "main"))
}

// TestKill_ACommitGitCannotPlaceIsNotCalledTheSessions: a kill also keeps the
// commit of a worktree entry git can't place, since the prune deletes it.
// That can be another session's work.
func TestKill_ACommitGitCannotPlaceIsNotCalledTheSessions(t *testing.T) {
	// unplace empties the file that says which worktree dir's entry is of.
	unplace := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.Truncate(filepath.Join(gitIn(t, dir, "rev-parse", "--absolute-git-dir"), "gitdir"), 0))
	}

	t.Run("another worktree's", func(t *testing.T) {
		f := newKillFixture(t)
		other := filepath.Join(t.TempDir(), "other")
		gitIn(t, f.repo, "worktree", "add", "-q", "--detach", other)
		head := f.commit(other, "two.txt", "two\n")
		unplace(t, other)
		require.NoError(t, os.RemoveAll(f.wt))

		lines := f.killNotice()

		ref, sha := onlyRef(t, f.repo)
		assert.Equal(t, head, sha)
		require.Len(t, lines, 1)
		assert.True(t, strings.HasPrefix(lines[0], "kept a commit that may be another worktree's, not x's, as "+ref+", "), lines[0])
		assert.Empty(t, branchTip(t, f.repo, f.branch))
		runPrinted(t, f.repo, lines[0], "; get it back with: ", "<new name>", "back")
		assert.Equal(t, head, branchTip(t, f.repo, "back"))
	})

	t.Run("maybe its own", func(t *testing.T) {
		f := newKillFixture(t)
		gitIn(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit(f.wt, "one.txt", "one\n")
		admin := gitIn(t, f.wt, "rev-parse", "--absolute-git-dir")
		unplace(t, f.wt)
		require.NoError(t, os.RemoveAll(f.wt))

		lines := f.killNotice()

		ref, sha := onlyRef(t, f.repo)
		assert.Equal(t, head, sha)
		require.Len(t, lines, 3)
		assert.Contains(t, lines[0], "kept a commit that may be another worktree's, not x's, as "+ref+", ")
		assert.Equal(t, "could not read all that git's entry for x's worktree "+f.wt+" names; the entry stays only until the next `git worktree prune`", lines[1])
		assert.Contains(t, lines[2], "kept x's branch "+f.branch+", because ")
		assert.DirExists(t, admin, "it may name more than loom could read")
	})
}
