package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne checks the premise
// loom's superpowers copy rests on (spec 2026-12-02 §1.5): Claude loads a
// --plugin-dir plugin named superpowers in place of an installed, enabled
// superpowers@<marketplace>, its agents included, so a launch with flow never
// runs both. It runs
// against the default account (~/.claude: the test process's
// CLAUDE_CONFIG_DIR is IsolateLoomDirs' empty one, so the run drops it, as the
// other real-Claude tests do), skips when that account enables no
// superpowers, and spends a little haiku usage, so it only runs with
// LOOM_TEST_REAL_CLAUDE=1, never in CI.
func TestRealClaude_LoomsSuperpowersReplacesTheInstalledOne(t *testing.T) {
	if os.Getenv("LOOM_TEST_REAL_CLAUDE") != "1" {
		t.Skip("set LOOM_TEST_REAL_CLAUDE=1 to run against real Claude (costs money)")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude not installed")
	}
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	configDir := filepath.Join(home, ".claude")
	if !enablesSuperpowers(t, filepath.Join(configDir, "settings.json")) {
		t.Skipf("%s enables no superpowers@<marketplace> to replace", configDir)
	}

	root := filepath.Join(t.TempDir(), "flow")
	require.NoError(t, flow.Write(root))
	work := t.TempDir()
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name != "CLAUDE_CONFIG_DIR" && !probeScrubbed(name) {
			env = append(env, kv)
		}
	}
	cmd := exec.Command("claude", "-p", "Reply with the single word ok.", "--model", "haiku", "--max-turns", "1",
		"--plugin-dir", filepath.Join(root, flow.SuperpowersDir),
		"--output-format", "stream-json", "--verbose", "--include-hook-events")
	cmd.Dir, cmd.Env, cmd.Stdin = work, env, nil
	out, err := cmd.Output()
	require.NoError(t, err, string(out))

	var initEv map[string]any
	bootstraps := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev["subtype"] {
		case "init":
			initEv = ev
		case "hook_response":
			if s, _ := ev["output"].(string); strings.Contains(s, "You have superpowers") {
				bootstraps++
			}
		}
	}
	require.NotNil(t, initEv, "no init event:\n%s", out)

	var sources []string
	plugins, _ := initEv["plugins"].([]any)
	for _, p := range plugins {
		if m, _ := p.(map[string]any); m["name"] == "superpowers" {
			sources = append(sources, m["source"].(string))
		}
	}
	assert.Equal(t, []string{"superpowers@inline"}, sources, "only loom's copy loads")
	skills, _ := initEv["skills"].([]any)
	seen := map[string]int{}
	for _, s := range skills {
		seen[s.(string)]++
	}
	assert.Equal(t, 1, seen["superpowers:brainstorming"], "brainstorming listed once")
	assert.Equal(t, 1, seen["superpowers:delegated-subagent-driven-development"], "loom's own skill loads")
	for name, n := range seen {
		assert.Equal(t, 1, n, "%s listed %d times", name, n)
	}
	assert.Equal(t, 1, bootstraps, "exactly one superpowers bootstrap")
	agents, _ := initEv["agents"].([]any)
	assert.Contains(t, agents, "superpowers:implementer", "loom's copy's agents load")
}

// enablesSuperpowers reports whether the settings file enables a
// superpowers@<marketplace> plugin.
func enablesSuperpowers(t *testing.T, settings string) bool {
	t.Helper()
	b, err := os.ReadFile(settings)
	if os.IsNotExist(err) {
		return false
	}
	require.NoError(t, err)
	var s struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
	}
	require.NoError(t, json.Unmarshal(b, &s))
	for name, on := range s.EnabledPlugins {
		if on && strings.HasPrefix(name, "superpowers@") {
			return true
		}
	}
	return false
}
