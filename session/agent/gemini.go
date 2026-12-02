package agent

type geminiAdapter struct{}

// Gemini returns the adapter for the gemini agent.
func Gemini() Adapter { return geminiAdapter{} }

// Name implements Adapter.
func (geminiAdapter) Name() string { return "gemini" }

// Matches implements Adapter.
func (geminiAdapter) Matches(program string) bool {
	return basenameMatch(program, "gemini")
}

// TrustPromptPatterns implements Adapter.
func (geminiAdapter) TrustPromptPatterns() []string {
	return []string{"Open documentation url for more info"}
}

// TrustPromptResponse implements Adapter.
func (geminiAdapter) TrustPromptResponse() TrustPromptAction {
	return TrustPromptTapDAndEnter
}

// TrustPromptChoice implements Adapter: the response keys answer it.
func (geminiAdapter) TrustPromptChoice(string) string { return "" }

// PendingPromptPattern implements Adapter.
func (geminiAdapter) PendingPromptPattern() string {
	return "Yes, allow once"
}

// ApplyRecoveryFlag is a no-op for gemini.
func (geminiAdapter) ApplyRecoveryFlag(program string) string {
	return program
}

// ApplyResumeFlag is a no-op for gemini — it cannot resume a named
// conversation.
func (geminiAdapter) ApplyResumeFlag(program, _ string) string { return program }

// ApplyRemoteControlFlag is a no-op for gemini — it has no remote-control mode.
func (geminiAdapter) ApplyRemoteControlFlag(program, _ string) string {
	return program
}

// ApplyPermissionModeFlag is a no-op for gemini — it has no
// permission-mode equivalent.
func (geminiAdapter) ApplyPermissionModeFlag(program, _ string) string {
	return program
}

// ApplyModelFlag is a no-op for gemini — model selection isn't exposed
// through this settings screen for non-Claude agents.
func (geminiAdapter) ApplyModelFlag(program, _ string) string {
	return program
}

// ApplyEffortFlag is a no-op for gemini — effort levels aren't exposed
// through this settings screen for non-Claude agents.
func (geminiAdapter) ApplyEffortFlag(program, _ string) string {
	return program
}

// ApplyLoomContextFlag is a no-op for gemini — it has no
// system-prompt-file concept.
func (geminiAdapter) ApplyLoomContextFlag(program, _ string) string {
	return program
}

// ApplySettingsFlag is a no-op for gemini — it has no settings-file flag.
func (geminiAdapter) ApplySettingsFlag(program, _ string) string { return program }

// ApplyMCPConfigFlag is a no-op for gemini — it has no MCP config flag.
func (geminiAdapter) ApplyMCPConfigFlag(program, _ string) string { return program }

// TrustPromptLeftToUser implements Adapter.
func (geminiAdapter) TrustPromptLeftToUser(string) bool { return false }
