package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setSessionTmpDir points the global dir at a fresh temp dir whose
// config.json sets session_tmp_dir to value, and returns that global dir.
func setSessionTmpDir(t *testing.T, value string) string {
	t.Helper()
	global := t.TempDir()
	t.Setenv(config.EnvGlobalDir, global)
	require.NoError(t, os.WriteFile(filepath.Join(global, config.ConfigFileName),
		[]byte(`{"session_tmp_dir":"`+value+`"}`), 0o644))
	return global
}

// TestSessionTmpDir_IsStableAndPerSession: a session's temp dir is named
// from its identity alone, so every launch of it, a pause and a daemon
// restart between them, names the same one, and no two sessions share one.
func TestSessionTmpDir_IsStableAndPerSession(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	cfg := filepath.Join(t.TempDir(), "repo", ".loom")
	require.NoError(t, os.MkdirAll(cfg, 0o755))
	other := filepath.Join(t.TempDir(), "repo", ".loom")
	require.NoError(t, os.MkdirAll(other, 0o755))
	at := time.Unix(1700000000, 42)

	dir := SessionTmpDir(cfg, "one", at)

	require.NotEmpty(t, dir)
	assert.Equal(t, dir, SessionTmpDir(cfg, "one", at), "the same session, the same dir")
	assert.Equal(t, SessionTmpRoot(), filepath.Dir(dir), "one segment under the root")
	assert.Regexp(t, `^[0-9a-f]{12}$`, filepath.Base(dir))
	assert.NotEqual(t, dir, SessionTmpDir(cfg, "two", at), "another title")
	assert.NotEqual(t, dir, SessionTmpDir(cfg, "one", at.Add(time.Nanosecond)), "a later session under the same title")
	assert.NotEqual(t, dir, SessionTmpDir(other, "one", at), "another workspace")

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(cfg, link))
	assert.Equal(t, dir, SessionTmpDir(link, "one", at), "two spellings of one config dir")
}

// TestSessionTmpDir_NoneWithoutARoot: with no global dir to hold the root
// there is no temp dir to name, and a launch then names none.
func TestSessionTmpDir_NoneWithoutARoot(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, "relative/dir") // unusable: not absolute
	assert.Empty(t, SessionTmpRoot())
	assert.Empty(t, SessionTmpDir(t.TempDir(), "one", time.Unix(1700000000, 0)))
}

// TestSessionTmpRoot_FollowsTheSetting: the root is <global dir>/tmp until
// session_tmp_dir names another, and a value that can't be used (not
// absolute) keeps the default.
func TestSessionTmpRoot_FollowsTheSetting(t *testing.T) {
	global := t.TempDir()
	t.Setenv(config.EnvGlobalDir, global)
	assert.Equal(t, filepath.Join(global, "tmp"), SessionTmpRoot())

	custom := filepath.Join(t.TempDir(), "scratch")
	setSessionTmpDir(t, custom)
	assert.Equal(t, custom, SessionTmpRoot())

	global = setSessionTmpDir(t, "rel/scratch")
	assert.Equal(t, filepath.Join(global, "tmp"), SessionTmpRoot())
}

// TestSessionTmpEnv: every program is told its temp dir in TMPDIR, with the
// marker a daemon spawned from the session reads; only Claude takes
// CLAUDE_CODE_TMPDIR. No dir, no variables.
func TestSessionTmpEnv(t *testing.T) {
	assert.Nil(t, SessionTmpEnv("", "claude"))
	assert.Equal(t, []string{"TMPDIR=/d", "LOOM_SESSION_TMP=/d"}, SessionTmpEnv("/d", "aider"))
	assert.Equal(t, []string{"TMPDIR=/d", "LOOM_SESSION_TMP=/d", "CLAUDE_CODE_TMPDIR=/d"},
		SessionTmpEnv("/d", "claude --model opus"))
}

// TestLaunchEnv_MakesTheTmpDirOnlyWhenLaunching: a launch makes the
// session's temp dir, private to the user; building a session object for a
// session that already runs makes nothing.
func TestLaunchEnv_MakesTheTmpDirOnlyWhenLaunching(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	inst := &Instance{Title: "tmp", program: "claude", ConfigDir: t.TempDir(), CreatedAt: time.Unix(1700000000, 0)}
	want := SessionTmpDir(inst.ConfigDir, inst.Title, inst.CreatedAt)
	require.NotEmpty(t, want)

	env, err := inst.launchEnv(false)
	require.NoError(t, err)
	assert.Empty(t, env.TmpDir)
	assert.NoDirExists(t, want)

	env, err = inst.launchEnv(true)
	require.NoError(t, err)
	assert.Equal(t, want, env.TmpDir)
	info, err := os.Stat(want)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// TestLaunchEnv_ATmpDirThatCannotBeMadeDoesNotBlockTheLaunch: the agent
// still launches, on the host's temp dir as before.
func TestLaunchEnv_ATmpDirThatCannotBeMadeDoesNotBlockTheLaunch(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	require.NoError(t, os.WriteFile(file, nil, 0o644))
	setSessionTmpDir(t, filepath.Join(file, "below"))
	inst := &Instance{Title: "tmp", program: "claude", ConfigDir: t.TempDir(), CreatedAt: time.Unix(1700000000, 0)}
	require.NotEmpty(t, SessionTmpDir(inst.ConfigDir, inst.Title, inst.CreatedAt), "precondition: there is a dir to fail on")

	env, err := inst.launchEnv(true)

	require.NoError(t, err)
	assert.Empty(t, env.TmpDir)
	assert.Empty(t, SessionTmpEnv(env.TmpDir, env.Program), "and the launch names none")
}

// TestRestart_LaunchesWithItsTmpDir: the tmux session a launch starts
// carries the session's temp dir, which exists by then.
func TestRestart_LaunchesWithItsTmpDir(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	srv := &fakeTmuxServer{}
	inst := &Instance{
		Title:               "restart-tmp",
		Path:                t.TempDir(),
		program:             "claude",
		ConfigDir:           t.TempDir(),
		Status:              Running,
		IsWorkspaceTerminal: true,
		CreatedAt:           time.Unix(1700000000, 0),
	}
	inst.setTmuxSession(tmux.NewSessionWithDeps(inst.Title, "claude", srv, srv.runner()))
	inst.setStarted(true)
	sessionDied(srv)

	require.NoError(t, inst.Restart())

	dir := SessionTmpDir(inst.ConfigDir, inst.Title, inst.CreatedAt)
	require.NotEmpty(t, dir)
	envs := launchEnvs(srv)
	require.Len(t, envs, 1)
	assert.Contains(t, envs[0], "TMPDIR="+dir)
	assert.Contains(t, envs[0], "CLAUDE_CODE_TMPDIR="+dir)
	assert.Contains(t, envs[0], EnvSessionTmp+"="+dir)
	assert.DirExists(t, dir)
}

// TestRecoveryLaunch_NamesTheSessionsTmpDir: a resume or crash restart is
// a launch like any other, and names the same dir the first launch did.
func TestRecoveryLaunch_NamesTheSessionsTmpDir(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	inst := hooksInstance(t, "claude")
	inst.CreatedAt = time.Unix(1700000000, 0)
	dir := SessionTmpDir(inst.ConfigDir, inst.Title, inst.CreatedAt)
	require.NotEmpty(t, dir)

	_, env, err := inst.recoveryLaunch()

	require.NoError(t, err)
	assert.Contains(t, env, "TMPDIR="+dir)
	assert.DirExists(t, dir)
}

// claudeUID is the name of Claude's root under a temp dir.
func claudeUID() string { return fmt.Sprintf("claude-%d", os.Getuid()) }

// tmpDirUnder makes <root>/<name>/ holding a scratch file, and returns the
// dir and the file.
func tmpDirUnder(t *testing.T, root, name string) (dir, scratch string) {
	t.Helper()
	dir = filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	scratch = filepath.Join(dir, "scratch.txt")
	require.NoError(t, os.WriteFile(scratch, []byte("x"), 0o600))
	return dir, scratch
}

// TestRemoveTmpDir_RefusesWhatIsNotADirectChildOfTheRoot: the one deletion
// loom makes of a whole tree may reach a session's own dir and nothing
// else, whatever a caller hands it.
func TestRemoveTmpDir_RefusesWhatIsNotADirectChildOfTheRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "tmp")
	const name = "0123456789ab"
	for _, tc := range []struct {
		what, root, dir string
	}{
		{"the root itself", root, root},
		{"two levels down", root, filepath.Join(root, name, name)},
		{"beside the root", root, filepath.Join(parent, name)},
		{"not a session's name", root, filepath.Join(root, "scratch")},
		{"a name of another length", root, filepath.Join(root, name+"c")},
		{"upper-case hex", root, filepath.Join(root, "0123456789AB")},
		{"an unclean root", root + string(filepath.Separator), filepath.Join(root, name)},
		{"an unclean dir", root, root + "/sub/../" + name},
	} {
		t.Run(tc.what, func(t *testing.T) {
			_, scratch := tmpDirUnder(t, filepath.Dir(filepath.Clean(tc.dir)), filepath.Base(tc.dir))

			kept, err := removeTmpDir(tc.root, tc.dir)

			require.Error(t, err)
			assert.False(t, kept)
			assert.FileExists(t, scratch, "nothing was removed")
		})
	}
	t.Run("a relative root", func(t *testing.T) {
		_, scratch := tmpDirUnder(t, root, name)
		t.Chdir(parent)

		_, err := removeTmpDir("tmp", filepath.Join("tmp", name))

		require.Error(t, err)
		assert.FileExists(t, scratch, "nothing was removed")
	})
	t.Run("a session's own dir goes", func(t *testing.T) {
		dir, _ := tmpDirUnder(t, root, name)

		kept, err := removeTmpDir(root, dir)

		require.NoError(t, err)
		assert.False(t, kept)
		assert.NoDirExists(t, dir)
		assert.DirExists(t, root, "the root stays for the next session")
	})
	t.Run("a dir that is not there is nothing to do", func(t *testing.T) {
		kept, err := removeTmpDir(root, filepath.Join(root, "ba9876543210"))
		require.NoError(t, err)
		assert.False(t, kept)
	})
}

// TestRemoveTmpDir_UnlinksASymlinkAndLeavesItsTarget: a link where the dir
// should be, or inside it, is removed as a link; what it points at is
// someone else's.
func TestRemoveTmpDir_UnlinksASymlinkAndLeavesItsTarget(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tmp")
	require.NoError(t, os.MkdirAll(root, 0o700))
	_, outside := tmpDirUnder(t, t.TempDir(), "elsewhere")

	link := filepath.Join(root, "0123456789ab")
	require.NoError(t, os.Symlink(filepath.Dir(outside), link))
	_, err := removeTmpDir(root, link)
	require.NoError(t, err)
	_, statErr := os.Lstat(link)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the link is gone")
	assert.FileExists(t, outside, "its target is untouched")

	dir, _ := tmpDirUnder(t, root, "ba9876543210")
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(dir, "link")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, claudeUID()), 0o700))
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(dir, claudeUID(), "-linked-cwd")))
	kept, err := removeTmpDir(root, dir)
	require.NoError(t, err)
	assert.False(t, kept, "a link under Claude's root is no directory of Claude's")
	assert.NoDirExists(t, dir)
	assert.FileExists(t, outside, "a link inside the dir is not followed")
}

// TestRemoveTmpDir_RemovesAReadOnlyTree: Go's module cache, which a build
// with GOFLAGS=-modcacherw unset leaves under TMPDIR, makes its
// directories read-only.
func TestRemoveTmpDir_RemovesAReadOnlyTree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tmp")
	dir, _ := tmpDirUnder(t, root, "0123456789ab")
	ro := filepath.Join(dir, "mod", "cache")
	require.NoError(t, os.MkdirAll(ro, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ro, "file.go"), []byte("x"), 0o400))
	require.NoError(t, os.Chmod(ro, 0o500))
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })

	_, err := removeTmpDir(root, dir)

	require.NoError(t, err)
	assert.NoDirExists(t, dir)
}

// TestRemoveTmpDir_KeepsAClaudeRootThatStillHoldsADir: a dir of Claude's
// that no archive took (the archive failed, or it is another cwd's) may be
// the only copy of a scratchpad. It stays; the rest of the dir goes.
func TestRemoveTmpDir_KeepsAClaudeRootThatStillHoldsADir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tmp")

	dir, scratch := tmpDirUnder(t, root, "0123456789ab")
	notes := filepath.Join(dir, claudeUID(), "-some-cwd", "sess-1", "scratchpad", "notes.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notes), 0o700))
	require.NoError(t, os.WriteFile(notes, []byte("plan"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "build", "obj"), 0o700))
	kept, err := removeTmpDir(root, dir)
	require.NoError(t, err)
	assert.True(t, kept)
	assert.FileExists(t, notes, "Claude's dir is kept")
	assert.NoFileExists(t, scratch, "the scratch is gone")
	assert.NoDirExists(t, filepath.Join(dir, "build"))

	gone, _ := tmpDirUnder(t, root, "ba9876543210")
	require.NoError(t, os.MkdirAll(filepath.Join(gone, claudeUID(), ".loom-trash-1-2", "sess-1"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(gone, claudeUID(), ".loom-restore-3"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(gone, claudeUID(), "a-file"), nil, 0o600))
	kept, err = removeTmpDir(root, gone)
	require.NoError(t, err)
	assert.False(t, kept, "only what an archive or restore left behind, which is safe elsewhere")
	assert.NoDirExists(t, gone)
}
