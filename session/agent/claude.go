package agent

import (
	"regexp"
	"strings"
)

type claudeAdapter struct{}

// Claude returns the adapter for the Claude Code agent.
func Claude() Adapter { return claudeAdapter{} }

// Name implements Adapter.
func (claudeAdapter) Name() string { return "claude" }

// Matches implements Adapter.
func (claudeAdapter) Matches(program string) bool {
	return basenameMatch(program, "claude")
}

// claudeSafetyCheck finds Claude's trust prompt as it reads since late
// 2026, whose menu selects "No, exit" first; claudeTrustFolder is the
// option that answers it.
const (
	claudeSafetyCheck = "Quick safety check"
	claudeTrustFolder = "Yes, I trust this folder"
)

// claudeMCPServers and claudeMCPServer find Claude's MCP server dialogs,
// for several servers ("2 new MCP servers found in this project") and for
// one ("New MCP server found in this project: db"), which loom leaves to
// the person (TrustPromptLeftToUser).
const (
	claudeMCPServers = "new MCP server"
	claudeMCPServer  = "New MCP server found in this project"
)

// TrustPromptPatterns implements Adapter.
func (claudeAdapter) TrustPromptPatterns() []string {
	return []string{
		"Do you trust the files in this folder?",
		claudeMCPServers,
		claudeSafetyCheck,
		claudeMCPServer,
	}
}

// TrustPromptLeftToUser implements Adapter: the MCP server dialogs are the
// person's, since approving one starts a process the repository names.
func (claudeAdapter) TrustPromptLeftToUser(pattern string) bool {
	return pattern == claudeMCPServers || pattern == claudeMCPServer
}

// TrustPromptChoice implements Adapter: the safety check is answered by
// moving its menu onto claudeTrustFolder; the older prompt selects its yes
// already.
func (claudeAdapter) TrustPromptChoice(pattern string) string {
	if pattern == claudeSafetyCheck {
		return claudeTrustFolder
	}
	return ""
}

// TrustPromptResponse implements Adapter.
func (claudeAdapter) TrustPromptResponse() TrustPromptAction {
	return TrustPromptTapEnter
}

// PendingPromptPattern implements Adapter.
func (claudeAdapter) PendingPromptPattern() string {
	return "No, and tell Claude what to do differently"
}

// ApplyRecoveryFlag inserts --continue after "claude", preserving the
// original program's remaining flags. Returns program unchanged if
// --continue or --resume is already present.
func (claudeAdapter) ApplyRecoveryFlag(program string) string {
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--continue" || p == "--resume" {
			return program
		}
	}
	return insertAfterCommand(program, "--continue")
}

// ApplyResumeFlag inserts "--resume <sessionID>" after "claude". Returns
// program unchanged if --continue or --resume is already present, or if
// program or sessionID is empty.
func (claudeAdapter) ApplyResumeFlag(program, sessionID string) string {
	parts := strings.Fields(program)
	if len(parts) == 0 || sessionID == "" {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--continue" || p == "--resume" || strings.HasPrefix(p, "--resume=") {
			return program
		}
	}
	return insertAfterCommand(program, "--resume "+sessionID)
}

// remoteControlNameRe matches every run of characters that are not safe
// in a bare shell token. `tmux new-session` runs the program string
// through the shell, so a --remote-control session name derived from a
// user-supplied title must be reduced to this safe subset before it is
// appended.
var remoteControlNameRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ApplyRemoteControlFlag inserts "--remote-control <name>" after
// "claude", naming the remote session after sessionName (sanitized to a
// shell-safe token). When the title sanitizes to nothing the name is
// omitted and Claude auto-generates one. Returns program unchanged if a
// --remote-control flag is already present or if program is empty.
func (claudeAdapter) ApplyRemoteControlFlag(program, sessionName string) string {
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--remote-control" || strings.HasPrefix(p, "--remote-control=") {
			return program
		}
	}
	flag := "--remote-control"
	if name := sanitizeRemoteControlName(sessionName); name != "" {
		flag += " " + name
	}
	return insertAfterCommand(program, flag)
}

// sanitizeRemoteControlName reduces an arbitrary session title to a
// shell-safe, flag-safe token usable as a --remote-control name: spaces
// become dashes and any remaining unsafe characters are dropped. Returns
// "" when nothing usable remains. The result never begins with a dash,
// so it can't be mistaken for a flag by Claude's argument parser.
func sanitizeRemoteControlName(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "-")
	s = remoteControlNameRe.ReplaceAllString(s, "")
	return strings.Trim(s, "-_")
}

// ApplyPermissionModeFlag inserts "--permission-mode <mode>" after
// "claude". mode == "" or "default" is a no-op, leaving the mode to Claude
// (config.ClaudePermissionModes says what it picks); Claude's ask mode is
// "manual", passed like any other. Returns program unchanged if a
// --permission-mode flag is already present or if program is empty. mode
// is expected to come from config.ClaudePermissionModes, never free-typed
// user input, so no sanitization is applied (unlike
// ApplyRemoteControlFlag's sessionName).
func (claudeAdapter) ApplyPermissionModeFlag(program, mode string) string {
	if mode == "" || mode == "default" {
		return program
	}
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--permission-mode" || strings.HasPrefix(p, "--permission-mode=") {
			return program
		}
	}
	return insertAfterCommand(program, "--permission-mode "+mode)
}

// ApplyModelFlag inserts "--model '<model>'" after "claude". model == ""
// or "default" is a no-op — Claude's own default already matches.
// Returns program unchanged if a --model flag is already present or if
// program is empty.
//
// The value is single-quoted because tmux runs the composed program
// string through a shell (session/tmux/tmux.go passes it to new-session
// as one argument), and the [1m] long-context suffix contains square
// brackets — glob metacharacters that zsh, with its default nomatch,
// treats as a fatal error rather than a literal. model still comes from
// config.ClaudeModels rather than free-typed input; the quoting makes
// any metacharacter in an alias inert regardless.
func (claudeAdapter) ApplyModelFlag(program, model string) string {
	if model == "" || model == "default" {
		return program
	}
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--model" || strings.HasPrefix(p, "--model=") {
			return program
		}
	}
	return insertAfterCommand(program, "--model '"+model+"'")
}

// ApplyEffortFlag inserts "--effort <level>" after "claude". effort ==
// "" or "default" is a no-op — Claude's own default already matches.
// Returns program unchanged if a --effort flag is already present or
// if program is empty. effort is expected to come from
// config.ClaudeEfforts, never free-typed user input, so no
// sanitization is applied.
func (claudeAdapter) ApplyEffortFlag(program, effort string) string {
	if effort == "" || effort == "default" {
		return program
	}
	parts := strings.Fields(program)
	if len(parts) == 0 {
		return program
	}
	for _, p := range parts[1:] {
		if p == "--effort" || strings.HasPrefix(p, "--effort=") {
			return program
		}
	}
	return insertAfterCommand(program, "--effort "+effort)
}

// ApplyLoomContextFlag inserts "--append-system-prompt-file '<filePath>'"
// after "claude". The path is single-quoted because tmux runs the whole
// program string through the shell (session/tmux/tmux.go appends it as
// one argument), so an unquoted path with spaces would be word-split;
// loom's config-dir paths are assumed free of single quotes. filePath ==
// "" or an empty program is a no-op. Idempotent on loom's own flag+path
// fragment — a different user-supplied --append-system-prompt-file is
// left untouched and loom's is still added, but Claude reads only the
// last one of several (checked on 2.1.345), so the user's, which comes
// later, displaces loom's. Loom itself therefore adds exactly one, and for a
// session with instructions puts it last (session.instructionsProgram).
func (claudeAdapter) ApplyLoomContextFlag(program, filePath string) string {
	if filePath == "" {
		return program
	}
	if len(strings.Fields(program)) == 0 {
		return program
	}
	flag := "--append-system-prompt-file '" + filePath + "'"
	if strings.Contains(program, flag) {
		return program
	}
	return insertAfterCommand(program, flag)
}

// ApplySettingsFlag inserts "--settings '<path>'" after "claude". The path
// is single-quoted for the same reason as ApplyLoomContextFlag. An existing
// --settings flag wins: whether Claude merges two is unverified, so loom
// adds nothing rather than risk displacing the user's file.
func (claudeAdapter) ApplySettingsFlag(program, path string) string {
	if path == "" || len(strings.Fields(program)) == 0 || HasSettingsFlag(program) {
		return program
	}
	return insertAfterCommand(program, "--settings '"+path+"'")
}

// ApplyMCPConfigFlag inserts "--mcp-config '<path>'" after "claude". The path
// is single-quoted as ApplySettingsFlag quotes it, so a path holding a single
// quote is refused (hooks.SafePath's rule). Loom's own flag+path is
// idempotent; a different --mcp-config of the user's is left and loom's is
// still added.
func (claudeAdapter) ApplyMCPConfigFlag(program, path string) string {
	if path == "" || len(strings.Fields(program)) == 0 || strings.Contains(path, "'") {
		return program
	}
	flag := "--mcp-config '" + path + "'"
	if strings.Contains(program, flag) {
		return program
	}
	return insertAfterCommand(program, flag)
}

// ApplyClaudePluginDir inserts "--plugin-dir '<dir>'" after "claude": the
// loom mod for this launch (session/claudemod). dir must hold no single quote
// (hooks.SafePath).
func ApplyClaudePluginDir(program, dir string) string {
	if dir == "" || len(strings.Fields(program)) == 0 {
		return program
	}
	return insertAfterCommand(program, "--plugin-dir '"+dir+"'")
}
