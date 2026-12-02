package agent

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDefaultRegistryLookup(t *testing.T) {
	r := DefaultRegistry()

	cases := []struct {
		program  string
		wantName string
	}{
		{"claude", "claude"},
		{"claude --continue", "claude"},
		{"/nix/store/hash/bin/claude --model sonnet", "claude"},
		{"aider", "aider"},
		{"aider --model ollama_chat/gemma3:1b", "aider"},
		{"gemini", "gemini"},
		{"codex", "default"},
		{"claudette", "default"},
		{"", "default"},
	}
	for _, tc := range cases {
		t.Run(tc.program, func(t *testing.T) {
			got := r.Lookup(tc.program).Name()
			assert.Equal(t, tc.wantName, got)
		})
	}
}

func TestClaudeRecoveryFlag(t *testing.T) {
	c := Claude()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"plain", "claude", "claude --continue"},
		{"with flags", "claude --model sonnet", "claude --continue --model sonnet"},
		{"already has continue", "claude --continue", "claude --continue"},
		{"already has resume", "claude --resume abc", "claude --resume abc"},
		{"absolute path", "/usr/bin/claude", "/usr/bin/claude --continue"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := c.ApplyRecoveryFlag(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNonClaudeAdaptersNoRecovery(t *testing.T) {
	// aider and gemini don't modify the program string — there's no
	// CLI equivalent of --continue for those agents.
	assert.Equal(t, "aider --model x", Aider().ApplyRecoveryFlag("aider --model x"))
	assert.Equal(t, "gemini", Gemini().ApplyRecoveryFlag("gemini"))
	assert.Equal(t, "codex --foo", Default().ApplyRecoveryFlag("codex --foo"))
}

func TestClaudeRemoteControlFlag(t *testing.T) {
	c := Claude()

	cases := []struct {
		name    string
		program string
		session string
		want    string
	}{
		{"plain named", "claude", "fix login bug", "claude --remote-control fix-login-bug"},
		{"preserves flags", "claude --model sonnet", "My Feature", "claude --remote-control My-Feature --model sonnet"},
		{"absolute path", "/usr/bin/claude", "task", "/usr/bin/claude --remote-control task"},
		{"strips unsafe chars", "claude", "fix: cache/bug (v2)!", "claude --remote-control fix-cachebug-v2"},
		{"empty title omits name", "claude", "", "claude --remote-control"},
		{"unsanitizable title omits name", "claude", "日本語", "claude --remote-control"},
		{"idempotent bare", "claude --remote-control", "task", "claude --remote-control"},
		{"idempotent named", "claude --remote-control existing", "task", "claude --remote-control existing"},
		{"idempotent equals form", "claude --remote-control=existing", "task", "claude --remote-control=existing"},
		{"empty program", "", "task", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, c.ApplyRemoteControlFlag(tc.program, tc.session))
		})
	}
}

func TestClaudeRemoteControlComposesWithRecovery(t *testing.T) {
	// A persisted program already carrying --remote-control must survive a
	// later recovery rewrite, with the name kept adjacent to its flag.
	c := Claude()
	rc := c.ApplyRemoteControlFlag("claude", "my task")
	assert.Equal(t, "claude --remote-control my-task", rc)
	assert.Equal(t, "claude --continue --remote-control my-task", c.ApplyRecoveryFlag(rc))
}

func TestNonClaudeAdaptersNoRemoteControl(t *testing.T) {
	assert.Equal(t, "aider --model x", Aider().ApplyRemoteControlFlag("aider --model x", "t"))
	assert.Equal(t, "gemini", Gemini().ApplyRemoteControlFlag("gemini", "t"))
	assert.Equal(t, "codex --foo", Default().ApplyRemoteControlFlag("codex --foo", "t"))
}

func TestClaudePermissionModeFlag(t *testing.T) {
	c := Claude()

	cases := []struct {
		name    string
		program string
		mode    string
		want    string
	}{
		{"plain", "claude", "acceptEdits", "claude --permission-mode acceptEdits"},
		{"manual is passed, not left to Claude", "claude", "manual", "claude --permission-mode manual"},
		{"preserves flags", "claude --model sonnet", "plan", "claude --permission-mode plan --model sonnet"},
		{"absolute path", "/usr/bin/claude", "bypassPermissions", "/usr/bin/claude --permission-mode bypassPermissions"},
		{"empty mode is no-op", "claude --model sonnet", "", "claude --model sonnet"},
		{"\"default\" mode is no-op", "claude --model sonnet", "default", "claude --model sonnet"},
		{"idempotent bare", "claude --permission-mode acceptEdits", "plan", "claude --permission-mode acceptEdits"},
		{"idempotent equals form", "claude --permission-mode=acceptEdits", "plan", "claude --permission-mode=acceptEdits"},
		{"empty program", "", "acceptEdits", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, c.ApplyPermissionModeFlag(tc.program, tc.mode))
		})
	}
}

func TestClaudePermissionModeComposesWithRemoteControl(t *testing.T) {
	// permission-mode and remote-control are applied by two independent
	// wrapper calls at instance-creation time (app/remote_control.go);
	// each must only ever touch its own flag name so composing them in
	// either order still produces one well-formed command.
	c := Claude()
	withRC := c.ApplyRemoteControlFlag("claude", "my task")
	assert.Equal(t, "claude --remote-control my-task", withRC)
	assert.Equal(t, "claude --permission-mode acceptEdits --remote-control my-task", c.ApplyPermissionModeFlag(withRC, "acceptEdits"))
}

func TestNonClaudeAdaptersNoPermissionMode(t *testing.T) {
	assert.Equal(t, "aider --model x", Aider().ApplyPermissionModeFlag("aider --model x", "acceptEdits"))
	assert.Equal(t, "gemini", Gemini().ApplyPermissionModeFlag("gemini", "acceptEdits"))
	assert.Equal(t, "codex --foo", Default().ApplyPermissionModeFlag("codex --foo", "acceptEdits"))
}

func TestClaudeModelFlag(t *testing.T) {
	c := Claude()

	cases := []struct {
		name    string
		program string
		model   string
		want    string
	}{
		{"plain", "claude", "sonnet", "claude --model 'sonnet'"},
		{"preserves flags", "claude --permission-mode plan", "opus", "claude --model 'opus' --permission-mode plan"},
		{"absolute path", "/usr/bin/claude", "haiku", "/usr/bin/claude --model 'haiku'"},
		{"empty model is no-op", "claude --permission-mode plan", "", "claude --permission-mode plan"},
		{"\"default\" model is no-op", "claude --permission-mode plan", "default", "claude --permission-mode plan"},
		{"idempotent bare", "claude --model sonnet", "opus", "claude --model sonnet"},
		{"idempotent quoted", "claude --model 'sonnet'", "opus", "claude --model 'sonnet'"},
		{"idempotent equals form", "claude --model=sonnet", "opus", "claude --model=sonnet"},
		{"empty program", "", "sonnet", ""},
		// Brackets are zsh glob metacharacters and tmux runs the composed
		// program through a shell, so the suffix must reach Claude quoted
		// or the pane dies at launch with "no matches found".
		{"1m suffix is quoted", "claude", "sonnet[1m]", "claude --model 'sonnet[1m]'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, c.ApplyModelFlag(tc.program, tc.model))
		})
	}
}

func TestClaudeModelComposesWithPermissionModeAndRemoteControl(t *testing.T) {
	c := Claude()
	withRC := c.ApplyRemoteControlFlag("claude", "my task")
	withPM := c.ApplyPermissionModeFlag(withRC, "acceptEdits")
	got := c.ApplyModelFlag(withPM, "opus")
	assert.Equal(t, "claude --model 'opus' --permission-mode acceptEdits --remote-control my-task", got)
}

func TestNonClaudeAdaptersNoModelFlag(t *testing.T) {
	assert.Equal(t, "aider --model x", Aider().ApplyModelFlag("aider --model x", "opus"))
	assert.Equal(t, "gemini", Gemini().ApplyModelFlag("gemini", "opus"))
	assert.Equal(t, "codex --foo", Default().ApplyModelFlag("codex --foo", "opus"))
}

func TestClaudeEffortFlag(t *testing.T) {
	c := Claude()
	assert.Equal(t, "claude --effort high", c.ApplyEffortFlag("claude", "high"))
	assert.Equal(t, "claude", c.ApplyEffortFlag("claude", ""))
	assert.Equal(t, "claude", c.ApplyEffortFlag("claude", "default"))
	assert.Equal(t, "claude --effort high", c.ApplyEffortFlag("claude --effort high", "max"), "idempotent: existing flag wins")
	assert.Equal(t, "claude --effort low --model opus", c.ApplyEffortFlag("claude --model opus", "low"))
}

func TestNonClaudeAdaptersNoEffortFlag(t *testing.T) {
	assert.Equal(t, "aider --model x", Aider().ApplyEffortFlag("aider --model x", "high"))
	assert.Equal(t, "gemini", Gemini().ApplyEffortFlag("gemini", "high"))
	assert.Equal(t, "codex --foo", Default().ApplyEffortFlag("codex --foo", "high"))
}

func TestTrustPromptResponses(t *testing.T) {
	assert.Equal(t, TrustPromptTapEnter, Claude().TrustPromptResponse())
	assert.Equal(t, TrustPromptTapDAndEnter, Aider().TrustPromptResponse())
	assert.Equal(t, TrustPromptTapDAndEnter, Gemini().TrustPromptResponse())
	assert.Equal(t, TrustPromptNone, Default().TrustPromptResponse())
}

// Claude's safety check selects "No, exit" first, so it is answered by an
// option, not by Enter as shown; every other prompt is.
func TestTrustPromptChoices(t *testing.T) {
	assert.Equal(t, "Yes, I trust this folder", Claude().TrustPromptChoice("Quick safety check"))
	assert.Contains(t, Claude().TrustPromptPatterns(), "Quick safety check")
	for _, ad := range []Adapter{Claude(), Aider(), Gemini(), Default()} {
		for _, p := range ad.TrustPromptPatterns() {
			if p != "Quick safety check" {
				assert.Empty(t, ad.TrustPromptChoice(p), "%s: %q", ad.Name(), p)
			}
		}
	}
}

// Claude's MCP server dialogs, for one server and for several, are found
// (a paste waits for them) but left to the person: approving one starts a
// process the repository's .mcp.json names. Every other prompt is loom's to
// answer.
func TestTrustPromptLeftToUser(t *testing.T) {
	mcp := []string{"New MCP server found in this project", "new MCP server"}
	for _, p := range mcp {
		assert.Contains(t, Claude().TrustPromptPatterns(), p)
		assert.True(t, Claude().TrustPromptLeftToUser(p), p)
	}
	for _, ad := range []Adapter{Claude(), Aider(), Gemini(), Default()} {
		for _, p := range ad.TrustPromptPatterns() {
			if !slices.Contains(mcp, p) {
				assert.False(t, ad.TrustPromptLeftToUser(p), "%s: %q", ad.Name(), p)
			}
		}
	}
}

func TestApplyLoomContextFlag(t *testing.T) {
	reg := DefaultRegistry()
	path := "/home/u/.loom/claude-loom-context.md"

	// claude: inserts single-quoted flag right after the command token
	got := reg.Lookup("claude").ApplyLoomContextFlag("claude", path)
	assert.Equal(t, "claude --append-system-prompt-file '"+path+"'", got)

	// preserves existing flags, inserting after the command
	got = reg.Lookup("claude").ApplyLoomContextFlag("claude --permission-mode plan", path)
	assert.Equal(t, "claude --append-system-prompt-file '"+path+"' --permission-mode plan", got)

	// idempotent on loom's own path
	assert.Equal(t, got, reg.Lookup("claude").ApplyLoomContextFlag(got, path))

	// coexists with a DIFFERENT user-supplied append-file (both present)
	user := "claude --append-system-prompt-file /my/own.md"
	got = reg.Lookup("claude").ApplyLoomContextFlag(user, path)
	assert.Contains(t, got, "--append-system-prompt-file '"+path+"'")
	assert.Contains(t, got, "--append-system-prompt-file /my/own.md")

	// empty path is a no-op
	assert.Equal(t, "claude", reg.Lookup("claude").ApplyLoomContextFlag("claude", ""))

	// non-claude adapters are no-ops
	assert.Equal(t, "aider", reg.Lookup("aider").ApplyLoomContextFlag("aider", path))
	assert.Equal(t, "gemini", reg.Lookup("gemini").ApplyLoomContextFlag("gemini", path))
	assert.Equal(t, "unknownprog", reg.Lookup("unknownprog").ApplyLoomContextFlag("unknownprog", path))
}

func TestApplySettingsFlag(t *testing.T) {
	reg := DefaultRegistry()
	path := "/home/u/.loom/hooks/loom_a/settings.json"
	claude := reg.Lookup("claude")

	assert.Equal(t, "claude --settings '"+path+"'", claude.ApplySettingsFlag("claude", path))
	assert.Equal(t, "claude --settings '"+path+"' --model opus",
		claude.ApplySettingsFlag("claude --model opus", path))

	// idempotent
	once := claude.ApplySettingsFlag("claude", path)
	assert.Equal(t, once, claude.ApplySettingsFlag(once, path))

	// a user's own --settings wins
	assert.Equal(t, "claude --settings /mine.json", claude.ApplySettingsFlag("claude --settings /mine.json", path))
	assert.Equal(t, "claude --settings=/mine.json", claude.ApplySettingsFlag("claude --settings=/mine.json", path))

	// no-ops
	assert.Equal(t, "claude", claude.ApplySettingsFlag("claude", ""))
	assert.Equal(t, "", claude.ApplySettingsFlag("", path))
	assert.Equal(t, "aider", reg.Lookup("aider").ApplySettingsFlag("aider", path))
	assert.Equal(t, "gemini", reg.Lookup("gemini").ApplySettingsFlag("gemini", path))
	assert.Equal(t, "codex --x", Default().ApplySettingsFlag("codex --x", path))
}

func TestClaudeApplyMCPConfigFlag(t *testing.T) {
	claude := DefaultRegistry().Lookup("claude")
	path := "/c/mcp/loom_x.json"

	assert.Equal(t, "claude --mcp-config '"+path+"'", claude.ApplyMCPConfigFlag("claude", path))
	assert.Equal(t, "claude --mcp-config '"+path+"' --model opus",
		claude.ApplyMCPConfigFlag("claude --model opus", path))

	once := claude.ApplyMCPConfigFlag("claude", path)
	assert.Equal(t, once, claude.ApplyMCPConfigFlag(once, path))

	got := claude.ApplyMCPConfigFlag("claude --mcp-config '/mine.json'", path)
	assert.Contains(t, got, "--mcp-config '/mine.json'")
	assert.Contains(t, got, "--mcp-config '"+path+"'")
}

func TestClaudeApplyMCPConfigFlag_Refusals(t *testing.T) {
	claude := DefaultRegistry().Lookup("claude")
	assert.Equal(t, "claude", claude.ApplyMCPConfigFlag("claude", ""))
	assert.Equal(t, "claude", claude.ApplyMCPConfigFlag("claude", "/c/it's.json"))
	assert.Equal(t, "", claude.ApplyMCPConfigFlag("", "/c/mcp/x.json"))
}

func TestOtherAdaptersApplyMCPConfigFlagNoOp(t *testing.T) {
	reg := DefaultRegistry()
	path := "/c/mcp/loom_x.json"
	assert.Equal(t, "aider", reg.Lookup("aider").ApplyMCPConfigFlag("aider", path))
	assert.Equal(t, "gemini --x", reg.Lookup("gemini --x").ApplyMCPConfigFlag("gemini --x", path))
	assert.Equal(t, "unknownprog", reg.Lookup("unknownprog").ApplyMCPConfigFlag("unknownprog", path))
}

func TestApplyClaudePluginDir(t *testing.T) {
	assert.Equal(t, "claude --plugin-dir '/h/mod' --model x", ApplyClaudePluginDir("claude --model x", "/h/mod"))
	assert.Equal(t, "claude", ApplyClaudePluginDir("claude", ""))
	assert.Equal(t, "", ApplyClaudePluginDir("", "/h/mod"))
}

func TestHasSettingsFlag(t *testing.T) {
	assert.True(t, HasSettingsFlag("claude --settings x.json"))
	assert.True(t, HasSettingsFlag("claude --model opus --settings=x.json"))
	assert.False(t, HasSettingsFlag("claude --setting-sources user"))
	assert.False(t, HasSettingsFlag("--settings"), "the command token itself is not a flag")
	assert.False(t, HasSettingsFlag(""))
}

func TestApplyResumeFlag(t *testing.T) {
	const id = "8c634184-0fe5-4b62-b437-8f364eeeefcc"
	c := Claude()
	assert.Equal(t, "claude --resume "+id+" --model sonnet", c.ApplyResumeFlag("claude --model sonnet", id))
	assert.Equal(t, "/usr/bin/claude --resume "+id, c.ApplyResumeFlag("/usr/bin/claude", id))
	assert.Equal(t, "claude --continue", c.ApplyResumeFlag("claude --continue", id), "the user's own recovery flag wins")
	assert.Equal(t, "claude --resume other", c.ApplyResumeFlag("claude --resume other", id))
	assert.Equal(t, "claude", c.ApplyResumeFlag("claude", ""))
	for _, ad := range []Adapter{Aider(), Gemini(), Default()} {
		assert.Equal(t, "x --flag", ad.ApplyResumeFlag("x --flag", id), ad.Name())
	}
}
