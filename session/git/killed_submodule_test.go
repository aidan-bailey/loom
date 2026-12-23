package git

import (
	"os"
	"path/filepath"
	"strings"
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
func shallowFixture(t *testing.T) (f *keepFixture, lib string, commits []string) {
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
	return f, lib, commits
}

func requireOnNoRemote(t *testing.T, dir string) {
	t.Helper()
	require.NotEmpty(t, gitOut(t, dir, "rev-list", "-1", "HEAD", "--not", "--remotes", "--tags"), "no ref of its own holds its commit")
}

const unpushedLib = "lib is a repository with commits that are on no remote branch or tag of its own"

// TestKeepWork_AShallowSubmodule: git clones one as its remote branch's tip
// alone, and then fetches the commit the repository records by itself. No ref
// holds that one, so every kill of a session that had only checked it out
// left the tree.
func TestKeepWork_AShallowSubmodule(t *testing.T) {
	t.Run("untouched", func(t *testing.T) {
		f, _, _ := shallowFixture(t)
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))

		writeFile(t, f.wt, "README.md", "edited\n")
		f.requireSnapshot(f.g.KeepWork(keepNow))
	})

	t.Run("updated to a newer commit", func(t *testing.T) {
		f, lib, commits := shallowFixture(t)
		runGit(t, filepath.Join(f.repo, "lib"), "checkout", "-q", commits[2])
		runGit(t, f.repo, "commit", "-qam", "a newer submodule")
		runGit(t, f.wt, "merge", "-q", "--ff-only", "main")
		updateSubmodules(t, f.wt)
		require.Equal(t, commits[2], revParse(t, lib, "HEAD"))
		requireOnNoRemote(t, lib)
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})

	t.Run("at a commit before the one fetched last", func(t *testing.T) {
		f, lib, commits := shallowFixture(t)
		runGit(t, lib, "fetch", "-q", "origin", commits[2])
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})

	t.Run("removed by the session", func(t *testing.T) {
		f, lib, _ := shallowFixture(t)
		gitDir := gitOut(t, lib, "rev-parse", "--absolute-git-dir")
		runGit(t, f.wt, "rm", "-qf", "lib")
		f.commit("two")
		f.hold()
		require.DirExists(t, gitDir)
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})

	t.Run("in another worktree inside the session's", func(t *testing.T) {
		f, _, _ := shallowFixture(t)
		nested := filepath.Join(f.wt, ".claude", "worktrees", "n")
		runGit(t, f.wt, "worktree", "add", "-q", "-b", "n", nested)
		updateSubmodules(t, nested)
		requireOnNoRemote(t, filepath.Join(nested, "lib"))
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))

		identify(t, filepath.Join(nested, "lib"))
		commitFile(t, filepath.Join(nested, "lib"), "own.txt", "own\n")
		f.requireLeft(f.g.KeepWork(keepNow))
	})

	// Each leaves the submodule clean, with a commit nothing says a remote
	// has. linked is a worktree of the submodule with a commit of its own, on
	// the branch fix.
	for name, work := range map[string]func(t *testing.T, lib, linked string){
		"a commit on top": func(t *testing.T, lib, _ string) {
			commitFile(t, lib, "top.txt", "top\n")
		},
		"a branch beside it": func(t *testing.T, lib, _ string) {
			runGit(t, lib, "checkout", "-q", "-b", "wip")
			commitFile(t, lib, "top.txt", "top\n")
			runGit(t, lib, "checkout", "-q", "--detach", "HEAD~1")
		},
		"a linked worktree's commit": func(*testing.T, string, string) {},
		"a linked worktree's commit merged": func(t *testing.T, lib, _ string) {
			runGit(t, lib, "merge", "-q", "fix")
		},
		"a commit merged from a linked worktree that is gone": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "merge", "-q", "fix")
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "branch", "-qD", "fix")
		},
		"a commit no log shows being made": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "checkout", "-q", "--detach", "fix")
			runGit(t, lib, "branch", "-qD", "fix")
		},
		"a commit fetched from the submodule itself": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "merge", "-q", "fix")
			runGit(t, lib, "fetch", "-q", "--append", ".", "HEAD")
		},
		"a commit fetched from a path": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "fetch", "-q", "--append", linked, "fix")
			runGit(t, lib, "merge", "-q", "fix")
		},
		"a later fetch": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "branch", "-qD", "fix")
			runGit(t, lib, "fetch", "-q", "origin", "main")
		},
		"no FETCH_HEAD": func(t *testing.T, lib, linked string) {
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "branch", "-qD", "fix")
			require.NoError(t, os.Remove(filepath.Join(gitOut(t, lib, "rev-parse", "--absolute-git-dir"), "FETCH_HEAD")))
		},
	} {
		t.Run("with "+name, func(t *testing.T) {
			f, lib, _ := shallowFixture(t)
			linked := filepath.Join(t.TempDir(), "linked")
			runGit(t, lib, "worktree", "add", "-q", "-b", "fix", linked)
			commitFile(t, linked, "own.txt", "own\n")
			work(t, lib, linked)
			f.commit("two")
			f.hold() // a pushed record of the commit is no push of it
			require.Empty(t, f.status())

			got := f.g.KeepWork(keepNow)

			f.requireLeft(got)
			assert.EqualError(t, got.Left, unpushedLib)
		})
	}

	t.Run("with a stash", func(t *testing.T) {
		f, lib, _ := shallowFixture(t)
		writeFile(t, lib, "one", "edited\n")
		runGit(t, lib, "stash", "-q")
		f.requireLeft(f.g.KeepWork(keepNow))
		runGit(t, lib, "stash", "drop", "-q")
		assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))
	})
}

// TestKeepWork_AWholeSubmodule: its remote branches hold what it was cloned
// with, so its FETCH_HEAD matters only for a commit they don't.
func TestKeepWork_AWholeSubmodule(t *testing.T) {
	f := newKeepFixture(t)
	up, _ := history(t)
	runGit(t, f.wt, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "--name", "lib", "file://"+up, "lib")
	f.commit("one")
	f.hold()
	lib := filepath.Join(f.wt, "lib")
	identify(t, lib)
	// A prune can delete what an old fetch got.
	writeFile(t, gitOut(t, lib, "rev-parse", "--absolute-git-dir"), "FETCH_HEAD",
		strings.Repeat("a1", 20)+"\t\tbranch 'gone' of "+strings.TrimSuffix("file://"+up, ".git")+"\n")
	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))

	commitFile(t, lib, "own.txt", "own\n")
	runGit(t, lib, "fetch", "-q", "origin")
	f.commit("two")
	f.hold()
	require.Empty(t, f.status())
	got := f.g.KeepWork(keepNow)
	f.requireLeft(got)
	assert.EqualError(t, got.Left, unpushedLib)
}

// TestKeepWork_AShallowSubmoduleInASubmodule: each is judged by its own
// FETCH_HEAD.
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

	assert.Equal(t, Kept{}, f.g.KeepWork(keepNow))

	identify(t, filepath.Join(lib, "lib"))
	runGit(t, filepath.Join(lib, "lib"), "checkout", "-q", "-b", "wip")
	commitFile(t, filepath.Join(lib, "lib"), "own.txt", "own\n")
	runGit(t, filepath.Join(lib, "lib"), "checkout", "-q", "--detach", "HEAD~1")
	require.Empty(t, f.status())
	got := f.g.KeepWork(keepNow)
	f.requireLeft(got)
	assert.EqualError(t, got.Left, "lib/"+unpushedLib)
}

// TestFetched_CountsOnlyWhatARemoteGave: the lines are as git 2.55 wrote them
// for these URLs, and the ones it can't have written count for nothing.
func TestFetched_CountsOnlyWhatARemoteGave(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	for name, tc := range map[string]struct {
		url, line string
		counts    bool
	}{
		"a commit by its SHA":           {"https://h/o/r.git", sha + "\t\t'" + sha + "' of https://h/o/r", true},
		"a branch":                      {"https://h/o/r", sha + "\tnot-for-merge\tbranch 'main' of https://h/o/r", true},
		"a tag":                         {"https://h/o/r", sha + "\t\ttag 'v1' of https://h/o/r", true},
		"the remote's HEAD":             {"https://h/o/r", sha + "\t\thttps://h/o/r", true},
		"a slash at the end":            {"https://h/o/r.git/", sha + "\t\thttps://h/o/r", true},
		"a repository's .git":           {"file:///o/r/.git", sha + "\t\tfile:///o/r/", true},
		"a user and a password":         {"https://me:pw@h/o/r.git", sha + "\t\thttps://h/o/r", true},
		"a password with an @":          {"ssh://me:p@w@h/o/r.git", sha + "\t\tssh://w@h/o/r", true},
		"an scp-like address":           {"git@h:o/r.git", sha + "\t\tbranch 'main' of h:o/r", true},
		"a path with \" of \" in it":    {"/o of r.git", sha + "\t\tbranch 'main' of /o of r", true},
		"a URL with its host shortened": {"x:o/r", sha + "\t\thttps://h/o/r", true},
		"a path with an @":              {"/a@b/r", sha + "\t\t/a@b/r", true},

		"the repository itself":       {"https://h/o/r", sha + "\t\t.", false},
		"another repository":          {"https://h/o/r", sha + "\t\tbranch 'main' of ../r", false},
		"another host":                {"https://h/o/r", sha + "\t\thttps://g/o/r", false},
		"a path that ends in the URL": {"https://h/o/r", sha + "\t\t./x of https://h/o/r", false},
		"where the remote is pushed":  {"https://h/o/r", sha + "\t\thttps://push/o/r", false},
		"no whole SHA":                {"https://h/o/r", "a1a1a1\t\thttps://h/o/r", false},
		"no third field":              {"https://h/o/r", sha + "\thttps://h/o/r", false},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t, "main")
			runGit(t, repo, "remote", "add", "origin", tc.url)
			runGit(t, repo, "config", "remote.origin.pushurl", "https://push/o/r")
			runGit(t, repo, "config", "remote.origin.promisor", "true")
			runGit(t, repo, "config", "remote.origin.partialclonefilter", "blob:none") // git remote -v shows it
			runGit(t, repo, "config", "url.https://h/.insteadOf", "x:")
			gitDir := filepath.Join(repo, ".git")
			writeFile(t, gitDir, "FETCH_HEAD", tc.line+"\n")
			g := NewGitWorktreeFromStorage(repo, repo, "x", "main", "", true, t.TempDir())

			got := (&nestedCheck{k: g.newKeeper(keepNow)}).fetched(gitDir)

			if tc.counts {
				assert.Equal(t, []string{sha}, got)
			} else {
				assert.Empty(t, got)
			}
		})
	}
}
