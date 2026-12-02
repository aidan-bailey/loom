package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session/hooks"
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
