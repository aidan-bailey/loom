package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cmd2 "github.com/aidan-bailey/loom/cmd"
	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/launch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const instructionsFixture = "Never merge yourself. s3cret-rule"

func TestCreate_InstructionsWriteTheFileBeforeTheRecord(t *testing.T) {
	for _, start := range []bool{true, false} {
		m, ws := mcpWS(t)

		_, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", Start: start,
			Launch: launch.Options{BranchPrefix: "me/"}, Instructions: instructionsFixture}, 3)
		m.Drain()

		require.True(t, ok)
		inst := ws.instances()[0]
		assert.True(t, inst.HasInstructions())
		assert.True(t, inst.Snapshot().Instructions, "a save carries the field")
		assert.NotContains(t, inst.Program(), "append-system-prompt-file", "the stored program holds no claim")
		got, err := os.ReadFile(session.InstructionsPath(ws.configDir(), "new"))
		require.NoError(t, err)
		assert.Equal(t, instructionsFixture, string(got))
	}
}

func TestCreate_WithoutInstructionsWritesNothing(t *testing.T) {
	m, ws := mcpWS(t)

	_, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude"}, 3)
	m.Drain()

	require.True(t, ok)
	assert.False(t, ws.instances()[0].HasInstructions())
	assert.NoDirExists(t, filepath.Join(ws.configDir(), "instructions"))
}

func TestCreate_InstructionsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		program string
		text    string
		prep    func(t *testing.T, m *Model, ws *Workspace)
		want    string
	}{
		{"a non-Claude program", "aider", instructionsFixture, nil, "instructions: the workspace's program is not Claude"},
		{"a program naming its own prompt file", "claude --append-system-prompt-file /team.md", instructionsFixture, nil, "instructions: the workspace's program names its own system-prompt file"},
		{"over the limit", "claude", strings.Repeat("a", session.MaxInstructionsBytes+1), nil, "instructions: want at most 65536 bytes"},
		{"a NUL", "claude", "a\x00b", nil, "instructions: want valid UTF-8 text with no NUL"},
		{"a load error", "claude", instructionsFixture, func(_ *testing.T, _ *Model, ws *Workspace) {
			ws.loadErr = errors.New("unreadable")
		}, "instructions: the file could not be written"},
		{"an unwritable config dir", "claude", instructionsFixture, func(t *testing.T, _ *Model, ws *Workspace) {
			require.NoError(t, os.WriteFile(filepath.Join(ws.configDir(), "instructions"), nil, 0o600))
		}, "instructions: the file could not be written"},
		{"a name another record holds", "claude", instructionsFixture, func(t *testing.T, _ *Model, ws *Workspace) {
			ws.add(pausedInst(t, "fix login"))
		}, "instructions: another session of the workspace holds this session's name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ws := mcpWS(t)
			if tc.prep != nil {
				tc.prep(t, m, ws)
			}
			before := len(ws.instances())

			id, ok := m.createWS(ws, NewInstance{Title: "fixlogin", Path: t.TempDir(), Program: tc.program, Instructions: tc.text}, 3)
			rs := replies(m.Drain())

			assert.False(t, ok)
			assert.Zero(t, id)
			require.Len(t, rs, 1)
			assert.EqualError(t, rs[0].Err, tc.want)
			assert.NotContains(t, rs[0].Err.Error(), "s3cret-rule")
			assert.Len(t, ws.instances(), before)
			assert.NoFileExists(t, session.InstructionsPath(ws.configDir(), "fixlogin"))
		})
	}

	t.Run("no config dir", func(t *testing.T) {
		m := NewForTest(Options{})
		ws := NewWorkspace(WorkspaceParts{})
		m.SetWorkspacesForTest(ws)

		_, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", Instructions: instructionsFixture}, 3)
		rs := replies(m.Drain())

		assert.False(t, ok)
		require.Len(t, rs, 1)
		assert.EqualError(t, rs[0].Err, "instructions: the file could not be written")
	})
}

func TestDeliverStart_AFailedStartRemovesInstructionsAndReservesThePath(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	inst, _ := failedStartInst(t, ws, "gap")
	inst.SetProgram("claude")
	require.NoError(t, session.WriteInstructions(ws.configDir(), "gap", "old"))
	inst.SetInstructions(true)
	ws.add(inst)
	path := session.InstructionsPath(ws.configDir(), "gap")
	err := inst.Start(true)
	require.Error(t, err)
	require.FileExists(t, path, "precondition: the failed start left the file for the job")
	m.Deliver(StartResult{Instance: inst, Owner: ws, Err: err})
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "deliverStart ran, its job has not")
	spec := NewInstance{Title: "gap", Path: t.TempDir(), Program: "claude", Instructions: "new"}

	_, ok := m.createWS(ws, spec, 7)
	rs := replies(m.Drain())
	assert.False(t, ok)
	require.Len(t, rs, 1)
	assert.EqualError(t, rs[0].Err, "instructions: another session of the workspace holds this session's name")

	m.Deliver(out.Jobs[0]())
	assert.NoFileExists(t, path, "the job removed the failed start's file")

	_, ok = m.createWS(ws, spec, 8)
	m.Drain()
	require.True(t, ok, "the path is free once the job reported")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
}

func TestKill_AnUnstartedInstanceRemovesItsInstructions(t *testing.T) {
	m, ws := mcpWS(t)
	id, ok := m.createWS(ws, NewInstance{Title: "unstarted", Path: t.TempDir(), Program: "claude", Instructions: instructionsFixture}, 1)
	require.True(t, ok)
	m.Drain()
	path := session.InstructionsPath(ws.configDir(), "unstarted")
	require.FileExists(t, path)

	m.Kill(id, 2)
	run(m, m.Drain())

	assert.NoFileExists(t, path)
	assert.Empty(t, ws.instances())
}

func TestLoad_SweepsUnclaimedInstructions(t *testing.T) {
	cfgDir := t.TempDir()
	require.NoError(t, session.WriteInstructions(cfgDir, "gone", "x"))
	require.NoError(t, session.WriteInstructions(cfgDir, "kept", "x"))
	ws := NewWorkspace(WorkspaceParts{})
	ws.add(newInst(t, "kept"))
	noSessions := cmd_test.MockCmdExec{
		RunFunc:    func(*exec.Cmd) error { return nil },
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}

	NewForTest(Options{}).reconcileOrphans(ws, cfgDir, "true", noSessions)

	assert.NoFileExists(t, session.InstructionsPath(cfgDir, "gone"))
	assert.FileExists(t, session.InstructionsPath(cfgDir, "kept"))
}

func TestReconcileOrphans_ARecoverableOrphanKeepsItsInstructions(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o644))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")
	cfgDir := t.TempDir()
	userDir := filepath.Join(cfgDir, "worktrees", "u")
	require.NoError(t, os.MkdirAll(userDir, 0o755))
	for _, name := range []string{"ruled_18be000000000001", "plain_18be000000000002"} {
		wt := filepath.Join(userDir, name)
		runGit(t, repo, "worktree", "add", "-b", "u/"+name[:5], wt)
		require.NoError(t, os.WriteFile(filepath.Join(wt, "UNSAVED.txt"), []byte("wip"), 0o644))
	}
	require.NoError(t, session.WriteInstructions(cfgDir, "ruled", instructionsFixture))
	ws := NewWorkspace(WorkspaceParts{})

	NewForTest(Options{}).reconcileOrphans(ws, cfgDir, "claude", cmd2.MakeExecutor())

	got := map[string]bool{}
	for _, inst := range ws.instances() {
		got[inst.Title] = inst.HasInstructions()
	}
	assert.Equal(t, map[string]bool{"ruled": true, "plain": false}, got)
	assert.FileExists(t, session.InstructionsPath(cfgDir, "ruled"), "the sweep spares a recoverable orphan's file")
}
