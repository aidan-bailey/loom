package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/session/tmux"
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
	// envKeyRefused marks the cases whose refusal is about an env key, so
	// the sentinel test builds the keys from it.
	envKeyRefused bool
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
		{name: "env key 1A", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"1A": "v"}}), envKeyRefused: true},
		{name: "env key A-B", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"A-B": "v"}}), envKeyRefused: true},
		{name: "empty env key", servers: one("a", MCPServer{Command: "c", Env: map[string]string{"": "v"}}), envKeyRefused: true},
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
					if tc.envKeyRefused {
						k = mcpSentinel + k
					}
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

// withMCPFile writes a config file for inst's title and gives it the program
// that claims it, returning the file's path.
func withMCPFile(t *testing.T, inst *Instance, program string) string {
	t.Helper()
	path, err := WriteMCPConfig(inst.ConfigDir, inst.Title, mcpTwoServers())
	require.NoError(t, err)
	inst.SetProgram(BuildMCPConfigCommand(program, path))
	return path
}

func TestSweepMCPConfigs(t *testing.T) {
	cfg := t.TempDir()
	write := func(title string) string {
		path, err := WriteMCPConfig(cfg, title, mcpTwoServers())
		require.NoError(t, err)
		return path
	}
	claimed, alive, dead := write("claimed"), write("alive"), write("dead")
	tmp := filepath.Join(cfg, "mcp", "loom_dead.json.tmp.123")
	require.NoError(t, os.WriteFile(tmp, []byte("x"), 0o600))
	dir := filepath.Join(cfg, "mcp", "loom_dir.json")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	tmuxLs := func(out string, err error) cmd_test.MockCmdExec {
		return cmd_test.MockCmdExec{OutputFunc: func(c *exec.Cmd) ([]byte, error) {
			require.Contains(t, c.Args, "list-sessions")
			return []byte(out), err
		}}
	}
	titles := map[string]bool{"claimed": true}

	SweepMCPConfigs(cfg, titles, tmuxLs("", errors.New("no server")))
	for _, p := range []string{claimed, alive, dead, tmp} {
		assert.FileExists(t, p, "tmux unreachable: nothing is removed on a guess")
	}

	SweepMCPConfigs(cfg, titles, tmuxLs("loom_alive\nloom_term_x\n", nil))
	assert.FileExists(t, claimed)
	assert.FileExists(t, alive)
	assert.NoFileExists(t, dead)
	assert.NoFileExists(t, tmp, "a crashed write's temp file is unclaimed and not alive")
	assert.DirExists(t, dir, "a directory is never removed")
}

func TestSweepMCPConfigs_SlashTitles(t *testing.T) {
	cfg := t.TempDir()
	paths := map[string]string{}
	for _, title := range []string{"fix/login", "other/live", "dead/one"} {
		p, err := WriteMCPConfig(cfg, title, mcpTwoServers())
		require.NoError(t, err)
		paths[title] = p
	}
	ls := cmd_test.MockCmdExec{OutputFunc: func(c *exec.Cmd) ([]byte, error) {
		return []byte("loom_fix/login\nloom_other/live\n"), nil
	}}

	SweepMCPConfigs(cfg, map[string]bool{"fix/login": true}, ls)

	assert.FileExists(t, paths["fix/login"], "claimed and alive")
	assert.FileExists(t, paths["other/live"], "unclaimed but its session is alive")
	assert.NoFileExists(t, paths["dead/one"], "unclaimed and dead")
}

func TestRemoveUnstartedMCPConfig(t *testing.T) {
	t.Cleanup(tmux.SetLivenessProbeTimeoutForTest(20 * time.Millisecond))
	onTmux := func(srv *fakeTmuxServer) func(*Instance) {
		return func(inst *Instance) {
			inst.setTmuxSession(tmux.NewSessionWithDeps(inst.Title, "claude", srv, srv.runner()))
		}
	}
	for _, tc := range []struct {
		name    string
		program string
		setup   func(*Instance)
		removed bool
	}{
		{"no tmux session", "claude", func(*Instance) {}, true},
		{"a dead session: the usual failed start", "claude", onTmux(&fakeTmuxServer{}), true},
		{"an alive session", "claude", onTmux(&fakeTmuxServer{probe: func() error { return nil }}), false},
		{"an unanswered probe", "claude", onTmux(&fakeTmuxServer{probe: func() error {
			time.Sleep(60 * time.Millisecond)
			return errors.New("signal: killed")
		}}), false},
		{"a started instance", "claude", func(inst *Instance) { inst.setStarted(true) }, false},
		{"a record without the flag", "", func(*Instance) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := hooksInstance(t, "claude")
			path, err := WriteMCPConfig(inst.ConfigDir, inst.Title, mcpTwoServers())
			require.NoError(t, err)
			if tc.program != "" {
				inst.SetProgram(BuildMCPConfigCommand(tc.program, path))
			}
			tc.setup(inst)

			inst.RemoveUnstartedMCPConfig()

			if tc.removed {
				assert.NoFileExists(t, path)
			} else {
				assert.FileExists(t, path)
			}
		})
	}
}

func TestKill_RemovesTheMCPConfig(t *testing.T) {
	inst := newTestStartedInstance(t)
	inst.ConfigDir = t.TempDir()
	path := withMCPFile(t, inst, "claude")

	require.NoError(t, inst.Kill())

	assert.NoFileExists(t, path)
	assert.DirExists(t, filepath.Dir(path), "mcp/ stays")
}

func TestKill_KeepsTheMCPConfigOfARecordThatNeverAskedForIt(t *testing.T) {
	inst := newTestStartedInstance(t)
	inst.ConfigDir = t.TempDir()
	path := withMCPFile(t, inst, "claude")
	inst.SetProgram("claude")

	require.NoError(t, inst.Kill())

	assert.FileExists(t, path)
}

func TestKill_KeepsTheMCPConfigOfASessionHoldingTheName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		listing string
		kept    bool
	}{
		{"held elsewhere", "loom_held\t/somewhere/else\n", true},
		{"its own", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &fakeTmuxServer{}
			inst, _, _ := newStartFixtureOn(t, "held", srv)
			require.NoError(t, inst.Start(true))
			runner := srv.runner()
			runner.OutputFunc = func(*exec.Cmd) ([]byte, error) { return []byte(tc.listing), nil }
			inst.setTmuxSession(tmux.NewSessionWithDeps("held", "claude", srv, runner))
			path := withMCPFile(t, inst, "claude")

			require.NoError(t, inst.Kill())

			if tc.kept {
				assert.FileExists(t, path)
			} else {
				assert.NoFileExists(t, path)
			}
		})
	}
}

func TestKill_AFailedKillKeepsTheMCPConfig(t *testing.T) {
	t.Cleanup(tmux.SetLivenessProbeTimeoutForTest(20 * time.Millisecond))
	srv := &fakeTmuxServer{failKill: true, probe: func() error {
		time.Sleep(60 * time.Millisecond)
		return errors.New("signal: killed")
	}}
	inst := newTestPausableInstanceWithExec(t, srv.runner())
	withConfigDir(inst)
	path := withMCPFile(t, inst, "claude")

	require.Error(t, inst.Kill())
	assert.True(t, inst.isStarted(), "the instance is restored for a retry")
	assert.FileExists(t, path, "its Program still names the file")

	srv.mu.Lock()
	srv.failKill, srv.probe = false, nil
	srv.mu.Unlock()
	require.NoError(t, inst.Kill())
	assert.NoFileExists(t, path)
}

func TestPause_KeepsTheMCPConfig(t *testing.T) {
	inst := newTestPausableInstance(t)
	withConfigDir(inst)
	path := withMCPFile(t, inst, "claude")

	require.NoError(t, inst.Pause(nil))

	assert.FileExists(t, path)
}

func TestStart_ARefusedNameRemovesTheMCPConfig(t *testing.T) {
	taken := func() *fakeTmuxServer { return &fakeTmuxServer{probe: func() error { return nil }} }

	t.Run("claimed", func(t *testing.T) {
		inst, _, _ := newStartFixtureOn(t, "taken", taken())
		path := withMCPFile(t, inst, "claude")

		err := inst.Start(true)

		require.ErrorIs(t, err, tmux.ErrSessionExists)
		assert.NoFileExists(t, path)
	})
	t.Run("a record without the flag", func(t *testing.T) {
		inst, _, _ := newStartFixtureOn(t, "taken", taken())
		path := withMCPFile(t, inst, "claude")
		inst.SetProgram("claude")

		require.ErrorIs(t, inst.Start(true), tmux.ErrSessionExists)
		assert.FileExists(t, path)
	})
	t.Run("an unanswered probe", func(t *testing.T) {
		t.Cleanup(tmux.SetLivenessProbeTimeoutForTest(20 * time.Millisecond))
		srv := &fakeTmuxServer{probe: func() error {
			time.Sleep(60 * time.Millisecond)
			return errors.New("signal: killed")
		}}
		inst, _, _ := newStartFixtureOn(t, "loaded", srv)
		path := withMCPFile(t, inst, "claude")

		err := inst.Start(true)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "may still be running")
		assert.FileExists(t, path)
	})
}

func TestStart_FailedStartThenRemoveUnstartedMCPConfig(t *testing.T) {
	inst, _, _ := newStartFixture(t, "fails")
	path := withMCPFile(t, inst, "claude")

	require.Error(t, inst.Start(true))
	inst.RemoveUnstartedMCPConfig()

	assert.NoFileExists(t, path)
}
