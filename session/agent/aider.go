package agent

type aiderAdapter struct{}

// Aider returns the adapter for the aider agent.
func Aider() Adapter { return aiderAdapter{} }

// Name implements Adapter.
func (aiderAdapter) Name() string { return "aider" }

// Matches implements Adapter.
func (aiderAdapter) Matches(program string) bool {
	return basenameMatch(program, "aider")
}

// TrustPromptPatterns implements Adapter.
func (aiderAdapter) TrustPromptPatterns() []string {
	return []string{"Open documentation url for more info"}
}

// TrustPromptResponse implements Adapter.
func (aiderAdapter) TrustPromptResponse() TrustPromptAction {
	return TrustPromptTapDAndEnter
}

// TrustPromptChoice implements Adapter: the response keys answer it.
func (aiderAdapter) TrustPromptChoice(string) string { return "" }

// PendingPromptPattern implements Adapter.
func (aiderAdapter) PendingPromptPattern() string {
	return "(Y)es/(N)o/(D)on't ask again"
}

// ApplyRecoveryFlag is a no-op for aider — there's no equivalent of
// --continue in aider's CLI.
func (aiderAdapter) ApplyRecoveryFlag(program string) string {
	return program
}

// ApplyResumeFlag is a no-op for aider — it cannot resume a named
// conversation.
func (aiderAdapter) ApplyResumeFlag(program, _ string) string { return program }

// ApplyRemoteControlFlag is a no-op for aider — it has no remote-control mode.
func (aiderAdapter) ApplyRemoteControlFlag(program, _ string) string {
	return program
}

// ApplyPermissionModeFlag is a no-op for aider — it has no
// permission-mode equivalent.
func (aiderAdapter) ApplyPermissionModeFlag(program, _ string) string {
	return program
}

// ApplyModelFlag is a no-op for aider — model selection isn't exposed
// through this settings screen for non-Claude agents.
func (aiderAdapter) ApplyModelFlag(program, _ string) string {
	return program
}

// ApplyEffortFlag is a no-op for aider — effort levels aren't exposed
// through this settings screen for non-Claude agents.
func (aiderAdapter) ApplyEffortFlag(program, _ string) string {
	return program
}

// ApplyLoomContextFlag is a no-op for aider — it has no
// system-prompt-file concept.
func (aiderAdapter) ApplyLoomContextFlag(program, _ string) string {
	return program
}

// ApplySettingsFlag is a no-op for aider — it has no settings-file flag.
func (aiderAdapter) ApplySettingsFlag(program, _ string) string { return program }

// ApplyMCPConfigFlag is a no-op for aider — it has no MCP config flag.
func (aiderAdapter) ApplyMCPConfigFlag(program, _ string) string { return program }

// TrustPromptLeftToUser implements Adapter.
func (aiderAdapter) TrustPromptLeftToUser(string) bool { return false }
