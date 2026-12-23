package session

import (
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
