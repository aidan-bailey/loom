package agent

type defaultAdapter struct{}

// Default returns the fallback adapter used when no registered adapter
// matches. It disables agent-specific features (trust-prompt handling,
// auto-yes detection, recovery-flag insertion) and returns the program
// string unchanged.
func Default() Adapter { return defaultAdapter{} }

// Name implements Adapter.
func (defaultAdapter) Name() string { return "default" }

// Matches implements Adapter. The default adapter matches every
// program name, making it the catch-all fallback.
func (defaultAdapter) Matches(_ string) bool { return true }

// TrustPromptPatterns implements Adapter.
func (defaultAdapter) TrustPromptPatterns() []string { return nil }

// TrustPromptResponse implements Adapter.
func (defaultAdapter) TrustPromptResponse() TrustPromptAction { return TrustPromptNone }

// TrustPromptChoice implements Adapter.
func (defaultAdapter) TrustPromptChoice(string) string { return "" }

// PendingPromptPattern implements Adapter.
func (defaultAdapter) PendingPromptPattern() string { return "" }

// ApplyRecoveryFlag implements Adapter.
func (defaultAdapter) ApplyRecoveryFlag(program string) string { return program }

// ApplyResumeFlag implements Adapter. The fallback adapter never modifies
// the program.
func (defaultAdapter) ApplyResumeFlag(program, _ string) string { return program }

// ApplyRemoteControlFlag implements Adapter. The fallback adapter never
// modifies the program string, so unknown agents get no remote-control flag.
func (defaultAdapter) ApplyRemoteControlFlag(program, _ string) string { return program }

// ApplyPermissionModeFlag implements Adapter. The fallback adapter
// never modifies the program string, so unknown agents get no
// permission-mode flag.
func (defaultAdapter) ApplyPermissionModeFlag(program, _ string) string { return program }

// ApplyModelFlag implements Adapter. The fallback adapter never
// modifies the program string, so unknown agents get no model flag.
func (defaultAdapter) ApplyModelFlag(program, _ string) string { return program }

// ApplyEffortFlag implements Adapter. The fallback adapter never
// modifies the program string, so unknown agents get no effort flag.
func (defaultAdapter) ApplyEffortFlag(program, _ string) string { return program }

// ApplyLoomContextFlag implements Adapter. The fallback adapter never
// injects a loom-context flag.
func (defaultAdapter) ApplyLoomContextFlag(program, _ string) string { return program }

// ApplySettingsFlag implements Adapter. The fallback adapter never
// modifies the program.
func (defaultAdapter) ApplySettingsFlag(program, _ string) string { return program }

// ApplyMCPConfigFlag implements Adapter. The fallback adapter never
// modifies the program.
func (defaultAdapter) ApplyMCPConfigFlag(program, _ string) string { return program }

// DefaultRegistry returns the registry pre-populated with all built-in
// adapters and the fallback.
func DefaultRegistry() *Registry {
	return NewRegistry(
		Default(),
		Claude(),
		Aider(),
		Gemini(),
	)
}

// TrustPromptLeftToUser implements Adapter.
func (defaultAdapter) TrustPromptLeftToUser(string) bool { return false }
