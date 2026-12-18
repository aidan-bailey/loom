package landq

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repoRoot is the repository root, one level above this package's directory.
// It skips the test where the source tree is not there (the Nix sandbox).
func repoRoot(t *testing.T) string {
	t.Helper()
	root := ".."
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("no repository root above the package")
	}
	return root
}

func TestRepoConfig_LoomsOwnChecksFileParses(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, ConfigFile))
	require.NoError(t, err)
	cfg, err := ParseConfig(data)
	require.NoError(t, err)

	byName := map[string]Check{}
	var names []string
	for _, c := range cfg.Checks {
		names = append(names, c.Name)
		byName[c.Name] = c
	}
	assert.Equal(t, []string{"race", "lint", "docs", "web", "flow"}, names)

	for _, n := range []string{"race", "lint", "docs"} {
		assert.Equal(t, When{}, byName[n].When, "%s runs on every land", n)
	}

	selects := func(name, path string) bool {
		sel, _ := cfg.Select([]string{path})
		for _, c := range sel {
			if c.Name == name {
				return true
			}
		}
		return false
	}
	for _, p := range []string{"internal/web/ui/x.ts", "internal/web/dist/a.js", "tools/webshot/main.go"} {
		assert.True(t, selects("web", p), "web selects %s", p)
		assert.False(t, selects("flow", p), "flow does not select %s", p)
	}
	assert.False(t, selects("web", "core/x.go"))
	assert.False(t, selects("flow", "core/x.go"))
	assert.True(t, selects("flow", "flow/lib/test.sh"))
	assert.False(t, selects("web", "flow/lib/test.sh"))

	for _, c := range cfg.Checks {
		for _, arg := range c.Command {
			if filepath.Dir(arg) == "script" || filepath.Dir(arg) == "flow/lib" || arg == "flow/lib/test.sh" {
				assert.FileExists(t, filepath.Join(root, arg), "%s's command names it", c.Name)
			}
		}
	}
}
