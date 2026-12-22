package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnreadWarning(t *testing.T) {
	for name, tc := range map[string]struct{ stderr, want string }{
		"nothing":                       {"", ""},
		"a directory it can't list":     {"warning: could not open directory 'secret/': Permission denied\n", "warning: could not open directory 'secret/': Permission denied"},
		"a file it can't stat":          {"d/f: Permission denied\n", "d/f: Permission denied"},
		"a line it doesn't know":        {"noise from a filter\n", "noise from a filter"},
		"a line ending":                 {"warning: in the working copy of 'a b', LF will be replaced by CRLF the next time Git touches it\n", ""},
		"a line ending, in older git":   {"warning: CRLF will be replaced by LF in a.\nThe file will have its original line endings in your working directory\n", ""},
		"a nested repository":           {"warning: adding embedded git repository: sub\nhint: You've added another git repository\nhint:\nhint: \tgit rm --cached sub\n", ""},
		"harmless lines before another": {"warning: adding embedded git repository: sub\nhint: x\nd/f: Permission denied\n", "d/f: Permission denied"},
		"attribute lines git can't use": {"warning: Negative patterns are ignored in git attributes\nUse '\\!' for literal leading exclamation.\n is not a valid attribute name: .gitattributes:2\nq@ is not a valid attribute name: d/.gitattributes:4\n[attr]foo text not allowed: d/.gitattributes:1\n", ""},
		"an ignore file it can't read":  {"warning: unable to access 'd/.gitignore': Permission denied\n", "warning: unable to access 'd/.gitignore': Permission denied"},
		"a path that reads as advice":   {"hint: d/f: Permission denied\n", "hint: d/f: Permission denied"},
		"a path that reads as a notice": {"warning: adding embedded git repository: x/f: Input/output error\n", "warning: adding embedded git repository: x/f: Input/output error"},
	} {
		assert.Equal(t, tc.want, UnreadWarning(tc.stderr), name)
	}
}

// makeUnreadable takes every permission from dir until the test ends, or
// until the function it returns is called.
func makeUnreadable(t *testing.T, dir string) (restore func()) {
	t.Helper()
	require.NoError(t, os.Chmod(dir, 0))
	restore = func() { _ = os.Chmod(dir, 0o755) }
	t.Cleanup(restore)
	return restore
}

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads any path")
	}
}

// TestKeepWork_AnUnreadableDirectory: git passes over what it can't read and
// exits 0, so a status that prints nothing must not let the tree go, and a
// snapshot of another change must not pass for whole.
func TestKeepWork_AnUnreadableDirectory(t *testing.T) {
	skipAsRoot(t)
	for name, change := range map[string]bool{"alone": false, "beside a change": true} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			writeFile(t, f.wt, "secret/w", "work\n")
			require.NotEmpty(t, f.status(), "there is work in it")
			if change {
				writeFile(t, f.wt, "README.md", "edited\n")
			}
			untouched := f.requireUntouched()
			restore := makeUnreadable(t, filepath.Join(f.wt, "secret"))
			require.NotContains(t, f.status(), "secret", "git's output doesn't show it")

			got := f.g.KeepWork(keepNow)

			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, "secret/")
			restore()
			untouched()
		})
	}

	// Asked of isDirty alone: KeepWork would leave this tree anyway, since it
	// can't look for a repository in a tracked directory it can't enter.
	t.Run("with an edited tracked file", func(t *testing.T) {
		f := newKeepFixture(t)
		writeFile(t, f.wt, "d/f", "one\n")
		f.commit("one")
		writeFile(t, f.wt, "d/f", "edited\n")
		makeUnreadable(t, filepath.Join(f.wt, "d"))
		require.Empty(t, f.status(), "git's output doesn't show it")

		_, err := f.g.newKeeper(keepNow).isDirty(f.wt)
		assert.ErrorContains(t, err, "d/")
	})

	t.Run("beside a file of its untracked parent", func(t *testing.T) {
		f := newKeepFixture(t)
		writeFile(t, f.wt, "new/a", "a\n")
		writeFile(t, f.wt, "new/secret/w", "work\n")
		makeUnreadable(t, filepath.Join(f.wt, "new", "secret"))

		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "new/secret")
	})

	t.Run("only once the snapshot is made", func(t *testing.T) {
		f := newKeepFixture(t)
		writeFile(t, f.wt, "secret/w", "work\n")
		adds := 0
		runner := hookRunner{before: func(c *exec.Cmd) error {
			if slices.Contains(c.Args, "add") {
				if adds++; adds == 1 {
					makeUnreadable(t, filepath.Join(f.wt, "secret"))
				}
			}
			return nil
		}}

		got := f.tree(runner).KeepWork(keepNow)
		require.NotZero(t, adds)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "secret")
	})

	t.Run("in a nested repository", func(t *testing.T) {
		f := newKeepFixture(t)
		sub := filepath.Join(f.wt, "sub")
		clone(t, upstream(t), sub)
		writeFile(t, sub, "secret/w", "work\n")
		makeUnreadable(t, filepath.Join(sub, "secret"))
		require.Empty(t, gitOut(t, sub, "status", "--porcelain"))

		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "secret")
	})

	t.Run("an ignored one", func(t *testing.T) {
		f := newKeepFixture(t)
		writeFile(t, f.wt, "node_modules/w", "ignored\n")
		makeUnreadable(t, filepath.Join(f.wt, "node_modules"))
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow), "ignored files are not kept, read or not")

		writeFile(t, f.wt, "README.md", "edited\n")
		f.requireSnapshot(f.g.KeepWork(keepNow))
	})
}

// TestKeepWork_AttributeLinesGitCannotUse: git warns of them at every status,
// and they hide no file.
func TestKeepWork_AttributeLinesGitCannotUse(t *testing.T) {
	f := newKeepFixture(t)
	writeFile(t, f.wt, ".gitattributes", "!x text\n*.c =bad\n*.d q@\n")
	writeFile(t, f.wt, "d/.gitattributes", "[attr]foo text\n")
	writeFile(t, f.wt, "d/f", "new\n")

	f.requireSnapshot(f.g.KeepWork(keepNow))
	out, err := exec.Command("git", "-C", f.wt, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
	require.NoError(t, err)
	assert.Contains(t, string(out), "not a valid attribute name", "git warns")
}

// untrackedCaches are the ways a checkout gets an untracked cache: by either
// setting, or by an index that has one of its own.
var untrackedCaches = map[string][]string{
	"core.untrackedCache": {"config", "core.untrackedCache", "true"},
	"feature.manyFiles":   {"config", "feature.manyFiles", "true"},
	"the index's own":     {"update-index", "--force-untracked-cache"},
}

// warmUntrackedCache has git cache that it saw nothing in dirs, as the
// statuses an agent runs do. Git trusts the cache for a directory older than
// the index, so dirs, which must not be able to be read, are dated back.
func warmUntrackedCache(t *testing.T, wt string, dirs ...string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	for _, dir := range dirs {
		require.NoError(t, os.Chtimes(dir, old, old))
	}
	gitOut(t, wt, "status")
	gitOut(t, wt, "status")
	cmd := exec.Command("git", append([]string{"-C", wt}, dirtyStatus...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err)
	require.Empty(t, string(out), "git says nothing of the directory any more")
}

// TestKeepWork_AnUnreadableDirectoryInTheUntrackedCache: git warns of a
// directory it can't list once, and then answers from its cache.
func TestKeepWork_AnUnreadableDirectoryInTheUntrackedCache(t *testing.T) {
	skipAsRoot(t)
	for name, enable := range untrackedCaches {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			runGit(t, f.wt, enable...)
			writeFile(t, f.wt, "secret/w", "work\n")
			makeUnreadable(t, filepath.Join(f.wt, "secret"))
			warmUntrackedCache(t, f.wt, f.wt, filepath.Join(f.wt, "secret"))

			got := f.g.KeepWork(keepNow)
			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, "secret/")
		})
	}

	t.Run("of a nested repository", func(t *testing.T) {
		f := newKeepFixture(t)
		sub := filepath.Join(f.wt, "sub")
		clone(t, upstream(t), sub)
		runGit(t, sub, "config", "core.untrackedCache", "true")
		writeFile(t, sub, "secret/w", "work\n")
		makeUnreadable(t, filepath.Join(sub, "secret"))
		warmUntrackedCache(t, sub, sub, filepath.Join(sub, "secret"))

		got := f.g.KeepWork(keepNow)
		f.requireLeft(got)
		assert.ErrorContains(t, got.Left, "secret/")
	})
}

// TestKeepWork_AFileSystemMonitor: a monitor that is wrong hides no edit, and
// one that writes to stderr doesn't keep a tree whose work can be kept.
func TestKeepWork_AFileSystemMonitor(t *testing.T) {
	f := newKeepFixture(t)
	hook := filepath.Join(t.TempDir(), "monitor")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho noise >&2\nprintf 'tok\\0'\n"), 0o755))
	runGit(t, f.repo, "config", "core.fsmonitor", hook)
	runGit(t, f.wt, "update-index", "--fsmonitor")
	gitOut(t, f.wt, "status")
	gitOut(t, f.wt, "status")
	writeFile(t, f.wt, "README.md", "edited\n")
	require.Empty(t, f.status(), "the monitor hides the edit")

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "edited", gitOut(t, f.repo, "show", ref+":README.md"))
}

// TestKeepWork_ALineEndingNotice: git warns of each file it converts, which
// is no file it didn't read.
func TestKeepWork_ALineEndingNotice(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "core.autocrlf", "input")
	writeFile(t, f.wt, "new.txt", "a\r\n")
	add := exec.Command("git", "-C", f.wt, "add", "new.txt")
	add.Env = append(os.Environ(), "LC_ALL=C", "GIT_INDEX_FILE="+filepath.Join(t.TempDir(), "index"))
	out, err := add.CombinedOutput()
	require.NoError(t, err)
	require.Contains(t, string(out), "CRLF will be replaced by LF", "git warns")

	f.requireSnapshot(f.g.KeepWork(keepNow))
}

// TestKeepWork_ALineEndingGitRefuses: core.safecrlf=true makes an add of a
// file whose line endings git converts fail, and the kill's add with it.
func TestKeepWork_ALineEndingGitRefuses(t *testing.T) {
	f := newKeepFixture(t)
	runGit(t, f.repo, "config", "core.autocrlf", "input")
	runGit(t, f.repo, "config", "core.safecrlf", "true")
	writeFile(t, f.wt, "new.txt", "a\r\n")
	add := exec.Command("git", "-C", f.wt, "add", "new.txt")
	add.Env = append(os.Environ(), "LC_ALL=C", "GIT_INDEX_FILE="+filepath.Join(t.TempDir(), "index"))
	out, err := add.CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(out), "CRLF would be replaced by LF")

	ref := f.requireSnapshot(f.g.KeepWork(keepNow))
	assert.Equal(t, "a", gitOut(t, f.repo, "show", ref+":new.txt"))
}
