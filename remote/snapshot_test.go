package remote

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
