package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/tmux"
)

// MCPServer is one stdio MCP server of a session's Claude MCP config. It has
// no JSON tags: it crosses the daemon's socket inside core.NewInstance by its
// field names, as the rest of NewInstance does. Command, Args and Env hold
// secrets: nothing logs, replies with or notices them.
type MCPServer struct {
	Command string
	Args    []string
	Env     map[string]string
}

const (
	// MaxMCPServers is the most servers one session's config may hold.
	MaxMCPServers = 8
	// MaxMCPCommandBytes is the longest a server's command may be, in bytes.
	MaxMCPCommandBytes = 4096
	// MaxMCPArgs is the most args one server may carry.
	MaxMCPArgs = 64
	// MaxMCPEnv is the most env entries one server may carry.
	MaxMCPEnv = 64
)

var (
	mcpServerNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	mcpEnvNameRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidateMCPServers checks a create's MCP servers against the limits. A nil
// or empty map is valid (a create without servers). The servers are checked
// in sorted name order so the refusal for a given map is the same on every
// run. No error names a server or quotes a value: they are secrets. It
// touches no file and checks no command's meaning.
func ValidateMCPServers(servers map[string]MCPServer) error {
	if len(servers) == 0 {
		return nil
	}
	if len(servers) > MaxMCPServers {
		return fmt.Errorf("mcp_servers: at most %d servers", MaxMCPServers)
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := servers[name]
		if !mcpServerNameRE.MatchString(name) {
			return errors.New("mcp_servers: a server name must be 1 to 64 letters, digits, _ or -")
		}
		if s.Command == "" {
			return errors.New("mcp_servers: a server's command is empty")
		}
		if len(s.Command) > MaxMCPCommandBytes {
			return fmt.Errorf("mcp_servers: a server's command is over %d bytes", MaxMCPCommandBytes)
		}
		if len(s.Args) > MaxMCPArgs {
			return fmt.Errorf("mcp_servers: a server has more than %d args", MaxMCPArgs)
		}
		if len(s.Env) > MaxMCPEnv {
			return fmt.Errorf("mcp_servers: a server has more than %d env entries", MaxMCPEnv)
		}
		for key := range s.Env {
			if !mcpEnvNameRE.MatchString(key) {
				return errors.New("mcp_servers: an env name must start with a letter or _ and hold letters, digits or _")
			}
		}
	}
	return nil
}

// MCPConfigPath is the MCP config file of the session titled title: one path
// segment under <configDir>/mcp/, named as its hooks folder is (the tmux name,
// path-escaped).
func MCPConfigPath(configDir, title string) string {
	return filepath.Join(configDir, "mcp", hooksFolderName(title)+".json")
}

// WriteMCPConfig writes servers as Claude's MCP config for the session titled
// title and returns the file's path. The file is 0600 in a 0700 directory and
// replaced atomically: its values are secrets. A refused dir (empty, or one
// holding a single quote, which the --mcp-config flag could not quote) writes
// nothing. Errors name the step and the path, never a value.
func WriteMCPConfig(configDir, title string, servers map[string]MCPServer) (string, error) {
	if configDir == "" {
		return "", errors.New("write mcp config: no config dir")
	}
	path := MCPConfigPath(configDir, title)
	if !hooks.SafePath(path) {
		return "", fmt.Errorf("write mcp config: %s cannot be quoted in a launch flag", path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("write mcp config: create %s: %w", dir, err)
	}
	// The dir may predate this write, or the umask may have narrowed the mode.
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("write mcp config: chmod %s: %w", dir, err)
	}
	type entry struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	out := make(map[string]entry, len(servers))
	for name, s := range servers {
		e := entry{Type: "stdio", Command: s.Command, Args: s.Args, Env: s.Env}
		if e.Args == nil {
			e.Args = []string{}
		}
		if e.Env == nil {
			e.Env = map[string]string{}
		}
		out[name] = e
	}
	data, err := json.Marshal(map[string]any{"mcpServers": out})
	if err != nil {
		// encoding/json's errors can quote a value: say only the step.
		return "", fmt.Errorf("write mcp config: encode for %s failed", path)
	}
	if err := config.AtomicWriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write mcp config: write %s: %w", path, err)
	}
	return path, nil
}

// BuildMCPConfigCommand returns program with Claude's --mcp-config flag
// pointing at path. The adapter registry no-ops for non-Claude programs.
func BuildMCPConfigCommand(program, path string) string {
	return defaultRegistry.Lookup(program).ApplyMCPConfigFlag(program, path)
}

// claimsMCPConfig reports whether the record's Program carries the flag for
// exactly path: a record that never asked for the file has no claim on it.
func claimsMCPConfig(program, path string) bool {
	return IsClaudeProgram(program) && BuildMCPConfigCommand(program, path) == program
}

// removeMCPConfig removes the record's MCP config file when its Program claims
// it. A missing file is not an error; any other failure is logged and the next
// load's sweep retries. The file's content is never read. Kill calls it last,
// after every other cleanup succeeded: a kill that fails restores the
// instance, whose Program still names the file.
func (i *Instance) removeMCPConfig() {
	if i.ConfigDir == "" {
		return
	}
	path := MCPConfigPath(i.ConfigDir, i.Title)
	if !claimsMCPConfig(i.Program(), path) {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.For("session").Debug("mcp_config.remove_failed", "title", i.Title, "err", err)
	}
}

// RemoveUnstartedMCPConfig removes the file of an instance that never
// started, or whose start failed. A started instance keeps it (Kill owns it).
// With a tmux session on the instance (Start sets it before it makes the
// worktree) it removes only when the session is confirmed Dead, as the failed
// start's cleanup requires: a live session or an unanswered probe keeps the
// file, left to the load's sweep.
func (i *Instance) RemoveUnstartedMCPConfig() {
	if i.isStarted() {
		return
	}
	if ts := i.getTmuxSession(); ts != nil && ts.SessionLiveness() != tmux.LivenessDead {
		return
	}
	i.removeMCPConfig()
}

// SweepMCPConfigs removes MCP config files under configDir that no instance
// claims and whose tmux session is not running. claimedTitles holds the title
// of every record of the workspace. If tmux cannot be queried nothing is
// removed. Only regular files go, by os.Remove; a crashed write's temp file is
// unclaimed and so swept.
func SweepMCPConfigs(configDir string, claimedTitles map[string]bool, cmdExec internalexec.Executor) {
	if configDir == "" {
		return
	}
	sweepTitleFiles(filepath.Join(configDir, "mcp"), []string{".json"}, claimedTitles, cmdExec, "mcp_config.sweep_failed")
}

// sweepTitleFiles removes the regular files in root that are not a claimed
// title's or a running tmux session's: a file is one of theirs when its name
// is the title's folder name (hooksFolderName) plus one of exts. If tmux
// cannot be queried nothing is removed. failed names the log record of a
// removal that failed.
func sweepTitleFiles(root string, exts []string, claimedTitles map[string]bool, cmdExec internalexec.Executor, failed string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	claimed := make(map[string]bool, len(claimedTitles)*len(exts))
	for title := range claimedTitles {
		for _, ext := range exts {
			claimed[hooksFolderName(title)+ext] = true
		}
	}
	var unclaimed []string
	for _, e := range entries {
		if e.Type().IsRegular() && !claimed[e.Name()] {
			unclaimed = append(unclaimed, e.Name())
		}
	}
	if len(unclaimed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), reconcileTmuxTimeout)
	defer cancel()
	out, err := cmdExec.Output(tmux.Command(ctx, "list-sessions", "-F", "#{session_name}"))
	if err != nil {
		return
	}
	alive := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			for _, ext := range exts {
				alive[url.PathEscape(name)+ext] = true
			}
		}
	}
	for _, name := range unclaimed {
		if alive[name] {
			continue
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			log.For("session").Debug(failed, "file", name, "err", err)
		}
	}
}
