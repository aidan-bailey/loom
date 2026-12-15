package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/session/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadPatch_LeavesTheCachedDiffAlone: a patch is read for one client,
// so the diff stats the published views carry to every client stay as the
// probe left them.
func TestReadPatch_LeavesTheCachedDiffAlone(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-qm", "init")
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	base := strings.TrimSpace(string(out))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644))

	inst, err := NewInstance(InstanceOptions{Title: "t", Path: repo, Program: "claude"})
	require.NoError(t, err)
	inst.setStarted(true)
	inst.setGitWorktree(git.NewGitWorktreeFromStorage(repo, repo, "t", "main", base, false, ""))
	cached := &git.DiffStats{Added: 9, Removed: 9}
	inst.setDiffStats(cached)

	p, err := inst.ReadPatch("")
	require.NoError(t, err)
	assert.Equal(t, base, p.Base)
	assert.Equal(t, git.AgainstBase, p.Against, "no mode named is the base")
	require.Len(t, p.Files, 1)
	assert.Equal(t, "a.txt", p.Files[0].Path)
	assert.Equal(t, 1, p.Files[0].Added)
	assert.Same(t, cached, inst.GetDiffStats(), "the cached stats are left as they were")
}

func TestReadPatch_AWorkspaceTerminalHasNoWorktree(t *testing.T) {
	inst, err := NewInstance(InstanceOptions{Title: "term", Path: t.TempDir(), Program: "claude", IsWorkspaceTerminal: true})
	require.NoError(t, err)
	_, err = inst.ReadPatch(git.AgainstHead)
	assert.EqualError(t, err, "read the diff of term: the session has no worktree")
}

// TestReadPatch_AnAgainstThatIsNeitherIsAnError: the instance refuses the
// mode itself, for a client that reaches it past the web layer's check, and
// before it runs git.
func TestReadPatch_AnAgainstThatIsNeitherIsAnError(t *testing.T) {
	repo, base := patchRepo(t)
	inst := patchInst(t, repo, base)
	_, err := inst.ReadPatch(git.DiffAgainst("tip"))
	assert.EqualError(t, err, `read the diff of t: against "tip": want base or head`)
}

// patchRepo is a repository on main with one commit and an uncommitted
// change to a.txt; it returns the repository and the base commit.
func patchRepo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-qm", "init")
	base = gitHead(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644))
	return repo, base
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func patchInst(t *testing.T, repo, base string) *Instance {
	t.Helper()
	inst, err := NewInstance(InstanceOptions{Title: "t", Path: repo, Program: "claude"})
	require.NoError(t, err)
	inst.setStarted(true)
	inst.setGitWorktree(git.NewGitWorktreeFromStorage(repo, repo, "t", "main", base, false, ""))
	return inst
}

// TestReadPatch_CarriesTheBranchsTip: a land given the patch's Head lands
// only the commit the reader saw.
func TestReadPatch_CarriesTheBranchsTip(t *testing.T) {
	repo, base := patchRepo(t)
	runGit(t, repo, "commit", "-qam", "two")
	inst := patchInst(t, repo, base)

	p, err := inst.ReadPatch(git.AgainstBase)
	require.NoError(t, err)
	assert.Equal(t, gitHead(t, repo), p.Head)
	assert.NotEqual(t, base, p.Head)
}

// TestReadPatch_AgainstHeadKeepsTheBaseAndSaysWhichItIs: against the head,
// the patch holds only what is not committed, and still names the session's
// base commit beside the head the changes sit on.
func TestReadPatch_AgainstHeadKeepsTheBaseAndSaysWhichItIs(t *testing.T) {
	repo, base := patchRepo(t)
	runGit(t, repo, "commit", "-qam", "two")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\nthree\n"), 0o644))
	inst := patchInst(t, repo, base)

	p, err := inst.ReadPatch(git.AgainstHead)
	require.NoError(t, err)
	assert.Equal(t, base, p.Base)
	assert.Equal(t, gitHead(t, repo), p.Head)
	assert.Equal(t, git.AgainstHead, p.Against)
	require.Len(t, p.Files, 1)
	assert.Equal(t, [2]int{1, 0}, [2]int{p.Files[0].Added, p.Files[0].Removed}, "the uncommitted line only")
}
