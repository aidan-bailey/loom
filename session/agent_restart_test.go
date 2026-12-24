package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildRecoveryCommand_Claude(t *testing.T) {
	assert.Equal(t, "claude --continue", BuildRecoveryCommand("claude"))
}

func TestBuildRecoveryCommand_ClaudeWithFlags(t *testing.T) {
	assert.Equal(t, "claude --continue --model sonnet", BuildRecoveryCommand("claude --model sonnet"))
}

func TestBuildRecoveryCommand_ClaudeAlreadyHasContinue(t *testing.T) {
	assert.Equal(t, "claude --continue", BuildRecoveryCommand("claude --continue"))
}

func TestBuildRecoveryCommand_ClaudeAlreadyHasResume(t *testing.T) {
	assert.Equal(t, "claude --resume", BuildRecoveryCommand("claude --resume"))
}

func TestBuildRecoveryCommand_Aider(t *testing.T) {
	assert.Equal(t, "aider --model gemma", BuildRecoveryCommand("aider --model gemma"))
}

func TestBuildRecoveryCommand_Unknown(t *testing.T) {
	assert.Equal(t, "codex", BuildRecoveryCommand("codex"))
}

func TestBuildRecoveryCommand_ClaudeSubstring(t *testing.T) {
	// "claudette" should NOT match
	assert.Equal(t, "claudette", BuildRecoveryCommand("claudette"))
}

func TestBuildRecoveryCommand_ClaudeAbsolutePath(t *testing.T) {
	// Config.Program often stores the absolute path (e.g. from `which claude`).
	// The basename must still match and --continue must be appended.
	assert.Equal(t,
		"/etc/profiles/per-user/aidanb/bin/claude --continue",
		BuildRecoveryCommand("/etc/profiles/per-user/aidanb/bin/claude"),
	)
}

func TestBuildRecoveryCommand_ClaudeAbsolutePathWithFlags(t *testing.T) {
	assert.Equal(t,
		"/usr/bin/claude --continue --model sonnet",
		BuildRecoveryCommand("/usr/bin/claude --model sonnet"),
	)
}

func TestBuildRecoveryCommand_ClaudettePath(t *testing.T) {
	// Basename "claudette" must not match even at an absolute path.
	assert.Equal(t, "/usr/bin/claudette", BuildRecoveryCommand("/usr/bin/claudette"))
}

func TestBuildRemoteControlCommand_Claude(t *testing.T) {
	assert.Equal(t, "claude --remote-control fix-bug", BuildRemoteControlCommand("claude", "fix bug"))
}

func TestBuildRemoteControlCommand_ClaudeWithFlags(t *testing.T) {
	assert.Equal(t,
		"claude --remote-control task --model sonnet",
		BuildRemoteControlCommand("claude --model sonnet", "task"),
	)
}

func TestBuildRemoteControlCommand_Idempotent(t *testing.T) {
	assert.Equal(t, "claude --remote-control keep", BuildRemoteControlCommand("claude --remote-control keep", "other"))
}

func TestBuildRemoteControlCommand_Aider(t *testing.T) {
	assert.Equal(t, "aider --model gemma", BuildRemoteControlCommand("aider --model gemma", "task"))
}

func TestBuildRemoteControlCommand_Unknown(t *testing.T) {
	assert.Equal(t, "codex", BuildRemoteControlCommand("codex", "task"))
}

func TestBuildPermissionModeCommand_Claude(t *testing.T) {
	assert.Equal(t, "claude --permission-mode acceptEdits", BuildPermissionModeCommand("claude", "acceptEdits"))
}

func TestBuildPermissionModeCommand_ClaudeWithFlags(t *testing.T) {
	assert.Equal(t,
		"claude --permission-mode plan --model sonnet",
		BuildPermissionModeCommand("claude --model sonnet", "plan"),
	)
}

func TestBuildPermissionModeCommand_DefaultModeIsNoOp(t *testing.T) {
	assert.Equal(t, "claude --model sonnet", BuildPermissionModeCommand("claude --model sonnet", "default"))
	assert.Equal(t, "claude --model sonnet", BuildPermissionModeCommand("claude --model sonnet", ""))
}

func TestBuildPermissionModeCommand_Idempotent(t *testing.T) {
	assert.Equal(t,
		"claude --permission-mode plan",
		BuildPermissionModeCommand("claude --permission-mode plan", "acceptEdits"),
	)
}

func TestBuildPermissionModeCommand_Aider(t *testing.T) {
	assert.Equal(t, "aider --model gemma", BuildPermissionModeCommand("aider --model gemma", "acceptEdits"))
}

func TestBuildPermissionModeCommand_Unknown(t *testing.T) {
	assert.Equal(t, "codex", BuildPermissionModeCommand("codex", "acceptEdits"))
}

func TestBuildModelCommand_Claude(t *testing.T) {
	assert.Equal(t, "claude --model 'opus'", BuildModelCommand("claude", "opus"))
}

func TestBuildModelCommand_ClaudeWithFlags(t *testing.T) {
	assert.Equal(t,
		"claude --model 'opus' --permission-mode plan",
		BuildModelCommand("claude --permission-mode plan", "opus"),
	)
}

func TestBuildModelCommand_DefaultModelIsNoOp(t *testing.T) {
	assert.Equal(t, "claude --permission-mode plan", BuildModelCommand("claude --permission-mode plan", "default"))
	assert.Equal(t, "claude --permission-mode plan", BuildModelCommand("claude --permission-mode plan", ""))
}

func TestBuildModelCommand_Idempotent(t *testing.T) {
	assert.Equal(t,
		"claude --model opus",
		BuildModelCommand("claude --model opus", "sonnet"),
	)
}

func TestBuildModelCommand_Aider(t *testing.T) {
	assert.Equal(t, "aider --model gemma", BuildModelCommand("aider --model gemma", "opus"))
}

func TestBuildModelCommand_Unknown(t *testing.T) {
	assert.Equal(t, "codex", BuildModelCommand("codex", "opus"))
}

func TestBuildEffortCommand_Claude(t *testing.T) {
	assert.Equal(t, "claude --effort high", BuildEffortCommand("claude", "high"))
}

func TestBuildEffortCommand_Default(t *testing.T) {
	assert.Equal(t, "claude", BuildEffortCommand("claude", "default"))
}

func TestBuildEffortCommand_Unknown(t *testing.T) {
	assert.Equal(t, "codex", BuildEffortCommand("codex", "high"))
}

func TestHeadroomProxyEnv_DisabledIsNoOp(t *testing.T) {
	assert.Nil(t, HeadroomProxyEnv(false, "claude"))
}

func TestHeadroomProxyEnv_EnabledClaude(t *testing.T) {
	assert.Equal(t, []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:8787"}, HeadroomProxyEnv(true, "claude"))
}

func TestHeadroomProxyEnv_EnabledClaudeWithFlags(t *testing.T) {
	assert.Equal(t, []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:8787"}, HeadroomProxyEnv(true, "claude --model opus"))
}

func TestHeadroomProxyEnv_EnabledClaudeAbsolutePath(t *testing.T) {
	assert.Equal(t,
		[]string{"ANTHROPIC_BASE_URL=http://127.0.0.1:8787"},
		HeadroomProxyEnv(true, "/etc/profiles/per-user/aidanb/bin/claude --model sonnet"),
	)
}

func TestHeadroomProxyEnv_EnabledNonClaudeIsNoOp(t *testing.T) {
	assert.Nil(t, HeadroomProxyEnv(true, "aider --model gemma"))
	assert.Nil(t, HeadroomProxyEnv(true, "gemini"))
	assert.Nil(t, HeadroomProxyEnv(true, "codex"))
}

func TestHeadroomProxyEnv_EmptyProgramIsNoOp(t *testing.T) {
	assert.Nil(t, HeadroomProxyEnv(true, ""))
}

func TestCacheTTL1hEnv_DisabledIsNoOp(t *testing.T) {
	assert.Nil(t, CacheTTL1hEnv(false, "claude"))
}

func TestCacheTTL1hEnv_EnabledClaude(t *testing.T) {
	assert.Equal(t, []string{"ENABLE_PROMPT_CACHING_1H=1"}, CacheTTL1hEnv(true, "claude"))
}

func TestCacheTTL1hEnv_EnabledClaudeWithFlags(t *testing.T) {
	assert.Equal(t, []string{"ENABLE_PROMPT_CACHING_1H=1"}, CacheTTL1hEnv(true, "claude --model opus"))
}

func TestCacheTTL1hEnv_EnabledNonClaudeIsNoOp(t *testing.T) {
	assert.Nil(t, CacheTTL1hEnv(true, "aider --model gemma"))
	assert.Nil(t, CacheTTL1hEnv(true, "codex"))
}

func TestCacheTTL1hEnv_EmptyProgramIsNoOp(t *testing.T) {
	assert.Nil(t, CacheTTL1hEnv(true, ""))
}

func TestClaudeFullscreenEnv_Claude(t *testing.T) {
	assert.Equal(t, []string{"CLAUDE_CODE_NO_FLICKER=1"}, ClaudeFullscreenEnv("claude"))
	assert.Equal(t,
		[]string{"CLAUDE_CODE_NO_FLICKER=1"},
		ClaudeFullscreenEnv("/etc/profiles/per-user/aidanb/bin/claude --model sonnet"),
	)
}

func TestClaudeFullscreenEnv_NonClaudeIsNoOp(t *testing.T) {
	assert.Nil(t, ClaudeFullscreenEnv("aider --model gemma"))
	assert.Nil(t, ClaudeFullscreenEnv("codex"))
	assert.Nil(t, ClaudeFullscreenEnv("zsh"))
	assert.Nil(t, ClaudeFullscreenEnv(""))
}

func TestInstanceEnv_CombinesBothTogglesIndependently(t *testing.T) {
	const fullscreen = "CLAUDE_CODE_NO_FLICKER=1"
	assert.Equal(t, []string{fullscreen}, InstanceEnv(LaunchEnv{Program: "claude"}))
	assert.Equal(t, []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:8787", fullscreen},
		InstanceEnv(LaunchEnv{Program: "claude", HeadroomProxy: true}))
	assert.Equal(t, []string{"ENABLE_PROMPT_CACHING_1H=1", fullscreen},
		InstanceEnv(LaunchEnv{Program: "claude", CacheTTL1h: true}))
	assert.Equal(t,
		[]string{"ANTHROPIC_BASE_URL=http://127.0.0.1:8787", "ENABLE_PROMPT_CACHING_1H=1", fullscreen},
		InstanceEnv(LaunchEnv{Program: "claude", HeadroomProxy: true, CacheTTL1h: true}),
	)
}

func TestInstanceEnv_NonClaudeIsEmpty(t *testing.T) {
	assert.Empty(t, InstanceEnv(LaunchEnv{Program: "aider --model gemma", HeadroomProxy: true, CacheTTL1h: true, ClaudeConfigDir: "/acct"}))
}

func TestInstanceEnv_ClaudeConfigDirComesLast(t *testing.T) {
	assert.Equal(t,
		[]string{"CLAUDE_CODE_NO_FLICKER=1", "CLAUDE_CONFIG_DIR=/acct/max-2"},
		InstanceEnv(LaunchEnv{Program: "claude --model opus", ClaudeConfigDir: "/acct/max-2"}),
	)
}

// TestInstanceEnv_TheTmpDirComesBeforeTheConfigDir: every program gets its
// temp dir, Claude its own variable too, and CLAUDE_CONFIG_DIR stays last.
func TestInstanceEnv_TheTmpDirComesBeforeTheConfigDir(t *testing.T) {
	env := InstanceEnv(LaunchEnv{Program: "claude", TmpDir: "/d", ClaudeConfigDir: "/acct"})
	require.NotEmpty(t, env)
	assert.Equal(t, "CLAUDE_CONFIG_DIR=/acct", env[len(env)-1])
	assert.Contains(t, env, "TMPDIR=/d")
	assert.Contains(t, env, "LOOM_SESSION_TMP=/d")
	assert.Contains(t, env, "CLAUDE_CODE_TMPDIR=/d")

	assert.Equal(t, []string{"TMPDIR=/d", "LOOM_SESSION_TMP=/d"},
		InstanceEnv(LaunchEnv{Program: "aider", TmpDir: "/d"}))
}

func TestBuildResumeCommand(t *testing.T) {
	const id = "8c634184-0fe5-4b62-b437-8f364eeeefcc"
	transcript := filepath.Join(t.TempDir(), id+".jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte(`{"type":"mode"}`+"\n"+`{"type":"user","message":{}}`+"\n"), 0o600))
	missing := filepath.Join(t.TempDir(), "gone.jsonl")

	assert.Equal(t, "claude --resume "+id, BuildResumeCommand("claude", id, transcript))
	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", id, missing),
		"Claude deletes old transcripts, and --resume on a missing one exits at once")
	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", "", transcript))
	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", id, ""))
	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", "x; rm -rf ~", transcript),
		"the ID goes into a shell command: only a UUID is accepted")
	assert.Equal(t, "claude --continue --model sonnet", BuildResumeCommand("claude --continue --model sonnet", id, transcript))
	assert.Equal(t, "aider", BuildResumeCommand("aider", id, transcript))
}

// A conversation Claude opened but never wrote a message to (a launch on
// another account that couldn't resume the recorded one leaves a mode and a
// session-owner line) can't be resumed: --resume on it exits with "No
// conversation found", and every resume after fails the same way.
func TestBuildResumeCommand_ATranscriptWithNoMessageContinues(t *testing.T) {
	const id = "95f25264-549d-4eaf-a854-e766a0b86243"
	write := func(t *testing.T, body string) string {
		p := filepath.Join(t.TempDir(), id+".jsonl")
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	stub := `{"type":"mode","mode":"normal","sessionId":"` + id + `"}` + "\n" +
		`{"type":"session-owner","accountUuid":"a","sessionId":"` + id + `"}` + "\n"

	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", id, write(t, stub)))
	assert.Equal(t, "claude --continue", BuildResumeCommand("claude", id, write(t, "")),
		"an empty file holds no conversation either")
	assert.Equal(t, "claude --resume "+id, BuildResumeCommand("claude", id, write(t, stub+`{"type":"user","message":{}}`)),
		"a user message, even on an unterminated last line, makes it resumable")
	assert.Equal(t, "claude --resume "+id, BuildResumeCommand("claude", id, write(t, stub+`{"type":"assistant","message":{}}`+"\n")))
	assert.Equal(t, "claude --resume "+id, BuildResumeCommand("claude", id, write(t, stub+"not json\n")),
		"a line loom can't read may be a message: keep resuming rather than guess")
}
