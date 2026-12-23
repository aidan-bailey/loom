package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const unpushedLib = "lib is a repository with commits that are on no remote branch or tag of its own"

// submoduleFixture is a session that checked out a submodule, lib, and did
// nothing more there. Its remote has a main of three commits, and a tag, v1,
// on a commit that is on no branch. The submodule is recorded at the commit
// at names; shallow has git clone it without its history.
func submoduleFixture(t *testing.T, at string, shallow bool) (f *keepFixture, lib string) {
	t.Helper()
	src := newRepo(t, "main")
	commitFile(t, src, "one", "one\n")
	runGit(t, src, "checkout", "-q", "--detach")
	commitFile(t, src, "tagged", "tagged\n")
	runGit(t, src, "tag", "v1")
	runGit(t, src, "checkout", "-q", "main")
	commitFile(t, src, "two", "two\n")
	up := filepath.Join(t.TempDir(), "up.git")
	runGit(t, src, "clone", "-q", "--bare", src, up)

	f = newKeepFixture(t)
	// As a plain path, it would be cloned whole.
	runGit(t, f.repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "--name", "lib", "file://"+up, "lib")
	if shallow {
		runGit(t, f.repo, "config", "-f", ".gitmodules", "submodule.lib.shallow", "true")
	}
	runGit(t, filepath.Join(f.repo, "lib"), "checkout", "-q", "--detach", revParse(t, src, at))
	runGit(t, f.repo, "add", ".")
	runGit(t, f.repo, "commit", "-qm", "a submodule")
	runGit(t, f.wt, "merge", "-q", "--ff-only", "main")
	updateSubmodules(t, f.wt)
	lib = filepath.Join(f.wt, "lib")
	identify(t, lib)
	require.Equal(t, revParse(t, src, at), revParse(t, lib, "HEAD"))
	require.Equal(t, map[bool]string{true: "true", false: "false"}[shallow], gitOut(t, lib, "rev-parse", "--is-shallow-repository"))
	require.Empty(t, f.status())
	return f, lib
}

// updateSubmodules checks out what the checkout at dir records of them.
func updateSubmodules(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init")
}

// TestKeepWork_AnUntouchedSubmodule: only a remote branch or tag of its own
// says that its commit is safe elsewhere.
func TestKeepWork_AnUntouchedSubmodule(t *testing.T) {
	for name, tc := range map[string]struct {
		at      string
		shallow bool
		left    bool
	}{
		"on a remote branch":                  {at: "main~1"},
		"on a tag alone":                      {at: "v1"},
		"shallow, at its remote branch's tip": {at: "main", shallow: true},
		// Deliberate, though the remote has the commit: git fetched it by its
		// SHA, which leaves no ref, and nothing else here tells it from a
		// commit made in the submodule. A kept worktree costs less than that.
		"shallow, at an older commit": {at: "main~1", shallow: true, left: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := submoduleFixture(t, tc.at, tc.shallow)

			got := f.g.KeepWork(keepNow)

			if !tc.left {
				assert.Equal(t, Kept{}, got)
				return
			}
			f.requireLeft(got)
			assert.EqualError(t, got.Left, unpushedLib)
		})
	}
}

// TestKeepWork_ACommitMadeInASubmodule: each state holds the only copy of a
// commit, with the outer repository clean and its record of the commit
// pushed. Some read, by the submodule's logs or its FETCH_HEAD, as if a
// remote had the commit; a kill that believed them deleted it.
func TestKeepWork_ACommitMadeInASubmodule(t *testing.T) {
	states := map[string]func(t *testing.T, f *keepFixture, lib string){
		"on top of the recorded one": func(t *testing.T, _ *keepFixture, lib string) {
			commitFile(t, lib, "own.txt", "own\n")
		},
		"on a branch beside HEAD": func(t *testing.T, _ *keepFixture, lib string) {
			runGit(t, lib, "checkout", "-q", "-b", "wip")
			commitFile(t, lib, "own.txt", "own\n")
			runGit(t, lib, "checkout", "-q", "--detach", "HEAD~1")
		},
		// The update finds the commit here, and still writes it to FETCH_HEAD
		// as fetched from the remote.
		"and checked out again by a submodule update": func(t *testing.T, f *keepFixture, lib string) {
			commitFile(t, lib, "own.txt", "own\n")
			own := revParse(t, lib, "HEAD")
			f.commit("two")
			runGit(t, lib, "checkout", "-q", "main")
			updateSubmodules(t, f.wt)
			require.Equal(t, own, revParse(t, lib, "HEAD"))
			fetched, err := os.ReadFile(filepath.Join(gitOut(t, lib, "rev-parse", "--absolute-git-dir"), "FETCH_HEAD"))
			require.NoError(t, err)
			require.Contains(t, string(fetched), own+"\t\t'"+own+"' of file://")
		},
		// HEAD's log has only a checkout of it.
		"in a linked worktree that is gone, with its branch": func(t *testing.T, _ *keepFixture, lib string) {
			linked := filepath.Join(t.TempDir(), "linked")
			runGit(t, lib, "worktree", "add", "-q", "-b", "fix", linked)
			commitFile(t, linked, "own.txt", "own\n")
			runGit(t, lib, "worktree", "remove", linked)
			runGit(t, lib, "checkout", "-q", "--detach", "fix")
			runGit(t, lib, "branch", "-qD", "fix")
		},
	}
	for name, work := range states {
		for kind, shallow := range map[string]bool{"whole": false, "shallow": true} {
			t.Run(kind+", "+name, func(t *testing.T) {
				f, lib := submoduleFixture(t, "main", shallow)
				require.Equal(t, Kept{}, f.g.KeepWork(keepNow), "untouched, it doesn't keep the tree")
				work(t, f, lib)
				f.commit("three")
				f.hold()
				require.Empty(t, f.status())

				got := f.g.KeepWork(keepNow)

				f.requireLeft(got)
				assert.EqualError(t, got.Left, unpushedLib)
			})
		}
	}
}
