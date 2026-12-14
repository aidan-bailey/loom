package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	cmd2 "github.com/aidan-bailey/loom/cmd"
	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeliverStart_FailureRemovesSavesAndKills pins the failed start's
// order: the instance leaves its owner by identity, the start's error is
// the last notice (the error bar keeps it), the TUI repoints its panes,
// and the kill runs as a job.
func TestDeliverStart_FailureRemovesSavesAndKills(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws, storedWorkspace(t, "b"))

	boom := errors.New("boom")
	m.Deliver(StartResult{Instance: inst, Owner: ws, Err: boom})

	out := m.Drain()
	assert.False(t, ws.holds(inst))
	require.NotEmpty(t, out.Events)
	assert.Equal(t, Notice{Err: boom}, out.Events[len(out.Events)-2])
	assert.Equal(t, InstancesChanged{}, out.Events[len(out.Events)-1])
	assert.Len(t, out.Jobs, 1, "the failed instance is killed off the model's goroutine")
}

// TestDeliverStart_ANoticeAloneIsAStartThatTellsTheUser: the session runs
// (its base diverged from origin's, say), so it stays, is saved and started,
// and the notice reaches the user before Started.
func TestDeliverStart_ANoticeAloneIsAStartThatTellsTheUser(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws, storedWorkspace(t, "b"))
	note := session.NewNotice(errors.New("x: main has diverged from origin/main"))

	m.Deliver(StartResult{Instance: inst, Owner: ws, Notice: note})

	out := m.Drain()
	assert.True(t, ws.holds(inst), "a started session is kept")
	assert.Empty(t, out.Jobs, "nothing is killed")
	assert.Equal(t, []Event{
		Notice{Err: note},
		Started{ID: m.idOf(inst), Title: "x", Owner: m.wsIDOf(ws), OwnerLabel: "a"},
	}, out.Events)
}

// TestStartOutcome_ANoticeAloneIsNoFailure pins both sides: Start's Notice
// alone is a start with a notice, and anything else, a notice joined into a
// failure included, is the failure.
func TestStartOutcome_ANoticeAloneIsNoFailure(t *testing.T) {
	inst := newInst(t, "x")
	note := session.NewNotice(errors.New("diverged"))
	boom := errors.New("boom")
	failed := errors.Join(boom, note)

	assert.Equal(t, StartResult{Instance: inst, Notice: note}, startOutcome(inst, nil, note))
	assert.Equal(t, StartResult{Instance: inst, Err: failed}, startOutcome(inst, nil, failed))
	assert.Equal(t, StartResult{Instance: inst}, startOutcome(inst, nil, nil))
}

// TestDeliverStart_SuccessSendsThePromptByJob: the N flow's prompt no
// longer blocks the caller; it is cleared at once (a later save never
// re-sends it) and typed by a job. The TUI hears of the start (Started)
// only once that job has sent it, as when the completion sent it inline
// before attaching: a key typed into the attached pane must not land
// ahead of the prompt.
func TestDeliverStart_SuccessSendsThePromptByJob(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	inst.SetPrompt("do the thing")
	ws.add(inst)
	m.SetWorkspacesForTest(ws, storedWorkspace(t, "b"))

	m.Deliver(StartResult{Instance: inst, Owner: ws})

	out := m.Drain()
	assert.Empty(t, inst.Prompt())
	require.Len(t, out.Jobs, 1)
	assert.Empty(t, out.Events, "no Started until the prompt is sent")

	// The fixture never started, so the send fails; the job logs that and
	// reports the start finished all the same.
	m.Deliver(out.Jobs[0]())
	assert.Equal(t, []Event{Started{ID: m.idOf(inst), Title: "x", Owner: m.wsIDOf(ws), OwnerLabel: "a"}},
		m.Drain().Events)
}

// TestDeliverOpFailed_Reverts pins a failed resume's revert (Loading back
// to Paused) and its events.
func TestDeliverOpFailed_Reverts(t *testing.T) {
	m := NewForTest(Options{})
	inst := pausedInst(t, "x")
	require.NoError(t, inst.TransitionTo(session.Loading))
	err := errors.New("no")
	m.Deliver(OpFailed{Instance: inst, Title: "x", Op: "resume", Previous: session.Paused, Err: err})
	assert.Equal(t, session.Paused, inst.GetStatus())
	assert.Equal(t, []Event{Reactivated{ID: m.idOf(inst)}, Notice{Err: err}, InstancesChanged{}, ClientsStale{}}, m.Drain().Events)
}

// TestKillUnstarted_KillsTheFailedStartOnly: a failed start leaves its
// owner by identity and its unstarted instance is killed by a job
// (killUnstarted); nothing else is touched. It replaces DropUnstarted's
// test: a creation flow's cancel has no instance to kill any more (drafts).
func TestKillUnstarted_KillsTheFailedStartOnly(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	pending, live := newInst(t, "pending"), pausedInst(t, "live")
	ws.add(pending)
	ws.add(live)
	m.SetWorkspacesForTest(ws)

	assert.NotNil(t, killUnstarted(pending), "an unstarted instance is killed by a job")
	m.Deliver(StartResult{Instance: pending, Owner: ws, Err: errors.New("boom")})
	assert.False(t, ws.holds(pending))
	assert.Len(t, m.Drain().Jobs, 1, "the failed start's kill, and no other")
	assert.True(t, ws.holds(live))
	assert.Nil(t, killUnstarted(nil))
}

// TestResumeOutcome: a resume that returns only a session.Notice succeeded
// with something to report; anything else that is an error failed.
func TestResumeOutcome(t *testing.T) {
	inst := &session.Instance{Title: "r"}
	owner := &Workspace{}

	done, ok := resumeOutcome(inst, "r", owner, nil).(ResumeResult)
	require.True(t, ok)
	assert.Nil(t, done.Notice)
	assert.Same(t, owner, done.Owner)

	n := session.NewNotice(errors.New("forgot stash abc"))
	done, ok = resumeOutcome(inst, "r", owner, n).(ResumeResult)
	require.True(t, ok, "a notice alone is a successful resume")
	assert.Equal(t, n, done.Notice)

	for _, err := range []error{
		errors.New("boom"),
		errors.Join(errors.New("boom"), session.NewNotice(errors.New("forgot stash abc"))),
	} {
		failed, ok := resumeOutcome(inst, "r", owner, err).(OpFailed)
		require.True(t, ok, "%v is a failure", err)
		assert.Equal(t, err, failed.Err, "the failure carries its notices to the error bar")
		assert.Equal(t, session.Paused, failed.Previous)
	}
}

// TestStartOwner_ResolvesByIdentity: the start is stamped with the
// workspace that holds the instance, not whichever one the TUI shows at
// confirm time.
func TestStartOwner_ResolvesByIdentity(t *testing.T) {
	m := NewForTest(Options{})
	focused, peer := storedWorkspace(t, "afocus"), storedWorkspace(t, "bpeer")
	m.SetWorkspacesForTest(focused, peer)
	inst := newInst(t, "in-peer")
	require.NoError(t, inst.TransitionTo(session.Loading))
	peer.add(inst)
	assert.Same(t, peer, m.startOwner(inst, focused))

	loose, err := session.NewInstance(session.InstanceOptions{Title: "loose", Path: t.TempDir(), Program: "claude"})
	require.NoError(t, err)
	assert.Same(t, focused, m.startOwner(loose, focused), "an instance no workspace holds falls back to the one the TUI shows")
}

// terminalKills puts inst on a mock tmux session that records the
// kill-session of its terminal pane's shell (loom_term_<title>), counting
// them in *kills and noting in *worktreeThere whether wtPath existed when
// the last one ran. Its listing shows the shell started in wtPath, as
// ui.TerminalPane starts it. No tmux server is contacted.
func terminalKills(t *testing.T, inst *session.Instance, wtPath string, kills *int, worktreeThere *bool) {
	t.Helper()
	name := tmux.ToLoomTmuxName(tmux.TerminalSessionName(inst.Title))
	target := tmux.SessionTarget(name)
	rec := cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if slices.Contains(c.Args, "kill-session") && slices.Contains(c.Args, target) {
				*kills++
				_, err := os.Stat(wtPath)
				*worktreeThere = err == nil
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return []byte(name + "\t" + wtPath + "\n"), nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps(inst.Title, "claude", fakePtyFactory{t: t}, rec))
}

// TestKill_EndsTheTerminalShellAfterTheChecksAndBeforeTheWorktree pins
// where the terminal pane's shell ends in a kill's job, now that the TUI
// takes no step of its own there (its beforeKill, closing the shell, is
// gone): Instance.Kill ends it by name, never for a kill the checks
// refuse, and on a kill that proceeds, once, while the instance's worktree
// is still there.
func TestKill_EndsTheTerminalShellAfterTheChecksAndBeforeTheWorktree(t *testing.T) {
	refused := func(t *testing.T, inst *session.Instance, wantErr string) {
		t.Helper()
		m := NewForTest(Options{})
		ws := storedWorkspace(t, "a")
		ws.add(inst)
		m.SetWorkspacesForTest(ws)
		calls, there := 0, false
		terminalKills(t, inst, inst.GetWorktreePath(), &calls, &there)
		pre, job := m.killInst(ws, inst)
		pre()

		failed, ok := job().(OpFailed)
		require.True(t, ok, "the kill is refused")
		assert.ErrorContains(t, failed.Err, wantErr)
		assert.Zero(t, calls, "the terminal shell must not be ended for a refused kill")
	}

	t.Run("never started", func(t *testing.T) {
		// Nothing of its own runs, so its kill removes it and ends no shell.
		inst := newInst(t, "unstarted")
		m := NewForTest(Options{})
		ws := storedWorkspace(t, "a")
		ws.add(inst)
		m.SetWorkspacesForTest(ws)
		calls, there := 0, false
		terminalKills(t, inst, inst.GetWorktreePath(), &calls, &there)
		pre, job := m.killInst(ws, inst)
		pre()

		_, ok := job().(KillResult)
		require.True(t, ok, "the kill proceeds")
		assert.Zero(t, calls, "no terminal shell is ended")
	})

	t.Run("branch checked out in the repository", func(t *testing.T) {
		repo := gitRepo(t)
		inst, err := session.FromInstanceData(session.InstanceData{
			Title: "main-session", Status: session.Paused, Program: "claude",
			Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: t.TempDir(), BranchName: "main", SessionName: "main-session"},
		}, t.TempDir())
		require.NoError(t, err)
		refused(t, inst, "currently checked out")
	})

	t.Run("a kill that proceeds", func(t *testing.T) {
		repo := gitRepo(t)
		inst := pausedWorktreeInst(t, repo, "victim", "victim-branch")
		wtPath := inst.GetWorktreePath()
		require.DirExists(t, wtPath, "fixture: the worktree exists")
		m := NewForTest(Options{})
		ws := storedWorkspace(t, "a")
		ws.add(inst)
		m.SetWorkspacesForTest(ws)

		calls, worktreeThere := 0, false
		terminalKills(t, inst, wtPath, &calls, &worktreeThere)
		pre, job := m.killInst(ws, inst)
		pre()

		_, ok := job().(KillResult)
		require.True(t, ok, "the kill proceeds")
		assert.Equal(t, 1, calls, "the terminal shell is ended once")
		assert.True(t, worktreeThere, "before the worktree is removed")
		assert.NoDirExists(t, wtPath, "and Instance.Kill removed it afterwards")
	})
}

// TestSendPrompt_FailureNamesTheSession: a failed send reaches the user
// after the overlay or bar that took the text has closed, so its notice
// says what was not sent, and to which session.
func TestSendPrompt_FailureNamesTheSession(t *testing.T) {
	m := NewForTest(Options{})
	inst := newInst(t, "x") // never started, so the send fails
	m.Deliver(m.sendPromptInst(inst, "hi")())

	events := m.Drain().Events
	require.Len(t, events, 1)
	n, ok := events[0].(Notice)
	require.True(t, ok, "a notice")
	assert.ErrorContains(t, n.Err, "prompt not sent to x: ")
}

// TestKill_DeletesTheMovedTreeInTheBackground: Instance.Kill's Cleanup
// moves the worktree into the trash rather than deleting it, so the kill
// finishes without waiting on a large tree; the completion queues the
// delete as a background job.
func TestKill_DeletesTheMovedTreeInTheBackground(t *testing.T) {
	repo := gitRepo(t)
	inst := pausedWorktreeInst(t, repo, "big", "big-branch")
	wtPath := inst.GetWorktreePath()
	calls, there := 0, false
	terminalKills(t, inst, wtPath, &calls, &there)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	pre, job := m.killInst(ws, inst)
	pre()

	res, ok := job().(KillResult)
	require.True(t, ok, "the kill proceeds")
	require.NotEmpty(t, res.Trash, "the tree was moved")
	require.DirExists(t, res.Trash, "and is not deleted before the kill finishes")
	assert.NoDirExists(t, wtPath)

	m.Deliver(res)
	for _, j := range m.Drain().Jobs {
		m.Deliver(j())
	}

	assert.NoDirExists(t, res.Trash, "a background job deletes it")
}

// TestReconcileOrphans_PurgesTheWorktreeTrash: a tree a stopped daemon's
// background delete never reached stays in the trash, which nothing else
// would delete. Each load queues a purge.
func TestReconcileOrphans_PurgesTheWorktreeTrash(t *testing.T) {
	cfgDir := t.TempDir()
	root, err := git.TrashDir(cfgDir)
	require.NoError(t, err)
	left := filepath.Join(root, "x_18be000000000001.18be000000000002")
	require.NoError(t, os.MkdirAll(left, 0o755))
	ws := storedWorkspace(t, "a")
	m := NewForTest(Options{})
	m.SetWorkspacesForTest(ws)

	m.reconcileOrphans(ws, cfgDir, "true", cmd2.MakeExecutor())
	for _, j := range m.Drain().Jobs {
		m.Deliver(j())
	}

	assert.NoDirExists(t, left)

	m.reconcileOrphans(ws, cfgDir, "true", cmd2.MakeExecutor())
	assert.Empty(t, m.Drain().Jobs, "an empty trash queues no job")
}

// TestKill_ASessionWhoseRepositoryIsGoneIsRemoved: with the session's
// repository deleted, the checked-out-branch check failed on every D, so
// the row could only go by `loom reset` or a hand edit of state.json. The
// kill now finishes: the record and row go, and the worktree, which may
// hold the only copy of the work, is left on disk and named in a notice.
func TestKill_ASessionWhoseRepositoryIsGoneIsRemoved(t *testing.T) {
	repo := gitRepo(t)
	inst := pausedWorktreeInst(t, repo, "orphaned", "orphaned-branch")
	wtPath := inst.GetWorktreePath()
	calls, there := 0, false
	terminalKills(t, inst, wtPath, &calls, &there)
	require.NoError(t, os.RemoveAll(repo))
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	pre, job := m.killInst(ws, inst)
	pre()

	res, ok := job().(KillResult)
	require.True(t, ok, "the kill finishes")
	require.Error(t, res.Notice)
	assert.Contains(t, res.Notice.Error(), wtPath)
	assert.DirExists(t, wtPath, "the worktree is left on disk")

	m.Deliver(res)
	assert.NotContains(t, ws.instances(), inst, "the row is gone")
}

// mcpServersFixture is a server map whose values are the secrets a log must
// never hold.
func mcpServersFixture() map[string]session.MCPServer {
	return map[string]session.MCPServer{
		"a": {Command: "npx", Args: []string{"-y", "s3cret-token"}, Env: map[string]string{"TOKEN": "s3cret-token"}},
		"b": {Command: "bare"},
	}
}

// withMCPConfig writes inst's MCP config file under its config dir and gives
// it the program that claims it.
func withMCPConfig(t *testing.T, inst *session.Instance) string {
	t.Helper()
	path, err := session.WriteMCPConfig(inst.ConfigDir, inst.Title, mcpServersFixture())
	require.NoError(t, err)
	inst.SetProgram(session.BuildMCPConfigCommand("claude", path))
	return path
}

// failedStartInst builds an unstarted instance in a fresh config dir whose
// tmux new-session fails and whose has-session answers "can't find session"
// (the usual failed start's shape), with its MCP config file on disk.
func failedStartInst(t *testing.T, ws *Workspace, title string) (*session.Instance, string) {
	t.Helper()
	repo := gitRepo(t)
	inst, err := session.NewInstance(session.InstanceOptions{Title: title, Path: repo, Program: "claude", ConfigDir: ws.configDir()})
	require.NoError(t, err)
	inst.SetBranchPrefix("t/")
	path := withMCPConfig(t, inst)
	srv := cmd_test.MockCmdExec{
		RunFunc: func(c *exec.Cmd) error {
			if cmd_test.TmuxSubcommand(c.Args) == "has-session" {
				return errors.New("can't find session")
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps(title, "claude", failingPtyFactory{}, srv))
	return inst, path
}

// failingPtyFactory fails every tmux new-session, as a start that never
// launches.
type failingPtyFactory struct{}

func (failingPtyFactory) Start(*exec.Cmd) (*os.File, error) {
	return nil, errors.New("new-session failed")
}
func (failingPtyFactory) Close() {}

func TestKillUnstarted_RemovesTheFailedStartsMCPConfig(t *testing.T) {
	inst := newInst(t, "failed")
	inst.ConfigDir = t.TempDir()
	path := withMCPConfig(t, inst)

	res := killUnstarted(inst)()

	assert.NoFileExists(t, path)
	assert.Equal(t, mcpReleased{path: path}, res)

	other := newInst(t, "plain")
	other.ConfigDir = t.TempDir()
	otherPath := withMCPConfig(t, other)
	other.SetProgram("claude")

	killUnstarted(other)()

	assert.FileExists(t, otherPath, "a record that never asked for the file keeps it")
}

func TestKillUnstarted_KeepsWhatKillKeptForAStartedInstance(t *testing.T) {
	isolateTmux(t)
	repo := gitRepo(t)
	inst := pausedWorktreeInst(t, repo, "api", "b/api")
	startHolder(t, "api", t.TempDir())
	path := withMCPConfig(t, inst)

	killUnstarted(inst)()

	assert.FileExists(t, path, "a session started elsewhere holds the name")
}

func TestDeliverStart_AFailedStartRemovesTheMCPConfig(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst, path := failedStartInst(t, ws, "boom")
	ws.add(inst)

	err := inst.Start(true)
	require.Error(t, err)
	require.FileExists(t, path, "precondition: the failed start left the file for the job")
	m.Deliver(StartResult{Instance: inst, Owner: ws, Err: err})
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	assert.Equal(t, 1, m.mcpHeld[path], "the path is reserved until the job reports")

	m.Deliver(out.Jobs[0]())

	assert.NoFileExists(t, path)
	assert.Empty(t, m.mcpHeld)
}

func TestDeliverStart_AFailedStartKeepsAGapCreatesFile(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst, oldPath := failedStartInst(t, ws, "gap")
	ws.add(inst)
	err := inst.Start(true)
	require.Error(t, err)
	m.Deliver(StartResult{Instance: inst, Owner: ws, Err: err})
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "deliverStart ran, its job has not")
	spec := NewInstance{Title: "gap", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}

	_, ok := m.createWS(ws, spec, 7)
	rs := replies(m.Drain())
	assert.False(t, ok)
	require.Len(t, rs, 1)
	assert.ErrorContains(t, rs[0].Err, "holds this session's name")
	assert.FileExists(t, oldPath, "the old file is still there")

	m.Deliver(out.Jobs[0]())

	_, ok = m.createWS(ws, spec, 8)
	m.Drain()
	assert.True(t, ok, "the path is free once the job reported")
	assert.FileExists(t, oldPath, "the new create's file, which nothing of the old instance removes")
}

func TestKill_AnUnstartedMCPInstanceRemovesItsFile(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	id, ok := m.createWS(ws, NewInstance{Title: "unstarted", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 1)
	require.True(t, ok)
	m.Drain()
	path := session.MCPConfigPath(ws.configDir(), "unstarted")
	require.FileExists(t, path)

	m.Kill(id, 2)
	run(m, m.Drain())

	assert.NoFileExists(t, path)
	assert.Empty(t, ws.instances())
}
