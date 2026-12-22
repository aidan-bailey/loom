package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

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
	untracked := func(f *keepFixture) string {
		writeFile(f.t, f.wt, "secret/w", "work\n")
		return "secret"
	}
	tracked := func(f *keepFixture) string {
		writeFile(f.t, f.wt, "d/f", "edited\n")
		return "d"
	}
	for name, tc := range map[string]struct {
		hide   func(f *keepFixture) string
		change bool
	}{
		"an untracked one":                        {untracked, false},
		"an untracked one, beside a change":       {untracked, true},
		"an edited tracked file":                  {tracked, false},
		"an edited tracked file, beside a change": {tracked, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			writeFile(t, f.wt, "d/f", "one\n")
			runGit(t, f.wt, "add", "d/f")
			runGit(t, f.wt, "commit", "-q", "-m", "d/f")
			dir := tc.hide(f)
			require.NotEmpty(t, f.status(), "there is work in it")
			if tc.change {
				writeFile(t, f.wt, "README.md", "edited\n")
			}
			untouched := f.requireUntouched()
			restore := makeUnreadable(t, filepath.Join(f.wt, dir))
			require.NotContains(t, f.status(), dir+"/", "git's output doesn't show it")

			got := f.g.KeepWork(keepNow)

			f.requireLeft(got)
			assert.ErrorContains(t, got.Left, dir+"/")
			restore()
			untouched()
		})
	}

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
