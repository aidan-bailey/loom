package session

import (
	"errors"
	"fmt"
	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/aidan-bailey/loom/session/tmux"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePtyFactory is a minimal PtyFactory that does not actually start a
// pseudo-terminal. Start returns an open /dev/null handle so callers can
// safely close it without errors, and Close is a no-op. This avoids
// depending on the tmux package's internal test-only mock.
type fakePtyFactory struct {
	t *testing.T
}

func (f fakePtyFactory) Start(cmd *exec.Cmd) (*os.File, error) {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		f.t.Fatalf("fakePtyFactory: opening /dev/null: %v", err)
	}
	return devNull, nil
}

func (f fakePtyFactory) Close() {}

// newTestStartedInstance returns an Instance that reports isStarted()==true
// and owns a mock-backed tmux.Session whose Close() can be called safely
// any number of times. No git worktree is attached; the instance is
// marked as a workspace terminal so Kill() skips the gitWorktree branch.
func newTestStartedInstance(t *testing.T) *Instance {
	t.Helper()

	ptyFactory := fakePtyFactory{t: t}
	cmdExec := cmd_test.MockCmdExec{
		RunFunc:    func(c *exec.Cmd) error { return nil },
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	ts := tmux.NewSessionWithDeps("kill-test", "true", ptyFactory, cmdExec)

	inst := &Instance{
		Title:               "kill-test",
		Path:                t.TempDir(), // a workspace terminal's repository
		Status:              Running,
		IsWorkspaceTerminal: true, // skip worktree cleanup path
	}
	inst.setTmuxSession(ts)
	inst.setStarted(true)
	return inst
}

// TestInstance_KillIsIdempotent ensures Kill can be called safely twice
// (INST-05). The second call should be a no-op.
func TestInstance_KillIsIdempotent(t *testing.T) {
	inst := newTestStartedInstance(t)

	assert.NoError(t, inst.Kill())
	// Second Kill should not panic or return an error.
	assert.NoError(t, inst.Kill())

	assert.False(t, inst.isStarted(), "Kill should clear the started flag")
	assert.Nil(t, inst.getTmuxSession(), "Kill should nil out the tmux session")
}

// newTestPausableInstance builds an Instance backed by a real git repo
// and worktree plus a mock-backed tmux.Session. Used by F9 tests to
// exercise Pause/Resume end-to-end with a controllable saveState hook.
func newTestPausableInstance(t *testing.T) *Instance {
	t.Helper()
	return newTestPausableInstanceWithExec(t, cmd_test.MockCmdExec{
		RunFunc:    func(c *exec.Cmd) error { return nil },
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	})
}

// newTestPausableInstanceWithExec is newTestPausableInstance with the tmux
// command runner injected, so a test can make individual tmux subcommands
// (kill-session, has-session) fail or succeed independently of each other.
func newTestPausableInstanceWithExec(t *testing.T, cmdExec cmd_test.MockCmdExec) *Instance {
	t.Helper()

	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	repoDir := filepath.Join(tmpDir, "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0755))

	runInRepo := func(args ...string) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%v failed: %s", args, string(out))
	}
	runInRepo("git", "init", "-b", "main")
	runInRepo("git", "config", "user.email", "test@example.com")
	runInRepo("git", "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi"), 0644))
	runInRepo("git", "add", ".")
	runInRepo("git", "commit", "-m", "init")

	branchName := "pause-test-branch"
	worktreePath := filepath.Join(configDir, "worktrees", branchName+"_fixture")
	require.NoError(t, os.MkdirAll(filepath.Dir(worktreePath), 0755))
	runInRepo("git", "worktree", "add", "-b", branchName, worktreePath)
	// A real base commit, as Start records one, so diff and resume paths
	// see what a started session carries.
	baseOut, err := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	baseSHA := strings.TrimSpace(string(baseOut))

	gw := git.NewGitWorktreeFromStorage(repoDir, worktreePath, "pause-test", branchName, baseSHA, true, configDir)

	ptyFactory := fakePtyFactory{t: t}
	ts := tmux.NewSessionWithDeps("pause-test", "true", ptyFactory, cmdExec)

	inst := &Instance{
		Title:  "pause-test",
		Status: Running,
	}
	inst.setGitWorktree(gw)
	inst.setTmuxSession(ts)
	inst.setStarted(true)
	return inst
}

// pauseLikeAnOlderBuild leaves inst as a build from before Pause kept the
// worktree left a paused session: files written and stashed (when there
// are any), the agent's session closed, the worktree removed, the status
// Paused. Resume still meets such records after an upgrade.
func pauseLikeAnOlderBuild(t *testing.T, inst *Instance, files map[string]string) *git.GitWorktree {
	t.Helper()
	gw := inst.getGitWorktree()
	dir := gw.GetWorktreePath()
	for name, body := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	if len(files) > 0 {
		sha, err := gw.StashChanges("[loom] stash from an older pause")
		require.NoError(t, err)
		gw.SetStashRef(sha)
	}
	require.NoError(t, inst.getTmuxSession().Close())
	out, err := exec.Command("git", "-C", gw.GetRepoPath(), "worktree", "remove", "--force", dir).CombinedOutput()
	require.NoError(t, err, "worktree remove: %s", out)
	require.NoError(t, inst.TransitionTo(Paused))
	return gw
}

// TestInstance_PausePropagatesSaveStateError is the F9 regression guard
// on the pause side. Before the fix a saveState callback returning an
// error during Pause was logged at Warning and Pause returned nil, so
// callers (and the daemon) believed state was durably persisted when it
// wasn't — a silent divergence between in-memory and on-disk state.
func TestInstance_PausePropagatesSaveStateError(t *testing.T) {
	inst := newTestPausableInstance(t)

	wantErr := errors.New("disk full")
	err := inst.Pause(func() error { return wantErr })

	assert.ErrorIs(t, err, wantErr, "Pause must propagate saveState error")
}

// TestInstance_PauseHappyPathStillReturnsNil keeps the success path
// honest: a saveState that returns nil must not leak spurious errors.
func TestInstance_PauseHappyPathStillReturnsNil(t *testing.T) {
	inst := newTestPausableInstance(t)
	assert.NoError(t, inst.Pause(func() error { return nil }))
	assert.Equal(t, Paused, inst.GetStatus())
}

// TestInstance_ResumePropagatesSaveStateError is the F9 regression
// guard on the resume side. Same failure mode as Pause: the saveState
// error was previously swallowed with a Warning log, masking
// persistence problems behind a successful Resume.
func TestInstance_ResumePropagatesSaveStateError(t *testing.T) {
	inst := newTestPausableInstance(t)
	require.NoError(t, inst.Pause(nil), "precondition: pause succeeds")

	wantErr := errors.New("disk full")
	err := inst.Resume(func() error { return wantErr })

	assert.ErrorIs(t, err, wantErr, "Resume must propagate saveState error")
}

// TestInstance_ResumeSurfacesBranchGoneHint is the F10 regression
// guard on the Resume side. When a paused instance's branch is
// deleted externally (via `git branch -D` or similar) and has no
// origin remote, Resume must return an error that (a) preserves the
// typed `git.ErrBranchGone` sentinel so callers can classify it, and
// (b) tells the operator how to recover — by killing the instance,
// not by mystery-debugging a "failed to setup git worktree" blob.
func TestInstance_ResumeSurfacesBranchGoneHint(t *testing.T) {
	inst := newTestPausableInstance(t)
	// The branch-gone hint comes from the rebuild, which only a tree-less
	// record reaches; a kept tree holds the branch checked out, so git
	// would refuse to delete it.
	pauseLikeAnOlderBuild(t, inst, nil)

	// Simulate the user running `git branch -D <branch>` out-of-band.
	gw := inst.getGitWorktree()
	cmd := exec.Command("git", "-C", gw.GetRepoPath(), "branch", "-D", gw.GetBranchName())
	out, cmdErr := cmd.CombinedOutput()
	require.NoError(t, cmdErr, "precondition: branch delete: %s", string(out))

	err := inst.Resume(func() error { return nil })

	require.Error(t, err)
	assert.ErrorIs(t, err, git.ErrBranchGone, "typed sentinel must propagate so UI can classify")
	assert.Contains(t, err.Error(), "kill", "Resume error must hint the kill-to-recover affordance")
}

// TestInstance_ResumeRestoresAnOlderPausesStash: a session paused by a
// build from before Pause kept the worktree has no tree on disk and its
// uncommitted work in a stash. Resume rebuilds the tree from the branch and
// re-applies the stash, for both change classes `git stash` treats
// differently (a tracked modification and an untracked file), and clears
// the reference.
func TestInstance_ResumeRestoresAnOlderPausesStash(t *testing.T) {
	inst := newTestPausableInstance(t)
	gw := pauseLikeAnOlderBuild(t, inst, map[string]string{
		"README.md": "uncommitted\n",
		"new.txt":   "untracked\n",
	})
	require.NotEmpty(t, gw.GetStashRef())
	require.NoDirExists(t, gw.GetWorktreePath())

	require.NoError(t, inst.Resume(nil))

	assert.Empty(t, gw.GetStashRef(), "Resume must clear StashRef after a clean apply")
	dirty, err := os.ReadFile(filepath.Join(gw.GetWorktreePath(), "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "uncommitted\n", string(dirty))
	untracked, err := os.ReadFile(filepath.Join(gw.GetWorktreePath(), "new.txt"))
	require.NoError(t, err)
	assert.Equal(t, "untracked\n", string(untracked))
}

// TestInstance_StashRefSurvivesSnapshotRoundTrip guards the disk
// round-trip of a pending stash (left by an older build's pause): a Paused
// instance's StashRef must persist through ToInstanceData →
// FromInstanceData, or a restart of loom itself would lose track of a
// pending stash.
func TestInstance_StashRefSurvivesSnapshotRoundTrip(t *testing.T) {
	inst := newTestPausableInstance(t)
	gw := pauseLikeAnOlderBuild(t, inst, map[string]string{"dirty.txt": "uncommitted\n"})
	wantSha := gw.GetStashRef()
	require.NotEmpty(t, wantSha)

	data := inst.ToInstanceData()
	assert.Equal(t, wantSha, data.Worktree.StashRef)

	restored, err := FromInstanceData(data, "")
	require.NoError(t, err)
	restoredGw, err := restored.GetGitWorktree()
	require.NoError(t, err)
	assert.Equal(t, wantSha, restoredGw.GetStashRef())
}

// TestInstance_KillDropsLeftoverStash guards against a pending stash (an
// older build's pause left one) leaking on the shared refs/stash stack
// forever when the user kills it (D) instead of resuming. Its commit, often
// the only copy of the work, moves to a killed ref first, which the kill's
// notice names.
func TestInstance_KillDropsLeftoverStash(t *testing.T) {
	inst := newTestPausableInstance(t)
	gw := pauseLikeAnOlderBuild(t, inst, map[string]string{"dirty.txt": "uncommitted\n"})
	repoPath, stash := gw.GetRepoPath(), gw.GetStashRef()
	require.NotEmpty(t, stash)

	// Kill needs isStarted()==true, which Pause leaves it as (the
	// instance is Paused, not un-started).
	lines := noticeLines(t, inst.Kill())

	ref, sha := onlyRef(t, repoPath)
	assert.Equal(t, stash, sha)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "kept pause-test's paused stash as "+ref)

	out, err := exec.Command("git", "-C", repoPath, "stash", "list").CombinedOutput()
	require.NoError(t, err)
	assert.Empty(t, strings.TrimSpace(string(out)), "Kill must drop a leftover stash, not leak it")
}

// TestInstance_PauseClosesTerminalPaneSession: the terminal pane runs its
// own tmux session ("term_<title>") decoupled from Instance, keyed only by
// title. A pause stops everything the session runs, whichever caller asked
// for it (core.Model.Pause, a Lua inst:pause(), `loom session pause`), and
// a shell left alive under a Paused row has no client to show it.
func TestInstance_PauseClosesTerminalPaneSession(t *testing.T) {
	inst := newTestPausableInstance(t)

	// The shell runs in the worktree, as ui.TerminalPane starts it, and
	// tmux lists it there: a shell started elsewhere is not the record's.
	terminal := tmux.ToLoomTmuxName(tmux.TerminalSessionName(inst.Title)) + "\t" + inst.getGitWorktree().GetWorktreePath() + "\n"
	var killedSessions []string
	inst.getTmuxSession().SetCmdExecForTest(cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "kill-session" {
				// Killed by exact match: -t =<name> (tmux.SessionTarget).
				killedSessions = append(killedSessions, strings.TrimPrefix(c.Args[len(c.Args)-1], "="))
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte(terminal), nil },
	})

	require.NoError(t, inst.Pause(nil))

	wantTerminalSession := tmux.ToLoomTmuxName(tmux.TerminalSessionName(inst.Title))
	assert.Contains(t, killedSessions, wantTerminalSession,
		"Pause must kill the terminal pane's tmux session")
}

// TestInstance_KillClosesTerminalPaneSession mirrors
// TestInstance_PauseClosesTerminalPaneSession for Kill(), which also
// removes the worktree (via gitWorktree.Cleanup) and must not leave an
// orphaned terminal-pane tmux session behind.
func TestInstance_KillClosesTerminalPaneSession(t *testing.T) {
	inst := newTestStartedInstance(t)

	// A workspace terminal's shell runs in its repository, as
	// ui.TerminalPane starts it, and tmux lists it there.
	terminal := tmux.ToLoomTmuxName(tmux.TerminalSessionName(inst.Title)) + "\t" + inst.Path + "\n"
	var killedSessions []string
	inst.getTmuxSession().SetCmdExecForTest(cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "kill-session" {
				// Killed by exact match: -t =<name> (tmux.SessionTarget).
				killedSessions = append(killedSessions, strings.TrimPrefix(c.Args[len(c.Args)-1], "="))
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte(terminal), nil },
	})

	require.NoError(t, inst.Kill())

	wantTerminalSession := tmux.ToLoomTmuxName(tmux.TerminalSessionName(inst.Title))
	assert.Contains(t, killedSessions, wantTerminalSession,
		"Kill must kill the terminal pane's tmux session so it doesn't leak")
}

// TestInstance_StartIsIdempotent verifies Start is a no-op on an
// already-started instance (INST-04). A second Start must not replace
// the tmux session and orphan the first.
func TestInstance_StartIsIdempotent(t *testing.T) {
	inst := newTestStartedInstance(t) // already started once

	// Capture current tmuxSession pointer.
	firstSession := inst.getTmuxSession()
	assert.NotNil(t, firstSession)

	// Second Start should not create a new tmux session.
	assert.NoError(t, inst.Start(true))
	assert.Same(t, firstSession, inst.getTmuxSession(),
		"Start should not replace the tmux session if already started")
}

// TestInstance_RestartProceedsPastIdempotencyGuard is the regression
// guard for the workspace-terminal restart loop. When a workspace
// terminal's tmux session died externally, the tick handler called
// Start(true), which silently returned nil because reserveStart sees
// i.started=true and bails. Result: thousands of "tmux_died_restarting"
// warnings per minute with no actual restart. Restart() must clear the
// started flag so Start's actual code path runs.
func TestInstance_RestartProceedsPastIdempotencyGuard(t *testing.T) {
	var hasSessionCalls int
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "has-session" {
				hasSessionCalls++
				if hasSessionCalls == 1 {
					// First check inside tmux.Start: report no session so
					// Start does not bail with "already exists".
					return fmt.Errorf("no such session")
				}
				// Polling loop after new-session: session is now alive.
				return nil
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	ptyFactory := fakePtyFactory{t: t}
	ts := tmux.NewSessionWithDeps("restart-test", "true", ptyFactory, cmdExec)

	inst := &Instance{
		Title:               "restart-test",
		Path:                t.TempDir(),
		program:             "true",
		Status:              Running,
		IsWorkspaceTerminal: true,
	}
	inst.setTmuxSession(ts)
	inst.setStarted(true)

	// Baseline: Start(true) on an already-started instance is a no-op
	// (the bug being fixed). No tmux commands fire.
	require.NoError(t, inst.Start(true))
	require.Equal(t, 0, hasSessionCalls, "Start(true) must silently no-op when started=true")

	// Restart() must reset the guard and actually invoke Start's tmux flow.
	require.NoError(t, inst.Restart())
	assert.Greater(t, hasSessionCalls, 0,
		"Restart must execute Start's tmux flow, not silently no-op")
	assert.True(t, inst.isStarted(),
		"Restart should leave the instance in a started state on success")
}

// TestInstance_StartFailsClosedEvenWithAPresetSession pins that Start's
// account check runs unconditionally, not only when it also has to build
// a fresh tmux session (ts == nil). Restart pre-builds ts with
// WithProgramEnv and then calls Start(true) to launch it — if the account
// check lived only inside the ts == nil branch, a preset session would
// silently bypass it and launch on a gone account.
func TestInstance_StartFailsClosedEvenWithAPresetSession(t *testing.T) {
	withAccountDirs(t, nil)
	cmdExec := cmd_test.MockCmdExec{
		RunFunc:    func(c *exec.Cmd) error { return nil },
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	ts := tmux.NewSessionWithDeps("preset-session", "claude", fakePtyFactory{t: t}, cmdExec)

	inst := &Instance{
		Title:               "preset-session",
		Path:                t.TempDir(),
		program:             "claude",
		Status:              Ready,
		IsWorkspaceTerminal: true,
	}
	inst.setTmuxSession(ts)
	inst.SetAccount("gone")

	err := inst.Start(true)

	var missing *MissingAccountError
	require.True(t, errors.As(err, &missing), "a preset tmux session must not bypass the account check")
	assert.False(t, inst.Started())
}

// recordingPtyFactory is fakePtyFactory that also records the program
// every `tmux new-session` is started with (its last argument).
type recordingPtyFactory struct {
	fakePtyFactory
	programs *[]string
}

func (f recordingPtyFactory) Start(cmd *exec.Cmd) (*os.File, error) {
	if cmd_test.TmuxSubcommand(cmd.Args) == "new-session" {
		*f.programs = append(*f.programs, cmd.Args[len(cmd.Args)-1])
	}
	return f.fakePtyFactory.Start(cmd)
}

// TestInstance_RestartIsARealLaunch guards the workspace-terminal
// auto-restart of a Claude session. Restart used to reuse the dead
// session object and its old command, so the new Claude process kept
// the previous launch's tracker, launch ID and hooks folder, and a
// session restored after a loom restart (built from the bare program)
// relaunched with no hooks and no loom context at all.
func TestInstance_RestartIsARealLaunch(t *testing.T) {
	configDir := t.TempDir()
	require.NoError(t, WriteLoomContextFiles(configDir, false))
	SetLoomContextEnabled(configDir, true)

	var hasSessionCalls int
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "has-session" {
				hasSessionCalls++
				if hasSessionCalls == 1 {
					return fmt.Errorf("no such session")
				}
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	var programs []string
	ptyFactory := recordingPtyFactory{fakePtyFactory: fakePtyFactory{t: t}, programs: &programs}

	inst := &Instance{
		Title:               "restart-hooks",
		Path:                t.TempDir(),
		program:             "claude",
		ConfigDir:           configDir,
		Status:              Running,
		IsWorkspaceTerminal: true,
	}
	// As restored after a loom restart: the session object was built
	// from the bare program.
	inst.setTmuxSession(tmux.NewSessionWithDeps(inst.Title, inst.Program(), ptyFactory, cmdExec))
	inst.setStarted(true)
	require.True(t, inst.ApplyHookScan(HookScanResult{LaunchID: "0123456789abcdef", Replayed: true,
		Events: []hooks.Event{{Name: hooks.EventSubagentStart, AgentID: "a1", TranscriptPath: "/p/s.jsonl"}},
		Meta:   map[string]subagent.Meta{"a1": {AgentType: "Explore"}}}))
	require.Len(t, inst.Subagents(), 1)
	adopted := inst.hookLaunchID

	require.NoError(t, inst.Restart())

	assert.Empty(t, inst.Subagents(), "the dead process's rows must not survive a restart")
	dir := SubagentHooksDir(inst.ConfigDir, inst.Title)
	stored, err := os.ReadFile(filepath.Join(dir, "launch-id"))
	require.NoError(t, err)
	assert.NotEqual(t, adopted, inst.hookLaunchID)
	assert.Equal(t, string(stored), inst.hookLaunchID)
	settings := hooks.SettingsPath(dir)
	assert.FileExists(t, settings)
	require.Len(t, programs, 1, "Restart must start exactly one new tmux session")
	assert.Contains(t, programs[0], "--settings '"+settings+"'")
	assert.Contains(t, programs[0],
		"--append-system-prompt-file '"+filepath.Join(configDir, loomContextFileWorkspace)+"'")
}

// TestInstance_RestartUsesAFreshlyResolvedAccountEnv pins that Restart
// resolves the account's env fresh at restart time rather than carrying
// over whatever the dead session object happened to be built with — the
// account may have been chosen (or changed) since.
func TestInstance_RestartUsesAFreshlyResolvedAccountEnv(t *testing.T) {
	dir := t.TempDir()
	withAccountDirs(t, map[string]string{"max-2": dir})
	var hasSessionCalls int
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "has-session" {
				hasSessionCalls++
				if hasSessionCalls == 1 {
					return fmt.Errorf("no such session")
				}
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	// Built with no account env at all.
	ts := tmux.NewSessionWithDeps("restart-env", "claude", fakePtyFactory{t: t}, cmdExec)

	inst := &Instance{
		Title:               "restart-env",
		Path:                t.TempDir(),
		program:             "claude",
		Status:              Running,
		IsWorkspaceTerminal: true,
	}
	inst.setTmuxSession(ts)
	inst.setStarted(true)
	inst.SetAccount("max-2") // chosen after the dead session was built

	require.NoError(t, inst.Restart())

	assert.Contains(t, inst.getTmuxSession().Env(), "CLAUDE_CONFIG_DIR="+dir)
}

// TestInstance_RestartFailsClosedOnAMissingAccount pins that a restart
// whose account can't be resolved never touches the existing session or
// the started/starting flags — "don't restart" on a refused env.
func TestInstance_RestartFailsClosedOnAMissingAccount(t *testing.T) {
	withAccountDirs(t, nil)
	cmdExec := cmd_test.MockCmdExec{
		RunFunc:    func(c *exec.Cmd) error { return nil },
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	}
	ts := tmux.NewSessionWithDeps("restart-missing", "claude", fakePtyFactory{t: t}, cmdExec)

	inst := &Instance{
		Title:               "restart-missing",
		Path:                t.TempDir(),
		program:             "claude",
		Status:              Running,
		IsWorkspaceTerminal: true,
	}
	inst.setTmuxSession(ts)
	inst.setStarted(true)
	inst.SetAccount("gone")

	err := inst.Restart()

	var missing *MissingAccountError
	require.True(t, errors.As(err, &missing))
	assert.Same(t, ts, inst.getTmuxSession(), "a refused restart must not touch the existing session")
	assert.True(t, inst.isStarted(), "a refused restart must not reset the started flag either")
}

// TestInstance_RestartFailureCounter guards the workspace-terminal restart
// circuit breaker's underlying counter (app's metadataReadyMsg handling): it
// must accumulate across consecutive dead-tmux ticks and reset the moment
// the session is observed alive again, so a single flaky blip doesn't count
// toward tripping the breaker on some later, unrelated failure streak.
func TestInstance_RestartFailureCounter(t *testing.T) {
	inst := &Instance{Title: "restart-counter", IsWorkspaceTerminal: true}

	require.Equal(t, 1, inst.RecordRestartFailure())
	require.Equal(t, 2, inst.RecordRestartFailure())
	require.Equal(t, 2, inst.RestartFailureCountForTest())

	inst.ResetRestartFailures()
	require.Equal(t, 0, inst.RestartFailureCountForTest())
	require.Equal(t, 1, inst.RecordRestartFailure(),
		"counter must restart from zero after a reset, not keep accumulating")
}

// TestCombineErrorsIsUnwrapable guards that combineErrors uses errors.Join
// so every underlying cause remains discoverable via errors.Is. The prior
// fmt.Errorf("%s", ...) implementation stringified the causes and broke
// the unwrap chain — a silent failure mode for any caller that classifies
// errors (e.g. git.ErrBranchGone → UI recovery hint).
func TestCombineErrorsIsUnwrapable(t *testing.T) {
	sentinelA := errors.New("first cause")
	sentinelB := errors.New("second cause")
	inst := &Instance{}

	// Zero and single-error inputs behave naturally.
	assert.NoError(t, inst.combineErrors(nil))
	single := inst.combineErrors([]error{sentinelA})
	assert.ErrorIs(t, single, sentinelA)

	// Multi-error join must expose each cause to errors.Is.
	joined := inst.combineErrors([]error{sentinelA, sentinelB})
	require.Error(t, joined)
	assert.ErrorIs(t, joined, sentinelA, "first cause must survive Join")
	assert.ErrorIs(t, joined, sentinelB, "second cause must survive Join")

	// Wrapped causes must also survive.
	wrapped := fmt.Errorf("step failed: %w", sentinelA)
	joined2 := inst.combineErrors([]error{wrapped, sentinelB})
	assert.ErrorIs(t, joined2, sentinelA, "errors.Is must traverse both Join and Wrap")
	assert.ErrorIs(t, joined2, sentinelB)
}

// TestInstance_ResumeDoesNotRebuildWorktreeUnderLiveSession pins the fix
// for the orphaned-agent leak. Resume called gw.Setup() — which removes
// and re-adds the worktree — before it ever checked whether a tmux
// session was still alive. When loom itself died while sessions were
// running, no Pause ever ran, so the agents were never stopped; the
// user's next resume then deleted the worktree out from under a live
// agent still executing with its cwd inside it. The agent kept running,
// orphaned, writing into a directory git had already unlinked — which is
// what raced `worktree remove` and wedged the session unresumable.
func TestInstance_ResumeDoesNotRebuildWorktreeUnderLiveSession(t *testing.T) {
	inst := newTestPausableInstance(t)
	gw, err := inst.GetGitWorktree()
	require.NoError(t, err)
	dir := gw.GetWorktreePath()

	// Untracked in-flight work, as a live agent would have on disk.
	inFlight := filepath.Join(dir, "agent-in-flight.txt")
	require.NoError(t, os.WriteFile(inFlight, []byte("live agent output\n"), 0644))

	// The mock answers `tmux has-session` successfully, so this instance's
	// session is live — exactly the state loom lands in after a crash.
	require.True(t, inst.getTmuxSession().DoesSessionExist(),
		"precondition: the tmux session must look alive")

	require.NoError(t, inst.Resume(nil))

	assert.FileExists(t, inFlight,
		"Resume must not rebuild the worktree while a live tmux session is using it")
}

// TestInstance_PauseAbortsWhenTmuxSurvives is the Pause-side guard against
// the same agent-process leak. Pause must not report a session Paused
// while its agent may still be running: a resume would then launch a
// second agent beside it, in the same worktree.
func TestInstance_PauseAbortsWhenTmuxSurvives(t *testing.T) {
	inst := newTestPausableInstanceWithExec(t, cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			for _, a := range c.Args {
				if a == "kill-session" {
					return errors.New("tmux: server not responding")
				}
			}
			return nil // has-session succeeds → the session is still alive
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	})
	gw, err := inst.GetGitWorktree()
	require.NoError(t, err)

	err = inst.Pause(nil)

	require.Error(t, err, "Pause must not report success while the agent is still running")
	assert.Equal(t, Running, inst.GetStatus(), "an aborted pause leaves the instance as it was")
	assert.FileExists(t, filepath.Join(gw.GetWorktreePath(), "README.md"))
}

// TestInstance_PauseAbortsWhenTmuxLivenessUnknown closes the gap the
// previous test leaves open. Under the load that starved the probes on
// 2026-08-21, kill-session fails AND the follow-up has-session is killed
// at its deadline. DoesSessionExist collapses that inconclusive probe into
// false, so Pause read "already dead" and marked Paused an agent that may
// still be running. A probe that never answered must be treated as "maybe
// alive": abort.
func TestInstance_PauseAbortsWhenTmuxLivenessUnknown(t *testing.T) {
	inst := newTestPausableInstanceWithExec(t, cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			for _, a := range c.Args {
				switch a {
				case "kill-session":
					return errors.New("tmux: server not responding")
				case "has-session":
					time.Sleep(5300 * time.Millisecond) // outlive tmuxTimeout → LivenessUnknown
					return errors.New("signal: killed")
				}
			}
			return nil
		},
		OutputFunc: func(c *exec.Cmd) ([]byte, error) { return []byte{}, nil },
	})
	gw, err := inst.GetGitWorktree()
	require.NoError(t, err)

	err = inst.Pause(nil)

	require.Error(t, err, "Pause must not report success when it cannot tell whether the agent is still running")
	assert.Equal(t, Running, inst.GetStatus(), "an aborted pause leaves the instance as it was")
	assert.FileExists(t, filepath.Join(gw.GetWorktreePath(), "README.md"))
}
