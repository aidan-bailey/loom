package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mcpSentinel = "s3cret-token"

func nArgs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "a"
	}
	return out
}

func nEnv(n int) map[string]string {
	out := make(map[string]string, n)
	for i := 0; i < n; i++ {
		out[fmt.Sprintf("K%d", i)] = "v"
	}
	return out
}

func TestValidateMCPServers_Accepts(t *testing.T) {
	assert.NoError(t, ValidateMCPServers(nil))
	assert.NoError(t, ValidateMCPServers(map[string]MCPServer{}))

	full := MCPServer{Command: strings.Repeat("c", MaxMCPCommandBytes), Args: nArgs(MaxMCPArgs), Env: nEnv(MaxMCPEnv)}
	names := []string{"a", "A_b-9", strings.Repeat("n", 64), "d", "e", "f", "g", "h"}
	servers := map[string]MCPServer{}
	for _, n := range names {
		servers[n] = full
	}
	require.Len(t, servers, MaxMCPServers)
	assert.NoError(t, ValidateMCPServers(servers))
}

type mcpRefusal struct {
	name    string
	servers map[string]MCPServer
	// nameRefused marks the cases whose refusal is about the server name,
	// so the sentinel test puts it there.
	nameRefused bool
}

func mcpRefusals() []mcpRefusal {
	ok := MCPServer{Command: "c"}
	one := func(name string, s MCPServer) map[string]MCPServer { return map[string]MCPServer{name: s} }
	nine := map[string]MCPServer{}
	for i := 0; i < MaxMCPServers+1; i++ {
		nine[fmt.Sprintf("s%d", i)] = ok
	}
	return []mcpRefusal{
		{name: "nine servers", servers: nine},
		{name: "empty name", servers: one("", ok), nameRefused: true},
		{name: "65-char name", servers: one(strings.Repeat("n", 65), ok), nameRefused: true},
		{name: "space in name", servers: one("a b", ok), nameRefused: true},
		{name: "dot in name", servers: one("a.b", ok), nameRefused: true},
		{name: "non-ASCII name", servers: one("é", ok), nameRefused: true},
		{name: "empty command", servers: one("a", MCPServer{})},
		{name: "long command", servers: one("a", MCPServer{Command: strings.Repeat("c", MaxMCPCommandBytes+1)})},
		{name: "65 args", servers: one("a", MCPServer{Command: "c", Args: nArgs(MaxMCPArgs + 1)})},
		{name: "65 env", servers: one("a", MCPServer{Command: "c", Env: nEnv(MaxMCPEnv + 1)})},
		{name: "env key 1A", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"1A": "v"}})},
		{name: "env key A-B", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"A-B": "v"}})},
		{name: "empty env key", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"": "v"}})},
	}
}

func TestValidateMCPServers_Refuses(t *testing.T) {
	for _, tc := range mcpRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMCPServers(tc.servers)
			require.Error(t, err)
			assert.True(t, strings.HasPrefix(err.Error(), "mcp_servers:"), err.Error())
		})
	}
}

func TestValidateMCPServers_RefusalIsStable(t *testing.T) {
	servers := map[string]MCPServer{
		"a b": {Command: "c"},
		"z":   {},
	}
	want := "mcp_servers: a server name must be 1 to 64 letters, digits, _ or -"
	for i := 0; i < 50; i++ {
		err := ValidateMCPServers(servers)
		require.Error(t, err)
		assert.Equal(t, want, err.Error())
	}
}

func TestValidateMCPServers_NeverQuotesAValue(t *testing.T) {
	for _, tc := range mcpRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			servers := map[string]MCPServer{}
			for name, s := range tc.servers {
				if tc.nameRefused && name != "" {
					name = mcpSentinel + name
				}
				s2 := MCPServer{Command: s.Command, Args: append([]string{mcpSentinel}, s.Args...), Env: map[string]string{}}
				if s.Command != "" && len(s.Command) <= MaxMCPCommandBytes {
					s2.Command = mcpSentinel
				}
				for k, v := range s.Env {
					s2.Env[k] = v + mcpSentinel
				}
				servers[name] = s2
			}
			err := ValidateMCPServers(servers)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), mcpSentinel)
			assert.NotContains(t, err.Error(), "s3cret")
		})
	}
}
