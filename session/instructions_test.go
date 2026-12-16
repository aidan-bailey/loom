package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const instructionsText = "Never merge yourself.\nAsk first."

// withInstructions writes text as inst's instructions and sets its field.
func withInstructions(t *testing.T, inst *Instance, text string) (source, prompt string) {
	t.Helper()
	require.NoError(t, WriteInstructions(inst.ConfigDir, inst.Title, text))
	inst.SetInstructions(true)
	return InstructionsPath(inst.ConfigDir, inst.Title), InstructionsPromptPath(inst.ConfigDir, inst.Title)
}

func promptFlag(path string) string { return "--append-system-prompt-file '" + path + "'" }

func TestValidateInstructions(t *testing.T) {
	assert.NoError(t, ValidateInstructions(""))
	assert.NoError(t, ValidateInstructions("héllo\n\tworld"))
	assert.NoError(t, ValidateInstructions(strings.Repeat("a", MaxInstructionsBytes)))
	for name, text := range map[string]string{
		"over the limit": strings.Repeat("a", MaxInstructionsBytes+1),
		"a NUL":          "a\x00b",
		"invalid UTF-8":  "a\xffb",
	} {
		err := ValidateInstructions(text)
		require.Error(t, err, name)
		assert.True(t, strings.HasPrefix(err.Error(), "instructions: "), name)
		assert.NotContains(t, err.Error(), "a\x00b", name)
	}
	assert.Equal(t, 64<<10, MaxInstructionsBytes)
}

func TestInstructions_PersistThroughInstanceData(t *testing.T) {
	inst := hooksInstance(t, "claude")
	assert.False(t, inst.ToInstanceData().Instructions)
	inst.SetInstructions(true)

	data := inst.ToInstanceData()
	assert.True(t, data.Instructions)
	assert.Equal(t, 10, data.SchemaVersion)

	back, err := FromInstanceData(data, inst.ConfigDir)
	require.NoError(t, err)
	assert.True(t, back.HasInstructions())
}

func TestMigrate_V9ToV10_LeavesInstructionsOff(t *testing.T) {
	raw := []byte(`{"schema_version":9,"title":"t","created_by":"weaver","worktree":{},"diff_stats":{}}`)
	data, err := Migrate(raw)
	require.NoError(t, err)
	assert.Equal(t, 10, data.SchemaVersion)
	assert.Equal(t, CurrentSchemaVersion, data.SchemaVersion)
	assert.False(t, data.Instructions)
}

func TestMigrate_V10RoundTripsInstructions(t *testing.T) {
	raw := []byte(`{"schema_version":10,"title":"t","instructions":true,"worktree":{},"diff_stats":{}}`)
	data, err := Migrate(raw)
	require.NoError(t, err)
	assert.True(t, data.Instructions)
}

func TestWriteInstructions_ModesAndName(t *testing.T) {
	cfg := t.TempDir()
	require.NoError(t, WriteInstructions(cfg, "fix/a b", instructionsText))

	path := InstructionsPath(cfg, "fix/a b")
	root := filepath.Join(cfg, "instructions")
	assert.Equal(t, root, filepath.Dir(path), "one path segment under instructions/")
	assert.Equal(t, root, filepath.Dir(InstructionsPromptPath(cfg, "fix/a b")))
	assert.True(t, strings.HasSuffix(path, ".md"))
	assert.Equal(t, strings.TrimSuffix(path, ".md")+".prompt.md", InstructionsPromptPath(cfg, "fix/a b"))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, instructionsText, string(got))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Stat(root)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	assert.True(t, HasInstructionsFile(cfg, "fix/a b"))
	assert.False(t, HasInstructionsFile(cfg, "other"))
	assert.False(t, HasInstructionsFile("", "fix/a b"))
}

func TestWriteInstructions_Refusals(t *testing.T) {
	quoted := filepath.Join(t.TempDir(), "it's")
	require.NoError(t, os.MkdirAll(quoted, 0o700))
	err := WriteInstructions(quoted, "t", instructionsText)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), instructionsText)
	assert.NoDirExists(t, filepath.Join(quoted, "instructions"))

	require.Error(t, WriteInstructions("", "t", instructionsText))
}

func TestLaunchProgram_InstructionsComposeOneFile(t *testing.T) {
	launch := func(t *testing.T, inst *Instance) (program, composed string) {
		t.Helper()
		le, err := inst.launchEnv(true)
		require.NoError(t, err)
		program, _ = inst.launchCommand(le, true)
		_, prompt := InstructionsPath(inst.ConfigDir, inst.Title), InstructionsPromptPath(inst.ConfigDir, inst.Title)
		assert.Equal(t, 1, strings.Count(program, "--append-system-prompt-file"), program)
		assert.Contains(t, program, promptFlag(prompt))
		got, err := os.ReadFile(prompt)
		require.NoError(t, err)
		info, err := os.Stat(prompt)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		return program, string(got)
	}

	t.Run("the switch on", func(t *testing.T) {
		inst := hooksInstance(t, "claude")
		require.NoError(t, WriteLoomContextFiles(inst.ConfigDir, false))
		SetLoomContextEnabled(inst.ConfigDir, true)
		withInstructions(t, inst, instructionsText)
		context, err := os.ReadFile(filepath.Join(inst.ConfigDir, loomContextFileWorktree))
		require.NoError(t, err)

		_, composed := launch(t, inst)

		assert.Equal(t, string(context)+"\n"+instructionsText+"\n", composed)
	})
	t.Run("the switch off", func(t *testing.T) {
		inst := hooksInstance(t, "claude")
		require.NoError(t, WriteLoomContextFiles(inst.ConfigDir, false))
		SetLoomContextEnabled(inst.ConfigDir, false)
		withInstructions(t, inst, instructionsText)

		_, composed := launch(t, inst)

		assert.Equal(t, instructionsText+"\n", composed)
	})
	t.Run("the switch on and the context file missing", func(t *testing.T) {
		inst := hooksInstance(t, "claude")
		SetLoomContextEnabled(inst.ConfigDir, true)
		withInstructions(t, inst, instructionsText)

		_, composed := launch(t, inst)

		assert.Equal(t, instructionsText+"\n", composed)
	})
	t.Run("a relaunch composes again", func(t *testing.T) {
		inst := hooksInstance(t, "claude")
		SetLoomContextEnabled(inst.ConfigDir, false)
		_, prompt := withInstructions(t, inst, instructionsText)
		launch(t, inst)
		require.NoError(t, os.WriteFile(prompt, []byte("stale"), 0o600))

		_, composed := launch(t, inst)

		assert.Equal(t, instructionsText+"\n", composed)
	})
	t.Run("the recovery launch", func(t *testing.T) {
		inst := hooksInstance(t, "claude")
		SetLoomContextEnabled(inst.ConfigDir, false)
		_, prompt := withInstructions(t, inst, instructionsText)

		program, _, err := inst.recoveryLaunch()

		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(program, "--append-system-prompt-file"), program)
		assert.Contains(t, program, promptFlag(prompt))
		assert.FileExists(t, prompt)
	})
}

func TestLaunchProgram_WithoutInstructionsIsUnchanged(t *testing.T) {
	inst := hooksInstance(t, "claude")
	require.NoError(t, WriteLoomContextFiles(inst.ConfigDir, false))
	SetLoomContextEnabled(inst.ConfigDir, true)
	// A file alone is no claim: the record's field is.
	require.NoError(t, WriteInstructions(inst.ConfigDir, inst.Title, instructionsText))
	le, err := inst.launchEnv(true)
	require.NoError(t, err)

	program, _ := inst.launchCommand(le, true)

	assert.Contains(t, program, promptFlag(filepath.Join(inst.ConfigDir, loomContextFileWorktree)))
	assert.Equal(t, 1, strings.Count(program, "--append-system-prompt-file"), program)
	assert.NoFileExists(t, InstructionsPromptPath(inst.ConfigDir, inst.Title))
}

func TestLaunchProgram_MissingInstructionsFileNamesAMissingPrompt(t *testing.T) {
	inst := hooksInstance(t, "claude")
	require.NoError(t, WriteLoomContextFiles(inst.ConfigDir, false))
	SetLoomContextEnabled(inst.ConfigDir, true)
	source, prompt := withInstructions(t, inst, instructionsText)
	le, err := inst.launchEnv(true)
	require.NoError(t, err)
	inst.launchCommand(le, true)
	require.FileExists(t, prompt)
	require.NoError(t, os.Remove(source))

	program, _ := inst.launchCommand(le, true)

	assert.Contains(t, program, promptFlag(prompt), "Claude is pointed at the missing file and refuses to start")
	assert.Equal(t, 1, strings.Count(program, "--append-system-prompt-file"), program)
	assert.NoFileExists(t, prompt, "the last launch's prompt must not stand in")
}

func TestLaunchProgram_ReattachComposesNothing(t *testing.T) {
	inst := hooksInstance(t, "claude")
	_, prompt := withInstructions(t, inst, instructionsText)
	le, err := inst.launchEnv(true)
	require.NoError(t, err)

	program, _ := inst.launchCommand(le, false)

	assert.Contains(t, program, promptFlag(prompt))
	assert.NoFileExists(t, prompt)
}

func TestLaunchProgram_NonClaudeIgnoresInstructions(t *testing.T) {
	inst := hooksInstance(t, "aider")
	_, prompt := withInstructions(t, inst, instructionsText)
	le, err := inst.launchEnv(true)
	require.NoError(t, err)

	program, _ := inst.launchCommand(le, true)

	assert.NotContains(t, program, "--append-system-prompt-file")
	assert.NoFileExists(t, prompt)
}

func TestKill_RemovesInstructions(t *testing.T) {
	inst := newTestStartedInstance(t)
	inst.ConfigDir = t.TempDir()
	source, prompt := withInstructions(t, inst, instructionsText)
	require.NoError(t, os.WriteFile(prompt, []byte("x"), 0o600))

	require.NoError(t, inst.Kill())

	assert.NoFileExists(t, source)
	assert.NoFileExists(t, prompt)
}

func TestKill_KeepsTheInstructionsOfARecordWithoutTheField(t *testing.T) {
	inst := newTestStartedInstance(t)
	inst.ConfigDir = t.TempDir()
	source, _ := withInstructions(t, inst, instructionsText)
	inst.SetInstructions(false)

	require.NoError(t, inst.Kill())

	assert.FileExists(t, source)
}

func TestPause_KeepsInstructions(t *testing.T) {
	inst := newTestPausableInstance(t)
	withConfigDir(inst)
	source, _ := withInstructions(t, inst, instructionsText)

	require.NoError(t, inst.Pause(nil))

	assert.FileExists(t, source)
	assert.True(t, inst.HasInstructions())
}

func TestRemoveUnstartedInstructions(t *testing.T) {
	inst := hooksInstance(t, "claude")
	source, _ := withInstructions(t, inst, instructionsText)
	inst.setStarted(true)
	inst.RemoveUnstartedInstructions()
	assert.FileExists(t, source, "a started instance keeps it: Kill owns it")

	inst.setStarted(false)
	inst.RemoveUnstartedInstructions()
	assert.NoFileExists(t, source)
}

func TestStart_ARefusedNameRemovesInstructions(t *testing.T) {
	inst, _, _ := newStartFixtureOn(t, "taken", &fakeTmuxServer{probe: func() error { return nil }})
	source, _ := withInstructions(t, inst, instructionsText)

	require.Error(t, inst.Start(true))

	assert.NoFileExists(t, source)
}

func TestSweepInstructions_SparesClaimedAndLive(t *testing.T) {
	cfg := t.TempDir()
	write := func(title string) (string, string) {
		require.NoError(t, WriteInstructions(cfg, title, instructionsText))
		prompt := InstructionsPromptPath(cfg, title)
		require.NoError(t, os.WriteFile(prompt, []byte("x"), 0o600))
		return InstructionsPath(cfg, title), prompt
	}
	claimedS, claimedP := write("fix/claimed")
	aliveS, aliveP := write("alive")
	deadS, deadP := write("dead")
	tmuxLs := func(out string, err error) cmd_test.MockCmdExec {
		return cmd_test.MockCmdExec{OutputFunc: func(c *exec.Cmd) ([]byte, error) {
			require.Contains(t, c.Args, "list-sessions")
			return []byte(out), err
		}}
	}
	titles := map[string]bool{"fix/claimed": true}

	SweepInstructions(cfg, titles, tmuxLs("", errors.New("no server")))
	for _, p := range []string{claimedS, claimedP, aliveS, aliveP, deadS, deadP} {
		assert.FileExists(t, p, "tmux unreachable: nothing is removed on a guess")
	}

	SweepInstructions(cfg, titles, tmuxLs("loom_alive\n", nil))
	for _, p := range []string{claimedS, claimedP, aliveS, aliveP} {
		assert.FileExists(t, p)
	}
	assert.NoFileExists(t, deadS)
	assert.NoFileExists(t, deadP)
}

func TestHasPromptFileFlag(t *testing.T) {
	assert.False(t, HasPromptFileFlag("claude"))
	assert.False(t, HasPromptFileFlag("claude --append-system-prompt hello"))
	assert.False(t, HasPromptFileFlag("aider --append-system-prompt-file /x"), "only Claude has the flag")
	assert.True(t, HasPromptFileFlag("claude --append-system-prompt-file /team.md"))
	assert.True(t, HasPromptFileFlag("claude --model opus --append-system-prompt-file=/team.md"))
}

// Claude reads only the last prompt file, so a program that names its own
// must not displace the session's instructions: loom's flag goes last.
func TestLaunchProgram_InstructionsWinOverAProgramsOwnPromptFile(t *testing.T) {
	inst := hooksInstance(t, "claude --append-system-prompt-file /team.md --model opus")
	SetLoomContextEnabled(inst.ConfigDir, false)
	_, prompt := withInstructions(t, inst, instructionsText)
	le, err := inst.launchEnv(true)
	require.NoError(t, err)

	program, _ := inst.launchCommand(le, true)

	assert.True(t, strings.HasSuffix(program, " "+promptFlag(prompt)), program)
	assert.Greater(t, strings.LastIndex(program, promptFlag(prompt)), strings.LastIndex(program, "/team.md"), program)
	assert.FileExists(t, prompt)

	recovery, _, err := inst.recoveryLaunch()
	require.NoError(t, err)
	assert.Greater(t, strings.LastIndex(recovery, promptFlag(prompt)), strings.LastIndex(recovery, "/team.md"), recovery)
}
