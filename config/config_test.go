package config

import (
	"fmt"
	"github.com/aidan-bailey/loom/internal/testenv"
	"github.com/aidan-bailey/loom/log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain runs before all tests to set up the test environment
func TestMain(m *testing.M) {
	// Initialize the logger before any tests run
	_ = log.Initialize("", false)

	// These tests exercise directory resolution itself, the default
	// included ($HOME/.loom once LOOM_HOME, CLAUDE_SQUAD_HOME and
	// LOOM_GLOBAL_DIR are unset), so unlike every other package's
	// TestMain this one leaves those unset and isolates HOME instead: a
	// test that sets nothing resolves <throwaway home>/.loom, never the
	// developer's real ~/.loom. Tests that need their own directories set
	// them with (t.)Setenv, and restoring HOME restores the throwaway.
	home, err := os.MkdirTemp("", "loom-config-home")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdir throwaway home: %v\n", err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Unsetenv("LOOM_HOME")
	os.Unsetenv("CLAUDE_SQUAD_HOME")
	os.Unsetenv("LOOM_GLOBAL_DIR")

	exitCode := m.Run()
	os.RemoveAll(home)
	log.Close()
	os.Exit(exitCode)
}

// TestTestenvNamesMatchConfig guards internal/testenv, which every other
// package's TestMain uses to isolate these directories but which cannot
// import config (these tests import it): its variable names must be the
// ones config resolves.
func TestTestenvNamesMatchConfig(t *testing.T) {
	assert.Equal(t, EnvHome, testenv.EnvHome)
	assert.Equal(t, EnvGlobalDir, testenv.EnvGlobalDir)
	assert.Equal(t, EnvDaemonChild, testenv.EnvDaemonChild)
}

// TestDefaultDirsResolveUnderThrowawayHome pins TestMain's isolation: with
// nothing set, both dirs resolve under the throwaway HOME, not the
// developer's.
func TestDefaultDirsResolveUnderThrowawayHome(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	want := filepath.Join(home, ".loom")
	got, err := GetConfigDir()
	require.NoError(t, err)
	assert.Equal(t, want, got)
	got, err = GetGlobalConfigDir()
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.True(t, strings.HasPrefix(want, os.TempDir()), "HOME %q must be TestMain's throwaway", home)
}

func TestGetClaudeCommand(t *testing.T) {
	originalShell := os.Getenv("SHELL")
	originalPath := os.Getenv("PATH")
	defer func() {
		os.Setenv("SHELL", originalShell)
		os.Setenv("PATH", originalPath)
	}()

	t.Run("finds claude in PATH", func(t *testing.T) {
		// Create a temporary directory with a mock claude executable
		tempDir := t.TempDir()
		claudePath := filepath.Join(tempDir, "claude")

		// Create a mock executable
		err := os.WriteFile(claudePath, []byte("#!/bin/bash\necho 'mock claude'"), 0755)
		require.NoError(t, err)

		// Set PATH to include our temp directory
		os.Setenv("PATH", tempDir+":"+originalPath)
		os.Setenv("SHELL", "/bin/bash")

		result, err := GetClaudeCommand()

		assert.NoError(t, err)
		assert.True(t, strings.Contains(result, "claude"))
	})

	t.Run("handles missing claude command", func(t *testing.T) {
		// Set PATH to a directory that doesn't contain claude
		tempDir := t.TempDir()
		os.Setenv("PATH", tempDir)
		os.Setenv("SHELL", "/bin/bash")

		result, err := GetClaudeCommand()

		assert.Error(t, err)
		assert.Equal(t, "", result)
		assert.Contains(t, err.Error(), "claude command not found")
	})

	t.Run("handles empty SHELL environment", func(t *testing.T) {
		// Create a temporary directory with a mock claude executable
		tempDir := t.TempDir()
		claudePath := filepath.Join(tempDir, "claude")

		// Create a mock executable
		err := os.WriteFile(claudePath, []byte("#!/bin/bash\necho 'mock claude'"), 0755)
		require.NoError(t, err)

		// Set PATH and unset SHELL
		os.Setenv("PATH", tempDir+":"+originalPath)
		os.Unsetenv("SHELL")

		result, err := GetClaudeCommand()

		assert.NoError(t, err)
		assert.True(t, strings.Contains(result, "claude"))
	})

	t.Run("handles alias parsing", func(t *testing.T) {
		// Test core alias formats
		aliasRegex := regexp.MustCompile(`(?:aliased to|->|=)\s*([^\s]+)`)

		// Standard alias format
		output := "claude: aliased to /usr/local/bin/claude"
		matches := aliasRegex.FindStringSubmatch(output)
		assert.Len(t, matches, 2)
		assert.Equal(t, "/usr/local/bin/claude", matches[1])

		// Direct path (no alias)
		output = "/usr/local/bin/claude"
		matches = aliasRegex.FindStringSubmatch(output)
		assert.Len(t, matches, 0)
	})
}

func TestDefaultConfig(t *testing.T) {
	t.Run("creates config with default values", func(t *testing.T) {
		config := DefaultConfig()

		assert.NotNil(t, config)
		assert.NotEmpty(t, config.DefaultProgram)
		assert.NotEmpty(t, config.BranchPrefix)
		assert.True(t, strings.HasSuffix(config.BranchPrefix, "/"))
	})

}

func TestGetConfigDir(t *testing.T) {
	t.Run("returns default config directory when env var not set", func(t *testing.T) {
		originalEnv := os.Getenv("LOOM_HOME")
		os.Unsetenv("LOOM_HOME")
		defer os.Setenv("LOOM_HOME", originalEnv)

		configDir, err := GetConfigDir()

		// Computed, never touched: HOME is TestMain's throwaway.
		home, homeErr := os.UserHomeDir()
		require.NoError(t, homeErr)
		assert.NoError(t, err)
		assert.Equal(t, filepath.Join(home, ".loom"), configDir)
		assert.True(t, filepath.IsAbs(configDir))
	})

	t.Run("uses LOOM_HOME when set", func(t *testing.T) {
		customDir := t.TempDir()
		os.Setenv("LOOM_HOME", customDir)
		defer os.Unsetenv("LOOM_HOME")

		configDir, err := GetConfigDir()

		assert.NoError(t, err)
		assert.Equal(t, customDir, configDir)
	})

	t.Run("LOOM_HOME takes precedence over HOME", func(t *testing.T) {
		customDir := t.TempDir()
		os.Setenv("LOOM_HOME", customDir)
		defer os.Unsetenv("LOOM_HOME")

		originalHome := os.Getenv("HOME")
		os.Setenv("HOME", t.TempDir())
		defer os.Setenv("HOME", originalHome)

		configDir, err := GetConfigDir()

		assert.NoError(t, err)
		assert.Equal(t, customDir, configDir)
	})

	t.Run("expands tilde in LOOM_HOME", func(t *testing.T) {
		originalHome := os.Getenv("HOME")
		tempHome := t.TempDir()
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		os.Setenv("LOOM_HOME", "~/.my-loom")
		defer os.Unsetenv("LOOM_HOME")

		configDir, err := GetConfigDir()

		assert.NoError(t, err)
		assert.Equal(t, filepath.Join(tempHome, ".my-loom"), configDir)
	})

	t.Run("expands bare tilde in LOOM_HOME", func(t *testing.T) {
		originalHome := os.Getenv("HOME")
		tempHome := t.TempDir()
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		os.Setenv("LOOM_HOME", "~")
		defer os.Unsetenv("LOOM_HOME")

		configDir, err := GetConfigDir()

		assert.NoError(t, err)
		assert.Equal(t, tempHome, configDir)
	})

	t.Run("rejects relative path in LOOM_HOME", func(t *testing.T) {
		os.Setenv("LOOM_HOME", "relative/path")
		defer os.Unsetenv("LOOM_HOME")

		_, err := GetConfigDir()

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "LOOM_HOME must be an absolute path")
	})

	t.Run("legacy CLAUDE_SQUAD_HOME still honored when LOOM_HOME unset", func(t *testing.T) {
		os.Unsetenv("LOOM_HOME")
		customDir := t.TempDir()
		os.Setenv("CLAUDE_SQUAD_HOME", customDir)
		defer os.Unsetenv("CLAUDE_SQUAD_HOME")

		configDir, err := GetConfigDir()

		assert.NoError(t, err)
		assert.Equal(t, customDir, configDir)
	})
}

func TestLoadConfig(t *testing.T) {
	t.Run("returns default config when file doesn't exist", func(t *testing.T) {
		// Use a temporary home directory to avoid interfering with real config
		originalHome := os.Getenv("HOME")
		tempHome := t.TempDir()
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		config := LoadConfig()

		assert.NotNil(t, config)
		assert.NotEmpty(t, config.DefaultProgram)
		assert.NotEmpty(t, config.BranchPrefix)
	})

	t.Run("loads valid config file", func(t *testing.T) {
		// Create a temporary config directory
		tempHome := t.TempDir()
		configDir := filepath.Join(tempHome, ".loom")
		err := os.MkdirAll(configDir, 0755)
		require.NoError(t, err)

		// Create a test config file
		configPath := filepath.Join(configDir, ConfigFileName)
		configContent := `{
			"default_program": "test-claude",
			"branch_prefix": "test/"
		}`
		err = os.WriteFile(configPath, []byte(configContent), 0644)
		require.NoError(t, err)

		// Override HOME environment
		originalHome := os.Getenv("HOME")
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		config := LoadConfig()

		assert.NotNil(t, config)
		assert.Equal(t, "test-claude", config.DefaultProgram)
		assert.Equal(t, "test/", config.BranchPrefix)
	})

	t.Run("ignores legacy daemon_poll_interval key", func(t *testing.T) {
		tempHome := t.TempDir()
		configDir := filepath.Join(tempHome, ".loom")
		require.NoError(t, os.MkdirAll(configDir, 0755))

		configPath := filepath.Join(configDir, ConfigFileName)
		configContent := `{
			"default_program": "test-claude",
			"daemon_poll_interval": 2000,
			"branch_prefix": "test/"
		}`
		require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0644))

		originalHome := os.Getenv("HOME")
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		config := LoadConfig()

		assert.NotNil(t, config)
		assert.Equal(t, "test-claude", config.DefaultProgram)
		assert.Equal(t, "test/", config.BranchPrefix)
	})

	t.Run("returns default config on invalid JSON", func(t *testing.T) {
		// Create a temporary config directory
		tempHome := t.TempDir()
		configDir := filepath.Join(tempHome, ".loom")
		err := os.MkdirAll(configDir, 0755)
		require.NoError(t, err)

		// Create an invalid config file
		configPath := filepath.Join(configDir, ConfigFileName)
		invalidContent := `{"invalid": json content}`
		err = os.WriteFile(configPath, []byte(invalidContent), 0644)
		require.NoError(t, err)

		// Override HOME environment
		originalHome := os.Getenv("HOME")
		os.Setenv("HOME", tempHome)
		defer os.Setenv("HOME", originalHome)

		config := LoadConfig()

		// Should return default config when JSON is invalid
		assert.NotNil(t, config)
		assert.NotEmpty(t, config.DefaultProgram)
	})
}

// TestLoadConfigFrom_CorruptFileQuarantined drives F8 for config.json.
// Mirrors the state.json policy: rename corrupt input to
// config.json.corrupted-<timestamp> so the next save cannot silently
// clobber the evidence with defaults.
func TestLoadConfigFrom_CorruptFileQuarantined(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName)
	require.NoError(t, os.WriteFile(configPath, []byte("{not-json"), 0644))

	cfg := LoadConfigFrom(dir)
	assert.NotNil(t, cfg)
	assert.NotEmpty(t, cfg.DefaultProgram, "defaults must still be returned")

	_, err := os.Stat(configPath)
	assert.True(t, os.IsNotExist(err), "corrupt config.json must be moved aside")

	entries, err := os.ReadDir(dir)
	assert.NoError(t, err)
	var quarantined string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ConfigFileName+".corrupted-") {
			quarantined = filepath.Join(dir, e.Name())
			break
		}
	}
	assert.NotEmpty(t, quarantined, "quarantined corrupt config must exist with .corrupted-<ts> suffix")
	if quarantined != "" {
		body, err := os.ReadFile(quarantined)
		assert.NoError(t, err)
		assert.Equal(t, "{not-json", string(body))
	}
}

func TestGetProgram(t *testing.T) {
	t.Run("no profiles returns default_program as-is", func(t *testing.T) {
		cfg := &Config{Settings: Settings{DefaultProgram: "/usr/local/bin/claude"}}
		assert.Equal(t, "/usr/local/bin/claude", cfg.GetProgram())
	})

	t.Run("profiles defined and default_program matches a profile name", func(t *testing.T) {
		cfg := &Config{Settings: Settings{
			DefaultProgram: "claude",
			Profiles: []Profile{
				{Name: "claude", Program: "/usr/local/bin/claude"},
				{Name: "aider", Program: "aider --model ollama_chat/gemma3:1b"},
			},
		}}
		assert.Equal(t, "/usr/local/bin/claude", cfg.GetProgram())
	})

	t.Run("profiles defined but default_program does not match any profile", func(t *testing.T) {
		cfg := &Config{Settings: Settings{
			DefaultProgram: "some-other-program",
			Profiles: []Profile{
				{Name: "claude", Program: "/usr/local/bin/claude"},
			},
		}}
		assert.Equal(t, "some-other-program", cfg.GetProgram())
	})
}

func TestRemoteControlEnabled(t *testing.T) {
	t.Run("nil (absent from config) defaults to enabled", func(t *testing.T) {
		cfg := &Config{}
		assert.True(t, cfg.RemoteControlEnabled())
	})

	t.Run("explicit true is enabled", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudeRemoteControl: boolPtr(true)}}
		assert.True(t, cfg.RemoteControlEnabled())
	})

	t.Run("explicit false disables", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudeRemoteControl: boolPtr(false)}}
		assert.False(t, cfg.RemoteControlEnabled())
	})

	t.Run("DefaultConfig enables it", func(t *testing.T) {
		assert.True(t, DefaultConfig().RemoteControlEnabled())
	})
}

func TestPermissionMode(t *testing.T) {
	t.Run("nil (absent from config) defaults to \"default\"", func(t *testing.T) {
		cfg := &Config{}
		assert.Equal(t, "default", cfg.PermissionMode())
	})

	t.Run("explicit value round-trips", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudePermissionMode: stringPtr("acceptEdits")}}
		assert.Equal(t, "acceptEdits", cfg.PermissionMode())
	})

	t.Run("explicit \"default\" round-trips", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudePermissionMode: stringPtr("default")}}
		assert.Equal(t, "default", cfg.PermissionMode())
	})

	t.Run("DefaultConfig sets \"default\" explicitly", func(t *testing.T) {
		cfg := DefaultConfig()
		if assert.NotNil(t, cfg.ClaudePermissionMode) {
			assert.Equal(t, "default", *cfg.ClaudePermissionMode)
		}
		assert.Equal(t, "default", cfg.PermissionMode())
	})
}

func TestClaudePermissionModes(t *testing.T) {
	assert.Equal(t, []string{"default", "manual", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}, ClaudePermissionModes)
}

func TestHeadroomProxyEnabled(t *testing.T) {
	t.Run("nil (absent from config) defaults to disabled", func(t *testing.T) {
		cfg := &Config{}
		assert.False(t, cfg.HeadroomProxyEnabled())
	})

	t.Run("explicit true is enabled", func(t *testing.T) {
		cfg := &Config{Settings: Settings{HeadroomProxy: boolPtr(true)}}
		assert.True(t, cfg.HeadroomProxyEnabled())
	})

	t.Run("explicit false is disabled", func(t *testing.T) {
		cfg := &Config{Settings: Settings{HeadroomProxy: boolPtr(false)}}
		assert.False(t, cfg.HeadroomProxyEnabled())
	})

	t.Run("DefaultConfig disables it", func(t *testing.T) {
		assert.False(t, DefaultConfig().HeadroomProxyEnabled())
	})
}

func TestCacheTTL1hEnabled(t *testing.T) {
	t.Run("nil (absent from config) defaults to disabled", func(t *testing.T) {
		cfg := &Config{}
		assert.False(t, cfg.CacheTTL1hEnabled())
	})

	t.Run("explicit true is enabled", func(t *testing.T) {
		cfg := &Config{Settings: Settings{CacheTTL1h: boolPtr(true)}}
		assert.True(t, cfg.CacheTTL1hEnabled())
	})

	t.Run("explicit false is disabled", func(t *testing.T) {
		cfg := &Config{Settings: Settings{CacheTTL1h: boolPtr(false)}}
		assert.False(t, cfg.CacheTTL1hEnabled())
	})

	t.Run("DefaultConfig disables it", func(t *testing.T) {
		assert.False(t, DefaultConfig().CacheTTL1hEnabled())
	})
}

func TestModel(t *testing.T) {
	t.Run("nil (absent from config) defaults to \"default\"", func(t *testing.T) {
		cfg := &Config{}
		assert.Equal(t, "default", cfg.Model())
	})

	t.Run("explicit value round-trips", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudeModel: stringPtr("opus")}}
		assert.Equal(t, "opus", cfg.Model())
	})

	t.Run("DefaultConfig sets \"default\" explicitly", func(t *testing.T) {
		cfg := DefaultConfig()
		if assert.NotNil(t, cfg.ClaudeModel) {
			assert.Equal(t, "default", *cfg.ClaudeModel)
		}
		assert.Equal(t, "default", cfg.Model())
	})
}

func TestClaudeModels(t *testing.T) {
	assert.Equal(t, []ClaudeModel{
		{"default", false},
		{"sonnet", true},
		{"opus", true},
		{"fable", true},
		{"haiku", false},
	}, ClaudeModels)
}

func TestClaudeModelAliases(t *testing.T) {
	assert.Equal(t, []string{"default", "sonnet", "opus", "fable", "haiku"}, ClaudeModelAliases())
}

func TestClaudeModelSupports1M(t *testing.T) {
	assert.True(t, ClaudeModelSupports1M("sonnet"))
	assert.True(t, ClaudeModelSupports1M("opus"))
	assert.True(t, ClaudeModelSupports1M("fable"))
	assert.False(t, ClaudeModelSupports1M("haiku"))
	assert.False(t, ClaudeModelSupports1M("default"))
	// An alias this build has never heard of must not get the suffix.
	assert.False(t, ClaudeModelSupports1M("some-future-model"))
	assert.False(t, ClaudeModelSupports1M(""))
}

func TestEffort(t *testing.T) {
	t.Run("nil (absent from config) defaults to \"default\"", func(t *testing.T) {
		cfg := &Config{}
		assert.Equal(t, "default", cfg.Effort())
	})

	t.Run("explicit value round-trips", func(t *testing.T) {
		cfg := &Config{Settings: Settings{ClaudeEffort: stringPtr("low")}}
		assert.Equal(t, "low", cfg.Effort())
	})

	t.Run("DefaultConfig sets \"default\" explicitly", func(t *testing.T) {
		cfg := DefaultConfig()
		if assert.NotNil(t, cfg.ClaudeEffort) {
			assert.Equal(t, "default", *cfg.ClaudeEffort)
		}
		assert.Equal(t, "default", cfg.Effort())
	})
}

func TestClaudeEfforts(t *testing.T) {
	assert.Equal(t, []string{"default", "low", "medium", "high", "xhigh", "max"}, ClaudeEfforts)
}

func TestGetProfiles(t *testing.T) {
	t.Run("no profiles returns single synthetic profile", func(t *testing.T) {
		cfg := &Config{Settings: Settings{DefaultProgram: "/usr/local/bin/claude"}}
		profiles := cfg.GetProfiles()
		assert.Len(t, profiles, 1)
		assert.Equal(t, "/usr/local/bin/claude", profiles[0].Name)
		assert.Equal(t, "/usr/local/bin/claude", profiles[0].Program)
	})

	t.Run("profiles defined returns them with default first", func(t *testing.T) {
		cfg := &Config{Settings: Settings{
			DefaultProgram: "aider",
			Profiles: []Profile{
				{Name: "claude", Program: "/usr/local/bin/claude"},
				{Name: "aider", Program: "aider --model gemma"},
			},
		}}
		profiles := cfg.GetProfiles()
		assert.Len(t, profiles, 2)
		assert.Equal(t, "aider", profiles[0].Name)
		assert.Equal(t, "claude", profiles[1].Name)
	})

	t.Run("profiles defined but default not matching preserves order", func(t *testing.T) {
		cfg := &Config{Settings: Settings{
			DefaultProgram: "other",
			Profiles: []Profile{
				{Name: "claude", Program: "/usr/local/bin/claude"},
				{Name: "aider", Program: "aider --model gemma"},
			},
		}}
		profiles := cfg.GetProfiles()
		assert.Len(t, profiles, 2)
		assert.Equal(t, "claude", profiles[0].Name)
		assert.Equal(t, "aider", profiles[1].Name)
	})
}

func TestSaveConfigTo(t *testing.T) {
	t.Run("saves config to file", func(t *testing.T) {
		configDir := t.TempDir()

		testConfig := &Config{Settings: Settings{
			DefaultProgram: "test-program",
			BranchPrefix:   "test-branch/",
		}}

		err := SaveConfigTo(testConfig, configDir)
		assert.NoError(t, err)

		configPath := filepath.Join(configDir, ConfigFileName)
		assert.FileExists(t, configPath)

		loadedConfig := LoadConfigFrom(configDir)
		assert.Equal(t, testConfig.DefaultProgram, loadedConfig.DefaultProgram)
		assert.Equal(t, testConfig.BranchPrefix, loadedConfig.BranchPrefix)
	})
}

func TestLoomContextEnabled(t *testing.T) {
	// nil => enabled (mirrors RemoteControlEnabled)
	c := &Config{}
	assert.True(t, c.LoomContextEnabled())

	tru := true
	c.ClaudeLoomContext = &tru
	assert.True(t, c.LoomContextEnabled())

	fls := false
	c.ClaudeLoomContext = &fls
	assert.False(t, c.LoomContextEnabled())
}

func TestConfigMutateIsRaceSafeWithGetBranchPrefix(t *testing.T) {
	cfg := DefaultConfig()
	done := make(chan struct{})

	go func() {
		for i := 0; i < 1000; i++ {
			cfg.Mutate(func(c *Config) { c.BranchPrefix = fmt.Sprintf("user-%d/", i) })
		}
		close(done)
	}()

	for i := 0; i < 1000; i++ {
		_ = cfg.GetBranchPrefix()
	}
	<-done
}

func TestConfigTheme_DefaultAndAccessor(t *testing.T) {
	cfg := DefaultConfig()
	assert.Equal(t, "afterglow", cfg.GetTheme())

	cfg.Mutate(func(c *Config) { c.Theme = "legacy" })
	assert.Equal(t, "legacy", cfg.GetTheme())

	// Pre-existing config files have no theme field: empty passes
	// through; ui.ApplyTheme treats "" as the default.
	var zero Config
	assert.Equal(t, "", zero.GetTheme())
}

func TestContext1MEnabled(t *testing.T) {
	t.Run("nil is off", func(t *testing.T) {
		cfg := &Config{}
		assert.False(t, cfg.Context1MEnabled())
	})
	t.Run("explicit true", func(t *testing.T) {
		cfg := &Config{Settings: Settings{Claude1MContext: boolPtr(true)}}
		assert.True(t, cfg.Context1MEnabled())
	})
	t.Run("explicit false", func(t *testing.T) {
		cfg := &Config{Settings: Settings{Claude1MContext: boolPtr(false)}}
		assert.False(t, cfg.Context1MEnabled())
	})
	t.Run("default config is off", func(t *testing.T) {
		cfg := DefaultConfig()
		if assert.NotNil(t, cfg.Claude1MContext) {
			assert.False(t, *cfg.Claude1MContext)
		}
		assert.False(t, cfg.Context1MEnabled())
	})
}

func TestSubagentTrackingEnabled(t *testing.T) {
	// nil => enabled (mirrors LoomContextEnabled)
	c := &Config{}
	assert.True(t, c.SubagentTrackingEnabled())

	tru := true
	c.ClaudeSubagentTracking = &tru
	assert.True(t, c.SubagentTrackingEnabled())

	fls := false
	c.ClaudeSubagentTracking = &fls
	assert.False(t, c.SubagentTrackingEnabled())
}

// TestClaudeTmpArchiveRoot: claude_tmp_archive_dir is optional, takes a
// leading ~, and must be absolute: a relative value is an error, so the
// caller keeps the default location rather than archive relative to
// whatever directory loom runs in.
func TestClaudeTmpArchiveRoot(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	for _, tc := range []struct {
		value, want string
		wantErr     bool
	}{
		{value: "", want: ""},
		{value: "/mnt/big/claude-archives", want: "/mnt/big/claude-archives"},
		{value: "~/claude-archives", want: filepath.Join(home, "claude-archives")},
		{value: "claude-archives", wantErr: true},
	} {
		root, err := (&Config{Settings: Settings{ClaudeTmpArchiveDir: tc.value}}).ClaudeTmpArchiveRoot()
		if tc.wantErr {
			assert.Error(t, err, "value %q", tc.value)
			continue
		}
		require.NoError(t, err, "value %q", tc.value)
		assert.Equal(t, tc.want, root, "value %q", tc.value)
	}
}

// TestSettings_SessionTmpRoot: session_tmp_dir is optional, takes a leading ~, and
// must be absolute, so a relative value never names a directory under
// wherever loom happens to run.
func TestSettings_SessionTmpRoot(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	for _, tc := range []struct {
		value, want string
		wantErr     bool
	}{
		{value: "", want: ""},
		{value: "/var/tmp/loom", want: "/var/tmp/loom"},
		{value: "~/loom-tmp", want: filepath.Join(home, "loom-tmp")},
		{value: "loom-tmp", wantErr: true},
	} {
		root, err := (&Config{Settings: Settings{SessionTmpDir: tc.value}}).SessionTmpRoot()
		if tc.wantErr {
			assert.Error(t, err, "value %q", tc.value)
			continue
		}
		require.NoError(t, err, "value %q", tc.value)
		assert.Equal(t, tc.want, root, "value %q", tc.value)
	}
}

// TestClaudeTmpArchiveDir_LoadsFromConfigJSON: the setting round-trips
// through config.json under its documented key, and an unset one is not
// written.
func TestClaudeTmpArchiveDir_LoadsFromConfigJSON(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(`{"claude_tmp_archive_dir":"/mnt/big/a"}`), 0o644))
	assert.Equal(t, "/mnt/big/a", LoadConfigFrom(dir).ClaudeTmpArchiveDir)

	require.NoError(t, SaveConfigTo(DefaultConfig(), dir))
	data, err := os.ReadFile(filepath.Join(dir, ConfigFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "claude_tmp_archive_dir", "an unset setting is omitted")
}

func TestReadConfigFrom_MissingIsTheDefaults(t *testing.T) {
	cfg, err := ReadConfigFrom(t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, DefaultConfig().BranchPrefix, cfg.BranchPrefix)
}

func TestReadConfigFrom_ReadsTheFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(`{"branch_prefix": "x/", "build_sweep_after_hours": 12}`), 0o644))
	cfg, err := ReadConfigFrom(dir)
	require.NoError(t, err)
	assert.Equal(t, "x/", cfg.BranchPrefix)
	assert.Equal(t, 12, cfg.GetBuildSweepAfterHours())
	assert.Equal(t, DefaultConfig().DefaultProgram, cfg.DefaultProgram, "a partial file backfills the defaults")
}

// TestReadConfigFrom_ACorruptFileIsAnErrorAndStays: a caller that writes
// the file back must not start from defaults, and the file is not
// quarantined (LoadConfigFrom's way).
func TestReadConfigFrom_ACorruptFileIsAnErrorAndStays(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))
	_, err := ReadConfigFrom(dir)
	assert.ErrorContains(t, err, "parse")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "nothing quarantined")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "{not json", string(data))
}
