package session

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// isolateOrphanTmuxCounter gives each isolateOrphanTmux call a distinct
// short socket suffix; combined with the pid this keeps concurrent test
// processes from colliding (see app/workspace_restore_test.go's
// isolateTmux for the same pattern and the sun_path length rationale).
var isolateOrphanTmuxCounter atomic.Int64

// isolateOrphanTmux points the has-session probe DiscoverOrphans and
// buildOrphanCandidate run — through CheckTmuxAlive, using the real
// internalexec.Default{} these tests pass since none of them assert on
// tmux argv — at a private, nonexistent server instead of $TMUX/the
// default one. The package TestMain deliberately leaves
// LOOM_TMUX_SOCKET unset (see session_test.go) so reconcile_test.go and
// instance_lifecycle_test.go's argv-index assertions see no -L prefix,
// so isolation has to happen per test rather than in TestMain.
func isolateOrphanTmux(t *testing.T) {
	t.Helper()
	t.Setenv(tmux.EnvTmuxSocket, fmt.Sprintf("lt-s-%d-%d", os.Getpid(), isolateOrphanTmuxCounter.Add(1)))
	t.Setenv("TMUX", "")
}

func TestHumanizeBranchLeaf(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"aidanb/example-jupyter-notebook", "example jupyter notebook"},
		{"feature/add-tests", "add tests"},
		{"main", "main"},
		{"single-word", "single word"},
		// Multiple slashes — only the leaf matters.
		{"team/sub/feat-x", "feat x"},
		// No dashes — passes through.
		{"plain", "plain"},
		// Empty leaf (trailing slash) yields empty string. The orphan
		// overlay would render this as a blank title; acceptable
		// because the user still sees the branch name and worktree
		// path on the same row.
		{"foo/", ""},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			assert.Equal(t, c.want, HumanizeBranchLeaf(c.in))
		})
	}
}

func TestStripTimestampSuffix(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantLeaf  string
		wantOK    bool
		wantStrip bool
	}{
		{
			name:     "standard hex suffix",
			in:       "example-jupyter-notebook_18acb35cb8ad6e5a",
			wantLeaf: "example-jupyter-notebook",
			wantOK:   true,
		},
		{
			name:     "branch contains underscore plus hex suffix",
			in:       "feature_x_18acb35cb8ad6e5a",
			wantLeaf: "feature_x",
			wantOK:   true,
		},
		{
			name:     "no underscore",
			in:       "main",
			wantLeaf: "main",
			wantOK:   false,
		},
		{
			name:     "underscore but trailing token isn't hex",
			in:       "feature_branch",
			wantLeaf: "feature_branch",
			wantOK:   false,
		},
		{
			name:     "leading underscore (treated as no separator)",
			in:       "_18acb35cb8ad6e5a",
			wantLeaf: "_18acb35cb8ad6e5a",
			wantOK:   false,
		},
		{
			// Short hex token (an issue number) is NOT a generated
			// timestamp — the branch leaf must be preserved intact.
			name:     "branch leaf ends in short hex issue number",
			in:       "issue_1234",
			wantLeaf: "issue_1234",
			wantOK:   false,
		},
		{
			// 8-char hex word ("deadbeef") is far too small to be a
			// nanosecond timestamp; preserve it.
			name:     "branch leaf ends in hex word",
			in:       "bugfix_deadbeef",
			wantLeaf: "bugfix_deadbeef",
			wantOK:   false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotLeaf, gotOK := stripTimestampSuffix(c.in)
			assert.Equal(t, c.wantLeaf, gotLeaf)
			assert.Equal(t, c.wantOK, gotOK)
		})
	}
}

func TestIsHexString(t *testing.T) {
	assert.True(t, isHexString("18acb35cb8ad6e5a"))
	assert.True(t, isHexString("DEADBEEF"))
	assert.True(t, isHexString("0"))
	assert.False(t, isHexString(""))
	assert.False(t, isHexString("xyz"))
	assert.False(t, isHexString("18acg"))
	assert.False(t, isHexString("123-456"))
}

// TestIsGitWorktreeRoot guards the M7 fix: a directory under worktrees/
// is only a real orphan if it is an actual git worktree root (has a
// `.git` entry), not just any directory that happens to sit inside an
// enclosing repo.
func TestIsGitWorktreeRoot(t *testing.T) {
	// Plain directory, no .git → not a worktree root.
	plain := t.TempDir()
	assert.False(t, isGitWorktreeRoot(plain), "a bare directory is not a worktree root")

	// Linked worktree: .git is a FILE containing a gitdir pointer.
	linked := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(linked, ".git"),
		[]byte("gitdir: /repo/.git/worktrees/feat\n"), 0o644))
	assert.True(t, isGitWorktreeRoot(linked), "a linked worktree (.git file) is a worktree root")

	// Main repo: .git is a DIRECTORY.
	mainRepo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(mainRepo, ".git"), 0o755))
	assert.True(t, isGitWorktreeRoot(mainRepo), "a main repo (.git dir) is also accepted")
}

// withStubProbe swaps the package-level probeWorktreeRepo for a test
// fake that returns deterministic repo/SHA values, avoiding the need
// to set up real `git init` + `git worktree` fixtures in every test.
// Returns a cleanup func that restores the original probe.
func withStubProbe(t *testing.T) {
	t.Helper()
	prev := probeWorktreeRepo
	probeWorktreeRepo = func(wt string) (string, string, error) {
		return "/fake/repo", "deadbeef00000000", nil
	}
	t.Cleanup(func() { probeWorktreeRepo = prev })
}

// TestDiscoverOrphans_FiltersClaimed verifies the core contract: paths
// passed via claimedPaths are excluded from the result, while
// everything else under <configDir>/worktrees/ is returned with
// metadata populated.
func TestDiscoverOrphans_FiltersClaimed(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	worktreesDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(worktreesDir, 0o755))

	orphanPath := filepath.Join(worktreesDir, "example-jupyter-notebook_18acb35cb8ad6e5a")
	claimedPath := filepath.Join(worktreesDir, "readibility-analysis_18acb32c71e51ff4")
	require.NoError(t, os.Mkdir(orphanPath, 0o755))
	require.NoError(t, os.Mkdir(claimedPath, 0o755))

	claimed := map[string]bool{claimedPath: true}

	got, err := DiscoverOrphans(cfgDir, claimed, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1, "only the unclaimed worktree should be returned")

	cand := got[0]
	assert.Equal(t, orphanPath, cand.WorktreePath)
	assert.Equal(t, "aidanb/example-jupyter-notebook", cand.BranchName)
	assert.Equal(t, "example jupyter notebook", cand.Title)
}

// TestDiscoverOrphans_ClaimMatchesThroughASymlink: a record may spell its
// worktree through a symlink (a repo reached under two paths), and paused
// sessions keep their trees under a dead session. A claim that misses that
// spelling leaves a clean tree to be auto-removed, ignored files and all,
// and a dirty one listed a second time. An unclaimed tree beside it is
// still found.
func TestDiscoverOrphans_ClaimMatchesThroughASymlink(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	worktreesDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(worktreesDir, 0o755))
	orphanPath := filepath.Join(worktreesDir, "example-jupyter-notebook_18acb35cb8ad6e5a")
	pausedPath := filepath.Join(worktreesDir, "readibility-analysis_18acb32c71e51ff4")
	require.NoError(t, os.Mkdir(orphanPath, 0o755))
	require.NoError(t, os.Mkdir(pausedPath, 0o755))

	link := filepath.Join(t.TempDir(), "via-link")
	require.NoError(t, os.Symlink(cfgDir, link))
	claimed := map[string]bool{
		filepath.Join(link, "worktrees", "aidanb", filepath.Base(pausedPath)): true,
	}

	got, err := DiscoverOrphans(cfgDir, claimed, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1, "the tree claimed through the link is not an orphan")
	assert.Equal(t, orphanPath, got[0].WorktreePath)
}

// TestDiscoverOrphans_PrefersSidecarTitle is the M2a fix: when a worktree
// has a `.loom-title` sidecar (written at creation), discovery uses the
// exact recorded title instead of the lossy humanized branch leaf, so the
// recovered instance keeps its original display title and tmux session
// name.
func TestDiscoverOrphans_PrefersSidecarTitle(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	wtPath := filepath.Join(userDir, "my-mixed-case-title_18acb35cb8ad6e5a")
	require.NoError(t, os.Mkdir(wtPath, 0o755))
	require.NoError(t, os.WriteFile(wtPath+".loom-title", []byte("My Mixed-Case Title"), 0o644))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "My Mixed-Case Title", got[0].Title,
		"the exact sidecar title must win over the humanized branch leaf")
	// Branch is still derived from the directory (it IS the branch).
	assert.Equal(t, "aidanb/my-mixed-case-title", got[0].BranchName)
}

// TestDiscoverOrphans_FallsBackToHumanizedTitle covers worktrees created
// before the sidecar existed: discovery degrades to the humanized branch
// leaf rather than failing.
func TestDiscoverOrphans_FallsBackToHumanizedTitle(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(userDir, "legacy-feature_18acb35cb8ad6e5a"), 0o755))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "legacy feature", got[0].Title)
}

// TestDiscoverOrphans_NoWorktreesDir is the happy path for a fresh
// configDir: returns an empty slice, no error. The app calls this on
// every startup including first launch, so absent-dir must be benign.
func TestDiscoverOrphans_NoWorktreesDir(t *testing.T) {
	got, err := DiscoverOrphans(t.TempDir(), nil, internalexec.Default{})
	require.NoError(t, err)
	assert.Empty(t, got)
}

// TestDiscoverOrphans_MultipleUsers covers the per-user grouping
// (worktrees/<user>/<branch>_<hex>) — branches from different users
// are independent and all unclaimed should surface.
func TestDiscoverOrphans_MultipleUsers(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	wt := filepath.Join(cfgDir, "worktrees")

	require.NoError(t, os.MkdirAll(filepath.Join(wt, "alice"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(wt, "bob"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(wt, "alice", "feat-a_18acb35cb8ad6e5a"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(wt, "bob", "feat-b_18acb35cb8ad6e5b"), 0o755))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 2)

	branches := []string{got[0].BranchName, got[1].BranchName}
	sort.Strings(branches)
	assert.Equal(t, []string{"alice/feat-a", "bob/feat-b"}, branches)
}

func TestBuildOrphanCandidate_PopulatesDirtyFlag(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	prevDirty := probeWorktreeDirty
	probeWorktreeDirty = func(string) bool { return true }
	t.Cleanup(func() { probeWorktreeDirty = prevDirty })

	cand, ok := buildOrphanCandidate("/repo/worktrees/u/feature_abc123", "u", "feature_abc123", internalexec.Default{})
	assert.True(t, ok)
	assert.True(t, cand.HasUncommittedChanges)
}

func TestOrphanCandidate_Disposition(t *testing.T) {
	assert.Equal(t, DisposeClean, OrphanCandidate{}.Disposition())
	assert.Equal(t, DisposeReview, OrphanCandidate{HasUncommittedChanges: true}.Disposition())
	assert.Equal(t, DisposeReview, OrphanCandidate{HasLiveTmux: true}.Disposition())
	assert.Equal(t, DisposeReview, OrphanCandidate{Left: true}.Disposition())
}

func TestInstanceDataFromOrphan_BuildsExistingBranchWorktree(t *testing.T) {
	cand := OrphanCandidate{
		WorktreePath:  "/cfg/worktrees/u/feature_abc",
		BranchName:    "u/feature",
		RepoPath:      "/repo",
		BaseCommitSHA: "deadbeef",
		Title:         "feature",
	}
	data := InstanceDataFromOrphan(cand, "claude")
	assert.Equal(t, "feature", data.Title)
	assert.Equal(t, "/repo", data.Path)
	assert.Equal(t, "u/feature", data.Branch)
	assert.Equal(t, "claude", data.Program)
	assert.Equal(t, CurrentSchemaVersion, data.SchemaVersion)
	assert.True(t, data.Worktree.IsExistingBranch)
	assert.Equal(t, "/cfg/worktrees/u/feature_abc", data.Worktree.WorktreePath)
	assert.Equal(t, "deadbeef", data.Worktree.BaseCommitSHA)
}

// TestWorktreeCreatedAt_ReadsTheSuffixResolveWorktreePathsWrote: an orphan's
// creation time is the one in its directory name, so it reads the same on
// every load and every daemon (an instance ID derives from it). A name
// without a plausible suffix has none.
func TestWorktreeCreatedAt_ReadsTheSuffixResolveWorktreePathsWrote(t *testing.T) {
	want := time.Date(2026, 9, 1, 12, 30, 15, 123456789, time.UTC)
	name := "feature_" + strconv.FormatInt(want.UnixNano(), 16)

	got, ok := WorktreeCreatedAt(filepath.Join("/cfg/worktrees/u", name))
	require.True(t, ok)
	assert.True(t, want.Equal(got), "got %s, want %s", got, want)
	assert.Equal(t, time.UTC, got.Location())

	got, ok = WorktreeCreatedAt(filepath.Join("/cfg/worktrees/u", "my_feature_"+strconv.FormatInt(want.UnixNano(), 16)))
	require.True(t, ok, "the suffix is the last underscore segment")
	assert.True(t, want.Equal(got))

	for _, bad := range []string{"feature", "feature_abc", "issue_1234", "_18be000000000001", "feature_zzzzzzzzzzzzzzzz", "feature_ffffffffffffffffff", "feature_"} {
		_, ok := WorktreeCreatedAt(filepath.Join("/cfg/worktrees/u", bad))
		assert.False(t, ok, bad)
	}
}

// TestInstanceDataFromOrphan_CreatedAtIsTheWorktrees: the placeholder's
// record carries the worktree's creation time, not the time it was
// discovered, so discovering it again gives the same record. A worktree
// with no suffix falls back to now.
func TestInstanceDataFromOrphan_CreatedAtIsTheWorktrees(t *testing.T) {
	want := time.Date(2026, 9, 1, 12, 30, 15, 123456789, time.UTC)
	cand := OrphanCandidate{WorktreePath: "/cfg/worktrees/u/feature_" + strconv.FormatInt(want.UnixNano(), 16), Title: "feature"}

	first := InstanceDataFromOrphan(cand, "claude")
	time.Sleep(2 * time.Millisecond)
	second := InstanceDataFromOrphan(cand, "claude")
	assert.True(t, want.Equal(first.CreatedAt), "got %s", first.CreatedAt)
	assert.True(t, first.CreatedAt.Equal(second.CreatedAt))

	before := time.Now()
	bare := InstanceDataFromOrphan(OrphanCandidate{WorktreePath: "/cfg/worktrees/u/feature", Title: "feature"}, "claude")
	assert.False(t, bare.CreatedAt.Before(before), "no suffix: the discovery time")
}

// TestDiscoverOrphans_SkipsNonDirectoryEntries makes sure stray files
// next to worktree subdirs (e.g. a .DS_Store, a stray log file)
// don't get classified as orphans.
func TestDiscoverOrphans_SkipsNonDirectoryEntries(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(userDir, "valid_18acb35cb8ad6e5a"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(userDir, ".DS_Store"), []byte("junk"), 0o644))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "aidanb/valid", got[0].BranchName)
}

// TestDiscoverOrphans_NonHexSuffixDirRetainsRawName covers the
// fallback in stripTimestampSuffix: directories that don't match the
// loom timestamp convention still come back as orphans (with the raw
// dir name as branch) so the user can choose to skip them.
func TestDiscoverOrphans_NonHexSuffixDirRetainsRawName(t *testing.T) {
	isolateOrphanTmux(t)
	withStubProbe(t)
	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(userDir, "not-a-loom-dir"), 0o755))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "aidanb/not-a-loom-dir", got[0].BranchName)
}

// TestDiscoverOrphans_DropsUnrecoverable verifies the M6 fix: when
// the git probe fails (no repo, corrupt worktree), the candidate is
// dropped rather than surfaced with empty RepoPath/BaseCommitSHA. A
// surfaced-but-unrecoverable candidate would either confuse the user
// or, if recovered, write garbage into state.json.
func TestDiscoverOrphans_DropsUnrecoverable(t *testing.T) {
	prev := probeWorktreeRepo
	probeWorktreeRepo = func(wt string) (string, string, error) {
		return "", "", fmt.Errorf("not a git worktree")
	}
	t.Cleanup(func() { probeWorktreeRepo = prev })

	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(userDir, "ghost-branch_18acb35cb8ad6e5a"), 0o755))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	assert.Empty(t, got, "candidates with failing git probes must be dropped")
}

// TestDiscoverOrphans_PopulatesBaseCommitSHA verifies the I1 fix: the
// recovered BaseCommitSHA flows from the probe through to the
// candidate, so applyOrphanRecovery's diff-stats baseline isn't empty.
func TestDiscoverOrphans_PopulatesBaseCommitSHA(t *testing.T) {
	isolateOrphanTmux(t)
	prev := probeWorktreeRepo
	probeWorktreeRepo = func(wt string) (string, string, error) {
		return "/fake/repo", "abc123def456", nil
	}
	t.Cleanup(func() { probeWorktreeRepo = prev })

	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "aidanb")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(userDir, "feat-x_18acb35cb8ad6e5a"), 0o755))

	got, err := DiscoverOrphans(cfgDir, nil, internalexec.Default{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "/fake/repo", got[0].RepoPath)
	assert.Equal(t, "abc123def456", got[0].BaseCommitSHA)
}

// leftTreeFixture is a repository with worktrees under a config dir, for the
// tests that run orphan discovery with real git.
type leftTreeFixture struct{ cfg, repo string }

func newLeftTreeFixture(t *testing.T) leftTreeFixture {
	t.Helper()
	isolateOrphanTmux(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := leftTreeFixture{cfg: filepath.Join(root, "cfg"), repo: filepath.Join(root, "repo")}
	require.NoError(t, os.MkdirAll(f.repo, 0o755))
	runGit(t, f.repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, "f"), []byte("x"), 0o644))
	runGit(t, f.repo, "add", ".")
	runGit(t, f.repo, "commit", "-qm", "init")
	return f
}

// add checks a new branch out in a worktree named as Setup names them.
func (f leftTreeFixture) add(t *testing.T, branch string) string {
	t.Helper()
	wt := filepath.Join(f.cfg, "worktrees", branch+"_18acb35cb8ad6e5a")
	runGit(t, f.repo, "worktree", "add", "-q", "-b", branch, wt)
	return wt
}

// discover runs DiscoverOrphans and returns what it finds by path.
func (f leftTreeFixture) discover(t *testing.T) map[string]OrphanCandidate {
	t.Helper()
	got, err := DiscoverOrphans(f.cfg, nil, internalexec.Default{})
	require.NoError(t, err)
	byPath := map[string]OrphanCandidate{}
	for _, c := range got {
		byPath[c.WorktreePath] = c
	}
	return byPath
}

// TestDiscoverOrphans_ALeftTreeIsForReview: a tree a kill left (its marker
// beside it) is offered for review, however clean it reads and even when git
// can't read it at all; without the marker the same tree is auto-cleaned or
// dropped, as ever.
func TestDiscoverOrphans_ALeftTreeIsForReview(t *testing.T) {
	t.Run("clean trees", func(t *testing.T) {
		f := newLeftTreeFixture(t)
		marked, plain := f.add(t, "marked"), f.add(t, "plain")
		elsewhere := t.TempDir()
		require.NoError(t, git.MarkLeftTree(marked, git.LeftMark{Why: "w", Repo: elsewhere, Branch: "other", Head: "abc"}))

		got := f.discover(t)

		require.Contains(t, got, marked)
		require.Contains(t, got, plain)
		assert.False(t, probeWorktreeDirty(marked), "the marked tree reads clean")
		assert.True(t, got[marked].Left)
		assert.Equal(t, DisposeReview, got[marked].Disposition())
		assert.Equal(t, elsewhere, got[marked].RepoPath, "the kill knew the repository")
		assert.Equal(t, "other", got[marked].BranchName, "and the branch")
		assert.Equal(t, gitHead(t, marked), got[marked].BaseCommitSHA, "HEAD is git's to say")
		assert.Equal(t, f.repo, got[plain].RepoPath)
		assert.Equal(t, "plain", got[plain].BranchName)
		assert.False(t, got[plain].Left)
		assert.Equal(t, DisposeClean, got[plain].Disposition())
	})

	t.Run("a repository that has moved since", func(t *testing.T) {
		f := newLeftTreeFixture(t)
		wt := f.add(t, "x")
		gone := filepath.Join(t.TempDir(), "gone")
		require.NoError(t, git.MarkLeftTree(wt, git.LeftMark{Why: "w", Repo: gone, Branch: "x"}))

		got := f.discover(t)

		require.Contains(t, got, wt)
		assert.Equal(t, f.repo, got[wt].RepoPath, "a row on the old path could be neither recovered nor discarded")
		assert.Equal(t, DisposeReview, got[wt].Disposition())
	})

	t.Run("a marker with nothing in it", func(t *testing.T) {
		f := newLeftTreeFixture(t)
		wt := f.add(t, "x")
		require.NoError(t, os.WriteFile(wt+".loom-left", []byte("garbled"), 0o644))

		got := f.discover(t)

		require.Contains(t, got, wt)
		assert.Equal(t, DisposeReview, got[wt].Disposition())
		assert.Equal(t, f.repo, got[wt].RepoPath, "git's answer is all there is")
		assert.Equal(t, "x", got[wt].BranchName)
	})

	unreadable := map[string]func(t *testing.T, f leftTreeFixture, wt string){
		"an unborn branch": func(t *testing.T, _ leftTreeFixture, wt string) {
			runGit(t, wt, "checkout", "-q", "--orphan", "fresh")
		},
		"an emptied HEAD": func(t *testing.T, _ leftTreeFixture, wt string) {
			require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(worktreeLockFile(t, wt)), "HEAD"), nil, 0o644))
		},
		"a probe that times out": func(t *testing.T, _ leftTreeFixture, _ string) {
			prev := orphanProbeTimeout
			orphanProbeTimeout = time.Nanosecond
			t.Cleanup(func() { orphanProbeTimeout = prev })
		},
	}
	for name, breakTree := range unreadable {
		t.Run(name, func(t *testing.T) {
			f := newLeftTreeFixture(t)
			wt := f.add(t, "x")
			breakTree(t, f, wt)
			require.NotContains(t, f.discover(t), wt, "without a marker it is dropped")

			require.NoError(t, git.MarkLeftTree(wt, git.LeftMark{Why: "w", Repo: f.repo, Branch: "dev/x", Head: "abc123"}))
			got := f.discover(t)

			require.Contains(t, got, wt)
			assert.Equal(t, DisposeReview, got[wt].Disposition())
			assert.Equal(t, f.repo, got[wt].RepoPath)
			assert.Equal(t, "dev/x", got[wt].BranchName, "the marker's branch, not the directory's guess")
			assert.Equal(t, "abc123", got[wt].BaseCommitSHA)
		})
	}

	t.Run("a marker without a repository", func(t *testing.T) {
		f := newLeftTreeFixture(t)
		wt := f.add(t, "x")
		runGit(t, wt, "checkout", "-q", "--orphan", "fresh")
		require.NoError(t, os.WriteFile(wt+".loom-left", []byte("garbled"), 0o644))
		logged := logSince(t)

		assert.NotContains(t, f.discover(t), wt, "nothing names the repository to recover it in")

		assert.DirExists(t, wt)
		assert.Regexp(t, `level=WARN.*orphan_scan\.left_tree_unreadable.*`+regexp.QuoteMeta(wt), logged())
	})
}

// TestDiscoverOrphans_ALeftTreeOfABranchTheDirectoryMisnames: Setup names the
// directory in lower case, and no push or landing finds a branch by that name.
func TestDiscoverOrphans_ALeftTreeOfABranchTheDirectoryMisnames(t *testing.T) {
	f := newLeftTreeFixture(t)
	runGit(t, f.repo, "branch", "PROJ-123-Fix")
	gw, err := git.NewGitWorktreeFromBranch(f.repo, "PROJ-123-Fix", "x", f.cfg)
	require.NoError(t, err)
	require.NoError(t, gw.Setup())
	wt := gw.GetWorktreePath()
	require.Contains(t, filepath.Base(wt), "proj-123-fix_")
	require.NoError(t, git.MarkLeftTree(wt, git.LeftMark{Why: "w", Repo: gw.GetRepoPath(), Branch: gw.GetBranchName()}))

	got := f.discover(t)

	require.Contains(t, got, wt)
	assert.Equal(t, "PROJ-123-Fix", got[wt].BranchName)
}

// TestDiscoverOrphans_ALeftTreeOfABareRepository: the workspace is a worktree
// of a bare repository, and what git answers leads to the directory that holds
// that one, where a row can be neither recovered nor discarded.
func TestDiscoverOrphans_ALeftTreeOfABareRepository(t *testing.T) {
	f := newLeftTreeFixture(t)
	bare := filepath.Join(filepath.Dir(f.repo), "bare", "repo.git")
	runGit(t, f.repo, "clone", "-q", "--bare", f.repo, bare)
	workspace := filepath.Join(filepath.Dir(bare), "main")
	runGit(t, bare, "worktree", "add", "-q", workspace, "main")
	wt := filepath.Join(f.cfg, "worktrees", "x_18acb35cb8ad6e5a")
	runGit(t, workspace, "worktree", "add", "-q", "-b", "x", wt)
	require.NoError(t, git.MarkLeftTree(wt, git.LeftMark{Why: "w", Repo: workspace, Branch: "x"}))

	got := f.discover(t)

	require.Contains(t, got, wt)
	assert.Equal(t, workspace, got[wt].RepoPath)
}

// logSince returns what this process has logged since it was called.
func logSince(t *testing.T) func() string {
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

// TestProbeWorktreeDirty_AHungFilter: a kill leaves a tree whose clean filter
// hangs, and the probe of it runs in the daemon's start. The deadline ends
// git, but the filter lives on and holds git's output open.
func TestProbeWorktreeDirty_AHungFilter(t *testing.T) {
	f := newLeftTreeFixture(t)
	wt := f.add(t, "hung")
	dir := t.TempDir()
	started, hold := filepath.Join(dir, "started"), filepath.Join(dir, "hold")
	require.NoError(t, os.WriteFile(hold, nil, 0o644))
	// It ends by itself once the test's directory is gone.
	runGit(t, f.repo, "config", "filter.hung.clean", fmt.Sprintf(
		"echo > '%s'; n=0; while [ -e '%s' ] && [ $n -lt 60 ]; do sleep 1; n=$((n+1)); done", started, hold))
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "info", "attributes"), []byte("f filter=hung\n"), 0o644))
	// Of the same size, so that status has to compare the content.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "f"), []byte("y"), 0o644))
	prev := orphanProbeTimeout
	orphanProbeTimeout = 5 * time.Second
	t.Cleanup(func() { orphanProbeTimeout = prev })

	t0 := time.Now()
	dirty := probeWorktreeDirty(wt)

	require.FileExists(t, started, "the filter ran")
	assert.Less(t, time.Since(t0), 40*time.Second, "the filter runs for 60")
	assert.True(t, dirty, "no answer is no clean tree")
}

// TestDiscoverOrphans_ALeftTreeIsNotProbed: whether it is dirty can't change
// what happens to a marked tree, and asking can take as long as its filters.
func TestDiscoverOrphans_ALeftTreeIsNotProbed(t *testing.T) {
	f := newLeftTreeFixture(t)
	marked, plain := f.add(t, "marked"), f.add(t, "plain")
	require.NoError(t, git.MarkLeftTree(marked, git.LeftMark{Why: "w", Repo: f.repo, Branch: "marked"}))
	var asked []string
	prev := probeWorktreeDirty
	probeWorktreeDirty = func(wt string) bool { asked = append(asked, wt); return true }
	t.Cleanup(func() { probeWorktreeDirty = prev })

	got := f.discover(t)

	assert.Equal(t, []string{plain}, asked)
	assert.Equal(t, DisposeReview, got[marked].Disposition())
	assert.Equal(t, DisposeReview, got[plain].Disposition(), "the answer still decides about the other")
}

// TestProbeWorktreeDirty_SeesWhatASettingHides: the probe decides whether a
// leftover tree is deleted, so a setting that hides work from `git status`
// must not make the tree read clean.
func TestProbeWorktreeDirty_SeesWhatASettingHides(t *testing.T) {
	f := newLeftTreeFixture(t)

	t.Run("untracked files", func(t *testing.T) {
		wt := f.add(t, "untracked")
		runGit(t, f.repo, "config", "status.showUntrackedFiles", "no")
		t.Cleanup(func() { runGit(t, f.repo, "config", "--unset", "status.showUntrackedFiles") })
		assert.False(t, probeWorktreeDirty(wt), "a clean tree reads clean")

		require.NoError(t, os.WriteFile(filepath.Join(wt, "new"), []byte("n"), 0o644))
		require.Empty(t, gitStatus(t, wt), "the setting hides the new file")
		assert.True(t, probeWorktreeDirty(wt))
	})

	t.Run("a submodule", func(t *testing.T) {
		wt := f.add(t, "sub")
		runGit(t, wt, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", f.repo, "lib")
		runGit(t, wt, "commit", "-qm", "lib")
		runGit(t, wt, "config", "submodule.lib.ignore", "all")
		assert.False(t, probeWorktreeDirty(wt), "a clean tree reads clean")

		require.NoError(t, os.WriteFile(filepath.Join(wt, "lib", "f"), []byte("edited"), 0o644))
		require.Empty(t, gitStatus(t, wt), "the setting hides the submodule's edit")
		assert.True(t, probeWorktreeDirty(wt))
	})
}

// TestProbeWorktreeDirty_AnUnreadableDirectory: git passes over what it can't
// read and exits 0, so a status that prints nothing may have seen nothing.
func TestProbeWorktreeDirty_AnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any path")
	}
	f := newLeftTreeFixture(t)
	write := func(wt, name, text string) {
		t.Helper()
		p := filepath.Join(wt, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o644))
	}
	for i, tc := range []struct {
		name, file string // the file is in the directory git can't read
		change     bool   // another change, which git sees
		dirty      bool
	}{
		{"an untracked one", "secret/w", false, true},
		{"an untracked one, beside a change", "secret/w", true, true},
		{"an edited tracked file", "d/f", false, true},
		{"an edited tracked file, beside a change", "d/f", true, true},
		{"an ignored one", "ignored/w", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt := f.add(t, fmt.Sprintf("unreadable%d", i))
			write(wt, ".gitignore", "/ignored/\n")
			write(wt, "d/f", "one")
			runGit(t, wt, "add", ".")
			runGit(t, wt, "commit", "-qm", "d")
			write(wt, tc.file, "work")
			if tc.change {
				write(wt, "new", "n")
			}
			dir := filepath.Join(wt, filepath.Dir(tc.file))
			require.NoError(t, os.Chmod(dir, 0))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			require.Equal(t, tc.change, gitStatus(t, wt) != "", "git's output shows only the other change")

			assert.Equal(t, tc.dirty, probeWorktreeDirty(wt))
		})
	}
}

// TestProbeWorktreeDirty_SeesPastGitsCaches: git's untracked cache and a file
// system monitor can both answer "nothing" for a tree that holds work.
func TestProbeWorktreeDirty_SeesPastGitsCaches(t *testing.T) {
	for name, enable := range map[string][]string{
		"core.untrackedCache": {"config", "core.untrackedCache", "true"},
		"feature.manyFiles":   {"config", "feature.manyFiles", "true"},
		"the index's own":     {"update-index", "--force-untracked-cache"},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root reads any path")
			}
			f := newLeftTreeFixture(t)
			wt := f.add(t, "cached")
			runGit(t, wt, enable...)
			secret := filepath.Join(wt, "secret")
			require.NoError(t, os.Mkdir(secret, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(secret, "w"), []byte("work"), 0o644))
			require.NoError(t, os.Chmod(secret, 0))
			t.Cleanup(func() { _ = os.Chmod(secret, 0o755) })
			// Git trusts the cache for a directory older than the index.
			old := time.Now().Add(-time.Hour)
			require.NoError(t, os.Chtimes(wt, old, old))
			require.NoError(t, os.Chtimes(secret, old, old))
			gitStatus(t, wt)
			gitStatus(t, wt)
			out, err := exec.Command("git", "-C", wt, "status", "--porcelain").CombinedOutput()
			require.NoError(t, err)
			require.Empty(t, string(out), "git says nothing of the directory any more")

			assert.True(t, probeWorktreeDirty(wt))
		})
	}

	t.Run("a file system monitor", func(t *testing.T) {
		f := newLeftTreeFixture(t)
		wt := f.add(t, "monitored")
		hook := filepath.Join(t.TempDir(), "monitor")
		require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nprintf 'tok\\0'\n"), 0o755))
		runGit(t, f.repo, "config", "core.fsmonitor", hook)
		runGit(t, wt, "update-index", "--fsmonitor")
		gitStatus(t, wt)
		gitStatus(t, wt)
		require.NoError(t, os.WriteFile(filepath.Join(wt, "f"), []byte("edited"), 0o644))
		require.Empty(t, gitStatus(t, wt), "the monitor hides the edit")

		assert.True(t, probeWorktreeDirty(wt))
	})
}

// TestProbeWorktreeDirty_LeavesTheIndex: the probe runs over trees that
// may be someone's work, so it must not write to them.
func TestProbeWorktreeDirty_LeavesTheIndex(t *testing.T) {
	f := newLeftTreeFixture(t)
	wt := f.add(t, "x")
	runGit(t, wt, "update-index", "--force-untracked-cache")
	gitStatus(t, wt)
	index := filepath.Join(filepath.Dir(worktreeLockFile(t, wt)), "index")
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	require.Contains(t, string(before), "UNTR", "fixture: the index has an untracked cache")

	assert.False(t, probeWorktreeDirty(wt))

	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(before, after), "the probe wrote the index")
}

// gitStatus is `git status --porcelain` as the user's settings have it.
func gitStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
	require.NoError(t, err)
	return string(out)
}
