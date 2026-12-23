package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oldGitList is a git older than 2.36, whose `worktree list` has no -z.
func oldGitList() hookRunner {
	return hookRunner{before: func(c *exec.Cmd) error {
		if slices.Contains(c.Args, "worktree") && slices.Contains(c.Args, "list") && slices.Contains(c.Args, "-z") {
			return errors.New("error: unknown switch `z'")
		}
		return nil
	}}
}

// TestKeepWork_AGitWithoutWorktreeListZ: on git before 2.36 every kill left
// its worktree, since the list of worktrees was asked for with -z.
func TestKeepWork_AGitWithoutWorktreeListZ(t *testing.T) {
	t.Run("a clean tree", func(t *testing.T) {
		f := newKeepFixture(t)
		assert.Equal(t, Kept{}, f.tree(oldGitList()).KeepWork(keepNow))
	})

	t.Run("a tree that is gone, with its HEAD only in the list", func(t *testing.T) {
		f := newKeepFixture(t)
		runGit(t, f.wt, "checkout", "-q", "--detach")
		head := f.commit("one")
		require.NoError(t, os.RemoveAll(f.wt))
		f.requireKept(f.tree(oldGitList()).KeepWork(keepNow), KeptRef{killedDevX, head, KeptCommits})
	})
}

// TestKeepWork_AWorktreePathGitCannotList: git writes a path into the list as
// it is, so one with a line break can't be told for certain, and it may lie
// inside the tree. Every other path can.
func TestKeepWork_AWorktreePathGitCannotList(t *testing.T) {
	for name, tc := range map[string]struct {
		dir  string
		left bool
	}{
		"a space":                       {"a b", false},
		"a space at its end":            {"a ", false},
		"quotes and a backslash":        {`a"b'\n`, false},
		"other letters":                 {"ä 日本", false},
		"a line break":                  {"a\nb", true},
		"a line break at its end":       {"a\n", true},
		"an empty line":                 {"a\n\nb", true},
		"a line that reads as a branch": {"a\nbranch refs/heads/main", true},
		"a line that reads as a HEAD":   {"a\nHEAD " + strings.Repeat("a", 40), true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeepFixture(t)
			nested := filepath.Join(f.wt, "node_modules", tc.dir)
			runGit(t, f.wt, "worktree", "add", "-q", "--detach", nested)
			commitFile(t, nested, "n.txt", "n\n")
			require.Empty(t, f.status())

			got := f.g.KeepWork(keepNow)

			// Its commit is on no branch, so the tree stays either way. Only
			// the reason tells whether git's list was understood.
			f.requireLeft(got)
			if tc.left {
				assert.ErrorContains(t, got.Left, "can't be read for certain")
				return
			}
			assert.ErrorContains(t, got.Left, "node_modules/"+tc.dir+" is another worktree of this repository on a commit nothing else holds")
		})
	}
}

func TestParseWorktreeList(t *testing.T) {
	sha, none := strings.Repeat("a1", 20), strings.Repeat("0", 40)
	for name, tc := range map[string]struct {
		out  string
		want []worktreeEntry
	}{
		"nothing": {"", nil},
		"each kind": {
			"worktree /m\nHEAD " + sha + "\nbranch refs/heads/main\n\n" +
				"worktree /d\nHEAD " + sha + "\ndetached\n\n" +
				"worktree /g\nHEAD " + sha + "\ndetached\nprunable gitdir file points to non-existent location\n\n" +
				"worktree /l\nHEAD " + sha + "\nbranch refs/heads/l\nlocked\n\n" +
				"worktree /unborn\nHEAD " + none + "\nbranch refs/heads/u\n\n" +
				"worktree /broken\nHEAD " + none + "\n\n",
			[]worktreeEntry{
				{path: "/m", head: sha, branch: "refs/heads/main"},
				{path: "/d", head: sha, detached: true},
				{path: "/g", head: sha, detached: true, prunable: true},
				{path: "/l", head: sha, branch: "refs/heads/l"},
				{path: "/unborn", branch: "refs/heads/u"},
				{path: "/broken", unread: true},
			},
		},
		"a bare repository": {
			"worktree /r.git\nbare\n\nworktree /m\nHEAD " + sha + "\ndetached\n\n",
			[]worktreeEntry{{path: "/r.git", unread: true}, {path: "/m", head: sha, detached: true}},
		},
		"a line only a newer git writes": {
			"worktree /m\nHEAD " + sha + "\nbranch refs/heads/main\nsparse cone\n\n",
			[]worktreeEntry{{path: "/m", head: sha, branch: "refs/heads/main"}},
		},
		"a path with a line break": {
			"worktree /a\nb\nHEAD " + sha + "\ndetached\n\n",
			[]worktreeEntry{{path: "/a", head: sha, detached: true, garbled: true}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseWorktreeList(tc.out))
		})
	}
}
