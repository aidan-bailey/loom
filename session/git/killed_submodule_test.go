package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// history is a bare repository with a main of four commits, oldest first.
func history(t *testing.T) (up string, commits []string) {
	t.Helper()
	src := newRepo(t, "main")
	commits = []string{revParse(t, src, "HEAD")}
	for _, name := range []string{"one", "two", "three"} {
		commitFile(t, src, name, name+"\n")
		commits = append(commits, revParse(t, src, "HEAD"))
	}
	return bareClone(t, src), commits
}

func bareClone(t *testing.T, src string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "up.git")
	runGit(t, src, "clone", "-q", "--bare", src, bare)
	return bare
}

// addShallow commits, in the checkout at dir, a submodule at lib that git is
// told to clone shallow, recorded at sha of up.
func addShallow(t *testing.T, dir, up, sha string) {
	t.Helper()
	// A plain path would be cloned whole.
	runGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "--name", "lib", "file://"+up, "lib")
	runGit(t, dir, "config", "-f", ".gitmodules", "submodule.lib.shallow", "true")
	runGit(t, filepath.Join(dir, "lib"), "checkout", "-q", sha)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "a submodule")
}

// updateSubmodules checks out what the checkout at dir records of them.
func updateSubmodules(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init", "--recursive")
}

// shallowFixture is a session cut from a main that records a shallow
// submodule at a commit its remote's main has moved past. The session has
// checked it out, and nothing more.
func shallowFixture(t *testing.T) (f *keepFixture, lib, base string, commits []string) {
	t.Helper()
	f = newKeepFixture(t)
	up, commits := history(t)
	addShallow(t, f.repo, up, commits[1])
	runGit(t, f.wt, "merge", "-q", "--ff-only", "main")
	updateSubmodules(t, f.wt)
	lib = filepath.Join(f.wt, "lib")
	identify(t, lib)
	require.Equal(t, commits[1], revParse(t, lib, "HEAD"))
	requireOnNoRemote(t, lib)
	require.Empty(t, f.status())
	return f, lib, revParse(t, f.wt, "HEAD"), commits
}

func requireOnNoRemote(t *testing.T, dir string) {
	t.Helper()
	require.NotEmpty(t, gitOut(t, dir, "rev-list", "-1", "HEAD", "--not", "--remotes", "--tags"), "no ref of its own holds its commit")
}

// from is the session's worktree as its record restores it, cut from base.
func (f *keepFixture) from(base string) *GitWorktree {
	return NewGitWorktreeFromStorage(f.repo, f.wt, "x", f.branch, base, false, f.cfg)
}

// publish has origin hold ref's commit as its branch name.
func (f *keepFixture) publish(name, ref string) {
	f.t.Helper()
	runGit(f.t, f.repo, "update-ref", "refs/remotes/origin/"+name, ref)
}

const unpushedLib = "lib is a repository with commits that are on no remote branch or tag of its own"

// TestKeepWork_AShallowSubmodule: git clones one as its remote branch's tip
// alone, and then fetches the commit the repository records by itself. No ref
// holds that one, so every kill of a session that had only checked it out
// left the tree.
func TestKeepWork_AShallowSubmodule(t *testing.T) {
	requireLib := func(f *keepFixture, got Kept) {
		f.t.Helper()
		f.requireLeft(got)
		assert.EqualError(f.t, got.Left, unpushedLib)
	}

	t.Run("at the commit the session's base records", func(t *testing.T) {
		f, _, base, _ := shallowFixture(t)
		assert.Equal(t, Kept{}, f.from(base).KeepWork(keepNow))
		requireLib(f, f.from("").KeepWork(keepNow)) // nothing says whose the commit is
		requireLib(f, f.from("1234567890123456789012345678901234567890").KeepWork(keepNow))
	})

	t.Run("at the commit a pushed base records", func(t *testing.T) {
		f, _, base, _ := shallowFixture(t)
		f.publish("main", base)
		assert.Equal(t, Kept{}, f.from("").KeepWork(keepNow))
	})

	t.Run("at the commit of a newer base the session merged", func(t *testing.T) {
		f, lib, base, commits := shallowFixture(t)
		f.publish("main", base)
		f.commit("own")
		t.Setenv("GIT_COMMITTER_DATE", "2035-01-01T00:00:00Z") // newer by more than the test runs
		runGit(t, filepath.Join(f.repo, "lib"), "checkout", "-q", commits[2])
		runGit(t, f.repo, "commit", "-qam", "a newer submodule")
		f.publish("main", "main")
		runGit(t, f.wt, "merge", "-q", "--no-edit", "main")
		updateSubmodules(t, f.wt)
		require.Equal(t, commits[2], revParse(t, lib, "HEAD"))
		requireOnNoRemote(t, lib)
		require.Empty(t, f.status())

		got := f.from(base).KeepWork(keepNow)

		f.requireKept(got, KeptRef{killedDevX, revParse(t, f.wt, "HEAD"), KeptCommits})
	})

	t.Run("with a local commit on top", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		commitFile(t, lib, "own.txt", "own\n")
		requireLib(f, f.from(base).KeepWork(keepNow))
	})

	t.Run("with a local branch beside it", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		runGit(t, lib, "checkout", "-q", "-b", "wip")
		commitFile(t, lib, "own.txt", "own\n")
		runGit(t, lib, "checkout", "-q", "--detach", "HEAD~1")
		require.Empty(t, f.status())
		requireLib(f, f.from(base).KeepWork(keepNow))
	})

	// Neither says that anyone else has the submodule's commit: a push of the
	// repository around it takes no submodule along, and a session recovered
	// from its worktree has its own HEAD for a base.
	t.Run("with a local commit the session pushed the record of", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		commitFile(t, lib, "own.txt", "own\n")
		f.commit("two")
		f.publish("dev/x", "dev/x")
		require.Empty(t, f.status())
		requireLib(f, f.from(base).KeepWork(keepNow))
		requireLib(f, f.from(revParse(t, f.wt, "HEAD")).KeepWork(keepNow))

	})

	// Each brings a commit made here to the submodule's HEAD without HEAD's
	// log showing that it was made, and pushes the record of it.
	for name, bring := range map[string]func(t *testing.T, lib, linked string){
		"merged from a linked worktree": func(t *testing.T, lib, _ string) {
			runGit(t, lib, "merge", "-q", "fix")
		},
		"merged from a linked worktree that is gone": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "merge", "-q", "fix")
			runGit(t, lib, "worktree", "remove", linked)
		},
		"checked out from a linked worktree that is gone": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "checkout", "-q", "--detach", "fix")
		},
		"reset to a commit no command logged": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "branch", "-qD", "fix")
			runGit(t, lib, "reset", "-q", "--hard", gitOut(t, lib, "commit-tree", "-p", "HEAD", "-m", "own", "HEAD^{tree}"))
		},
	} {
		t.Run("with a local commit "+name, func(t *testing.T) {
			f, lib, base, _ := shallowFixture(t)
			linked := filepath.Join(t.TempDir(), "linked")
			runGit(t, lib, "worktree", "add", "-q", "-b", "fix", linked)
			commitFile(t, linked, "own.txt", "own\n")
			bring(t, lib, linked)
			f.commit("two")
			f.publish("dev/x", "dev/x")
			require.Empty(t, f.status())
			requireLib(f, f.from(base).KeepWork(keepNow))
		})
	}

	t.Run("with a linked worktree of its own", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		runGit(t, lib, "worktree", "add", "-q", "--detach", filepath.Join(t.TempDir(), "linked"))
		requireLib(f, f.from(base).KeepWork(keepNow))
	})

	t.Run("after a stash that is gone", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		writeFile(t, lib, "one", "edited\n")
		runGit(t, lib, "stash", "-q")
		requireLib(f, f.from(base).KeepWork(keepNow))
		runGit(t, lib, "stash", "drop", "-q")
		assert.Equal(t, Kept{}, f.from(base).KeepWork(keepNow))
	})

	// The base records a commit that is there but was never checked out.
	t.Run("before the commit the base records", func(t *testing.T) {
		f, lib, _, commits := shallowFixture(t)
		runGit(t, lib, "fetch", "-q", "origin", commits[2])
		runGit(t, f.wt, "update-index", "--cacheinfo", "160000,"+commits[2]+",lib")
		runGit(t, f.wt, "commit", "-qm", "newer")
		base := revParse(t, f.wt, "HEAD")
		runGit(t, f.wt, "commit", "-qam", "back")
		require.Equal(t, commits[1], revParse(t, f.wt, "HEAD:lib"))
		require.Empty(t, f.status())
		requireLib(f, f.from(base).KeepWork(keepNow))
	})

	// A whole clone has what its remote branches have: any other commit in it
	// was made here, or fetched by hand.
	t.Run("in a whole clone", func(t *testing.T) {
		f := newKeepFixture(t)
		up, _ := history(t)
		runGit(t, f.wt, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "--name", "lib", "file://"+up, "lib")
		lib := filepath.Join(f.wt, "lib")
		identify(t, lib)
		runGit(t, lib, "checkout", "-q", gitOut(t, lib, "commit-tree", "-p", "HEAD", "-m", "own", "HEAD^{tree}"))
		runGit(t, f.wt, "add", ".")
		f.commit("one")
		require.Empty(t, f.status())
		requireLib(f, f.from(revParse(t, f.wt, "HEAD")).KeepWork(keepNow))
	})

	t.Run("with no log of how it got there", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		require.NoError(t, os.RemoveAll(filepath.Join(gitOut(t, lib, "rev-parse", "--absolute-git-dir"), "logs")))
		requireLib(f, f.from(base).KeepWork(keepNow))
	})

	t.Run("removed by the session", func(t *testing.T) {
		f, lib, base, _ := shallowFixture(t)
		gitDir := gitOut(t, lib, "rev-parse", "--absolute-git-dir")
		runGit(t, f.wt, "rm", "-qf", "lib")
		f.commit("two")
		f.hold()
		require.DirExists(t, gitDir)
		assert.Equal(t, Kept{}, f.from(base).KeepWork(keepNow))
	})

	t.Run("in another worktree inside the session's", func(t *testing.T) {
		f, _, base, _ := shallowFixture(t)
		nested := filepath.Join(f.wt, ".claude", "worktrees", "n")
		runGit(t, f.wt, "worktree", "add", "-q", "-b", "n", nested)
		updateSubmodules(t, nested)
		requireOnNoRemote(t, filepath.Join(nested, "lib"))
		assert.Equal(t, Kept{}, f.from(base).KeepWork(keepNow))

		identify(t, filepath.Join(nested, "lib"))
		commitFile(t, filepath.Join(nested, "lib"), "own.txt", "own\n")
		f.requireLeft(f.from(base).KeepWork(keepNow))
	})
}

// TestKeepWork_AShallowSubmoduleInASubmodule: the one inside is judged by
// what the submodule around it records.
func TestKeepWork_AShallowSubmoduleInASubmodule(t *testing.T) {
	f := newKeepFixture(t)
	inner, commits := history(t)
	src := newRepo(t, "main")
	addShallow(t, src, inner, commits[1])
	recorded := revParse(t, src, "HEAD")
	commitFile(t, src, "later", "later\n")
	addShallow(t, f.repo, bareClone(t, src), recorded)
	runGit(t, f.wt, "merge", "-q", "--ff-only", "main")
	updateSubmodules(t, f.wt)
	lib := filepath.Join(f.wt, "lib")
	requireOnNoRemote(t, lib)
	requireOnNoRemote(t, filepath.Join(lib, "lib"))
	g := f.from(revParse(t, f.wt, "HEAD"))

	assert.Equal(t, Kept{}, g.KeepWork(keepNow))

	identify(t, filepath.Join(lib, "lib"))
	runGit(t, filepath.Join(lib, "lib"), "checkout", "-q", "-b", "wip")
	commitFile(t, filepath.Join(lib, "lib"), "own.txt", "own\n")
	runGit(t, filepath.Join(lib, "lib"), "checkout", "-q", "--detach", "HEAD~1")
	require.Empty(t, f.status())
	got := g.KeepWork(keepNow)
	f.requireLeft(got)
	assert.EqualError(t, got.Left, "lib/"+unpushedLib)
}
