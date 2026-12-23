// Package testenv keeps test binaries off the developer's real loom and
// Claude state.
//
// Every package whose tests can reach the config package's directory
// resolution (config.GetConfigDir, config.GetGlobalConfigDir,
// LoadStateFrom(""), LoadConfigFrom(""), the workspace registry, or a
// worktree created with an empty ConfigDir) calls IsolateLoomDirs from its
// TestMain. Without it an unmarked test resolves ~/.loom and reads or
// writes the developer's live workspaces.json, state.json and worktrees/,
// and a model that never learned the main Claude config dir links test
// accounts into ~/.claude, where a test's write through a link lands.
//
// Only test code imports this package.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
)

// The variables IsolateLoomDirs sets. EnvHome and EnvGlobalDir mirror
// config.EnvHome and config.EnvGlobalDir, and EnvClaudeTmpDir mirrors
// claudetmp.EnvTmpDir: this package cannot import those, so their tests
// assert the names agree. EnvClaudeConfigDir is the one account.MainDir
// reads, which TestIsolateLoomDirs_KeepsClaudesMainDirOffTheRealHome
// checks.
const (
	EnvHome      = "LOOM_HOME"
	EnvGlobalDir = "LOOM_GLOBAL_DIR"
	// EnvClaudeTmpDir is Claude Code's temp root override. loom archives
	// and sweeps the per-session dirs under that root, so no test may see
	// the developer's real one, which holds live sessions' scratchpads.
	EnvClaudeTmpDir = "CLAUDE_CODE_TMPDIR"
	// EnvClaudeConfigDir is the main Claude config dir's override, which
	// account.MainDir falls back to (before ~/.claude) when the default
	// account's identity is unknown. Extra accounts link the main dir's
	// entries into their own, so no test may see the developer's real one
	// (or the account dir the developer's shell runs as): a test writing
	// into an account dir would write through the link.
	EnvClaudeConfigDir = "CLAUDE_CONFIG_DIR"
)

// The variables IsolateLoomDirs clears: a loom launch's links to the daemon
// that launched it, which a test binary run from a loom session (a pane, a
// `loom job`) inherits. EnvModSocket and EnvLaunch mirror claudemod.EnvSocket
// and claudemod.EnvLaunch, EnvJob mirrors sched.EnvJob; their tests assert the
// names agree. Left set, a fake agent a test starts without a mod of its own
// (tools/fakeagent) says hello to the real daemon as the session and takes its
// mod's place, and the session's messages go undelivered.
const (
	EnvModSocket = "LOOM_MOD_SOCKET"
	EnvLaunch    = "LOOM_LAUNCH"
	EnvJob       = "LOOM_JOB"
	// EnvFlowAgent and EnvFlowRun mirror flow.EnvAgent and flow.EnvRun: the
	// marks of a flow's processes, inside which `loom job` asks for no message.
	EnvFlowAgent = "LOOM_FLOW_AGENT"
	EnvFlowRun   = "LOOM_FLOW_RUN"
	// EnvDaemonChild mirrors config.EnvDaemonChild: the mark of a command
	// the daemon runs, which makes replaceGuard refuse.
	EnvDaemonChild = "LOOM_DAEMON_CHILD"
)

// The session bus (cgroup spec §15, 14): IsolateLoomDirs points EnvDBus at a
// socket that doesn't exist, so no test shim or confiner reaches the
// developer's systemd, and keeps the real address in EnvRealDBus for the
// opt-in live test (-tags systemd_live) alone.
const (
	EnvDBus     = "DBUS_SESSION_BUS_ADDRESS"
	EnvRealDBus = "LOOM_TEST_REAL_DBUS"
)

// IsolateLoomDirs points LOOM_HOME, LOOM_GLOBAL_DIR, CLAUDE_CODE_TMPDIR and
// CLAUDE_CONFIG_DIR at fresh paths under one new temporary directory, for
// the rest of the process. HOME is left alone (git and other tools read
// it); with CLAUDE_CONFIG_DIR set, nothing in loom resolves ~/.claude. The
// CLAUDE_CONFIG_DIR one is created, empty, as a main config dir would be,
// and so is the CLAUDE_CODE_TMPDIR one, so a real Claude launched by an
// opt-in test finds its root's parent; Claude's own root (claude-<uid>
// inside it) is not, so it reads as absent and every archive operation is
// a no-op unless a test makes one. It also clears LOOM_MOD_SOCKET,
// LOOM_LAUNCH, LOOM_JOB and LOOM_DAEMON_CHILD, the links a loom session's
// environment holds to the real daemon, and the marks of a flow
// (LOOM_FLOW_AGENT, LOOM_FLOW_RUN), and points the session bus (EnvDBus) at a
// socket that doesn't exist, keeping the real address in EnvRealDBus. Call it
// from TestMain before m.Run and run the returned cleanup after it. Tests that
// need directories of their own still t.Setenv over these; the rest are
// isolated by default.
func IsolateLoomDirs() (cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "loom-test-dirs")
	if err != nil {
		return nil, fmt.Errorf("create isolated loom dirs: %w", err)
	}
	for name, sub := range map[string]string{EnvHome: "home", EnvGlobalDir: "global", EnvClaudeTmpDir: "claude-tmp", EnvClaudeConfigDir: "claude-config"} {
		if err := os.Setenv(name, filepath.Join(dir, sub)); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("set %s: %w", name, err)
		}
	}
	for _, name := range []string{EnvClaudeTmpDir, EnvClaudeConfigDir} {
		if err := os.Mkdir(os.Getenv(name), 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("create %s's dir: %w", name, err)
		}
	}
	for _, name := range []string{EnvModSocket, EnvLaunch, EnvJob, EnvFlowAgent, EnvFlowRun, EnvDaemonChild} {
		if err := os.Unsetenv(name); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("clear %s: %w", name, err)
		}
	}
	if real := os.Getenv(EnvDBus); real != "" && os.Getenv(EnvRealDBus) == "" {
		if err := os.Setenv(EnvRealDBus, real); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("keep %s: %w", EnvDBus, err)
		}
	}
	if err := os.Setenv(EnvDBus, "unix:path="+filepath.Join(dir, "no-bus")); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("set %s: %w", EnvDBus, err)
	}
	return func() { _ = os.RemoveAll(dir) }, nil
}

// MustIsolateLoomDirs is IsolateLoomDirs for a TestMain that has no other
// setup to unwind: on failure it prints the error and exits with status 1,
// before any test can run against the real directories.
func MustIsolateLoomDirs() (cleanup func()) {
	cleanup, err := IsolateLoomDirs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: %v\n", err)
		os.Exit(1)
	}
	return cleanup
}
