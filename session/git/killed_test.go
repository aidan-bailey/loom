package git

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keepNow is the time of every kill in these tests.
var keepNow = time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)

// killedDevX is the ref a kill of branch dev/x makes at keepNow.
const killedDevX = "refs/loom/killed/dev-x-20261222T170000Z"

// keepFixture is a repository, and a session's worktree of it on the branch
// the session created, dev/x, cut from main.
type keepFixture struct {
	t                     *testing.T
	repo, wt, branch, cfg string
	g                     *GitWorktree
}

func newKeepFixture(t *testing.T) *keepFixture { return newKeepFixtureOn(t, "dev/x") }

func newKeepFixtureOn(t *testing.T, branch string, initArgs ...string) *keepFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := &keepFixture{t: t, repo: filepath.Join(root, "repo"), cfg: filepath.Join(root, "cfg"), branch: branch}
	f.wt = filepath.Join(f.cfg, "worktrees", "x_fixture")
	require.NoError(t, os.MkdirAll(f.repo, 0o755))
	runGit(t, f.repo, append([]string{"init", "-q", "-b", "main"}, initArgs...)...)
	runGit(t, f.repo, "config", "user.email", "test@example.com")
	runGit(t, f.repo, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte("*.log\n/node_modules/\n/.claude/\n"), 0o644))
	commitFile(t, f.repo, "README.md", "hi\n")
	runGit(t, f.repo, "worktree", "add", "-q", "-b", branch, f.wt)
	f.g = f.tree(nil)
	return f
}

// tree is the session's worktree over runner, as a record restores it.
func (f *keepFixture) tree(runner CommandRunner) *GitWorktree {
	return NewGitWorktreeFromStorageWithRunner(f.repo, f.wt, "x", f.branch, "", false, f.cfg, runner)
}

// commit commits a file in the worktree and returns the commit.
func (f *keepFixture) commit(name string) string {
	f.t.Helper()
	commitFile(f.t, f.wt, name, name+"\n")
	return revParse(f.t, f.wt, "HEAD")
}

// hold gives the worktree's HEAD a branch that outlives the kill.
func (f *keepFixture) hold() { runGit(f.t, f.wt, "branch", "-f", "holder", "HEAD") }

// killed is every killed ref in the repository, by name.
func (f *keepFixture) killed() map[string]string {
	f.t.Helper()
	refs := map[string]string{}
	for _, line := range strings.Split(gitOut(f.t, f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/loom/killed/"), "\n") {
		if name, sha, ok := strings.Cut(line, " "); ok {
			refs[name] = sha
		}
	}
	return refs
}

// status is the worktree's status with nothing hidden.
func (f *keepFixture) status() string {
	f.t.Helper()
	return gitOut(f.t, f.wt, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
}

// requireKept checks that KeepWork kept exactly refs, with nothing to stay,
// and that the repository's killed refs are those.
func (f *keepFixture) requireKept(got Kept, refs ...KeptRef) {
	f.t.Helper()
	require.NoError(f.t, got.Left)
	require.NoError(f.t, got.BranchStays)
	require.Equal(f.t, refs, got.Refs)
	want := map[string]string{}
	for _, ref := range refs {
		want[ref.Name] = ref.SHA
	}
	require.Equal(f.t, want, f.killed())
}

// requireLeft checks that the tree and the branch must stay, with no ref.
func (f *keepFixture) requireLeft(got Kept) {
	f.t.Helper()
	require.Error(f.t, got.Left)
	require.NoError(f.t, got.BranchStays, "Left covers the branch")
	require.Empty(f.t, got.Refs)
	require.Empty(f.t, f.killed())
}

// failGit is a runner that fails the git commands that carry all of args.
func failGit(args ...string) hookRunner {
	return hookRunner{before: func(c *exec.Cmd) error {
		for _, a := range args {
			if !slices.Contains(c.Args, a) {
				return nil
			}
		}
		return errors.New("the test fails this command")
	}}
}

// loggedSince returns what this process has logged since it was called.
func loggedSince(t *testing.T) func() string {
	t.Helper()
	path := log.LogFilePath()
	require.NotEmpty(t, path)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	return func() string {
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		return strings.TrimPrefix(string(after), string(before))
	}
}

func TestKeepWork_NothingToKeep(t *testing.T) {
	f := newKeepFixture(t)
	require.Equal(t, revParse(t, f.repo, "main"), revParse(t, f.repo, "dev/x"))

	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	assert.Empty(t, f.killed())
}

func TestKeepWork_CommitsNothingElseHolds(t *testing.T) {
	t.Run("two commits", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		tip := f.commit("two")
		logged := loggedSince(t)

		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})

		assert.Regexp(t, `level=INFO msg=kill\.kept .*ref=`+killedDevX+` sha=`+tip, logged())
	})

	t.Run("a tag of the branch's name", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.repo, "tag", "dev/x", "main")
		tip := f.commit("one")
		require.Equal(t, "heads/dev/x", gitOut(t, f.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/dev/x"),
			"git's short form is another name now, which --exclude would not match")

		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
	})
}

func TestKeepWork_CommitsHeldElsewhere(t *testing.T) {
	for name, ref := range map[string]string{
		"another branch":      "refs/heads/other",
		"a remote branch":     "refs/remotes/origin/x",
		"a tag":               "refs/tags/v1",
		"an older killed ref": "refs/loom/killed/other-20261201T000000Z",
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			tip := f.commit("one")
			runGit(t, f.repo, "update-ref", ref, tip)
			before := f.killed()

			assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
			assert.Equal(t, before, f.killed())

			runGit(t, f.repo, "update-ref", "-d", ref)
			f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
		})
	}
}

func TestKeepWork_ADetachedHead(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--detach")
	head := f.commit("two")
	require.Equal(t, tip, revParse(t, f.repo, "dev/x"))

	f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, head, KeptCommits})
	assert.Equal(t, tip, revParse(t, f.repo, killedDevX+"^"), "the ref holds the tip too")
}

func TestKeepWork_HeadAndTipApart(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--detach", "main")
	head := f.commit("two")

	f.requireKept(f.g.KeepWork(keepNow),
		KeptRef{killedDevX, head, KeptCommits}, KeptRef{killedDevX + "-2", tip, KeptCommits})
}

func TestKeepWork_ABranchTheSessionDidNotCreate(t *testing.T) {
	f := newKeepFixture(t)
	f.commit("one")
	g := NewGitWorktreeFromStorage(f.repo, f.wt, "x", "dev/x", "", true, f.cfg)
	assert.Equal(t, Kept{}, g.KeepWork(keepNow), "its branch outlives the kill")
	assert.Empty(t, f.killed())

	runGit(t, f.wt, "checkout", "-q", "--detach")
	head := f.commit("two")
	f.requireKept(g.KeepWork(keepNow), KeptRef{killedDevX, head, KeptCommits})
}

func TestKeepWork_AnUnansweredCheckKeeps(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.repo, "tag", "v1", tip)

	f.requireKept(f.tree(failGit("rev-list")).KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
}

func TestKeepWork_AnUnreadableTip(t *testing.T) {
	unreadable := failGit("rev-parse", "refs/heads/dev/x")

	t.Run("with an intact tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		f.requireLeft(f.tree(unreadable).KeepWork(keepNow))
	})

	t.Run("with no tree", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))

		got := f.tree(unreadable).KeepWork(keepNow)

		assert.NoError(t, got.Left, "there is no tree to leave")
		assert.Error(t, got.BranchStays)
		assert.Equal(t, []KeptRef{{killedDevX, head, KeptCommits}}, got.Refs, "the prune drops the HEAD all the same, so it is kept")
	})

	t.Run("a branch that isn't there", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		runGit(t, f.repo, "branch", "-D", "dev/x")
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow), "git answered: there is no tip")
	})
}

// stopWithAutostash stops a rebase or merge of the worktree on a conflict,
// with an edit of README.md set aside, and resolves the conflict so that the
// tree reads clean. It returns the commit that holds the edit.
func (f *keepFixture) stopWithAutostash(args ...string) string {
	f.t.Helper()
	commitFile(f.t, f.wt, "both.txt", "ours\n")
	commitFile(f.t, f.repo, "both.txt", "theirs\n")
	writeFile(f.t, f.wt, "README.md", "edited\n")
	out, err := exec.Command("git", append([]string{"-C", f.wt}, args...)...).CombinedOutput()
	require.Error(f.t, err, "it stops on the conflict: %s", out)
	if args[0] == "merge" {
		// Our side, uncommitted: a commit would end the merge.
		writeFile(f.t, f.wt, "both.txt", "ours\n")
		runGit(f.t, f.wt, "add", "both.txt")
	} else {
		writeFile(f.t, f.wt, "both.txt", "resolved\n")
		runGit(f.t, f.wt, "add", "both.txt")
		runGit(f.t, f.wt, "commit", "-qm", "resolved")
	}
	require.Empty(f.t, f.status(), "the tree reads clean")
	require.Empty(f.t, gitOut(f.t, f.repo, "stash", "list"), "no ref names the edit")
	shas, err := f.g.newKeeper(keepNow).setAside(adminDir(f.t, f.wt))
	require.NoError(f.t, err)
	require.Len(f.t, shas, 1)
	require.Equal(f.t, "edited", gitOut(f.t, f.repo, "show", shas[0]+":README.md"))
	return shas[0]
}

func TestKeepWork_AStoppedRebasesAutostash(t *testing.T) {
	for name, args := range map[string][]string{
		"a rebase":                    {"-c", "rebase.autoStash=true", "rebase", "main"},
		"a rebase of the apply sort":  {"rebase", "--apply", "--autostash", "main"},
		"a merge, by MERGE_AUTOSTASH": {"merge", "--autostash", "main"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			aside := f.stopWithAutostash(args...)

			got := f.g.KeepWork(keepNow)

			require.NoError(t, got.Left)
			require.NotEmpty(t, got.Refs)
			last := got.Refs[len(got.Refs)-1]
			assert.Equal(t, KeptAutostash, last.Kind)
			assert.Equal(t, aside, last.SHA)
			assert.Equal(t, aside, f.killed()[last.Name])
			assert.Equal(t, "edited\n", readFile(t, filepath.Join(f.restore(last.Name), "README.md")))

			assert.Equal(t, got, f.g.KeepWork(keepNow.Add(time.Minute)), "a retry names the same refs")

			require.NoError(t, os.RemoveAll(f.wt))
			got = f.g.KeepWork(keepNow)
			assert.NoError(t, got.BranchStays)
			assert.Contains(t, got.Refs, last, "with the tree gone, its registration still names the edits")
		})
	}
}

// restore runs the command a kill's notice gives for a snapshot, from the
// main checkout, and returns the directory it restores to.
func (f *keepFixture) restore(ref string) string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), "restored")
	runGit(f.t, f.repo, "worktree", "add", "-q", "--detach", dir, ref+"^1")
	runGit(f.t, dir, "stash", "apply", "--index", ref)
	return dir
}

func TestKeepWork_AnAbsentTree(t *testing.T) {
	testTreeGitLetGo(t, func(f *keepFixture) { require.NoError(f.t, os.RemoveAll(f.wt)) })

	t.Run("by another spelling of its path", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(filepath.Dir(f.wt), link))
		f.wt = filepath.Join(link, filepath.Base(f.wt))

		f.requireKept(f.tree(nil).KeepWork(keepNow), KeptRef{killedDevX, head, KeptCommits})
	})
}

func TestKeepWork_AGuttedTree(t *testing.T) {
	testTreeGitLetGo(t, func(f *keepFixture) { require.NoError(f.t, os.Remove(filepath.Join(f.wt, ".git"))) })
}

// TestKeepWork_AnAdminDirItCannotRead: git leaves a worktree whose gitdir file
// it can't read out of its list, and prunes it, saying nothing. A commit only
// its HEAD names is kept first.
func TestKeepWork_AnAdminDirItCannotRead(t *testing.T) {
	spoil := map[string]func(t *testing.T, gitdir string){
		"unreadable": func(t *testing.T, gitdir string) {
			skipAsRoot(t)
			require.NoError(t, os.Chmod(gitdir, 0))
		},
		"empty": func(t *testing.T, gitdir string) { require.NoError(t, os.Truncate(gitdir, 0)) },
	}
	for name, spoil := range spoil {
		t.Run(name+", the worktree's own", func(t *testing.T) {
			f := newKeepFixture(t)
			tip := f.commit("one")
			spoil(t, filepath.Join(adminDir(t, f.wt), "gitdir"))
			require.NoError(t, os.RemoveAll(f.wt))

			got := f.g.KeepWork(keepNow)

			assert.NoError(t, got.Left)
			assert.ErrorContains(t, got.BranchStays, "admin dir")
			assert.Equal(t, []KeptRef{{killedDevX, tip, KeptCommits}}, got.Refs, "what it can keep, it keeps")
		})

		t.Run(name+", with a detached HEAD", func(t *testing.T) {
			f := newKeepFixture(t)
			runGit(t, f.wt, "checkout", "-q", "--detach")
			head := f.commit("one")
			spoil(t, filepath.Join(adminDir(t, f.wt), "gitdir"))
			require.NoError(t, os.RemoveAll(f.wt))
			require.NotContains(t, gitOut(t, f.repo, "worktree", "list"), filepath.Base(f.wt))

			got := f.g.KeepWork(keepNow)

			assert.Equal(t, []KeptRef{{killedDevX, head, KeptStray}}, got.Refs, "git can't say that it is this worktree's")
			assert.ErrorContains(t, got.BranchStays, "admin dir", "its set-aside edits are still unknown")
		})

		t.Run(name+", another's with a detached HEAD", func(t *testing.T) {
			f := newKeepFixture(t)
			tip := f.commit("one")
			other := filepath.Join(filepath.Dir(f.wt), "z_other") // read after the worktree's own
			runGit(t, f.repo, "worktree", "add", "-q", "--detach", other)
			commitFile(t, other, "two", "two\n")
			head := revParse(t, other, "HEAD")
			spoil(t, filepath.Join(adminDir(t, other), "gitdir"))
			require.NoError(t, os.RemoveAll(f.wt))

			f.requireKept(f.g.KeepWork(keepNow),
				KeptRef{killedDevX, tip, KeptCommits}, KeptRef{killedDevX + "-2", head, KeptStray})
		})

		t.Run(name+", another's", func(t *testing.T) {
			f := newKeepFixture(t)
			tip := f.commit("one")
			other := filepath.Join(filepath.Dir(f.wt), "a_other") // read before the worktree's own
			runGit(t, f.repo, "worktree", "add", "-q", "--detach", other)
			admin := adminDir(t, other)
			spoil(t, filepath.Join(admin, "gitdir"))
			require.NoError(t, os.RemoveAll(f.wt))
			logged := loggedSince(t)

			f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
			assert.Contains(t, logged(), "kill.admin_dir_unread")
			assert.Contains(t, logged(), filepath.Base(admin))
		})
	}
}

// strayWorktree adds a worktree to f's repository, detached at a commit of its
// own, whose gitdir file is empty and whose HEAD file then says head ("" for
// that commit). It returns the commit.
func strayWorktree(t *testing.T, f *keepFixture, head string) string {
	t.Helper()
	other := filepath.Join(filepath.Dir(f.wt), "z_other")
	runGit(t, f.repo, "worktree", "add", "-q", "--detach", other)
	commitFile(t, other, "two", "two\n")
	sha := revParse(t, other, "HEAD")
	admin := adminDir(t, other)
	if head != "" {
		require.NoError(t, os.WriteFile(filepath.Join(admin, "HEAD"), []byte(head+"\n"), 0o644))
	}
	require.NoError(t, os.Truncate(filepath.Join(admin, "gitdir"), 0))
	return sha
}

// TestKeepWork_ABrokenStrayHead: the HEAD of an admin dir git can't place can
// name a commit that is no longer there, or none. With the worktree's own
// admin dir found it is another worktree's, and this one's branch goes.
func TestKeepWork_ABrokenStrayHead(t *testing.T) {
	missing, zeros := strings.Repeat("1", 40), strings.Repeat("0", 40)

	t.Run("another worktree's", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		strayWorktree(t, f, missing)
		require.NoError(t, os.RemoveAll(f.wt))
		logged := loggedSince(t)

		got := f.g.KeepWork(keepNow)

		f.requireKept(got, KeptRef{killedDevX, tip, KeptCommits})
		assert.Empty(t, got.Unkept)
		assert.Contains(t, logged(), "kill.stray_not_kept")
		assert.Contains(t, logged(), missing)
	})

	t.Run("maybe its own", func(t *testing.T) {
		f := newKeepFixture(t)
		admin := adminDir(t, f.wt)
		require.NoError(t, os.WriteFile(filepath.Join(admin, "HEAD"), []byte(missing+"\n"), 0o644))
		require.NoError(t, os.Truncate(filepath.Join(admin, "gitdir"), 0))
		require.NoError(t, os.RemoveAll(f.wt))

		got := f.g.KeepWork(keepNow)

		assert.Error(t, got.BranchStays)
		assert.Equal(t, []string{missing}, got.Unkept)
		assert.True(t, got.EntryUnread)
	})

	t.Run("no commit at all", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		strayWorktree(t, f, zeros)
		require.NoError(t, os.RemoveAll(f.wt))

		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
	})
}

// TestKeepWork_ACommitIsKeptOrUnkeptNotBoth: the worktree's HEAD and a stray
// one can be the same commit, and a ref that fails for the first can be made
// for the second.
func TestKeepWork_ACommitIsKeptOrUnkeptNotBoth(t *testing.T) {
	f := newKeepFixture(t)
	head := strayWorktree(t, f, "")
	runGit(t, f.wt, "checkout", "-q", "--detach", head)
	require.NoError(t, os.RemoveAll(f.wt))
	failed := false
	runner := hookRunner{before: func(c *exec.Cmd) error {
		if slices.Contains(c.Args, "rev-list") { // so nothing counts as held
			return errors.New("the test fails this command")
		}
		if slices.Contains(c.Args, "update-ref") && !failed {
			failed = true
			return errors.New("the test fails the first ref")
		}
		return nil
	}}

	got := f.tree(runner).KeepWork(keepNow)

	require.Error(t, got.BranchStays, "fixture: a ref failed")
	require.True(t, slices.ContainsFunc(got.Refs, func(ref KeptRef) bool { return ref.SHA == head }), "fixture: the stray kept it: %v", got.Refs)
	assert.Empty(t, got.Unkept)
}

// testTreeGitLetGo is what KeepWork keeps once letGo has taken the tree, or
// its .git, away.
func testTreeGitLetGo(t *testing.T, letGo func(f *keepFixture)) {
	t.Run("a unique tip", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		letGo(f)
		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
	})

	t.Run("a HEAD detached at a unique commit", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit("one")
		require.NotEqual(t, head, revParse(t, f.repo, "dev/x"))
		letGo(f)
		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, head, KeptCommits})
	})

	t.Run("a HEAD on an unborn branch", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		runGit(t, f.wt, "checkout", "-q", "--orphan", "fresh")
		letGo(f)
		f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
	})

	t.Run("a HEAD git can't read", func(t *testing.T) {
		f := newKeepFixture(t)
		require.NoError(t, os.WriteFile(filepath.Join(adminDir(t, f.wt), "HEAD"), nil, 0o644))
		letGo(f)
		got := f.g.KeepWork(keepNow)
		assert.NoError(t, got.Left)
		assert.Error(t, got.BranchStays)
	})
}

// disown prunes the worktree's registration and leaves its files, .git
// included.
func (f *keepFixture) disown() {
	f.t.Helper()
	gitFile := filepath.Join(f.wt, ".git")
	data, err := os.ReadFile(gitFile)
	require.NoError(f.t, err)
	require.NoError(f.t, os.Remove(gitFile))
	runGit(f.t, f.repo, "worktree", "prune")
	require.NoError(f.t, os.WriteFile(gitFile, data, 0o644))
	f.requireUnverified()
}

func (f *keepFixture) requireUnverified() {
	f.t.Helper()
	state, err := f.g.InspectTree()
	require.Equal(f.t, TreeUnverified, state, "%v", err)
}

func TestKeepWork_ADisownedTree(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	f.disown()
	require.NotContains(t, gitOut(t, f.repo, "worktree", "list", "--porcelain"), f.wt)

	f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
}

// mainOnlyList is a git whose `worktree list` has forgotten every worktree
// but the main checkout.
type mainOnlyList struct{ hookRunner }

func (r mainOnlyList) Output(c *exec.Cmd) ([]byte, error) {
	out, err := c.Output()
	if slices.Contains(c.Args, "worktree") && slices.Contains(c.Args, "list") {
		main, _, _ := strings.Cut(string(out), "\n\n")
		return []byte(main + "\n\n"), err
	}
	return out, err
}

func TestKeepWork_ATreeItsOwnFilesVouchFor(t *testing.T) {
	f := newKeepFixture(t)
	f.commit("one")
	require.NoError(t, os.WriteFile(filepath.Join(adminDir(t, f.wt), "HEAD"), nil, 0o644))
	f.requireUnverified()
	require.True(t, linkedWorktreeOf(f.repo, f.wt))

	f.requireLeft(f.tree(mainOnlyList{}).KeepWork(keepNow))
}

func TestKeepWork_ATreeGitStillLists(t *testing.T) {
	t.Run("the list names it", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		require.NoError(t, os.WriteFile(filepath.Join(f.wt, ".git"), []byte("gitdir: /nowhere\n"), 0o644))
		f.requireUnverified()
		require.False(t, linkedWorktreeOf(f.repo, f.wt))
		f.requireLeft(f.g.KeepWork(keepNow))
	})

	t.Run("the list fails", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		f.disown()
		f.requireLeft(f.tree(failGit("worktree", "list")).KeepWork(keepNow))
	})
}

func TestKeepWork_AnUnbornBranch(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--orphan", "fresh")
	require.NotEmpty(t, f.status())
	f.requireLeft(f.g.KeepWork(keepNow))

	runGit(t, f.wt, "rm", "-rfq", ".")
	require.Empty(t, f.status())
	f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
}

func TestKeepWork_ATimedOutGit(t *testing.T) {
	t.Run("while it looks at the tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		f.disown() // so that only the silence speaks for the tree
		withTimeouts(t, time.Nanosecond, gitWorktreeRemoveTimeout)
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.True(t, IsTimeout(got.Left), "%v", got.Left)
	})

	shorten := func(t *testing.T) {
		prev := keepWorkTimeout
		keepWorkTimeout = time.Nanosecond
		t.Cleanup(func() { keepWorkTimeout = prev })
	}

	t.Run("after it, with an intact tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		shorten(t)
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.True(t, IsTimeout(got.Left), "%v", got.Left)
	})

	t.Run("after it, with no tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))
		shorten(t)
		got := f.g.KeepWork(keepNow)
		assert.NoError(t, got.Left)
		assert.True(t, IsTimeout(got.BranchStays), "%v", got.BranchStays)
	})
}

// TestKeepWork_AHungFilter: the deadline ends git, but a clean filter git ran
// lives on and holds git's stderr open.
func TestKeepWork_AHungFilter(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, ".gitattributes", "*.big filter=hung\n")
	f.commit("one")
	dir := t.TempDir()
	started, hold := filepath.Join(dir, "started"), filepath.Join(dir, "hold")
	writeFile(t, dir, "hold", "")
	// It ends by itself once the test's directory is gone.
	runGit(t, f.repo, "config", "filter.hung.clean", fmt.Sprintf(
		"echo > '%s'; n=0; while [ -e '%s' ] && [ $n -lt 60 ]; do sleep 1; n=$((n+1)); done", started, hold))
	writeFile(t, f.wt, "data.big", "big\n")
	prev := keepWorkTimeout
	keepWorkTimeout = 5 * time.Second
	t.Cleanup(func() { keepWorkTimeout = prev })

	t0 := time.Now()
	got := f.g.KeepWork(keepNow)

	require.FileExists(t, started, "the filter ran")
	assert.Less(t, time.Since(t0), 40*time.Second, "the filter runs for 60")
	f.requireLeft(got)
	assert.True(t, IsTimeout(got.Left), "%v", got.Left)
}

func TestKeepWork_AnUnreadablePath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any path")
	}
	f := newKeepFixture(t)
	f.commit("one")
	parent := filepath.Dir(f.wt)
	require.NoError(t, os.Chmod(parent, 0o600))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	// A list without the worktree, so that only the unreadable path speaks
	// for it.
	f.requireLeft(f.tree(mainOnlyList{}).KeepWork(keepNow))
}

func TestKeepWork_TheRepositoryIsGone(t *testing.T) {
	f := newKeepFixture(t)
	f.commit("one")
	require.NoError(t, os.Rename(f.repo, f.repo+".moved"))

	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
}

func TestKeepWork_ARefThatCannotBeMade(t *testing.T) {
	// A ref where killed refs need a directory: git refuses every one.
	block := func(f *keepFixture) { runGit(f.t, f.repo, "update-ref", "refs/loom/killed", "main") }

	t.Run("with an intact tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		block(f)
		f.requireLeft(f.g.KeepWork(keepNow))
	})

	t.Run("with no tree", func(t *testing.T) {
		f := newKeepFixture(t)
		f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))
		block(f)
		got := f.g.KeepWork(keepNow)
		assert.NoError(t, got.Left)
		assert.Error(t, got.BranchStays)
		assert.Empty(t, got.Refs)
	})
}

func TestKeepWork_TwoInOneSecond(t *testing.T) {
	t.Run("a name taken before", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		main := revParse(t, f.repo, "main")
		runGit(t, f.repo, "update-ref", killedDevX, main)
		got := f.g.KeepWork(keepNow)
		require.NoError(t, got.Left)
		assert.Equal(t, []KeptRef{{killedDevX + "-2", tip, KeptCommits}}, got.Refs)

		later := f.commit("two")
		got = f.g.KeepWork(keepNow)
		require.NoError(t, got.Left)
		assert.Equal(t, []KeptRef{{killedDevX + "-3", later, KeptCommits}}, got.Refs)
		assert.Equal(t, map[string]string{killedDevX: main, killedDevX + "-2": tip, killedDevX + "-3": later}, f.killed())
	})

	t.Run("a name taken since the refs were read", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		main := revParse(t, f.repo, "main")
		raced := false
		g := f.tree(hookRunner{before: func(c *exec.Cmd) error {
			if slices.Contains(c.Args, "update-ref") && !raced {
				raced = true
				runGit(t, f.repo, "update-ref", killedDevX, main)
			}
			return nil
		}})
		got := g.KeepWork(keepNow)
		require.NoError(t, got.Left)
		assert.Equal(t, []KeptRef{{killedDevX + "-2", tip, KeptCommits}}, got.Refs)
		assert.Equal(t, main, f.killed()[killedDevX], "the other kill's ref is unchanged")
	})
}

func TestKeepWork_ARetry(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--detach", "main")
	head := f.commit("two")
	refs := []KeptRef{{killedDevX, head, KeptCommits}, {killedDevX + "-2", tip, KeptCommits}}
	f.requireKept(f.g.KeepWork(keepNow), refs...)

	f.requireKept(f.g.KeepWork(keepNow.Add(time.Hour)), refs...)
}

// TestKeepWork_ARetryPastTheFirstRef: an earlier try made a ref for the
// branch's tip, and HEAD has moved on since. The ref for HEAD holds the tip
// too, so the user needs to hear of that one alone.
func TestKeepWork_ARetryPastTheFirstRef(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
	runGit(t, f.wt, "checkout", "-q", "--detach")
	head := f.commit("two")

	got := f.g.KeepWork(keepNow.Add(time.Hour))

	assert.Equal(t, Kept{Refs: []KeptRef{{"refs/loom/killed/dev-x-20261222T180000Z", head, KeptCommits}}}, got)
	assert.Equal(t, tip, f.killed()[killedDevX], "the first try's ref is unchanged")
}

func TestKeepWork_ALongBranchName(t *testing.T) {
	branch := strings.Repeat("a", 119) + "/" + strings.Repeat("é", 120)
	require.Equal(t, 240, utf8.RuneCountInString(branch))
	f := newKeepFixtureOn(t, branch)
	tip := f.commit("one")

	got := f.g.KeepWork(keepNow)

	require.Len(t, got.Refs, 1, "%v", got.Left)
	f.requireKept(got, KeptRef{got.Refs[0].Name, tip, KeptCommits})
	last := strings.TrimPrefix(got.Refs[0].Name, "refs/loom/killed/")
	assert.LessOrEqual(t, len(last), 240)
	assert.True(t, utf8.ValidString(last), "%q", last)
	assert.Contains(t, last, "aaa-ééé")
	assert.True(t, strings.HasSuffix(last, "é-20261222T170000Z"), "%q", last)

	f.requireKept(f.g.KeepWork(keepNow.Add(time.Hour)), got.Refs...)
}

// daysOld is the name of a killed ref made n days before keepNow.
func daysOld(branch string, n int) string {
	return "refs/loom/killed/" + branch + "-" + keepNow.AddDate(0, 0, -n).Format("20060102T150405Z")
}

func TestKeepWork_AnExpiringRefHoldsNothing(t *testing.T) {
	for name, old := range map[string]string{
		"another kill's ref":      daysOld("other", 31),
		"a ref of an earlier try": daysOld("dev-x", 31),
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			tip := f.commit("one")
			runGit(t, f.repo, "update-ref", old, tip)

			f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
		})
	}
}

func TestKeepWork_ExpiryTakesOnlyOldKilledRefs(t *testing.T) {
	// setup gives the repository killed refs of several ages, each at a
	// commit of its own, and returns those that expire and those that stay.
	setup := func(f *keepFixture) (old, kept map[string]string) {
		at := func(name string) string {
			sha := gitOut(f.t, f.repo, "commit-tree", "main^{tree}", "-m", name)
			runGit(f.t, f.repo, "update-ref", name, sha)
			return sha
		}
		old, kept = map[string]string{}, map[string]string{}
		for _, name := range []string{daysOld("a", 31), daysOld("b", 31) + "-2"} {
			old[name] = at(name)
		}
		for _, name := range []string{daysOld("c", 29), "refs/loom/killed/no-time-in-this"} {
			kept[name] = at(name)
		}
		at("refs/loom/other")
		return old, kept
	}

	t.Run("with something kept", func(t *testing.T) {
		f := newKeepFixture(t)
		tip := f.commit("one")
		old, stay := setup(f)
		logged := loggedSince(t)

		got := f.g.KeepWork(keepNow)

		require.NoError(t, got.Left)
		require.Equal(t, []KeptRef{{killedDevX, tip, KeptCommits}}, got.Refs)
		stay[killedDevX] = tip
		assert.Equal(t, stay, f.killed())
		assert.NotEmpty(t, revParse(t, f.repo, "refs/loom/other"))
		lines := logged()
		for name, sha := range old {
			assert.Regexp(t, fmt.Sprintf(`level=INFO msg=kill\.expired .*ref=%s sha=%s`, name, sha), lines)
		}
		assert.Equal(t, 2, strings.Count(lines, "kill.expired"))
	})

	t.Run("with nothing kept", func(t *testing.T) {
		f := newKeepFixture(t)
		setup(f)
		before := f.killed()
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
		assert.Equal(t, before, f.killed())
	})

	t.Run("with something that could not be kept", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))
		setup(f)
		before := f.killed()

		got := f.tree(failGit("rev-parse", "refs/heads/dev/x")).KeepWork(keepNow)

		require.Error(t, got.BranchStays)
		require.Equal(t, []KeptRef{{killedDevX, head, KeptCommits}}, got.Refs)
		before[killedDevX] = head
		assert.Equal(t, before, f.killed(), "an old ref may hold what this kill couldn't keep")
	})
}

func TestKeepWork_ASHA256Repository(t *testing.T) {
	f := newKeepFixtureOn(t, "dev/x", "--object-format=sha256")
	tip := f.commit("one")
	require.Len(t, tip, 64)

	f.requireKept(f.g.KeepWork(keepNow), KeptRef{killedDevX, tip, KeptCommits})
}

// TestKeepStash: the stash an older build's pause left gets a ref while it is
// still on the list, which KeepStash itself never changes.
func TestKeepStash(t *testing.T) {
	stashed := func(t *testing.T) (*keepFixture, string) {
		f := newKeepFixture(t)
		writeFile(t, f.wt, "new.txt", "new\n")
		sha, err := f.g.StashChanges("paused")
		require.NoError(t, err)
		require.NotEmpty(t, sha)
		return f, sha
	}

	t.Run("listed", func(t *testing.T) {
		f, sha := stashed(t)
		want := KeptRef{killedDevX, sha, KeptStash}

		for range 2 { // and again: a retried kill
			ref, listed, err := f.g.KeepStash(sha, keepNow)
			require.NoError(t, err)
			assert.True(t, listed)
			assert.Equal(t, want, ref)
			assert.Equal(t, map[string]string{killedDevX: sha}, f.killed())
			assert.Contains(t, gitOut(t, f.repo, "stash", "list", "--format=%H"), sha, "the entry is the caller's to drop")
		}
	})

	t.Run("no longer listed", func(t *testing.T) {
		f, sha := stashed(t)
		runGit(t, f.repo, "stash", "drop")
		ref, listed, err := f.g.KeepStash(sha, keepNow)
		require.NoError(t, err)
		assert.False(t, listed)
		assert.Zero(t, ref)
		assert.Empty(t, f.killed(), "a stash the user dropped stays dropped")
	})

	t.Run("none", func(t *testing.T) {
		f, _ := stashed(t)
		ref, listed, err := f.g.KeepStash("", keepNow)
		require.NoError(t, err)
		assert.False(t, listed)
		assert.Zero(t, ref)
	})

	t.Run("a list git can't read", func(t *testing.T) {
		f, sha := stashed(t)
		_, listed, err := f.tree(failGit("stash", "list")).KeepStash(sha, keepNow)
		assert.Error(t, err)
		assert.False(t, listed)
		assert.Empty(t, f.killed())
	})

	t.Run("a ref that can't be made", func(t *testing.T) {
		f, sha := stashed(t)
		runGit(t, f.repo, "update-ref", "refs/loom/killed", "main")
		ref, listed, err := f.g.KeepStash(sha, keepNow)
		assert.Error(t, err)
		assert.True(t, listed)
		assert.Zero(t, ref)
	})
}

// TestKeptRefStands: a ref is taken for gone only when git says so.
func TestKeptRefStands(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	kept := KeptRef{killedDevX, tip, KeptCommits}
	noAnswer := f.tree(hookRunner{before: func(*exec.Cmd) error { return errors.New("the test fails git") }})
	assert.False(t, f.g.KeptRefStands(kept), "no such ref")
	assert.True(t, noAnswer.KeptRefStands(kept), "git doesn't answer")

	runGit(t, f.repo, "update-ref", kept.Name, tip)
	assert.True(t, f.g.KeptRefStands(kept))

	runGit(t, f.repo, "update-ref", kept.Name, "main")
	assert.False(t, f.g.KeptRefStands(kept), "at another commit")
}

// TestCleanupKeepingBranch: it cleans up as Cleanup does, for a session that
// owns its branch, but leaves the branch.
func TestCleanupKeepingBranch(t *testing.T) {
	configDir, repoDir, wt, branch := setupTestRepoWithWorktree(t)
	gw := NewGitWorktreeFromStorage(repoDir, wt, "s", branch, "", false, configDir)
	require.NoError(t, MarkLeftTree(wt, LeftMark{}))

	require.NoError(t, gw.CleanupKeepingBranch(true))

	assert.NoDirExists(t, wt)
	assert.NotEmpty(t, gw.Trashed(), "the tree goes to the trash, as in Cleanup")
	assert.NoFileExists(t, wt+".loom-left")
	assert.NotContains(t, gitOut(t, repoDir, "worktree", "list", "--porcelain"), wt, "and its registration goes with it: only a tree that was gone before leaves one")
	assert.True(t, branchExists(t, repoDir, branch), "the branch stays")
}
