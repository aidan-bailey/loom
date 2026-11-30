package remote

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapIsolate makes git hermetic for one test: no user or system config and
// a fixed identity. A test that wants a config of its own sets
// GIT_CONFIG_GLOBAL again after it.
func snapIsolate(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

// snapGitOut runs git in dir ("" for none) and returns its trimmed output.
func snapGitOut(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	out, err := internalexec.GitCommand(context.Background(), dir, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func snapGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := snapGitOut(t, dir, args...)
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return out
}

func snapWrite(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
}

func snapRead(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(b)
}

// snapRepo makes a repo in a temp dir whose first commit holds files.
func snapRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	snapIsolate(t)
	dir := t.TempDir()
	snapGit(t, "", "init", "-q", "-b", "main", dir)
	for rel, body := range files {
		snapWrite(t, dir, rel, body)
	}
	snapGit(t, dir, "add", "-A")
	snapGit(t, dir, "commit", "-q", "-m", "first")
	return dir
}

// snapCommit commits everything in dir and returns the new HEAD.
func snapCommit(t *testing.T, dir, msg string) string {
	t.Helper()
	snapGit(t, dir, "add", "-A")
	snapGit(t, dir, "commit", "-q", "-m", msg)
	return snapGit(t, dir, "rev-parse", "HEAD")
}

func TestHeldCommit(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	ctx := context.Background()

	absent := filepath.Join(t.TempDir(), "nope")
	notARepo := t.TempDir()
	for _, dir := range []string{absent, notARepo, src} {
		got, err := HeldCommit(ctx, dir, nil)
		require.NoError(t, err, dir)
		assert.Equal(t, "", got, "%s holds nothing", dir)
	}

	head := snapGit(t, src, "rev-parse", "HEAD")
	snapGit(t, src, "update-ref", "refs/loom/last", head)
	got, err := HeldCommit(ctx, src, nil)
	require.NoError(t, err)
	assert.Equal(t, head, got)
}

// snapAge sets the modification time of dir's file rel to long ago, which
// makes its index entry stat-dirty though its content is unchanged.
func snapAge(t *testing.T, dir, rel string) {
	t.Helper()
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(filepath.Join(dir, filepath.FromSlash(rel)), old, old))
}

// snapIndex is the bytes of dir's real index.
func snapIndex(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	require.NoError(t, err)
	return b
}

// snapLoose is how many loose objects dir's repo holds: it grows when
// something is hashed into it.
func snapLoose(t *testing.T, dir string) int {
	t.Helper()
	fields := strings.Fields(snapGit(t, dir, "count-objects"))
	require.NotEmpty(t, fields)
	n, err := strconv.Atoi(fields[0])
	require.NoError(t, err)
	return n
}

func TestTakeSnapshot_BundleAgainstWhatTheWorkerHolds(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	c1 := snapGit(t, src, "rev-parse", "HEAD")
	snapWrite(t, src, "a.txt", "two\n")
	c2 := snapCommit(t, src, "two")
	snapWrite(t, src, "a.txt", "three\n")
	c3 := snapCommit(t, src, "three")

	tests := []struct {
		name   string
		have   string
		bundle bool // a bundle is written
		full   bool // and it needs nothing the worker lacks
	}{
		{"the worker holds nothing", "", true, true},
		{"the worker holds HEAD", c3, false, false},
		{"the worker holds an older commit", c1, true, false},
		{"the repo does not know what the worker holds", strings.Repeat("a", 40), true, true},
		{"what the worker holds is not a commit ID", "--output=x", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "source", "1")
			s, err := TakeSnapshot(context.Background(), src, tt.have, nil, out)
			require.NoError(t, err)
			assert.Equal(t, c3, s.Commit)
			assert.Equal(t, filepath.Join(out, "changes.patch"), s.Patch)
			assert.FileExists(t, s.Patch)
			if !tt.bundle {
				assert.Empty(t, s.Bundle)
				assert.NoFileExists(t, filepath.Join(out, "head.bundle"))
				return
			}
			require.Equal(t, filepath.Join(out, "head.bundle"), s.Bundle)
			// A bundle that leaves out what the worker holds lists it as a
			// prerequisite, which a repo without it cannot verify.
			empty := t.TempDir()
			snapGit(t, empty, "init", "-q")
			_, err = snapGitOut(t, empty, "bundle", "verify", s.Bundle)
			if tt.full {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}

	t.Run("HEAD is behind what the worker holds", func(t *testing.T) {
		snapGit(t, src, "checkout", "-q", "--detach", c2)
		out := filepath.Join(t.TempDir(), "source", "1")
		s, err := TakeSnapshot(context.Background(), src, c3, nil, out)
		require.NoError(t, err)
		assert.Equal(t, c2, s.Commit)
		assert.Empty(t, s.Bundle)
		assert.NoFileExists(t, filepath.Join(out, "head.bundle"))
	})
}

func TestTakeSnapshot_PatchHoldsEveryUncommittedChange(t *testing.T) {
	src := snapRepo(t, map[string]string{
		".gitignore": "target/\n",
		"a.txt":      "one\n",
		"dir/b.txt":  "bee\n",
		"c.txt":      "cee\n",
	})
	// modified, deleted, untracked, untracked and binary, ignored, staged
	snapWrite(t, src, "a.txt", "two\n")
	require.NoError(t, os.Remove(filepath.Join(src, "dir", "b.txt")))
	snapWrite(t, src, "new.txt", "fresh\n")
	bin := []byte{0, 1, 2, 255, 254, 0, 7}
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin.dat"), bin, 0o644))
	snapWrite(t, src, "target/out", "built\n")
	snapWrite(t, src, "c.txt", "staged\n")
	snapGit(t, src, "add", "c.txt")

	out := filepath.Join(t.TempDir(), "source", "1")
	s, err := TakeSnapshot(context.Background(), src, "", nil, out)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(out, "index.tmp"), "the temporary index is removed")

	// The patch applies to a clean clone of HEAD and rebuilds the tree.
	clone := filepath.Join(t.TempDir(), "clone")
	snapGit(t, "", "clone", "-q", src, clone)
	snapGit(t, clone, "apply", "--binary", s.Patch)
	assert.Equal(t, "two\n", snapRead(t, clone, "a.txt"))
	assert.NoFileExists(t, filepath.Join(clone, "dir", "b.txt"))
	assert.Equal(t, "fresh\n", snapRead(t, clone, "new.txt"))
	got, err := os.ReadFile(filepath.Join(clone, "bin.dat"))
	require.NoError(t, err)
	assert.Equal(t, bin, got)
	assert.Equal(t, "staged\n", snapRead(t, clone, "c.txt"))
	assert.NoFileExists(t, filepath.Join(clone, "target", "out"), "an ignored file is not shipped")
}

// Git trusts an index entry whose stat data matches unless the entry is as
// new as the index file, so an edit of the same size in the clock tick of the
// index's write is told apart only by the index's time: the copy keeps it.
func TestSeedIndex_KeepsTheRealIndexsModTime(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	real := filepath.Join(src, ".git", "index")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(real, old, old))

	idx := filepath.Join(t.TempDir(), "index")
	require.NoError(t, seedIndex(ctx, src, snapGit(t, src, "rev-parse", "HEAD"), idx, nil))
	fi, err := os.Stat(idx)
	require.NoError(t, err)
	assert.True(t, fi.ModTime().Equal(old), "the copy is dated %s, the index %s", fi.ModTime(), old)
}

func TestTakeSnapshot_LeavesTheRealIndexAlone(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n", "b.txt": "bee\n"})
	// a modified file, a staged one and an untracked one
	snapWrite(t, src, "a.txt", "two\n")
	snapWrite(t, src, "staged.txt", "s\n")
	snapGit(t, src, "add", "staged.txt")
	snapWrite(t, src, "new.txt", "fresh\n")
	// and an unchanged one whose stat data no longer matches its index entry,
	// which a porcelain git command refreshes by rewriting the index
	snapAge(t, src, "b.txt")
	before := snapIndex(t, src)

	out := filepath.Join(t.TempDir(), "source", "1")
	s, err := TakeSnapshot(context.Background(), src, "", nil, out)
	require.NoError(t, err)

	assert.Equal(t, before, snapIndex(t, src), "the checkout's index is byte for byte what it was")
	assert.Equal(t, "staged.txt", snapGit(t, src, "diff", "--cached", "--name-only"), "only what the user staged is staged")
	assert.NoFileExists(t, filepath.Join(src, ".git", "index.lock"))
	patch, err := os.ReadFile(s.Patch)
	require.NoError(t, err)
	for _, name := range []string{"a.txt", "staged.txt", "new.txt"} {
		assert.Contains(t, string(patch), name, "the patch still holds %s", name)
	}
	assert.NotContains(t, string(patch), "b.txt", "a file whose content did not change is not in the patch")
}

func TestTakeSnapshot_ASecretFileRefusesTheJobBeforeAnythingIsWritten(t *testing.T) {
	src := snapRepo(t, map[string]string{".gitignore": "ignored.pem\n", "a.txt": "one\n"})
	snapWrite(t, src, ".env", "TOKEN=1\n")
	snapWrite(t, src, "cfg/id_rsa", "k\n")
	// ignored, so never listed
	snapWrite(t, src, "ignored.pem", "x\n")
	snapWrite(t, src, "mine.secret", "x\n")
	out := filepath.Join(t.TempDir(), "source", "1")
	ctx := context.Background()
	index, loose := snapIndex(t, src), snapLoose(t, src)

	_, err := TakeSnapshot(ctx, src, "", nil, out)
	var sfe *SecretFileError
	require.ErrorAs(t, err, &sfe)
	assert.Equal(t, ".env", sfe.Path)
	assert.EqualError(t, err, "a file looks like a secret: .env")
	assert.NoDirExists(t, out, "nothing is written for a refused job")
	assert.Equal(t, loose, snapLoose(t, src), "nothing is hashed for a refused job")
	assert.Equal(t, index, snapIndex(t, src))

	// A workspace's own pattern adds to the defaults.
	require.NoError(t, os.Remove(filepath.Join(src, ".env")))
	require.NoError(t, os.Remove(filepath.Join(src, "cfg", "id_rsa")))
	_, err = TakeSnapshot(ctx, src, "", []string{"*.secret"}, out)
	require.ErrorAs(t, err, &sfe)
	assert.Equal(t, "mine.secret", sfe.Path)
	assert.NoDirExists(t, out)

	// With nothing secret left among the untracked files the job is taken,
	// and the ignored .pem is not in the patch.
	require.NoError(t, os.Remove(filepath.Join(src, "mine.secret")))
	s, err := TakeSnapshot(ctx, src, "", []string{"*.secret"}, out)
	require.NoError(t, err)
	patch, err := os.ReadFile(s.Patch)
	require.NoError(t, err)
	assert.NotContains(t, string(patch), "ignored.pem")
}

func TestTakeSnapshot_AStagedSecretFileRefusesTheJob(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	// Staged, so it is not among the untracked files the first check lists,
	// but the patch would carry it.
	snapWrite(t, src, ".env", "TOKEN=1\n")
	snapWrite(t, src, "ok.txt", "fine\n")
	snapGit(t, src, "add", ".env", "ok.txt")
	out := filepath.Join(t.TempDir(), "source", "1")
	ctx := context.Background()

	_, err := TakeSnapshot(ctx, src, "", nil, out)
	var sfe *SecretFileError
	require.ErrorAs(t, err, &sfe)
	assert.Equal(t, ".env", sfe.Path)
	assert.NoDirExists(t, out, "nothing is left behind for a refused job")

	// An ordinary staged file is shipped.
	snapGit(t, src, "rm", "-q", "-f", "--cached", ".env")
	require.NoError(t, os.Remove(filepath.Join(src, ".env")))
	s, err := TakeSnapshot(ctx, src, "", nil, out)
	require.NoError(t, err)
	patch, err := os.ReadFile(s.Patch)
	require.NoError(t, err)
	assert.Contains(t, string(patch), "ok.txt")
}

func TestTakeSnapshot_ANestedRepositoryRefusesTheJob(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	nested := filepath.Join(src, "vendored")
	snapGit(t, "", "init", "-q", "-b", "main", nested)
	snapWrite(t, nested, "x.txt", "x\n")
	snapGit(t, nested, "add", "x.txt")
	snapGit(t, nested, "commit", "-q", "-m", "x")
	out := filepath.Join(t.TempDir(), "source", "1")

	_, err := TakeSnapshot(context.Background(), src, "", nil, out)
	require.ErrorIs(t, err, ErrNestedRepo)
	assert.ErrorContains(t, err, "vendored")
	assert.NoDirExists(t, out, "nothing is left behind for a refused job")
}

func TestTakeSnapshot_ASplitIndexWritesNothingIntoTheCheckout(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	snapGit(t, src, "update-index", "--split-index")
	snapWrite(t, src, "staged.txt", "s\n")
	snapGit(t, src, "add", "staged.txt")
	snapWrite(t, src, "new.txt", "n\n")
	shared := func() string {
		m, err := filepath.Glob(filepath.Join(src, ".git", "sharedindex.*"))
		require.NoError(t, err)
		return strings.Join(m, "\n")
	}
	before := shared()
	require.NotEmpty(t, before, "the checkout's index is split")

	s, err := TakeSnapshot(context.Background(), src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	patch, err := os.ReadFile(s.Patch)
	require.NoError(t, err)
	assert.Contains(t, string(patch), "new.txt")
	assert.Contains(t, string(patch), "staged.txt")
	assert.Equal(t, before, shared(), "no shared index file is added to the checkout's .git")
}

func TestSeedIndex(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	snapWrite(t, src, "staged.txt", "s\n")
	snapGit(t, src, "add", "staged.txt")
	realIdx := snapIndex(t, src)
	commit := snapGit(t, src, "rev-parse", "HEAD")

	t.Run("a copy of the checkout's index", func(t *testing.T) {
		idx := filepath.Join(t.TempDir(), "index.tmp")
		require.NoError(t, seedIndex(ctx, src, commit, idx, []string{"GIT_INDEX_FILE=" + idx}))
		got, err := os.ReadFile(idx)
		require.NoError(t, err)
		assert.Equal(t, realIdx, got, "the staged file and every entry's stat data come along")
		assert.Equal(t, realIdx, snapIndex(t, src), "the checkout's index is only read")
	})

	t.Run("HEAD's tree when the checkout has no index", func(t *testing.T) {
		require.NoError(t, os.Remove(filepath.Join(src, ".git", "index")))
		idx := filepath.Join(t.TempDir(), "index.tmp")
		require.NoError(t, seedIndex(ctx, src, commit, idx, []string{"GIT_INDEX_FILE=" + idx}))
		t.Setenv("GIT_INDEX_FILE", idx)
		assert.Equal(t, "a.txt", snapGit(t, src, "ls-files"))
		assert.NoFileExists(t, filepath.Join(src, ".git", "index"), "no index is made in the checkout")
	})
}

func TestCheckBundleHead(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	c1 := snapGit(t, src, "rev-parse", "HEAD")
	snapWrite(t, src, "a.txt", "two\n")
	c2 := snapCommit(t, src, "two")
	bundle := filepath.Join(t.TempDir(), "head.bundle")
	snapGit(t, src, "bundle", "create", "--quiet", bundle, "HEAD") // made at c2

	require.NoError(t, checkBundleHead(ctx, src, bundle, c2))
	err := checkBundleHead(ctx, src, bundle, c1)
	assert.EqualError(t, err, "HEAD moved during the snapshot")
}

// setCaps lowers the snapshot's bounds for one test.
func setCaps(t *testing.T, bundle, patch int64) {
	t.Helper()
	ob, op := maxBundleBytes, maxPatchBytes
	maxBundleBytes, maxPatchBytes = bundle, patch
	t.Cleanup(func() { maxBundleBytes, maxPatchBytes = ob, op })
}

func TestTakeSnapshot_Caps(t *testing.T) {
	ctx := context.Background()
	big := strings.Repeat("x", 199) + "\n" // 200 bytes

	t.Run("changes over the bound are refused before anything is hashed", func(t *testing.T) {
		setCaps(t, MaxBundleBytes, 100)
		src := snapRepo(t, map[string]string{"a.txt": "one\n"})
		snapWrite(t, src, "big.txt", big)
		out := filepath.Join(t.TempDir(), "source", "1")
		loose := snapLoose(t, src)

		_, err := TakeSnapshot(ctx, src, "", nil, out)
		require.ErrorIs(t, err, ErrTooBig)
		assert.ErrorContains(t, err, "the changes are 200 bytes")
		assert.NoDirExists(t, out)
		assert.Equal(t, loose, snapLoose(t, src), "git add never ran")
	})

	t.Run("changes under the bound are shipped", func(t *testing.T) {
		setCaps(t, MaxBundleBytes, 1000)
		src := snapRepo(t, map[string]string{"a.txt": "one\n"})
		snapWrite(t, src, "big.txt", big)
		out := filepath.Join(t.TempDir(), "source", "1")

		s, err := TakeSnapshot(ctx, src, "", nil, out)
		require.NoError(t, err)
		assert.FileExists(t, s.Patch)
	})

	t.Run("a patch larger than the files it holds is refused and leaves nothing", func(t *testing.T) {
		setCaps(t, MaxBundleBytes, 100)
		src := snapRepo(t, map[string]string{"a.txt": "one\n"})
		raw := make([]byte, 90) // under the bound as a file, over it as a patch
		for i := range raw {
			raw[i] = byte(i*131 + 7)
		}
		require.NoError(t, os.WriteFile(filepath.Join(src, "b.bin"), raw, 0o644))
		out := filepath.Join(t.TempDir(), "source", "1")

		_, err := TakeSnapshot(ctx, src, "", nil, out)
		require.ErrorIs(t, err, ErrTooBig)
		assert.ErrorContains(t, err, "the changes are")
		for _, name := range []string{"changes.patch", "head.bundle", "index.tmp"} {
			assert.NoFileExists(t, filepath.Join(out, name))
		}
	})

	t.Run("a bundle estimated over the bound is refused before it is written", func(t *testing.T) {
		src := snapRepo(t, map[string]string{"a.txt": "one\n"})
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("GIT_TRACE", trace) // git appends each command it runs
		ran := func() string {
			b, err := os.ReadFile(trace)
			require.NoError(t, err)
			return string(b)
		}

		// With room for it the bundle is made, which shows the trace sees it.
		_, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
		require.NoError(t, err)
		require.Contains(t, ran(), "bundle create")
		assert.Contains(t, ran(), "bundle list-heads", "the bundle's HEAD is checked")
		require.NoError(t, os.Remove(trace))

		setCaps(t, 1, MaxPatchBytes)
		out := filepath.Join(t.TempDir(), "source", "2")
		_, err = TakeSnapshot(ctx, src, "", nil, out)
		require.ErrorIs(t, err, ErrTooBig)
		assert.ErrorContains(t, err, "the bundle is")
		assert.NotContains(t, ran(), "bundle create", "no bundle is written for a refused job")
		assert.NoDirExists(t, out)
	})
}

func TestChangedBytes_LeavesTheRealIndexAlone(t *testing.T) {
	src := snapRepo(t, map[string]string{"a.txt": "one\n", "b.txt": "bee\n"})
	// 5 and 6 bytes, and an unchanged file whose stat data is stale
	snapWrite(t, src, "a.txt", "two!\n")
	snapWrite(t, src, "new.txt", "fresh\n")
	snapAge(t, src, "b.txt")
	before := snapIndex(t, src)

	n, err := changedBytes(context.Background(), src, []string{"new.txt"})
	require.NoError(t, err)

	assert.GreaterOrEqual(t, n, int64(11), "the modified and the untracked file are counted")
	assert.Equal(t, before, snapIndex(t, src), "the checkout's index is byte for byte what it was")
	assert.NoFileExists(t, filepath.Join(src, ".git", "index.lock"))
}

func TestBundleEstimate(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	c1 := snapGit(t, src, "rev-parse", "HEAD")
	snapWrite(t, src, "a.txt", "two\n")
	c2 := snapCommit(t, src, "two")

	full, err := bundleEstimate(ctx, src, c2, "")
	require.NoError(t, err)
	incremental, err := bundleEstimate(ctx, src, c2, c1)
	require.NoError(t, err)
	assert.Positive(t, incremental, "the new commit's own objects are counted")
	assert.Greater(t, full, incremental, "what the worker holds is left out of the estimate")
}

func TestCheckBundleSize(t *testing.T) {
	setCaps(t, 10, MaxPatchBytes)
	p := filepath.Join(t.TempDir(), "head.bundle")

	require.NoError(t, os.WriteFile(p, []byte("0123456789"), 0o600))
	assert.NoError(t, checkBundleSize(p), "a bundle at the bound is shipped")

	require.NoError(t, os.WriteFile(p, []byte("0123456789x"), 0o600))
	err := checkBundleSize(p)
	require.ErrorIs(t, err, ErrTooBig)
	assert.ErrorContains(t, err, "the bundle is 11 bytes")
}

// snapVerbs returns a prep that records each git command's subcommand in rec.
func snapVerbs(rec *[]string) func(*exec.Cmd) {
	return func(c *exec.Cmd) {
		args := c.Args[1:]
		for i := 0; i < len(args); i++ {
			if args[i] == "-C" || args[i] == "-c" {
				i++
				continue
			}
			*rec = append(*rec, args[i])
			return
		}
	}
}

func TestApplySnapshot_RoundTrip(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{".gitignore": "target/\n", "a.txt": "one\n", "dir/b.txt": "bee\n"})
	head := snapGit(t, src, "rev-parse", "HEAD")
	snapWrite(t, src, "a.txt", "two\n")
	require.NoError(t, os.Remove(filepath.Join(src, "dir", "b.txt")))
	snapWrite(t, src, "new.txt", "fresh\n")
	bin := []byte{0, 1, 2, 255, 254, 0, 7}
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin.dat"), bin, 0o644))
	snapWrite(t, src, "target/out", "built\n")

	s, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	dst := filepath.Join(t.TempDir(), "work", "repo-1234") // neither level exists yet
	require.NoError(t, ApplySnapshot(ctx, dst, s, nil))

	assert.Equal(t, "two\n", snapRead(t, dst, "a.txt"))
	assert.NoFileExists(t, filepath.Join(dst, "dir", "b.txt"))
	assert.Equal(t, "fresh\n", snapRead(t, dst, "new.txt"))
	got, err := os.ReadFile(filepath.Join(dst, "bin.dat"))
	require.NoError(t, err)
	assert.Equal(t, bin, got)
	assert.NoFileExists(t, filepath.Join(dst, "target", "out"))
	held, err := HeldCommit(ctx, dst, nil)
	require.NoError(t, err)
	assert.Equal(t, head, held)
}

func TestApplySnapshot_AnIgnoredBuildSurvivesAndTheLastJobsLeftoversGo(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{".gitignore": "target/\n", "a.txt": "one\n"})
	dst := filepath.Join(t.TempDir(), "w")
	first, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	require.NoError(t, ApplySnapshot(ctx, dst, first, nil))

	// the worker's own build output, and a file the last job left that is not ignored
	snapWrite(t, dst, "target/artifact", "keep\n")
	snapWrite(t, dst, "stray.txt", "x\n")

	snapWrite(t, src, "a.txt", "two\n")
	c2 := snapCommit(t, src, "two")
	snapWrite(t, src, "extra.txt", "e\n")
	held, err := HeldCommit(ctx, dst, nil)
	require.NoError(t, err)
	second, err := TakeSnapshot(ctx, src, held, nil, filepath.Join(t.TempDir(), "source", "2"))
	require.NoError(t, err)
	require.NotEmpty(t, second.Bundle, "the worker lacks c2, so it is sent a bundle")
	snapGit(t, dst, "bundle", "verify", second.Bundle) // the incremental bundle fits what the worker holds

	require.NoError(t, ApplySnapshot(ctx, dst, second, nil))
	assert.Equal(t, "two\n", snapRead(t, dst, "a.txt"))
	assert.Equal(t, "e\n", snapRead(t, dst, "extra.txt"))
	assert.NoFileExists(t, filepath.Join(dst, "stray.txt"), "git clean -fd removes an untracked file")
	assert.Equal(t, "keep\n", snapRead(t, dst, "target/artifact"), "an ignored file survives: no -x")
	held, err = HeldCommit(ctx, dst, nil)
	require.NoError(t, err)
	assert.Equal(t, c2, held)
}

func TestApplySnapshot_ChecksOutOverADirtyTrackedFile(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	dst := filepath.Join(t.TempDir(), "w")
	first, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	require.NoError(t, ApplySnapshot(ctx, dst, first, nil))

	snapWrite(t, dst, "a.txt", "dirty\n") // what the last job's patch left behind
	snapWrite(t, src, "a.txt", "two\n")
	snapCommit(t, src, "two")
	held, err := HeldCommit(ctx, dst, nil)
	require.NoError(t, err)
	second, err := TakeSnapshot(ctx, src, held, nil, filepath.Join(t.TempDir(), "source", "2"))
	require.NoError(t, err)

	require.NoError(t, ApplySnapshot(ctx, dst, second, nil))
	assert.Equal(t, "two\n", snapRead(t, dst, "a.txt"))
}

func TestApplySnapshot_EveryGitCommandGoesThroughPrep(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	snapWrite(t, src, "a.txt", "two\n")
	s, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	require.NotEmpty(t, s.Bundle)
	dst := filepath.Join(t.TempDir(), "w")

	var verbs []string
	require.NoError(t, ApplySnapshot(ctx, dst, s, snapVerbs(&verbs)))
	assert.Equal(t, []string{"init", "fetch", "checkout", "reset", "clean", "apply", "update-ref"}, verbs)

	verbs = nil
	held, err := HeldCommit(ctx, dst, snapVerbs(&verbs))
	require.NoError(t, err)
	assert.Equal(t, s.Commit, held)
	assert.Equal(t, []string{"rev-parse"}, verbs)

	verbs = nil
	_, err = HeldCommit(ctx, filepath.Join(t.TempDir(), "nope"), snapVerbs(&verbs))
	require.NoError(t, err)
	assert.Empty(t, verbs, "no checkout, no git")
}

func TestApplySnapshot_SkipsWhatIsEmpty(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	head := snapGit(t, src, "rev-parse", "HEAD")
	first, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	dst := filepath.Join(t.TempDir(), "w")
	require.NoError(t, ApplySnapshot(ctx, dst, first, nil))

	held, err := TakeSnapshot(ctx, src, head, nil, filepath.Join(t.TempDir(), "source", "2"))
	require.NoError(t, err)
	require.Empty(t, held.Bundle)
	fi, err := os.Stat(held.Patch)
	require.NoError(t, err)
	require.Zero(t, fi.Size())

	for name, s := range map[string]Snapshot{
		"an empty patch file": held,
		"no patch":            {Commit: head},
	} {
		var verbs []string
		require.NoError(t, ApplySnapshot(ctx, dst, s, snapVerbs(&verbs)), name)
		assert.Equal(t, []string{"checkout", "reset", "clean", "update-ref"}, verbs, name)
	}
}

func TestApplySnapshot_RefusesACommitThatIsNotAnID(t *testing.T) {
	var verbs []string
	err := ApplySnapshot(context.Background(), filepath.Join(t.TempDir(), "w"), Snapshot{Commit: "--detach"}, snapVerbs(&verbs))
	require.Error(t, err)
	assert.Empty(t, verbs, "git never ran")
}

func TestApplySnapshot_ACancelledRunReportsTheContext(t *testing.T) {
	snapIsolate(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	slow := func(c *exec.Cmd) { c.Path, c.Args = "/bin/sh", []string{"sh", "-c", "exec sleep 30"} }

	err := ApplySnapshot(ctx, filepath.Join(t.TempDir(), "w"), Snapshot{Commit: strings.Repeat("a", 40)}, slow)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestTakeSnapshot_TheUsersDiffConfigChangesNothing(t *testing.T) {
	ctx := context.Background()
	src := snapRepo(t, map[string]string{"a.txt": "one\n"})
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(cfg, []byte("[diff]\n\tnoprefix = true\n\tmnemonicPrefix = true\n\texternal = /bin/false\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	snapWrite(t, src, "a.txt", "two\n")
	snapWrite(t, src, "new.txt", "fresh\n")

	s, err := TakeSnapshot(ctx, src, "", nil, filepath.Join(t.TempDir(), "source", "1"))
	require.NoError(t, err)
	dst := filepath.Join(t.TempDir(), "w")
	require.NoError(t, ApplySnapshot(ctx, dst, s, nil))
	assert.Equal(t, "two\n", snapRead(t, dst, "a.txt"))
	assert.Equal(t, "fresh\n", snapRead(t, dst, "new.txt"))
}
