package git

import (
	"errors"
	"io/fs"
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

// files is every file under dir but the top .git, with its mode, and its
// content or link target.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			found[rel] = "link " + target
			return err
		}
		data, err := os.ReadFile(p)
		found[rel] = info.Mode().String() + " " + string(data)
		return err
	}))
	return found
}

// indexFile is the worktree's own index.
func (f *keepFixture) indexFile() string { return filepath.Join(adminDir(f.t, f.wt), "index") }

// requireUntouched returns a check that the worktree's files and index are
// byte for byte as they are now.
func (f *keepFixture) requireUntouched() func() {
	f.t.Helper()
	before, index := files(f.t, f.wt), readFile(f.t, f.indexFile())
	return func() {
		f.t.Helper()
		require.Equal(f.t, before, files(f.t, f.wt))
		require.Equal(f.t, index, readFile(f.t, f.indexFile()), "the index")
		require.NoFileExists(f.t, f.indexFile()+".lock")
	}
}

// requireSnapshot checks that KeepWork kept one snapshot of the worktree on
// its HEAD and returns the ref.
func (f *keepFixture) requireSnapshot(got Kept) string {
	f.t.Helper()
	require.NoError(f.t, got.Left)
	require.Len(f.t, got.Refs, 1)
	f.requireKept(got, KeptRef{killedDevX, got.Refs[0].SHA, KeptChanges})
	require.Equal(f.t, revParse(f.t, f.wt, "HEAD"), revParse(f.t, f.repo, killedDevX+"^1"))
	return killedDevX
}

func TestKeepWork_StagedUnstagedAndUntracked(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, "gone.txt", "gone\n")
	writeFile(t, f.wt, "unstaged-gone.txt", "gone\n")
	writeFile(t, f.wt, "tool.sh", "#!/bin/sh\n")
	head := f.commit("one")
	writeFile(t, f.wt, "README.md", "staged\n")
	runGit(t, f.wt, "add", "README.md")
	runGit(t, f.wt, "rm", "-q", "gone.txt")
	writeFile(t, f.wt, "README.md", "staged, then edited\n")
	writeFile(t, f.wt, "new dir/new.txt", "new\n")
	require.NoError(t, os.Remove(filepath.Join(f.wt, "unstaged-gone.txt")))
	require.NoError(t, os.Chmod(filepath.Join(f.wt, "tool.sh"), 0o755))
	require.NoError(t, os.Symlink("README.md", filepath.Join(f.wt, "link")))
	untouched := f.requireUntouched()

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))

	untouched()
	staged, status := gitOut(t, f.wt, "ls-files", "-s"), f.status()
	want := files(t, f.wt)
	require.NoError(t, f.g.Cleanup())
	require.False(t, branchExists(t, f.repo, "dev/x"))
	dir := f.restore(ref)
	assert.Equal(t, want, files(t, dir))
	assert.Equal(t, staged, gitOut(t, dir, "ls-files", "-s"), "what was staged")
	assert.Equal(t, status, gitOut(t, dir, "status", "--porcelain", "--untracked-files=normal"))
	assert.Equal(t, head, revParse(t, dir, "HEAD"), "the session's own commits")
}

func TestKeepWork_UntrackedFilesHiddenBySetting(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "status.showUntrackedFiles", "no")
	writeFile(t, f.wt, "new.txt", "new\n")
	require.Empty(t, gitOut(t, f.wt, "status", "--porcelain"), "the setting hides the file")

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "new", gitOut(t, f.repo, "show", ref+":new.txt"))
}

// TestKeepWork_ASameSizeEditInTheIndexsTick: git takes an entry whose stat
// data matches as unchanged, unless it is as new as the index file, so a copy
// of the index with a later time would lose this edit.
func TestKeepWork_ASameSizeEditInTheIndexsTick(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "core.trustctime", "false")
	readme := filepath.Join(f.wt, "README.md")
	tick := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(readme, tick, tick))
	runGit(t, f.wt, "update-index", "--refresh")
	writeFile(t, f.wt, "README.md", "HI\n")
	require.NoError(t, os.Chtimes(readme, tick, tick))

	// Another change, so that the snapshot is made however the edit reads.
	writeFile(t, f.wt, "new.txt", "new\n")
	require.NotContains(t, f.status(), "README.md", "with a later index, git misses the edit")
	require.NoError(t, os.Chtimes(f.indexFile(), tick, tick))

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "HI", gitOut(t, f.repo, "show", ref+":README.md"))
}

func TestKeepWork_AnOpenMergeConflict(t *testing.T) {
	f := newKeepFixture(t)
	commitFile(t, f.wt, "both.txt", "ours\n")
	commitFile(t, f.repo, "both.txt", "theirs\n")
	require.Error(t, exec.Command("git", "-C", f.wt, "merge", "main").Run())
	writeFile(t, f.wt, "README.md", "edited\n")
	require.NotEmpty(t, gitOut(t, f.wt, "ls-files", "-u"))
	untouched := f.requireUntouched()

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))

	untouched()
	dir := f.restore(ref)
	assert.Equal(t, readFile(t, filepath.Join(f.wt, "both.txt")), readFile(t, filepath.Join(dir, "both.txt")))
	assert.Contains(t, readFile(t, filepath.Join(dir, "both.txt")), "<<<<<<<")
	assert.Equal(t, "edited\n", readFile(t, filepath.Join(dir, "README.md")))
}

func TestKeepWork_ASparseCheckout(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, "in/a.txt", "a\n")
	writeFile(t, f.wt, "out/b.txt", "b\n")
	f.commit("one")
	runGit(t, f.wt, "sparse-checkout", "set", "in")
	require.NoFileExists(t, filepath.Join(f.wt, "out", "b.txt"))
	writeFile(t, f.wt, "out/new.txt", "new\n")

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "new", gitOut(t, f.repo, "show", ref+":out/new.txt"))
	assert.Equal(t, "b", gitOut(t, f.repo, "show", ref+":out/b.txt"), "a file outside the cone isn't taken as deleted")
}

func TestKeepWork_ASplitIndex(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "core.splitIndex", "true")
	runGit(t, f.wt, "update-index", "--split-index")
	writeFile(t, f.wt, "README.md", "edited\n")
	shared := func() []string {
		found, err := filepath.Glob(filepath.Join(adminDir(t, f.wt), "sharedindex.*"))
		require.NoError(t, err)
		return found
	}
	before := shared()
	require.NotEmpty(t, before)

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "edited", gitOut(t, f.repo, "show", ref+":README.md"))
	assert.Equal(t, before, shared())
}

// TestKeepWork_ASplitIndexInTheConfigAlone: git splits an index that isn't yet
// when it next writes it, and puts the shared half in the worktree's git dir,
// wherever the index itself is.
func TestKeepWork_ASplitIndexInTheConfigAlone(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "core.splitIndex", "true")
	writeFile(t, f.wt, "README.md", "edited\n")
	shared := filepath.Join(adminDir(t, f.wt), "sharedindex.*")
	before, err := filepath.Glob(shared)
	require.NoError(t, err)
	require.Empty(t, before, "the index is whole")

	got := f.g.KeepWork(keepNow)

	after, err := filepath.Glob(shared)
	require.NoError(t, err)
	assert.Empty(t, after)
	f.requireSnapshot(got)
}

func TestKeepWork_IgnoredFilesOnly(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, "build.log", "log\n")
	require.Contains(t, gitOut(t, f.wt, "status", "--porcelain", "--ignored"), "build.log")

	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	assert.Empty(t, f.killed())
}

func TestKeepWork_NoHookNoKeyNoIdentity(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	f := newKeepFixture(t)
	writeFile(t, f.wt, "README.md", "edited\n")
	for _, name := range []string{"user.name", "user.email"} {
		runGit(t, f.repo, "config", "--unset", name)
	}
	runGit(t, f.repo, "config", "user.useConfigOnly", "true")
	runGit(t, f.repo, "config", "commit.gpgSign", "true")
	runGit(t, f.repo, "config", "core.logAllRefUpdates", "always") // a reflog names who moved the ref
	hooks := filepath.Join(f.repo, ".git", "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	for _, name := range []string{"pre-commit", "reference-transaction"} {
		require.NoError(t, os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	}
	require.Error(t, exec.Command("git", "-C", f.repo, "update-ref", "refs/loom/other", "main").Run(), "the hook refuses refs")

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "loom <loom@localhost>", gitOut(t, f.repo, "log", "-1", "--format=%an <%ae>", ref))
	assert.Equal(t, "loom <loom@localhost>", gitOut(t, f.repo, "log", "-g", "-1", "--format=%gn <%ge>", ref), "the ref's log")
}

func TestKeepWork_AFailingCleanFilter(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, ".gitattributes", "*.big filter=broken\n")
	f.commit("one")
	runGit(t, f.repo, "config", "filter.broken.clean", "exit 1")
	runGit(t, f.repo, "config", "filter.broken.required", "true")
	writeFile(t, f.wt, "data.big", "big\n")
	untouched := f.requireUntouched()

	f.requireLeft(f.g.KeepWork(keepNow))
	untouched()
}

func TestKeepWork_AFileThatVanishes(t *testing.T) {
	// vanishing fails the first n adds, as git does when a file it listed
	// is gone by the time it reads it.
	vanishing := func(n int, adds *int) hookRunner {
		return hookRunner{before: func(c *exec.Cmd) error {
			if slices.Contains(c.Args, "add") {
				if *adds++; *adds <= n {
					return errors.New("fatal: unable to stat 'gone.tmp': No such file or directory")
				}
			}
			return nil
		}}
	}

	t.Run("once", func(t *testing.T) {
		f, adds := newKeepFixture(t), 0
		writeFile(t, f.wt, "README.md", "edited\n")
		ref := f.requireSnapshot(f.tree(vanishing(1, &adds)).KeepWork(keepNow))
		assert.Equal(t, "edited", gitOut(t, f.repo, "show", ref+":README.md"))
		assert.Equal(t, 2, adds)
	})

	t.Run("twice", func(t *testing.T) {
		f, adds := newKeepFixture(t), 0
		writeFile(t, f.wt, "README.md", "edited\n")
		f.requireLeft(f.tree(vanishing(2, &adds)).KeepWork(keepNow))
		assert.Equal(t, 2, adds)
	})
}

func TestKeepWork_TheSizeLimit(t *testing.T) {
	prev := maxKeptBytes
	maxKeptBytes = 1000
	t.Cleanup(func() { maxKeptBytes = prev })
	f := newKeepFixture(t)
	writeFile(t, f.wt, "README.md", strings.Repeat("r", 400))
	writeFile(t, f.wt, "new dir/big file.bin", strings.Repeat("b", 601))
	writeFile(t, f.wt, "ignored.log", strings.Repeat("l", 5000))

	t.Run("one byte over", func(t *testing.T) {
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "1001 bytes")
	})

	t.Run("exactly at it", func(t *testing.T) {
		writeFile(t, f.wt, "new dir/big file.bin", strings.Repeat("b", 600))
		f.requireSnapshot(f.g.KeepWork(keepNow))
	})
}

// TestKeepWork_TheSizeLimitCountsNoTouchedFile: a file whose times moved but
// whose content didn't is no change, and a large repository holds many after a
// chmod or a restore from a backup.
func TestKeepWork_TheSizeLimitCountsNoTouchedFile(t *testing.T) {
	prev := maxKeptBytes
	maxKeptBytes = 1000
	t.Cleanup(func() { maxKeptBytes = prev })
	f := newKeepFixture(t)
	writeFile(t, f.wt, "big.bin", strings.Repeat("b", 5000))
	f.commit("one")
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(f.wt, "big.bin"), old, old))
	writeFile(t, f.wt, "README.md", "edited\n")
	require.Contains(t, gitOut(t, f.wt, "diff-index", "--name-only", "HEAD"), "big.bin", "git's plumbing calls it changed")

	f.requireSnapshot(f.g.KeepWork(keepNow))
	require.NoError(t, os.RemoveAll(filepath.Join(f.repo, ".git", "refs", "loom")))

	writeFile(t, f.wt, "big.bin", strings.Repeat("c", 5000))
	got := f.g.KeepWork(keepNow)
	f.requireLeft(got)
	assert.ErrorContains(t, got.Left, "5007 bytes")
}

func TestKeepWork_ARetryOfASnapshot(t *testing.T) {
	f := newKeepFixture(t)
	f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--detach", "main")
	writeFile(t, f.wt, "README.md", "edited\n")
	first := f.g.KeepWork(keepNow)
	require.NoError(t, first.Left)
	require.Len(t, first.Refs, 2, "the changes on HEAD, and the branch's own commit")
	assert.Equal(t, KeptChanges, first.Refs[0].Kind)
	assert.Equal(t, KeptRef{killedDevX + "-2", revParse(t, f.repo, "dev/x"), KeptCommits}, first.Refs[1])

	f.requireKept(f.g.KeepWork(keepNow.Add(time.Hour)), first.Refs...)
}

// TestKeepWork_ASnapshotDoesNotExpireTheOnlyHolder: a kill that keeps
// something deletes old refs, so one it is about to delete can't count as
// holding the branch's commits.
func TestKeepWork_ASnapshotDoesNotExpireTheOnlyHolder(t *testing.T) {
	f := newKeepFixture(t)
	tip := f.commit("one")
	runGit(t, f.wt, "checkout", "-q", "--detach", "main")
	writeFile(t, f.wt, "README.md", "edited\n")
	runGit(t, f.repo, "update-ref", daysOld("other", 31), tip)

	got := f.g.KeepWork(keepNow)

	require.NoError(t, got.Left)
	require.Len(t, got.Refs, 2)
	f.requireKept(got, KeptRef{killedDevX, got.Refs[0].SHA, KeptChanges}, KeptRef{killedDevX + "-2", tip, KeptCommits})
}

// upstream is a bare repository with one commit on main.
func upstream(t *testing.T) string {
	t.Helper()
	src := newRepo(t, "main")
	bare := filepath.Join(t.TempDir(), "up.git")
	runGit(t, src, "clone", "-q", "--bare", src, bare)
	return bare
}

// clone clones up at dir, so that its HEAD is on a remote branch of its own.
func clone(t *testing.T, up, dir string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755))
	runGit(t, filepath.Dir(up), "clone", "-q", up, dir)
	identify(t, dir)
}

func identify(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
}

// stash leaves the checkout at dir clean, with an edit on its stash list.
func stash(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, dir, "README.md", "stashed\n")
	runGit(t, dir, "stash")
	require.Empty(t, gitOut(t, dir, "status", "--porcelain"))
	require.NotEmpty(t, gitOut(t, dir, "stash", "list"))
}

func TestKeepWork_AnEmbeddedRepositoryWithCommits(t *testing.T) {
	setup := func(t *testing.T) (*keepFixture, string) {
		f := newKeepFixture(t)
		lib := filepath.Join(f.wt, "vendor", "lib")
		clone(t, upstream(t), lib)
		return f, lib
	}

	t.Run("on a remote branch of its own", func(t *testing.T) {
		f, lib := setup(t)
		ref := f.requireSnapshot(f.g.KeepWork(keepNow))
		assert.Contains(t, gitOut(t, f.repo, "ls-tree", "-r", ref), "160000 commit "+revParse(t, lib, "HEAD")+"\tvendor/lib")
	})

	t.Run("on none", func(t *testing.T) {
		f, lib := setup(t)
		commitFile(t, lib, "own.txt", "own\n")
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.EqualError(t, got.Left, "vendor/lib is a repository with commits that are on no remote branch or tag of its own")
	})

	t.Run("with a stash", func(t *testing.T) {
		f, lib := setup(t)
		stash(t, lib)
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "vendor/lib")
	})
}

func TestKeepWork_ARepositoryAmongTrackedFiles(t *testing.T) {
	for _, where := range []string{"fix/t", "fix"} {
		t.Run(where, func(t *testing.T) {
			f := newKeepFixture(t)
			writeFile(t, f.wt, "fix/t/f", "f\n")
			f.commit("one")
			f.hold()
			inner := filepath.Join(f.wt, where)
			runGit(t, inner, "init", "-q", "-b", "main")
			identify(t, inner)
			runGit(t, inner, "add", ".")
			runGit(t, inner, "commit", "-qm", "inner")
			require.Empty(t, f.status(), "git shows nothing of it")

			got := f.g.KeepWork(keepNow)
			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, where+" is a repository")

			runGit(t, inner, "update-ref", "refs/remotes/origin/main", "HEAD")
			assert.Equal(t, Kept{}, f.g.KeepWork(keepNow), "pushed, it loses nothing")
		})
	}
}

func TestKeepWork_AnEmbeddedRepositoryWithNoCommits(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.wt, "init", "-q", "fresh")
	writeFile(t, f.wt, "fresh/a.txt", "a\n")

	got := f.g.KeepWork(keepNow)
	f.requireLeft(got)
	assert.ErrorContains(t, got.Left, "fresh")
}

func TestKeepWork_ACommittedGitlink(t *testing.T) {
	setup := func(t *testing.T) (*keepFixture, string) {
		f := newKeepFixture(t)
		lib := filepath.Join(f.wt, "vendor", "lib")
		clone(t, upstream(t), lib)
		return f, lib
	}
	commit := func(f *keepFixture) {
		f.commit("one")
		f.hold()
		require.Contains(f.t, gitOut(f.t, f.wt, "ls-tree", "-r", "HEAD"), "160000 commit")
	}

	t.Run("its commit on no remote", func(t *testing.T) {
		f, lib := setup(t)
		commitFile(t, lib, "own.txt", "own\n")
		commit(f)
		require.Empty(t, f.status())
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "vendor/lib")
	})

	t.Run("its commit on no remote, and the gitlink out of the index", func(t *testing.T) {
		f, lib := setup(t)
		commitFile(t, lib, "own.txt", "own\n")
		commit(f)
		runGit(t, f.wt, "rm", "-q", "--cached", "vendor/lib")
		require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "info", "exclude"), []byte("/vendor/\n"), 0o644))
		f.requireLeft(f.g.KeepWork(keepNow))
	})

	t.Run("its commit on one", func(t *testing.T) {
		f, _ := setup(t)
		commit(f)
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})

	t.Run("an empty directory", func(t *testing.T) {
		f, lib := setup(t)
		commit(f)
		require.NoError(t, os.RemoveAll(lib))
		require.NoError(t, os.Mkdir(lib, 0o755))
		require.Empty(t, f.status())
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})

	t.Run("files, but no repository", func(t *testing.T) {
		f, lib := setup(t)
		commit(f)
		require.NoError(t, os.RemoveAll(filepath.Join(lib, ".git")))
		writeFile(t, lib, "work.txt", "work\n")
		require.Empty(t, f.status(), "git shows nothing of them")
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "vendor/lib")
	})

	t.Run("a link to a repository elsewhere", func(t *testing.T) {
		f, lib := setup(t)
		commit(f)
		elsewhere := newRepo(t, "main")
		require.NoError(t, os.RemoveAll(lib))
		require.NoError(t, os.Symlink(elsewhere, lib))
		status := exec.Command("git", append([]string{"-C", f.wt}, dirtyStatus...)...)
		status.Env = append(os.Environ(), "LC_ALL=C")
		out, err := status.CombinedOutput()

		got := f.g.KeepWork(keepNow)

		if err != nil { // git refuses to look at a submodule through a link
			require.Contains(t, string(out), "vendor/lib")
			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, strings.TrimSpace(string(out)), "and not for what lies behind the link")
			return
		}
		ref := f.requireSnapshot(got)
		assert.Contains(t, gitOut(t, f.repo, "ls-tree", ref, "vendor/lib"), "120000 blob", "the link itself")
	})

	t.Run("a directory that became a link to a repository elsewhere", func(t *testing.T) {
		f := newKeepFixture(t)
		require.NoError(t, os.Mkdir(filepath.Join(f.wt, "dir"), 0o755))
		writeFile(t, f.wt, "dir/f", "f\n")
		f.commit("one")
		f.hold()
		elsewhere := newRepo(t, "main") // its commit is on no remote
		require.NoError(t, os.RemoveAll(filepath.Join(f.wt, "dir")))
		require.NoError(t, os.Symlink(elsewhere, filepath.Join(f.wt, "dir")))

		ref := f.requireSnapshot(f.g.KeepWork(keepNow))

		assert.Contains(t, gitOut(t, f.repo, "ls-tree", ref, "dir"), "120000 blob", "the link itself")
	})

	t.Run("a repository git can't read", func(t *testing.T) {
		f, lib := setup(t)
		commit(f)
		require.NoError(t, os.RemoveAll(filepath.Join(lib, ".git", "objects")))
		require.NoError(t, os.Remove(filepath.Join(lib, ".git", "HEAD")))
		require.Equal(t, f.wt, gitOut(t, lib, "rev-parse", "--show-toplevel"), "git answers for the worktree around it")
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "vendor/lib")
	})
}

// addSubmodule gives the worktree a submodule at lib, committed and clean,
// whose HEAD is on its remote's main.
func (f *keepFixture) addSubmodule(name string) (lib string) {
	f.t.Helper()
	runGit(f.t, f.wt, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "--name", name, upstream(f.t), "lib")
	lib = filepath.Join(f.wt, "lib")
	identify(f.t, lib)
	f.commit("one")
	f.hold()
	require.DirExists(f.t, filepath.Join(adminDir(f.t, f.wt), "modules", name))
	return lib
}

func TestKeepWork_ASubmodule(t *testing.T) {
	for name, change := range map[string]func(f *keepFixture, lib string){
		"dirty": func(f *keepFixture, lib string) {
			writeFile(f.t, lib, "README.md", "edited\n")
		},
		"dirty, with its changes hidden by a setting": func(f *keepFixture, lib string) {
			runGit(f.t, f.wt, "config", "submodule.lib.ignore", "all")
			writeFile(f.t, lib, "new.txt", "new\n")
		},
		"clean with an unpushed commit": func(f *keepFixture, lib string) {
			commitFile(f.t, lib, "own.txt", "own\n")
			f.commit("two")
			f.hold()
			require.Empty(f.t, f.status())
		},
		"clean with an unpushed local branch": func(f *keepFixture, lib string) {
			runGit(f.t, lib, "checkout", "-q", "-b", "wip")
			commitFile(f.t, lib, "own.txt", "own\n")
			runGit(f.t, lib, "checkout", "-q", "main")
			require.Empty(f.t, f.status())
		},
		"with a stash": func(f *keepFixture, lib string) {
			stash(f.t, lib)
			require.Empty(f.t, f.status())
		},
		"with edits a stopped merge set aside": func(f *keepFixture, lib string) {
			writeFile(f.t, lib, "README.md", "aside\n")
			sha := gitOut(f.t, lib, "stash", "create")
			runGit(f.t, lib, "update-ref", "MERGE_AUTOSTASH", sha)
			runGit(f.t, lib, "checkout", "-q", "README.md")
			require.Empty(f.t, f.status())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			change(f, f.addSubmodule("lib"))
			got := f.g.KeepWork(keepNow)
			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, "lib is a repository")
		})
	}

	// Its own setting makes status, and add, pass over it.
	t.Run("at another pushed commit, hidden by .gitmodules", func(t *testing.T) {
		f := newKeepFixture(t)
		lib := f.addSubmodule("lib")
		runGit(t, f.wt, "config", "-f", ".gitmodules", "submodule.lib.ignore", "all")
		f.commit("two")
		f.hold()
		commitFile(t, lib, "own.txt", "own\n")
		runGit(t, lib, "update-ref", "refs/remotes/origin/main", "HEAD")
		require.Empty(t, gitOut(t, f.wt, "status", "--porcelain"))

		ref := f.requireSnapshot(f.g.KeepWork(keepNow))
		assert.Equal(t, revParse(t, lib, "HEAD"), revParse(t, f.repo, ref+":lib"))
	})

	t.Run("clean and pushed", func(t *testing.T) {
		f := newKeepFixture(t)
		f.addSubmodule("lib")
		require.Empty(t, f.status())
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})
}

// TestKeepWork_ASubmoduleWithoutItsTree: removing a submodule leaves its git
// directory under the worktree's own, which goes with the worktree.
func TestKeepWork_ASubmoduleWithoutItsTree(t *testing.T) {
	remove := func(f *keepFixture) {
		runGit(f.t, f.wt, "rm", "-qf", "lib")
		f.commit("two")
		f.hold()
		require.Empty(f.t, f.status())
		require.NoDirExists(f.t, filepath.Join(f.wt, "lib"))
		require.DirExists(f.t, filepath.Join(adminDir(f.t, f.wt), "modules", "libs", "one"))
	}

	t.Run("with an unpushed commit", func(t *testing.T) {
		f := newKeepFixture(t)
		commitFile(t, f.addSubmodule("libs/one"), "own.txt", "own\n")
		remove(f)
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "modules/libs/one is a removed submodule's repository with commits")
	})

	t.Run("pushed", func(t *testing.T) {
		f := newKeepFixture(t)
		f.addSubmodule("libs/one")
		remove(f)
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})
}

func TestKeepWork_ANestedWorktree(t *testing.T) {
	cases := map[string]struct {
		add    []string // git worktree add's arguments, before the path
		change func(f *keepFixture, nested string)
		left   bool
		says   string // what Left names, the worktree's own path when ""
		held   bool   // the nested worktree's branch holds the session's commit
	}{
		"dirty": {add: []string{"-b", "n"}, left: true, change: func(f *keepFixture, nested string) {
			writeFile(f.t, nested, "new.txt", "new\n")
		}},
		"clean on an unpushed branch": {add: []string{"-b", "n"}, held: true, change: func(f *keepFixture, nested string) {
			commitFile(f.t, nested, "n.txt", "n\n")
		}},
		"clean on an unpushed branch without the session's commit": {add: []string{"-b", "n"}, change: func(f *keepFixture, nested string) {
			runGit(f.t, nested, "reset", "-q", "--hard", "main")
			commitFile(f.t, nested, "n.txt", "n\n")
		}},
		"clean and detached at a unique commit": {add: []string{"--detach"}, left: true, change: func(f *keepFixture, nested string) {
			commitFile(f.t, nested, "n.txt", "n\n")
		}},
		"clean and detached at the session's own HEAD": {add: []string{"--detach"}, change: func(f *keepFixture, nested string) {
			require.Equal(f.t, revParse(f.t, f.wt, "HEAD"), revParse(f.t, nested, "HEAD"))
		}},
		"its directory gone": {add: []string{"--detach"}, change: func(f *keepFixture, nested string) {
			commitFile(f.t, nested, "n.txt", "n\n")
			require.NoError(f.t, os.RemoveAll(nested))
		}},
		"with a removed submodule's commits": {add: []string{"-b", "n"}, left: true, says: "modules/old", change: func(f *keepFixture, nested string) {
			strayGitDir(f.t, filepath.Join(adminDir(f.t, nested), "modules", "old"))
		}},
		"with a repository among its files": {add: []string{"-b", "n"}, left: true, says: "n/dir is a repository", change: func(f *keepFixture, nested string) {
			require.NoError(f.t, os.Mkdir(filepath.Join(nested, "dir"), 0o755))
			commitFile(f.t, nested, "dir/f", "f\n")
			strayGitDir(f.t, filepath.Join(nested, "dir", ".git"))
			require.Empty(f.t, gitOut(f.t, nested, "status", "--porcelain"))
		}},
	}
	for _, where := range []string{".claude/worktrees/n", "trees/n"} {
		for name, c := range cases {
			t.Run(where+", "+name, func(t *testing.T) {
				f := newKeepFixture(t)
				head := f.commit("one")
				nested := filepath.Join(f.wt, filepath.FromSlash(where))
				runGit(t, f.wt, append(append([]string{"worktree", "add", "-q"}, c.add...), nested)...)
				c.change(f, nested)

				got := f.g.KeepWork(keepNow)

				if c.left {
					f.requireLeft(got)
					says := c.says
					if says == "" {
						says = where + " is another worktree of this repository"
					}
					assert.ErrorContains(t, got.Left, says)
					return
				}
				require.NoError(t, got.Left)
				holders := gitOut(t, f.repo, "for-each-ref", "--contains", head, "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
				if c.held {
					require.Contains(t, strings.Fields(holders), "refs/heads/n")
				} else {
					require.Equal(t, "refs/heads/dev/x", holders, "only the branch the kill deletes")
				}
				if c.held && f.status() == "" {
					assert.Equal(t, Kept{}, got)
					return
				}
				require.Len(t, got.Refs, 1)
				if where == "trees/n" && f.status() != "" {
					assert.Equal(t, KeptChanges, got.Refs[0].Kind, "git shows it as a new gitlink")
					return
				}
				assert.Equal(t, []KeptRef{{killedDevX, head, KeptCommits}}, got.Refs)
			})
		}
	}
}

// strayGitDir makes a git directory at dir, with a commit nothing else holds.
func strayGitDir(t *testing.T, dir string) {
	t.Helper()
	repo := newRepo(t, "main")
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755))
	require.NoError(t, os.Rename(filepath.Join(repo, ".git"), dir))
}

// TestKeepWork_WhatANestedRepositoryNests: a repository that is clean and
// pushed itself can still hold one that isn't.
func TestKeepWork_WhatANestedRepositoryNests(t *testing.T) {
	setup := func(t *testing.T) (*keepFixture, string) {
		f := newKeepFixture(t)
		up := newRepo(t, "main")
		commitFile(t, up, "f", "f\n")
		require.NoError(t, os.Mkdir(filepath.Join(up, "dir"), 0o755))
		commitFile(t, up, "dir/f", "f\n")
		lib := filepath.Join(f.wt, "vendor", "lib")
		clone(t, up, lib)
		f.commit("one")
		f.hold()
		require.Equal(t, Kept{}, f.g.KeepWork(keepNow))
		return f, lib
	}

	t.Run("a repository among its files", func(t *testing.T) {
		f, lib := setup(t)
		inner := filepath.Join(lib, "dir")
		runGit(t, inner, "init", "-q", "-b", "main")
		identify(t, inner)
		runGit(t, inner, "add", ".")
		runGit(t, inner, "commit", "-qm", "inner")
		require.Empty(t, f.status())
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "vendor/lib/dir is a repository")
	})

	t.Run("a removed submodule's repository", func(t *testing.T) {
		f, lib := setup(t)
		strayGitDir(t, filepath.Join(lib, ".git", "modules", "old"))
		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "modules/old")
	})
}

func TestKeepWork_ARepositoryUnderAnotherIgnoredDirectory(t *testing.T) {
	f := newKeepFixture(t)
	x := filepath.Join(f.wt, "node_modules", "x")
	clone(t, upstream(t), x)
	commitFile(t, x, "own.txt", "own\n")
	require.Empty(t, f.status())

	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow), "it goes with the other ignored files")
}
