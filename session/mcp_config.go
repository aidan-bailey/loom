package session

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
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
