package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

func TestMCPConfigPath(t *testing.T) {
	assert.Equal(t, "/cfg/mcp/loom_mytask.json", MCPConfigPath("/cfg", "my task"))
	assert.Equal(t, "/cfg/mcp", filepath.Dir(MCPConfigPath("/cfg", "fix/login")))
	assert.NotContains(t, filepath.Base(MCPConfigPath("/cfg", "it's")), "'")
}

func mcpTwoServers() map[string]MCPServer {
	return map[string]MCPServer{
		"full":  {Command: "npx", Args: []string{"-y", mcpSentinel}, Env: map[string]string{"TOKEN": mcpSentinel}},
		"empty": {Command: "bare"},
	}
}

func TestWriteMCPConfig_WritesClaudesFile(t *testing.T) {
	cfg := t.TempDir()
	path, err := WriteMCPConfig(cfg, "task", mcpTwoServers())
	require.NoError(t, err)
	assert.Equal(t, MCPConfigPath(cfg, "task"), path)

	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	di, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]map[string]map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	require.Len(t, got, 1)
	servers := got["mcpServers"]
	require.Len(t, servers, 2)
	assert.Equal(t, map[string]any{
		"type": "stdio", "command": "npx",
		"args": []any{"-y", mcpSentinel}, "env": map[string]any{"TOKEN": mcpSentinel},
	}, servers["full"])
	assert.Equal(t, map[string]any{
		"type": "stdio", "command": "bare", "args": []any{}, "env": map[string]any{},
	}, servers["empty"])
}

func TestWriteMCPConfig_TightensAnExistingDir(t *testing.T) {
	cfg := t.TempDir()
	dir := filepath.Join(cfg, "mcp")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))

	_, err := WriteMCPConfig(cfg, "task", mcpTwoServers())
	require.NoError(t, err)

	di, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
}

func TestWriteMCPConfig_OverwritesAtomically(t *testing.T) {
	cfg := t.TempDir()
	path := MCPConfigPath(cfg, "task")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	_, err := WriteMCPConfig(cfg, "task", map[string]MCPServer{"n": {Command: "new"}})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"new"`)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp.")
	}
}

func TestWriteMCPConfig_Refusals(t *testing.T) {
	servers := map[string]MCPServer{"a": {Command: mcpSentinel}}

	_, err := WriteMCPConfig("", "task", servers)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), mcpSentinel)

	quoted := filepath.Join(t.TempDir(), "it's")
	_, err = WriteMCPConfig(quoted, "task", servers)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), mcpSentinel)
	assert.NoDirExists(t, filepath.Join(quoted, "mcp"))

	file := filepath.Join(t.TempDir(), "afile")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err = WriteMCPConfig(file, "task", servers)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), mcpSentinel)
}

func TestBuildMCPConfigCommand(t *testing.T) {
	assert.Equal(t, "claude --mcp-config '/c/mcp/x.json'", BuildMCPConfigCommand("claude", "/c/mcp/x.json"))
	assert.Equal(t, "aider", BuildMCPConfigCommand("aider", "/c/mcp/x.json"))
}

func TestMCPFlag_SurvivesTheLaunchPaths(t *testing.T) {
	inst := hooksInstance(t, "claude")
	path := MCPConfigPath(inst.ConfigDir, inst.Title)
	inst.SetProgram(BuildMCPConfigCommand("claude --permission-mode plan", path))
	flag := "--mcp-config '" + path + "'"

	launch, _, err := inst.recoveryLaunch()
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(launch, flag), launch)
	assert.Contains(t, launch, "--continue")
	assert.Contains(t, launch, flag+" --permission-mode plan", "the flag stays in front of the flag it was inserted before")

	const id = "8c634184-0fe5-4b62-b437-8f364eeeefcc"
	transcript := filepath.Join(t.TempDir(), id+".jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte(`{"type":"user","message":{}}`+"\n"), 0o600))
	inst.claude = claudeState{sessionID: id, transcriptPath: transcript}
	launch, _, err = inst.recoveryLaunch()
	require.NoError(t, err)
	assert.Contains(t, launch, "--resume "+id)
	assert.Equal(t, 1, strings.Count(launch, flag), launch)

	le, err := inst.launchEnv(true)
	require.NoError(t, err)
	program, _ := inst.launchCommand(le, true)
	assert.Contains(t, program, flag)
}
