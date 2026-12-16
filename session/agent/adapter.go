// Package agent consolidates program-specific knowledge for the
// supported coding agents (claude, aider, gemini, etc.).
//
// Before this package, per-agent logic was scattered: recovery flag
// assembly in session/agent_restart.go, trust-prompt strings in
// session/tmux/tmux.go, and "is this a known program?" checks inline
// at call sites. Adapter consolidates those so that adding a new
// agent is a one-file change.
package agent

import (
	"path/filepath"
	"strings"
)

// TrustPromptAction describes how to dismiss a trust/permission prompt.
// Each agent has its own expected response sequence.
type TrustPromptAction int

const (
	// TrustPromptNone means no trust-prompt handling is needed.
	TrustPromptNone TrustPromptAction = iota
	// TrustPromptTapEnter responds with a single Enter keypress.
	TrustPromptTapEnter
	// TrustPromptTapDAndEnter responds with "d" followed by Enter — used by
	// agents that offer a "don't ask again" option on their trust screen.
	TrustPromptTapDAndEnter
)

// Adapter describes a single supported agent's behavior: how to detect
// its prompts, how to dismiss them, and how to restart it.
//
// The adapter is consulted from Instance and tmux code paths that
// previously inlined these strings. To add a new agent, implement this
// interface and register it in DefaultRegistry.
type Adapter interface {
	// Name returns a stable short identifier (e.g. "claude").
	Name() string
	// Matches reports whether the given program command string is this
	// adapter's agent. Typically checks the basename of the first
	// whitespace-separated token.
	Matches(program string) bool
	// TrustPromptPatterns returns substrings that identify a trust
	// prompt for this agent. If any pattern is present in the pane
	// content, TrustPromptResponse() tells us how to respond.
	TrustPromptPatterns() []string
	// TrustPromptResponse tells us how to dismiss the trust prompt when
	// one is detected.
	TrustPromptResponse() TrustPromptAction
	// TrustPromptChoice returns the option a trust prompt found by
	// pattern (one of TrustPromptPatterns) is answered with when its menu
	// does not select it already: the text of the option, which the
	// answer moves the menu's cursor onto, seen on screen, before it
	// presses Enter. "" means TrustPromptResponse's keys answer it as
	// shown.
	TrustPromptChoice(pattern string) string
	// TrustPromptLeftToUser reports whether the trust prompt found by
	// pattern (one of TrustPromptPatterns) is the person's to answer:
	// loom's launch watch sends it nothing, though it still finds it (a
	// paste waits while it is open). Claude's MCP server dialogs are:
	// approving one starts a process the repository's .mcp.json names.
	TrustPromptLeftToUser(pattern string) bool
	// PendingPromptPattern returns the substring that indicates the
	// agent is blocked waiting for the user to answer a prompt. An
	// empty string disables auto-yes detection for this agent.
	PendingPromptPattern() string
	// ApplyRecoveryFlag returns the program string with recovery flags
	// appended (e.g. "claude --continue"). Idempotent: if the flag is
	// already present, the input is returned unchanged. Returns the
	// input unchanged if the adapter does not support recovery.
	ApplyRecoveryFlag(program string) string
	// ApplyResumeFlag returns the program string with the agent's flag for
	// resuming the named conversation (e.g. "claude --resume <id>").
	// Returns the input unchanged when it already carries --continue or
	// --resume, when sessionID is empty, and for agents that cannot resume
	// a named conversation. sessionID must already be validated: it is
	// inserted into a shell command.
	ApplyResumeFlag(program, sessionID string) string
	// ApplyRemoteControlFlag returns the program string with the agent's
	// remote-control flag appended (e.g. "claude --remote-control foo"),
	// using sessionName to name the remote session where the agent
	// supports naming. Idempotent: if a remote-control flag is already
	// present, the input is returned unchanged. Returns the input
	// unchanged for agents without a remote-control mode.
	ApplyRemoteControlFlag(program, sessionName string) string
	// ApplyPermissionModeFlag returns the program string with
	// "--permission-mode <mode>" inserted (e.g. "claude
	// --permission-mode acceptEdits"). mode == "" or "default" is a
	// no-op, leaving the mode to the agent's own default (Claude's:
	// config.ClaudePermissionModes). Idempotent: if
	// --permission-mode is already present, the input is returned
	// unchanged. Returns the input unchanged for agents without a
	// permission-mode concept.
	ApplyPermissionModeFlag(program, mode string) string
	// ApplyModelFlag returns the program string with "--model <model>"
	// inserted (e.g. "claude --model opus"). model == "" or "default"
	// is a no-op — Claude's own default already matches. Idempotent: if
	// --model is already present, the input is returned unchanged.
	// Returns the input unchanged for agents without a model-selection
	// concept.
	ApplyModelFlag(program, model string) string
	// ApplyEffortFlag returns the program string with "--effort
	// <level>" inserted (e.g. "claude --effort high"). effort == "" or
	// "default" is a no-op — Claude's own default already matches.
	// Idempotent: if --effort is already present, the input is
	// returned unchanged. Returns the input unchanged for agents
	// without an effort-level concept.
	ApplyEffortFlag(program, effort string) string
	// ApplyLoomContextFlag returns the program string with
	// "--append-system-prompt-file '<filePath>'" inserted (e.g. "claude
	// --append-system-prompt-file '/home/u/.loom/claude-loom-context.md'"),
	// pointing Claude at loom's context file. filePath == "" is a no-op.
	// Idempotent on loom's own path: if the exact flag+path is already
	// present the input is returned unchanged, but a different
	// user-supplied --append-system-prompt-file is left in place and
	// loom's is still added, though Claude reads only the last of
	// several. Returns the input unchanged for agents
	// without a system-prompt-file concept.
	ApplyLoomContextFlag(program, filePath string) string
	// ApplySettingsFlag returns the program string with "--settings
	// '<path>'" inserted, pointing the agent at an extra settings file
	// (loom uses it to register subagent-tracking hooks). path == "" is a
	// no-op. Returns the input unchanged when any --settings flag is
	// already present, loom's or the user's, and for agents without a
	// settings-file concept.
	ApplySettingsFlag(program, path string) string
	// ApplyMCPConfigFlag returns the program string with "--mcp-config
	// '<path>'" inserted after the command, pointing the agent at an MCP
	// config file. path == "" is a no-op. Idempotent on loom's own
	// flag+path; unchanged for agents without an MCP config flag. The flag
	// takes several values, so it must be followed by another flag or
	// nothing: insertion right after the command guarantees that (every
	// other Apply…Flag inserts there too, and loom adds no positional
	// argument).
	ApplyMCPConfigFlag(program, path string) string
}

// Registry is a prioritized list of adapters. Lookup returns the first
// Matches hit, or the fallback adapter if nothing matches. The
// fallback's Matches() is never consulted.
type Registry struct {
	adapters []Adapter
	fallback Adapter
}

// NewRegistry builds a registry. fallback receives unknown programs
// and must implement Adapter with safe no-op behavior.
func NewRegistry(fallback Adapter, adapters ...Adapter) *Registry {
	return &Registry{adapters: adapters, fallback: fallback}
}

// Lookup returns the first adapter whose Matches() returns true, or
// the fallback.
func (r *Registry) Lookup(program string) Adapter {
	for _, a := range r.adapters {
		if a.Matches(program) {
			return a
		}
	}
	return r.fallback
}

// firstField returns the first whitespace-separated token of program,
// or the empty string if program is all whitespace.
func firstField(program string) string {
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

// basenameMatch reports whether the program's first token has the
// given basename (after path stripping). Absolute paths like
// /nix/store/.../bin/claude still match "claude".
func basenameMatch(program, name string) bool {
	first := firstField(program)
	if first == "" {
		return false
	}
	return filepath.Base(first) == name
}

// insertAfterCommand splices " <insertion>" immediately after program's
// command token, preserving the remaining flags verbatim. program is
// trimmed first: TrimPrefix on a string with leading whitespace would
// fail to match the command token and duplicate it in the result.
func insertAfterCommand(program, insertion string) string {
	program = strings.TrimSpace(program)
	first := firstField(program)
	if first == "" {
		return program
	}
	return first + " " + insertion + strings.TrimPrefix(program, first)
}

// HasSettingsFlag reports whether program passes --settings after its
// command token.
func HasSettingsFlag(program string) bool {
	parts := strings.Fields(program)
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts[1:] {
		if p == "--settings" || strings.HasPrefix(p, "--settings=") {
			return true
		}
	}
	return false
}
